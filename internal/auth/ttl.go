package auth

import (
	"os"
	"strings"
	"time"
)

// DefaultSessionTTL is the default lifetime of an authenticated session:
// 90 days (2160h). Sessions slide forward when they are used.
const DefaultSessionTTL = 90 * 24 * time.Hour

// SessionTTL returns the configured session lifetime from SESSION_TTL (a Go
// duration such as "2160h" or "720h"). Unset, invalid and non-positive values
// fall back to DefaultSessionTTL.
func SessionTTL() time.Duration {
	raw := strings.TrimSpace(os.Getenv("SESSION_TTL"))
	if raw != "" {
		if d, err := time.ParseDuration(raw); err == nil && d > 0 {
			return d
		}
	}
	return DefaultSessionTTL
}
