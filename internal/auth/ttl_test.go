package auth

import (
	"testing"
	"time"
)

func TestSessionTTLDefaultsAndOverrides(t *testing.T) {
	t.Setenv("SESSION_TTL", "")
	if got := SessionTTL(); got != 90*24*time.Hour {
		t.Fatalf("default SessionTTL = %v, want 90d", got)
	}

	t.Setenv("SESSION_TTL", "invalid")
	if got := SessionTTL(); got != DefaultSessionTTL {
		t.Fatalf("invalid SessionTTL = %v, want %v", got, DefaultSessionTTL)
	}

	t.Setenv("SESSION_TTL", "-1h")
	if got := SessionTTL(); got != DefaultSessionTTL {
		t.Fatalf("negative SessionTTL = %v, want %v", got, DefaultSessionTTL)
	}

	t.Setenv("SESSION_TTL", "0s")
	if got := SessionTTL(); got != DefaultSessionTTL {
		t.Fatalf("zero SessionTTL = %v, want %v", got, DefaultSessionTTL)
	}

	t.Setenv("SESSION_TTL", "48h")
	if got := SessionTTL(); got != 48*time.Hour {
		t.Fatalf("override SessionTTL = %v, want 48h", got)
	}
}
