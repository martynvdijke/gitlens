package handlers

import (
	"crypto/hmac"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"gitlens/ent"
	"gitlens/internal/audit"
	"gitlens/internal/auth"
	"gitlens/internal/middleware"

	"github.com/gin-gonic/gin"
)

const (
	deviceCSRFCookieName = "gitlens_device_csrf"
	deviceCSRFMaxAge     = 3600
)

// windowLimiter is a small in-memory sliding-window limiter for the public
// device endpoints. It is intentionally per-process: the app is a single
// instance deployment.
type windowLimiter struct {
	mu      sync.Mutex
	hits    map[string][]time.Time
	nowFunc func() time.Time
}

func newWindowLimiter() *windowLimiter {
	return &windowLimiter{hits: map[string][]time.Time{}, nowFunc: time.Now}
}

func (l *windowLimiter) now() time.Time {
	if l != nil && l.nowFunc != nil {
		return l.nowFunc()
	}
	return time.Now()
}

func (l *windowLimiter) prune(key string, cutoff time.Time) []time.Time {
	existing := l.hits[key]
	kept := existing[:0]
	for _, t := range existing {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	l.hits[key] = kept
	return kept
}

// count returns how many hits fall inside the window without recording one.
func (l *windowLimiter) count(key string, window time.Duration) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	cutoff := l.now().Add(-window)
	return len(l.prune(key, cutoff))
}

// record records a hit for key.
func (l *windowLimiter) record(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.hits[key] = append(l.hits[key], l.now())
}

type rateLimit struct {
	limit  int
	window time.Duration
}

func limiterAllows(l *windowLimiter, key string, limits ...rateLimit) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	for _, lim := range limits {
		kept := l.prune(key, now.Add(-lim.window))
		if len(kept) >= lim.limit {
			return false
		}
	}
	l.hits[key] = append(l.hits[key], now)
	return true
}

// DeviceHandler implements the 6-character device pairing protocol: public
// start/poll JSON endpoints plus the signed-in approval page.
type DeviceHandler struct {
	client   *ent.Client
	store    *auth.DeviceStore
	sessions *middleware.SessionStore
	limiter  *windowLimiter
}

// NewDeviceHandler builds a handler backed by the given ent client and device
// authorization store.
func NewDeviceHandler(client *ent.Client, store *auth.DeviceStore, sessions *middleware.SessionStore) *DeviceHandler {
	return &DeviceHandler{
		client:   client,
		store:    store,
		sessions: sessions,
		limiter:  newWindowLimiter(),
	}
}

// deviceIP records the direct client address (the TCP peer), ignoring
// X-Forwarded-For so a caller cannot spoof another device's IP.
func deviceIP(c *gin.Context) string {
	if c == nil || c.Request == nil {
		return ""
	}
	host := strings.TrimSpace(c.Request.RemoteAddr)
	if h, _, err := net.SplitHostPort(host); err == nil {
		return h
	}
	return host
}

func deviceBaseURL(c *gin.Context) string {
	if base := PublicBaseURL(); base != "" {
		return base
	}
	host := externalHost(c)
	if host == "" {
		host = "localhost"
	}
	return requestScheme(c) + "://" + host
}

func defaultDeviceName(c *gin.Context) string {
	name := truncateForDevice(c.GetHeader("User-Agent"), 100)
	if name != "" {
		return name
	}
	if c.Request != nil && c.Request.Host != "" {
		return truncateForDevice(c.Request.Host, 100)
	}
	return "Device"
}

func truncateForDevice(s string, max int) string {
	s = strings.TrimSpace(s)
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return strings.TrimSpace(string(r[:max]))
}

func deviceNoStore(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	c.Header("Pragma", "no-cache")
}

func deviceJSONError(c *gin.Context, status int, code, description string, retryAfter int) {
	deviceNoStore(c)
	if retryAfter > 0 {
		c.Header("Retry-After", fmt.Sprintf("%d", retryAfter))
	}
	body := gin.H{"error": code}
	if description != "" {
		body["error_description"] = description
	}
	c.JSON(status, body)
}

// Start handles POST /auth/device/start. It is public: no cookie, CSRF or
// bearer credentials are required.
func (h *DeviceHandler) Start(c *gin.Context) {
	deviceNoStore(c)
	ip := deviceIP(c)
	key := "device-start:" + ip
	if !limiterAllows(h.limiter, key,
		rateLimit{limit: 5, window: time.Minute},
		rateLimit{limit: 10, window: time.Hour},
	) {
		deviceJSONError(c, http.StatusTooManyRequests, "rate_limited", "Too many device pairing requests. Try again later.", 60)
		return
	}

	var body struct {
		DeviceName string `json:"device_name"`
	}
	raw, err := io.ReadAll(io.LimitReader(c.Request.Body, 4096))
	if err != nil {
		deviceJSONError(c, http.StatusBadRequest, "invalid_request", "Could not read the request body.", 0)
		return
	}
	if len(strings.TrimSpace(string(raw))) > 0 {
		if err := json.Unmarshal(raw, &body); err != nil {
			deviceJSONError(c, http.StatusBadRequest, "invalid_request", "The request body must be JSON.", 0)
			return
		}
	}
	deviceName := truncateForDevice(body.DeviceName, auth.DeviceMaxDeviceNameSize)
	if deviceName == "" {
		deviceName = defaultDeviceName(c)
	}
	if h.store == nil {
		audit.Record(c, h.client, audit.Event{
			Action: "auth.device.start", EntityType: "device", Outcome: "failure",
			HTTPStatus: http.StatusServiceUnavailable, Summary: "device pairing start failed: unavailable",
			Metadata: map[string]any{"reason": "store_unavailable"},
		})
		deviceJSONError(c, http.StatusServiceUnavailable, "server_error", "Device pairing is unavailable.", 0)
		return
	}
	start, err := h.store.Start(c.Request.Context(), ip, deviceName, deviceBaseURL(c))
	if err != nil {
		log.Printf("device auth: start failed: %v", err)
		audit.Record(c, h.client, audit.Event{
			Action: "auth.device.start", EntityType: "device", Outcome: "failure",
			HTTPStatus: http.StatusInternalServerError, Summary: "device pairing start failed",
			Metadata: map[string]any{"reason": "store_error"},
		})
		deviceJSONError(c, http.StatusInternalServerError, "server_error", "Could not start device pairing.", 0)
		return
	}
	audit.Record(c, h.client, audit.Event{
		ActorType: "device", AuthMethod: "device", Action: "auth.device.start",
		EntityType: "device", Summary: "device pairing started for " + deviceName,
		Metadata: map[string]any{"device_name": deviceName},
	})
	deviceNoStore(c)
	c.JSON(http.StatusOK, start)
}

// Poll handles POST /auth/device/poll. It is public and returns either a
// device-flow error or a freshly minted personal API token once approved.
func (h *DeviceHandler) Poll(c *gin.Context) {
	deviceNoStore(c)
	ip := deviceIP(c)
	key := "device-poll:" + ip
	if !limiterAllows(h.limiter, key, rateLimit{limit: 60, window: time.Minute}) {
		deviceJSONError(c, http.StatusTooManyRequests, "slow_down", "Too many polling requests.", 5)
		return
	}

	var body struct {
		DeviceCode string `json:"device_code"`
	}
	raw, err := io.ReadAll(io.LimitReader(c.Request.Body, 4096))
	if err != nil {
		deviceJSONError(c, http.StatusBadRequest, "invalid_grant", "", 0)
		return
	}
	if len(strings.TrimSpace(string(raw))) > 0 {
		if err := json.Unmarshal(raw, &body); err != nil {
			deviceJSONError(c, http.StatusBadRequest, "invalid_grant", "", 0)
			return
		}
	}
	deviceCode := strings.TrimSpace(body.DeviceCode)
	if deviceCode == "" || h.store == nil {
		deviceJSONError(c, http.StatusBadRequest, "invalid_grant", "", 0)
		return
	}

	res, err := h.store.Poll(c.Request.Context(), deviceCode)
	if err != nil {
		log.Printf("device auth: poll failed: %v", err)
		deviceJSONError(c, http.StatusInternalServerError, "server_error", "Could not check device pairing.", 0)
		return
	}
	h.writePollStatus(c, deviceCode, res)
}

func (h *DeviceHandler) writePollStatus(c *gin.Context, deviceCode string, res auth.DevicePollResult) {
	switch res.Status {
	case auth.DeviceStatusPending:
		deviceJSONError(c, http.StatusBadRequest, "authorization_pending", "The user has not approved this sign-in yet.", 2)
	case auth.DeviceStatusSlowDown:
		deviceJSONError(c, http.StatusBadRequest, "slow_down", "Polling too quickly. Increase the interval.", 5)
	case auth.DeviceStatusAccessDenied:
		deviceJSONError(c, http.StatusBadRequest, "access_denied", "", 0)
	case auth.DeviceStatusExpired:
		deviceJSONError(c, http.StatusBadRequest, "expired_token", "", 0)
	case auth.DeviceStatusInvalid:
		deviceJSONError(c, http.StatusBadRequest, "invalid_grant", "", 0)
	case auth.DeviceStatusApproved:
		consumed, err := h.store.ConsumeApproved(c.Request.Context(), deviceCode)
		if err != nil {
			log.Printf("device auth: consume failed: %v", err)
			deviceJSONError(c, http.StatusInternalServerError, "server_error", "Could not complete device sign-in.", 0)
			return
		}
		if consumed.Status != auth.DeviceStatusApproved {
			h.writePollStatus(c, deviceCode, consumed)
			return
		}
		h.mintToken(c, consumed.UserID, consumed.Device)
	default:
		deviceJSONError(c, http.StatusBadRequest, "invalid_grant", "", 0)
	}
}

func (h *DeviceHandler) mintToken(c *gin.Context, userID int64, deviceName string) {
	if h.client == nil {
		deviceJSONError(c, http.StatusInternalServerError, "server_error", "Could not complete device sign-in.", 0)
		return
	}
	u, err := h.client.User.Get(c.Request.Context(), int(userID))
	if err != nil {
		if ent.IsNotFound(err) {
			deviceJSONError(c, http.StatusBadRequest, "access_denied", "", 0)
			return
		}
		log.Printf("device auth: load approving user: %v", err)
		deviceJSONError(c, http.StatusInternalServerError, "server_error", "Could not complete device sign-in.", 0)
		return
	}
	plain, hash, err := middleware.GenerateToken()
	if err != nil {
		log.Printf("device auth: generate token: %v", err)
		deviceJSONError(c, http.StatusInternalServerError, "server_error", "Could not complete device sign-in.", 0)
		return
	}
	name := truncateForDevice("Paired: "+truncateForDevice(deviceName, 80), 100)
	if strings.TrimSpace(name) == "Paired:" {
		name = "Paired: device"
	}
	created, err := h.client.ApiToken.Create().
		SetUserID(int(u.ID)).
		SetName(name).
		SetTokenHash(hash).
		Save(c.Request.Context())
	if err != nil {
		log.Printf("device auth: create api token: %v", err)
		deviceJSONError(c, http.StatusInternalServerError, "server_error", "Could not complete device sign-in.", 0)
		return
	}
	role := "user"
	if u.IsAdmin {
		role = "admin"
	}
	audit.Record(c, h.client, audit.Event{
		ActorType: "user", ActorID: strconv.Itoa(u.ID), ActorUsername: u.Login, ActorRole: role,
		AuthMethod: "device", Action: "auth.device.token.mint", EntityType: "api_token",
		EntityID: strconv.Itoa(created.ID),
		Summary:  fmt.Sprintf("device %q completed pairing as %s (token #%d)", deviceName, u.Login, created.ID),
		Metadata: map[string]any{"token_id": created.ID, "token_name": name, "device_name": deviceName, "user_id": u.ID},
	})
	deviceNoStore(c)
	c.JSON(http.StatusOK, gin.H{
		"token":      plain,
		"token_type": "Bearer",
		"expires_in": 0,
		"user": gin.H{
			"id":       u.ID,
			"name":     u.Name,
			"username": u.Login,
			"email":    u.OidcEmail,
			"role":     role,
		},
	})
}

// currentDeviceUser resolves the signed-in user from the OIDC signed cookie
// or the legacy browser session.
func (h *DeviceHandler) currentDeviceUser(c *gin.Context) (*ent.User, bool) {
	if h.client == nil {
		return nil, false
	}
	var userID int64
	if id, ok := auth.GetUserIDFromSession(c); ok {
		userID = id
	} else if h.sessions != nil {
		if cookie, err := c.Cookie("gitlens_session"); err == nil && cookie != "" {
			if id, ok, refreshed := h.sessions.GetWithRefresh(cookie); ok {
				if refreshed {
					middleware.SetSessionCookie(c, cookie)
				}
				userID = id
			}
		}
	}
	if userID == 0 {
		return nil, false
	}
	u, err := h.client.User.Get(c.Request.Context(), int(userID))
	if err != nil {
		return nil, false
	}
	return u, true
}

func (h *DeviceHandler) redirectToLogin(c *gin.Context) {
	path := "/auth/github"
	if auth.LoadConfig().Valid() {
		path = "/auth/login"
	}
	next := c.Request.URL.RequestURI()
	c.Redirect(http.StatusSeeOther, path+"?next="+url.QueryEscape(next))
}

func newDeviceCSRFToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func deviceCookieSecure(c *gin.Context) bool {
	return c.Request != nil && (c.Request.TLS != nil || c.GetHeader("X-Forwarded-Proto") == "https")
}

// ensureDeviceCSRF returns the double-submit CSRF token stored in a cookie,
// minting one when absent. The hidden form field carries the same value and
// the POST handlers compare them in constant time.
func ensureDeviceCSRF(c *gin.Context) string {
	if existing, err := c.Cookie(deviceCSRFCookieName); err == nil && len(existing) >= 32 {
		return existing
	}
	token, err := newDeviceCSRFToken()
	if err != nil {
		return ""
	}
	c.SetSameSite(http.SameSiteLaxMode)
	c.SetCookie(deviceCSRFCookieName, token, deviceCSRFMaxAge, "/", "", deviceCookieSecure(c), true)
	return token
}

func validDeviceCSRF(c *gin.Context, formToken string) bool {
	cookie, err := c.Cookie(deviceCSRFCookieName)
	if err != nil || cookie == "" || formToken == "" {
		return false
	}
	return hmac.Equal([]byte(cookie), []byte(formToken))
}

type devicePageData struct {
	Title       string
	State       string
	Code        string
	DisplayCode string
	DeviceName  string
	IP          string
	ExpiresAt   string
	Message     string
	Warning     string
	CSRF        string
	UserLogin   string
	UserID      int64
}

func (h *DeviceHandler) pageData(c *gin.Context, rawCode string) devicePageData {
	code := auth.NormalizeUserCode(rawCode)
	data := devicePageData{
		Title:       "Approve device sign-in",
		State:       "empty",
		Code:        code,
		DisplayCode: auth.FormatUserCode(code),
		CSRF:        ensureDeviceCSRF(c),
	}
	if code == "" {
		data.Message = "Enter the six-character code shown on your device."
		return data
	}
	if !auth.ValidUserCode(code) {
		data.State = "invalid"
		data.Message = "That code is not valid. Codes have six characters and never include I, O, 0 or 1."
		return data
	}
	if h.store == nil {
		data.State = "invalid"
		data.Message = "Device pairing is unavailable on this server."
		return data
	}
	req, err := h.store.LookupByUserCode(c.Request.Context(), code)
	if err != nil {
		if errors.Is(err, auth.ErrDeviceNotFound) || errors.Is(err, auth.ErrDeviceCodeInvalid) {
			data.State = "invalid"
			data.Message = "That code is not valid or has expired. Start again from your device."
			return data
		}
		log.Printf("device auth: lookup code: %v", err)
		data.State = "invalid"
		data.Message = "The sign-in request could not be checked. Try again."
		return data
	}
	data.State = req.State
	data.DeviceName = req.DeviceName
	data.IP = req.IP
	if !req.ExpiresAt.IsZero() {
		data.ExpiresAt = req.ExpiresAt.UTC().Format("2006-01-02 15:04:05 UTC")
	}
	data.Warning = "Only approve if you started this sign-in on your own device and the code matches what it shows."
	switch req.State {
	case "approved":
		data.Message = "Approved. Return to your device to finish signing in."
	case "denied":
		data.Message = "This sign-in request was denied."
	case "expired":
		data.Message = "This sign-in request has expired. Start again from your device."
	case "pending":
		data.Message = "Check that this code matches the one shown on your device before approving."
	}
	if c.Query("status") == "denied" && req.State != "pending" {
		data.State = req.State
	}
	return data
}

// Page handles GET /auth/device: the signed-in browser approval page.
func (h *DeviceHandler) Page(c *gin.Context) {
	deviceNoStore(c)
	u, ok := h.currentDeviceUser(c)
	if !ok {
		h.redirectToLogin(c)
		return
	}
	data := h.pageData(c, c.Query("code"))
	data.UserLogin = u.Login
	data.UserID = int64(u.ID)
	c.HTML(http.StatusOK, "device.html", data)
}

// Approve handles POST /auth/device/approve.
func (h *DeviceHandler) Approve(c *gin.Context) {
	deviceNoStore(c)
	if err := c.Request.ParseForm(); err != nil {
		c.String(http.StatusBadRequest, "invalid request")
		return
	}
	if !validDeviceCSRF(c, c.PostForm("csrf_token")) {
		audit.Record(c, h.client, audit.Event{
			Action: "auth.device.approve", EntityType: "device", Outcome: "denied",
			HTTPStatus: http.StatusForbidden, Summary: "device approval rejected: invalid CSRF token",
			Metadata: map[string]any{"reason": "invalid_csrf"},
		})
		c.String(http.StatusForbidden, "invalid csrf token")
		return
	}
	u, ok := h.currentDeviceUser(c)
	if !ok {
		h.redirectToLogin(c)
		return
	}
	code := auth.NormalizeUserCode(c.PostForm("code"))
	reqInfo, _ := h.store.LookupByUserCode(c.Request.Context(), code)
	failKey := fmt.Sprintf("device-approve:%d:%s", u.ID, deviceIP(c))
	if h.limiter.count(failKey, 15*time.Minute) >= 10 {
		audit.Record(c, h.client, audit.Event{
			ActorType: actorTypeForUser(u), ActorID: strconv.Itoa(u.ID), ActorUsername: u.Login, ActorRole: roleForUser(u),
			Action: "auth.device.approve", EntityType: "device", Outcome: "denied",
			HTTPStatus: http.StatusTooManyRequests, Summary: "device approval rate limited",
			Metadata: map[string]any{"reason": "rate_limited"},
		})
		deviceNoStore(c)
		c.String(http.StatusTooManyRequests, "too many failed approval attempts; try again later")
		return
	}
	if err := h.store.Approve(c.Request.Context(), int64(u.ID), code); err != nil {
		h.limiter.record(failKey)
		audit.Record(c, h.client, audit.Event{
			ActorType: actorTypeForUser(u), ActorID: strconv.Itoa(u.ID), ActorUsername: u.Login, ActorRole: roleForUser(u),
			Action: "auth.device.approve", EntityType: "device", Outcome: "failure",
			HTTPStatus: http.StatusBadRequest, Summary: u.Login + " device approval failed",
			Metadata: map[string]any{"reason": "invalid_or_expired", "device_name": deviceNameOf(reqInfo)},
		})
		if errors.Is(err, auth.ErrDeviceCodeInvalid) || errors.Is(err, auth.ErrDeviceNotFound) {
			data := h.pageData(c, code)
			data.UserLogin = u.Login
			data.UserID = int64(u.ID)
			if data.State == "pending" || data.State == "empty" {
				data.State = "invalid"
				data.Message = "This sign-in request is no longer valid. It may have expired, been denied, or already been approved by another account."
			}
			c.HTML(http.StatusBadRequest, "device.html", data)
			return
		}
		log.Printf("device auth: approve: %v", err)
		c.String(http.StatusInternalServerError, "could not approve sign-in")
		return
	}
	audit.Record(c, h.client, audit.Event{
		ActorType: actorTypeForUser(u), ActorID: strconv.Itoa(u.ID), ActorUsername: u.Login, ActorRole: roleForUser(u),
		AuthMethod: "session", Action: "auth.device.approve", EntityType: "device",
		Summary:  u.Login + " approved device pairing for " + deviceNameOf(reqInfo),
		Metadata: map[string]any{"device_name": deviceNameOf(reqInfo), "device_ip": deviceIPOf(reqInfo)},
	})
	next := "/auth/device"
	if code != "" {
		next += "?code=" + url.QueryEscape(code) + "&status=approved"
	}
	c.Redirect(http.StatusSeeOther, next)
}

// Deny handles POST /auth/device/deny.
func (h *DeviceHandler) Deny(c *gin.Context) {
	deviceNoStore(c)
	if err := c.Request.ParseForm(); err != nil {
		c.String(http.StatusBadRequest, "invalid request")
		return
	}
	if !validDeviceCSRF(c, c.PostForm("csrf_token")) {
		audit.Record(c, h.client, audit.Event{
			Action: "auth.device.deny", EntityType: "device", Outcome: "denied",
			HTTPStatus: http.StatusForbidden, Summary: "device denial rejected: invalid CSRF token",
			Metadata: map[string]any{"reason": "invalid_csrf"},
		})
		c.String(http.StatusForbidden, "invalid csrf token")
		return
	}
	u, ok := h.currentDeviceUser(c)
	if !ok {
		h.redirectToLogin(c)
		return
	}
	code := auth.NormalizeUserCode(c.PostForm("code"))
	reqInfo, _ := h.store.LookupByUserCode(c.Request.Context(), code)
	if err := h.store.Deny(c.Request.Context(), code); err != nil {
		audit.Record(c, h.client, audit.Event{
			ActorType: actorTypeForUser(u), ActorID: strconv.Itoa(u.ID), ActorUsername: u.Login, ActorRole: roleForUser(u),
			Action: "auth.device.deny", EntityType: "device", Outcome: "failure",
			HTTPStatus: http.StatusBadRequest, Summary: u.Login + " device denial failed",
			Metadata: map[string]any{"reason": "invalid_or_expired", "device_name": deviceNameOf(reqInfo)},
		})
		if errors.Is(err, auth.ErrDeviceCodeInvalid) || errors.Is(err, auth.ErrDeviceNotFound) {
			data := h.pageData(c, code)
			data.UserLogin = u.Login
			data.UserID = int64(u.ID)
			if data.State == "pending" || data.State == "empty" {
				data.State = "invalid"
				data.Message = "This sign-in request is no longer valid."
			}
			c.HTML(http.StatusBadRequest, "device.html", data)
			return
		}
		log.Printf("device auth: deny: %v", err)
		c.String(http.StatusInternalServerError, "could not deny sign-in")
		return
	}
	audit.Record(c, h.client, audit.Event{
		ActorType: actorTypeForUser(u), ActorID: strconv.Itoa(u.ID), ActorUsername: u.Login, ActorRole: roleForUser(u),
		AuthMethod: "session", Action: "auth.device.deny", EntityType: "device",
		Summary:  u.Login + " denied device pairing for " + deviceNameOf(reqInfo),
		Metadata: map[string]any{"device_name": deviceNameOf(reqInfo), "device_ip": deviceIPOf(reqInfo)},
	})
	next := "/auth/device"
	if code != "" {
		next += "?code=" + url.QueryEscape(code) + "&status=denied"
	}
	c.Redirect(http.StatusSeeOther, next)
}

func deviceNameOf(req *auth.DeviceRequest) string {
	if req == nil || req.DeviceName == "" {
		return "unknown device"
	}
	return req.DeviceName
}

func deviceIPOf(req *auth.DeviceRequest) string {
	if req == nil {
		return ""
	}
	return req.IP
}
