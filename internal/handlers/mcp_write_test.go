package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"gitlens/ent"
	"gitlens/ent/devicetoken"
	"gitlens/ent/repository"
	ghclient "gitlens/internal/github"
	"gitlens/internal/provider"
	appsync "gitlens/internal/sync"
)

type mcpFakeProvider struct {
	mu            sync.Mutex
	name          string
	calls         []string
	mergeOK       bool
	mergeMessage  string
	mergeErr      error
	closeErr      error
	rerunCount    int
	rerunErr      error
	dispatchErr   error
	dispatchCalls []string
}

func (p *mcpFakeProvider) record(s string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls = append(p.calls, s)
}

func (p *mcpFakeProvider) snapshot() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]string, len(p.calls))
	copy(out, p.calls)
	return out
}

func (p *mcpFakeProvider) Name() string { return p.name }
func (p *mcpFakeProvider) AuthURL(state, redirectURL string) string {
	return ""
}
func (p *mcpFakeProvider) ExchangeCode(ctx context.Context, code, redirectURL string) (string, *ghclient.User, error) {
	return "", nil, nil
}
func (p *mcpFakeProvider) GetUser(ctx context.Context, token string) (*ghclient.User, error) {
	return nil, nil
}
func (p *mcpFakeProvider) ListRepositories(ctx context.Context, token string) ([]*ghclient.Repository, error) {
	return nil, nil
}
func (p *mcpFakeProvider) GetCommitsSince(ctx context.Context, token, owner, repo, branch string, since time.Time, maxCommits int) ([]*ghclient.Commit, error) {
	return nil, nil
}
func (p *mcpFakeProvider) ListCommitsPage(ctx context.Context, token, owner, repo, branch string, page, perPage int) ([]*ghclient.Commit, bool, error) {
	return nil, false, nil
}
func (p *mcpFakeProvider) ListReleases(ctx context.Context, token, owner, repo string) ([]*ghclient.Release, error) {
	return nil, nil
}
func (p *mcpFakeProvider) ListPullRequests(ctx context.Context, token, owner, repo string) ([]*ghclient.PullRequest, error) {
	return nil, nil
}
func (p *mcpFakeProvider) ListRecentlyMergedPRs(ctx context.Context, token, owner, repo string) ([]*ghclient.PullRequest, error) {
	return nil, nil
}
func (p *mcpFakeProvider) MergePullRequest(ctx context.Context, token, owner, repo string, number int) (bool, string, error) {
	p.record(fmt.Sprintf("merge:%s:%s:%d:%s", owner, repo, number, token))
	if p.mergeErr != nil {
		return false, "", p.mergeErr
	}
	return p.mergeOK, p.mergeMessage, nil
}
func (p *mcpFakeProvider) ClosePullRequest(ctx context.Context, token, owner, repo string, number int) error {
	p.record(fmt.Sprintf("close:%s:%s:%d:%s", owner, repo, number, token))
	return p.closeErr
}
func (p *mcpFakeProvider) GetLatestWorkflowRun(ctx context.Context, token, owner, repo, branch string) (*ghclient.WorkflowRun, error) {
	return &ghclient.WorkflowRun{Conclusion: "success"}, nil
}
func (p *mcpFakeProvider) RerunFailedWorkflowRuns(ctx context.Context, token, owner, repo string, prNumber int) (int, error) {
	p.record(fmt.Sprintf("rerun:%s:%s:%d:%s", owner, repo, prNumber, token))
	return p.rerunCount, p.rerunErr
}
func (p *mcpFakeProvider) DispatchWorkflow(ctx context.Context, token, owner, repo, workflowFile, ref string, inputs map[string]any) error {
	call := fmt.Sprintf("dispatch:%s:%s:%s:%s:%s", owner, repo, workflowFile, ref, token)
	p.mu.Lock()
	p.calls = append(p.calls, call)
	p.dispatchCalls = append(p.dispatchCalls, call)
	p.mu.Unlock()
	return p.dispatchErr
}

type mcpWriteFixture struct {
	*mcpTestFixture
	provider *mcpFakeProvider
}

func newMCPWriteFixture(t *testing.T) *mcpWriteFixture {
	t.Helper()
	base := newMCPTestFixture(t)
	fake := &mcpFakeProvider{
		name:       "github",
		mergeOK:    true,
		rerunCount: 2,
	}
	gh := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "GET" && r.URL.Path == "/user/repos":
			w.Header().Set("Content-Type", "application/json")
			if r.URL.Query().Get("page") != "1" {
				_, _ = w.Write([]byte(`[]`))
				return
			}
			_, _ = w.Write([]byte(`[
				{"id":8001,"name":"app-one","full_name":"martynvdijke/app-one","owner":{"login":"martynvdijke"},"html_url":"https://github.com/martynvdijke/app-one","language":"Go","default_branch":"main"},
				{"id":9001,"name":"new-one","full_name":"martynvdijke/new-one","owner":{"login":"martynvdijke"},"html_url":"https://github.com/martynvdijke/new-one","language":"Go","default_branch":"main","description":"new one"},
				{"id":9002,"name":"new-two","full_name":"martynvdijke/new-two","owner":{"login":"martynvdijke"},"html_url":"https://github.com/martynvdijke/new-two","language":"TypeScript","default_branch":"main"}
			]`))
		case r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/issues"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[{"number":5,"title":"Dependency Dashboard","body":"- [ ] <!-- rebase-all-open-prs-checkbox -->"}]`))
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	t.Cleanup(gh.Close)

	ghClient := ghclient.NewClient("", "")
	ghClient.APIURL = gh.URL
	syncer := appsync.NewSyncer(base.client, ghClient, map[string]provider.Provider{
		"github":  fake,
		"forgejo": fake,
	}, nil)
	base.handler.SetSyncer(syncer)
	base.handler.SetGitHubClient(ghClient)
	return &mcpWriteFixture{
		mcpTestFixture: base,
		provider:       fake,
	}
}

func mcpHasCall(calls []string, want string) bool {
	for _, c := range calls {
		if c == want {
			return true
		}
	}
	return false
}

func mcpToolNames(t *testing.T, handler *MCPHandler, userID int64) map[string]bool {
	t.Helper()
	w := mcpPostRaw(handler, userID, "POST", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("tools/list: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	env := decodeMCPEnvelope(t, w)
	if env.Error != nil {
		t.Fatalf("tools/list error: %+v", env.Error)
	}
	var list struct {
		Tools []struct {
			Name        string         `json:"name"`
			Description string         `json:"description"`
			InputSchema map[string]any `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(env.Result, &list); err != nil {
		t.Fatalf("decode tools/list: %v", err)
	}
	names := map[string]bool{}
	for _, tool := range list.Tools {
		names[tool.Name] = true
		if tool.Description == "" {
			t.Errorf("tool %s has empty description", tool.Name)
		}
		if tool.InputSchema["type"] != "object" {
			t.Errorf("tool %s schema type = %v, want object", tool.Name, tool.InputSchema["type"])
		}
	}
	return names
}

var mcpAllWriteTools = []string{
	"merge_pull_request", "close_pull_request", "rerun_pull_request_checks",
	"batch_merge_pull_requests", "batch_close_pull_requests", "merge_passing_pull_requests",
	"sync_repository", "import_all_repositories", "select_repositories", "remove_repository",
	"renovate_all", "rebase_renovate", "dispatch_workflow",
	"update_sync_interval", "update_umami", "set_eink_mode", "update_notification_prefs",
	"register_device", "unregister_device",
}

var mcpAllReadTools = []string{
	"get_overview", "list_repositories", "get_repository", "list_open_branches", "list_failing", "list_events",
}

func TestMCP_WriteGate(t *testing.T) {
	fx := newMCPWriteFixture(t)

	for _, val := range []string{"", "0", "false", "no", "off", "disabled"} {
		t.Setenv("MCP_WRITES", val)
		names := mcpToolNames(t, fx.handler, fx.uid1)
		for _, name := range mcpAllReadTools {
			if !names[name] {
				t.Errorf("MCP_WRITES=%q: read tool %s missing", val, name)
			}
		}
		for _, name := range mcpAllWriteTools {
			if names[name] {
				t.Errorf("MCP_WRITES=%q: write tool %s should be hidden", val, name)
			}
		}
		w := mcpPostJSON(t, fx.handler, fx.uid1, map[string]any{
			"jsonrpc": "2.0", "id": 1, "method": "tools/call",
			"params": map[string]any{
				"name":      "merge_pull_request",
				"arguments": map[string]any{"repository": "martynvdijke/app-one", "pr_number": 12},
			},
		})
		env := decodeMCPEnvelope(t, w)
		if env.Error == nil {
			t.Errorf("MCP_WRITES=%q: expected unknown tool error, got result %s", val, env.Result)
		}
		if len(fx.provider.snapshot()) != 0 {
			t.Errorf("MCP_WRITES=%q: provider was called while writes disabled", val)
		}
	}

	for _, val := range []string{"1", "true", "TRUE", "yes", "Yes", "enabled", "ENABLED"} {
		t.Setenv("MCP_WRITES", val)
		names := mcpToolNames(t, fx.handler, fx.uid1)
		for _, name := range mcpAllReadTools {
			if !names[name] {
				t.Errorf("MCP_WRITES=%q: read tool %s missing", val, name)
			}
		}
		for _, name := range mcpAllWriteTools {
			if !names[name] {
				t.Errorf("MCP_WRITES=%q: write tool %s missing", val, name)
			}
		}
	}
}

func TestMCP_MergeCloseRerunAndOwnership(t *testing.T) {
	t.Setenv("MCP_WRITES", "enabled")
	fx := newMCPWriteFixture(t)

	out, isErr, text := callMCPTool(t, fx.handler, fx.uid1, "merge_pull_request", map[string]any{
		"repository": "martynvdijke/app-one", "pr_number": 12,
	})
	if isErr {
		t.Fatalf("merge_pull_request failed: %s", text)
	}
	if out["ok"] != true || out["repository"] != "martynvdijke/app-one" || mcpNum(out["pr_number"]) != 12 {
		t.Errorf("unexpected merge result: %+v", out)
	}
	if !mcpHasCall(fx.provider.snapshot(), "merge:martynvdijke:app-one:12:tok1") {
		t.Errorf("expected merge call with owner token, got %v", fx.provider.snapshot())
	}

	// Cross-user repository id and name are denied before any provider call.
	for _, args := range []map[string]any{
		{"id": fx.secretRepoID, "pr_number": 1},
		{"repository": "other/secret", "pr_number": 1},
	} {
		_, isErr, text := callMCPTool(t, fx.handler, fx.uid1, "merge_pull_request", args)
		if !isErr || !strings.Contains(text, "not found") {
			t.Errorf("expected cross-user denial, isErr=%v text=%q", isErr, text)
		}
	}
	for _, c := range fx.provider.snapshot() {
		if strings.Contains(c, "other:secret") {
			t.Errorf("scope leak: provider called for secret repo: %s", c)
		}
	}

	// Invalid inputs rejected.
	for _, args := range []map[string]any{
		{"repository": "martynvdijke/app-one", "pr_number": 0},
		{"repository": "martynvdijke/app-one", "pr_number": -1},
		{"repository": "martynvdijke/app-one", "pr_number": "12"},
		{"repository": "martynvdijke/app-one", "pr_number": 12, "unknown_field": true},
		{"pr_number": 12},
	} {
		_, isErr, _ := callMCPTool(t, fx.handler, fx.uid1, "merge_pull_request", args)
		if !isErr {
			t.Errorf("expected invalid args error for %+v", args)
		}
	}

	// Provider refusal produces a tool error.
	fx.provider.mergeOK = false
	fx.provider.mergeMessage = "checks failed"
	_, isErr, text = callMCPTool(t, fx.handler, fx.uid1, "merge_pull_request", map[string]any{
		"id": fx.repo1ID, "pr_number": 13,
	})
	if !isErr || !strings.Contains(text, "checks failed") {
		t.Errorf("expected merge refusal error, isErr=%v text=%q", isErr, text)
	}
	fx.provider.mergeOK = true

	out, isErr, text = callMCPTool(t, fx.handler, fx.uid1, "close_pull_request", map[string]any{
		"id": fx.repo1ID, "pr_number": 14,
	})
	if isErr {
		t.Fatalf("close_pull_request failed: %s", text)
	}
	if out["ok"] != true || mcpNum(out["pr_number"]) != 14 {
		t.Errorf("unexpected close result: %+v", out)
	}
	if !mcpHasCall(fx.provider.snapshot(), "close:martynvdijke:app-one:14:tok1") {
		t.Errorf("expected close call, got %v", fx.provider.snapshot())
	}
	if _, isErr, _ := callMCPTool(t, fx.handler, fx.uid1, "close_pull_request", map[string]any{
		"id": fx.secretRepoID, "pr_number": 1,
	}); !isErr {
		t.Error("expected cross-user close denial")
	}

	out, isErr, text = callMCPTool(t, fx.handler, fx.uid1, "rerun_pull_request_checks", map[string]any{
		"repository": "martynvdijke/app-one", "pr_number": 12,
	})
	if isErr {
		t.Fatalf("rerun_pull_request_checks failed: %s", text)
	}
	if out["ok"] != true || mcpNum(out["count"]) != 2 {
		t.Errorf("unexpected rerun result: %+v", out)
	}
	if !mcpHasCall(fx.provider.snapshot(), "rerun:martynvdijke:app-one:12:tok1") {
		t.Errorf("expected rerun call, got %v", fx.provider.snapshot())
	}

	// Zero rerunnable runs is an error.
	fx.provider.rerunCount = 0
	if _, isErr, _ := callMCPTool(t, fx.handler, fx.uid1, "rerun_pull_request_checks", map[string]any{
		"repository": "martynvdijke/app-one", "pr_number": 12,
	}); !isErr {
		t.Error("expected error when no failed builds found")
	}
	fx.provider.rerunCount = 2

	// Provider unsupported maps to clear error.
	fx.provider.rerunErr = provider.ErrUnsupported
	if _, isErr, text := callMCPTool(t, fx.handler, fx.uid1, "rerun_pull_request_checks", map[string]any{
		"repository": "martynvdijke/app-one", "pr_number": 12,
	}); !isErr || !strings.Contains(text, "not supported") {
		t.Errorf("expected unsupported error, isErr=%v text=%q", isErr, text)
	}
	fx.provider.rerunErr = nil

	// Unconfigured provider/token errors are surfaced cleanly.
	if _, err := fx.client.User.UpdateOneID(int(fx.uid1)).SetAccessToken("").Save(context.Background()); err != nil {
		t.Fatalf("clear token: %v", err)
	}
	if _, isErr, text := callMCPTool(t, fx.handler, fx.uid1, "merge_pull_request", map[string]any{
		"repository": "martynvdijke/app-one", "pr_number": 12,
	}); !isErr || !strings.Contains(text, "token") {
		t.Errorf("expected missing token error, isErr=%v text=%q", isErr, text)
	}
}

func TestMCP_BatchPRsRespectOwnership(t *testing.T) {
	t.Setenv("MCP_WRITES", "enabled")
	fx := newMCPWriteFixture(t)

	out, isErr, text := callMCPTool(t, fx.handler, fx.uid1, "batch_merge_pull_requests", map[string]any{
		"pull_requests": []map[string]any{
			{"repository": "martynvdijke/app-one", "pr_number": 12},
			{"id": fx.secretRepoID, "pr_number": 1},
			{"repository": "martynvdijke/app-one", "pr_number": 13},
		},
	})
	if isErr {
		t.Fatalf("batch_merge_pull_requests failed: %s", text)
	}
	if out["ok"] != false || mcpNum(out["total"]) != 3 {
		t.Errorf("unexpected batch merge result: %+v", out)
	}
	merged := mcpMapTextSlice(out["merged"])
	failed := mcpMapTextSlice(out["failed"])
	if len(merged) != 2 || len(failed) != 1 {
		t.Errorf("expected 2 merged and 1 failed, got merged=%v failed=%v", merged, failed)
	}
	for _, c := range fx.provider.snapshot() {
		if strings.Contains(c, "other:secret") {
			t.Errorf("scope leak in batch merge: %s", c)
		}
	}
	if !mcpHasCall(fx.provider.snapshot(), "merge:martynvdijke:app-one:12:tok1") ||
		!mcpHasCall(fx.provider.snapshot(), "merge:martynvdijke:app-one:13:tok1") {
		t.Errorf("expected owned merges, got %v", fx.provider.snapshot())
	}

	out, isErr, text = callMCPTool(t, fx.handler, fx.uid1, "batch_close_pull_requests", map[string]any{
		"pull_requests": []map[string]any{
			{"id": fx.repo2ID, "pr_number": 3},
			{"repository": "other/secret", "pr_number": 1},
		},
	})
	if isErr {
		t.Fatalf("batch_close_pull_requests failed: %s", text)
	}
	if out["ok"] != false || len(mcpMapTextSlice(out["closed"])) != 1 || len(mcpMapTextSlice(out["failed"])) != 1 {
		t.Errorf("unexpected batch close result: %+v", out)
	}
	if !mcpHasCall(fx.provider.snapshot(), "close:martynvdijke:app-two:3:tok1") {
		t.Errorf("expected owned close call, got %v", fx.provider.snapshot())
	}

	// Structurally invalid batch rejected before any provider call.
	before := len(fx.provider.snapshot())
	for _, args := range []map[string]any{
		{"pull_requests": []any{}},
		{"pull_requests": []map[string]any{{"repository": "martynvdijke/app-one"}}},
		{"pull_requests": []map[string]any{{"pr_number": 1}}},
		{"pull_requests": []map[string]any{{"id": 0, "pr_number": 1}}},
		{"pull_requests": "bad"},
		{"pull_requests": []map[string]any{{"repository": "martynvdijke/app-one", "pr_number": 1, "extra": 1}}},
	} {
		if _, isErr, _ := callMCPTool(t, fx.handler, fx.uid1, "batch_merge_pull_requests", args); !isErr {
			t.Errorf("expected batch validation error for %+v", args)
		}
	}
	if len(fx.provider.snapshot()) != before {
		t.Error("provider called for structurally invalid batch")
	}
}

func mcpMapTextSlice(v any) []string {
	arr, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(arr))
	for _, item := range arr {
		if s, ok := item.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func TestMCP_MergePassingAndSync(t *testing.T) {
	t.Setenv("MCP_WRITES", "enabled")
	fx := newMCPWriteFixture(t)

	out, isErr, text := callMCPTool(t, fx.handler, fx.uid1, "merge_passing_pull_requests", map[string]any{})
	if isErr {
		t.Fatalf("merge_passing_pull_requests failed: %s", text)
	}
	if out["ok"] != true || mcpNum(out["total"]) != 1 {
		t.Errorf("expected one passing PR merged, got %+v", out)
	}
	if !mcpHasCall(fx.provider.snapshot(), "merge:martynvdijke:app-one:13:tok1") {
		t.Errorf("expected merge of passing PR #13, got %v", fx.provider.snapshot())
	}
	for _, c := range fx.provider.snapshot() {
		if strings.Contains(c, "other:secret") {
			t.Errorf("scope leak in merge passing: %s", c)
		}
	}

	if _, isErr, _ := callMCPTool(t, fx.handler, fx.uid1, "merge_passing_pull_requests", map[string]any{
		"id": fx.secretRepoID,
	}); !isErr {
		t.Error("expected cross-user merge_passing denial")
	}
	if _, isErr, text := callMCPTool(t, fx.handler, fx.uid1, "merge_passing_pull_requests", map[string]any{
		"repository": "martynvdijke/app-two",
	}); !isErr || !strings.Contains(text, "no passing") {
		t.Errorf("expected no passing error, isErr=%v text=%q", isErr, text)
	}

	out, isErr, text = callMCPTool(t, fx.handler, fx.uid1, "sync_repository", map[string]any{
		"repository": "martynvdijke/app-one",
	})
	if isErr {
		t.Fatalf("sync_repository failed: %s", text)
	}
	if out["ok"] != true {
		t.Errorf("unexpected sync result: %+v", out)
	}
	if _, isErr, _ := callMCPTool(t, fx.handler, fx.uid1, "sync_repository", map[string]any{
		"id": fx.secretRepoID,
	}); !isErr {
		t.Error("expected cross-user sync denial")
	}
}

func TestMCP_ImportSelectRemoveRepositories(t *testing.T) {
	t.Setenv("MCP_WRITES", "enabled")
	fx := newMCPWriteFixture(t)
	ctx := context.Background()

	out, isErr, text := callMCPTool(t, fx.handler, fx.uid1, "import_all_repositories", map[string]any{})
	if isErr {
		t.Fatalf("import_all_repositories failed: %s", text)
	}
	if mcpNum(out["added_count"]) != 2 || mcpNum(out["skipped_existing"]) != 1 {
		t.Errorf("unexpected import counts: %+v", out)
	}
	repos, err := fx.client.Repository.Query().All(ctx)
	if err != nil {
		t.Fatalf("query repos: %v", err)
	}
	if len(repos) != 5 { // 3 existing fixture + 2 imported
		t.Errorf("expected 5 repositories after import, got %d", len(repos))
	}
	// Imported repos belong to user 1, not user 2.
	added := mcpMapSlice(t, out["added"])
	for _, item := range added {
		id := mcpNum(item["id"])
		r, err := fx.client.Repository.Get(ctx, id)
		if err != nil {
			t.Fatalf("get imported repo %d: %v", id, err)
		}
		owner, err := r.QueryUser().Only(ctx)
		if err != nil {
			t.Fatalf("query owner for %s: %v", r.FullName, err)
		}
		if int64(owner.ID) != fx.uid1 {
			t.Errorf("imported repo %s owner = %d, want %d", r.FullName, owner.ID, fx.uid1)
		}
	}

	// Second import is idempotent.
	out, isErr, text = callMCPTool(t, fx.handler, fx.uid1, "import_all_repositories", map[string]any{})
	if isErr {
		t.Fatalf("second import failed: %s", text)
	}
	if mcpNum(out["added_count"]) != 0 || mcpNum(out["skipped_existing"]) != 3 {
		t.Errorf("unexpected second import counts: %+v", out)
	}

	// Select specific repos (one new, one already tracked).
	if _, err := fx.client.Repository.Delete().Where(repository.GithubIDIn(9001, 9002)).Exec(ctx); err != nil {
		t.Fatalf("clean imported repos: %v", err)
	}
	out, isErr, text = callMCPTool(t, fx.handler, fx.uid1, "select_repositories", map[string]any{
		"github_repo_ids": []int{9001, 8001},
	})
	if isErr {
		t.Fatalf("select_repositories failed: %s", text)
	}
	if mcpNum(out["added_count"]) != 1 || mcpNum(out["skipped_existing"]) != 1 {
		t.Errorf("unexpected select counts: %+v", out)
	}
	// Selecting again skips both.
	out, isErr, text = callMCPTool(t, fx.handler, fx.uid1, "select_repositories", map[string]any{
		"github_repo_ids": []int{9001, 8001},
	})
	if isErr {
		t.Fatalf("second select failed: %s", text)
	}
	if mcpNum(out["added_count"]) != 0 || mcpNum(out["skipped_existing"]) != 2 {
		t.Errorf("unexpected second select counts: %+v", out)
	}
	// Unknown provider ID fails before adding.
	if _, isErr, text := callMCPTool(t, fx.handler, fx.uid1, "select_repositories", map[string]any{
		"github_repo_ids": []int{9002, 999999},
	}); !isErr || !strings.Contains(text, "not found") {
		t.Errorf("expected unknown provider id error, isErr=%v text=%q", isErr, text)
	}
	if n, _ := fx.client.Repository.Query().Count(ctx); n != 4 {
		t.Errorf("expected no partial selection, have %d repos", n)
	}
	for _, args := range []map[string]any{
		{"github_repo_ids": []int{}},
		{"github_repo_ids": []int{0}},
		{"github_repo_ids": "bad"},
		{"github_repo_ids": []int{9001}, "extra": true},
	} {
		if _, isErr, _ := callMCPTool(t, fx.handler, fx.uid1, "select_repositories", args); !isErr {
			t.Errorf("expected select validation error for %+v", args)
		}
	}

	// Remove own repo; cross-user denied and untouched.
	removeTarget, err := fx.client.Repository.Query().Where(repository.GithubIDEQ(9001)).All(ctx)
	if err != nil || len(removeTarget) == 0 {
		t.Fatalf("query selected repos: %v", err)
	}
	targetID := removeTarget[0].ID
	targetName := removeTarget[0].FullName
	out, isErr, text = callMCPTool(t, fx.handler, fx.uid1, "remove_repository", map[string]any{"id": targetID})
	if isErr {
		t.Fatalf("remove_repository failed: %s", text)
	}
	if out["ok"] != true || out["removed"] != targetName {
		t.Errorf("unexpected remove result: %+v", out)
	}
	if _, err := fx.client.Repository.Get(ctx, targetID); !ent.IsNotFound(err) {
		t.Errorf("expected removed repo gone, err=%v", err)
	}
	if _, isErr, _ := callMCPTool(t, fx.handler, fx.uid1, "remove_repository", map[string]any{"id": fx.secretRepoID}); !isErr {
		t.Error("expected cross-user remove denial")
	}
	if _, err := fx.client.Repository.Get(ctx, fx.secretRepoID); err != nil {
		t.Errorf("secret repo should remain after denied remove: %v", err)
	}
}

func TestMCP_RenovateRebaseDispatch(t *testing.T) {
	t.Setenv("MCP_WRITES", "enabled")
	fx := newMCPWriteFixture(t)

	out, isErr, text := callMCPTool(t, fx.handler, fx.uid1, "renovate_all", map[string]any{})
	if isErr {
		t.Fatalf("renovate_all failed: %s", text)
	}
	if mcpNum(out["total"]) != 2 || mcpNum(out["succeeded"]) != 2 {
		t.Errorf("unexpected renovate_all result: %+v", out)
	}
	if !mcpHasCall(fx.provider.snapshot(), "dispatch:martynvdijke:app-one:renovate.yml:main:tok1") ||
		!mcpHasCall(fx.provider.snapshot(), "dispatch:martynvdijke:app-two:renovate.yml:main:tok1") {
		t.Errorf("expected renovate dispatch for both owned repos, got %v", fx.provider.snapshot())
	}
	for _, c := range fx.provider.snapshot() {
		if strings.Contains(c, "other:secret") {
			t.Errorf("scope leak in renovate_all: %s", c)
		}
	}

	out, isErr, text = callMCPTool(t, fx.handler, fx.uid1, "rebase_renovate", map[string]any{
		"repository": "martynvdijke/app-one",
	})
	if isErr {
		t.Fatalf("rebase_renovate failed: %s", text)
	}
	if out["ok"] != true {
		t.Errorf("unexpected rebase result: %+v", out)
	}
	if _, isErr, _ := callMCPTool(t, fx.handler, fx.uid1, "rebase_renovate", map[string]any{
		"id": fx.secretRepoID,
	}); !isErr {
		t.Error("expected cross-user rebase denial")
	}

	out, isErr, text = callMCPTool(t, fx.handler, fx.uid1, "dispatch_workflow", map[string]any{
		"repository": "martynvdijke/app-one",
		"workflow":   "deploy.yml",
		"ref":        "dev",
		"inputs":     map[string]any{"env": "prod", "dry_run": true, "count": 2},
	})
	if isErr {
		t.Fatalf("dispatch_workflow failed: %s", text)
	}
	if mcpNum(out["succeeded"]) != 1 {
		t.Errorf("unexpected dispatch result: %+v", out)
	}
	if !mcpHasCall(fx.provider.snapshot(), "dispatch:martynvdijke:app-one:deploy.yml:dev:tok1") {
		t.Errorf("expected dispatch call, got %v", fx.provider.snapshot())
	}

	out, isErr, text = callMCPTool(t, fx.handler, fx.uid1, "dispatch_workflow", map[string]any{
		"repo_ids": []int{fx.repo1ID, fx.repo2ID},
		"workflow": ".github/workflows/renovate.yml",
	})
	if isErr {
		t.Fatalf("dispatch_workflow repo_ids failed: %s", text)
	}
	if mcpNum(out["total"]) != 2 || mcpNum(out["succeeded"]) != 2 {
		t.Errorf("unexpected multi-repo dispatch result: %+v", out)
	}

	for _, args := range []map[string]any{
		{"workflow": "deploy.yml"},
		{"workflow": "deploy.yml", "repository": "martynvdijke/app-one", "repo_ids": []int{fx.repo1ID}},
		{"workflow": "../evil.yml", "repository": "martynvdijke/app-one"},
		{"workflow": "deploy.yml", "repository": "martynvdijke/app-one", "inputs": []any{"x"}},
		{"workflow": "deploy.yml", "repository": "martynvdijke/app-one", "inputs": map[string]any{"a": []any{1}}},
		{"workflow": "deploy.yml", "repo_ids": []int{fx.secretRepoID}},
		{"workflow": "deploy.yml", "repo_ids": []int{0}},
		{"workflow": "deploy.yml", "repository": "martynvdijke/app-one", "extra": 1},
	} {
		if _, isErr, _ := callMCPTool(t, fx.handler, fx.uid1, "dispatch_workflow", args); !isErr {
			t.Errorf("expected dispatch validation error for %+v", args)
		}
	}
	tooMany := map[string]any{}
	for i := 0; i < 11; i++ {
		tooMany[fmt.Sprintf("k%d", i)] = "v"
	}
	if _, isErr, _ := callMCPTool(t, fx.handler, fx.uid1, "dispatch_workflow", map[string]any{
		"workflow": "deploy.yml", "repository": "martynvdijke/app-one", "inputs": tooMany,
	}); !isErr {
		t.Error("expected error for more than 10 workflow inputs")
	}
}

func TestMCP_SettingsAndNotificationWrites(t *testing.T) {
	t.Setenv("MCP_WRITES", "enabled")
	fx := newMCPWriteFixture(t)
	ctx := context.Background()

	// Sync interval.
	out, isErr, text := callMCPTool(t, fx.handler, fx.uid1, "update_sync_interval", map[string]any{"minutes": 30})
	if isErr {
		t.Fatalf("update_sync_interval failed: %s", text)
	}
	if out["ok"] != true || mcpNum(out["sync_interval_minutes"]) != 30 {
		t.Errorf("unexpected sync interval result: %+v", out)
	}
	u, _ := fx.client.User.Get(ctx, int(fx.uid1))
	if u.SyncIntervalMinutes != 30 {
		t.Errorf("sync interval not persisted: %d", u.SyncIntervalMinutes)
	}
	for _, args := range []map[string]any{{}, {"minutes": 0}, {"minutes": 1441}, {"minutes": "30"}, {"minutes": 30, "x": 1}} {
		if _, isErr, _ := callMCPTool(t, fx.handler, fx.uid1, "update_sync_interval", args); !isErr {
			t.Errorf("expected sync interval validation error for %+v", args)
		}
	}

	// Umami.
	out, isErr, text = callMCPTool(t, fx.handler, fx.uid1, "update_umami", map[string]any{
		"umami_url": "https://umami.example.com", "umami_site_id": "site-1",
	})
	if isErr {
		t.Fatalf("update_umami failed: %s", text)
	}
	if out["ok"] != true || out["umami_enabled"] != true {
		t.Errorf("unexpected umami result: %+v", out)
	}
	u, _ = fx.client.User.Get(ctx, int(fx.uid1))
	if u.UmamiURL != "https://umami.example.com" || u.UmamiSiteID != "site-1" {
		t.Errorf("umami not persisted: %q %q", u.UmamiURL, u.UmamiSiteID)
	}
	out, isErr, text = callMCPTool(t, fx.handler, fx.uid1, "update_umami", map[string]any{
		"umami_url": "", "umami_site_id": "",
	})
	if isErr {
		t.Fatalf("update_umami clear failed: %s", text)
	}
	if out["umami_enabled"] != false {
		t.Errorf("expected umami disabled: %+v", out)
	}
	u, _ = fx.client.User.Get(ctx, int(fx.uid1))
	if u.UmamiURL != "" || u.UmamiSiteID != "" {
		t.Errorf("umami not cleared: %q %q", u.UmamiURL, u.UmamiSiteID)
	}
	for _, args := range []map[string]any{
		{"umami_url": "https://umami.example.com"},
		{"umami_url": "https://umami.example.com", "umami_site_id": ""},
		{"umami_url": "ftp://bad", "umami_site_id": "x"},
		{"umami_url": "not-a-url", "umami_site_id": "x"},
		{"umami_url": "", "umami_site_id": "x"},
		{"umami_url": "", "umami_site_id": "", "extra": 1},
	} {
		if _, isErr, _ := callMCPTool(t, fx.handler, fx.uid1, "update_umami", args); !isErr {
			t.Errorf("expected umami validation error for %+v", args)
		}
	}

	// E-ink mode.
	out, isErr, text = callMCPTool(t, fx.handler, fx.uid1, "set_eink_mode", map[string]any{"enabled": true})
	if isErr {
		t.Fatalf("set_eink_mode failed: %s", text)
	}
	if out["ok"] != true || out["eink_mode"] != true {
		t.Errorf("unexpected eink result: %+v", out)
	}
	u, _ = fx.client.User.Get(ctx, int(fx.uid1))
	if !u.EinkMode {
		t.Error("eink mode not persisted")
	}
	for _, args := range []map[string]any{{}, {"enabled": "true"}, {"enabled": true, "x": 1}} {
		if _, isErr, _ := callMCPTool(t, fx.handler, fx.uid1, "set_eink_mode", args); !isErr {
			t.Errorf("expected eink validation error for %+v", args)
		}
	}

	// Notification prefs: partial update keeps other values.
	if _, err := fx.client.User.UpdateOneID(int(fx.uid1)).SetNotifyAndroid(false).Save(ctx); err != nil {
		t.Fatalf("seed android pref: %v", err)
	}
	out, isErr, text = callMCPTool(t, fx.handler, fx.uid1, "update_notification_prefs", map[string]any{
		"notify_web": true, "notify_release": false,
	})
	if isErr {
		t.Fatalf("update_notification_prefs failed: %s", text)
	}
	if out["notify_web"] != true || out["notify_release"] != false {
		t.Errorf("unexpected prefs result: %+v", out)
	}
	u, _ = fx.client.User.Get(ctx, int(fx.uid1))
	if !u.NotifyWeb || u.NotifyRelease || u.NotifyAndroid {
		t.Errorf("prefs not persisted correctly: %+v", prefsFor(u))
	}
	for _, args := range []map[string]any{
		{},
		{"notify_web": "yes"},
		{"notify_web": true, "extra": 1},
	} {
		if _, isErr, _ := callMCPTool(t, fx.handler, fx.uid1, "update_notification_prefs", args); !isErr {
			t.Errorf("expected prefs validation error for %+v", args)
		}
	}

	// Device registration and per-user unregistration.
	out, isErr, text = callMCPTool(t, fx.handler, fx.uid1, "register_device", map[string]any{
		"token": "device-token-abc", "platform": "android",
	})
	if isErr {
		t.Fatalf("register_device failed: %s", text)
	}
	if out["ok"] != true || out["platform"] != "android" {
		t.Errorf("unexpected register result: %+v", out)
	}
	if strings.Contains(text, "device-token-abc") {
		t.Error("register_device leaked the device token")
	}
	dt, err := fx.client.DeviceToken.Query().Where(devicetoken.TokenEQ("device-token-abc")).Only(ctx)
	if err != nil {
		t.Fatalf("query device token: %v", err)
	}
	if dt.UserID != int(fx.uid1) || dt.Platform != devicetoken.PlatformAndroid {
		t.Errorf("unexpected device token record: %+v", dt)
	}
	for _, args := range []map[string]any{
		{"token": "", "platform": "android"},
		{"token": "x", "platform": "ios"},
		{"token": "x"},
		{"token": "x", "platform": "android", "extra": 1},
	} {
		if _, isErr, _ := callMCPTool(t, fx.handler, fx.uid1, "register_device", args); !isErr {
			t.Errorf("expected register_device validation error for %+v", args)
		}
	}

	// Another user registering the same token takes ownership; user 1 cannot
	// delete user 2's token.
	if _, isErr, text := callMCPTool(t, fx.handler, fx.uid2, "register_device", map[string]any{
		"token": "device-token-abc", "platform": "web",
	}); isErr {
		t.Fatalf("user2 register_device failed: %s", text)
	}
	dt, _ = fx.client.DeviceToken.Query().Where(devicetoken.TokenEQ("device-token-abc")).Only(ctx)
	if dt.UserID != int(fx.uid2) || dt.Platform != devicetoken.PlatformWeb {
		t.Errorf("expected token reassigned to user 2, got user=%d platform=%s", dt.UserID, dt.Platform)
	}
	out, isErr, text = callMCPTool(t, fx.handler, fx.uid1, "unregister_device", map[string]any{"token": "device-token-abc"})
	if isErr {
		t.Fatalf("unregister_device failed: %s", text)
	}
	if mcpNum(out["removed"]) != 0 {
		t.Errorf("user 1 should not remove user 2 token: %+v", out)
	}
	if strings.Contains(text, "device-token-abc") {
		t.Error("unregister_device leaked the device token")
	}
	if exists, _ := fx.client.DeviceToken.Query().Where(devicetoken.TokenEQ("device-token-abc")).Exist(ctx); !exists {
		t.Fatal("user 2's device token was deleted by user 1")
	}
	out, isErr, text = callMCPTool(t, fx.handler, fx.uid2, "unregister_device", map[string]any{"token": "device-token-abc"})
	if isErr {
		t.Fatalf("user2 unregister_device failed: %s", text)
	}
	if mcpNum(out["removed"]) != 1 {
		t.Errorf("expected user 2 token removal, got %+v", out)
	}
	if exists, _ := fx.client.DeviceToken.Query().Where(devicetoken.TokenEQ("device-token-abc")).Exist(ctx); exists {
		t.Fatal("device token still exists after unregister")
	}
	for _, args := range []map[string]any{{"token": ""}, {}, {"token": "x", "extra": 1}} {
		if _, isErr, _ := callMCPTool(t, fx.handler, fx.uid1, "unregister_device", args); !isErr {
			t.Errorf("expected unregister validation error for %+v", args)
		}
	}
}

func TestMCP_WriteToolErrorsDoNotLeakSecrets(t *testing.T) {
	t.Setenv("MCP_WRITES", "enabled")
	fx := newMCPWriteFixture(t)

	// Repository with a failing provider: error text should not contain the
	// stored token.
	fx.provider.mergeErr = fmt.Errorf("upstream failure for token tok1")
	_, isErr, text := callMCPTool(t, fx.handler, fx.uid1, "merge_pull_request", map[string]any{
		"repository": "martynvdijke/app-one", "pr_number": 12,
	})
	if !isErr {
		t.Fatal("expected merge error")
	}
	if strings.Contains(text, "tok1") {
		t.Errorf("merge error leaked provider token: %q", text)
	}
}
