package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"gitlens/ent"
	"gitlens/ent/enttest"
	"gitlens/ent/event"
	"gitlens/internal/middleware"

	"github.com/gin-gonic/gin"
	_ "github.com/mattn/go-sqlite3"
)

type mcpTestFixture struct {
	handler      *MCPHandler
	client       *ent.Client
	uid1         int64
	uid2         int64
	repo1ID      int
	repo2ID      int
	secretRepoID int
}

func newMCPTestFixture(t *testing.T) *mcpTestFixture {
	t.Helper()
	client := enttest.Open(t, "sqlite3", "file:"+t.TempDir()+"/test.db?_fk=1")
	t.Cleanup(func() { _ = client.Close() })
	ctx := context.Background()

	u1, err := client.User.Create().
		SetGithubID(7001).SetLogin("owner1").SetAccessToken("tok1").Save(ctx)
	if err != nil {
		t.Fatalf("create user 1: %v", err)
	}
	u2, err := client.User.Create().
		SetGithubID(7002).SetLogin("owner2").SetAccessToken("tok2").Save(ctx)
	if err != nil {
		t.Fatalf("create user 2: %v", err)
	}

	now := time.Now().UTC()
	repo1, err := client.Repository.Create().
		SetGithubID(8001).SetOwner("martynvdijke").SetName("app-one").
		SetFullName("martynvdijke/app-one").
		SetHTMLURL("https://github.com/martynvdijke/app-one").
		SetDefaultBranch("main").SetLanguage("Go").
		SetWorkflowStatus("failure").
		SetLatestCommitSha("abc123").SetLatestCommitMessage("chore: bump deps").
		SetLatestCommitDate(now).
		SetOpenPrCount(3).
		SetPullRequests(`[
			{"n":12,"t":"chore(deps): update foo to v2","a":"renovate[bot]","c":"2026-12-01T00:00:00Z","h":"https://github.com/martynvdijke/app-one/pull/12","hr":"renovate/foo-2.x","br":"main","ms":"dirty","bs":"failure"},
			{"n":13,"t":"feat: add widget","a":"martynvdijke","c":"2026-12-02T00:00:00Z","h":"https://github.com/martynvdijke/app-one/pull/13","hr":"feature/widget","br":"main","ms":"clean","bs":"success"},
			{"n":14,"t":"fix: pending work","a":"martynvdijke","c":"2026-12-03T00:00:00Z","h":"https://github.com/martynvdijke/app-one/pull/14","hr":"fix/pending","br":"main","ms":"unknown","bs":"in_progress"}
		]`).
		SetSyncedAt(now).
		SetUserID(u1.ID).
		Save(ctx)
	if err != nil {
		t.Fatalf("create repo 1: %v", err)
	}

	repo2, err := client.Repository.Create().
		SetGithubID(8002).SetOwner("martynvdijke").SetName("app-two").
		SetFullName("martynvdijke/app-two").
		SetHTMLURL("https://github.com/martynvdijke/app-two").
		SetDefaultBranch("main").SetLanguage("Go").
		SetWorkflowStatus("success").
		SetOpenPrCount(0).
		SetSyncedAt(now).
		SetUserID(u1.ID).
		Save(ctx)
	if err != nil {
		t.Fatalf("create repo 2: %v", err)
	}

	secretRepo, err := client.Repository.Create().
		SetGithubID(8003).SetOwner("other").SetName("secret").
		SetFullName("other/secret").
		SetHTMLURL("https://github.com/other/secret").
		SetDefaultBranch("main").
		SetWorkflowStatus("failure").
		SetOpenPrCount(1).
		SetPullRequests(`[{"n":1,"t":"secret renovate","a":"renovate[bot]","c":"2026-12-01T00:00:00Z","h":"https://github.com/other/secret/pull/1","hr":"renovate/secret","br":"main","bs":"failure"}]`).
		SetSyncedAt(now).
		SetUserID(u2.ID).
		Save(ctx)
	if err != nil {
		t.Fatalf("create secret repo: %v", err)
	}

	if _, err := client.Event.Create().
		SetRepoID(repo1.ID).
		SetType(event.TypeWorkflowFailure).
		SetTitle("CI failed on main").
		SetURL("https://github.com/martynvdijke/app-one/actions/1").
		SetTimestamp(now).
		Save(ctx); err != nil {
		t.Fatalf("create event 1: %v", err)
	}
	if _, err := client.Event.Create().
		SetRepoID(secretRepo.ID).
		SetType(event.TypeWorkflowFailure).
		SetTitle("secret failure").
		SetURL("https://github.com/other/secret/actions/2").
		SetTimestamp(now).
		Save(ctx); err != nil {
		t.Fatalf("create event 2: %v", err)
	}

	return &mcpTestFixture{
		handler:      NewMCPHandler(client),
		client:       client,
		uid1:         int64(u1.ID),
		uid2:         int64(u2.ID),
		repo1ID:      repo1.ID,
		repo2ID:      repo2.ID,
		secretRepoID: secretRepo.ID,
	}
}

func mcpPostRaw(handler *MCPHandler, userID int64, method, body string) *httptest.ResponseRecorder {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(method, "/api/mcp", strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	if userID > 0 {
		c.Set("user_id", userID)
	}
	handler.Handle(c)
	return w
}

func mcpPostJSON(t *testing.T, handler *MCPHandler, userID int64, payload any) *httptest.ResponseRecorder {
	t.Helper()
	b, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal request: %v", err)
	}
	return mcpPostRaw(handler, userID, "POST", string(b))
}

type mcpTestEnvelope struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  json.RawMessage `json:"result"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func decodeMCPEnvelope(t *testing.T, w *httptest.ResponseRecorder) mcpTestEnvelope {
	t.Helper()
	var env mcpTestEnvelope
	if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
		t.Fatalf("invalid JSON-RPC envelope (%q): %v", w.Body.String(), err)
	}
	return env
}

func callMCPTool(t *testing.T, handler *MCPHandler, userID int64, name string, args any) (map[string]any, bool, string) {
	t.Helper()
	w := mcpPostJSON(t, handler, userID, map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params":  map[string]any{"name": name, "arguments": args},
	})
	if w.Code != http.StatusOK {
		t.Fatalf("tool %s: expected HTTP 200, got %d: %s", name, w.Code, w.Body.String())
	}
	env := decodeMCPEnvelope(t, w)
	if env.Error != nil {
		t.Fatalf("tool %s: unexpected RPC error %+v", name, env.Error)
	}
	var result struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		StructuredContent map[string]any `json:"structuredContent"`
		IsError           bool           `json:"isError"`
	}
	if err := json.Unmarshal(env.Result, &result); err != nil {
		t.Fatalf("tool %s: invalid result: %v", name, err)
	}
	text := ""
	if len(result.Content) > 0 {
		text = result.Content[0].Text
	}
	return result.StructuredContent, result.IsError, text
}

func mcpMapSlice(t *testing.T, v any) []map[string]any {
	t.Helper()
	arr, ok := v.([]any)
	if !ok {
		t.Fatalf("expected array, got %T", v)
	}
	out := make([]map[string]any, 0, len(arr))
	for _, item := range arr {
		m, ok := item.(map[string]any)
		if !ok {
			t.Fatalf("expected object item, got %T", item)
		}
		out = append(out, m)
	}
	return out
}

func mcpNum(v any) int {
	if f, ok := v.(float64); ok {
		return int(f)
	}
	return -1
}

func TestMCP_InitializeToolsListAndPing(t *testing.T) {
	fx := newMCPTestFixture(t)

	w := mcpPostRaw(fx.handler, fx.uid1, "POST", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"test","version":"1.0"}}}`)
	if w.Code != http.StatusOK {
		t.Fatalf("initialize: expected 200, got %d: %s", w.Code, w.Body.String())
	}
	env := decodeMCPEnvelope(t, w)
	if env.Error != nil {
		t.Fatalf("initialize RPC error: %+v", env.Error)
	}
	var init struct {
		ProtocolVersion string `json:"protocolVersion"`
		Capabilities    struct {
			Tools map[string]any `json:"tools"`
		} `json:"capabilities"`
		ServerInfo struct {
			Name    string `json:"name"`
			Version string `json:"version"`
		} `json:"serverInfo"`
		Instructions string `json:"instructions"`
	}
	if err := json.Unmarshal(env.Result, &init); err != nil {
		t.Fatalf("decode initialize result: %v", err)
	}
	if init.ProtocolVersion != "2025-03-26" {
		t.Errorf("expected negotiated protocol 2025-03-26, got %q", init.ProtocolVersion)
	}
	if init.ServerInfo.Name != "gitlens" {
		t.Errorf("expected server name gitlens, got %q", init.ServerInfo.Name)
	}
	if init.Capabilities.Tools == nil {
		t.Error("expected tools capability")
	}
	if init.Instructions == "" {
		t.Error("expected non-empty instructions")
	}

	// Notification has no id and must receive 202 with an empty body.
	wn := mcpPostRaw(fx.handler, fx.uid1, "POST", `{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	if wn.Code != http.StatusAccepted {
		t.Errorf("notification: expected 202, got %d", wn.Code)
	}
	if wn.Body.Len() != 0 {
		t.Errorf("notification: expected empty body, got %q", wn.Body.String())
	}

	wl := mcpPostRaw(fx.handler, fx.uid1, "POST", `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	if wl.Code != http.StatusOK {
		t.Fatalf("tools/list: expected 200, got %d", wl.Code)
	}
	lenv := decodeMCPEnvelope(t, wl)
	if lenv.Error != nil {
		t.Fatalf("tools/list RPC error: %+v", lenv.Error)
	}
	var list struct {
		Tools []struct {
			Name        string         `json:"name"`
			Description string         `json:"description"`
			InputSchema map[string]any `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(lenv.Result, &list); err != nil {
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
	for _, want := range []string{"get_overview", "list_repositories", "get_repository", "list_open_branches", "list_failing", "list_events"} {
		if !names[want] {
			t.Errorf("tools/list missing %s", want)
		}
	}

	wp := mcpPostRaw(fx.handler, fx.uid1, "POST", `{"jsonrpc":"2.0","id":3,"method":"ping"}`)
	penv := decodeMCPEnvelope(t, wp)
	if penv.Error != nil {
		t.Fatalf("ping RPC error: %+v", penv.Error)
	}
	if strings.TrimSpace(string(penv.Result)) != "{}" {
		t.Errorf("ping result = %s, want {}", penv.Result)
	}
}

func TestMCP_OpenBranchesFailingAndScoping(t *testing.T) {
	fx := newMCPTestFixture(t)

	// All open branches for user 1, failing first.
	out, isErr, text := callMCPTool(t, fx.handler, fx.uid1, "list_open_branches", map[string]any{})
	if isErr {
		t.Fatalf("list_open_branches error: %s", text)
	}
	branches := mcpMapSlice(t, out["branches"])
	if len(branches) != 3 || mcpNum(out["count"]) != 3 {
		t.Fatalf("expected 3 open branches, got %d (count=%v)", len(branches), out["count"])
	}
	first := branches[0]
	if first["repository"] != "martynvdijke/app-one" {
		t.Errorf("unexpected repository %v", first["repository"])
	}
	if first["branch"] != "renovate/foo-2.x" || first["pr_number"] != float64(12) {
		t.Errorf("expected failing renovate branch first, got %v #%v", first["branch"], first["pr_number"])
	}
	if first["failing"] != true || first["status"] != "failing" || first["build_status"] != "failure" {
		t.Errorf("expected failing status on first branch, got failing=%v status=%v build=%v", first["failing"], first["status"], first["build_status"])
	}
	if first["is_renovate"] != true || first["state"] != "open" {
		t.Errorf("expected open renovate branch, got renovate=%v state=%v", first["is_renovate"], first["state"])
	}
	for _, b := range branches {
		if b["repository"] != "martynvdijke/app-one" {
			t.Errorf("scope leak: branch from %v", b["repository"])
		}
	}

	// Failing-only and Renovate-only filters.
	out, _, _ = callMCPTool(t, fx.handler, fx.uid1, "list_open_branches", map[string]any{"status": "failing"})
	if got := len(mcpMapSlice(t, out["branches"])); got != 1 {
		t.Errorf("expected 1 failing branch, got %d", got)
	}
	out, _, _ = callMCPTool(t, fx.handler, fx.uid1, "list_open_branches", map[string]any{"status": "passing"})
	if got := len(mcpMapSlice(t, out["branches"])); got != 1 {
		t.Errorf("expected 1 passing branch, got %d", got)
	}
	out, _, _ = callMCPTool(t, fx.handler, fx.uid1, "list_open_branches", map[string]any{"renovate_only": true})
	if got := len(mcpMapSlice(t, out["branches"])); got != 1 {
		t.Errorf("expected 1 renovate branch, got %d", got)
	}
	out, _, _ = callMCPTool(t, fx.handler, fx.uid1, "list_open_branches", map[string]any{"author": "martyn"})
	if got := len(mcpMapSlice(t, out["branches"])); got != 2 {
		t.Errorf("expected 2 branches by martyn, got %d", got)
	}

	// list_failing combines failing default branches and failing open PR branches.
	out, isErr, text = callMCPTool(t, fx.handler, fx.uid1, "list_failing", map[string]any{})
	if isErr {
		t.Fatalf("list_failing error: %s", text)
	}
	failingRepos := mcpMapSlice(t, out["failing_repositories"])
	failingBranches := mcpMapSlice(t, out["failing_branches"])
	if len(failingRepos) != 1 || mcpNum(out["failing_repositories_count"]) != 1 {
		t.Fatalf("expected 1 failing repository, got %d (%v)", len(failingRepos), out["failing_repositories_count"])
	}
	if failingRepos[0]["full_name"] != "martynvdijke/app-one" || failingRepos[0]["default_branch"] != "main" {
		t.Errorf("unexpected failing repository: %+v", failingRepos[0])
	}
	if len(failingBranches) != 1 || mcpNum(out["failing_branches_count"]) != 1 {
		t.Fatalf("expected 1 failing branch, got %d (%v)", len(failingBranches), out["failing_branches_count"])
	}
	if failingBranches[0]["branch"] != "renovate/foo-2.x" || failingBranches[0]["repository"] != "martynvdijke/app-one" {
		t.Errorf("unexpected failing branch: %+v", failingBranches[0])
	}
	for _, item := range append(failingRepos, failingBranches...) {
		if item["full_name"] == "other/secret" || item["repository"] == "other/secret" {
			t.Errorf("scope leak in list_failing: %+v", item)
		}
	}

	// Repository filter on list_failing.
	out, _, _ = callMCPTool(t, fx.handler, fx.uid1, "list_failing", map[string]any{"repository": "app-two"})
	if mcpNum(out["failing_repositories_count"]) != 0 || mcpNum(out["failing_branches_count"]) != 0 {
		t.Errorf("expected no failures for app-two, got %+v", out)
	}

	// Overview aggregates.
	out, isErr, text = callMCPTool(t, fx.handler, fx.uid1, "get_overview", map[string]any{})
	if isErr {
		t.Fatalf("get_overview error: %s", text)
	}
	overview := out["overview"].(map[string]any)
	if mcpNum(overview["total_repos"]) != 2 || mcpNum(overview["failing_repos"]) != 1 {
		t.Errorf("unexpected overview counts: %+v", overview)
	}
	if mcpNum(out["open_branches"]) != 3 || mcpNum(out["failing_open_branches"]) != 1 || mcpNum(out["passing_open_branches"]) != 1 {
		t.Errorf("unexpected branch counts: %+v", out)
	}
	if mcpNum(out["failing_repositories_count"]) != 1 {
		t.Errorf("unexpected failing repo count: %v", out["failing_repositories_count"])
	}

	// get_repository details and ownership check.
	out, isErr, text = callMCPTool(t, fx.handler, fx.uid1, "get_repository", map[string]any{"repository": "martynvdijke/app-one"})
	if isErr {
		t.Fatalf("get_repository error: %s", text)
	}
	repo := out["repository"].(map[string]any)
	if repo["full_name"] != "martynvdijke/app-one" {
		t.Errorf("unexpected repository %v", repo["full_name"])
	}
	if len(mcpMapSlice(t, out["open_branches"])) != 3 || len(mcpMapSlice(t, out["failing_branches"])) != 1 {
		t.Errorf("unexpected repository branch details")
	}
	if _, isErr, text := callMCPTool(t, fx.handler, fx.uid1, "get_repository", map[string]any{"id": fx.secretRepoID}); !isErr || !strings.Contains(text, "not found") {
		t.Errorf("expected cross-user repo lookup to fail as not found, isErr=%v text=%q", isErr, text)
	}
	if _, isErr, text := callMCPTool(t, fx.handler, fx.uid1, "get_repository", map[string]any{}); !isErr || !strings.Contains(text, "provide either") {
		t.Errorf("expected missing identifier error, isErr=%v text=%q", isErr, text)
	}

	// Repository list filters.
	out, isErr, text = callMCPTool(t, fx.handler, fx.uid1, "list_repositories", map[string]any{})
	if isErr {
		t.Fatalf("list_repositories error: %s", text)
	}
	if mcpNum(out["count"]) != 2 || mcpNum(out["total_matched"]) != 2 {
		t.Errorf("expected 2 repositories, got count=%v total=%v", out["count"], out["total_matched"])
	}
	out, _, _ = callMCPTool(t, fx.handler, fx.uid1, "list_repositories", map[string]any{"status": "failing"})
	repos := mcpMapSlice(t, out["repositories"])
	if len(repos) != 1 || repos[0]["full_name"] != "martynvdijke/app-one" {
		t.Errorf("unexpected failing repositories: %+v", repos)
	}
	if mcpNum(repos[0]["open_branches"]) != 3 || mcpNum(repos[0]["failing_open_branches"]) != 1 {
		t.Errorf("unexpected branch counts in repo summary: %+v", repos[0])
	}
	out, _, _ = callMCPTool(t, fx.handler, fx.uid1, "list_repositories", map[string]any{"open_prs": true})
	if mcpNum(out["count"]) != 1 || mcpMapSlice(t, out["repositories"])[0]["full_name"] != "martynvdijke/app-one" {
		t.Errorf("unexpected open_prs=true result: %+v", out)
	}
	out, _, _ = callMCPTool(t, fx.handler, fx.uid1, "list_repositories", map[string]any{"open_prs": false})
	if mcpNum(out["count"]) != 1 || mcpMapSlice(t, out["repositories"])[0]["full_name"] != "martynvdijke/app-two" {
		t.Errorf("unexpected open_prs=false result: %+v", out)
	}

	// Events are strictly scoped to owned repositories.
	out, isErr, text = callMCPTool(t, fx.handler, fx.uid1, "list_events", map[string]any{})
	if isErr {
		t.Fatalf("list_events error: %s", text)
	}
	events := mcpMapSlice(t, out["events"])
	if len(events) != 1 || events[0]["repository"] != "martynvdijke/app-one" {
		t.Errorf("expected only own event, got %+v", events)
	}
	out, _, _ = callMCPTool(t, fx.handler, fx.uid2, "list_events", map[string]any{})
	events = mcpMapSlice(t, out["events"])
	if len(events) != 1 || events[0]["repository"] != "other/secret" {
		t.Errorf("expected user 2 to see only its own event, got %+v", events)
	}
	out, _, _ = callMCPTool(t, fx.handler, fx.uid1, "list_events", map[string]any{"types": []string{"release"}})
	if mcpNum(out["count"]) != 0 {
		t.Errorf("expected no release events, got %+v", out)
	}
}

func TestMCP_ErrorsAndAuth(t *testing.T) {
	fx := newMCPTestFixture(t)

	// Malformed JSON.
	w := mcpPostRaw(fx.handler, fx.uid1, "POST", `{not-json`)
	if w.Code != http.StatusBadRequest {
		t.Errorf("malformed JSON: expected 400, got %d", w.Code)
	}
	if env := decodeMCPEnvelope(t, w); env.Error == nil || env.Error.Code != -32700 {
		t.Errorf("malformed JSON: expected -32700, got %+v", env.Error)
	}

	// Invalid JSON-RPC version and batch requests.
	w = mcpPostRaw(fx.handler, fx.uid1, "POST", `{"jsonrpc":"1.0","id":1,"method":"ping"}`)
	if w.Code != http.StatusBadRequest {
		t.Errorf("invalid version: expected 400, got %d", w.Code)
	}
	if env := decodeMCPEnvelope(t, w); env.Error == nil || env.Error.Code != -32600 {
		t.Errorf("invalid version: expected -32600, got %+v", env.Error)
	}
	w = mcpPostRaw(fx.handler, fx.uid1, "POST", `[]`)
	if w.Code != http.StatusBadRequest {
		t.Errorf("batch: expected 400, got %d", w.Code)
	}
	if env := decodeMCPEnvelope(t, w); env.Error == nil || env.Error.Code != -32600 {
		t.Errorf("batch: expected -32600, got %+v", env.Error)
	}

	// Unknown method and unknown tool.
	w = mcpPostRaw(fx.handler, fx.uid1, "POST", `{"jsonrpc":"2.0","id":4,"method":"does/not/exist"}`)
	if w.Code != http.StatusOK {
		t.Errorf("unknown method: expected 200, got %d", w.Code)
	}
	if env := decodeMCPEnvelope(t, w); env.Error == nil || env.Error.Code != -32601 {
		t.Errorf("unknown method: expected -32601, got %+v", env.Error)
	}
	w = mcpPostRaw(fx.handler, fx.uid1, "POST", `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"nope"}}`)
	if env := decodeMCPEnvelope(t, w); env.Error == nil || env.Error.Code != -32602 {
		t.Errorf("unknown tool: expected -32602, got %+v", env.Error)
	}

	// Bad tool arguments are returned as an MCP tool error.
	w = mcpPostRaw(fx.handler, fx.uid1, "POST", `{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"list_open_branches","arguments":"bad"}}`)
	env := decodeMCPEnvelope(t, w)
	if env.Error != nil {
		t.Fatalf("invalid arguments should be tool error, got RPC error %+v", env.Error)
	}
	var toolErr struct {
		IsError bool `json:"isError"`
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
	}
	if err := json.Unmarshal(env.Result, &toolErr); err != nil {
		t.Fatalf("decode tool error: %v", err)
	}
	if !toolErr.IsError || len(toolErr.Content) == 0 || !strings.Contains(toolErr.Content[0].Text, "invalid tool arguments") {
		t.Errorf("expected tool error for invalid arguments, got %+v", toolErr)
	}

	// Non-POST methods return 405 with Allow: POST.
	w = mcpPostRaw(fx.handler, fx.uid1, "GET", ``)
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET: expected 405, got %d", w.Code)
	}
	if w.Header().Get("Allow") != "POST" {
		t.Errorf("GET: expected Allow: POST, got %q", w.Header().Get("Allow"))
	}

	// Direct handler without user context is unauthorized.
	if w := mcpPostRaw(fx.handler, 0, "POST", `{"jsonrpc":"2.0","id":1,"method":"ping"}`); w.Code != http.StatusUnauthorized {
		t.Errorf("missing user context: expected 401, got %d", w.Code)
	}

	// Full route through RequireToken rejects missing/wrong tokens and accepts a
	// real token scoped to its owner.
	plain, hash, err := middleware.GenerateToken()
	if err != nil {
		t.Fatalf("generate token: %v", err)
	}
	if _, err := fx.client.ApiToken.Create().
		SetUserID(int(fx.uid1)).
		SetName("mcp-test").
		SetTokenHash(hash).
		Save(context.Background()); err != nil {
		t.Fatalf("create api token: %v", err)
	}

	engine := gin.New()
	engine.Any("/api/mcp", middleware.RequireToken(fx.client), fx.handler.Handle)
	body := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`
	doReq := func(auth string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/api/mcp", bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, req)
		return rec
	}
	if rec := doReq(""); rec.Code != http.StatusUnauthorized {
		t.Errorf("no token: expected 401, got %d", rec.Code)
	}
	if rec := doReq("Bearer glt_invalid"); rec.Code != http.StatusUnauthorized {
		t.Errorf("invalid token: expected 401, got %d", rec.Code)
	}
	rec := doReq("Bearer " + plain)
	if rec.Code != http.StatusOK {
		t.Fatalf("valid token: expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if env := decodeMCPEnvelope(t, rec); env.Error != nil {
		t.Errorf("valid token: unexpected RPC error %+v", env.Error)
	}
}
