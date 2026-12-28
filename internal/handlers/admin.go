package handlers

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strconv"
	"strings"

	"gitlens/ent"
	"gitlens/ent/commitactivity"
	"gitlens/ent/event"
	"gitlens/ent/metricsnapshot"
	"gitlens/ent/repository"
	"gitlens/internal/audit"
	"gitlens/internal/demo"
	"gitlens/internal/otel"
	"gitlens/internal/secrets"

	"github.com/gin-gonic/gin"
)

type AdminHandler struct {
	client      *ent.Client
	otelManager *otel.Manager
	// gotifyReload re-reads Gotify settings from the DB and re-configures
	// the runtime notifier. Set by main; nil in tests.
	gotifyReload func()
	gotifyTest   func(context.Context) error
	// telegramReload/telegramTest mirror the Gotify callbacks for the
	// Telegram channel. Set by main; nil in tests.
	telegramReload func()
	telegramTest   func(context.Context) error
	// fcmTest sends a test notification to the user's registered Android
	// devices, validating the saved Google FCM credentials first.
	// Set by main; nil in tests.
	fcmTest func(context.Context, int64) error
}

func NewAdminHandler(client *ent.Client, otelManager *otel.Manager) *AdminHandler {
	return &AdminHandler{client: client, otelManager: otelManager}
}

// SetGotifyReload registers a callback invoked after Gotify settings are
// saved so the runtime notifier picks up changes without a restart.
func (h *AdminHandler) SetGotifyReload(fn func()) {
	h.gotifyReload = fn
}

// SetGotifyTest registers the operation used by the admin diagnostic action.
// Keeping it as a callback avoids coupling this handler to the Gotify client
// and makes the endpoint deterministic to test.
func (h *AdminHandler) SetGotifyTest(fn func(context.Context) error) {
	h.gotifyTest = fn
}

// UpdateOTEL parses the OTEL settings form, saves to DB, and reloads providers.
func (h *AdminHandler) UpdateOTEL(c *gin.Context) {
	ctx := c.Request.Context()

	endpoint := c.PostForm("otel_endpoint")
	traces := c.PostForm("traces_enabled") == "on"
	metrics := c.PostForm("metrics_enabled") == "on"
	logs := c.PostForm("logs_enabled") == "on"
	logSeverity := c.DefaultPostForm("log_severity", "warning")

	_, err := h.client.AdminConfig.Get(ctx, 1)
	if ent.IsNotFound(err) {
		// Create singleton row
		_, err = h.client.AdminConfig.Create().
			SetID(1).
			SetOtelEndpoint(endpoint).
			SetTracesEnabled(traces).
			SetMetricsEnabled(metrics).
			SetLogsEnabled(logs).
			SetLogSeverity(logSeverity).
			Save(ctx)
	} else if err == nil {
		// Update existing
		_, err = h.client.AdminConfig.UpdateOneID(1).
			SetOtelEndpoint(endpoint).
			SetTracesEnabled(traces).
			SetMetricsEnabled(metrics).
			SetLogsEnabled(logs).
			SetLogSeverity(logSeverity).
			Save(ctx)
	}
	if err != nil {
		log.Printf("admin: error saving OTEL config: %v", err)
		c.String(http.StatusInternalServerError, "Failed to save OTEL configuration")
		return
	}

	audit.Record(c, h.client, audit.Event{
		Action: "admin.otel.update", EntityType: "admin_config", EntityID: "1",
		Summary: "updated OpenTelemetry export settings",
		Metadata: map[string]any{
			"otel_endpoint": endpoint, "traces_enabled": traces,
			"metrics_enabled": metrics, "logs_enabled": logs, "log_severity": logSeverity,
		},
	})
	// Reload OTEL providers with new config
	if err := h.otelManager.Reload(ctx); err != nil {
		log.Printf("admin: error reloading OTEL: %v", err)
		c.String(http.StatusOK, "Config saved, but OTEL reload had an error: "+err.Error())
		return
	}

	// Render the updated form partial
	h.renderOTELForm(c)
}

// ListUsers renders the users table partial (HTMX).
func (h *AdminHandler) ListUsers(c *gin.Context) {
	users, err := h.client.User.Query().All(c.Request.Context())
	if err != nil {
		c.String(http.StatusInternalServerError, "Failed to load users")
		return
	}
	userID := c.GetInt64("user_id")
	c.HTML(http.StatusOK, "admin_users_tab", gin.H{
		"Users":  users,
		"UserID": userID,
	})
}

// ToggleAdmin promotes or demotes a user. Prevents self-demotion.
func (h *AdminHandler) ToggleAdmin(c *gin.Context) {
	ctx := c.Request.Context()
	currentUserID := c.GetInt64("user_id")
	targetIDStr := c.Param("id")
	targetID, err := strconv.Atoi(targetIDStr)
	if err != nil {
		c.String(http.StatusBadRequest, "Invalid user ID")
		return
	}

	if targetID == int(currentUserID) {
		audit.Record(c, h.client, audit.Event{
			Action: "admin.user.toggle_admin", EntityType: "user", EntityID: strconv.Itoa(targetID),
			Outcome: "denied", HTTPStatus: http.StatusForbidden,
			Summary:  "admin role toggle denied: cannot change own admin status",
			Metadata: map[string]any{"reason": "self_demotion"},
		})
		c.String(http.StatusForbidden, "You cannot change your own admin status")
		return
	}

	u, err := h.client.User.Get(ctx, targetID)
	if err != nil {
		c.String(http.StatusNotFound, "User not found")
		return
	}

	if u.GithubID == demo.GithubID {
		audit.Record(c, h.client, audit.Event{
			Action: "admin.user.toggle_admin", EntityType: "user", EntityID: strconv.Itoa(targetID),
			Outcome: "denied", HTTPStatus: http.StatusForbidden,
			Summary:  "admin role toggle denied: demo account cannot be admin",
			Metadata: map[string]any{"reason": "demo_account", "target_username": u.Login},
		})
		c.String(http.StatusForbidden, "The shared demo account cannot be an administrator.")
		return
	}

	_, err = h.client.User.UpdateOneID(targetID).
		SetIsAdmin(!u.IsAdmin).
		Save(ctx)
	if err != nil {
		log.Printf("admin: error toggling admin for user %d: %v", targetID, err)
		c.String(http.StatusInternalServerError, "Failed to update user")
		return
	}

	audit.Record(c, h.client, audit.Event{
		Action: "admin.user.toggle_admin", EntityType: "user", EntityID: strconv.Itoa(targetID),
		Summary:  "set admin=" + strconv.FormatBool(!u.IsAdmin) + " for " + u.Login,
		Metadata: map[string]any{"target_user_id": targetID, "target_username": u.Login, "is_admin": !u.IsAdmin, "previous_is_admin": u.IsAdmin},
	})
	// Re-render user rows partial
	h.renderUserRows(c)
}

// ListRepositories renders the instance-wide tracked repositories table
// (HTMX). Unlike the user-facing repo list, this includes repositories
// owned by every user so an admin can clean up stale tracking data.
func (h *AdminHandler) ListRepositories(c *gin.Context) {
	repos, err := h.client.Repository.Query().
		WithUser().
		Order(ent.Asc(repository.FieldFullName)).
		All(c.Request.Context())
	if err != nil {
		log.Printf("admin: error loading repositories: %v", err)
		c.String(http.StatusInternalServerError, "Failed to load repositories")
		return
	}
	h.renderReposTable(c, repos)
}

// RemoveRepository permanently deletes a tracked repository and all data
// derived from it (commit activity, events, metric snapshots). The delete is
// performed in a transaction so a partial cleanup cannot leave orphaned rows.
func (h *AdminHandler) RemoveRepository(c *gin.Context) {
	ctx := c.Request.Context()
	repoID, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		c.String(http.StatusBadRequest, "Invalid repository ID")
		return
	}

	tx, err := h.client.Tx(ctx)
	if err != nil {
		log.Printf("admin: error starting transaction for repo %d removal: %v", repoID, err)
		c.String(http.StatusInternalServerError, "Failed to remove repository")
		return
	}

	n, err := tx.Repository.Delete().Where(repository.ID(repoID)).Exec(ctx)
	if err != nil {
		_ = tx.Rollback()
		log.Printf("admin: error removing repo %d: %v", repoID, err)
		c.String(http.StatusInternalServerError, "Failed to remove repository")
		return
	}
	if n == 0 {
		_ = tx.Rollback()
		c.String(http.StatusNotFound, "Repository not found")
		return
	}

	if _, err := tx.CommitActivity.Delete().Where(commitactivity.RepoID(repoID)).Exec(ctx); err != nil {
		_ = tx.Rollback()
		log.Printf("admin: error removing commit activity for repo %d: %v", repoID, err)
		c.String(http.StatusInternalServerError, "Failed to remove repository")
		return
	}
	if _, err := tx.Event.Delete().Where(event.RepoID(repoID)).Exec(ctx); err != nil {
		_ = tx.Rollback()
		log.Printf("admin: error removing events for repo %d: %v", repoID, err)
		c.String(http.StatusInternalServerError, "Failed to remove repository")
		return
	}
	if _, err := tx.MetricSnapshot.Delete().Where(metricsnapshot.RepoID(repoID)).Exec(ctx); err != nil {
		_ = tx.Rollback()
		log.Printf("admin: error removing metric snapshots for repo %d: %v", repoID, err)
		c.String(http.StatusInternalServerError, "Failed to remove repository")
		return
	}

	if err := tx.Commit(); err != nil {
		log.Printf("admin: error committing repo %d removal: %v", repoID, err)
		c.String(http.StatusInternalServerError, "Failed to remove repository")
		return
	}

	audit.Record(c, h.client, audit.Event{
		Action: "admin.repository.remove", EntityType: "repository", EntityID: strconv.Itoa(repoID),
		Summary:  "admin removed repository #" + strconv.Itoa(repoID) + " and derived data",
		Metadata: map[string]any{"repo_id": repoID},
	})
	repos, err := h.client.Repository.Query().
		WithUser().
		Order(ent.Asc(repository.FieldFullName)).
		All(ctx)
	if err != nil {
		log.Printf("admin: error loading repositories after removal: %v", err)
		c.String(http.StatusInternalServerError, "Repository removed, but failed to reload the list")
		return
	}
	h.renderReposTable(c, repos)
}

// ListSettings returns the admin configuration (OTEL + Gotify) as JSON.
// The Gotify token is never returned; only a gotify_configured flag.
func (h *AdminHandler) ListSettings(c *gin.Context) {
	ctx := c.Request.Context()

	cfg, err := h.client.AdminConfig.Get(ctx, 1)
	if err != nil && !ent.IsNotFound(err) {
		log.Printf("admin: error loading config for API: %v", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load settings"})
		return
	}

	resp := gin.H{
		"otel_endpoint":           "",
		"traces_enabled":          false,
		"metrics_enabled":         false,
		"logs_enabled":            false,
		"log_severity":            "warning",
		"gotify_url":              "",
		"gotify_configured":       false,
		"notifications_enabled":   true,
		"notify_release":          true,
		"notify_pr_merge":         true,
		"notify_workflow_failure": true,
		"fcm_configured":          false,
	}
	if cfg != nil {
		resp = gin.H{
			"otel_endpoint":           cfg.OtelEndpoint,
			"traces_enabled":          cfg.TracesEnabled,
			"metrics_enabled":         cfg.MetricsEnabled,
			"logs_enabled":            cfg.LogsEnabled,
			"log_severity":            cfg.LogSeverity,
			"gotify_url":              cfg.GotifyURL,
			"gotify_configured":       cfg.GotifyToken != "",
			"notifications_enabled":   cfg.NotificationsEnabled,
			"notify_release":          cfg.NotifyRelease,
			"notify_pr_merge":         cfg.NotifyPrMerge,
			"notify_workflow_failure": cfg.NotifyWorkflowFailure,
			"fcm_configured":          cfg.FcmProjectID != "" && cfg.FcmServiceAccountJSON != "",
		}
	}
	c.JSON(http.StatusOK, resp)
}

// OtelSettings returns the public OTEL bootstrap settings for mobile clients.
// It contains no secrets, so it is registered outside the admin-auth group and
// is safe to serve unauthenticated. "enabled" is true only when an endpoint is
// configured and at least one telemetry pipeline is switched on.
func (h *AdminHandler) OtelSettings(c *gin.Context) {
	ctx := c.Request.Context()

	cfg, err := h.client.AdminConfig.Get(ctx, 1)
	if err != nil && !ent.IsNotFound(err) {
		log.Printf("admin: error loading OTEL settings for API: %v", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load settings"})
		return
	}

	resp := gin.H{
		"endpoint":        "",
		"enabled":         false,
		"traces_enabled":  false,
		"metrics_enabled": false,
		"logs_enabled":    false,
	}
	if cfg != nil {
		resp = gin.H{
			"endpoint":        cfg.OtelEndpoint,
			"enabled":         cfg.OtelEndpoint != "" && (cfg.TracesEnabled || cfg.MetricsEnabled || cfg.LogsEnabled),
			"traces_enabled":  cfg.TracesEnabled,
			"metrics_enabled": cfg.MetricsEnabled,
			"logs_enabled":    cfg.LogsEnabled,
		}
	}
	c.JSON(http.StatusOK, resp)
}

// UpdateGotify saves the Gotify URL/token from the admin form, reloads the
// runtime notifier, and re-renders the form. A blank token keeps the
// previously saved token.
func (h *AdminHandler) UpdateGotify(c *gin.Context) {
	ctx := c.Request.Context()

	url := strings.TrimSpace(c.PostForm("gotify_url"))
	token := strings.TrimSpace(c.PostForm("gotify_token"))
	if token != "" {
		sealed, err := secrets.Encrypt(token)
		if err != nil {
			log.Printf("admin: failed to encrypt Gotify token: %v", err)
			c.String(http.StatusInternalServerError, "Failed to save Gotify configuration")
			return
		}
		token = sealed
	}

	_, err := h.client.AdminConfig.Get(ctx, 1)
	if ent.IsNotFound(err) {
		_, err = h.client.AdminConfig.Create().
			SetID(1).
			SetGotifyURL(url).
			SetGotifyToken(token).
			Save(ctx)
	} else if err == nil {
		u := h.client.AdminConfig.UpdateOneID(1).SetGotifyURL(url)
		if token != "" {
			u = u.SetGotifyToken(token)
		}
		_, err = u.Save(ctx)
	}
	if err != nil {
		log.Printf("admin: error saving Gotify config: %v", err)
		c.String(http.StatusInternalServerError, "Failed to save Gotify configuration")
		return
	}

	audit.Record(c, h.client, audit.Event{
		Action: "admin.gotify.update", EntityType: "admin_config", EntityID: "1",
		Summary:  "updated Gotify notification settings (url=" + url + ")",
		Metadata: map[string]any{"gotify_url": url, "token_changed": token != ""},
	})
	if h.gotifyReload != nil {
		h.gotifyReload()
	}

	h.renderGotifyForm(c)
}

// TestGotify sends a low-priority diagnostic notification through the active
// runtime client. It intentionally returns generic errors so credentials and
// endpoint details cannot leak into the admin response.
func (h *AdminHandler) TestGotify(c *gin.Context) {
	if h.gotifyTest == nil {
		c.String(http.StatusServiceUnavailable, "Gotify is not configured. Save a Gotify URL and token first.")
		return
	}
	if err := h.gotifyTest(c.Request.Context()); err != nil {
		if errors.Is(err, ErrGotifyNotConfigured) {
			c.String(http.StatusServiceUnavailable, "Gotify is not configured. Save a Gotify URL and token first.")
			return
		}
		log.Printf("admin: Gotify test notification failed")
		c.String(http.StatusBadGateway, "Gotify test notification failed. Check the URL and token.")
		return
	}
	audit.Record(c, h.client, audit.Event{
		Action: "admin.gotify.test", EntityType: "admin_config", EntityID: "1",
		Summary: "sent Gotify test notification",
	})
	c.String(http.StatusOK, "Test notification sent successfully.")
}

// ErrGotifyNotConfigured allows the runtime wiring to distinguish a missing
// client from a configured client that failed to deliver.
var ErrGotifyNotConfigured = errors.New("gotify not configured")

// SetTelegramReload registers a callback invoked after Telegram settings are
// saved so the runtime notifier picks up changes without a restart.
func (h *AdminHandler) SetTelegramReload(fn func()) {
	h.telegramReload = fn
}

// SetTelegramTest registers the operation used by the admin diagnostic action.
func (h *AdminHandler) SetTelegramTest(fn func(context.Context) error) {
	h.telegramTest = fn
}

// UpdateTelegram saves the Telegram bot token/chat ID from the admin form,
// reloads the runtime notifier, and re-renders the form. A blank token keeps
// the previously saved token (mirroring Gotify semantics).
func (h *AdminHandler) UpdateTelegram(c *gin.Context) {
	ctx := c.Request.Context()

	token := strings.TrimSpace(c.PostForm("telegram_bot_token"))
	chatID := strings.TrimSpace(c.PostForm("telegram_chat_id"))
	if token != "" {
		sealed, err := secrets.Encrypt(token)
		if err != nil {
			log.Printf("admin: failed to encrypt Telegram token: %v", err)
			c.String(http.StatusInternalServerError, "Failed to save Telegram configuration")
			return
		}
		token = sealed
	}

	_, err := h.client.AdminConfig.Get(ctx, 1)
	if ent.IsNotFound(err) {
		_, err = h.client.AdminConfig.Create().
			SetID(1).
			SetTelegramBotToken(token).
			SetTelegramChatID(chatID).
			Save(ctx)
	} else if err == nil {
		u := h.client.AdminConfig.UpdateOneID(1).SetTelegramChatID(chatID)
		if token != "" {
			u = u.SetTelegramBotToken(token)
		}
		_, err = u.Save(ctx)
	}
	if err != nil {
		log.Printf("admin: error saving Telegram config: %v", err)
		c.String(http.StatusInternalServerError, "Failed to save Telegram configuration")
		return
	}

	audit.Record(c, h.client, audit.Event{
		Action: "admin.telegram.update", EntityType: "admin_config", EntityID: "1",
		Summary:  "updated Telegram notification settings (chat=" + chatID + ")",
		Metadata: map[string]any{"telegram_chat_id": chatID, "token_changed": token != ""},
	})
	if h.telegramReload != nil {
		h.telegramReload()
	}

	h.renderTelegramForm(c)
}

// TestTelegram sends a diagnostic notification through the active runtime
// client. It intentionally returns generic errors so credentials cannot leak
// into the admin response.
func (h *AdminHandler) TestTelegram(c *gin.Context) {
	if h.telegramTest == nil {
		c.String(http.StatusServiceUnavailable, "Telegram is not configured. Save a bot token and chat ID first.")
		return
	}
	if err := h.telegramTest(c.Request.Context()); err != nil {
		if errors.Is(err, ErrTelegramNotConfigured) {
			c.String(http.StatusServiceUnavailable, "Telegram is not configured. Save a bot token and chat ID first.")
			return
		}
		log.Printf("admin: Telegram test notification failed")
		c.String(http.StatusBadGateway, "Telegram test notification failed. Check the bot token and chat ID.")
		return
	}
	audit.Record(c, h.client, audit.Event{
		Action: "admin.telegram.test", EntityType: "admin_config", EntityID: "1",
		Summary: "sent Telegram test notification",
	})
	c.String(http.StatusOK, "Test notification sent successfully.")
}

// ErrTelegramNotConfigured allows the runtime wiring to distinguish a missing
// client from a configured client that failed to deliver.
var ErrTelegramNotConfigured = errors.New("telegram not configured")

// SetFCMTest registers the operation used by the admin FCM diagnostic action.
func (h *AdminHandler) SetFCMTest(fn func(context.Context, int64) error) {
	h.fcmTest = fn
}

// ---- partial render helpers ----

func (h *AdminHandler) renderOTELForm(c *gin.Context) {
	ctx := c.Request.Context()
	cfg, err := h.client.AdminConfig.Get(ctx, 1)
	if err != nil && !ent.IsNotFound(err) {
		log.Printf("admin: error loading config for form: %v", err)
	}
	c.HTML(http.StatusOK, "admin_otel_form", gin.H{"Config": cfg})
}

func (h *AdminHandler) renderGotifyForm(c *gin.Context) {
	ctx := c.Request.Context()
	cfg, err := h.client.AdminConfig.Get(ctx, 1)
	if err != nil && !ent.IsNotFound(err) {
		log.Printf("admin: error loading config for gotify form: %v", err)
	}
	c.HTML(http.StatusOK, "admin_gotify_form", gin.H{"Config": cfg})
}

func (h *AdminHandler) renderTelegramForm(c *gin.Context) {
	ctx := c.Request.Context()
	cfg, err := h.client.AdminConfig.Get(ctx, 1)
	if err != nil && !ent.IsNotFound(err) {
		log.Printf("admin: error loading config for telegram form: %v", err)
	}
	c.HTML(http.StatusOK, "admin_telegram_form", gin.H{"Config": cfg})
}

func (h *AdminHandler) renderUserRows(c *gin.Context) {
	users, _ := h.client.User.Query().All(c.Request.Context())
	userID := c.GetInt64("user_id")
	c.HTML(http.StatusOK, "admin_users_tab", gin.H{
		"Users":  users,
		"UserID": userID,
	})
}

func (h *AdminHandler) renderReposTable(c *gin.Context, repos []*ent.Repository) {
	c.HTML(http.StatusOK, "admin_repos_tab", gin.H{"AllRepos": repos})
}
