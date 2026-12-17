package auth

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"gitlens/ent/enttest"

	"github.com/gin-gonic/gin"
	_ "github.com/mattn/go-sqlite3"
)

type fakeMobileOIDCProvider struct {
	server   *httptest.Server
	key      *rsa.PrivateKey
	clientID string
	mu       sync.Mutex
	nonces   map[string]string
}

func newFakeMobileOIDCProvider(t *testing.T) *fakeMobileOIDCProvider {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	f := &fakeMobileOIDCProvider{key: key, clientID: "gitlens", nonces: map[string]string{}}
	f.server = httptest.NewServer(http.HandlerFunc(f.handle))
	t.Cleanup(f.server.Close)
	return f
}

func testB64URL(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func (f *fakeMobileOIDCProvider) handle(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/.well-known/openid-configuration":
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer":                                f.server.URL,
			"authorization_endpoint":                f.server.URL + "/authorize",
			"token_endpoint":                        f.server.URL + "/token",
			"jwks_uri":                              f.server.URL + "/keys",
			"response_types_supported":              []string{"code"},
			"subject_types_supported":               []string{"public"},
			"id_token_signing_alg_values_supported": []string{"RS256"},
			"scopes_supported":                      []string{"openid", "email", "profile", "groups"},
		})
	case "/keys":
		e := big.NewInt(int64(f.key.PublicKey.E)).Bytes()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []map[string]any{{
				"kty": "RSA",
				"kid": "test",
				"use": "sig",
				"alg": "RS256",
				"n":   testB64URL(f.key.PublicKey.N.Bytes()),
				"e":   testB64URL(e),
			}},
		})
	case "/authorize":
		q := r.URL.Query()
		code, _ := randHex(8)
		f.mu.Lock()
		f.nonces[code] = q.Get("nonce")
		f.mu.Unlock()
		redirect, err := url.Parse(q.Get("redirect_uri"))
		if err != nil {
			http.Error(w, "bad redirect", http.StatusBadRequest)
			return
		}
		rq := redirect.Query()
		rq.Set("code", code)
		rq.Set("state", q.Get("state"))
		redirect.RawQuery = rq.Encode()
		http.Redirect(w, r, redirect.String(), http.StatusFound)
	case "/token":
		_ = r.ParseForm()
		code := r.PostForm.Get("code")
		f.mu.Lock()
		nonce := f.nonces[code]
		f.mu.Unlock()
		now := time.Now()
		claims := map[string]any{
			"iss":                f.server.URL,
			"sub":                "mobile-sub",
			"aud":                f.clientID,
			"exp":                now.Add(5 * time.Minute).Unix(),
			"iat":                now.Unix(),
			"nonce":              nonce,
			"email":              "mobile@example.com",
			"email_verified":     true,
			"name":               "Mobile User",
			"preferred_username": "mobile",
			"groups":             []string{"users"},
		}
		header := testB64URL([]byte(`{"alg":"RS256","typ":"JWT","kid":"test"}`))
		payload, _ := json.Marshal(claims)
		signingInput := header + "." + testB64URL(payload)
		sum := sha256.Sum256([]byte(signingInput))
		sig, err := rsa.SignPKCS1v15(rand.Reader, f.key, crypto.SHA256, sum[:])
		if err != nil {
			http.Error(w, "sign", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "access-token",
			"token_type":   "Bearer",
			"expires_in":   300,
			"id_token":     signingInput + "." + testB64URL(sig),
		})
	default:
		http.NotFound(w, r)
	}
}

func setupMobileTest(t *testing.T) (*gin.Engine, *MobileAuthStore, *fakeMobileOIDCProvider) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	client := enttest.Open(t, "sqlite3", "file:"+t.TempDir()+"/test.db?_fk=1")
	db, err := sql.Open("sqlite3", "file:"+t.TempDir()+"/mobile.db?_fk=1")
	if err != nil {
		t.Fatalf("open mobile db: %v", err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	store := NewMobileAuthStore(db)

	fake := newFakeMobileOIDCProvider(t)
	t.Setenv("OIDC_ENABLED", "true")
	t.Setenv("OIDC_ISSUER_URL", fake.server.URL)
	t.Setenv("OIDC_CLIENT_ID", fake.clientID)
	t.Setenv("OIDC_CLIENT_SECRET", "secret")
	t.Setenv("OIDC_REDIRECT_URL", "http://gitlens.local/api/auth/oidc/callback")
	t.Setenv("SESSION_SECRET", "test-session-secret")
	t.Setenv("SESSION_TTL", "")
	ResetProvider()
	t.Cleanup(ResetProvider)

	r := gin.New()
	r.GET("/api/auth/oidc/login", LoginHandler(client))
	r.GET("/api/auth/oidc/callback", CallbackHandler(client, store))
	r.POST("/api/auth/mobile/exchange", MobileExchangeHandler(client, store))
	r.GET("/api/user/me", func(c *gin.Context) {
		uid, ok := GetUserIDFromSession(c)
		if !ok {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
			return
		}
		c.JSON(http.StatusOK, gin.H{"user_id": uid})
	})
	return r, store, fake
}

func jsonPost(r *gin.Engine, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestMobileOIDCFlowEndToEnd(t *testing.T) {
	r, store, fake := setupMobileTest(t)

	loginW := httptest.NewRecorder()
	r.ServeHTTP(loginW, httptest.NewRequest(http.MethodGet, "/api/auth/oidc/login?mobile=1", nil))
	if loginW.Code != http.StatusFound {
		t.Fatalf("login status = %d, body %s", loginW.Code, loginW.Body.String())
	}
	authorizeURL := loginW.Header().Get("Location")
	if !strings.HasPrefix(authorizeURL, fake.server.URL+"/authorize") {
		t.Fatalf("authorize location = %q", authorizeURL)
	}
	loginCookies := loginW.Result().Cookies()
	var mobileCookie *http.Cookie
	for _, c := range loginCookies {
		if c.Name == oidcMobileCookieName {
			mobileCookie = c
		}
	}
	if mobileCookie == nil || mobileCookie.Value != "1" {
		t.Fatalf("mobile flag cookie = %+v", mobileCookie)
	}
	if mobileCookie.MaxAge != oidcMobileCookieMaxAge {
		t.Fatalf("mobile cookie MaxAge = %d, want %d", mobileCookie.MaxAge, oidcMobileCookieMaxAge)
	}
	if !mobileCookie.HttpOnly || mobileCookie.SameSite != http.SameSiteLaxMode || mobileCookie.Path != "/" {
		t.Fatalf("mobile cookie attributes = %+v", mobileCookie)
	}

	// Have the fake IdP process the authorize request and return the callback URL.
	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	idpResp, err := noRedirect.Get(authorizeURL)
	if err != nil {
		t.Fatalf("authorize request: %v", err)
	}
	defer idpResp.Body.Close()
	callbackLocation := idpResp.Header.Get("Location")
	callbackURL, err := url.Parse(callbackLocation)
	if err != nil || callbackURL.Query().Get("code") == "" {
		t.Fatalf("callback location = %q err=%v", callbackLocation, err)
	}

	callbackW := httptest.NewRecorder()
	cbReq := httptest.NewRequest(http.MethodGet, callbackURL.RequestURI(), nil)
	for _, c := range loginCookies {
		cbReq.AddCookie(c)
	}
	r.ServeHTTP(callbackW, cbReq)
	if callbackW.Code != http.StatusFound {
		t.Fatalf("callback status = %d, body %s", callbackW.Code, callbackW.Body.String())
	}
	appRedirect := callbackW.Header().Get("Location")
	appURL, err := url.Parse(appRedirect)
	if err != nil || appURL.Scheme != "gitlens" || appURL.Host != "auth" {
		t.Fatalf("app redirect = %q err=%v", appRedirect, err)
	}
	if appURL.Query().Get("error") != "" {
		t.Fatalf("unexpected callback error %q", appURL.Query().Get("error"))
	}
	handoff := appURL.Query().Get("code")
	if handoff == "" {
		t.Fatalf("missing handoff code in %q", appRedirect)
	}
	if len(handoff) != 43 {
		t.Fatalf("handoff code length = %d, want 43", len(handoff))
	}
	for _, c := range callbackW.Result().Cookies() {
		switch c.Name {
		case "oidc_state", "oidc_nonce", "oidc_verifier", oidcMobileCookieName:
			if c.MaxAge >= 0 {
				t.Fatalf("callback should clear %s, MaxAge=%d", c.Name, c.MaxAge)
			}
		}
	}

	// Only the hash is stored.
	var storedHash string
	if err := store.db.QueryRow(`SELECT code_hash FROM mobile_auth_codes`).Scan(&storedHash); err != nil {
		t.Fatalf("read stored hash: %v", err)
	}
	if storedHash != hashMobileAuthCode(handoff) || storedHash == handoff || len(storedHash) != 64 {
		t.Fatalf("stored hash = %q", storedHash)
	}

	exchangeW := jsonPost(r, "/api/auth/mobile/exchange", `{"code":"`+handoff+`"}`)
	if exchangeW.Code != http.StatusOK {
		t.Fatalf("exchange status = %d, body %s", exchangeW.Code, exchangeW.Body.String())
	}
	if got := exchangeW.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("exchange Cache-Control = %q", got)
	}
	var payload struct {
		Session string `json:"session"`
	}
	if err := json.Unmarshal(exchangeW.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode exchange: %v", err)
	}
	if payload.Session == "" {
		t.Fatal("exchange returned empty session")
	}
	sessionCookie := findResponseCookie(exchangeW, SessionCookieName)
	if sessionCookie == nil || sessionCookie.Value != payload.Session {
		t.Fatalf("session cookie = %+v, payload session = %q", sessionCookie, payload.Session)
	}
	if sessionCookie.MaxAge != int((90 * 24 * time.Hour).Seconds()) {
		t.Fatalf("session cookie MaxAge = %d, want 90d", sessionCookie.MaxAge)
	}
	uid, expiry, ok := parseSessionValue(payload.Session)
	if !ok || uid <= 0 {
		t.Fatalf("exchanged session invalid: uid=%d exp=%v ok=%v", uid, expiry, ok)
	}
	if remaining := time.Until(expiry); remaining < 90*24*time.Hour-time.Minute {
		t.Fatalf("exchanged session expiry remaining = %v", remaining)
	}

	// The returned credential authenticates normal requests just like a
	// WebView-issued cookie did.
	meW := httptest.NewRecorder()
	meReq := httptest.NewRequest(http.MethodGet, "/api/user/me", nil)
	meReq.AddCookie(&http.Cookie{Name: SessionCookieName, Value: payload.Session})
	r.ServeHTTP(meW, meReq)
	if meW.Code != http.StatusOK || !strings.Contains(meW.Body.String(), `"user_id":`) {
		t.Fatalf("me status = %d body %s", meW.Code, meW.Body.String())
	}

	// Codes are strictly single-use.
	replayW := jsonPost(r, "/api/auth/mobile/exchange", `{"code":"`+handoff+`"}`)
	if replayW.Code != http.StatusBadRequest || !strings.Contains(replayW.Body.String(), `"invalid_code"`) {
		t.Fatalf("replay status = %d body %s", replayW.Code, replayW.Body.String())
	}
}

func TestMobileCallbackInvalidStateRedirectsToApp(t *testing.T) {
	r, _, _ := setupMobileTest(t)
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/auth/oidc/callback?code=abc&state=bad", nil)
	req.AddCookie(&http.Cookie{Name: "oidc_state", Value: "good"})
	req.AddCookie(&http.Cookie{Name: "oidc_nonce", Value: "nonce"})
	req.AddCookie(&http.Cookie{Name: "oidc_verifier", Value: "verifier"})
	req.AddCookie(&http.Cookie{Name: oidcMobileCookieName, Value: "1"})
	r.ServeHTTP(w, req)
	if w.Code != http.StatusFound {
		t.Fatalf("status = %d, want 302", w.Code)
	}
	if loc := w.Header().Get("Location"); loc != "gitlens://auth?error=invalid_state" {
		t.Fatalf("location = %q", loc)
	}
	if got := w.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control = %q", got)
	}
	var clearedMobile bool
	for _, c := range w.Result().Cookies() {
		if c.Name == oidcMobileCookieName && c.MaxAge < 0 {
			clearedMobile = true
		}
	}
	if !clearedMobile {
		t.Fatal("mobile cookie was not cleared on error")
	}
}

func TestMobileCallbackMissingCookiesRedirectsWithError(t *testing.T) {
	r, _, _ := setupMobileTest(t)
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/auth/oidc/callback?code=abc&state=xyz", nil)
	req.AddCookie(&http.Cookie{Name: oidcMobileCookieName, Value: "1"})
	r.ServeHTTP(w, req)
	if w.Code != http.StatusFound || w.Header().Get("Location") != "gitlens://auth?error=invalid_state" {
		t.Fatalf("status=%d location=%q", w.Code, w.Header().Get("Location"))
	}
}

func TestMobileExchangeRejectsExpiredAndUnknownCodes(t *testing.T) {
	r, store, _ := setupMobileTest(t)

	expired := "expired-code"
	now := time.Now().UTC()
	_, err := store.db.Exec(
		`INSERT INTO mobile_auth_codes (code_hash, user_id, created_at, expires_at, used_at)
		 VALUES (?, ?, ?, ?, NULL)`,
		hashMobileAuthCode(expired), "1",
		now.Add(-5*time.Minute).Format(sqliteTimeLayout),
		now.Add(-time.Minute).Format(sqliteTimeLayout),
	)
	if err != nil {
		t.Fatalf("insert expired code: %v", err)
	}
	w := jsonPost(r, "/api/auth/mobile/exchange", `{"code":"`+expired+`"}`)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"invalid_code"`) {
		t.Fatalf("expired exchange status=%d body=%s", w.Code, w.Body.String())
	}

	unknown := jsonPost(r, "/api/auth/mobile/exchange", `{"code":"not-a-code"}`)
	if unknown.Code != http.StatusBadRequest || !strings.Contains(unknown.Body.String(), `"invalid_code"`) {
		t.Fatalf("unknown exchange status=%d body=%s", unknown.Code, unknown.Body.String())
	}

	empty := jsonPost(r, "/api/auth/mobile/exchange", `{"code":""}`)
	if empty.Code != http.StatusBadRequest || !strings.Contains(empty.Body.String(), `"invalid_code"`) {
		t.Fatalf("empty exchange status=%d body=%s", empty.Code, empty.Body.String())
	}
}

func TestMobileExchangeMissingUserForbidden(t *testing.T) {
	r, store, _ := setupMobileTest(t)
	code, err := store.CreateMobileAuthCode(99999)
	if err != nil {
		t.Fatal(err)
	}
	w := jsonPost(r, "/api/auth/mobile/exchange", `{"code":"`+code+`"}`)
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), `"inactive_user"`) {
		t.Fatalf("missing user exchange status=%d body=%s", w.Code, w.Body.String())
	}
}

func TestMobileAuthCodeConcurrentSingleUse(t *testing.T) {
	_, store, _ := setupMobileTest(t)
	code, err := store.CreateMobileAuthCode(1)
	if err != nil {
		t.Fatal(err)
	}
	const workers = 8
	var wg sync.WaitGroup
	results := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := store.ConsumeMobileAuthCode(code)
			results <- err
		}()
	}
	wg.Wait()
	close(results)
	successes := 0
	for err := range results {
		if err == nil {
			successes++
		}
	}
	if successes != 1 {
		t.Fatalf("concurrent consumes succeeded %d times, want 1", successes)
	}
}

func TestNonMobileOIDCLoginDoesNotSetMobileFlag(t *testing.T) {
	r, _, _ := setupMobileTest(t)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/auth/oidc/login", nil))
	if w.Code != http.StatusFound {
		t.Fatalf("login status = %d", w.Code)
	}
	for _, c := range w.Result().Cookies() {
		if c.Name == oidcMobileCookieName && c.Value == "1" && c.MaxAge > 0 {
			t.Fatalf("non-mobile login set mobile flag: %+v", c)
		}
	}
}
