package handlers

import (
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
	"strconv"
	"strings"
	"time"

	"gitlens/ent"
	"gitlens/ent/repository"
	"gitlens/ent/user"
	"gitlens/internal/audit"
	"gitlens/internal/demo"
	"gitlens/internal/deploy"
	"gitlens/internal/sync"

	"github.com/gin-gonic/gin"
)

// notifier is a push channel used for deploy notifications.
// *gotify.Client and *telegram.Client satisfy it; tests inject fakes.
type notifier interface {
	Send(ctx context.Context, title, message string, priority int) error
}

// targetsProvider resolves the current deploy targets. It is called per
// release event, so label-based discovery picks up newly added containers
// without a restart.
type targetsProvider func(ctx context.Context) ([]deploy.Target, error)

type WebhookHandler struct {
	client    *ent.Client
	syncer    *sync.Syncer
	secret    string
	targetsFn targetsProvider
	deployer  deploy.Deployer
	// notifiers holds every configured push channel (Gotify, Telegram, ...).
	// Channel clients are nil-safe: calling Send on a nil client is a no-op.
	notifiers []notifier
	// commitMsgFn resolves the commit message deployed at a release tag; nil
	// falls back to the GitHub API. Tests inject a stub.
	commitMsgFn func(ctx context.Context, repo, ref string) string
}

func NewWebhookHandler(client *ent.Client, syncer *sync.Syncer, secret string) *WebhookHandler {
	return &WebhookHandler{
		client:      client,
		syncer:      syncer,
		secret:      secret,
		commitMsgFn: commitMessageForTag,
	}
}

// SetDeployer configures the deploy subsystem. Call before server starts.
// Each notifier receives every deploy notification independently.
func (h *WebhookHandler) SetDeployer(provider targetsProvider, d deploy.Deployer, ns ...notifier) {
	h.targetsFn = provider
	h.deployer = d
	h.notifiers = ns
}

// SetNotifiers swaps the push channels (e.g. after notification settings
// change in the admin panel). Empty/nil channels are silent no-ops.
func (h *WebhookHandler) SetNotifiers(ns ...notifier) {
	h.notifiers = ns
}

// notify fans a deploy notification out to every configured channel. A
// channel failure is logged and never blocks other channels or the deploy flow.
func (h *WebhookHandler) notify(ctx context.Context, title, message string, priority int) {
	for _, n := range h.notifiers {
		if n == nil {
			continue // unconfigured slot (e.g. SetDeployer(..., nil))
		}
		if err := n.Send(ctx, title, message, priority); err != nil {
			log.Printf("webhook: %T notification failed: %v", n, err)
		}
	}
}

type pushPayload struct {
	Ref        string `json:"ref"`
	Repository struct {
		ID            int64  `json:"id"`
		Name          string `json:"name"`
		FullName      string `json:"full_name"`
		HTMLURL       string `json:"html_url"`
		Description   string `json:"description"`
		Language      string `json:"language"`
		DefaultBranch string `json:"default_branch"`
		Owner         struct {
			Login string `json:"login"`
		} `json:"owner"`
	} `json:"repository"`
	Sender struct {
		Login string `json:"login"`
	} `json:"sender"`
}

type releasePayload struct {
	Action  string `json:"action"`
	Release struct {
		TagName    string `json:"tag_name"`
		Prerelease bool   `json:"prerelease"`
		Name       string `json:"name"`
		HTMLURL    string `json:"html_url"`
		Author     struct {
			Login string `json:"login"`
		} `json:"author"`
	} `json:"release"`
	Repository struct {
		FullName string `json:"full_name"`
	} `json:"repository"`
}

// releaseInfo carries the fields of a published release that we surface in
// deploy notifications.
type releaseInfo struct {
	Repo   string // GitHub "owner/repo"
	Tag    string // release tag as published, e.g. "v1.2.3"
	Name   string // release title
	Author string // publishing user's login
	URL    string // link to the release
	Kind   string // "" for releases, "package" for container image publishes
	Commit string // first line of the commit message at the tag ("" if unknown)
}

func releaseFromPayload(p releasePayload) releaseInfo {
	return releaseInfo{
		Repo:   p.Repository.FullName,
		Tag:    p.Release.TagName,
		Name:   p.Release.Name,
		Author: p.Release.Author.Login,
		URL:    p.Release.HTMLURL,
	}
}

// packagePayload is the registry_package/package webhook event, fired when a
// package is published (e.g. a container image pushed to GHCR). The payload
// shape is identical for both event names, so either key is accepted.
type packagePayload struct {
	Action string `json:"action"`
	// RegistryPackage and Package are aliases of the same payload shape.
	RegistryPackage *packageInfo `json:"registry_package"`
	Package         *packageInfo `json:"package"`
	Repository      struct {
		FullName string `json:"full_name"`
	} `json:"repository"`
}

// packageInfo is the package object common to both event names. For container
// images, package_version.version is a sha256 digest, so the pushed tag must
// come from package_version.container_metadata.tag.name instead.
type packageInfo struct {
	Name        string `json:"name"`
	PackageType string `json:"package_type"`
	Owner       struct {
		Login string `json:"login"`
	} `json:"owner"`
	HTMLURL        string `json:"html_url"`
	PackageVersion struct {
		Version           string `json:"version"`
		HTMLURL           string `json:"html_url"`
		ContainerMetadata struct {
			Tag struct {
				Name string `json:"name"`
			} `json:"tag"`
		} `json:"container_metadata"`
	} `json:"package_version"`
}

// HandlePush dispatches push and release events. It verifies the webhook
// signature when a secret is configured, then routes to the right handler.
func (h *WebhookHandler) HandlePush(c *gin.Context) {
	body, err := io.ReadAll(c.Request.Body)
	if err != nil {
		log.Printf("Webhook: error reading body: %v", err)
		c.Status(http.StatusBadRequest)
		return
	}

	if err := h.verifySignature(c, body); err != nil {
		log.Printf("Webhook: %v", err)
		audit.Record(c, h.client, audit.Event{
			ActorType: "system", ActorUsername: "github-webhook", AuthMethod: "webhook",
			Action: "webhook.github.rejected", EntityType: "webhook", Outcome: "denied",
			HTTPStatus: http.StatusUnauthorized, Summary: "GitHub webhook rejected: signature verification failed",
			Metadata: map[string]any{"provider": "github", "reason": "invalid_signature"},
		})
		c.Status(http.StatusUnauthorized)
		return
	}

	event := c.GetHeader("X-GitHub-Event")
	switch event {
	case "release":
		h.handleRelease(c, body)
	case "registry_package", "package":
		h.handlePackage(c, body)
	case "workflow_run":
		h.handleWorkflowRun(c, body)
	default:
		// Legacy behavior: treat as push event (or unknown)
		h.handlePushEvent(c, body)
	}
}

func (h *WebhookHandler) verifySignature(c *gin.Context, body []byte) error {
	if h.secret == "" {
		return nil
	}
	sig := c.GetHeader("X-Hub-Signature-256")
	if sig == "" {
		return fmt.Errorf("webhook: missing signature")
	}
	mac := hmac.New(sha256.New, []byte(h.secret))
	mac.Write(body)
	expected := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(sig), []byte(expected)) {
		return fmt.Errorf("webhook: invalid signature")
	}
	return nil
}

func (h *WebhookHandler) handlePushEvent(c *gin.Context, body []byte) {
	// If event header says "push", parse push payload.
	// For unknown events (e.g. ping), return OK silently.
	if c.GetHeader("X-GitHub-Event") != "push" {
		c.Status(http.StatusOK)
		return
	}

	var payload pushPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		log.Printf("Webhook: error parsing push payload: %v", err)
		c.Status(http.StatusBadRequest)
		return
	}

	if payload.Ref == "" || payload.Repository.ID == 0 {
		c.Status(http.StatusOK)
		return
	}

	ctx := c.Request.Context()
	repo, err := h.client.Repository.Query().
		Where(repository.GithubID(payload.Repository.ID)).
		Only(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			if repo := h.autoImportRepo(ctx, &payload); repo != nil {
				log.Printf("Webhook: auto-imported %s — syncing", repo.FullName)
				audit.Record(c, h.client, audit.Event{
					ActorType: "system", ActorUsername: "github-webhook", AuthMethod: "webhook",
					Action: "repository.auto_import", EntityType: "repository", EntityID: strconv.Itoa(repo.ID),
					Summary:  "GitHub push webhook auto-imported repository " + repo.FullName,
					Metadata: map[string]any{"repo": repo.FullName, "repo_id": repo.ID},
				})
				go h.syncer.SyncOne(context.Background(), repo)
			}
			c.Status(http.StatusOK)
			return
		}
		log.Printf("Webhook: error finding repo %d: %v", payload.Repository.ID, err)
		c.Status(http.StatusInternalServerError)
		return
	}

	log.Printf("Webhook: push to %s/%s — syncing", repo.Owner, repo.Name)
	audit.Record(c, h.client, audit.Event{
		ActorType: "system", ActorUsername: "github-webhook", AuthMethod: "webhook",
		Action: "webhook.github.push", EntityType: "repository", EntityID: strconv.Itoa(repo.ID),
		Summary:  "GitHub push webhook for " + repo.FullName + " triggered sync",
		Metadata: map[string]any{"repo": repo.FullName, "repo_id": repo.ID, "ref": payload.Ref},
	})
	go h.syncer.SyncOne(context.Background(), repo)

	c.Status(http.StatusOK)
}

// autoImportRepo creates a Repository row for a push to a repo that is not
// tracked yet. It resolves the owning user from the repository owner, the
// sender, or (for single-user instances) the only non-demo user. Returns nil
// when no owner can be determined or the row cannot be created.
func (h *WebhookHandler) autoImportRepo(ctx context.Context, payload *pushPayload) *ent.Repository {
	owner := strings.TrimSpace(payload.Repository.Owner.Login)
	name := strings.TrimSpace(payload.Repository.Name)
	if owner == "" || name == "" {
		parts := strings.SplitN(payload.Repository.FullName, "/", 2)
		if len(parts) == 2 {
			if owner == "" {
				owner = strings.TrimSpace(parts[0])
			}
			if name == "" {
				name = strings.TrimSpace(parts[1])
			}
		}
	}
	if owner == "" || name == "" {
		return nil
	}

	u, err := h.client.User.Query().Where(user.Login(owner)).Only(ctx)
	if err != nil {
		if sender := strings.TrimSpace(payload.Sender.Login); sender != "" {
			u, err = h.client.User.Query().Where(user.Login(sender)).Only(ctx)
		}
	}
	if err != nil {
		others, qErr := h.client.User.Query().
			Where(user.GithubIDNEQ(demo.GithubID)).
			All(ctx)
		if qErr != nil || len(others) != 1 {
			return nil
		}
		u = others[0]
	}

	fullName := payload.Repository.FullName
	if fullName == "" {
		fullName = owner + "/" + name
	}
	defaultBranch := payload.Repository.DefaultBranch
	if defaultBranch == "" {
		defaultBranch = strings.TrimPrefix(payload.Ref, "refs/heads/")
	}
	if defaultBranch == "" {
		defaultBranch = "main"
	}
	htmlURL := payload.Repository.HTMLURL
	if htmlURL == "" {
		htmlURL = "https://github.com/" + fullName
	}

	repo, err := h.client.Repository.Create().
		SetGithubID(payload.Repository.ID).
		SetOwner(owner).
		SetName(name).
		SetFullName(fullName).
		SetHTMLURL(htmlURL).
		SetDescription(payload.Repository.Description).
		SetLanguage(payload.Repository.Language).
		SetDefaultBranch(defaultBranch).
		SetUserID(u.ID).
		Save(ctx)
	if err != nil {
		// A concurrent webhook may have created the row first; reuse it.
		existing, qErr := h.client.Repository.Query().
			Where(repository.GithubID(payload.Repository.ID)).
			Only(ctx)
		if qErr == nil {
			return existing
		}
		log.Printf("Webhook: auto-import %s failed: %v", fullName, err)
		return nil
	}

	log.Printf("Webhook: auto-imported %s for %s", repo.FullName, u.Login)
	return repo
}

func (h *WebhookHandler) handleRelease(c *gin.Context, body []byte) {
	var payload releasePayload
	if err := json.Unmarshal(body, &payload); err != nil {
		log.Printf("Webhook: error parsing release payload: %v", err)
		c.Status(http.StatusBadRequest)
		return
	}

	// Only act on published releases
	if payload.Action != "published" {
		log.Printf("Webhook: release action=%s — ignoring", payload.Action)
		c.Status(http.StatusOK)
		return
	}

	repoFullName := payload.Repository.FullName
	tagName := payload.Release.TagName

	// No deploy targets configured — skip
	if h.deployer == nil || h.targetsFn == nil {
		log.Printf("Webhook: release for %s but no deploy targets configured", repoFullName)
		c.Status(http.StatusOK)
		return
	}

	// Resolve targets live so newly labeled containers deploy without a restart.
	targets, err := h.targetsFn(c.Request.Context())
	if err != nil {
		log.Printf("Webhook: error resolving deploy targets: %v", err)
		c.Status(http.StatusInternalServerError)
		return
	}

	// Check allowlist
	target := deploy.MatchTarget(targets, repoFullName)
	if target == nil {
		log.Printf("Webhook: release for %s — no matching deploy target", repoFullName)
		c.Status(http.StatusOK)
		return
	}

	// Prerelease check
	if payload.Release.Prerelease && !deploy.PrereleasesAllowed() {
		log.Printf("Webhook: release for %s is prerelease — skipping", repoFullName)
		c.Status(http.StatusOK)
		return
	}

	tag := deploy.NormalizeTag(tagName, target.TagStrategy)
	log.Printf("Webhook: release for %s (%s) — deploying image %s:%s", repoFullName, tagName, target.Image, tag)

	// Acknowledge immediately, deploy async
	go h.runDeploy(releaseFromPayload(payload), *target, tag)

	c.Status(http.StatusOK)
}

// handlePackage deploys when a container image is published. Unlike release
// events, this fires only after the image has actually landed in the registry,
// so the deploy always pulls the freshly published image. It is the fix for
// workflows that publish the GitHub release before pushing the image.
func (h *WebhookHandler) handlePackage(c *gin.Context, body []byte) {
	var payload packagePayload
	if err := json.Unmarshal(body, &payload); err != nil {
		log.Printf("Webhook: error parsing package payload: %v", err)
		c.Status(http.StatusBadRequest)
		return
	}

	// Only act on published packages
	if payload.Action != "published" {
		log.Printf("Webhook: package action=%s — ignoring", payload.Action)
		c.Status(http.StatusOK)
		return
	}

	pkg := payload.RegistryPackage
	if pkg == nil {
		pkg = payload.Package
	}
	if pkg == nil || !strings.EqualFold(pkg.PackageType, "container") {
		log.Printf("Webhook: package is not a container image — ignoring")
		c.Status(http.StatusOK)
		return
	}

	// For container images the pushed tag lives in container_metadata; the
	// version field is a sha256 digest, which is useless as an image tag.
	tagName := pkg.PackageVersion.ContainerMetadata.Tag.Name
	if tagName == "" {
		tagName = pkg.PackageVersion.Version
	}
	if tagName == "" || strings.HasPrefix(strings.ToLower(tagName), "sha256:") {
		log.Printf("Webhook: package for %s has no usable tag — ignoring", pkg.Name)
		c.Status(http.StatusOK)
		return
	}

	// Prefer the source repository, fall back to owner/name for packages that
	// are not linked to a repository.
	repoFullName := payload.Repository.FullName
	if repoFullName == "" {
		if pkg.Owner.Login == "" || pkg.Name == "" {
			log.Printf("Webhook: package has no repository or owner/name — ignoring")
			c.Status(http.StatusOK)
			return
		}
		repoFullName = pkg.Owner.Login + "/" + pkg.Name
	}

	// No deploy targets configured — skip
	if h.deployer == nil || h.targetsFn == nil {
		log.Printf("Webhook: package for %s but no deploy targets configured", repoFullName)
		c.Status(http.StatusOK)
		return
	}

	targets, err := h.targetsFn(c.Request.Context())
	if err != nil {
		log.Printf("Webhook: error resolving deploy targets: %v", err)
		c.Status(http.StatusInternalServerError)
		return
	}

	target := deploy.MatchTarget(targets, repoFullName)
	if target == nil {
		log.Printf("Webhook: package for %s — no matching deploy target", repoFullName)
		c.Status(http.StatusOK)
		return
	}

	// Publishing an image with several tags fires one event per tag. Only
	// react to the tag the target's strategy deploys, so a single push does
	// not trigger duplicate deploys of the same image.
	if target.TagStrategy == deploy.TagStrategyLatest && tagName != "latest" {
		log.Printf("Webhook: package for %s (tag %s) — skipping, latest strategy", repoFullName, tagName)
		c.Status(http.StatusOK)
		return
	}
	if target.TagStrategy == deploy.TagStrategyReleaseTag && tagName == "latest" {
		log.Printf("Webhook: package for %s (tag latest) — skipping, release tag strategy", repoFullName)
		c.Status(http.StatusOK)
		return
	}

	tag := deploy.NormalizeTag(tagName, target.TagStrategy)
	log.Printf("Webhook: package for %s (%s) — deploying image %s:%s", repoFullName, tagName, target.Image, tag)

	info := releaseInfo{
		Repo: repoFullName,
		Tag:  tagName,
		Kind: "package",
	}
	if pkg.PackageVersion.HTMLURL != "" {
		info.URL = pkg.PackageVersion.HTMLURL
	} else if pkg.HTMLURL != "" {
		info.URL = pkg.HTMLURL
	}

	// Acknowledge immediately, deploy async
	go h.runDeploy(info, *target, tag)

	c.Status(http.StatusOK)
}

func (h *WebhookHandler) runDeploy(release releaseInfo, target deploy.Target, imageTag string) {
	ctx := context.Background()
	_, err := h.deployer.PullAndUpdate(ctx, target, imageTag)

	subject := "release deploy"
	if release.Kind == "package" {
		subject = "image deploy"
	}
	title := fmt.Sprintf("%s %s %s", release.Repo, release.Tag, subject)

	// Resolve the deployed commit's message so the notification can reference
	// it. Fail-safe: if the lookup fails the notification still sends, just
	// without a commit line.
	if len(h.notifiers) > 0 && release.Kind == "" && release.Repo != "" && release.Tag != "" {
		release.Commit = h.commitMsgFn(ctx, release.Repo, release.Tag)
	}

	if err != nil {
		log.Printf("Deploy: %s failed: %v", release.Repo, err)
		if len(h.notifiers) > 0 {
			h.notify(ctx, title, deployMessage(release, target, imageTag, err), 5)
		}
		return
	}

	log.Printf("Deploy: %s succeeded", release.Repo)
	if len(h.notifiers) > 0 {
		h.notify(ctx, title, deployMessage(release, target, imageTag, nil), 2)
	}
}

// deployMessage renders the Gotify notification body for a deploy. It always
// mentions the release — title, tag, author, and link — plus the deployed
// commit's message (when known) and the target container and image, or the
// error when the deploy failed.
func deployMessage(release releaseInfo, target deploy.Target, imageTag string, deployErr error) string {
	var b strings.Builder

	if release.Kind == "package" {
		fmt.Fprintf(&b, "Image %s published\n", release.Tag)
	} else if release.Name != "" && release.Name != release.Tag {
		fmt.Fprintf(&b, "Release %q (%s)\n", release.Name, release.Tag)
	} else {
		fmt.Fprintf(&b, "Release %s\n", release.Tag)
	}
	if release.Author != "" {
		fmt.Fprintf(&b, "By: %s\n", release.Author)
	}
	if release.Commit != "" {
		fmt.Fprintf(&b, "Commit: %s\n", release.Commit)
	}

	if deployErr != nil {
		fmt.Fprintf(&b, "Deploy FAILED: %s -> %s:%s\nError: %v", target.Container, target.Image, imageTag, deployErr)
	} else {
		fmt.Fprintf(&b, "Container %s updated to %s:%s", target.Container, target.Image, imageTag)
	}

	if release.URL != "" {
		b.WriteString("\n")
		b.WriteString(release.URL)
	}
	return b.String()
}

// workflowRunPayload is the GitHub Actions workflow_run webhook. It fires when
// a workflow run completes, including runs triggered by pull requests and
// scheduled jobs that never produce a release.
type workflowRunPayload struct {
	Action      string `json:"action"`
	WorkflowRun struct {
		Name       string `json:"name"`
		Conclusion string `json:"conclusion"`
		Status     string `json:"status"`
		HTMLURL    string `json:"html_url"`
		HeadBranch string `json:"head_branch"`
		Event      string `json:"event"`
		Actor      struct {
			Login string `json:"login"`
		} `json:"actor"`
		PullRequests []struct {
			Number int `json:"number"`
		} `json:"pull_requests"`
	} `json:"workflow_run"`
	Repository struct {
		FullName string `json:"full_name"`
	} `json:"repository"`
}

// handleWorkflowRun notifies configured channels when a workflow fails. Only
// completed failures are forwarded: successful and cancelled runs are noise,
// and in-progress events would duplicate the final notification.
func (h *WebhookHandler) handleWorkflowRun(c *gin.Context, body []byte) {
	var payload workflowRunPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		log.Printf("Webhook: error parsing workflow_run payload: %v", err)
		c.Status(http.StatusBadRequest)
		return
	}

	if payload.Action != "completed" {
		c.Status(http.StatusOK)
		return
	}
	if payload.WorkflowRun.Conclusion != "failure" && payload.WorkflowRun.Conclusion != "timed_out" {
		c.Status(http.StatusOK)
		return
	}
	if len(h.notifiers) == 0 {
		c.Status(http.StatusOK)
		return
	}

	repo := payload.Repository.FullName
	if repo == "" {
		repo = "repository"
	}
	name := payload.WorkflowRun.Name
	if name == "" {
		name = "workflow"
	}

	title := fmt.Sprintf("%s workflow failed: %s", repo, name)
	var b strings.Builder
	fmt.Fprintf(&b, "Workflow %s finished with %s\n", name, payload.WorkflowRun.Conclusion)
	if payload.WorkflowRun.HeadBranch != "" {
		fmt.Fprintf(&b, "Branch: %s\n", payload.WorkflowRun.HeadBranch)
	}
	if len(payload.WorkflowRun.PullRequests) > 0 {
		fmt.Fprintf(&b, "Pull request: #%d\n", payload.WorkflowRun.PullRequests[0].Number)
	}
	if payload.WorkflowRun.Actor.Login != "" {
		fmt.Fprintf(&b, "Triggered by: %s\n", payload.WorkflowRun.Actor.Login)
	}
	if payload.WorkflowRun.HTMLURL != "" {
		b.WriteString(payload.WorkflowRun.HTMLURL)
	}

	h.notify(c.Request.Context(), title, strings.TrimRight(b.String(), "\n"), 5)
	c.Status(http.StatusOK)
}

// commitMessageForTag fetches the first line of the commit message at the
// given tag or ref via the GitHub API. The release webhook payload carries no
// commit message, so it is looked up when building the notification. Any
// failure (network, rate limit, private repo) returns "" — the notification is
// sent without a commit line rather than dropped.
func commitMessageForTag(ctx context.Context, repo, ref string) string {
	u := "https://api.github.com/repos/" + repo + "/commits/" + url.PathEscape(ref)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return ""
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "gitlens")

	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ""
	}

	var payload struct {
		Commit struct {
			Message string `json:"message"`
		} `json:"commit"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&payload); err != nil {
		return ""
	}

	// Only the subject line — the body is the changelog and would make the
	// notification unreadable.
	if i := strings.IndexByte(payload.Commit.Message, '\n'); i >= 0 {
		return payload.Commit.Message[:i]
	}
	return payload.Commit.Message
}
