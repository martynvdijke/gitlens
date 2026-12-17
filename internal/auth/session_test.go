package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

func newTestGinContext(w http.ResponseWriter) *gin.Context {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/", nil)
	return c
}

func findResponseCookie(w *httptest.ResponseRecorder, name string) *http.Cookie {
	for _, c := range w.Result().Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func TestSignedSessionCookieUsesDefaultTTL(t *testing.T) {
	t.Setenv("SESSION_SECRET", "test-secret")
	t.Setenv("SESSION_TTL", "")
	w := httptest.NewRecorder()
	c := newTestGinContext(w)
	IssueSessionCookie(c, 42)
	c.Writer.WriteHeader(http.StatusOK)

	cookie := findResponseCookie(w, SessionCookieName)
	if cookie == nil {
		t.Fatal("expected session cookie")
	}
	wantMaxAge := int((90 * 24 * time.Hour).Seconds())
	if cookie.MaxAge != wantMaxAge {
		t.Fatalf("MaxAge = %d, want %d", cookie.MaxAge, wantMaxAge)
	}
	if !cookie.HttpOnly {
		t.Fatal("session cookie must be HttpOnly")
	}
	uid, expiry, ok := parseSessionValue(cookie.Value)
	if !ok || uid != 42 {
		t.Fatalf("parseSessionValue = (%d, %v, %v), want uid 42 valid", uid, expiry, ok)
	}
	remaining := time.Until(expiry)
	if remaining < 90*24*time.Hour-time.Minute || remaining > 90*24*time.Hour+time.Minute {
		t.Fatalf("signed expiry remaining = %v, want ~90d", remaining)
	}
}

func TestSignedSessionCookieUsesConfiguredTTL(t *testing.T) {
	t.Setenv("SESSION_SECRET", "test-secret")
	t.Setenv("SESSION_TTL", "12h")
	w := httptest.NewRecorder()
	c := newTestGinContext(w)
	value, err := IssueSessionCookie(c, 7)
	if err != nil {
		t.Fatalf("IssueSessionCookie: %v", err)
	}
	c.Writer.WriteHeader(http.StatusOK)

	cookie := findResponseCookie(w, SessionCookieName)
	if cookie == nil || cookie.Value != value {
		t.Fatalf("cookie value mismatch: %+v", cookie)
	}
	if cookie.MaxAge != int((12 * time.Hour).Seconds()) {
		t.Fatalf("MaxAge = %d, want %d", cookie.MaxAge, int((12 * time.Hour).Seconds()))
	}
	uid, expiry, ok := parseSessionValue(value)
	if !ok || uid != 7 {
		t.Fatalf("parseSessionValue = (%d, %v, %v)", uid, expiry, ok)
	}
	remaining := time.Until(expiry)
	if remaining < 12*time.Hour-time.Minute || remaining > 12*time.Hour+time.Minute {
		t.Fatalf("expiry remaining = %v, want ~12h", remaining)
	}
}

func TestGetUserIDFromSessionSlidesSignedCookie(t *testing.T) {
	t.Setenv("SESSION_SECRET", "test-secret")
	t.Setenv("SESSION_TTL", "")

	oldValue, err := createSessionValue(42, time.Now().Add(24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	c := newTestGinContext(w)
	c.Request.AddCookie(&http.Cookie{Name: SessionCookieName, Value: oldValue})

	uid, ok := GetUserIDFromSession(c)
	if !ok || uid != 42 {
		t.Fatalf("GetUserIDFromSession = (%d, %v), want (42, true)", uid, ok)
	}
	cookie := findResponseCookie(w, SessionCookieName)
	if cookie == nil {
		t.Fatal("expected refreshed session cookie")
	}
	if cookie.Value == oldValue {
		t.Fatal("expected a refreshed signed value")
	}
	refreshedUID, expiry, ok := parseSessionValue(cookie.Value)
	if !ok || refreshedUID != 42 {
		t.Fatalf("refreshed cookie invalid: uid=%d ok=%v", refreshedUID, ok)
	}
	if remaining := time.Until(expiry); remaining < 90*24*time.Hour-time.Minute {
		t.Fatalf("refreshed expiry remaining = %v, want ~90d", remaining)
	}
	if cookie.MaxAge != int((90 * 24 * time.Hour).Seconds()) {
		t.Fatalf("refreshed MaxAge = %d", cookie.MaxAge)
	}
}

func TestGetUserIDFromSessionDoesNotRefreshFreshCookie(t *testing.T) {
	t.Setenv("SESSION_SECRET", "test-secret")
	t.Setenv("SESSION_TTL", "")
	freshValue, err := createSessionValue(42, time.Now().Add(80*24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	c := newTestGinContext(w)
	c.Request.AddCookie(&http.Cookie{Name: SessionCookieName, Value: freshValue})

	uid, ok := GetUserIDFromSession(c)
	if !ok || uid != 42 {
		t.Fatalf("GetUserIDFromSession = (%d, %v)", uid, ok)
	}
	if findResponseCookie(w, SessionCookieName) != nil {
		t.Fatal("fresh cookie should not be refreshed")
	}
}

func TestGetUserIDFromSessionRejectsExpired(t *testing.T) {
	t.Setenv("SESSION_SECRET", "test-secret")
	expired, err := createSessionValue(42, time.Now().Add(-time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	c := newTestGinContext(w)
	c.Request.AddCookie(&http.Cookie{Name: SessionCookieName, Value: expired})
	if _, ok := GetUserIDFromSession(c); ok {
		t.Fatal("expired signed session must be rejected")
	}
}
