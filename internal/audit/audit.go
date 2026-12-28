// Package audit records append-only account, authentication and mutating
// operation events for GitLens.
package audit

import (
	"context"
	"encoding/json"
	"log"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"gitlens/ent"
	"gitlens/ent/auditlog"

	"github.com/gin-gonic/gin"
)

const (
	// contextKeyAudited marks a request that already wrote an explicit audit
	// record so the fallback middleware does not double-log it.
	contextKeyAudited = "audit_recorded"
	maxUserAgentRunes = 256
	maxMetadataBytes  = 8000
)

// Event describes one audit record. Actor fields left empty are resolved from
// the gin request context and the users table.
type Event struct {
	ActorType     string
	ActorID       string
	ActorUsername string
	ActorRole     string
	AuthMethod    string
	Action        string
	EntityType    string
	EntityID      string
	Summary       string
	Metadata      map[string]any
	Outcome       string
	HTTPStatus    int
}

// Mark flags the current request as explicitly audited.
func Mark(c *gin.Context) {
	if c != nil {
		c.Set(contextKeyAudited, true)
	}
}

// ClientIP returns the client address. X-Forwarded-For is only honoured when
// the immediate peer is listed in TRUSTED_PROXIES (comma-separated IPs or
// CIDRs). Without a trusted-proxy configuration the TCP peer is used.
func ClientIP(c *gin.Context) string {
	if c == nil || c.Request == nil {
		return ""
	}
	remote := remoteHost(c.Request.RemoteAddr)
	trusted := trustedProxies()
	if len(trusted) == 0 || !ipInRanges(remote, trusted) {
		return remote
	}
	chain := []string{}
	if xff := c.GetHeader("X-Forwarded-For"); xff != "" {
		for _, part := range strings.Split(xff, ",") {
			if ip := strings.TrimSpace(part); ip != "" {
				chain = append(chain, ip)
			}
		}
	}
	chain = append(chain, remote)
	for i := len(chain) - 1; i >= 0; i-- {
		if !ipInRanges(chain[i], trusted) {
			return chain[i]
		}
	}
	return remote
}

func remoteHost(addr string) string {
	addr = strings.TrimSpace(addr)
	if h, _, err := net.SplitHostPort(addr); err == nil {
		return h
	}
	return addr
}

func trustedProxies() []*net.IPNet {
	raw := strings.TrimSpace(os.Getenv("TRUSTED_PROXIES"))
	if raw == "" {
		raw = strings.TrimSpace(os.Getenv("AUDIT_TRUSTED_PROXIES"))
	}
	if raw == "" {
		return nil
	}
	var out []*net.IPNet
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if !strings.Contains(part, "/") {
			if ip := net.ParseIP(part); ip != nil {
				bits := 128
				if ip.To4() != nil {
					bits = 32
					ip = ip.To4()
				}
				out = append(out, &net.IPNet{IP: ip, Mask: net.CIDRMask(bits, bits)})
			}
			continue
		}
		if _, n, err := net.ParseCIDR(part); err == nil {
			out = append(out, n)
		}
	}
	return out
}

func ipInRanges(ipStr string, ranges []*net.IPNet) bool {
	ip := net.ParseIP(strings.TrimSpace(ipStr))
	if ip == nil {
		return false
	}
	for _, n := range ranges {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// Record writes one audit row. Failures are logged and never block callers.
func Record(c *gin.Context, client *ent.Client, ev Event) {
	if client == nil {
		return
	}
	ctx := context.Background()
	if c != nil && c.Request != nil {
		ctx = c.Request.Context()
	}
	row := client.AuditLog.Create()

	// Resolve actor from the authenticated request context unless the caller
	// supplied explicit snapshot fields.
	actorID, actorUsername, actorRole, actorType, authMethod := ev.ActorID, ev.ActorUsername, ev.ActorRole, ev.ActorType, ev.AuthMethod
	var u *ent.User
	if c != nil {
		if uid := ginUserID(c); uid > 0 && client != nil {
			if fetched, err := client.User.Get(ctx, int(uid)); err == nil {
				u = fetched
			}
		}
	}
	if u != nil {
		if actorID == "" {
			actorID = strconv.Itoa(u.ID)
		}
		if actorUsername == "" {
			actorUsername = u.Login
		}
		if actorRole == "" {
			actorRole = roleFor(u)
		}
		if actorType == "" {
			actorType = "user"
			if u.IsAdmin {
				actorType = "admin"
			}
		}
		if authMethod == "" {
			authMethod = authMethodFor(c)
		}
	}
	if actorType == "" {
		actorType = "anonymous"
	}
	if authMethod == "" {
		authMethod = "none"
	}
	if ev.Outcome == "" {
		ev.Outcome = "success"
	}

	userAgent := ""
	ip := ""
	if c != nil {
		ip = ClientIP(c)
		if c.Request != nil {
			userAgent = truncateRunes(strings.TrimSpace(c.GetHeader("User-Agent")), maxUserAgentRunes)
		}
	}

	summary := ev.Summary
	if summary == "" {
		summary = defaultSummary(actorUsername, actorType, ev.Action, ev.EntityType, ev.EntityID)
	}

	meta := "{}"
	if len(ev.Metadata) > 0 {
		safe := sanitizeMap(ev.Metadata)
		if b, err := json.Marshal(safe); err == nil {
			if len(b) > maxMetadataBytes {
				meta = `{"truncated":true}`
			} else {
				meta = string(b)
			}
		}
	}

	row.SetActorType(actorType).
		SetActorID(actorID).
		SetActorUsername(actorUsername).
		SetActorRole(actorRole).
		SetAuthMethod(authMethod).
		SetIP(ip).
		SetUserAgent(userAgent).
		SetAction(ev.Action).
		SetEntityType(ev.EntityType).
		SetEntityID(ev.EntityID).
		SetSummary(summary).
		SetMetadata(meta).
		SetOutcome(ev.Outcome)
	if ev.HTTPStatus > 0 {
		row.SetHTTPStatus(ev.HTTPStatus)
	}
	if _, err := row.Save(ctx); err != nil {
		log.Printf("audit: failed to record %s: %v", ev.Action, err)
		return
	}
	Mark(c)
}

func ginUserID(c *gin.Context) int64 {
	if c == nil {
		return 0
	}
	if v, ok := c.Get("user_id"); ok {
		switch t := v.(type) {
		case int64:
			return t
		case int:
			return int64(t)
		}
	}
	if id := c.GetInt64("user_id"); id > 0 {
		return id
	}
	return 0
}

func authMethodFor(c *gin.Context) string {
	if c == nil {
		return "none"
	}
	if _, ok := c.Get("api_token_id"); ok {
		return "api_token"
	}
	if _, ok := c.Get("session_id"); ok {
		return "session"
	}
	if _, ok := c.Get("oidc_user_id"); ok {
		return "oidc"
	}
	return "session"
}

func roleFor(u *ent.User) string {
	if u != nil && u.IsAdmin {
		return "admin"
	}
	return "user"
}

func defaultSummary(username, actorType, action, entityType, entityID string) string {
	who := username
	if who == "" {
		who = actorType
	}
	s := who + " " + action
	if entityType != "" {
		s += " " + entityType
		if entityID != "" {
			s += " #" + entityID
		}
	}
	return s
}

func truncateRunes(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	r := []rune(s)
	return string(r[:max])
}

var sensitiveKeyParts = []string{
	"password", "passwd", "token", "secret", "authorization", "cookie",
	"api_key", "apikey", "private_key", "service_account", "jwt",
	"session", "hash", "credential", "otp", "csrf",
}

func isSensitiveKey(k string) bool {
	l := strings.ToLower(k)
	for _, p := range sensitiveKeyParts {
		if strings.Contains(l, p) {
			return true
		}
	}
	return false
}

func sanitizeMap(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for k, v := range in {
		if isSensitiveKey(k) {
			out[k] = "[redacted]"
			continue
		}
		out[k] = sanitizeValue(v)
	}
	return out
}

func sanitizeValue(v any) any {
	switch t := v.(type) {
	case map[string]any:
		return sanitizeMap(t)
	case map[string]string:
		m := make(map[string]any, len(t))
		for k, val := range t {
			if isSensitiveKey(k) {
				m[k] = "[redacted]"
			} else {
				m[k] = truncateRunes(val, 500)
			}
		}
		return m
	case []any:
		out := make([]any, 0, len(t))
		for _, item := range t {
			out = append(out, sanitizeValue(item))
		}
		return out
	case []string:
		out := make([]string, 0, len(t))
		for _, item := range t {
			out = append(out, truncateRunes(item, 500))
		}
		return out
	case string:
		return truncateRunes(t, 500)
	default:
		return v
	}
}

// Middleware records a generic fallback row for every mutating request whose
// handler did not write a richer explicit audit event.
func Middleware(client *ent.Client) gin.HandlerFunc {
	return func(c *gin.Context) {
		if !isMutating(c.Request.Method) {
			c.Next()
			return
		}
		c.Next()
		if c.GetBool(contextKeyAudited) {
			return
		}
		route := c.FullPath()
		if route == "" {
			route = c.Request.URL.Path
		}
		action := "http." + strings.ToLower(c.Request.Method) + "." + route
		status := c.Writer.Status()
		ev := Event{
			Action:     action,
			Summary:    c.Request.Method + " " + route + " → " + strconv.Itoa(status),
			Outcome:    OutcomeForStatus(status),
			HTTPStatus: status,
			Metadata: map[string]any{
				"method": c.Request.Method,
				"route":  route,
				"status": status,
			},
		}
		// Denied/unauthenticated requests still get their attempt recorded,
		// with any auth failure details available in gin context.
		if c.GetInt64("user_id") == 0 {
			ev.ActorType = "anonymous"
			ev.AuthMethod = "none"
		}
		Record(c, client, ev)
	}
}

func isMutating(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		return true
	}
	return false
}

// OutcomeForStatus maps an HTTP status to the audit outcome vocabulary.
func OutcomeForStatus(status int) string {
	switch {
	case status >= 200 && status < 400:
		return "success"
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		return "denied"
	default:
		return "failure"
	}
}

// Filter selects audit rows for the admin query API.
type Filter struct {
	Actor      string
	Action     string
	EntityType string
	EntityID   string
	IP         string
	Status     string
	From       string
	To         string
	Limit      int
	Offset     int
}

// Query returns newest-first audit rows and the total matching count.
func Query(ctx context.Context, client *ent.Client, f Filter) ([]*ent.AuditLog, int, error) {
	q := client.AuditLog.Query()
	if a := strings.TrimSpace(f.Actor); a != "" {
		q = q.Where(auditlog.Or(
			auditlog.ActorUsernameContainsFold(a),
			auditlog.ActorIDContainsFold(a),
		))
	}
	if a := strings.TrimSpace(f.Action); a != "" {
		if strings.HasSuffix(a, "*") {
			q = q.Where(auditlog.ActionHasPrefix(strings.TrimSuffix(a, "*")))
		} else {
			q = q.Where(auditlog.ActionEQ(a))
		}
	}
	if v := strings.TrimSpace(f.EntityType); v != "" {
		q = q.Where(auditlog.EntityTypeEQ(v))
	}
	if v := strings.TrimSpace(f.EntityID); v != "" {
		q = q.Where(auditlog.EntityIDEQ(v))
	}
	if v := strings.TrimSpace(f.IP); v != "" {
		q = q.Where(auditlog.IPEQ(v))
	}
	if v := strings.TrimSpace(f.Status); v != "" {
		q = q.Where(auditlog.OutcomeEQ(v))
	}
	if from, ok := parseTimeBound(f.From, false); ok {
		q = q.Where(auditlog.CreatedAtGTE(from))
	}
	if to, ok := parseTimeBound(f.To, true); ok {
		q = q.Where(auditlog.CreatedAtLTE(to))
	}
	total, err := q.Clone().Count(ctx)
	if err != nil {
		return nil, 0, err
	}
	limit := f.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 500 {
		limit = 500
	}
	offset := f.Offset
	if offset < 0 {
		offset = 0
	}
	rows, err := q.Order(ent.Desc(auditlog.FieldCreatedAt), ent.Desc(auditlog.FieldID)).
		Limit(limit).
		Offset(offset).
		All(ctx)
	if err != nil {
		return nil, 0, err
	}
	return rows, total, nil
}

func parseTimeBound(raw string, endOfDay bool) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, false
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t.UTC(), true
	}
	if t, err := time.Parse("2006-01-02", raw); err == nil {
		t = t.UTC()
		if endOfDay {
			return t.Add(24*time.Hour - time.Nanosecond), true
		}
		return t, true
	}
	return time.Time{}, false
}

// JSONEntry is the transport shape returned by the admin audit API.
type JSONEntry struct {
	ID            int             `json:"id"`
	CreatedAt     string          `json:"created_at"`
	ActorType     string          `json:"actor_type"`
	ActorID       string          `json:"actor_id"`
	ActorUsername string          `json:"actor_username"`
	ActorRole     string          `json:"actor_role"`
	AuthMethod    string          `json:"auth_method"`
	IP            string          `json:"ip"`
	UserAgent     string          `json:"user_agent"`
	Action        string          `json:"action"`
	EntityType    string          `json:"entity_type"`
	EntityID      string          `json:"entity_id"`
	Summary       string          `json:"summary"`
	Metadata      json.RawMessage `json:"metadata"`
	Outcome       string          `json:"outcome"`
	Status        string          `json:"status"`
	HTTPStatus    int             `json:"http_status"`
}

// ToJSONEntry converts an ent row into the API/template representation.
func ToJSONEntry(row *ent.AuditLog) JSONEntry {
	if row == nil {
		return JSONEntry{}
	}
	meta := json.RawMessage("{}")
	if strings.TrimSpace(row.Metadata) != "" && json.Valid([]byte(row.Metadata)) {
		meta = json.RawMessage(row.Metadata)
	}
	return JSONEntry{
		ID:            row.ID,
		CreatedAt:     row.CreatedAt.UTC().Format(time.RFC3339),
		ActorType:     row.ActorType,
		ActorID:       row.ActorID,
		ActorUsername: row.ActorUsername,
		ActorRole:     row.ActorRole,
		AuthMethod:    row.AuthMethod,
		IP:            row.IP,
		UserAgent:     row.UserAgent,
		Action:        row.Action,
		EntityType:    row.EntityType,
		EntityID:      row.EntityID,
		Summary:       row.Summary,
		Metadata:      meta,
		Outcome:       row.Outcome,
		Status:        row.Outcome,
		HTTPStatus:    row.HTTPStatus,
	}
}
