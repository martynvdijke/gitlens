package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"sort"
	"strings"
	"time"

	"gitlens/ent"
	"gitlens/ent/event"
	"gitlens/ent/repository"
	"gitlens/ent/user"
	"gitlens/internal/audit"
	"gitlens/internal/github"
	appsync "gitlens/internal/sync"

	"github.com/gin-gonic/gin"
)

const (
	mcpServerName       = "gitlens"
	mcpServerVersion    = "1.0.0"
	mcpLegacyProtocol   = "2025-11-25"
	mcpMaxRequestBody   = 4 << 20
	mcpDefaultListLimit = 100
	mcpMaxListLimit     = 500
)

// MCPHandler serves a read-only Model Context Protocol server over Streamable
// HTTP. Every call is scoped to the owner of the bearer token that authenticated
// the request, so clients only see repositories tracked by that user.
type MCPHandler struct {
	client *ent.Client
	syncer *appsync.Syncer
	gh     *github.Client
}

func NewMCPHandler(client *ent.Client) *MCPHandler {
	return &MCPHandler{client: client}
}

// SetSyncer wires the repository syncer and provider registry used by write
// tools that talk to the user's git provider.
func (h *MCPHandler) SetSyncer(s *appsync.Syncer) {
	h.syncer = s
}

// SetGitHubClient wires the GitHub API client used by repository import,
// selection and Renovate rebase write tools.
func (h *MCPHandler) SetGitHubClient(gh *github.Client) {
	h.gh = gh
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

var rpcNullID = json.RawMessage("null")

// Handle is the HTTP entry point for /api/mcp. It implements JSON-RPC 2.0
// requests used by MCP Streamable HTTP: POST carries requests and
// notifications; GET/DELETE are not offered (405, as permitted by the spec).
func (h *MCPHandler) Handle(c *gin.Context) {
	if c.Request.Method != http.MethodPost {
		c.Header("Allow", "POST")
		c.JSON(http.StatusMethodNotAllowed, rpcResponse{
			JSONRPC: "2.0",
			ID:      rpcNullID,
			Error:   &rpcError{Code: -32600, Message: "method not allowed; use POST"},
		})
		return
	}

	userID := c.GetInt64("user_id")
	if userID == 0 {
		c.JSON(http.StatusUnauthorized, rpcResponse{
			JSONRPC: "2.0",
			ID:      rpcNullID,
			Error:   &rpcError{Code: -32001, Message: "unauthorized"},
		})
		return
	}

	body, err := io.ReadAll(io.LimitReader(c.Request.Body, mcpMaxRequestBody+1))
	if err != nil {
		c.JSON(http.StatusBadRequest, rpcResponse{
			JSONRPC: "2.0",
			ID:      rpcNullID,
			Error:   &rpcError{Code: -32700, Message: "failed to read request body"},
		})
		return
	}
	if len(body) > mcpMaxRequestBody {
		c.JSON(http.StatusRequestEntityTooLarge, rpcResponse{
			JSONRPC: "2.0",
			ID:      rpcNullID,
			Error:   &rpcError{Code: -32600, Message: "request body too large"},
		})
		return
	}

	trimmed := strings.TrimSpace(string(body))
	if strings.HasPrefix(trimmed, "[") {
		c.JSON(http.StatusBadRequest, rpcResponse{
			JSONRPC: "2.0",
			ID:      rpcNullID,
			Error:   &rpcError{Code: -32600, Message: "JSON-RPC batch requests are not supported"},
		})
		return
	}

	var req rpcRequest
	if err := json.Unmarshal(body, &req); err != nil {
		c.JSON(http.StatusBadRequest, rpcResponse{
			JSONRPC: "2.0",
			ID:      rpcNullID,
			Error:   &rpcError{Code: -32700, Message: "parse error"},
		})
		return
	}
	if req.JSONRPC != "2.0" || req.Method == "" {
		id := req.ID
		if len(id) == 0 {
			id = rpcNullID
		}
		c.JSON(http.StatusBadRequest, rpcResponse{
			JSONRPC: "2.0",
			ID:      id,
			Error:   &rpcError{Code: -32600, Message: "invalid JSON-RPC request"},
		})
		return
	}

	// JSON-RPC notifications have no id and expect no response body.
	if len(req.ID) == 0 {
		c.Status(http.StatusAccepted)
		c.Writer.WriteHeaderNow()
		return
	}

	c.Header("MCP-Protocol-Version", mcpNegotiateProtocol(req))
	c.Header("Cache-Control", "no-store")

	toolName, toolArgs := mcpToolCallInfo(req)
	result, rpcErr := h.dispatch(c.Request.Context(), userID, req)
	if mcpIsWriteTool(toolName) {
		outcome := "success"
		summary := "invoked MCP write tool " + toolName
		if rpcErr != nil {
			outcome = "failure"
			summary = "MCP write tool " + toolName + " failed"
		} else if !mcpWritesEnabled() {
			outcome = "denied"
			summary = "MCP write tool " + toolName + " denied: writes disabled"
		}
		meta := map[string]any{"tool": toolName, "arguments": map[string]any{}}
		if args, ok := toolArgs.(map[string]any); ok && len(args) > 0 {
			meta["arguments"] = args
		}
		audit.Record(c, h.client, audit.Event{
			Action: "mcp." + toolName, EntityType: "mcp_tool", EntityID: toolName,
			Outcome: outcome, Summary: summary, Metadata: meta,
		})
	}
	if rpcErr != nil {
		c.JSON(http.StatusOK, rpcResponse{JSONRPC: "2.0", ID: req.ID, Error: rpcErr})
		return
	}
	c.JSON(http.StatusOK, rpcResponse{JSONRPC: "2.0", ID: req.ID, Result: result})
}

// mcpSupportedLegacyProtocols lists the pre-2026 MCP revisions this server's
// initialize handshake supports. OpenCode 2.x negotiates "2025-11-25" in
// legacy mode and falls back to it when the 2026-07-28 probe is absent.
var mcpSupportedLegacyProtocols = []string{
	"2024-11-05",
	"2025-03-26",
	"2025-06-18",
	"2025-11-25",
}

func mcpSupportedProtocol(version string) bool {
	for _, v := range mcpSupportedLegacyProtocols {
		if version == v {
			return true
		}
	}
	return false
}

func mcpNegotiateProtocol(req rpcRequest) string {
	if req.Method == "initialize" && len(req.Params) > 0 {
		var params struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		if json.Unmarshal(req.Params, &params) == nil && mcpSupportedProtocol(params.ProtocolVersion) {
			return params.ProtocolVersion
		}
	}
	return mcpLegacyProtocol
}

func (h *MCPHandler) dispatch(ctx context.Context, userID int64, req rpcRequest) (any, *rpcError) {
	switch req.Method {
	case "initialize":
		version := mcpLegacyProtocol
		var params struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		if len(req.Params) > 0 && json.Unmarshal(req.Params, &params) == nil && mcpSupportedProtocol(params.ProtocolVersion) {
			version = params.ProtocolVersion
		}
		return map[string]any{
			"protocolVersion": version,
			"capabilities": map[string]any{
				"tools": map[string]any{"listChanged": false},
			},
			"serverInfo": map[string]any{
				"name":    mcpServerName,
				"version": mcpServerVersion,
			},
			"instructions": mcpInstructions(),
		}, nil

	case "ping":
		return map[string]any{}, nil

	case "tools/list":
		return map[string]any{"tools": mcpToolDefinitions()}, nil

	case "tools/call":
		var params struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil || params.Name == "" {
			return nil, &rpcError{Code: -32602, Message: "tools/call requires a tool name"}
		}
		if !mcpToolExists(params.Name) {
			return nil, &rpcError{Code: -32602, Message: fmt.Sprintf("unknown tool: %s", params.Name)}
		}
		result, err := h.callTool(ctx, userID, params.Name, params.Arguments)
		if err != nil {
			return mcpToolErrorResult(err.Error()), nil
		}
		return mcpToolResult(result), nil

	case "notifications/initialized", "notifications/cancelled":
		return map[string]any{}, nil

	default:
		if strings.HasPrefix(req.Method, "notifications/") {
			return map[string]any{}, nil
		}
		return nil, &rpcError{Code: -32601, Message: fmt.Sprintf("method not found: %s", req.Method)}
	}
}

func mcpToolErrorResult(message string) map[string]any {
	return map[string]any{
		"content": []map[string]any{{"type": "text", "text": message}},
		"isError": true,
	}
}

func mcpToolResult(v any) map[string]any {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return mcpToolErrorResult("failed to encode tool result")
	}
	return map[string]any{
		"content":           []map[string]any{{"type": "text", "text": string(b)}},
		"structuredContent": v,
	}
}

func mcpInputSchema(props map[string]any, required ...string) map[string]any {
	if props == nil {
		props = map[string]any{}
	}
	s := map[string]any{
		"type":                 "object",
		"properties":           props,
		"additionalProperties": false,
	}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

func mcpLimitSchema() map[string]any {
	return map[string]any{
		"type":        "integer",
		"minimum":     1,
		"maximum":     mcpMaxListLimit,
		"description": "Maximum number of items to return (default 100, max 500).",
	}
}

func mcpFilterStatusSchema() map[string]any {
	return map[string]any{
		"type":        "string",
		"enum":        []string{"passing", "failing", "unknown", "all"},
		"description": "Filter by CI status: passing, failing, unknown, or all.",
	}
}

func mcpInstructions() string {
	base := "Access to your GitLens tracked repositories, open pull-request branches, CI statuses, failing branches and recent events. Use list_failing to see failing default branches and failing open PR branches; use list_open_branches to see every open branch and its build status; use list_repositories or get_repository for repository details."
	if !mcpWritesEnabled() {
		return "Read-only " + strings.ToLower(base[:1]) + base[1:]
	}
	return base + " Write tools are enabled and let you merge/close pull requests, rerun CI, manage tracked repositories, dispatch workflows and update your preferences."
}

// mcpToolDefinitions returns read-only tools always; mutating tools are only
// exposed when MCP_WRITES is truthy.
func mcpToolDefinitions() []map[string]any {
	tools := mcpReadToolDefinitions()
	if mcpWritesEnabled() {
		tools = append(tools, mcpWriteToolDefinitions()...)
	}
	return tools
}

func mcpReadToolDefinitions() []map[string]any {
	return []map[string]any{
		{
			"name":        "get_overview",
			"description": "Get an at-a-glance overview of your tracked repositories: totals, DORA metrics, failing default branches, open PR branches, and failing PR branches.",
			"inputSchema": mcpInputSchema(map[string]any{}),
		},
		{
			"name":        "list_repositories",
			"description": "List tracked repositories with optional text, provider, status, language and open-PR filters. Each result includes default-branch CI status and counts of open/failing PR branches.",
			"inputSchema": mcpInputSchema(map[string]any{
				"q":        map[string]any{"type": "string", "description": "Case-insensitive text search on repository full name or name."},
				"provider": map[string]any{"type": "string", "enum": []string{"github", "forgejo"}, "description": "Filter by provider."},
				"status":   mcpFilterStatusSchema(),
				"language": map[string]any{"type": "string", "description": "Filter by primary repository language."},
				"open_prs": map[string]any{"type": "boolean", "description": "When true only repositories with open PRs; when false only repositories without open PRs."},
				"limit":    mcpLimitSchema(),
			}),
		},
		{
			"name":        "get_repository",
			"description": "Get full details for one tracked repository, including its open pull-request branches and their CI statuses.",
			"inputSchema": mcpInputSchema(map[string]any{
				"repository": map[string]any{"type": "string", "description": "Repository full name (owner/name) or plain repository name."},
				"id":         map[string]any{"type": "integer", "minimum": 1, "description": "Repository ID (alternative to repository name)."},
			}),
		},
		{
			"name":        "list_open_branches",
			"description": "List open pull-request head branches across tracked repositories. Shows which branches are open and whether CI is failing. Supports filtering to failing branches or Renovate PRs.",
			"inputSchema": mcpInputSchema(map[string]any{
				"repository":    map[string]any{"type": "string", "description": "Optional repository filter: owner/name or plain repository name."},
				"status":        mcpFilterStatusSchema(),
				"build_status":  map[string]any{"type": "string", "description": "Exact CI build status to match (for example failure, success, in_progress)."},
				"author":        map[string]any{"type": "string", "description": "Case-insensitive substring filter on PR author."},
				"renovate_only": map[string]any{"type": "boolean", "description": "Only return branches from Renovate PRs (by author or branch prefix)."},
				"limit":         mcpLimitSchema(),
			}),
		},
		{
			"name":        "list_failing",
			"description": "List everything currently failing: tracked repositories whose default branch CI is failing, plus open pull-request head branches with failing CI. Use this to see which branches are open and failing.",
			"inputSchema": mcpInputSchema(map[string]any{
				"repository":           map[string]any{"type": "string", "description": "Optional repository filter: owner/name or plain repository name."},
				"include_repositories": map[string]any{"type": "boolean", "description": "Include failing default-branch repositories (default true)."},
				"include_branches":     map[string]any{"type": "boolean", "description": "Include failing open PR branches (default true)."},
				"limit":                mcpLimitSchema(),
			}),
		},
		{
			"name":        "list_events",
			"description": "List recent GitLens events (workflow failures, releases, merged PRs) scoped to your tracked repositories.",
			"inputSchema": mcpInputSchema(map[string]any{
				"since": map[string]any{
					"type":        "string",
					"enum":        []string{"24h", "7d", "30d", "all"},
					"description": "Look-back window (default 7d).",
				},
				"types": map[string]any{
					"type":        "array",
					"items":       map[string]any{"type": "string", "enum": []string{"release", "workflow_failure", "pr_merge"}},
					"description": "Optional event types to include.",
				},
				"repository": map[string]any{"type": "string", "description": "Optional repository filter: owner/name or plain repository name."},
				"limit":      mcpLimitSchema(),
			}),
		},
	}
}

func mcpToolExists(name string) bool {
	for _, t := range mcpToolDefinitions() {
		if t["name"] == name {
			return true
		}
	}
	return false
}

func decodeMCPArgs(raw json.RawMessage, dst any) error {
	if len(raw) == 0 || strings.TrimSpace(string(raw)) == "null" {
		return nil
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return fmt.Errorf("invalid tool arguments: %v", err)
	}
	return nil
}

func clampMCPLimit(limit int) int {
	if limit <= 0 {
		return mcpDefaultListLimit
	}
	if limit > mcpMaxListLimit {
		return mcpMaxListLimit
	}
	return limit
}

func (h *MCPHandler) callTool(ctx context.Context, userID int64, name string, rawArgs json.RawMessage) (any, error) {
	switch name {
	case "get_overview":
		return h.toolGetOverview(ctx, userID)
	case "list_repositories":
		return h.toolListRepositories(ctx, userID, rawArgs)
	case "get_repository":
		return h.toolGetRepository(ctx, userID, rawArgs)
	case "list_open_branches":
		return h.toolListOpenBranches(ctx, userID, rawArgs)
	case "list_failing":
		return h.toolListFailing(ctx, userID, rawArgs)
	case "list_events":
		return h.toolListEvents(ctx, userID, rawArgs)
	default:
		if mcpIsWriteTool(name) {
			if !mcpWritesEnabled() {
				return nil, fmt.Errorf("write tools are disabled; set MCP_WRITES=enabled")
			}
			return h.callWriteTool(ctx, userID, name, rawArgs)
		}
		return nil, fmt.Errorf("unknown tool: %s", name)
	}
}

func (h *MCPHandler) ownedRepositories(ctx context.Context, userID int64) ([]*ent.Repository, error) {
	return h.client.Repository.Query().
		Where(repository.HasUserWith(user.ID(int(userID)))).
		Order(ent.Asc(repository.FieldFullName)).
		All(ctx)
}

func mcpTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func mcpDecodePRs(r *ent.Repository) []prSummary {
	if r.PullRequests == "" {
		return []prSummary{}
	}
	var prs []prSummary
	if err := json.Unmarshal([]byte(r.PullRequests), &prs); err != nil {
		return []prSummary{}
	}
	if prs == nil {
		return []prSummary{}
	}
	return prs
}

func mcpWorkflowFailing(status string) bool {
	return strings.EqualFold(strings.TrimSpace(status), "failure")
}

func mcpBuildFailing(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "failure", "failed", "error", "timed_out", "action_required", "startup_failure":
		return true
	}
	return false
}

func mcpBranchStatusClass(status string) string {
	s := strings.ToLower(strings.TrimSpace(status))
	if mcpBuildFailing(s) {
		return "failing"
	}
	switch s {
	case "success":
		return "passing"
	case "pending", "in_progress", "queued", "expected", "requested", "waiting":
		return "pending"
	default:
		return "unknown"
	}
}

func mcpNormalizeStatusFilter(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "failure", "failed":
		return "failing"
	case "success":
		return "passing"
	default:
		return strings.ToLower(strings.TrimSpace(status))
	}
}

func mcpIsRenovate(author, branch string) bool {
	a := strings.ToLower(strings.TrimSpace(author))
	b := strings.ToLower(strings.TrimSpace(branch))
	return strings.Contains(a, "renovate") || strings.HasPrefix(b, "renovate/") || strings.Contains(b, "/renovate/")
}

type mcpBranch struct {
	RepoID         int    `json:"repo_id"`
	Repository     string `json:"repository"`
	Number         int    `json:"pr_number"`
	Title          string `json:"title"`
	Author         string `json:"author"`
	Branch         string `json:"branch"`
	BaseBranch     string `json:"base_branch"`
	State          string `json:"state"`
	BuildStatus    string `json:"build_status"`
	StatusClass    string `json:"status"`
	Failing        bool   `json:"failing"`
	IsRenovate     bool   `json:"is_renovate"`
	MergeableState string `json:"mergeable_state,omitempty"`
	CreatedAt      string `json:"created_at,omitempty"`
	HTMLURL        string `json:"html_url"`
}

func mcpBranchesFromRepos(repos []*ent.Repository) []mcpBranch {
	out := make([]mcpBranch, 0)
	for _, r := range repos {
		for _, pr := range mcpDecodePRs(r) {
			out = append(out, mcpBranch{
				RepoID:         r.ID,
				Repository:     r.FullName,
				Number:         pr.Number,
				Title:          pr.Title,
				Author:         pr.Author,
				Branch:         pr.HeadRef,
				BaseBranch:     pr.BaseRef,
				State:          "open",
				BuildStatus:    pr.BuildStatus,
				StatusClass:    mcpBranchStatusClass(pr.BuildStatus),
				Failing:        mcpBuildFailing(pr.BuildStatus),
				IsRenovate:     mcpIsRenovate(pr.Author, pr.HeadRef),
				MergeableState: pr.MergeableState,
				CreatedAt:      pr.CreatedAt,
				HTMLURL:        pr.HTMLURL,
			})
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Failing != out[j].Failing {
			return out[i].Failing
		}
		ri, rj := strings.ToLower(out[i].Repository), strings.ToLower(out[j].Repository)
		if ri != rj {
			return ri < rj
		}
		return out[i].Number < out[j].Number
	})
	return out
}

func mcpRepoMatches(r *ent.Repository, filter string) bool {
	f := strings.TrimSpace(strings.ToLower(filter))
	if f == "" {
		return true
	}
	if strings.Contains(f, "/") {
		return strings.ToLower(r.FullName) == f
	}
	return strings.ToLower(r.Name) == f || strings.ToLower(r.FullName) == f
}

func filterMCPReposByName(repos []*ent.Repository, filter string) []*ent.Repository {
	if strings.TrimSpace(filter) == "" {
		return repos
	}
	out := make([]*ent.Repository, 0, len(repos))
	for _, r := range repos {
		if mcpRepoMatches(r, filter) {
			out = append(out, r)
		}
	}
	return out
}

type mcpRepoSummary struct {
	ID                  int    `json:"id"`
	FullName            string `json:"full_name"`
	Owner               string `json:"owner"`
	Name                string `json:"name"`
	Provider            string `json:"provider"`
	Description         string `json:"description"`
	HTMLURL             string `json:"html_url"`
	Language            string `json:"language"`
	DefaultBranch       string `json:"default_branch"`
	WorkflowStatus      string `json:"workflow_status"`
	Failing             bool   `json:"failing"`
	LatestCommitSHA     string `json:"latest_commit_sha"`
	LatestCommitMessage string `json:"latest_commit_message"`
	LatestCommitDate    string `json:"latest_commit_date,omitempty"`
	SyncedAt            string `json:"synced_at,omitempty"`
	OpenPRCount         int    `json:"open_pr_count"`
	OpenBranches        int    `json:"open_branches"`
	FailingOpenBranches int    `json:"failing_open_branches"`
}

func toMCPRepoSummary(r *ent.Repository) mcpRepoSummary {
	prs := mcpDecodePRs(r)
	failingBranches := 0
	for _, pr := range prs {
		if mcpBuildFailing(pr.BuildStatus) {
			failingBranches++
		}
	}
	return mcpRepoSummary{
		ID:                  r.ID,
		FullName:            r.FullName,
		Owner:               r.Owner,
		Name:                r.Name,
		Provider:            r.Provider,
		Description:         r.Description,
		HTMLURL:             r.HTMLURL,
		Language:            r.Language,
		DefaultBranch:       r.DefaultBranch,
		WorkflowStatus:      r.WorkflowStatus,
		Failing:             mcpWorkflowFailing(r.WorkflowStatus),
		LatestCommitSHA:     r.LatestCommitSha,
		LatestCommitMessage: r.LatestCommitMessage,
		LatestCommitDate:    mcpTime(r.LatestCommitDate),
		SyncedAt:            mcpTime(r.SyncedAt),
		OpenPRCount:         r.OpenPrCount,
		OpenBranches:        len(prs),
		FailingOpenBranches: failingBranches,
	}
}

type mcpFailingRepository struct {
	ID                  int    `json:"id"`
	FullName            string `json:"full_name"`
	DefaultBranch       string `json:"default_branch"`
	WorkflowStatus      string `json:"workflow_status"`
	HTMLURL             string `json:"html_url"`
	LatestCommitSHA     string `json:"latest_commit_sha"`
	LatestCommitMessage string `json:"latest_commit_message"`
	LatestCommitDate    string `json:"latest_commit_date,omitempty"`
	SyncedAt            string `json:"synced_at,omitempty"`
	OpenPRCount         int    `json:"open_pr_count"`
	FailingOpenBranches int    `json:"failing_open_branches"`
}

func toMCPFailingRepository(r *ent.Repository) mcpFailingRepository {
	s := toMCPRepoSummary(r)
	return mcpFailingRepository{
		ID:                  s.ID,
		FullName:            s.FullName,
		DefaultBranch:       s.DefaultBranch,
		WorkflowStatus:      s.WorkflowStatus,
		HTMLURL:             s.HTMLURL,
		LatestCommitSHA:     s.LatestCommitSHA,
		LatestCommitMessage: s.LatestCommitMessage,
		LatestCommitDate:    s.LatestCommitDate,
		SyncedAt:            s.SyncedAt,
		OpenPRCount:         s.OpenPRCount,
		FailingOpenBranches: s.FailingOpenBranches,
	}
}

func (h *MCPHandler) toolGetOverview(ctx context.Context, userID int64) (any, error) {
	repos, err := h.ownedRepositories(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("failed to query repositories")
	}
	branches := mcpBranchesFromRepos(repos)
	failingRepos := make([]mcpFailingRepository, 0)
	failingBranches := 0
	passingBranches := 0
	for _, b := range branches {
		if b.Failing {
			failingBranches++
		}
		if b.StatusClass == "passing" {
			passingBranches++
		}
	}
	for _, r := range repos {
		if mcpWorkflowFailing(r.WorkflowStatus) {
			failingRepos = append(failingRepos, toMCPFailingRepository(r))
		}
	}
	return map[string]any{
		"generated_at":               time.Now().UTC().Format(time.RFC3339),
		"overview":                   computeOverview(repos),
		"metrics":                    computeMetrics(repos),
		"open_branches":              len(branches),
		"failing_open_branches":      failingBranches,
		"passing_open_branches":      passingBranches,
		"failing_repositories":       failingRepos,
		"failing_repositories_count": len(failingRepos),
	}, nil
}

func (h *MCPHandler) toolListRepositories(ctx context.Context, userID int64, rawArgs json.RawMessage) (any, error) {
	var args struct {
		Q        string `json:"q"`
		Provider string `json:"provider"`
		Status   string `json:"status"`
		Language string `json:"language"`
		OpenPRs  *bool  `json:"open_prs"`
		Limit    int    `json:"limit"`
	}
	if err := decodeMCPArgs(rawArgs, &args); err != nil {
		return nil, err
	}

	q := h.client.Repository.Query().
		Where(repository.HasUserWith(user.ID(int(userID)))).
		Order(ent.Asc(repository.FieldFullName))
	if strings.TrimSpace(args.Q) != "" {
		search := strings.TrimSpace(args.Q)
		q = q.Where(repository.Or(
			repository.FullNameContainsFold(search),
			repository.NameContainsFold(search),
		))
	}
	if p := strings.ToLower(strings.TrimSpace(args.Provider)); p != "" {
		if p != "github" && p != "forgejo" {
			return nil, fmt.Errorf("provider must be github or forgejo")
		}
		q = q.Where(repository.ProviderEQ(p))
	}
	switch mcpNormalizeStatusFilter(args.Status) {
	case "", "all":
	case "passing":
		q = q.Where(repository.WorkflowStatusEQ("success"))
	case "failing":
		q = q.Where(repository.WorkflowStatusEQ("failure"))
	case "unknown":
		q = q.Where(repository.WorkflowStatusNotIn("success", "failure"))
	default:
		return nil, fmt.Errorf("status must be passing, failing, unknown, or all")
	}
	if lang := strings.TrimSpace(args.Language); lang != "" {
		q = q.Where(repository.LanguageEqualFold(lang))
	}
	if args.OpenPRs != nil {
		if *args.OpenPRs {
			q = q.Where(repository.OpenPrCountGTE(1))
		} else {
			q = q.Where(repository.OpenPrCountEQ(0))
		}
	}

	repos, err := q.All(ctx)
	if err != nil {
		log.Printf("mcp: list_repositories: %v", err)
		return nil, fmt.Errorf("failed to query repositories")
	}
	total := len(repos)
	limit := clampMCPLimit(args.Limit)
	if len(repos) > limit {
		repos = repos[:limit]
	}
	items := make([]mcpRepoSummary, 0, len(repos))
	for _, r := range repos {
		items = append(items, toMCPRepoSummary(r))
	}
	return map[string]any{
		"repositories":  items,
		"count":         len(items),
		"total_matched": total,
	}, nil
}

func (h *MCPHandler) findOwnedRepository(ctx context.Context, userID int64, identifier string, id int) (*ent.Repository, error) {
	if id <= 0 && strings.TrimSpace(identifier) == "" {
		return nil, fmt.Errorf("provide either repository (owner/name) or id")
	}
	base := func() *ent.RepositoryQuery {
		return h.client.Repository.Query().Where(repository.HasUserWith(user.ID(int(userID))))
	}
	if id > 0 {
		r, err := base().Where(repository.ID(id)).Only(ctx)
		if ent.IsNotFound(err) {
			return nil, fmt.Errorf("repository with id %d not found", id)
		}
		if err != nil {
			return nil, fmt.Errorf("failed to query repository")
		}
		return r, nil
	}
	name := strings.TrimSpace(identifier)
	r, err := base().Where(repository.FullNameEqualFold(name)).Only(ctx)
	if err == nil {
		return r, nil
	}
	if !ent.IsNotFound(err) {
		return nil, fmt.Errorf("failed to query repository")
	}
	if !strings.Contains(name, "/") {
		matches, err := base().Where(repository.NameEqualFold(name)).Limit(2).All(ctx)
		if err != nil {
			return nil, fmt.Errorf("failed to query repository")
		}
		if len(matches) == 1 {
			return matches[0], nil
		}
		if len(matches) > 1 {
			return nil, fmt.Errorf("repository name %q is ambiguous; use owner/name or id", name)
		}
	}
	return nil, fmt.Errorf("repository %q not found", identifier)
}

func (h *MCPHandler) toolGetRepository(ctx context.Context, userID int64, rawArgs json.RawMessage) (any, error) {
	var args struct {
		Repository string `json:"repository"`
		ID         int    `json:"id"`
	}
	if err := decodeMCPArgs(rawArgs, &args); err != nil {
		return nil, err
	}
	r, err := h.findOwnedRepository(ctx, userID, args.Repository, args.ID)
	if err != nil {
		return nil, err
	}
	branches := mcpBranchesFromRepos([]*ent.Repository{r})
	failing := make([]mcpBranch, 0)
	for _, b := range branches {
		if b.Failing {
			failing = append(failing, b)
		}
	}
	return map[string]any{
		"repository":       toRepoJSON(r),
		"open_branches":    branches,
		"failing_branches": failing,
	}, nil
}

func (h *MCPHandler) toolListOpenBranches(ctx context.Context, userID int64, rawArgs json.RawMessage) (any, error) {
	var args struct {
		Repository   string `json:"repository"`
		Status       string `json:"status"`
		BuildStatus  string `json:"build_status"`
		Author       string `json:"author"`
		RenovateOnly bool   `json:"renovate_only"`
		Limit        int    `json:"limit"`
	}
	if err := decodeMCPArgs(rawArgs, &args); err != nil {
		return nil, err
	}
	statusFilter := mcpNormalizeStatusFilter(args.Status)
	switch statusFilter {
	case "", "all", "passing", "failing", "pending", "unknown":
	default:
		return nil, fmt.Errorf("status must be passing, failing, pending, unknown, or all")
	}
	repos, err := h.ownedRepositories(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("failed to query repositories")
	}
	repos = filterMCPReposByName(repos, args.Repository)
	branches := mcpBranchesFromRepos(repos)

	buildFilter := strings.ToLower(strings.TrimSpace(args.BuildStatus))
	authorFilter := strings.ToLower(strings.TrimSpace(args.Author))
	filtered := make([]mcpBranch, 0, len(branches))
	for _, b := range branches {
		if statusFilter != "" && statusFilter != "all" && b.StatusClass != statusFilter {
			continue
		}
		if buildFilter != "" && strings.ToLower(strings.TrimSpace(b.BuildStatus)) != buildFilter {
			continue
		}
		if authorFilter != "" && !strings.Contains(strings.ToLower(b.Author), authorFilter) {
			continue
		}
		if args.RenovateOnly && !b.IsRenovate {
			continue
		}
		filtered = append(filtered, b)
	}
	total := len(filtered)
	limit := clampMCPLimit(args.Limit)
	if len(filtered) > limit {
		filtered = filtered[:limit]
	}
	return map[string]any{
		"branches":      filtered,
		"count":         len(filtered),
		"total_matched": total,
	}, nil
}

func (h *MCPHandler) toolListFailing(ctx context.Context, userID int64, rawArgs json.RawMessage) (any, error) {
	var args struct {
		Repository          string `json:"repository"`
		IncludeRepositories *bool  `json:"include_repositories"`
		IncludeBranches     *bool  `json:"include_branches"`
		Limit               int    `json:"limit"`
	}
	if err := decodeMCPArgs(rawArgs, &args); err != nil {
		return nil, err
	}
	includeRepos := true
	if args.IncludeRepositories != nil {
		includeRepos = *args.IncludeRepositories
	}
	includeBranches := true
	if args.IncludeBranches != nil {
		includeBranches = *args.IncludeBranches
	}

	repos, err := h.ownedRepositories(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("failed to query repositories")
	}
	repos = filterMCPReposByName(repos, args.Repository)

	failingRepos := make([]mcpFailingRepository, 0)
	if includeRepos {
		for _, r := range repos {
			if mcpWorkflowFailing(r.WorkflowStatus) {
				failingRepos = append(failingRepos, toMCPFailingRepository(r))
			}
		}
	}
	failingBranches := make([]mcpBranch, 0)
	if includeBranches {
		for _, b := range mcpBranchesFromRepos(repos) {
			if b.Failing {
				failingBranches = append(failingBranches, b)
			}
		}
	}
	totalRepos := len(failingRepos)
	totalBranches := len(failingBranches)
	limit := clampMCPLimit(args.Limit)
	if len(failingRepos) > limit {
		failingRepos = failingRepos[:limit]
	}
	if len(failingBranches) > limit {
		failingBranches = failingBranches[:limit]
	}
	return map[string]any{
		"failing_repositories":       failingRepos,
		"failing_branches":           failingBranches,
		"failing_repositories_count": totalRepos,
		"failing_branches_count":     totalBranches,
	}, nil
}

type mcpEvent struct {
	ID         int    `json:"id"`
	Type       string `json:"type"`
	Title      string `json:"title"`
	URL        string `json:"url"`
	Metadata   string `json:"metadata,omitempty"`
	Timestamp  string `json:"timestamp"`
	Repository string `json:"repository"`
}

func (h *MCPHandler) toolListEvents(ctx context.Context, userID int64, rawArgs json.RawMessage) (any, error) {
	var args struct {
		Since      string   `json:"since"`
		Types      []string `json:"types"`
		Repository string   `json:"repository"`
		Limit      int      `json:"limit"`
	}
	if err := decodeMCPArgs(rawArgs, &args); err != nil {
		return nil, err
	}
	since := strings.ToLower(strings.TrimSpace(args.Since))
	var sinceTime time.Time
	switch since {
	case "", "7d":
		sinceTime = time.Now().Add(-7 * 24 * time.Hour)
	case "24h":
		sinceTime = time.Now().Add(-24 * time.Hour)
	case "30d":
		sinceTime = time.Now().Add(-30 * 24 * time.Hour)
	case "all", "0":
	case "1h":
		sinceTime = time.Now().Add(-time.Hour)
	default:
		return nil, fmt.Errorf("since must be 24h, 7d, 30d, or all")
	}

	typeEnums := make([]event.Type, 0, len(args.Types))
	for _, t := range args.Types {
		switch strings.ToLower(strings.TrimSpace(t)) {
		case "release":
			typeEnums = append(typeEnums, event.TypeRelease)
		case "workflow_failure":
			typeEnums = append(typeEnums, event.TypeWorkflowFailure)
		case "pr_merge":
			typeEnums = append(typeEnums, event.TypePrMerge)
		}
	}
	if len(args.Types) > 0 && len(typeEnums) == 0 {
		return map[string]any{"events": []mcpEvent{}, "count": 0}, nil
	}

	repos, err := h.ownedRepositories(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("failed to query repositories")
	}
	repos = filterMCPReposByName(repos, args.Repository)
	if len(repos) == 0 {
		return map[string]any{"events": []mcpEvent{}, "count": 0}, nil
	}
	repoNames := make(map[int]string, len(repos))
	repoIDs := make([]int, 0, len(repos))
	for _, r := range repos {
		repoNames[r.ID] = r.FullName
		repoIDs = append(repoIDs, r.ID)
	}

	q := h.client.Event.Query().
		Where(event.RepoIDIn(repoIDs...)).
		Order(ent.Desc(event.FieldTimestamp)).
		Limit(clampMCPLimit(args.Limit))
	if !sinceTime.IsZero() {
		q = q.Where(event.TimestampGTE(sinceTime))
	}
	if len(typeEnums) > 0 {
		q = q.Where(event.TypeIn(typeEnums...))
	}
	events, err := q.All(ctx)
	if err != nil {
		log.Printf("mcp: list_events: %v", err)
		return nil, fmt.Errorf("failed to query events")
	}
	out := make([]mcpEvent, 0, len(events))
	for _, e := range events {
		out = append(out, mcpEvent{
			ID:         e.ID,
			Type:       string(e.Type),
			Title:      e.Title,
			URL:        e.URL,
			Metadata:   e.Metadata,
			Timestamp:  mcpTime(e.Timestamp),
			Repository: repoNames[e.RepoID],
		})
	}
	return map[string]any{
		"events": out,
		"count":  len(out),
	}, nil
}

// mcpToolCallInfo extracts the tool name and arguments from a tools/call
// request so write invocations can be audited with safe context.
func mcpToolCallInfo(req rpcRequest) (string, any) {
	if req.Method != "tools/call" || len(req.Params) == 0 {
		return "", nil
	}
	var params struct {
		Name      string `json:"name"`
		Arguments any    `json:"arguments"`
	}
	if err := json.Unmarshal(req.Params, &params); err != nil {
		return "", nil
	}
	return params.Name, params.Arguments
}
