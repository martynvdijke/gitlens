package handlers

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"gitlens/ent"
	"gitlens/ent/repository"
	"gitlens/ent/user"
	"gitlens/internal/audit"

	"github.com/gin-gonic/gin"
)

type GitHubAppHandler struct {
	client        *ent.Client
	deployEnabled bool
}

func NewGitHubAppHandler(client *ent.Client) *GitHubAppHandler {
	return &GitHubAppHandler{client: client}
}

// SetDeployEnabled configures whether registered webhooks include the release
// event (used by the deploy subsystem). Call before the server starts.
func (h *GitHubAppHandler) SetDeployEnabled(enabled bool) {
	h.deployEnabled = enabled
}

// githubAPIBase is the GitHub REST API base URL. Overridable in tests.
var githubAPIBase = "https://api.github.com"

type ghAppInstallation struct {
	Action       string `json:"action"`
	Installation struct {
		ID      int64 `json:"id"`
		Account struct {
			Login string `json:"login"`
			ID    int64  `json:"id"`
		} `json:"account"`
		RepositoriesURL string `json:"repositories_url"`
	} `json:"installation"`
	Repositories []struct {
		ID       int64  `json:"id"`
		Name     string `json:"name"`
		FullName string `json:"full_name"`
		Owner    struct {
			Login string `json:"login"`
		} `json:"owner"`
	} `json:"repositories"`
}

func (h *GitHubAppHandler) HandleInstallation(c *gin.Context) {
	secret := os.Getenv("GITHUB_APP_WEBHOOK_SECRET")
	if secret == "" {
		log.Println("GITHUB_APP_WEBHOOK_SECRET not set, skipping signature verification")
	} else {
		sig := c.GetHeader("X-Hub-Signature-256")
		if sig == "" {
			c.String(http.StatusUnauthorized, "Missing signature")
			return
		}
		body, _ := io.ReadAll(c.Request.Body)
		c.Request.Body = io.NopCloser(bytes.NewReader(body))

		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write(body)
		expected := "sha256=" + hex.EncodeToString(mac.Sum(nil))
		if !hmac.Equal([]byte(sig), []byte(expected)) {
			audit.Record(c, h.client, audit.Event{
				ActorType: "system", ActorUsername: "github-app", AuthMethod: "webhook",
				Action: "webhook.github_app.rejected", EntityType: "installation", Outcome: "denied",
				HTTPStatus: http.StatusUnauthorized, Summary: "GitHub App webhook rejected: invalid signature",
				Metadata: map[string]any{"reason": "invalid_signature"},
			})
			c.String(http.StatusUnauthorized, "Invalid signature")
			return
		}
	}

	var payload ghAppInstallation
	if err := c.ShouldBindJSON(&payload); err != nil {
		log.Printf("Error parsing GitHub App installation payload: %v", err)
		c.String(http.StatusBadRequest, "Invalid payload")
		return
	}

	log.Printf("GitHub App installation event: action=%s, account=%s", payload.Action, payload.Installation.Account.Login)

	switch payload.Action {
	case "created", "added":
		h.handleInstallCreated(c, &payload)
	case "removed", "deleted":
		h.handleInstallRemoved(c, &payload)
	default:
		c.String(http.StatusOK, "Event received")
	}
}

func (h *GitHubAppHandler) handleInstallCreated(c *gin.Context, payload *ghAppInstallation) {
	ctx := c.Request.Context()
	accountLogin := payload.Installation.Account.Login

	u, err := h.client.User.Query().
		Where(user.Login(accountLogin)).
		Only(ctx)
	if err != nil {
		log.Printf("No matching user found for GitHub App installation on %s: %v", accountLogin, err)
		c.String(http.StatusOK, "Installation recorded, but no matching user found")
		return
	}

	repos := payload.Repositories
	if len(repos) == 0 {
		log.Printf("No repos in GitHub App installation payload for %s", accountLogin)
		c.String(http.StatusOK, "No repositories in payload")
		return
	}

	imported := 0
	configured := 0
	webhookErrors := 0
	hookURL := buildHookURL(c)
	events := h.webhookEvents()
	for _, r := range repos {
		exists, _ := h.client.Repository.Query().
			Where(
				repository.HasUserWith(user.ID(u.ID)),
				repository.GithubID(r.ID),
			).
			Exist(ctx)
		if exists {
			continue
		}

		_, err := h.client.Repository.Create().
			SetGithubID(r.ID).
			SetOwner(r.Owner.Login).
			SetName(r.Name).
			SetFullName(r.FullName).
			SetHTMLURL(fmt.Sprintf("https://github.com/%s", r.FullName)).
			SetDefaultBranch("main").
			SetUserID(u.ID).
			Save(ctx)
		if err != nil {
			log.Printf("Error creating repo %s from GitHub App install: %v", r.FullName, err)
			continue
		}
		imported++

		// Auto-register the webhook for newly imported repos. Failures are
		// logged and never abort the import.
		if err := h.ensureWebhook(u.AccessToken, r.Owner.Login, r.Name, events, hookURL); err != nil {
			log.Printf("Error registering webhook for %s: %v", r.FullName, err)
			webhookErrors++
			continue
		}
		configured++
	}

	audit.Record(c, h.client, audit.Event{
		ActorType: "system", ActorUsername: "github-app", AuthMethod: "webhook",
		Action: "github_app.installation.created", EntityType: "user", EntityID: strconv.Itoa(u.ID),
		Summary:  fmt.Sprintf("GitHub App installation imported %d repository(ies) for %s", imported, u.Login),
		Metadata: map[string]any{"account": accountLogin, "target_user_id": u.ID, "imported": imported, "webhooks_configured": configured, "webhook_errors": webhookErrors},
	})
	log.Printf("GitHub App installation: imported %d repos for user %s (webhooks configured: %d, errors: %d)", imported, accountLogin, configured, webhookErrors)
	c.String(http.StatusOK, "Installation processed")
}

func (h *GitHubAppHandler) handleInstallRemoved(c *gin.Context, payload *ghAppInstallation) {
	ctx := c.Request.Context()
	accountLogin := payload.Installation.Account.Login

	u, err := h.client.User.Query().
		Where(user.Login(accountLogin)).
		Only(ctx)
	if err != nil {
		c.String(http.StatusOK, "Removal recorded")
		return
	}

	repoIDs := make([]int64, len(payload.Repositories))
	for i, r := range payload.Repositories {
		repoIDs[i] = r.ID
	}

	deleted, err := h.client.Repository.Delete().
		Where(
			repository.HasUserWith(user.ID(u.ID)),
			repository.GithubIDIn(repoIDs...),
		).
		Exec(ctx)
	if err != nil {
		log.Printf("Error removing repos after GitHub App uninstall: %v", err)
		c.String(http.StatusInternalServerError, "Failed to remove repos")
		return
	}

	audit.Record(c, h.client, audit.Event{
		ActorType: "system", ActorUsername: "github-app", AuthMethod: "webhook",
		Action: "github_app.installation.removed", EntityType: "user", EntityID: strconv.Itoa(u.ID),
		Summary:  fmt.Sprintf("GitHub App uninstallation removed %d repository(ies) for %s", deleted, u.Login),
		Metadata: map[string]any{"account": accountLogin, "target_user_id": u.ID, "removed": deleted},
	})
	log.Printf("GitHub App uninstallation: removed %d repos for user %s", deleted, accountLogin)
	c.String(http.StatusOK, "Repos removed")
}

func (h *GitHubAppHandler) SetupAutoWebhooks(c *gin.Context) {
	userID := c.GetInt64("user_id")
	u, err := h.client.User.Get(c.Request.Context(), int(userID))
	if err != nil {
		c.String(http.StatusInternalServerError, "User not found")
		return
	}

	repos, err := h.client.Repository.Query().
		Where(repository.HasUserWith(user.ID(u.ID))).
		All(c.Request.Context())
	if err != nil {
		c.String(http.StatusInternalServerError, "Failed to fetch repos")
		return
	}

	hookURL := buildHookURL(c)
	events := h.webhookEvents()

	configured := 0
	errors := 0

	for _, r := range repos {
		err := h.ensureWebhook(u.AccessToken, r.Owner, r.Name, events, hookURL)
		if err != nil {
			log.Printf("Error registering webhook for %s: %v", r.FullName, err)
			errors++
			continue
		}
		configured++
	}

	audit.Record(c, h.client, audit.Event{
		Action: "webhooks.setup", EntityType: "user", EntityID: strconv.Itoa(u.ID),
		Summary:  fmt.Sprintf("configured GitHub webhooks on %d repository(ies) (%d errors)", configured, errors),
		Metadata: map[string]any{"configured": configured, "errors": errors, "repo_count": len(repos)},
	})
	c.String(http.StatusOK, fmt.Sprintf("Webhooks configured: %d, errors: %d", configured, errors))
}

// RegisterRepoWebhook ensures the webhook for one GitHub repository exists,
// is active, and subscribes to the events this instance needs. It is used when
// repositories are added through the UI.
func (h *GitHubAppHandler) RegisterRepoWebhook(_ context.Context, token, owner, repo, hookURL string) error {
	token = strings.TrimSpace(token)
	if token == "" || token == "oidc" || token == "demo" {
		return nil
	}
	if owner == "" || repo == "" || hookURL == "" {
		return nil
	}
	return h.ensureWebhook(token, owner, repo, h.webhookEvents(), hookURL)
}

// AutoRegisterUserWebhooks ensures webhooks for every GitHub repository tracked
// by one user. Returns how many repositories succeeded and how many failed.
func (h *GitHubAppHandler) AutoRegisterUserWebhooks(ctx context.Context, userID int64, hookURL string) (int, int) {
	hookURL = strings.TrimSpace(hookURL)
	if hookURL == "" {
		return 0, 0
	}
	u, err := h.client.User.Get(ctx, int(userID))
	if err != nil {
		return 0, 0
	}
	token := strings.TrimSpace(u.AccessToken)
	if token == "" || token == "oidc" || token == "demo" {
		return 0, 0
	}
	repos, err := h.client.Repository.Query().
		Where(repository.HasUserWith(user.ID(u.ID))).
		All(ctx)
	if err != nil {
		log.Printf("Webhooks: loading repositories for %s failed: %v", u.Login, err)
		return 0, 0
	}
	return h.registerRepos(token, repos, hookURL)
}

// AutoRegisterWebhooks ensures webhooks for every GitHub repository tracked by
// every user with a usable GitHub token. baseURL is the externally reachable
// origin (e.g. https://gitlens.example.com); the hook URL becomes
// baseURL + "/webhook/github".
func (h *GitHubAppHandler) AutoRegisterWebhooks(ctx context.Context, baseURL string) (int, int) {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if baseURL == "" {
		return 0, 0
	}
	hookURL := baseURL + "/webhook/github"
	users, err := h.client.User.Query().All(ctx)
	if err != nil {
		log.Printf("Webhooks: loading users failed: %v", err)
		return 0, 0
	}
	checked, failed := 0, 0
	for _, u := range users {
		token := strings.TrimSpace(u.AccessToken)
		if token == "" || token == "oidc" || token == "demo" {
			continue
		}
		repos, err := h.client.Repository.Query().
			Where(repository.HasUserWith(user.ID(u.ID))).
			All(ctx)
		if err != nil {
			log.Printf("Webhooks: loading repositories for %s failed: %v", u.Login, err)
			failed++
			continue
		}
		okCount, failCount := h.registerRepos(token, repos, hookURL)
		checked += okCount
		failed += failCount
	}
	return checked, failed
}

func (h *GitHubAppHandler) registerRepos(token string, repos []*ent.Repository, hookURL string) (int, int) {
	checked, failed := 0, 0
	events := h.webhookEvents()
	for _, r := range repos {
		if r.Provider != "" && r.Provider != "github" {
			continue
		}
		if err := h.ensureWebhook(token, r.Owner, r.Name, events, hookURL); err != nil {
			log.Printf("Webhooks: auto-registration failed for %s: %v", r.FullName, err)
			failed++
			continue
		}
		checked++
	}
	return checked, failed
}

// buildHookURL computes the externally reachable /webhook/github URL from the
// incoming request. Shared by automatic and manual webhook registration.
func buildHookURL(c *gin.Context) string {
	return requestScheme(c) + "://" + externalHost(c) + "/webhook/github"
}

// PublicBaseURL returns the externally reachable origin (scheme://host) used for
// background webhook registration, where no incoming request is available. It
// prefers APP_URL, then derives the origin from GITHUB_REDIRECT_URL or
// OIDC_REDIRECT_URL. Returns "" when none is configured or valid.
func PublicBaseURL() string {
	for _, raw := range []string{
		os.Getenv("APP_URL"),
		os.Getenv("GITHUB_REDIRECT_URL"),
		os.Getenv("OIDC_REDIRECT_URL"),
	} {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		u, err := url.Parse(raw)
		if err != nil || u.Host == "" {
			continue
		}
		scheme := strings.ToLower(u.Scheme)
		if scheme != "http" && scheme != "https" {
			continue
		}
		return scheme + "://" + u.Host
	}
	return ""
}

// requestScheme returns the scheme the client used. Behind a TLS-terminating
// reverse proxy the request itself arrives over HTTP, so X-Forwarded-Proto is
// consulted before falling back to http.
func requestScheme(c *gin.Context) string {
	if c.Request != nil && c.Request.TLS != nil {
		return "https"
	}
	if proto := firstHeaderValue(c.GetHeader("X-Forwarded-Proto")); proto != "" {
		return strings.ToLower(proto)
	}
	return "http"
}

// externalHost returns the host the client requested, preferring the first
// X-Forwarded-Host entry when behind a reverse proxy.
func externalHost(c *gin.Context) string {
	if host := firstHeaderValue(c.GetHeader("X-Forwarded-Host")); host != "" {
		return host
	}
	return c.Request.Host
}

// firstHeaderValue returns the first entry of a comma-separated proxy header.
func firstHeaderValue(v string) string {
	if v == "" {
		return ""
	}
	return strings.TrimSpace(strings.Split(v, ",")[0])
}

// webhookEvents returns the GitHub events this instance subscribes to.
// workflow_run powers failure notifications; release and registry_package are
// added when the deploy subsystem is enabled. registry_package is essential:
// release workflows typically publish the GitHub release before building and
// pushing the Docker image, so only the package event sees the new image tag
// actually land in the registry.
func (h *GitHubAppHandler) webhookEvents() []string {
	events := []string{"push", "workflow_run"}
	if h.deployEnabled {
		events = append(events, "release", "registry_package")
	}
	return events
}

type hookConfig struct {
	URL         string `json:"url,omitempty"`
	ContentType string `json:"content_type,omitempty"`
	Secret      string `json:"secret,omitempty"`
	InsecureSSL string `json:"insecure_ssl,omitempty"`
}

type createHookRequest struct {
	Name   string     `json:"name"`
	Active bool       `json:"active"`
	Events []string   `json:"events"`
	Config hookConfig `json:"config"`
}

type updateHookRequest struct {
	Active *bool       `json:"active,omitempty"`
	Events []string    `json:"events,omitempty"`
	Config *hookConfig `json:"config,omitempty"`
}

// hookSummary mirrors the subset of the GitHub hooks list API response
// needed to detect and repair an existing webhook for this instance.
type hookSummary struct {
	ID     int64      `json:"id"`
	Active bool       `json:"active"`
	Events []string   `json:"events"`
	Config hookConfig `json:"config"`
}

type listHooksResponse []hookSummary

// ensureWebhook registers a webhook for a repo unless one pointing at hookURL
// already exists. Idempotent: re-runs do not create duplicates, and a hook
// that is already active, on the canonical URL, and subscribed to every
// required event is left untouched. An existing hook that is missing events
// (e.g. registry_package from an older registration) or still uses an http URL
// behind a TLS proxy is repaired in place with PATCH.
func (h *GitHubAppHandler) ensureWebhook(token, owner, repo string, events []string, hookURL string) error {
	existing, err := h.listWebhooks(token, owner, repo)
	if err != nil {
		return err
	}
	for _, hook := range existing {
		if !sameHookTarget(hook.Config.URL, hookURL) {
			continue
		}
		// Never downgrade a working https hook URL to http just because the
		// proxy did not pass X-Forwarded-Proto.
		canonicalURL := hookURL
		if strings.HasPrefix(hook.Config.URL, "https://") && strings.HasPrefix(hookURL, "http://") {
			canonicalURL = hook.Config.URL
		}
		merged := mergeEvents(events, hook.Events)
		update := updateHookRequest{}
		needsUpdate := false
		if canonicalURL != hook.Config.URL {
			cfg := hookConfig{URL: canonicalURL, ContentType: "json", InsecureSSL: "0"}
			if secret := os.Getenv("GITHUB_WEBHOOK_SECRET"); secret != "" {
				cfg.Secret = secret
			}
			update.Config = &cfg
			needsUpdate = true
		}
		if !hook.Active {
			active := true
			update.Active = &active
			needsUpdate = true
		}
		if !equalStringSlices(merged, hook.Events) {
			update.Events = merged
			needsUpdate = true
		}
		if !needsUpdate {
			return nil
		}
		return h.updateWebhook(token, owner, repo, hook.ID, update)
	}

	payload := createHookRequest{
		Name:   "web",
		Active: true,
		Events: events,
	}
	payload.Config.URL = hookURL
	payload.Config.ContentType = "json"
	payload.Config.Secret = os.Getenv("GITHUB_WEBHOOK_SECRET")
	payload.Config.InsecureSSL = "0"

	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(payload); err != nil {
		return fmt.Errorf("encoding hook payload: %w", err)
	}

	url := fmt.Sprintf("%s/repos/%s/%s/hooks", githubAPIBase, owner, repo)
	req, err := http.NewRequest("POST", url, &buf)
	if err != nil {
		return fmt.Errorf("creating request: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github.v3+json")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")

	resp, err := githubHTTPClient.Do(req)
	if err != nil {
		return fmt.Errorf("sending request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("GitHub API error %d: %s", resp.StatusCode, string(body))
	}

	return nil
}

// updateWebhook patches an existing repository webhook.
func (h *GitHubAppHandler) updateWebhook(token, owner, repo string, id int64, payload updateHookRequest) error {
	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(payload); err != nil {
		return fmt.Errorf("encoding hook update: %w", err)
	}

	url := fmt.Sprintf("%s/repos/%s/%s/hooks/%d", githubAPIBase, owner, repo, id)
	req, err := http.NewRequest("PATCH", url, &buf)
	if err != nil {
		return fmt.Errorf("creating request: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github.v3+json")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")

	resp, err := githubHTTPClient.Do(req)
	if err != nil {
		return fmt.Errorf("sending request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		body, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("GitHub API error %d: %s", resp.StatusCode, string(body))
	}
	return nil
}

// sameHookTarget reports whether two webhook URLs point at the same host and
// path, regardless of scheme (http/https behind a reverse proxy).
func sameHookTarget(a, b string) bool {
	ua, errA := url.Parse(a)
	ub, errB := url.Parse(b)
	if errA != nil || errB != nil || ua.Host == "" || ub.Host == "" {
		return false
	}
	return strings.EqualFold(normalizeURLHost(ua), normalizeURLHost(ub)) &&
		strings.TrimRight(ua.Path, "/") == strings.TrimRight(ub.Path, "/")
}

// normalizeURLHost lowercases the URL host and drops the scheme's default port
// so https://example.com and https://example.com:443 compare equal.
func normalizeURLHost(u *url.URL) string {
	host := strings.ToLower(u.Host)
	if strings.EqualFold(u.Scheme, "https") {
		host = strings.TrimSuffix(host, ":443")
	} else if strings.EqualFold(u.Scheme, "http") {
		host = strings.TrimSuffix(host, ":80")
	}
	return host
}

// mergeEvents returns desired followed by any existing events not in desired,
// deduplicated, so extra events a user configured are preserved while every
// event GitLens requires is present.
func mergeEvents(desired, existing []string) []string {
	out := make([]string, 0, len(desired)+len(existing))
	seen := make(map[string]bool, len(desired)+len(existing))
	for _, list := range [][]string{desired, existing} {
		for _, e := range list {
			if e == "" || seen[e] {
				continue
			}
			seen[e] = true
			out = append(out, e)
		}
	}
	return out
}

func equalStringSlices(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func (h *GitHubAppHandler) listWebhooks(token, owner, repo string) (listHooksResponse, error) {
	url := fmt.Sprintf("%s/repos/%s/%s/hooks", githubAPIBase, owner, repo)
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return nil, fmt.Errorf("creating request: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github.v3+json")
	req.Header.Set("Authorization", "Bearer "+token)

	resp, err := githubHTTPClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("sending request: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		body, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("GitHub API error %d: %s", resp.StatusCode, string(body))
	}

	var hooks listHooksResponse
	if err := json.NewDecoder(resp.Body).Decode(&hooks); err != nil {
		return nil, fmt.Errorf("decoding hooks response: %w", err)
	}
	return hooks, nil
}

// githubHTTPClient is shared by webhook registration requests; a variable so
// tests can swap it out if needed.
var githubHTTPClient = &http.Client{Timeout: 30 * time.Second}
