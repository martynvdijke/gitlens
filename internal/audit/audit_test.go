package audit

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestClientIPTrustedProxyHandling(t *testing.T) {
	gin.SetMode(gin.TestMode)
	makeCtx := func(remote, xff string) *gin.Context {
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/x", nil)
		c.Request.RemoteAddr = remote
		if xff != "" {
			c.Request.Header.Set("X-Forwarded-For", xff)
		}
		return c
	}

	t.Setenv("TRUSTED_PROXIES", "")
	t.Setenv("AUDIT_TRUSTED_PROXIES", "")
	if got := ClientIP(makeCtx("198.51.100.4:1234", "6.6.6.6")); got != "198.51.100.4" {
		t.Fatalf("untrusted mode should ignore XFF, got %q", got)
	}

	t.Setenv("TRUSTED_PROXIES", "10.0.0.0/8, 127.0.0.1")
	if got := ClientIP(makeCtx("10.0.0.5:443", "203.0.113.9, 10.0.0.2")); got != "203.0.113.9" {
		t.Fatalf("trusted proxy should take left-most untrusted XFF, got %q", got)
	}
	if got := ClientIP(makeCtx("10.0.0.5:443", "")); got != "10.0.0.5" {
		t.Fatalf("trusted proxy without XFF should fall back to peer, got %q", got)
	}
	if got := ClientIP(makeCtx("198.51.100.7:443", "1.2.3.4")); got != "198.51.100.7" {
		t.Fatalf("untrusted peer should ignore XFF, got %q", got)
	}
}

func TestOutcomeForStatus(t *testing.T) {
	cases := map[int]string{
		200: "success", 302: "success",
		401: "denied", 403: "denied",
		400: "failure", 404: "failure", 500: "failure",
	}
	for status, want := range cases {
		if got := OutcomeForStatus(status); got != want {
			t.Fatalf("OutcomeForStatus(%d) = %q, want %q", status, got, want)
		}
	}
}
