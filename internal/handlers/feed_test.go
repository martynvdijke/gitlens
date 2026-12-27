package handlers

import (
	"context"
	"encoding/json"
	"html/template"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"gitlens/ent"
	"gitlens/ent/enttest"
	"gitlens/ent/event"

	"github.com/gin-gonic/gin"
	_ "github.com/mattn/go-sqlite3"
)

func createFeedRepo(t *testing.T, client *ent.Client, userID int, githubID int64, owner, name string) *ent.Repository {
	t.Helper()
	r, err := client.Repository.Create().
		SetGithubID(githubID).
		SetOwner(owner).
		SetName(name).
		SetFullName(owner + "/" + name).
		SetHTMLURL("https://github.com/" + owner + "/" + name).
		SetDefaultBranch("main").
		SetUserID(userID).
		Save(context.Background())
	if err != nil {
		t.Fatalf("create repo: %v", err)
	}
	return r
}

func newTestFeedHandlerWithRepo(t *testing.T) (*FeedHandler, *ent.Client, int, *ent.Repository) {
	t.Helper()
	client := enttest.Open(t, "sqlite3", "file:"+t.TempDir()+"/test.db?_fk=1")

	u, err := client.User.Create().
		SetGithubID(100).
		SetLogin("testuser").
		SetAccessToken("token").
		Save(context.Background())
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	repo := createFeedRepo(t, client, u.ID, 1, "test", "repo")
	return NewFeedHandler(client), client, u.ID, repo
}

func newTestFeedHandler(t *testing.T) (*FeedHandler, *ent.Client, int) {
	t.Helper()
	handler, client, uid, _ := newTestFeedHandlerWithRepo(t)
	return handler, client, uid
}

func serveFeedRequestWithHeaders(handler gin.HandlerFunc, method, path string, userID int, body io.Reader, contentType, accept string) *httptest.ResponseRecorder {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	engine := gin.New()
	engine.Use(func(c *gin.Context) {
		c.Set("user_id", int64(userID))
	})
	engine.SetHTMLTemplate(template.Must(template.New("").Funcs(template.FuncMap{
		"contains":  func(s, substr string) bool { return true },
		"timeSince": func(t time.Time) string { return "1h ago" },
		"eventIcon": func(t string) string { return "" },
	}).Parse(`{{define "feed"}}<div class="feed-section">{{if gt .Count 0}}{{range .Groups}}<div class="feed-date-group">{{.Date}}{{range .Events}}<div class="feed-event">{{.Title}}</div>{{end}}</div>{{end}}{{else}}<div class="feed-empty">no events</div>{{end}}</div>{{end}}`)))
	engine.GET("/feed", handler)
	engine.POST("/feed/filter", handler)
	if body == nil {
		body = http.NoBody
	}
	req := httptest.NewRequest(method, path, body)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	engine.ServeHTTP(w, req)
	return w
}

func serveFeedRequest(handler gin.HandlerFunc, method, path string, userID int) *httptest.ResponseRecorder {
	return serveFeedRequestWithHeaders(handler, method, path, userID, nil, "", "")
}

func serveFeedJSONRequest(t *testing.T, handler gin.HandlerFunc, method, path string, userID int) (*httptest.ResponseRecorder, feedData) {
	t.Helper()
	w := serveFeedRequestWithHeaders(handler, method, path, userID, nil, "", "application/json")
	var data feedData
	if err := json.Unmarshal(w.Body.Bytes(), &data); err != nil {
		t.Fatalf("decode JSON response: %v; body=%s", err, w.Body.String())
	}
	return w, data
}

func flattenFeedEvents(data feedData) []feedEvent {
	var out []feedEvent
	for _, g := range data.Groups {
		out = append(out, g.Events...)
	}
	return out
}

func TestFeed_Empty(t *testing.T) {
	handler, _, uid, _ := newTestFeedHandlerWithRepo(t)

	w := serveFeedRequest(handler.Feed, "GET", "/feed", uid)
	if w.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", w.Code)
	}
	if !contains(w.Body.String(), "no events") {
		t.Errorf("expected empty state, got: %s", w.Body.String())
	}
}

func TestFeed_ZeroRepos(t *testing.T) {
	client := enttest.Open(t, "sqlite3", "file:"+t.TempDir()+"/test.db?_fk=1")
	u, err := client.User.Create().
		SetGithubID(101).
		SetLogin("norepos").
		SetAccessToken("token").
		Save(context.Background())
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	handler := NewFeedHandler(client)

	w, data := serveFeedJSONRequest(t, handler.Feed, "GET", "/feed", u.ID)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	if data.Count != 0 || len(data.Groups) != 0 {
		t.Errorf("expected empty feed, got count=%d groups=%d", data.Count, len(data.Groups))
	}
	if data.Repos == nil || len(data.Repos) != 0 {
		t.Errorf("expected empty repo list, got %#v", data.Repos)
	}
	if data.Repo != "" {
		t.Errorf("expected empty selected repo, got %q", data.Repo)
	}
}

func TestFeed_WithEvents(t *testing.T) {
	handler, client, uid, repo := newTestFeedHandlerWithRepo(t)

	now := time.Now()
	client.Event.Create().
		SetRepoID(repo.ID).
		SetType(event.TypeRelease).
		SetTitle("v1.0.0").
		SetURL("https://github.com/test/repo/releases/v1.0.0").
		SetTimestamp(now).
		Save(context.Background())

	client.Event.Create().
		SetRepoID(repo.ID).
		SetType(event.TypeWorkflowFailure).
		SetTitle("CI failed on main").
		SetURL("https://github.com/test/repo/actions/1").
		SetTimestamp(now.Add(-2 * time.Hour)).
		Save(context.Background())

	w := serveFeedRequest(handler.Feed, "GET", "/feed", uid)
	if w.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", w.Code)
	}
	body := w.Body.String()
	if !contains(body, "v1.0.0") {
		t.Errorf("expected title v1.0.0 in response, got: %s", body)
	}
	if !contains(body, "CI failed on main") {
		t.Errorf("expected 'CI failed on main' in response, got: %s", body)
	}
}

func TestFeed_FilterByType(t *testing.T) {
	handler, client, uid, repo := newTestFeedHandlerWithRepo(t)

	now := time.Now()
	client.Event.Create().
		SetRepoID(repo.ID).
		SetType(event.TypeRelease).
		SetTitle("v2.0.0").
		SetURL("https://github.com/test/repo/releases/v2.0.0").
		SetTimestamp(now).
		Save(context.Background())

	client.Event.Create().
		SetRepoID(repo.ID).
		SetType(event.TypePrMerge).
		SetTitle("feat: add magic").
		SetURL("https://github.com/test/repo/pull/42").
		SetTimestamp(now).
		Save(context.Background())

	w := serveFeedRequest(handler.Feed, "GET", "/feed?types=release", uid)
	if w.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", w.Code)
	}
	body := w.Body.String()
	if !contains(body, "v2.0.0") {
		t.Errorf("expected v2.0.0 in filtered response, got: %s", body)
	}
	if contains(body, "feat: add magic") {
		t.Errorf("did not expect PR event in release-only filter, got: %s", body)
	}
}

func TestFeed_FilterByTime(t *testing.T) {
	handler, client, uid, repo := newTestFeedHandlerWithRepo(t)

	now := time.Now()
	client.Event.Create().
		SetRepoID(repo.ID).
		SetType(event.TypeRelease).
		SetTitle("recent release").
		SetURL("https://github.com/test/repo/releases/1").
		SetTimestamp(now).
		Save(context.Background())

	client.Event.Create().
		SetRepoID(repo.ID).
		SetType(event.TypeRelease).
		SetTitle("old release").
		SetURL("https://github.com/test/repo/releases/2").
		SetTimestamp(now.Add(-30 * 24 * time.Hour)). // 30 days ago
		Save(context.Background())

	w := serveFeedRequest(handler.Feed, "GET", "/feed?since=24h", uid)
	if w.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", w.Code)
	}
	body := w.Body.String()
	if !contains(body, "recent release") {
		t.Errorf("expected recent release in 24h filter, got: %s", body)
	}
	if contains(body, "old release") {
		t.Errorf("did not expect old release in 24h filter, got: %s", body)
	}
}

func TestFeed_DateGrouping(t *testing.T) {
	handler, client, uid, repo := newTestFeedHandlerWithRepo(t)

	now := time.Now()
	client.Event.Create().
		SetRepoID(repo.ID).
		SetType(event.TypeRelease).
		SetTitle("today event").
		SetURL("https://github.com/test/repo/releases/today").
		SetTimestamp(now).
		Save(context.Background())

	client.Event.Create().
		SetRepoID(repo.ID).
		SetType(event.TypeRelease).
		SetTitle("yesterday event").
		SetURL("https://github.com/test/repo/releases/yesterday").
		SetTimestamp(now.Add(-25 * time.Hour)).
		Save(context.Background())

	w := serveFeedRequest(handler.Feed, "GET", "/feed?since=7d", uid)
	if w.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", w.Code)
	}
	body := w.Body.String()
	if !contains(body, "Today") {
		t.Errorf("expected 'Today' group in response, got: %s", body)
	}
	if !contains(body, "today event") {
		t.Errorf("expected 'today event' in response, got: %s", body)
	}
}

func TestFeed_PostFilter(t *testing.T) {
	handler, client, uid, repo := newTestFeedHandlerWithRepo(t)

	now := time.Now()
	client.Event.Create().
		SetRepoID(repo.ID).
		SetType(event.TypeWorkflowFailure).
		SetTitle("ci failure").
		SetURL("https://github.com/test/repo/actions/1").
		SetTimestamp(now).
		Save(context.Background())

	client.Event.Create().
		SetRepoID(repo.ID).
		SetType(event.TypePrMerge).
		SetTitle("pr merge").
		SetURL("https://github.com/test/repo/pull/1").
		SetTimestamp(now).
		Save(context.Background())

	w := serveFeedRequest(handler.FeedFilter, "POST", "/feed/filter", uid)
	if w.Code != http.StatusOK {
		t.Errorf("expected 200 on POST, got %d", w.Code)
	}
	body := w.Body.String()
	if !contains(body, "ci failure") {
		t.Errorf("expected ci failure in POST response, got: %s", body)
	}
}

func TestFeed_FailedRunsFirstAndJSON(t *testing.T) {
	handler, client, uid, repo := newTestFeedHandlerWithRepo(t)

	other := createFeedRepo(t, client, uid, 2, "Alpha", "Zed")
	third := createFeedRepo(t, client, uid, 3, "beta", "app")

	now := time.Now()
	// Older failure must still sort before newer non-failure events globally.
	client.Event.Create().
		SetRepoID(repo.ID).
		SetType(event.TypeWorkflowFailure).
		SetTitle("old failure").
		SetURL("https://github.com/test/repo/actions/1").
		SetTimestamp(now.Add(-80 * time.Hour)).
		Save(context.Background())
	client.Event.Create().
		SetRepoID(other.ID).
		SetType(event.TypeWorkflowFailure).
		SetTitle("new failure").
		SetURL("https://github.com/Alpha/Zed/actions/2").
		SetTimestamp(now.Add(-2 * time.Hour)).
		Save(context.Background())
	client.Event.Create().
		SetRepoID(repo.ID).
		SetType(event.TypeRelease).
		SetTitle("new release").
		SetURL("https://github.com/test/repo/releases/1").
		SetTimestamp(now).
		Save(context.Background())
	client.Event.Create().
		SetRepoID(third.ID).
		SetType(event.TypePrMerge).
		SetTitle("new pr merge").
		SetURL("https://github.com/beta/app/pull/1").
		SetTimestamp(now.Add(-1 * time.Hour)).
		Save(context.Background())

	w, data := serveFeedJSONRequest(t, handler.Feed, "GET", "/feed", uid)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
	if data.Count != 4 {
		t.Fatalf("expected count 4, got %d", data.Count)
	}
	if data.Repo != "" {
		t.Errorf("expected no selected repo, got %q", data.Repo)
	}
	wantRepos := []string{"Alpha/Zed", "beta/app", "test/repo"}
	if len(data.Repos) != len(wantRepos) {
		t.Fatalf("expected repos %v, got %v", wantRepos, data.Repos)
	}
	for i, want := range wantRepos {
		if data.Repos[i] != want {
			t.Errorf("expected repos[%d]=%q, got %q (all: %v)", i, want, data.Repos[i], data.Repos)
		}
	}
	events := flattenFeedEvents(data)
	if len(events) != 4 {
		t.Fatalf("expected 4 flattened events, got %d", len(events))
	}
	wantTitles := []string{"new failure", "old failure", "new release", "new pr merge"}
	for i, want := range wantTitles {
		if events[i].Title != want {
			t.Errorf("expected event[%d] title %q, got %q (all: %v)", i, want, events[i].Title, titlesOf(events))
		}
	}
	if events[0].Type != string(event.TypeWorkflowFailure) || events[1].Type != string(event.TypeWorkflowFailure) {
		t.Errorf("expected failures first, got types %q, %q", events[0].Type, events[1].Type)
	}
}

func TestFeed_RepoFilterAndReposList(t *testing.T) {
	handler, client, uid, repo := newTestFeedHandlerWithRepo(t)
	rocket := createFeedRepo(t, client, uid, 2, "acme", "rocket")
	createFeedRepo(t, client, uid, 3, "Beta", "app")

	now := time.Now()
	client.Event.Create().
		SetRepoID(repo.ID).
		SetType(event.TypeRelease).
		SetTitle("test repo release").
		SetURL("https://github.com/test/repo/releases/1").
		SetTimestamp(now).
		Save(context.Background())
	client.Event.Create().
		SetRepoID(rocket.ID).
		SetType(event.TypeRelease).
		SetTitle("rocket release").
		SetURL("https://github.com/acme/rocket/releases/1").
		SetTimestamp(now).
		Save(context.Background())

	w, data := serveFeedJSONRequest(t, handler.Feed, "GET", "/feed?repo=acme/rocket", uid)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	if data.Repo != "acme/rocket" {
		t.Errorf("expected selected repo acme/rocket, got %q", data.Repo)
	}
	wantRepos := []string{"acme/rocket", "Beta/app", "test/repo"}
	if len(data.Repos) != len(wantRepos) {
		t.Fatalf("expected repos %v, got %v", wantRepos, data.Repos)
	}
	for i, want := range wantRepos {
		if data.Repos[i] != want {
			t.Errorf("expected repos[%d]=%q, got %q", i, want, data.Repos[i])
		}
	}
	if data.Count != 1 {
		t.Fatalf("expected count 1, got %d", data.Count)
	}
	events := flattenFeedEvents(data)
	if len(events) != 1 || events[0].Title != "rocket release" {
		t.Errorf("expected only rocket release, got %v", titlesOf(events))
	}

	// Unknown repo yields an empty feed but still returns the repo list.
	w, data = serveFeedJSONRequest(t, handler.Feed, "GET", "/feed?repo=unknown/nope", uid)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	if data.Count != 0 || len(data.Groups) != 0 {
		t.Errorf("expected empty feed for unknown repo, got count=%d groups=%d", data.Count, len(data.Groups))
	}
	if data.Repo != "" {
		t.Errorf("expected empty selected repo for unknown repo, got %q", data.Repo)
	}
	if len(data.Repos) != 3 {
		t.Errorf("expected repo list to be preserved, got %v", data.Repos)
	}

	// POST form repo filter.
	form := url.Values{}
	form.Set("repo", "acme/rocket")
	pw := serveFeedRequestWithHeaders(handler.FeedFilter, "POST", "/feed/filter", uid, strings.NewReader(form.Encode()), "application/x-www-form-urlencoded", "application/json")
	if pw.Code != http.StatusOK {
		t.Fatalf("expected 200 on POST, got %d", pw.Code)
	}
	var postData feedData
	if err := json.Unmarshal(pw.Body.Bytes(), &postData); err != nil {
		t.Fatalf("decode POST JSON: %v", err)
	}
	if postData.Repo != "acme/rocket" || postData.Count != 1 {
		t.Errorf("expected POST repo filter to select acme/rocket with count 1, got repo=%q count=%d", postData.Repo, postData.Count)
	}
}

func TestFeed_CrossUserEventExclusion(t *testing.T) {
	handler, client, uid, repo := newTestFeedHandlerWithRepo(t)

	otherUser, err := client.User.Create().
		SetGithubID(200).
		SetLogin("otheruser").
		SetAccessToken("other-token").
		Save(context.Background())
	if err != nil {
		t.Fatalf("create other user: %v", err)
	}
	otherRepo := createFeedRepo(t, client, otherUser.ID, 50, "other", "secret")

	now := time.Now()
	client.Event.Create().
		SetRepoID(repo.ID).
		SetType(event.TypeRelease).
		SetTitle("own release").
		SetURL("https://github.com/test/repo/releases/1").
		SetTimestamp(now.Add(-1 * time.Hour)).
		Save(context.Background())
	client.Event.Create().
		SetRepoID(otherRepo.ID).
		SetType(event.TypeWorkflowFailure).
		SetTitle("other user failure").
		SetURL("https://github.com/other/secret/actions/1").
		SetTimestamp(now).
		Save(context.Background())

	w, data := serveFeedJSONRequest(t, handler.Feed, "GET", "/feed", uid)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}
	if data.Count != 1 {
		t.Fatalf("expected count 1, got %d", data.Count)
	}
	if len(data.Repos) != 1 || data.Repos[0] != "test/repo" {
		t.Errorf("expected only own repo in repo list, got %v", data.Repos)
	}
	events := flattenFeedEvents(data)
	if len(events) != 1 || events[0].Title != "own release" {
		t.Errorf("expected only own event, got %v", titlesOf(events))
	}
	body := w.Body.String()
	if contains(body, "other user failure") {
		t.Errorf("cross-user event leaked into feed: %s", body)
	}
}

func titlesOf(events []feedEvent) []string {
	out := make([]string, 0, len(events))
	for _, e := range events {
		out = append(out, e.Title)
	}
	return out
}

// contains is a helper to check substring
func contains(s, substr string) bool {
	for i := 0; i <= len(s)-len(substr); i++ {
		if s[i:i+len(substr)] == substr {
			return true
		}
	}
	return false
}
