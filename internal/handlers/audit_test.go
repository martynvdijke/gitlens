package handlers

import (
	"context"
	"database/sql"
	"encoding/json"
	"html/template"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"gitlens/ent"
	"gitlens/ent/auditlog"
	"gitlens/ent/enttest"
	"gitlens/internal/audit"
	"gitlens/internal/auth"
	"gitlens/internal/middleware"

	"github.com/gin-gonic/gin"
	_ "github.com/mattn/go-sqlite3"
)

func newAuditTestClient(t *testing.T) *ent.Client {
	t.Helper()
	return enttest.Open(t, "sqlite3", "file:"+t.TempDir()+"/audit.db?_fk=1")
}

func createAuditUser(t *testing.T, client *ent.Client, login string, admin bool) *ent.User {
	t.Helper()
	u, err := client.User.Create().
		SetGithubID(int64(len(login)*1000 + 7)).
		SetLogin(login).
		SetAccessToken("gho_secret_access_token").
		SetIsAdmin(admin).
		Save(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func TestAuditLogSchemaAndRecord(t *testing.T) {
	client := newAuditTestClient(t)
	u := createAuditUser(t, client, "alice", true)

	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/settings/interval", nil)
	c.Request.RemoteAddr = "203.0.113.8:54321"
	c.Request.Header.Set("User-Agent", "AuditTest/1.0")
	c.Request.Header.Set("X-Forwarded-For", "1.2.3.4")
	c.Set("user_id", int64(u.ID))

	audit.Record(c, client, audit.Event{
		AuthMethod: "session",
		Action:     "settings.interval.update",
		EntityType: "user",
		EntityID:   "7",
		Summary:    "alice updated sync interval",
		Metadata:   map[string]any{"interval_minutes": 30},
	})

	rows, err := client.AuditLog.Query().All(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("expected 1 audit row, got %d", len(rows))
	}
	row := rows[0]
	if row.Action != "settings.interval.update" || row.ActorUsername != "alice" || row.ActorID != strconv.Itoa(u.ID) || row.ActorRole != "admin" || row.ActorType != "admin" {
		t.Fatalf("unexpected actor/action: %+v", row)
	}
	if row.IP != "203.0.113.8" {
		t.Fatalf("expected peer IP without trusting XFF, got %q", row.IP)
	}
	if row.UserAgent != "AuditTest/1.0" {
		t.Fatalf("unexpected user agent %q", row.UserAgent)
	}
	if row.Outcome != "success" || row.EntityType != "user" || row.EntityID != "7" {
		t.Fatalf("unexpected outcome/entity: %+v", row)
	}
	var meta map[string]any
	if err := json.Unmarshal([]byte(row.Metadata), &meta); err != nil {
		t.Fatalf("metadata not JSON: %v", err)
	}
	if meta["interval_minutes"] != float64(30) {
		t.Fatalf("unexpected metadata: %v", meta)
	}
	// Newest-first ordering and basic query work.
	got, total, err := audit.Query(context.Background(), client, audit.Filter{Action: "settings.interval.update"})
	if err != nil || total != 1 || len(got) != 1 {
		t.Fatalf("query failed: total=%d len=%d err=%v", total, len(got), err)
	}
}

func TestAuditLoginSuccessAndFailure(t *testing.T) {
	tokenSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"access_token":"super_secret_github_token"}`))
	}))
	defer tokenSrv.Close()
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"id": 4242, "login": "loginuser", "name": "Login User",
			"avatar_url": "https://avatars.example.com/u/4242",
		})
	}))
	defer apiSrv.Close()

	handler, _, client := newTestAuthHandler(t, tokenSrv.URL, apiSrv.URL)
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.SetHTMLTemplate(template.Must(template.New("index.html").Parse(`<html>{{.Error}}</html>`)))
	engine.GET("/auth/github/callback", handler.Callback)

	call := func(query string) {
		req := httptest.NewRequest(http.MethodGet, "/auth/github/callback"+query, nil)
		req.RemoteAddr = "198.51.100.10:5555"
		req.Header.Set("User-Agent", "audit-login-test")
		req.Header.Set("X-Forwarded-For", "9.9.9.9")
		w := httptest.NewRecorder()
		engine.ServeHTTP(w, req)
	}

	// Failure: missing code.
	call("")
	failRows, err := client.AuditLog.Query().Where(auditlog.ActionEQ("auth.login.failure")).All(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(failRows) != 1 {
		t.Fatalf("expected 1 login failure row, got %d", len(failRows))
	}
	if failRows[0].Outcome != "failure" || failRows[0].AuthMethod != "oauth" || failRows[0].IP != "198.51.100.10" {
		t.Fatalf("unexpected failure row: %+v", failRows[0])
	}

	// Success: OAuth callback provisions user and issues session.
	call("?code=valid")
	okRows, err := client.AuditLog.Query().Where(auditlog.ActionEQ("auth.login.success")).All(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(okRows) != 1 {
		t.Fatalf("expected 1 login success row, got %d", len(okRows))
	}
	row := okRows[0]
	if row.ActorUsername != "loginuser" || row.ActorType != "admin" || row.AuthMethod != "oauth" || row.Outcome != "success" {
		t.Fatalf("unexpected success row: %+v", row)
	}
	if row.IP != "198.51.100.10" || row.UserAgent != "audit-login-test" {
		t.Fatalf("unexpected ip/ua: %q %q", row.IP, row.UserAgent)
	}
	if strings.Contains(row.Metadata, "super_secret_github_token") || strings.Contains(row.Summary, "super_secret_github_token") {
		t.Fatalf("access token leaked into audit: %+v", row)
	}
}

func TestAuditAPITokenCreateRecordsEntityAndRedactsSecret(t *testing.T) {
	client := newAuditTestClient(t)
	u := createAuditUser(t, client, "tokenuser", false)
	h := NewApiTokenHandler(client)

	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.POST("/api/tokens", func(c *gin.Context) {
		c.Set("user_id", int64(u.ID))
		c.Next()
	}, h.Create)

	form := url.Values{"name": {"ci-deploy"}}
	req := httptest.NewRequest(http.MethodPost, "/api/tokens", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.RemoteAddr = "203.0.113.77:1234"
	req.Header.Set("User-Agent", "audit-token-test")
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("create token status = %d body=%s", w.Code, w.Body.String())
	}
	var resp struct {
		ID    int    `json:"id"`
		Name  string `json:"name"`
		Token string `json:"token"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(resp.Token, "glt_") {
		t.Fatalf("expected plaintext token in create response, got %q", resp.Token)
	}

	rows, err := client.AuditLog.Query().Where(auditlog.ActionEQ("auth.token.create")).All(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("expected 1 token create audit row, got %d", len(rows))
	}
	row := rows[0]
	if row.ActorUsername != "tokenuser" || row.ActorID != strconv.Itoa(u.ID) || row.EntityType != "api_token" || row.EntityID != strconv.Itoa(resp.ID) {
		t.Fatalf("unexpected token audit row: %+v", row)
	}
	if row.IP != "203.0.113.77" || row.Outcome != "success" {
		t.Fatalf("unexpected ip/outcome: %+v", row)
	}
	if !strings.Contains(row.Metadata, "ci-deploy") {
		t.Fatalf("expected token name in metadata, got %s", row.Metadata)
	}
	all, err := client.AuditLog.Query().All(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range all {
		if strings.Contains(r.Metadata, resp.Token) || strings.Contains(r.Summary, resp.Token) || strings.Contains(r.Metadata, middleware.HashToken(resp.Token)) {
			t.Fatalf("plaintext token or hash leaked into audit row %d", r.ID)
		}
	}

	// Revoke should be audited explicitly too.
	revokeEngine := gin.New()
	revokeEngine.DELETE("/api/tokens/:id", func(c *gin.Context) {
		c.Set("user_id", int64(u.ID))
		c.Next()
	}, h.Revoke)
	req = httptest.NewRequest(http.MethodDelete, "/api/tokens/"+strconv.Itoa(resp.ID), nil)
	req.Header.Set("Accept", "application/json")
	req.RemoteAddr = "203.0.113.77:1234"
	w = httptest.NewRecorder()
	revokeEngine.ServeHTTP(w, req)
	if w.Code != http.StatusNoContent {
		t.Fatalf("revoke status = %d body=%s", w.Code, w.Body.String())
	}
	revRows, _ := client.AuditLog.Query().Where(auditlog.ActionEQ("auth.token.revoke")).All(context.Background())
	if len(revRows) != 1 || revRows[0].EntityID != strconv.Itoa(resp.ID) {
		t.Fatalf("unexpected revoke rows: %+v", revRows)
	}
}

func TestAuditDeviceApproveAndTokenMint(t *testing.T) {
	env := newDeviceTestEnv(t)
	start := startDevice(t, env)
	page := signedInGetPage(env, "/auth/device?code="+start.UserCode, int64(env.user.ID))
	csrf, csrfCookie := pageCSRF(t, page)
	sessionCookie := &http.Cookie{Name: "gitlens_session", Value: env.sessions.Set(int64(env.user.ID))}

	form := url.Values{"code": {start.UserCode}, "csrf_token": {csrf}}
	req := httptest.NewRequest(http.MethodPost, "/auth/device/approve", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "http://example.com")
	req.Header.Set("User-Agent", "audit-device-browser")
	req.RemoteAddr = "198.51.100.44:4444"
	req.AddCookie(csrfCookie)
	req.AddCookie(sessionCookie)
	w := httptest.NewRecorder()
	env.engine.ServeHTTP(w, req)
	if w.Code != http.StatusSeeOther {
		t.Fatalf("approve status = %d body=%s", w.Code, w.Body.String())
	}

	rows, err := env.client.AuditLog.Query().Where(auditlog.ActionEQ("auth.device.approve")).All(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("expected 1 device approve row, got %d", len(rows))
	}
	row := rows[0]
	if row.ActorUsername != "alice" || row.ActorID != strconv.Itoa(env.user.ID) || row.EntityType != "device" || row.Outcome != "success" {
		t.Fatalf("unexpected approve row: %+v", row)
	}
	if row.IP != "198.51.100.44" || row.UserAgent != "audit-device-browser" {
		t.Fatalf("unexpected ip/ua: %q %q", row.IP, row.UserAgent)
	}
	if !strings.Contains(row.Metadata, "Test TV") {
		t.Fatalf("expected device name in metadata, got %s", row.Metadata)
	}
	if strings.Contains(row.Metadata, start.UserCode) || strings.Contains(row.Summary, start.UserCode) || strings.Contains(row.Metadata, start.DeviceCode) {
		t.Fatalf("device code leaked into audit: %+v", row)
	}

	pw := pollDevice(env, start.DeviceCode)
	if pw.Code != http.StatusOK {
		t.Fatalf("poll status = %d body=%s", pw.Code, pw.Body.String())
	}
	mintRows, err := env.client.AuditLog.Query().Where(auditlog.ActionEQ("auth.device.token.mint")).All(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(mintRows) != 1 {
		t.Fatalf("expected 1 token mint row, got %d", len(mintRows))
	}
	mint := mintRows[0]
	if mint.ActorUsername != "alice" || mint.AuthMethod != "device" || mint.EntityType != "api_token" || mint.EntityID == "" {
		t.Fatalf("unexpected mint row: %+v", mint)
	}
	var pollResp struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(pw.Body.Bytes(), &pollResp)
	if pollResp.Token != "" && strings.Contains(mint.Metadata, pollResp.Token) {
		t.Fatalf("minted plaintext token leaked into audit")
	}
}

func TestAuditAdminQueryAuthAndFilters(t *testing.T) {
	client := newAuditTestClient(t)
	admin := createAuditUser(t, client, "root", true)
	regular := createAuditUser(t, client, "bob", false)

	db, err := sql.Open("sqlite3", "file:"+t.TempDir()+"/sessions.db?_fk=1")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	store := middleware.NewSessionStore(db)
	adminSession := store.Set(int64(admin.ID))
	regularSession := store.Set(int64(regular.ID))

	// Seed rows via the helper.
	seed := func(action, entityType, entityID, ip, outcome string) {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/x", nil)
		c.Request.RemoteAddr = ip + ":1111"
		c.Set("user_id", int64(admin.ID))
		audit.Record(c, client, audit.Event{
			Action: action, EntityType: entityType, EntityID: entityID, Outcome: outcome,
			Summary:  "seeded " + action,
			Metadata: map[string]any{"n": 1},
		})
	}
	seed("repository.sync", "repository", "10", "203.0.113.1", "success")
	seed("pr.merge", "pull_request", "10:5", "203.0.113.2", "success")
	seed("pr.close", "pull_request", "10:6", "203.0.113.3", "denied")

	h := NewAdminHandler(client, nil)
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	api := engine.Group("/api")
	api.Use(middleware.AuthOrToken(store, client), middleware.AdminRequired(client))
	api.GET("/audit", h.AuditList)

	get := func(path string, session string, htmx bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		if session != "" {
			req.AddCookie(&http.Cookie{Name: "gitlens_session", Value: session})
		}
		if htmx {
			req.Header.Set("HX-Request", "true")
		}
		w := httptest.NewRecorder()
		engine.ServeHTTP(w, req)
		return w
	}

	// Unauthenticated -> 401.
	if w := get("/api/audit", "", false); w.Code != http.StatusUnauthorized {
		t.Fatalf("unauth status = %d", w.Code)
	}
	// Non-admin -> 403 (HTMX request avoids redirect).
	if w := get("/api/audit", regularSession, true); w.Code != http.StatusForbidden {
		t.Fatalf("non-admin status = %d", w.Code)
	}
	// Admin -> 200 newest first with total.
	w := get("/api/audit", adminSession, false)
	if w.Code != http.StatusOK {
		t.Fatalf("admin status = %d body=%s", w.Code, w.Body.String())
	}
	var payload struct {
		Entries []audit.JSONEntry `json:"entries"`
		Total   int               `json:"total"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Total != 3 || len(payload.Entries) != 3 {
		t.Fatalf("expected 3 entries, got total=%d len=%d", payload.Total, len(payload.Entries))
	}
	if payload.Entries[0].Action != "pr.close" || payload.Entries[2].Action != "repository.sync" {
		t.Fatalf("expected newest-first ordering, got %q ... %q", payload.Entries[0].Action, payload.Entries[2].Action)
	}

	// Filters: action, entity_type, entity_id, ip, status, actor, limit/offset.
	check := func(query string, wantTotal int, wantFirstAction string) {
		t.Helper()
		w := get("/api/audit?"+query, adminSession, false)
		if w.Code != http.StatusOK {
			t.Fatalf("filter %s status = %d", query, w.Code)
		}
		var p struct {
			Entries []audit.JSONEntry `json:"entries"`
			Total   int               `json:"total"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil {
			t.Fatal(err)
		}
		if p.Total != wantTotal {
			t.Fatalf("filter %s total = %d want %d", query, p.Total, wantTotal)
		}
		if wantTotal > 0 && (len(p.Entries) == 0 || p.Entries[0].Action != wantFirstAction) {
			t.Fatalf("filter %s first action = %+v want %s", query, p.Entries, wantFirstAction)
		}
	}
	check("action=pr.merge", 1, "pr.merge")
	check("action=pr.*", 2, "pr.close")
	check("entity_type=pull_request&entity_id=10:5", 1, "pr.merge")
	check("ip=203.0.113.3", 1, "pr.close")
	check("status=denied", 1, "pr.close")
	check("actor=root", 3, "pr.close")
	check("limit=1&offset=1", 3, "pr.merge")
	check("from=2099-01-01", 0, "")

	// HTML admin viewer renders.
	engine.SetHTMLTemplate(template.Must(template.ParseFiles("../../views/admin_audit.html")))
	engineAdmin := gin.New()
	engineAdmin.SetHTMLTemplate(template.Must(template.ParseFiles("../../views/admin_audit.html")))
	engineAdmin.GET("/admin/audit", func(c *gin.Context) {
		c.Set("user_id", int64(admin.ID))
		c.Next()
	}, h.AuditPage)
	req := httptest.NewRequest(http.MethodGet, "/admin/audit?action=pr.merge", nil)
	hrec := httptest.NewRecorder()
	engineAdmin.ServeHTTP(hrec, req)
	if hrec.Code != http.StatusOK || !strings.Contains(hrec.Body.String(), "pr.merge") {
		t.Fatalf("audit page status=%d body=%s", hrec.Code, hrec.Body.String())
	}
}

func TestAuditSecretRedaction(t *testing.T) {
	client := newAuditTestClient(t)
	u := createAuditUser(t, client, "redactor", true)

	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/admin/gotify", nil)
	c.Request.RemoteAddr = "203.0.113.99:9999"
	c.Request.Header.Set("Authorization", "Bearer glt_supersecret_authorization")
	c.Request.Header.Set("Cookie", "gitlens_session=supersecret_cookie")
	c.Set("user_id", int64(u.ID))

	audit.Record(c, client, audit.Event{
		Action: "admin.gotify.update", EntityType: "admin_config", EntityID: "1",
		Summary: "updated Gotify settings",
		Metadata: map[string]any{
			"gotify_url":           "https://gotify.example.com",
			"gotify_token":         "gotify_secret_token_value",
			"password":             "hunter2-password",
			"api_key":              "fcm_api_key_secret",
			"authorization":        "Bearer glt_supersecret_authorization",
			"cookie":               "gitlens_session=supersecret_cookie",
			"service_account_json": `{"private_key":"secret-key-material"}`,
			"nested":               map[string]any{"session_token": "nested_session_secret", "safe": "visible"},
			"safe_list":            []any{"ok", "fine"},
			"fcm_project_id":       "my-project",
		},
	})

	row, err := client.AuditLog.Query().Only(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	meta := row.Metadata
	for _, secret := range []string{
		"gotify_secret_token_value", "hunter2-password", "fcm_api_key_secret",
		"glt_supersecret_authorization", "supersecret_cookie", "nested_session_secret",
		"secret-key-material", "private_key",
	} {
		if strings.Contains(meta, secret) {
			t.Fatalf("secret %q leaked into metadata: %s", secret, meta)
		}
	}
	if !strings.Contains(meta, "https://gotify.example.com") || !strings.Contains(meta, "my-project") || !strings.Contains(meta, "visible") {
		t.Fatalf("safe metadata lost: %s", meta)
	}
	if !strings.Contains(meta, "redacted") {
		t.Fatalf("expected redaction marker in metadata: %s", meta)
	}
}

func TestAuditMiddlewareFallbackAndExplicitMarker(t *testing.T) {
	client := newAuditTestClient(t)
	u := createAuditUser(t, client, "middlewareuser", true)

	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.Use(func(c *gin.Context) {
		c.Set("user_id", int64(u.ID))
		c.Next()
	})
	engine.Use(audit.Middleware(client))
	engine.POST("/mutate/:id", func(c *gin.Context) {
		c.Status(http.StatusOK)
	})
	engine.POST("/explicit/:id", func(c *gin.Context) {
		audit.Record(c, client, audit.Event{
			Action: "entity.update", EntityType: "thing", EntityID: c.Param("id"),
			Summary: "explicit update",
		})
		c.Status(http.StatusOK)
	})
	engine.POST("/denied/:id", func(c *gin.Context) {
		c.Status(http.StatusForbidden)
	})

	do := func(path string) {
		req := httptest.NewRequest(http.MethodPost, path, nil)
		req.RemoteAddr = "198.51.100.70:3210"
		w := httptest.NewRecorder()
		engine.ServeHTTP(w, req)
	}
	do("/mutate/5")
	do("/explicit/6")
	do("/denied/7")

	rows, err := client.AuditLog.Query().Order(ent.Asc(auditlog.FieldID)).All(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 {
		t.Fatalf("expected 3 rows (fallback, explicit, denied), got %d", len(rows))
	}
	if rows[0].Action != "http.post./mutate/:id" || rows[0].ActorUsername != "middlewareuser" || rows[0].IP != "198.51.100.70" || rows[0].Outcome != "success" || rows[0].HTTPStatus != http.StatusOK {
		t.Fatalf("unexpected fallback row: %+v", rows[0])
	}
	if rows[1].Action != "entity.update" || rows[1].EntityID != "6" {
		t.Fatalf("unexpected explicit row: %+v", rows[1])
	}
	if rows[2].Action != "http.post./denied/:id" || rows[2].Outcome != "denied" || rows[2].HTTPStatus != http.StatusForbidden {
		t.Fatalf("unexpected denied row: %+v", rows[2])
	}
}

func TestAuditLogoutRecordsActor(t *testing.T) {
	handler, store, client := newTestAuthHandler(t, "", "")
	u := createAuditUser(t, client, "logoutuser", false)
	sessionID := store.Set(int64(u.ID))

	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.POST("/auth/logout", handler.Logout)
	req := httptest.NewRequest(http.MethodPost, "/auth/logout", nil)
	req.AddCookie(&http.Cookie{Name: "gitlens_session", Value: sessionID})
	req.RemoteAddr = "198.51.100.55:5555"
	w := httptest.NewRecorder()
	engine.ServeHTTP(w, req)
	if w.Code != http.StatusFound {
		t.Fatalf("logout status = %d", w.Code)
	}
	rows, err := client.AuditLog.Query().Where(auditlog.ActionEQ("auth.logout")).All(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].ActorUsername != "logoutuser" || rows[0].IP != "198.51.100.55" {
		t.Fatalf("unexpected logout rows: %+v", rows)
	}
	if strings.Contains(rows[0].Metadata, sessionID) {
		t.Fatalf("session id leaked into audit metadata")
	}
}

// keep imports used when helpers change
var _ = auth.ErrDeviceNotFound
var _ = audit.OutcomeForStatus
