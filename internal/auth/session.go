package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
)

const SessionCookieName = "gitlens_session_oidc"

func sessionSecret() string {
	return LoadConfig().SessionSecret
}

// createSessionValue returns base64(userID|expiry|sig); empty secret => fail-closed.
func createSessionValue(userID int64, expiry time.Time) (string, error) {
	secret := sessionSecret()
	if secret == "" {
		return "", fmt.Errorf("SESSION_SECRET not configured")
	}
	msg := fmt.Sprintf("%d|%d", userID, expiry.Unix())
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(msg))
	sig := hex.EncodeToString(mac.Sum(nil))
	raw := fmt.Sprintf("%s|%s", msg, sig)
	return base64.RawURLEncoding.EncodeToString([]byte(raw)), nil
}

// parseSessionValue validates the HMAC and expiry of a signed session cookie
// and returns the user ID together with the embedded expiry.
func parseSessionValue(val string) (int64, time.Time, bool) {
	secret := sessionSecret()
	if secret == "" {
		return 0, time.Time{}, false
	}
	b, err := base64.RawURLEncoding.DecodeString(val)
	if err != nil {
		return 0, time.Time{}, false
	}
	parts := strings.Split(string(b), "|")
	if len(parts) != 3 {
		return 0, time.Time{}, false
	}
	msg := parts[0] + "|" + parts[1]
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(msg))
	expected := hex.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(parts[2]), []byte(expected)) {
		return 0, time.Time{}, false
	}
	uid, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		return 0, time.Time{}, false
	}
	exp, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil {
		return 0, time.Time{}, false
	}
	expiry := time.Unix(exp, 0)
	if time.Now().Unix() > exp {
		return 0, time.Time{}, false
	}
	return uid, expiry, true
}

func validateSessionValue(val string) (int64, bool) {
	uid, _, ok := parseSessionValue(val)
	return uid, ok
}

func sessionCookieSecure(c *gin.Context) bool {
	return c.Request != nil && (c.Request.TLS != nil || c.GetHeader("X-Forwarded-Proto") == "https")
}

func setSignedSessionCookie(c *gin.Context, val string) {
	secure := sessionCookieSecure(c)
	c.SetSameSite(http.SameSiteLaxMode)
	c.SetCookie(SessionCookieName, val, int(SessionTTL().Seconds()), "/", "", secure, true)
}

func issueSessionValue(userID int64) (string, time.Time, error) {
	expiry := time.Now().Add(SessionTTL())
	val, err := createSessionValue(userID, expiry)
	if err != nil {
		return "", time.Time{}, err
	}
	return val, expiry, nil
}

// IssueSessionCookie creates the signed OIDC session cookie, sets it on the
// response, and returns the exact credential value for JSON/handoff clients.
// Fail-closed if SESSION_SECRET is missing.
func IssueSessionCookie(c *gin.Context, userID int64) (string, error) {
	val, _, err := issueSessionValue(userID)
	if err != nil {
		return "", err
	}
	setSignedSessionCookie(c, val)
	return val, nil
}

// SetSessionCookie creates signed session cookie; fail-closed if secret missing.
func SetSessionCookie(c *gin.Context, userID int64) {
	_, _ = IssueSessionCookie(c, userID)
}

func ClearSessionCookie(c *gin.Context) {
	secure := sessionCookieSecure(c)
	c.SetSameSite(http.SameSiteLaxMode)
	c.SetCookie(SessionCookieName, "", -1, "/", "", secure, true)
}

// GetUserIDFromSession validates the signed OIDC cookie. When less than half
// of the configured session lifetime remains, it mints a refreshed value with
// a new expiry and sends it via Set-Cookie so clients that persist the cookie
// (including the Android app) slide their stored credential forward too.
func GetUserIDFromSession(c *gin.Context) (int64, bool) {
	v, err := c.Cookie(SessionCookieName)
	if err != nil || v == "" {
		return 0, false
	}
	uid, expiry, ok := parseSessionValue(v)
	if !ok {
		return 0, false
	}
	if time.Until(expiry) < SessionTTL()/2 {
		if refreshed, exists := c.Get("oidc_session_refreshed"); !exists || refreshed != true {
			if val, _, err := issueSessionValue(uid); err == nil {
				setSignedSessionCookie(c, val)
				c.Set("oidc_session_refreshed", true)
			}
		}
	}
	return uid, true
}

// RequireAuthMiddleware protects /api mutations: if bearer token present defer? else check oidc session OR legacy session.
// For this app we check OIDC signed cookie + fallback to legacy gitlens_session via provided checker func.
func RequireAuthForMutations(legacyCheck func(*gin.Context) (int64, bool)) gin.HandlerFunc {
	return func(c *gin.Context) {
		// Only protect mutations; GET stays public
		if c.Request.Method == http.MethodGet || c.Request.Method == http.MethodHead || c.Request.Method == http.MethodOptions {
			c.Next()
			return
		}
		// Skip non-/api paths - but this middleware will be mounted on /api group, so all are /api
		// Check OIDC session
		if uid, ok := GetUserIDFromSession(c); ok {
			c.Set("user_id", uid)
			c.Set("oidc_user_id", uid)
			c.Next()
			return
		}
		// Legacy session fallback
		if legacyCheck != nil {
			if uid, ok := legacyCheck(c); ok {
				c.Set("user_id", uid)
				c.Next()
				return
			}
		}
		// Also allow Bearer token (api tokens) — check Authorization header via context? handled separately but also 401 here
		// If Authorization Bearer present, let it pass to next handler that may check tokens; but if no token validation here, return 401
		// We return 401 directly; token routes have their own middleware
		c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "unauthorized"})
	}
}
