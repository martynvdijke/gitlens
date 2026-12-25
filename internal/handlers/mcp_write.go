package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/url"
	"os"
	"strings"
	"time"

	"gitlens/ent"
	"gitlens/ent/devicetoken"
	"gitlens/ent/repository"
	"gitlens/ent/user"
	"gitlens/internal/provider"
)

const (
	mcpMaxBatchPRs          = 100
	mcpMaxSelectRepos       = 500
	mcpMaxDispatchInputs    = 10
	mcpMaxDispatchRepos     = 100
	mcpMinSyncInterval      = 1
	mcpMaxSyncInterval      = 1440
	mcpWriteDisabledMessage = "write tools are disabled; set MCP_WRITES=enabled"
)

// mcpWritesEnabled reports whether mutating MCP tools are enabled. Read at
// request time so deployments and tests can toggle MCP_WRITES without
// rebuilding the handler.
func mcpWritesEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("MCP_WRITES"))) {
	case "1", "true", "yes", "enabled":
		return true
	}
	return false
}

var mcpWriteToolNames = map[string]bool{
	"merge_pull_request":          true,
	"close_pull_request":          true,
	"rerun_pull_request_checks":   true,
	"batch_merge_pull_requests":   true,
	"batch_close_pull_requests":   true,
	"merge_passing_pull_requests": true,
	"sync_repository":             true,
	"import_all_repositories":     true,
	"select_repositories":         true,
	"remove_repository":           true,
	"renovate_all":                true,
	"rebase_renovate":             true,
	"dispatch_workflow":           true,
	"update_sync_interval":        true,
	"update_umami":                true,
	"set_eink_mode":               true,
	"update_notification_prefs":   true,
	"register_device":             true,
	"unregister_device":           true,
}

func mcpIsWriteTool(name string) bool {
	return mcpWriteToolNames[name]
}

func mcpRepoSelectorProps() map[string]any {
	return map[string]any{
		"repository": map[string]any{"type": "string", "description": "Repository full name (owner/name) or plain repository name."},
		"id":         map[string]any{"type": "integer", "minimum": 1, "description": "Repository ID (alternative to repository name)."},
	}
}

func mcpPRTargetProps() map[string]any {
	props := mcpRepoSelectorProps()
	props["pr_number"] = map[string]any{"type": "integer", "minimum": 1, "description": "Pull request number."}
	return props
}

func mcpWithProps(base map[string]any, extra map[string]any) map[string]any {
	for k, v := range extra {
		base[k] = v
	}
	return base
}

func mcpBatchPRSchema() map[string]any {
	return map[string]any{
		"type":        "array",
		"minItems":    1,
		"maxItems":    mcpMaxBatchPRs,
		"description": "Pull requests to act on. Each entry must identify an owned repository and a positive PR number.",
		"items": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"repository": map[string]any{"type": "string", "description": "Repository full name (owner/name) or plain repository name."},
				"id":         map[string]any{"type": "integer", "minimum": 1, "description": "Repository ID (alternative to repository name)."},
				"pr_number":  map[string]any{"type": "integer", "minimum": 1, "description": "Pull request number."},
			},
			"required":             []string{"pr_number"},
			"additionalProperties": false,
		},
	}
}

func mcpWriteToolDefinitions() []map[string]any {
	return []map[string]any{
		{
			"name":        "merge_pull_request",
			"description": "Merge an open pull request in one of your tracked repositories using your stored provider token.",
			"inputSchema": mcpInputSchema(mcpPRTargetProps(), "pr_number"),
		},
		{
			"name":        "close_pull_request",
			"description": "Close a pull request without merging it in one of your tracked repositories.",
			"inputSchema": mcpInputSchema(mcpPRTargetProps(), "pr_number"),
		},
		{
			"name":        "rerun_pull_request_checks",
			"description": "Re-queue failed workflow runs for the head commit of a pull request in one of your tracked repositories.",
			"inputSchema": mcpInputSchema(mcpPRTargetProps(), "pr_number"),
		},
		{
			"name":        "batch_merge_pull_requests",
			"description": "Merge multiple pull requests. Each item is checked for repository ownership before its provider call.",
			"inputSchema": mcpInputSchema(map[string]any{"pull_requests": mcpBatchPRSchema()}, "pull_requests"),
		},
		{
			"name":        "batch_close_pull_requests",
			"description": "Close multiple pull requests without merging. Each item is checked for repository ownership before its provider call.",
			"inputSchema": mcpInputSchema(map[string]any{"pull_requests": mcpBatchPRSchema()}, "pull_requests"),
		},
		{
			"name":        "merge_passing_pull_requests",
			"description": "Merge open pull requests whose stored CI build status is success and whose mergeable state is not dirty or blocked. Optionally restrict to one tracked repository; otherwise all owned repositories are considered.",
			"inputSchema": mcpInputSchema(mcpRepoSelectorProps()),
		},
		{
			"name":        "sync_repository",
			"description": "Synchronize one of your tracked repositories from its git provider now.",
			"inputSchema": mcpInputSchema(mcpRepoSelectorProps()),
		},
		{
			"name":        "import_all_repositories",
			"description": "Import every repository accessible by your stored GitHub token that is not already tracked, then schedule background syncs.",
			"inputSchema": mcpInputSchema(map[string]any{}),
		},
		{
			"name":        "select_repositories",
			"description": "Track a specific set of repositories from your git provider account by provider repository ID.",
			"inputSchema": mcpInputSchema(map[string]any{
				"github_repo_ids": map[string]any{
					"type":        "array",
					"minItems":    1,
					"maxItems":    mcpMaxSelectRepos,
					"items":       map[string]any{"type": "integer", "minimum": 1},
					"description": "Provider repository IDs to track.",
				},
			}, "github_repo_ids"),
		},
		{
			"name":        "remove_repository",
			"description": "Stop tracking one of your repositories. Removes the repository record and its synced data.",
			"inputSchema": mcpInputSchema(mcpRepoSelectorProps()),
		},
		{
			"name":        "renovate_all",
			"description": "Dispatch the renovate.yml workflow to every repository you track, using each repository's default branch.",
			"inputSchema": mcpInputSchema(map[string]any{}),
		},
		{
			"name":        "rebase_renovate",
			"description": "Trigger Renovate to rebase all open PRs by checking the rebase-all box on the Dependency Dashboard issue of one tracked repository.",
			"inputSchema": mcpInputSchema(mcpRepoSelectorProps()),
		},
		{
			"name":        "dispatch_workflow",
			"description": "Dispatch a workflow_dispatch event to one or more tracked repositories.",
			"inputSchema": mcpInputSchema(map[string]any{
				"workflow":   map[string]any{"type": "string", "minLength": 1, "description": "Workflow file name (for example renovate.yml) or numeric workflow ID."},
				"ref":        map[string]any{"type": "string", "description": "Git ref to run the workflow on. Defaults to each repository's default branch."},
				"inputs":     map[string]any{"type": "object", "description": "Optional workflow_dispatch inputs: up to 10 string, number or boolean values."},
				"repository": map[string]any{"type": "string", "description": "Repository full name (owner/name) or plain repository name."},
				"id":         map[string]any{"type": "integer", "minimum": 1, "description": "Repository ID (alternative to repository name)."},
				"repo_ids": map[string]any{
					"type":        "array",
					"minItems":    1,
					"maxItems":    mcpMaxDispatchRepos,
					"items":       map[string]any{"type": "integer", "minimum": 1},
					"description": "Repository IDs to dispatch to (alternative to repository/id).",
				},
			}, "workflow"),
		},
		{
			"name":        "update_sync_interval",
			"description": "Update how often your tracked repositories are synchronized.",
			"inputSchema": mcpInputSchema(map[string]any{
				"minutes": map[string]any{"type": "integer", "minimum": mcpMinSyncInterval, "maximum": mcpMaxSyncInterval, "description": "Sync interval in minutes (1-1440)."},
			}, "minutes"),
		},
		{
			"name":        "update_umami",
			"description": "Set or clear your personal Umami analytics configuration. Provide both values, or empty strings for both to clear.",
			"inputSchema": mcpInputSchema(map[string]any{
				"umami_url":     map[string]any{"type": "string", "description": "Umami instance URL, or empty to clear."},
				"umami_site_id": map[string]any{"type": "string", "description": "Umami site ID, or empty to clear."},
			}, "umami_url", "umami_site_id"),
		},
		{
			"name":        "set_eink_mode",
			"description": "Enable or disable e-ink mode for your account.",
			"inputSchema": mcpInputSchema(map[string]any{
				"enabled": map[string]any{"type": "boolean", "description": "Whether e-ink mode is enabled."},
			}, "enabled"),
		},
		{
			"name":        "update_notification_prefs",
			"description": "Update one or more of your notification preferences.",
			"inputSchema": mcpInputSchema(map[string]any{
				"notifications_enabled":   map[string]any{"type": "boolean", "description": "Enable push notifications."},
				"notify_web":              map[string]any{"type": "boolean", "description": "Notify on web."},
				"notify_android":          map[string]any{"type": "boolean", "description": "Notify on Android."},
				"notify_release":          map[string]any{"type": "boolean", "description": "Notify on releases."},
				"notify_pr_merge":         map[string]any{"type": "boolean", "description": "Notify on PR merges."},
				"notify_workflow_failure": map[string]any{"type": "boolean", "description": "Notify on workflow failures."},
			}),
		},
		{
			"name":        "register_device",
			"description": "Register or refresh an FCM push notification device token for your account.",
			"inputSchema": mcpInputSchema(map[string]any{
				"token":    map[string]any{"type": "string", "minLength": 1, "description": "FCM registration token."},
				"platform": map[string]any{"type": "string", "enum": []string{"android", "web"}, "description": "Device platform: android or web."},
			}, "token", "platform"),
		},
		{
			"name":        "unregister_device",
			"description": "Remove one of your own registered push notification device tokens.",
			"inputSchema": mcpInputSchema(map[string]any{
				"token": map[string]any{"type": "string", "minLength": 1, "description": "FCM registration token to remove."},
			}, "token"),
		},
	}
}

// decodeMCPWriteArgs decodes write-tool arguments strictly, rejecting unknown
// fields and trailing JSON values.
func decodeMCPWriteArgs(raw json.RawMessage, dst any) error {
	if len(raw) == 0 || strings.TrimSpace(string(raw)) == "null" {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("invalid tool arguments: %v", err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return fmt.Errorf("invalid tool arguments: unexpected trailing data")
	}
	return nil
}

func (h *MCPHandler) callWriteTool(ctx context.Context, userID int64, name string, rawArgs json.RawMessage) (any, error) {
	switch name {
	case "merge_pull_request":
		return h.writeMergePullRequest(ctx, userID, rawArgs)
	case "close_pull_request":
		return h.writeClosePullRequest(ctx, userID, rawArgs)
	case "rerun_pull_request_checks":
		return h.writeRerunPullRequestChecks(ctx, userID, rawArgs)
	case "batch_merge_pull_requests":
		return h.writeBatchPRs(ctx, userID, rawArgs, true)
	case "batch_close_pull_requests":
		return h.writeBatchPRs(ctx, userID, rawArgs, false)
	case "merge_passing_pull_requests":
		return h.writeMergePassingPullRequests(ctx, userID, rawArgs)
	case "sync_repository":
		return h.writeSyncRepository(ctx, userID, rawArgs)
	case "import_all_repositories":
		return h.writeImportAllRepositories(ctx, userID, rawArgs)
	case "select_repositories":
		return h.writeSelectRepositories(ctx, userID, rawArgs)
	case "remove_repository":
		return h.writeRemoveRepository(ctx, userID, rawArgs)
	case "renovate_all":
		return h.writeRenovateAll(ctx, userID, rawArgs)
	case "rebase_renovate":
		return h.writeRebaseRenovate(ctx, userID, rawArgs)
	case "dispatch_workflow":
		return h.writeDispatchWorkflow(ctx, userID, rawArgs)
	case "update_sync_interval":
		return h.writeUpdateSyncInterval(ctx, userID, rawArgs)
	case "update_umami":
		return h.writeUpdateUmami(ctx, userID, rawArgs)
	case "set_eink_mode":
		return h.writeSetEinkMode(ctx, userID, rawArgs)
	case "update_notification_prefs":
		return h.writeUpdateNotificationPrefs(ctx, userID, rawArgs)
	case "register_device":
		return h.writeRegisterDevice(ctx, userID, rawArgs)
	case "unregister_device":
		return h.writeUnregisterDevice(ctx, userID, rawArgs)
	default:
		return nil, fmt.Errorf("unknown tool: %s", name)
	}
}

// ---- shared write helpers ----

func (h *MCPHandler) writeUser(ctx context.Context, userID int64) (*ent.User, error) {
	u, err := h.client.User.Get(ctx, int(userID))
	if err != nil {
		return nil, fmt.Errorf("user not found")
	}
	return u, nil
}

func (h *MCPHandler) mcpProviderFor(u *ent.User, r *ent.Repository) (provider.Provider, string, error) {
	if h.syncer == nil {
		return nil, "", fmt.Errorf("write operations are not configured")
	}
	p, token := h.syncer.ProviderFor(u, r)
	if p == nil {
		return nil, "", fmt.Errorf("no provider is configured for this repository")
	}
	if strings.TrimSpace(token) == "" || strings.EqualFold(strings.TrimSpace(token), "oidc") {
		return nil, "", fmt.Errorf("no provider token is stored for this repository")
	}
	return p, token, nil
}

func (h *MCPHandler) resolveWriteRepo(ctx context.Context, userID int64, identifier string, id int) (*ent.Repository, error) {
	r, err := h.findOwnedRepository(ctx, userID, identifier, id)
	if err != nil {
		return nil, err
	}
	return r, nil
}

type mcpPRTarget struct {
	Repository string `json:"repository"`
	ID         int    `json:"id"`
	PRNumber   int    `json:"pr_number"`
}

func mcpPRTargetArgs(raw json.RawMessage, dst *mcpPRTarget) error {
	if err := decodeMCPWriteArgs(raw, dst); err != nil {
		return err
	}
	if dst.PRNumber <= 0 {
		return fmt.Errorf("pr_number must be a positive integer")
	}
	return nil
}

func mcpDecodePRTargets(raw json.RawMessage) ([]mcpPRTarget, error) {
	var req struct {
		PullRequests []mcpPRTarget `json:"pull_requests"`
	}
	if err := decodeMCPWriteArgs(raw, &req); err != nil {
		return nil, err
	}
	if len(req.PullRequests) == 0 {
		return nil, fmt.Errorf("pull_requests must contain at least one item")
	}
	if len(req.PullRequests) > mcpMaxBatchPRs {
		return nil, fmt.Errorf("pull_requests supports at most %d items", mcpMaxBatchPRs)
	}
	for i := range req.PullRequests {
		item := &req.PullRequests[i]
		if item.PRNumber <= 0 {
			return nil, fmt.Errorf("pull_requests[%d].pr_number must be a positive integer", i)
		}
		if item.ID <= 0 && strings.TrimSpace(item.Repository) == "" {
			return nil, fmt.Errorf("pull_requests[%d]: provide either repository (owner/name) or id", i)
		}
	}
	return req.PullRequests, nil
}

func mcpMergeOne(ctx context.Context, p provider.Provider, token string, r *ent.Repository, prNumber int) (bool, string, error) {
	return p.MergePullRequest(ctx, token, r.Owner, r.Name, prNumber)
}

// ---- pull request tools ----

func (h *MCPHandler) writeMergePullRequest(ctx context.Context, userID int64, rawArgs json.RawMessage) (any, error) {
	var args mcpPRTarget
	if err := mcpPRTargetArgs(rawArgs, &args); err != nil {
		return nil, err
	}
	r, err := h.resolveWriteRepo(ctx, userID, args.Repository, args.ID)
	if err != nil {
		return nil, err
	}
	u, err := h.writeUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	p, token, err := h.mcpProviderFor(u, r)
	if err != nil {
		return nil, err
	}
	merged, msg, err := mcpMergeOne(ctx, p, token, r, args.PRNumber)
	if err != nil {
		log.Printf("mcp: merge_pull_request #%d %s: %v", args.PRNumber, r.FullName, err)
		return nil, fmt.Errorf("failed to merge #%d: %s", args.PRNumber, friendlyMergeError(err))
	}
	if !merged {
		if strings.TrimSpace(msg) == "" {
			msg = "the provider refused the merge"
		}
		return nil, fmt.Errorf("merge failed for #%d: %s", args.PRNumber, msg)
	}
	if h.syncer != nil {
		h.syncer.SyncOneBackground(r)
	}
	return map[string]any{
		"ok":         true,
		"repository": r.FullName,
		"pr_number":  args.PRNumber,
		"message":    fmt.Sprintf("PR #%d merged successfully", args.PRNumber),
	}, nil
}

func (h *MCPHandler) writeClosePullRequest(ctx context.Context, userID int64, rawArgs json.RawMessage) (any, error) {
	var args mcpPRTarget
	if err := mcpPRTargetArgs(rawArgs, &args); err != nil {
		return nil, err
	}
	r, err := h.resolveWriteRepo(ctx, userID, args.Repository, args.ID)
	if err != nil {
		return nil, err
	}
	u, err := h.writeUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	p, token, err := h.mcpProviderFor(u, r)
	if err != nil {
		return nil, err
	}
	if err := p.ClosePullRequest(ctx, token, r.Owner, r.Name, args.PRNumber); err != nil {
		log.Printf("mcp: close_pull_request #%d %s: %v", args.PRNumber, r.FullName, err)
		return nil, fmt.Errorf("failed to close #%d: %s", args.PRNumber, friendlyMergeError(err))
	}
	if h.syncer != nil {
		h.syncer.SyncOneBackground(r)
	}
	return map[string]any{
		"ok":         true,
		"repository": r.FullName,
		"pr_number":  args.PRNumber,
		"message":    fmt.Sprintf("PR #%d closed", args.PRNumber),
	}, nil
}

func (h *MCPHandler) writeRerunPullRequestChecks(ctx context.Context, userID int64, rawArgs json.RawMessage) (any, error) {
	var args mcpPRTarget
	if err := mcpPRTargetArgs(rawArgs, &args); err != nil {
		return nil, err
	}
	r, err := h.resolveWriteRepo(ctx, userID, args.Repository, args.ID)
	if err != nil {
		return nil, err
	}
	u, err := h.writeUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	p, token, err := h.mcpProviderFor(u, r)
	if err != nil {
		return nil, err
	}
	count, err := p.RerunFailedWorkflowRuns(ctx, token, r.Owner, r.Name, args.PRNumber)
	if err != nil {
		if errors.Is(err, provider.ErrUnsupported) {
			return nil, fmt.Errorf("re-running builds is not supported for this provider")
		}
		log.Printf("mcp: rerun_pull_request_checks #%d %s: %v", args.PRNumber, r.FullName, err)
		return nil, fmt.Errorf("failed to re-run builds for #%d: %s", args.PRNumber, friendlyRerunError(err))
	}
	if count == 0 {
		return nil, fmt.Errorf("no failed builds found for #%d", args.PRNumber)
	}
	if h.syncer != nil {
		h.syncer.SyncOneBackground(r)
	}
	return map[string]any{
		"ok":         true,
		"repository": r.FullName,
		"pr_number":  args.PRNumber,
		"count":      count,
		"message":    fmt.Sprintf("Re-queued %d failed build(s) for #%d", count, args.PRNumber),
	}, nil
}

func (h *MCPHandler) writeBatchPRs(ctx context.Context, userID int64, rawArgs json.RawMessage, merge bool) (any, error) {
	items, err := mcpDecodePRTargets(rawArgs)
	if err != nil {
		return nil, err
	}
	u, err := h.writeUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	var succeeded []string
	var failed []string
	affected := make(map[int]*ent.Repository)
	for _, item := range items {
		r, err := h.resolveWriteRepo(ctx, userID, item.Repository, item.ID)
		if err != nil {
			failed = append(failed, fmt.Sprintf("#%d (repository not found)", item.PRNumber))
			continue
		}
		p, token, err := h.mcpProviderFor(u, r)
		if err != nil {
			failed = append(failed, fmt.Sprintf("#%d (%s)", item.PRNumber, err.Error()))
			continue
		}
		if merge {
			ok, msg, err := mcpMergeOne(ctx, p, token, r, item.PRNumber)
			if err != nil || !ok {
				reason := msg
				if err != nil {
					reason = friendlyMergeError(err)
				}
				if strings.TrimSpace(reason) == "" {
					reason = "merge failed"
				}
				failed = append(failed, fmt.Sprintf("#%d (%s: %s)", item.PRNumber, r.FullName, reason))
				continue
			}
			succeeded = append(succeeded, fmt.Sprintf("#%d (%s)", item.PRNumber, r.FullName))
		} else {
			if err := p.ClosePullRequest(ctx, token, r.Owner, r.Name, item.PRNumber); err != nil {
				failed = append(failed, fmt.Sprintf("#%d (%s: %s)", item.PRNumber, r.FullName, friendlyMergeError(err)))
				continue
			}
			succeeded = append(succeeded, fmt.Sprintf("#%d (%s)", item.PRNumber, r.FullName))
		}
		affected[r.ID] = r
	}
	if h.syncer != nil {
		for _, r := range affected {
			h.syncer.SyncOneBackground(r)
		}
	}
	if succeeded == nil {
		succeeded = []string{}
	}
	if failed == nil {
		failed = []string{}
	}
	verb := "Merged"
	key := "merged"
	if !merge {
		verb = "Closed"
		key = "closed"
	}
	out := map[string]any{
		"ok":      len(failed) == 0,
		"message": fmt.Sprintf("%s %d/%d", verb, len(succeeded), len(items)),
		key:       succeeded,
		"failed":  failed,
		"total":   len(items),
	}
	return out, nil
}

func (h *MCPHandler) writeMergePassingPullRequests(ctx context.Context, userID int64, rawArgs json.RawMessage) (any, error) {
	var args struct {
		Repository string `json:"repository"`
		ID         int    `json:"id"`
	}
	if err := decodeMCPWriteArgs(rawArgs, &args); err != nil {
		return nil, err
	}
	u, err := h.writeUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	var repos []*ent.Repository
	if args.ID > 0 || strings.TrimSpace(args.Repository) != "" {
		r, err := h.resolveWriteRepo(ctx, userID, args.Repository, args.ID)
		if err != nil {
			return nil, err
		}
		repos = []*ent.Repository{r}
	} else {
		repos, err = h.ownedRepositories(ctx, userID)
		if err != nil {
			return nil, fmt.Errorf("failed to query repositories")
		}
	}
	type passingPR struct {
		repo *ent.Repository
		num  int
	}
	var passing []passingPR
	for _, r := range repos {
		for _, pr := range mcpDecodePRs(r) {
			if pr.BuildStatus != "success" {
				continue
			}
			if pr.MergeableState == "dirty" || pr.MergeableState == "blocked" {
				continue
			}
			passing = append(passing, passingPR{repo: r, num: pr.Number})
		}
	}
	if len(passing) == 0 {
		return nil, fmt.Errorf("no passing pull requests to merge")
	}
	var merged []string
	var failed []string
	affected := make(map[int]*ent.Repository)
	for _, item := range passing {
		r := item.repo
		p, token, err := h.mcpProviderFor(u, r)
		if err != nil {
			failed = append(failed, fmt.Sprintf("#%d (%s: %s)", item.num, r.FullName, err.Error()))
			continue
		}
		ok, msg, err := mcpMergeOne(ctx, p, token, r, item.num)
		if err != nil || !ok {
			reason := msg
			if err != nil {
				reason = friendlyMergeError(err)
			}
			if strings.TrimSpace(reason) == "" {
				reason = "merge failed"
			}
			failed = append(failed, fmt.Sprintf("#%d (%s: %s)", item.num, r.FullName, reason))
			continue
		}
		merged = append(merged, fmt.Sprintf("#%d (%s)", item.num, r.FullName))
		affected[r.ID] = r
	}
	if h.syncer != nil {
		for _, r := range affected {
			h.syncer.SyncOneBackground(r)
		}
	}
	if merged == nil {
		merged = []string{}
	}
	if failed == nil {
		failed = []string{}
	}
	return map[string]any{
		"ok":      len(failed) == 0,
		"message": fmt.Sprintf("Merged %d/%d passing", len(merged), len(passing)),
		"merged":  merged,
		"failed":  failed,
		"total":   len(passing),
	}, nil
}

// ---- repository tools ----

func (h *MCPHandler) writeSyncRepository(ctx context.Context, userID int64, rawArgs json.RawMessage) (any, error) {
	var args struct {
		Repository string `json:"repository"`
		ID         int    `json:"id"`
	}
	if err := decodeMCPWriteArgs(rawArgs, &args); err != nil {
		return nil, err
	}
	r, err := h.resolveWriteRepo(ctx, userID, args.Repository, args.ID)
	if err != nil {
		return nil, err
	}
	if h.syncer == nil {
		return nil, fmt.Errorf("write operations are not configured")
	}
	r = h.syncer.SyncOne(ctx, r)
	return map[string]any{
		"ok":         true,
		"repository": toRepoJSON(r),
	}, nil
}

func (h *MCPHandler) requireGitHubToken(u *ent.User) (string, error) {
	token := strings.TrimSpace(u.AccessToken)
	if token == "" || strings.EqualFold(token, "oidc") {
		return "", fmt.Errorf("add a GitHub personal access token in Settings first")
	}
	return token, nil
}

func (h *MCPHandler) writeImportAllRepositories(ctx context.Context, userID int64, rawArgs json.RawMessage) (any, error) {
	var args struct{}
	if err := decodeMCPWriteArgs(rawArgs, &args); err != nil {
		return nil, err
	}
	if h.gh == nil {
		return nil, fmt.Errorf("write operations are not configured")
	}
	u, err := h.writeUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	token, err := h.requireGitHubToken(u)
	if err != nil {
		return nil, err
	}
	ghRepos, err := h.gh.ListRepositories(token)
	if err != nil {
		log.Printf("mcp: import_all_repositories: %v", err)
		return nil, fmt.Errorf("failed to fetch repositories from GitHub")
	}
	added := make([]mcpRepoSummary, 0)
	skipped := 0
	for _, r := range ghRepos {
		exists, err := h.client.Repository.Query().
			Where(
				repository.HasUserWith(user.ID(u.ID)),
				repository.GithubID(r.ID),
			).
			Exist(ctx)
		if err != nil {
			log.Printf("mcp: import_all_repositories existence %s: %v", r.FullName, err)
			continue
		}
		if exists {
			skipped++
			continue
		}
		repo, err := h.client.Repository.Create().
			SetGithubID(r.ID).
			SetOwner(r.Owner).
			SetName(r.Name).
			SetFullName(r.FullName).
			SetDescription(r.Description).
			SetHTMLURL(r.HTMLURL).
			SetLanguage(r.Language).
			SetDefaultBranch(r.DefaultBranch).
			SetUserID(u.ID).
			Save(ctx)
		if err != nil {
			log.Printf("mcp: import_all_repositories create %s: %v", r.FullName, err)
			continue
		}
		added = append(added, toMCPRepoSummary(repo))
		if h.syncer != nil {
			h.syncer.SyncOneBackground(repo)
		}
	}
	return map[string]any{
		"ok":               true,
		"added":            added,
		"added_count":      len(added),
		"skipped_existing": skipped,
	}, nil
}

func (h *MCPHandler) writeSelectRepositories(ctx context.Context, userID int64, rawArgs json.RawMessage) (any, error) {
	var args struct {
		GithubRepoIDs []int64 `json:"github_repo_ids"`
	}
	if err := decodeMCPWriteArgs(rawArgs, &args); err != nil {
		return nil, err
	}
	if len(args.GithubRepoIDs) == 0 {
		return nil, fmt.Errorf("github_repo_ids must contain at least one repository ID")
	}
	if len(args.GithubRepoIDs) > mcpMaxSelectRepos {
		return nil, fmt.Errorf("github_repo_ids supports at most %d items", mcpMaxSelectRepos)
	}
	seen := make(map[int64]bool, len(args.GithubRepoIDs))
	requested := make([]int64, 0, len(args.GithubRepoIDs))
	for _, id := range args.GithubRepoIDs {
		if id <= 0 {
			return nil, fmt.Errorf("github_repo_ids must contain only positive integers")
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		requested = append(requested, id)
	}
	if h.gh == nil {
		return nil, fmt.Errorf("write operations are not configured")
	}
	u, err := h.writeUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	token, err := h.requireGitHubToken(u)
	if err != nil {
		return nil, err
	}
	ghRepos, err := h.gh.ListRepositories(token)
	if err != nil {
		log.Printf("mcp: select_repositories: %v", err)
		return nil, fmt.Errorf("failed to fetch repositories from GitHub")
	}
	available := make(map[int64]bool, len(ghRepos))
	for _, r := range ghRepos {
		available[r.ID] = true
	}
	for _, id := range requested {
		if !available[id] {
			return nil, fmt.Errorf("repository with provider id %d was not found in your account", id)
		}
	}
	added := make([]mcpRepoSummary, 0)
	skipped := 0
	for _, r := range ghRepos {
		if !seen[r.ID] {
			continue
		}
		exists, err := h.client.Repository.Query().
			Where(
				repository.HasUserWith(user.ID(u.ID)),
				repository.GithubID(r.ID),
			).
			Exist(ctx)
		if err != nil {
			log.Printf("mcp: select_repositories existence %s: %v", r.FullName, err)
			continue
		}
		if exists {
			skipped++
			continue
		}
		repo, err := h.client.Repository.Create().
			SetGithubID(r.ID).
			SetOwner(r.Owner).
			SetName(r.Name).
			SetFullName(r.FullName).
			SetDescription(r.Description).
			SetHTMLURL(r.HTMLURL).
			SetLanguage(r.Language).
			SetDefaultBranch(r.DefaultBranch).
			SetUserID(u.ID).
			Save(ctx)
		if err != nil {
			log.Printf("mcp: select_repositories create %s: %v", r.FullName, err)
			continue
		}
		added = append(added, toMCPRepoSummary(repo))
		if h.syncer != nil {
			h.syncer.SyncOneBackground(repo)
		}
	}
	return map[string]any{
		"ok":               true,
		"added":            added,
		"added_count":      len(added),
		"skipped_existing": skipped,
	}, nil
}

func (h *MCPHandler) writeRemoveRepository(ctx context.Context, userID int64, rawArgs json.RawMessage) (any, error) {
	var args struct {
		Repository string `json:"repository"`
		ID         int    `json:"id"`
	}
	if err := decodeMCPWriteArgs(rawArgs, &args); err != nil {
		return nil, err
	}
	r, err := h.resolveWriteRepo(ctx, userID, args.Repository, args.ID)
	if err != nil {
		return nil, err
	}
	n, err := h.client.Repository.Delete().
		Where(
			repository.ID(r.ID),
			repository.HasUserWith(user.ID(int(userID))),
		).
		Exec(ctx)
	if err != nil {
		log.Printf("mcp: remove_repository %d: %v", r.ID, err)
		return nil, fmt.Errorf("failed to remove repository")
	}
	if n == 0 {
		return nil, fmt.Errorf("repository %q not found", r.FullName)
	}
	return map[string]any{
		"ok":         true,
		"removed":    r.FullName,
		"removed_id": r.ID,
	}, nil
}

func mcpDispatchResults(data workflowDispatchResultsData) map[string]any {
	results := make([]map[string]any, 0, len(data.Results))
	for _, r := range data.Results {
		results = append(results, map[string]any{
			"full_name": r.FullName,
			"provider":  r.Provider,
			"ref":       r.Ref,
			"status":    r.Status,
			"message":   r.Message,
		})
	}
	return map[string]any{
		"results":   results,
		"total":     data.Total,
		"succeeded": data.Succeeded,
		"failed":    data.Failed,
		"skipped":   data.Skipped,
	}
}

func (h *MCPHandler) writeRenovateAll(ctx context.Context, userID int64, rawArgs json.RawMessage) (any, error) {
	var args struct{}
	if err := decodeMCPWriteArgs(rawArgs, &args); err != nil {
		return nil, err
	}
	if h.syncer == nil {
		return nil, fmt.Errorf("write operations are not configured")
	}
	repos, err := h.ownedRepositories(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("failed to query repositories")
	}
	if len(repos) == 0 {
		return nil, fmt.Errorf("no tracked repositories; import repositories first")
	}
	u, err := h.writeUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	data := dispatchWorkflowWithSyncer(ctx, h.syncer, u, repos, "renovate.yml", "", nil)
	return mcpDispatchResults(data), nil
}

func (h *MCPHandler) writeRebaseRenovate(ctx context.Context, userID int64, rawArgs json.RawMessage) (any, error) {
	var args struct {
		Repository string `json:"repository"`
		ID         int    `json:"id"`
	}
	if err := decodeMCPWriteArgs(rawArgs, &args); err != nil {
		return nil, err
	}
	if h.gh == nil {
		return nil, fmt.Errorf("write operations are not configured")
	}
	r, err := h.resolveWriteRepo(ctx, userID, args.Repository, args.ID)
	if err != nil {
		return nil, err
	}
	u, err := h.writeUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	token, err := h.requireGitHubToken(u)
	if err != nil {
		return nil, err
	}
	if err := h.gh.RebaseAllOpenPRs(token, r.Owner, r.Name); err != nil {
		log.Printf("mcp: rebase_renovate %s: %v", r.FullName, err)
		return nil, fmt.Errorf("failed to trigger Renovate rebase for %s", r.FullName)
	}
	return map[string]any{
		"ok":         true,
		"repository": r.FullName,
		"message":    fmt.Sprintf("Renovate rebase-all triggered successfully for %s!", r.FullName),
	}, nil
}

func mcpValidateDispatchInputs(inputs map[string]any) (map[string]any, error) {
	if len(inputs) == 0 {
		return nil, nil
	}
	if len(inputs) > mcpMaxDispatchInputs {
		return nil, fmt.Errorf("GitHub accepts at most %d workflow inputs", mcpMaxDispatchInputs)
	}
	for key, value := range inputs {
		if strings.TrimSpace(key) == "" {
			return nil, fmt.Errorf("input names cannot be empty")
		}
		switch value.(type) {
		case string, bool, float64:
		default:
			return nil, fmt.Errorf("input %q must be a string, number, or boolean", key)
		}
	}
	return inputs, nil
}

func (h *MCPHandler) writeDispatchWorkflow(ctx context.Context, userID int64, rawArgs json.RawMessage) (any, error) {
	var args struct {
		Workflow   string         `json:"workflow"`
		Ref        string         `json:"ref"`
		Inputs     map[string]any `json:"inputs"`
		Repository string         `json:"repository"`
		ID         int            `json:"id"`
		RepoIDs    []int          `json:"repo_ids"`
	}
	if err := decodeMCPWriteArgs(rawArgs, &args); err != nil {
		return nil, err
	}
	workflowFile, err := normalizeWorkflowID(args.Workflow)
	if err != nil {
		return nil, err
	}
	inputs, err := mcpValidateDispatchInputs(args.Inputs)
	if err != nil {
		return nil, err
	}
	if h.syncer == nil {
		return nil, fmt.Errorf("write operations are not configured")
	}
	hasSelector := args.ID > 0 || strings.TrimSpace(args.Repository) != ""
	if hasSelector && len(args.RepoIDs) > 0 {
		return nil, fmt.Errorf("provide either repository/id or repo_ids, not both")
	}
	if len(args.RepoIDs) > mcpMaxDispatchRepos {
		return nil, fmt.Errorf("repo_ids supports at most %d items", mcpMaxDispatchRepos)
	}
	var repos []*ent.Repository
	if hasSelector {
		r, err := h.resolveWriteRepo(ctx, userID, args.Repository, args.ID)
		if err != nil {
			return nil, err
		}
		repos = []*ent.Repository{r}
	} else if len(args.RepoIDs) > 0 {
		for _, id := range args.RepoIDs {
			if id <= 0 {
				return nil, fmt.Errorf("repo_ids must contain only positive integers")
			}
		}
		ids := uniqueInts(args.RepoIDs)
		found, err := h.client.Repository.Query().
			Where(
				repository.IDIn(ids...),
				repository.HasUserWith(user.ID(int(userID))),
			).
			All(ctx)
		if err != nil {
			return nil, fmt.Errorf("failed to query repositories")
		}
		if len(found) != len(ids) {
			return nil, fmt.Errorf("one or more selected repositories were not found")
		}
		byID := make(map[int]*ent.Repository, len(found))
		for _, r := range found {
			byID[r.ID] = r
		}
		for _, id := range ids {
			repos = append(repos, byID[id])
		}
	} else {
		return nil, fmt.Errorf("provide repository, id, or repo_ids")
	}
	u, err := h.writeUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	data := dispatchWorkflowWithSyncer(ctx, h.syncer, u, repos, workflowFile, strings.TrimSpace(args.Ref), inputs)
	return mcpDispatchResults(data), nil
}

// ---- user settings & notification tools ----

func (h *MCPHandler) writeUpdateSyncInterval(ctx context.Context, userID int64, rawArgs json.RawMessage) (any, error) {
	var args struct {
		Minutes *int `json:"minutes"`
	}
	if err := decodeMCPWriteArgs(rawArgs, &args); err != nil {
		return nil, err
	}
	if args.Minutes == nil {
		return nil, fmt.Errorf("minutes is required")
	}
	minutes := *args.Minutes
	if minutes < mcpMinSyncInterval || minutes > mcpMaxSyncInterval {
		return nil, fmt.Errorf("minutes must be between %d and %d", mcpMinSyncInterval, mcpMaxSyncInterval)
	}
	if _, err := h.writeUser(ctx, userID); err != nil {
		return nil, err
	}
	if _, err := h.client.User.UpdateOneID(int(userID)).SetSyncIntervalMinutes(minutes).Save(ctx); err != nil {
		log.Printf("mcp: update_sync_interval: %v", err)
		return nil, fmt.Errorf("failed to update sync interval")
	}
	return map[string]any{
		"ok":                    true,
		"sync_interval_minutes": minutes,
	}, nil
}

func (h *MCPHandler) writeUpdateUmami(ctx context.Context, userID int64, rawArgs json.RawMessage) (any, error) {
	var args struct {
		UmamiURL    *string `json:"umami_url"`
		UmamiSiteID *string `json:"umami_site_id"`
	}
	if err := decodeMCPWriteArgs(rawArgs, &args); err != nil {
		return nil, err
	}
	if args.UmamiURL == nil || args.UmamiSiteID == nil {
		return nil, fmt.Errorf("umami_url and umami_site_id are required (use empty strings for both to clear)")
	}
	umamiURL := strings.TrimSpace(*args.UmamiURL)
	umamiSiteID := strings.TrimSpace(*args.UmamiSiteID)
	if umamiURL == "" && umamiSiteID == "" {
		if _, err := h.writeUser(ctx, userID); err != nil {
			return nil, err
		}
		if _, err := h.client.User.UpdateOneID(int(userID)).
			ClearUmamiURL().
			ClearUmamiSiteID().
			Save(ctx); err != nil {
			log.Printf("mcp: update_umami clear: %v", err)
			return nil, fmt.Errorf("failed to clear Umami configuration")
		}
		return map[string]any{"ok": true, "umami_enabled": false}, nil
	}
	if umamiURL == "" || umamiSiteID == "" {
		return nil, fmt.Errorf("both umami_url and umami_site_id are required to enable analytics")
	}
	parsed, err := url.ParseRequestURI(umamiURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return nil, fmt.Errorf("umami_url must be a valid http(s) URL")
	}
	if _, err := h.writeUser(ctx, userID); err != nil {
		return nil, err
	}
	if _, err := h.client.User.UpdateOneID(int(userID)).
		SetUmamiURL(umamiURL).
		SetUmamiSiteID(umamiSiteID).
		Save(ctx); err != nil {
		log.Printf("mcp: update_umami: %v", err)
		return nil, fmt.Errorf("failed to update Umami configuration")
	}
	return map[string]any{
		"ok":            true,
		"umami_enabled": true,
		"umami_url":     umamiURL,
		"umami_site_id": umamiSiteID,
	}, nil
}

func (h *MCPHandler) writeSetEinkMode(ctx context.Context, userID int64, rawArgs json.RawMessage) (any, error) {
	var args struct {
		Enabled *bool `json:"enabled"`
	}
	if err := decodeMCPWriteArgs(rawArgs, &args); err != nil {
		return nil, err
	}
	if args.Enabled == nil {
		return nil, fmt.Errorf("enabled is required")
	}
	if _, err := h.writeUser(ctx, userID); err != nil {
		return nil, err
	}
	if _, err := h.client.User.UpdateOneID(int(userID)).SetEinkMode(*args.Enabled).Save(ctx); err != nil {
		log.Printf("mcp: set_eink_mode: %v", err)
		return nil, fmt.Errorf("failed to update e-ink mode")
	}
	return map[string]any{"ok": true, "eink_mode": *args.Enabled}, nil
}

func (h *MCPHandler) writeUpdateNotificationPrefs(ctx context.Context, userID int64, rawArgs json.RawMessage) (any, error) {
	var req prefsUpdate
	if err := decodeMCPWriteArgs(rawArgs, &req); err != nil {
		return nil, err
	}
	if _, err := h.writeUser(ctx, userID); err != nil {
		return nil, err
	}
	upd := h.client.User.UpdateOneID(int(userID))
	changed := 0
	if req.NotificationsEnabled != nil {
		upd = upd.SetNotificationsEnabled(*req.NotificationsEnabled)
		changed++
	}
	if req.NotifyWeb != nil {
		upd = upd.SetNotifyWeb(*req.NotifyWeb)
		changed++
	}
	if req.NotifyAndroid != nil {
		upd = upd.SetNotifyAndroid(*req.NotifyAndroid)
		changed++
	}
	if req.NotifyRelease != nil {
		upd = upd.SetNotifyRelease(*req.NotifyRelease)
		changed++
	}
	if req.NotifyPrMerge != nil {
		upd = upd.SetNotifyPrMerge(*req.NotifyPrMerge)
		changed++
	}
	if req.NotifyWorkflowFailure != nil {
		upd = upd.SetNotifyWorkflowFailure(*req.NotifyWorkflowFailure)
		changed++
	}
	if changed == 0 {
		return nil, fmt.Errorf("provide at least one notification preference to update")
	}
	updated, err := upd.Save(ctx)
	if err != nil {
		log.Printf("mcp: update_notification_prefs: %v", err)
		return nil, fmt.Errorf("failed to save notification preferences")
	}
	return prefsFor(updated), nil
}

func (h *MCPHandler) writeRegisterDevice(ctx context.Context, userID int64, rawArgs json.RawMessage) (any, error) {
	var args struct {
		Token    string `json:"token"`
		Platform string `json:"platform"`
	}
	if err := decodeMCPWriteArgs(rawArgs, &args); err != nil {
		return nil, err
	}
	token := strings.TrimSpace(args.Token)
	platform := strings.TrimSpace(args.Platform)
	if token == "" {
		return nil, fmt.Errorf("token is required")
	}
	if platform != "android" && platform != "web" {
		return nil, fmt.Errorf("platform must be android or web")
	}
	u, err := h.writeUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	existing, err := h.client.DeviceToken.Query().
		Where(devicetoken.TokenEQ(token)).
		Only(ctx)
	if err != nil && !ent.IsNotFound(err) {
		log.Printf("mcp: register_device lookup: %v", err)
		return nil, fmt.Errorf("failed to register device")
	}
	if existing == nil || ent.IsNotFound(err) {
		_, err = h.client.DeviceToken.Create().
			SetUserID(u.ID).
			SetToken(token).
			SetPlatform(devicetoken.Platform(platform)).
			SetLastSeenAt(time.Now()).
			Save(ctx)
	} else {
		upd := h.client.DeviceToken.UpdateOneID(existing.ID).
			SetPlatform(devicetoken.Platform(platform)).
			SetLastSeenAt(time.Now())
		if existing.UserID != u.ID {
			upd = upd.SetUserID(u.ID)
		}
		_, err = upd.Save(ctx)
	}
	if err != nil {
		log.Printf("mcp: register_device: %v", err)
		return nil, fmt.Errorf("failed to register device")
	}
	return map[string]any{"ok": true, "platform": platform}, nil
}

func (h *MCPHandler) writeUnregisterDevice(ctx context.Context, userID int64, rawArgs json.RawMessage) (any, error) {
	var args struct {
		Token string `json:"token"`
	}
	if err := decodeMCPWriteArgs(rawArgs, &args); err != nil {
		return nil, err
	}
	token := strings.TrimSpace(args.Token)
	if token == "" {
		return nil, fmt.Errorf("token is required")
	}
	if _, err := h.writeUser(ctx, userID); err != nil {
		return nil, err
	}
	n, err := h.client.DeviceToken.Delete().
		Where(
			devicetoken.TokenEQ(token),
			devicetoken.UserIDEQ(int(userID)),
		).
		Exec(ctx)
	if err != nil {
		log.Printf("mcp: unregister_device: %v", err)
		return nil, fmt.Errorf("failed to unregister device")
	}
	return map[string]any{"ok": true, "removed": int(n)}, nil
}
