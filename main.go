package main

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"gitlens/ent"
	"gitlens/ent/devicetoken"
	"gitlens/ent/migrate"
	"gitlens/ent/repository"
	"gitlens/ent/user"
	"gitlens/internal/account"
	"gitlens/internal/audit"
	"gitlens/internal/auth"
	"gitlens/internal/config"
	"gitlens/internal/demo"
	"gitlens/internal/deploy"
	"gitlens/internal/fcm"
	"gitlens/internal/forgejo"
	"gitlens/internal/github"
	"gitlens/internal/gotify"
	"gitlens/internal/handlers"
	"gitlens/internal/middleware"
	"gitlens/internal/notify"
	"gitlens/internal/otel"
	"gitlens/internal/provider"
	"gitlens/internal/secrets"
	"gitlens/internal/sync"
	"gitlens/internal/telegram"
	"gitlens/internal/ws"

	"github.com/gin-gonic/gin"
	_ "github.com/mattn/go-sqlite3"
)

//go:embed views/*.html
var viewsFS embed.FS

var Version = "dev" // overridden by ldflags at build time

func main() {
	dbPath := os.Getenv("DB_PATH")
	if dbPath == "" {
		dbPath = "gitlens.db"
	}
	db, err := sql.Open("sqlite3", "file:"+dbPath+"?_journal_mode=wal&_fk=1")
	if err != nil {
		log.Fatalf("Failed to open database: %v", err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)

	drv := entsql.OpenDB(dialect.SQLite, db)
	client := ent.NewClient(ent.Driver(drv))
	defer client.Close()

	// One-shot dedup before adding the composite unique index.
	// See ent/migrate/dedupe.go.
	if err := migrate.DedupeRepositories(context.Background(), drv); err != nil {
		log.Fatalf("Failed to dedupe repositories: %v", err)
	}

	if err := client.Schema.Create(context.Background()); err != nil {
		log.Fatalf("Failed to run migrations: %v", err)
	}

	demoCfg := config.LoadDemo()

	// Promote all existing users to admin, except the shared demo account. The
	// first-user-auto-admin logic in the auth handlers only fires at
	// registration, so users created before that (or by earlier releases) would
	// never see the admin sections. This app is single-admin by design, so
	// everyone is an admin — but the demo must never gain admin rights.
	if n, err := client.User.Update().
		Where(user.GithubIDNEQ(demo.GithubID)).
		SetIsAdmin(true).
		Save(context.Background()); err != nil {
		log.Fatalf("Failed to promote users to admin: %v", err)
	} else if n > 0 {
		log.Printf("Promoted %d user(s) to admin", n)
	}

	if _, err := demo.Ensure(context.Background(), client, demoCfg); err != nil {
		log.Printf("WARNING: demo account unavailable: %v", err)
	}

	sessionStore := middleware.NewSessionStore(db)
	mobileAuthStore := auth.NewMobileAuthStore(db)
	deviceStore := auth.NewDeviceStore(db)

	if cfg := auth.LoadConfig(); cfg.Enabled && cfg.IssuerURL != "" && cfg.SessionSecret == "" {
		log.Printf("ERROR: OIDC enabled but SESSION_SECRET is empty — OIDC sessions will fail-closed (set SESSION_SECRET)")
	}

	otelManager := otel.NewManager(client)

	ghClient := github.NewClient(
		os.Getenv("GITHUB_CLIENT_ID"),
		os.Getenv("GITHUB_CLIENT_SECRET"),
	)

	// Provider map: keyed by canonical name ("github", "forgejo"). New
	// code reads from this map. Existing handlers also accept *github.Client
	// directly for back-compat and will be migrated in follow-ups.
	providers := map[string]provider.Provider{
		"github": provider.NewGitHubAdapter(ghClient),
	}

	// Forgejo is opt-in. Only register the provider if the env vars
	// are configured. If FORGEJO_CLIENT_ID is set but the secret is
	// missing we fail fast to avoid confusing "403 Forbidden" errors
	// at login time.
	fjID := os.Getenv("FORGEJO_CLIENT_ID")
	fjSecret := os.Getenv("FORGEJO_CLIENT_SECRET")
	if fjID != "" && fjSecret == "" {
		log.Fatalf("FORGEJO_CLIENT_ID is set but FORGEJO_CLIENT_SECRET is missing")
	}
	var fjClient *forgejo.Client
	if fjID != "" && fjSecret != "" {
		fjClient = forgejo.NewClient(
			fjID,
			fjSecret,
			os.Getenv("FORGEJO_DEFAULT_URL"), // may be "" — picked at login time
		)
		providers["forgejo"] = provider.NewForgejoAdapter(fjClient)
		log.Println("Forgejo provider registered")
	}

	hub := ws.NewHub()
	go hub.Run()

	// Second hub for JSON activity notifications. The original hub keeps
	// carrying HTMX OOB HTML fragments.
	notifyHub := ws.NewHub()
	go notifyHub.Run()

	syncer := sync.NewSyncer(client, ghClient, providers, hub)
	syncer.SetNotifier(notify.New(client, notifyHub))

	tmpl := template.Must(template.New("").Funcs(template.FuncMap{
		"appVersion": func() string { return Version },
		"shortSHA": func(s string) string {
			if len(s) > 7 {
				return s[:7]
			}
			return s
		},
		"formatTime": func(t time.Time) string {
			if t.IsZero() {
				return ""
			}
			return t.Format("Jan 2, 2006 15:04")
		},
		"truncate": func(s string, n int) string {
			runes := []rune(s)
			if len(runes) > n {
				return string(runes[:n]) + "..."
			}
			return s
		},
		"workflowIcon": func(status string) string {
			switch status {
			case "success":
				return "\u2705"
			case "failure":
				return "\u274C"
			case "neutral", "skipped":
				return "\u23FA"
			default:
				return "\u2753"
			}
		},
		"workflowLabel": func(status string) string {
			switch status {
			case "success":
				return "Passing"
			case "failure":
				return "Failing"
			case "neutral":
				return "Neutral"
			case "skipped":
				return "Skipped"
			case "cancelled":
				return "Cancelled"
			default:
				return "Unknown"
			}
		},
		"hasWorkflowRun": func(status string) bool {
			return status != "" && status != "unknown"
		},
		"prBuildClass": func(status string) string {
			switch status {
			case "success":
				return "bg-success"
			case "failure":
				return "bg-danger"
			case "in_progress", "action_required":
				return "bg-warning text-dark"
			default:
				return "bg-secondary"
			}
		},
		"prBuildLabel": func(status string) string {
			switch status {
			case "success":
				return "Passing"
			case "failure":
				return "Failing"
			case "in_progress":
				return "Running"
			case "action_required":
				return "Action needed"
			case "neutral":
				return "Neutral"
			case "cancelled":
				return "Cancelled"
			case "timed_out":
				return "Timed out"
			case "stale":
				return "Stale"
			default:
				return "Unknown"
			}
		},
		"prBuildRerunnable": func(status string) bool {
			switch status {
			case "failure", "cancelled", "timed_out", "action_required", "stale":
				return true
			}
			return false
		},
		"printf": func(format string, args ...any) string {
			return fmt.Sprintf(format, args...)
		},
		"releaseIcon": func(conclusion string) string {
			switch conclusion {
			case "success":
				return "\u2705"
			case "failure":
				return "\u274C"
			default:
				return "\u2753"
			}
		},
		"releaseLabel": func(conclusion string) string {
			switch conclusion {
			case "success":
				return "Passing"
			case "failure":
				return "Failing"
			default:
				return "Unknown"
			}
		},
		"hasReleaseConclusion": func(s string) bool {
			return s != "" && s != "unknown"
		},
		"contains": func(s, substr string) bool {
			return strings.Contains(s, substr)
		},
		"sub": func(a, b int) int {
			return a - b
		},
		"timeSince": func(t time.Time) string {
			d := time.Since(t)
			switch {
			case d < time.Minute:
				return "just now"
			case d < time.Hour:
				m := int(d.Minutes())
				if m == 1 {
					return "1 minute ago"
				}
				return fmt.Sprintf("%d minutes ago", m)
			case d < 24*time.Hour:
				h := int(d.Hours())
				if h == 1 {
					return "1 hour ago"
				}
				return fmt.Sprintf("%d hours ago", h)
			default:
				days := int(d.Hours() / 24)
				if days == 1 {
					return "1 day ago"
				}
				return fmt.Sprintf("%d days ago", days)
			}
		},
		"eventIcon": func(eventType string) template.HTML {
			switch eventType {
			case "release":
				return template.HTML(`<svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="#3fb950" stroke-width="2"><polyline points="23 6 13.5 15.5 8.5 10.5 1 18"/><polyline points="17 6 23 6 23 12"/></svg>`)
			case "workflow_failure":
				return template.HTML(`<svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="#f85149" stroke-width="2"><circle cx="12" cy="12" r="10"/><line x1="15" y1="9" x2="9" y2="15"/><line x1="9" y1="9" x2="15" y2="15"/></svg>`)
			case "pr_merge":
				return template.HTML(`<svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="#58a6ff" stroke-width="2"><circle cx="18" cy="18" r="3"/><circle cx="6" cy="6" r="3"/><path d="M6 21V9c0 2 2 3 6 3s6 1 6 3v3"/></svg>`)
			default:
				return ""
			}
		},
	}).ParseFS(viewsFS, "views/*.html"))
	syncer.SetTemplate(tmpl)

	authHandler := handlers.NewAuthHandler(client, sessionStore, ghClient, providers)
	deviceHandler := handlers.NewDeviceHandler(client, deviceStore, sessionStore)
	dashHandler := handlers.NewDashboardHandler(client, sessionStore, ghClient, syncer)
	settingsHandler := handlers.NewSettingsHandler(client, sessionStore, ghClient, providers, syncer)
	apiTokenHandler := handlers.NewApiTokenHandler(client)
	meHandler := handlers.NewMeHandler(client)
	legalHandler := handlers.NewLegalHandler(client, sessionStore, config.LoadLegal())
	accountSvc := account.New(client, db)
	accountSvc.GitHubRevoker = ghClient
	if fjClient != nil {
		accountSvc.ForgejoRevoker = fjClient
	}
	accountHandler := handlers.NewAccountHandler(client, accountSvc)
	accountHandler.SetDemo(demoCfg)
	demoHandler := handlers.NewDemoHandler(client, sessionStore, demoCfg)
	dashHandler.SetDemo(demoCfg.Enabled, demoCfg.Login)
	chartHandler := handlers.NewChartHandler(client)
	badgeHandler := handlers.NewBadgeHandler(client)
	trmnlHandler := handlers.NewTRMNLSummaryHandler(client)
	mcpHandler := handlers.NewMCPHandler(client)
	mcpHandler.SetSyncer(syncer)
	mcpHandler.SetGitHubClient(ghClient)
	gitHubAppHandler := handlers.NewGitHubAppHandler(client)
	// Repos added through the UI and tokens saved in settings register their
	// GitHub webhook automatically.
	settingsHandler.SetWebhookRegistrar(gitHubAppHandler.RegisterRepoWebhook)
	settingsHandler.SetUserWebhookRegistrar(gitHubAppHandler.AutoRegisterUserWebhooks)
	dashHandler.SetWebhookRegistrar(gitHubAppHandler.RegisterRepoWebhook)
	webhookHandler := handlers.NewWebhookHandler(client, syncer, os.Getenv("GITHUB_WEBHOOK_SECRET"))
	// Deploy subsystem: release webhook → Docker pull/restart + Gotify notification.
	// Safe default: no deploy targets → deployer is nil, release events no-op.
	if targets, err := deploy.LoadAllTargets(); err != nil {
		log.Printf("Deploy: error loading targets: %v (deploy disabled)", err)
	} else if len(targets) > 0 {
		d := deploy.NewDeployer()
		// Resolve targets per release event so label-based discovery picks up
		// newly added containers without a restart.
		webhookHandler.SetDeployer(func(context.Context) ([]deploy.Target, error) {
			return deploy.LoadAllTargets()
		}, d, nil)
		gitHubAppHandler.SetDeployEnabled(true)
		log.Printf("Deploy: %d target(s) configured, backend=%s", len(targets), deploy.DeployBackend())
	}
	deployHandler := handlers.NewDeployHandler(false)
	feedHandler := handlers.NewFeedHandler(client)
	trendsHandler := handlers.NewTrendsHandler(client)
	yearOverviewHandler := handlers.NewYearOverviewHandler(client, syncer)
	adminHandler := handlers.NewAdminHandler(client, otelManager)
	notificationHandler := handlers.NewNotificationHandler(client)

	// Push notifications: admin-panel settings take precedence over env vars
	// (Gotify only). reloadChannels re-reads the DB so an admin save applies
	// live (no restart), and updates the deploy webhook notifier, the deploy
	// tab indicator, and every configured channel client.
	reloadChannels := func() (*gotify.Client, *telegram.Client) {
		g := gotify.New() // env fallback
		var t *telegram.Client
		if cfg, err := client.AdminConfig.Get(context.Background(), 1); err == nil {
			gotifyToken, _ := secrets.Decrypt(cfg.GotifyToken)
			telegramToken, _ := secrets.Decrypt(cfg.TelegramBotToken)
			if dbg := gotify.NewWith(cfg.GotifyURL, gotifyToken); dbg != nil {
				g = dbg
			}
			t = telegram.NewWith(telegramToken, cfg.TelegramChatID)
		}
		webhookHandler.SetNotifiers(g, t)
		deployHandler.SetGotifyOn(g != nil)
		return g, t
	}
	adminHandler.SetGotifyReload(func() { reloadChannels() })
	adminHandler.SetTelegramReload(func() { reloadChannels() })
	adminHandler.SetGotifyTest(func(ctx context.Context) error {
		g, _ := reloadChannels()
		if g == nil {
			return handlers.ErrGotifyNotConfigured
		}
		return g.Send(ctx, "[GitLens test]", "This is a GitLens Gotify test notification.", 1)
	})
	adminHandler.SetTelegramTest(func(ctx context.Context) error {
		_, t := reloadChannels()
		if t == nil {
			return handlers.ErrTelegramNotConfigured
		}
		return t.Send(ctx, "[GitLens test]", "This is a GitLens Telegram test notification.", 1)
	})
	adminHandler.SetFCMTest(func(ctx context.Context, userID int64) error {
		cfg, err := client.AdminConfig.Get(ctx, 1)
		if err != nil || cfg.FcmProjectID == "" || cfg.FcmServiceAccountJSON == "" {
			return handlers.ErrFCMNotConfigured
		}
		serviceAccount, err := secrets.Decrypt(cfg.FcmServiceAccountJSON)
		if err != nil {
			return handlers.ErrFCMNotConfigured
		}
		fc := fcm.New(cfg.FcmProjectID, serviceAccount)
		if fc == nil {
			return handlers.ErrFCMNotConfigured
		}
		if err := fc.Validate(ctx); err != nil {
			return err
		}

		tokens, err := client.DeviceToken.Query().
			Where(
				devicetoken.HasUserWith(user.IDEQ(int(userID))),
				devicetoken.PlatformEQ(devicetoken.PlatformAndroid),
			).
			All(ctx)
		if err != nil {
			return err
		}
		if len(tokens) == 0 {
			return handlers.ErrFCMNoDevices
		}

		sent := 0
		var lastErr error
		for _, dt := range tokens {
			sendErr := fc.Send(ctx, dt.Token, "GitLens test notification", "Push notifications are working.", map[string]string{"type": "test"})
			if sendErr != nil {
				if errors.Is(sendErr, fcm.ErrInvalidToken) {
					if delErr := client.DeviceToken.DeleteOneID(dt.ID).Exec(ctx); delErr != nil {
						log.Printf("admin: error deleting stale device token for user %d: %v", userID, delErr)
					}
					continue
				}
				lastErr = sendErr
				continue
			}
			sent++
		}
		if sent == 0 {
			if lastErr != nil {
				return lastErr
			}
			return handlers.ErrFCMNoDevices
		}
		return nil
	})
	reloadChannels()

	r := gin.New()
	r.Use(gin.Recovery())
	// otel.HTTPMiddleware creates spans for every HTTP request with method,
	// path, and status code attributes, and rebinds when providers are
	// reloaded from the admin panel. Placed after Recovery but before Logger
	// so trace context is available in log records.
	r.Use(otel.HTTPMiddleware("gitlens"))
	r.Use(otel.MetricsMiddleware())
	r.Use(gin.Logger())

	r.SetHTMLTemplate(tmpl)
	r.Static("/static", "./static")

	// Public legal pages: app stores and data-protection law both require these
	// to be readable before sign-up, so they never sit behind authentication.
	r.GET("/privacy", legalHandler.Privacy)
	r.GET("/terms", legalHandler.Terms)
	r.GET("/account/delete", legalHandler.AccountDelete)

	// OIDC SSO (Authelia) — first auth layer
	r.GET("/api/auth/oidc/status", auth.StatusHandler)
	r.GET("/api/auth/oidc/login", auth.LoginHandler(client))
	r.GET("/api/auth/oidc/callback", auth.CallbackHandler(client, mobileAuthStore))
	r.GET("/api/auth/oidc/logout", auth.LogoutHandler(client))
	r.POST("/api/auth/mobile/exchange", auth.MobileExchangeHandler(client, mobileAuthStore))
	r.GET("/auth/login", auth.LoginHandler(client))

	// Public demo entry points: the web button and the Flutter app bootstrap.
	// Registered before the auth middleware block so GET stays unauthenticated.
	r.GET("/auth/demo", demoHandler.Login)
	r.GET("/api/v1/auth/config", demoHandler.Config)

	// 6-character device pairing: public JSON start/poll plus the signed-in
	// browser approval page and CSRF-protected forms. Registered before the
	// auth gates so the app can pair without an existing cookie.
	r.POST("/auth/device/start", deviceHandler.Start)
	r.POST("/auth/device/poll", deviceHandler.Poll)
	r.GET("/auth/device", deviceHandler.Page)
	r.POST("/auth/device/approve", middleware.CSRF(), deviceHandler.Approve)
	r.POST("/auth/device/deny", middleware.CSRF(), deviceHandler.Deny)

	// Protect all /api mutations (POST/PUT/PATCH/DELETE) with OIDC session, legacy session, or Bearer token.
	// GET stays public. Exempt OIDC routes + health/metrics.
	r.Use(func(c *gin.Context) {
		p := c.Request.URL.Path
		if !strings.HasPrefix(p, "/api") {
			c.Next()
			return
		}
		if c.Request.Method == http.MethodGet || c.Request.Method == http.MethodHead || c.Request.Method == http.MethodOptions {
			c.Next()
			return
		}
		if strings.HasPrefix(p, "/api/auth/oidc/") || p == "/api/auth/mobile/exchange" {
			c.Next()
			return
		}
		if authHeader := c.GetHeader("Authorization"); strings.HasPrefix(authHeader, "Bearer ") {
			raw := strings.TrimSpace(strings.TrimPrefix(authHeader, "Bearer "))
			if raw != "" {
				if _, userID, err := middleware.VerifyToken(c.Request.Context(), client, raw); err == nil {
					c.Set("user_id", userID)
					c.Next()
					return
				}
				c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
				return
			}
		}
		if _, ok := auth.GetUserIDFromSession(c); ok {
			c.Next()
			return
		}
		if cookie, err := c.Cookie("gitlens_session"); err == nil {
			if _, ok, refreshed := sessionStore.GetWithRefresh(cookie); ok {
				if refreshed {
					middleware.SetSessionCookie(c, cookie)
				}
				c.Next()
				return
			}
		}
		c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
	})

	r.GET("/auth/github", authHandler.Login)
	r.GET("/auth/github/callback", authHandler.Callback)
	r.GET("/auth/forgejo", authHandler.LoginForgejo)
	r.GET("/auth/forgejo/callback", authHandler.CallbackForgejo)
	r.POST("/auth/logout", authHandler.Logout)

	r.GET("/", dashHandler.Index)

	r.GET("/badge/:owner/:repo", badgeHandler.Badge)
	r.GET("/api/trmnl/summary", trmnlHandler.Summary)
	// Personal MCP server (Streamable HTTP, JSON-RPC 2.0) scoped to the
	// bearer token owner's tracked repositories. Not CSRF-protected because
	// it is token-only machine-to-machine traffic.
	r.Any("/api/mcp", middleware.RequireToken(client), mcpHandler.Handle)
	// Public OTEL bootstrap for mobile clients. Contains no secrets and is
	// deliberately outside the admin group so the app can configure tracing
	// before the user signs in.
	r.GET("/api/otel-settings", adminHandler.OtelSettings)
	// Public Firebase client configuration for browser/Android clients. It
	// contains no credentials, so it is safe to serve unauthenticated.
	r.GET("/api/v1/notifications/config", notificationHandler.Config)
	r.POST("/webhook/github", webhookHandler.HandlePush)
	r.POST("/webhook/github-app", gitHubAppHandler.HandleInstallation)

	authed := r.Group("/")
	authed.Use(middleware.AuthOrToken(sessionStore, client), audit.Middleware(client), middleware.CSRF())
	{
		authed.GET("/dashboard", middleware.HTMXOnly(), dashHandler.ReposTab)
		authed.GET("/dashboard/wall", middleware.HTMXOnly(), dashHandler.WallTab)
		authed.GET("/prs", middleware.HTMXOnly(), dashHandler.PRsTab)
		authed.POST("/prs/merge", dashHandler.MergeSinglePR)
		authed.POST("/prs/batch-merge", dashHandler.BatchMergePRs)
		authed.POST("/prs/batch-merge-passing", dashHandler.BatchMergePassingPRs)
		authed.POST("/prs/close", dashHandler.CloseSinglePR)
		authed.POST("/prs/batch-close", dashHandler.BatchClosePRs)
		authed.POST("/prs/rerun", dashHandler.RerunPRBuilds)
		authed.GET("/metrics", middleware.HTMXOnly(), dashHandler.MetricsTab)
		authed.GET("/repos", middleware.HTMXOnly(), dashHandler.ListRepos)
		authed.POST("/repos/:id/sync", dashHandler.SyncRepo)
		authed.POST("/repos/import-all", dashHandler.ImportAllRepos)
		authed.POST("/repos/renovate-all", dashHandler.RenovateAll)
		authed.GET("/repos/import-progress", dashHandler.ImportProgressHandler)
		authed.GET("/repos/:id/prs", dashHandler.ListPullRequests)
		authed.POST("/repos/:id/prs/:number/merge", dashHandler.MergePR)
		authed.POST("/repos/:id/prs/:number/close", dashHandler.ClosePR)
		authed.POST("/repos/:id/prs/merge-all", dashHandler.MergeAllPRs)
		authed.POST("/repos/:id/prs/merge-passing", dashHandler.MergePassingPRs)
		authed.POST("/repos/:id/prs/close-all", dashHandler.CloseAllPRs)
		authed.POST("/repos/:id/renovate/rebase-all", dashHandler.RenovateRebaseAll)
		authed.GET("/workflows/dispatch", middleware.HTMXOnly(), dashHandler.WorkflowDispatchModal)
		authed.POST("/workflows/dispatch", dashHandler.RunWorkflow)

		authed.GET("/settings", middleware.HTMXOnly(), settingsHandler.Index)
		authed.POST("/settings/interval", settingsHandler.UpdateInterval)
		authed.POST("/settings/umami", settingsHandler.UpdateUmami)
		authed.POST("/settings/tokens", settingsHandler.UpdateProviderTokens)
		authed.POST("/settings/tokens/clear", settingsHandler.ClearProviderToken)
		authed.GET("/settings/repos/available", settingsHandler.AvailableRepos)
		authed.POST("/settings/repos/select", settingsHandler.SelectRepos)
		authed.POST("/settings/forgejo/disconnect", settingsHandler.DisconnectForgejo)
		authed.GET("/settings/forgejo/available", settingsHandler.AvailableForgejoRepos)
		authed.POST("/settings/forgejo/select", settingsHandler.SelectForgejoRepos)
		authed.POST("/settings/eink", settingsHandler.UpdateEinkMode)
		authed.POST("/settings/notifications", notificationHandler.UpdatePrefsForm)
		authed.GET("/api/v1/notifications/prefs", notificationHandler.GetPrefs)
		authed.POST("/api/v1/notifications/prefs", notificationHandler.UpdatePrefs)
		authed.POST("/api/v1/notifications/device", notificationHandler.RegisterDevice)
		authed.DELETE("/api/v1/notifications/device", notificationHandler.UnregisterDevice)
		authed.POST("/settings/forgejo/warning/dismiss", settingsHandler.DismissForgejoWarning)
		authed.POST("/settings/account/delete", accountHandler.DeleteSelf)
		authed.DELETE("/repos/:id", settingsHandler.RemoveRepo)

		authed.GET("/metrics/history", trendsHandler.MetricsHistory)
		authed.GET("/trends", middleware.HTMXOnly(), trendsHandler.TrendsPage)
		authed.GET("/deploy", middleware.HTMXOnly(), deployHandler.Dashboard)
		authed.GET("/year-overview", middleware.HTMXOnly(), yearOverviewHandler.YearOverview)
		authed.GET("/wrapped", yearOverviewHandler.Wrapped)
		authed.GET("/year-overview/stats", yearOverviewHandler.Stats)
		authed.GET("/year-overview/backfill-status", yearOverviewHandler.BackfillStatus)
		authed.POST("/year-overview/refresh", yearOverviewHandler.Refresh)
		authed.GET("/charts/data", chartHandler.Data)
		authed.GET("/feed", feedHandler.Feed)
		authed.POST("/feed/filter", feedHandler.FeedFilter)
		authed.GET("/api/user/me", meHandler.Me)
		authed.GET("/api/v1/me/export", accountHandler.Export)
		authed.DELETE("/api/v1/me", accountHandler.DeleteAPI)
		authed.POST("/repos/setup-webhooks", gitHubAppHandler.SetupAutoWebhooks)

		admin := authed.Group("/admin")
		admin.Use(middleware.AdminRequired(client))
		{
			// Settings and admin panels were merged into /settings; keep
			// /admin as a redirect so old links/bookmarks still work.
			admin.GET("", func(c *gin.Context) {
				c.Redirect(http.StatusFound, "/settings")
			})
			admin.POST("/otel", adminHandler.UpdateOTEL)
			admin.POST("/gotify", adminHandler.UpdateGotify)
			admin.POST("/gotify/test", adminHandler.TestGotify)
			admin.POST("/telegram", adminHandler.UpdateTelegram)
			admin.POST("/telegram/test", adminHandler.TestTelegram)
			admin.POST("/notifications", adminHandler.UpdateNotificationConfig)
			admin.POST("/notifications/test", adminHandler.TestNotificationFCM)
			admin.GET("/users", adminHandler.ListUsers)
			admin.POST("/users/:id/toggle-admin", adminHandler.ToggleAdmin)
			admin.GET("/repos", adminHandler.ListRepositories)
			admin.DELETE("/repos/:id", adminHandler.RemoveRepository)
			admin.GET("/audit", adminHandler.AuditPage)
		}

		// Admin-only JSON API.
		api := authed.Group("/api")
		api.Use(middleware.AdminRequired(client))
		{
			api.GET("/settings", adminHandler.ListSettings)
			api.GET("/audit", adminHandler.AuditList)
		}

		// Personal API token management — accepts session cookie OR bearer
		// token (so existing tokens can bootstrap new ones).
		apiTokens := r.Group("/api/tokens")
		apiTokens.Use(middleware.SessionOrToken(sessionStore, client), audit.Middleware(client))
		{
			apiTokens.POST("", apiTokenHandler.Create)
			apiTokens.GET("", apiTokenHandler.List)
			apiTokens.DELETE("/:id", apiTokenHandler.Revoke)
			apiTokens.POST("/:id/rotate", apiTokenHandler.Rotate)
		}
	}

	// authenticateWS resolves the user for a WebSocket upgrade from either a
	// Bearer API token or the session cookie/store.
	authenticateWS := func(c *gin.Context) int64 {
		var userID int64
		if authHeader := c.GetHeader("Authorization"); strings.HasPrefix(authHeader, "Bearer ") {
			raw := strings.TrimSpace(strings.TrimPrefix(authHeader, "Bearer "))
			if raw != "" {
				if _, uid, err := middleware.VerifyToken(c.Request.Context(), client, raw); err == nil {
					userID = uid
				}
			}
		}
		if userID == 0 {
			if id, ok := auth.GetUserIDFromSession(c); ok {
				userID = id
			} else if cookie, err := c.Cookie("gitlens_session"); err == nil {
				userID, _ = sessionStore.Get(cookie)
			}
		}
		return userID
	}

	r.GET("/ws", func(c *gin.Context) {
		userID := authenticateWS(c)
		if userID == 0 {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
			return
		}
		hub.HandleWebSocket(c.Writer, c.Request, userID)
	})

	r.GET("/ws/notifications", func(c *gin.Context) {
		userID := authenticateWS(c)
		if userID == 0 {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
			return
		}
		notifyHub.HandleWebSocket(c.Writer, c.Request, userID)
	})

	_ = repository.FieldName
	_ = user.FieldLogin

	port := os.Getenv("PORT")
	if port == "" {
		port = "6270"
	}

	srv := &http.Server{
		Addr:         ":" + port,
		Handler:      r,
		ReadTimeout:  15 * time.Second,
		WriteTimeout: 30 * time.Second,
		IdleTimeout:  60 * time.Second,
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go syncer.StartPeriodicSync(ctx)

	// Automatically register/repair GitHub webhooks for every tracked repo so
	// deploy events (and push sync) work without the manual settings button.
	if baseURL := handlers.PublicBaseURL(); baseURL != "" {
		hookURL := baseURL + "/webhook/github"
		go func() {
			registerAll := func() {
				checked, failed := gitHubAppHandler.AutoRegisterWebhooks(ctx, baseURL)
				if checked > 0 || failed > 0 {
					log.Printf("Webhooks: auto-registration checked %d repo(s) at %s (errors: %d)", checked, hookURL, failed)
				}
			}
			registerAll()
			ticker := time.NewTicker(6 * time.Hour)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					registerAll()
				}
			}
		}()
	} else {
		log.Printf("Webhooks: auto-registration skipped (set APP_URL, GITHUB_REDIRECT_URL or OIDC_REDIRECT_URL)")
	}

	go func() {
		log.Printf("Server starting on :%s", port)
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatalf("Server error: %v", err)
		}
	}()

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit
	log.Println("Shutting down...")

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer shutdownCancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Fatalf("Server shutdown error: %v", err)
	}

	if err := otelManager.Shutdown(shutdownCtx); err != nil {
		log.Printf("OTEL shutdown error: %v", err)
	}
}
