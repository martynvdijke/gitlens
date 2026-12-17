package middleware

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"gitlens/internal/auth"
)

const sessionCookieName = "gitlens_session"

type SessionStore struct {
	db *sql.DB
}

func NewSessionStore(db *sql.DB) *SessionStore {
	store := &SessionStore{db: db}
	if err := store.init(); err != nil {
		log.Printf("Failed to initialize session store: %v", err)
	}
	return store
}

func (s *SessionStore) init() error {
	if _, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS sessions (
		id TEXT PRIMARY KEY,
		user_id INTEGER NOT NULL,
		expires_at DATETIME NOT NULL
	)`); err != nil {
		return err
	}
	_, err := s.db.Exec(`DELETE FROM sessions WHERE expires_at <= ?`, time.Now().UTC().Format("2006-01-02 15:04:05"))
	return err
}

func (s *SessionStore) generateID() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (s *SessionStore) Set(userID int64) string {
	id := s.generateID()
	expiresAt := time.Now().UTC().Add(auth.SessionTTL())
	_, err := s.db.Exec(
		"INSERT INTO sessions (id, user_id, expires_at) VALUES (?, ?, ?)",
		id, userID, expiresAt.Format("2006-01-02 15:04:05"),
	)
	if err != nil {
		log.Printf("Failed to set session: %v", err)
		return ""
	}
	return id
}

// Get resolves a session ID to its user and slides the expiry forward when
// less than half of the configured lifetime remains.
func (s *SessionStore) Get(sessionID string) (int64, bool) {
	userID, ok, _ := s.GetWithRefresh(sessionID)
	return userID, ok
}

// GetWithRefresh is Get with a report of whether the expiry was extended.
// Callers with access to the gin context can re-issue the session cookie when
// refreshed is true so the browser's Max-Age slides along with the row.
func (s *SessionStore) GetWithRefresh(sessionID string) (userID int64, ok bool, refreshed bool) {
	var expiresAt time.Time
	err := s.db.QueryRow(
		"SELECT user_id, expires_at FROM sessions WHERE id = ?",
		sessionID,
	).Scan(&userID, &expiresAt)
	if err != nil {
		return 0, false, false
	}
	now := time.Now().UTC()
	if now.After(expiresAt) {
		s.Delete(sessionID)
		return 0, false, false
	}
	ttl := auth.SessionTTL()
	if expiresAt.Sub(now) < ttl/2 {
		newExpiry := now.Add(ttl)
		if _, err := s.db.Exec(
			"UPDATE sessions SET expires_at = ? WHERE id = ?",
			newExpiry.Format("2006-01-02 15:04:05"), sessionID,
		); err != nil {
			log.Printf("Failed to extend session: %v", err)
			return userID, true, false
		}
		return userID, true, true
	}
	return userID, true, false
}

func (s *SessionStore) Delete(sessionID string) {
	_, _ = s.db.Exec("DELETE FROM sessions WHERE id = ?", sessionID)
}

func AuthRequired(store *SessionStore) gin.HandlerFunc {
	return func(c *gin.Context) {
		cookie, err := c.Cookie(sessionCookieName)
		if err != nil {
			c.Redirect(http.StatusFound, "/")
			c.Abort()
			return
		}
		userID, ok, refreshed := store.GetWithRefresh(cookie)
		if !ok {
			c.SetCookie(sessionCookieName, "", -1, "/", "", false, true)
			c.Redirect(http.StatusFound, "/")
			c.Abort()
			return
		}
		if refreshed {
			SetSessionCookie(c, cookie)
		}
		c.Set("session_id", cookie)
		c.Set("user_id", userID)
		c.Next()
	}
}

func SetSessionCookie(c *gin.Context, sessionID string) {
	// Secure the cookie when the request arrived over TLS or behind a TLS-terminating proxy.
	secure := false
	if c.Request != nil {
		secure = c.Request.TLS != nil || c.GetHeader("X-Forwarded-Proto") == "https"
	}
	c.SetCookie(sessionCookieName, sessionID, int(auth.SessionTTL().Seconds()), "/", "", secure, true)
}

func ClearSessionCookie(c *gin.Context) {
	c.SetCookie(sessionCookieName, "", -1, "/", "", false, true)
}

// WantsJSON reports whether the client explicitly asked for a JSON
// representation. Native/mobile clients set Accept: application/json while
// the HTMX UI keeps its existing partial-rendering behaviour.
func WantsJSON(c *gin.Context) bool {
	accept := strings.ToLower(c.GetHeader("Accept"))
	return strings.Contains(accept, "application/json")
}

// HTMXOnly aborts with a redirect to / when the request is neither an HTMX
// partial request nor an explicit JSON API request. This prevents direct
// browser refreshes on push-url routes from rendering raw partial templates
// while letting mobile clients consume the same routes as JSON.
func HTMXOnly() gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.GetHeader("HX-Request") == "" && !WantsJSON(c) {
			c.Redirect(http.StatusFound, "/")
			c.Abort()
		}
	}
}
