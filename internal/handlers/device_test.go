package handlers

import (
	"context"
	"database/sql"
	"encoding/json"
	"html/template"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"gitlens/ent"
	"gitlens/ent/enttest"
	"gitlens/internal/auth"
	"gitlens/internal/middleware"

	"github.com/gin-gonic/gin"
	_ "github.com/mattn/go-sqlite3"
)

type deviceTestEnv struct {
	engine   *gin.Engine
	client   *ent.Client
	handler  *DeviceHandler
	sessions *middleware.SessionStore
	db       *sql.DB
	user     *ent.User
}

func newDeviceTestEnv(t *testing.T) *deviceTestEnv {
	t.Helper()
	gin.SetMode(gin.TestMode)
	t.Setenv("APP_URL", "https://gitlens.example.com")
	client := enttest.Open(t, "sqlite3", "file:"+t.TempDir()+"/test.db?_fk=1")
	db, err := sql.Open("sqlite3", "file:"+t.TempDir()+"/device.db?_fk=1")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	sessions := middleware.NewSessionStore(db)
	store := auth.NewDeviceStore(db)
	h := NewDeviceHandler(client, store, sessions)

	tmpl := template.Must(template.ParseFiles("../../views/device.html"))
	engine := gin.New()
	engine.SetHTMLTemplate(tmpl)
	engine.POST("/auth/device/start", h.Start)
	engine.POST("/auth/device/poll", h.Poll)
	engine.GET("/auth/device", h.Page)
	engine.POST("/auth/device/approve", middleware.CSRF(), h.Approve)
	engine.POST("/auth/device/deny", middleware.CSRF(), h.Deny)

	u, err := client.User.Create().
		SetGithubID(1001).
		SetLogin("alice").
		SetName("Alice Example").
		SetAccessToken("gho_test").
		SetOidcEmail("alice@example.com").
		SetIsAdmin(true).
		Save(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return &deviceTestEnv{engine: engine, client: client, handler: h, sessions: sessions, db: db, user: u}
}

func deviceStartRequest(t *testing.T, env *deviceTestEnv, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/auth/device/start", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "GitLens-Android/1.54")
	req.RemoteAddr = "203.0.113.5:54321"
	w := httptest.NewRecorder()
	env.engine.ServeHTTP(w, req)
	return w
}

type deviceStartPayload struct {
	DeviceCode              string `json:"device_code"`
	UserCode                string `json:"user_code"`
	VerificationURI         string `json:"verification_uri"`
	VerificationURIComplete string `json:"verification_uri_complete"`
	ExpiresIn               int    `json:"expires_in"`
	Interval                int    `json:"interval"`
}

func startDevice(t *testing.T, env *deviceTestEnv) deviceStartPayload {
	t.Helper()
	w := deviceStartRequest(t, env, `{"device_name":"Test TV"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("start: %d %s", w.Code, w.Body.String())
	}
	var payload deviceStartPayload
	if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	return payload
}

func pollDevice(env *deviceTestEnv, deviceCode string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/auth/device/poll", strings.NewReader(`{"device_code":"`+deviceCode+`"}`))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = "203.0.113.5:54321"
	w := httptest.NewRecorder()
	env.engine.ServeHTTP(w, req)
	return w
}

func signedInGetPage(env *deviceTestEnv, path string, userID int64) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if userID != 0 {
		req.AddCookie(&http.Cookie{Name: "gitlens_session", Value: env.sessions.Set(userID)})
	}
	w := httptest.NewRecorder()
	env.engine.ServeHTTP(w, req)
	return w
}

var csrfTokenRE = regexp.MustCompile(`name="csrf_token" value="([^"]+)"`)

func pageCSRF(t *testing.T, w *httptest.ResponseRecorder) (string, *http.Cookie) {
	t.Helper()
	m := csrfTokenRE.FindStringSubmatch(w.Body.String())
	if len(m) != 2 {
		t.Fatalf("no csrf token in page: %s", w.Body.String())
	}
	for _, c := range w.Result().Cookies() {
		if c.Name == deviceCSRFCookieName {
			return m[1], c
		}
	}
	t.Fatal("no csrf cookie in page response")
	return "", nil
}

func postDeviceForm(env *deviceTestEnv, path, code, csrf string, csrfCookie *http.Cookie, sessionCookie *http.Cookie, origin string) *httptest.ResponseRecorder {
	form := url.Values{"code": {code}, "csrf_token": {csrf}}
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	if csrfCookie != nil {
		req.AddCookie(csrfCookie)
	}
	if sessionCookie != nil {
		req.AddCookie(sessionCookie)
	}
	w := httptest.NewRecorder()
	env.engine.ServeHTTP(w, req)
	return w
}

func TestDeviceStartAndPollShapeAndNoStore(t *testing.T) {
	env := newDeviceTestEnv(t)
	w := deviceStartRequest(t, env, `{"device_name":"  Test TV  "}`)
	if w.Code != http.StatusOK {
		t.Fatalf("start = %d %s", w.Code, w.Body.String())
	}
	if got := w.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q", got)
	}
	var payload deviceStartPayload
	if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.UserCode) != 6 || !auth.ValidUserCode(payload.UserCode) {
		t.Fatalf("user_code = %q", payload.UserCode)
	}
	if len(payload.DeviceCode) != 43 {
		t.Fatalf("device_code len = %d", len(payload.DeviceCode))
	}
	if payload.VerificationURI != "https://gitlens.example.com/auth/device" {
		t.Fatalf("verification_uri = %q", payload.VerificationURI)
	}
	if payload.VerificationURIComplete != payload.VerificationURI+"?code="+payload.UserCode {
		t.Fatalf("verification_uri_complete = %q", payload.VerificationURIComplete)
	}
	if payload.ExpiresIn != 600 || payload.Interval != 2 {
		t.Fatalf("expires_in=%d interval=%d", payload.ExpiresIn, payload.Interval)
	}

	// Pending poll works without cookies or Origin.
	pw := pollDevice(env, payload.DeviceCode)
	if pw.Code != http.StatusBadRequest {
		t.Fatalf("pending poll = %d %s", pw.Code, pw.Body.String())
	}
	if pw.Header().Get("Cache-Control") != "no-store" || pw.Header().Get("Retry-After") != "2" {
		t.Fatalf("headers = %v", pw.Header())
	}
	var perr map[string]string
	_ = json.Unmarshal(pw.Body.Bytes(), &perr)
	if perr["error"] != "authorization_pending" || perr["error_description"] == "" {
		t.Fatalf("pending body = %s", pw.Body.String())
	}

	// Immediate second poll gets slow_down with Retry-After 5.
	sw := pollDevice(env, payload.DeviceCode)
	if sw.Code != http.StatusBadRequest || sw.Header().Get("Retry-After") != "5" {
		t.Fatalf("slow poll = %d headers %v", sw.Code, sw.Header())
	}
	_ = json.Unmarshal(sw.Body.Bytes(), &perr)
	if perr["error"] != "slow_down" {
		t.Fatalf("slow body = %s", sw.Body.String())
	}

	// Default device name from User-Agent when body omits it.
	w2 := deviceStartRequest(t, env, ``)
	if w2.Code != http.StatusOK {
		t.Fatalf("default start = %d", w2.Code)
	}
}

func TestDevicePageRequiresLoginAndShowsState(t *testing.T) {
	env := newDeviceTestEnv(t)
	start := startDevice(t, env)

	// Signed-out visitors are sent to the normal login with next preserved.
	w := signedInGetPage(env, "/auth/device?code="+start.UserCode, 0)
	if w.Code != http.StatusSeeOther {
		t.Fatalf("signed-out page = %d", w.Code)
	}
	loc := w.Header().Get("Location")
	if !strings.Contains(loc, "/auth/") || !strings.Contains(loc, "next="+url.QueryEscape("/auth/device?code="+start.UserCode)) {
		t.Fatalf("login redirect = %q", loc)
	}

	// Signed in with lowercase/grouped code shows the pending state and form.
	grouped := strings.ToLower(auth.FormatUserCode(start.UserCode))
	w = signedInGetPage(env, "/auth/device?code="+url.QueryEscape(grouped), int64(env.user.ID))
	if w.Code != http.StatusOK {
		t.Fatalf("signed-in page = %d %s", w.Code, w.Body.String())
	}
	body := w.Body.String()
	for _, want := range []string{"Approve device sign-in", "Test TV", "name=\"csrf_token\"", "name=\"code\"", "maxlength=\"9\"", "autocomplete=\"off\"", "placeholder=\"ABC123\"", `value="` + start.UserCode + `"`, "/auth/device/approve", "/auth/device/deny", "203.0.113.5", "Only approve"} {
		if !strings.Contains(body, want) {
			t.Errorf("page missing %q", want)
		}
	}
	if w.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("page Cache-Control = %q", w.Header().Get("Cache-Control"))
	}

	// Malformed and unknown codes render invalid states.
	w = signedInGetPage(env, "/auth/device?code=bad", int64(env.user.ID))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Not valid") {
		t.Fatalf("invalid code page = %d %s", w.Code, w.Body.String())
	}
	w = signedInGetPage(env, "/auth/device?code=ZZZZZZ", int64(env.user.ID))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Not valid") {
		t.Fatalf("unknown code page = %d", w.Code)
	}
	w = signedInGetPage(env, "/auth/device", int64(env.user.ID))
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "six-character code") {
		t.Fatalf("empty code page = %d", w.Code)
	}
}

func TestDeviceApproveRequiresLoginCSRFAndMintsRevocableToken(t *testing.T) {
	env := newDeviceTestEnv(t)
	start := startDevice(t, env)

	// Fetch a CSRF token/cookie from the signed-in page.
	page := signedInGetPage(env, "/auth/device?code="+start.UserCode, int64(env.user.ID))
	csrf, csrfCookie := pageCSRF(t, page)
	sessionCookie := &http.Cookie{Name: "gitlens_session", Value: env.sessions.Set(int64(env.user.ID))}

	// Missing Origin (existing CSRF middleware) is rejected.
	w := postDeviceForm(env, "/auth/device/approve", start.UserCode, csrf, csrfCookie, sessionCookie, "")
	if w.Code != http.StatusForbidden {
		t.Fatalf("no origin approve = %d", w.Code)
	}
	// Missing/wrong form token is rejected.
	w = postDeviceForm(env, "/auth/device/approve", start.UserCode, "wrong-token", csrfCookie, sessionCookie, "http://example.com")
	if w.Code != http.StatusForbidden {
		t.Fatalf("bad form csrf approve = %d", w.Code)
	}
	// Signed-out POST is redirected to login.
	w = postDeviceForm(env, "/auth/device/approve", start.UserCode, csrf, csrfCookie, nil, "http://example.com")
	if w.Code != http.StatusSeeOther || !strings.Contains(w.Header().Get("Location"), "/auth/") {
		t.Fatalf("signed-out approve = %d %s", w.Code, w.Header().Get("Location"))
	}
	w = postDeviceForm(env, "/auth/device/deny", start.UserCode, csrf, csrfCookie, nil, "http://example.com")
	if w.Code != http.StatusSeeOther {
		t.Fatalf("signed-out deny = %d", w.Code)
	}

	// Valid approval (grouped/lowercase code) redirects back to the status page.
	w = postDeviceForm(env, "/auth/device/approve", strings.ToLower(auth.FormatUserCode(start.UserCode)), csrf, csrfCookie, sessionCookie, "http://example.com")
	if w.Code != http.StatusSeeOther {
		t.Fatalf("approve = %d %s", w.Code, w.Body.String())
	}
	loc := w.Header().Get("Location")
	if !strings.Contains(loc, "/auth/device?code="+start.UserCode) || !strings.Contains(loc, "status=approved") {
		t.Fatalf("approve redirect = %q", loc)
	}
	// Same-user re-approval is idempotent.
	w = postDeviceForm(env, "/auth/device/approve", start.UserCode, csrf, csrfCookie, sessionCookie, "http://example.com")
	if w.Code != http.StatusSeeOther {
		t.Fatalf("idempotent approve = %d %s", w.Code, w.Body.String())
	}

	// Approved poll mints a real glt_ personal API token.
	pw := pollDevice(env, start.DeviceCode)
	if pw.Code != http.StatusOK {
		t.Fatalf("approved poll = %d %s", pw.Code, pw.Body.String())
	}
	if pw.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("poll Cache-Control = %q", pw.Header().Get("Cache-Control"))
	}
	var resp struct {
		Token     string `json:"token"`
		TokenType string `json:"token_type"`
		ExpiresIn int    `json:"expires_in"`
		User      struct {
			ID       int    `json:"id"`
			Name     string `json:"name"`
			Username string `json:"username"`
			Email    string `json:"email"`
			Role     string `json:"role"`
		} `json:"user"`
	}
	if err := json.Unmarshal(pw.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(resp.Token, "glt_") || resp.TokenType != "Bearer" || resp.ExpiresIn != 0 {
		t.Fatalf("token response = %+v", resp)
	}
	if resp.User.ID != int(env.user.ID) || resp.User.Username != "alice" || resp.User.Name != "Alice Example" || resp.User.Email != "alice@example.com" || resp.User.Role != "admin" {
		t.Fatalf("user response = %+v", resp.User)
	}

	tok, err := env.client.ApiToken.Query().Only(context.Background())
	if err != nil {
		t.Fatalf("query token: %v", err)
	}
	if tok.UserID != int(env.user.ID) || tok.Name != "Paired: Test TV" || tok.TokenHash != middleware.HashToken(resp.Token) {
		t.Fatalf("stored token = %+v", tok)
	}
	// Token authenticates as the approving user.
	tid, uid, err := middleware.VerifyToken(context.Background(), env.client, resp.Token)
	if err != nil || uid != int64(env.user.ID) || tid != tok.ID {
		t.Fatalf("VerifyToken = %d %d %v", tid, uid, err)
	}
	// Second poll is invalid_grant.
	pw = pollDevice(env, start.DeviceCode)
	if pw.Code != http.StatusBadRequest {
		t.Fatalf("second poll = %d", pw.Code)
	}
	var perr map[string]string
	_ = json.Unmarshal(pw.Body.Bytes(), &perr)
	if perr["error"] != "invalid_grant" {
		t.Fatalf("second poll body = %s", pw.Body.String())
	}
	// Revoking the token through the normal API token record stops auth.
	if _, err := env.client.ApiToken.UpdateOneID(tok.ID).SetRevokedAt(time.Now()).Save(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, _, err := middleware.VerifyToken(context.Background(), env.client, resp.Token); err == nil {
		t.Fatal("revoked token still verifies")
	}

	// Approval page now shows approved state.
	page = signedInGetPage(env, "/auth/device?code="+start.UserCode, int64(env.user.ID))
	if !strings.Contains(page.Body.String(), "Approved.") {
		t.Fatalf("approved page missing success state")
	}
}

func TestDeviceOIDCSessionApproval(t *testing.T) {
	env := newDeviceTestEnv(t)
	t.Setenv("SESSION_SECRET", "device-test-secret")
	start := startDevice(t, env)

	req := httptest.NewRequest(http.MethodGet, "/auth/device?code="+start.UserCode, nil)
	w := httptest.NewRecorder()
	// Issue the normal signed OIDC cookie directly into the request.
	ctx, _ := gin.CreateTestContext(w)
	ctx.Request = req
	if _, err := auth.IssueSessionCookie(ctx, int64(env.user.ID)); err != nil {
		t.Fatal(err)
	}
	var signed *http.Cookie
	for _, c := range w.Result().Cookies() {
		if c.Name == auth.SessionCookieName {
			signed = c
		}
	}
	if signed == nil {
		t.Fatal("no signed session cookie issued")
	}
	req.AddCookie(signed)
	w = httptest.NewRecorder()
	env.engine.ServeHTTP(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Test TV") {
		t.Fatalf("OIDC session page = %d %s", w.Code, w.Body.String())
	}
}

func TestDeviceDenyFlow(t *testing.T) {
	env := newDeviceTestEnv(t)
	start := startDevice(t, env)
	page := signedInGetPage(env, "/auth/device?code="+start.UserCode, int64(env.user.ID))
	csrf, csrfCookie := pageCSRF(t, page)
	sessionCookie := &http.Cookie{Name: "gitlens_session", Value: env.sessions.Set(int64(env.user.ID))}

	w := postDeviceForm(env, "/auth/device/deny", start.UserCode, csrf, csrfCookie, sessionCookie, "http://example.com")
	if w.Code != http.StatusSeeOther || !strings.Contains(w.Header().Get("Location"), "status=denied") {
		t.Fatalf("deny = %d %s", w.Code, w.Header().Get("Location"))
	}
	pw := pollDevice(env, start.DeviceCode)
	if pw.Code != http.StatusBadRequest {
		t.Fatalf("poll denied = %d", pw.Code)
	}
	var perr map[string]string
	_ = json.Unmarshal(pw.Body.Bytes(), &perr)
	if perr["error"] != "access_denied" {
		t.Fatalf("denied poll = %s", pw.Body.String())
	}
	// Approving after deny is rejected with 400.
	w = postDeviceForm(env, "/auth/device/approve", start.UserCode, csrf, csrfCookie, sessionCookie, "http://example.com")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("approve after deny = %d", w.Code)
	}
}

func TestDeviceExpiryAndUnknownCodes(t *testing.T) {
	env := newDeviceTestEnv(t)
	start := startDevice(t, env)
	if _, err := env.db.Exec(`UPDATE device_authorizations SET expires_at = ?`, time.Now().Add(-time.Minute).Unix()); err != nil {
		t.Fatal(err)
	}
	pw := pollDevice(env, start.DeviceCode)
	if pw.Code != http.StatusBadRequest {
		t.Fatalf("expired poll = %d", pw.Code)
	}
	var perr map[string]string
	_ = json.Unmarshal(pw.Body.Bytes(), &perr)
	if perr["error"] != "expired_token" {
		t.Fatalf("expired poll body = %s", pw.Body.String())
	}
	unknown := pollDevice(env, "unknown-device-code")
	if unknown.Code != http.StatusBadRequest {
		t.Fatalf("unknown poll = %d", unknown.Code)
	}
	_ = json.Unmarshal(unknown.Body.Bytes(), &perr)
	if perr["error"] != "invalid_grant" {
		t.Fatalf("unknown poll body = %s", unknown.Body.String())
	}
	if w := pollDevice(env, ""); w.Code != http.StatusBadRequest {
		t.Fatalf("empty poll = %d", w.Code)
	}
	if w := deviceStartRequest(t, env, `{bad json`); w.Code != http.StatusBadRequest {
		t.Fatalf("bad start json = %d", w.Code)
	}
}

func TestDeviceApprovalRejectsDeletedUserAtPoll(t *testing.T) {
	env := newDeviceTestEnv(t)
	other, err := env.client.User.Create().
		SetGithubID(1002).SetLogin("bob").SetName("Bob").SetAccessToken("tok").Save(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	start := startDevice(t, env)
	page := signedInGetPage(env, "/auth/device?code="+start.UserCode, int64(other.ID))
	csrf, csrfCookie := pageCSRF(t, page)
	sessionCookie := &http.Cookie{Name: "gitlens_session", Value: env.sessions.Set(int64(other.ID))}
	w := postDeviceForm(env, "/auth/device/approve", start.UserCode, csrf, csrfCookie, sessionCookie, "http://example.com")
	if w.Code != http.StatusSeeOther {
		t.Fatalf("approve = %d %s", w.Code, w.Body.String())
	}
	if err := env.client.User.DeleteOneID(other.ID).Exec(context.Background()); err != nil {
		t.Fatal(err)
	}
	pw := pollDevice(env, start.DeviceCode)
	if pw.Code != http.StatusBadRequest {
		t.Fatalf("deleted user poll = %d %s", pw.Code, pw.Body.String())
	}
	var perr map[string]string
	_ = json.Unmarshal(pw.Body.Bytes(), &perr)
	if perr["error"] != "access_denied" {
		t.Fatalf("deleted user poll body = %s", pw.Body.String())
	}
}

func TestDeviceStartRateLimit(t *testing.T) {
	env := newDeviceTestEnv(t)
	for i := 0; i < 5; i++ {
		if w := deviceStartRequest(t, env, `{"device_name":"TV"}`); w.Code != http.StatusOK {
			t.Fatalf("start %d = %d", i, w.Code)
		}
	}
	w := deviceStartRequest(t, env, `{"device_name":"TV"}`)
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("6th start = %d, want 429", w.Code)
	}
	if w.Header().Get("Retry-After") == "" {
		t.Fatal("rate limit missing Retry-After")
	}
}

func TestDevicePollRateLimit(t *testing.T) {
	env := newDeviceTestEnv(t)
	start := startDevice(t, env)
	for i := 0; i < 60; i++ {
		w := pollDevice(env, start.DeviceCode)
		if w.Code == http.StatusTooManyRequests {
			t.Fatalf("poll %d unexpectedly limited", i)
		}
	}
	w := pollDevice(env, start.DeviceCode)
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("61st poll = %d, want 429", w.Code)
	}
	var perr map[string]string
	_ = json.Unmarshal(w.Body.Bytes(), &perr)
	if perr["error"] != "slow_down" {
		t.Fatalf("rate limit body = %s", w.Body.String())
	}
}

func TestDeviceFailedApproveRateLimit(t *testing.T) {
	env := newDeviceTestEnv(t)
	page := signedInGetPage(env, "/auth/device", int64(env.user.ID))
	csrf, csrfCookie := pageCSRF(t, page)
	sessionCookie := &http.Cookie{Name: "gitlens_session", Value: env.sessions.Set(int64(env.user.ID))}
	for i := 0; i < 10; i++ {
		w := postDeviceForm(env, "/auth/device/approve", "ABCDEF", csrf, csrfCookie, sessionCookie, "http://example.com")
		if w.Code != http.StatusBadRequest {
			t.Fatalf("failed approve %d = %d", i, w.Code)
		}
	}
	w := postDeviceForm(env, "/auth/device/approve", "ABCDEF", csrf, csrfCookie, sessionCookie, "http://example.com")
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("11th failed approve = %d, want 429", w.Code)
	}
}
