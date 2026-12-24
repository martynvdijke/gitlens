package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"math/big"
	"strings"
	"time"
	"unicode"
)

// Device pairing (RFC 8628-like) constants. A device shows a six-character
// user code; an already signed-in person approves it in the browser and the
// device receives a freshly minted personal API token.
const (
	DeviceCodeTTL           = 10 * time.Minute
	DevicePollInterval      = 2 * time.Second
	DeviceSlowDownInterval  = 5 * time.Second
	DeviceUserCodeAlphabet  = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	DeviceUserCodeLength    = 6
	deviceRowRetention      = 24 * time.Hour
	deviceUserCodeAttempts  = 3
	DeviceMaxDeviceNameSize = 200
)

var (
	// ErrDeviceCodeInvalid is returned when a user-entered code is malformed.
	ErrDeviceCodeInvalid = errors.New("invalid device user code")
	// ErrDeviceNotFound is returned when a user code is unknown or no longer
	// pending for this user.
	ErrDeviceNotFound = errors.New("device authorization not found")
	// ErrDeviceDeviceCodeInvalid is returned for unknown, consumed or malformed
	// device codes.
	ErrDeviceDeviceCodeInvalid = errors.New("invalid device code")
)

// DeviceStart is the payload returned by POST /auth/device/start.
type DeviceStart struct {
	DeviceCode              string `json:"device_code"`
	UserCode                string `json:"user_code"`
	VerificationURI         string `json:"verification_uri"`
	VerificationURIComplete string `json:"verification_uri_complete"`
	ExpiresIn               int    `json:"expires_in"`
	Interval                int    `json:"interval"`
}

// DevicePollStatus describes the state of a device authorization when polled.
type DevicePollStatus int

const (
	DeviceStatusInvalid DevicePollStatus = iota
	DeviceStatusPending
	DeviceStatusSlowDown
	DeviceStatusApproved
	DeviceStatusAccessDenied
	DeviceStatusExpired
)

// DevicePollResult is the outcome of a poll lookup.
type DevicePollResult struct {
	Status  DevicePollStatus
	UserID  int64
	Device  string
	Expires time.Time
}

// DeviceRequest is the browser-facing view of a pending authorization.
type DeviceRequest struct {
	UserCode   string
	DeviceName string
	IP         string
	State      string // pending, approved, denied, expired
	ExpiresAt  time.Time
	ApprovedBy int64
}

// DeviceStore persists device authorizations in raw SQLite. Only SHA-256
// hashes of the device code and normalized user code are stored.
type DeviceStore struct {
	db  *sql.DB
	now func() time.Time
}

// NewDeviceStore initializes the device_authorizations table.
func NewDeviceStore(db *sql.DB) *DeviceStore {
	store := &DeviceStore{db: db, now: time.Now}
	if err := store.init(); err != nil {
		log.Printf("Failed to initialize device auth store: %v", err)
	}
	return store
}

func (s *DeviceStore) init() error {
	if s == nil || s.db == nil {
		return fmt.Errorf("nil database")
	}
	if _, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS device_authorizations (
		device_code_hash TEXT PRIMARY KEY,
		user_code_hash TEXT NOT NULL UNIQUE,
		device_name TEXT NOT NULL DEFAULT '',
		ip TEXT NOT NULL DEFAULT '',
		created_at INTEGER NOT NULL,
		expires_at INTEGER NOT NULL,
		user_id INTEGER NULL,
		approved_at INTEGER NULL,
		denied_at INTEGER NULL,
		consumed_at INTEGER NULL,
		last_polled_at INTEGER NULL
	)`); err != nil {
		return err
	}
	_, err := s.db.Exec(`CREATE INDEX IF NOT EXISTS idx_device_authorizations_expires_at
		ON device_authorizations(expires_at)`)
	return err
}

func (s *DeviceStore) clock() time.Time {
	if s != nil && s.now != nil {
		return s.now().UTC()
	}
	return time.Now().UTC()
}

// NormalizeUserCode canonicalises a six-character code: uppercase, spaces,
// hyphens and underscores are stripped, and the result must be exactly six
// characters from the unambiguous alphabet. Invalid input is returned in its
// normalized (but still invalid) form so callers can display it safely.
func NormalizeUserCode(raw string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(strings.TrimSpace(raw)) {
		if r == '-' || r == '_' || unicode.IsSpace(r) {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// ValidUserCode reports whether normalized is exactly six alphabet characters.
func ValidUserCode(normalized string) bool {
	if len(normalized) != DeviceUserCodeLength {
		return false
	}
	for i := 0; i < len(normalized); i++ {
		if !strings.ContainsRune(DeviceUserCodeAlphabet, rune(normalized[i])) {
			return false
		}
	}
	return true
}

// FormatUserCode displays a six-character code as XXX-XXX. Input that is not
// valid is returned unchanged so the UI can show what the user typed.
func FormatUserCode(normalized string) string {
	if len(normalized) != DeviceUserCodeLength {
		return normalized
	}
	return normalized[:3] + "-" + normalized[3:]
}

func hashDeviceSecret(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

func generateDeviceUserCode() (string, error) {
	limit := big.NewInt(int64(len(DeviceUserCodeAlphabet)))
	var b strings.Builder
	for i := 0; i < DeviceUserCodeLength; i++ {
		n, err := rand.Int(rand.Reader, limit)
		if err != nil {
			return "", err
		}
		b.WriteByte(DeviceUserCodeAlphabet[n.Int64()])
	}
	return b.String(), nil
}

func generateDeviceCode() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func truncateDeviceText(s string, max int) string {
	s = strings.TrimSpace(s)
	if len(s) <= max {
		return s
	}
	// Keep the truncation valid UTF-8 for device names from headers.
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return strings.TrimSpace(string(r[:max]))
}

// Cleanup removes rows that expired more than 24 hours ago and prunes older
// terminal rows. Failures are best-effort and never block a request.
func (s *DeviceStore) Cleanup(ctx context.Context) {
	if s == nil || s.db == nil {
		return
	}
	cutoff := s.clock().Add(-deviceRowRetention).Unix()
	_, _ = s.db.ExecContext(ctx, `DELETE FROM device_authorizations
		WHERE expires_at <= ?
		   OR (approved_at IS NOT NULL AND approved_at <= ?)
		   OR (denied_at IS NOT NULL AND denied_at <= ?)
		   OR (consumed_at IS NOT NULL AND consumed_at <= ?)`,
		cutoff, cutoff, cutoff, cutoff)
}

// Start creates a pending device authorization. The raw device code is
// returned once and only its hash is persisted. The user code is generated
// with retry on the unique constraint.
func (s *DeviceStore) Start(ctx context.Context, ip, deviceName, baseURL string) (*DeviceStart, error) {
	if s == nil || s.db == nil {
		return nil, fmt.Errorf("device auth store unavailable")
	}
	s.Cleanup(ctx)
	deviceCode, err := generateDeviceCode()
	if err != nil {
		return nil, err
	}
	now := s.clock()
	deviceName = truncateDeviceText(deviceName, DeviceMaxDeviceNameSize)
	ip = truncateDeviceText(ip, 100)
	base := strings.TrimRight(baseURL, "/")
	verificationURI := base + "/auth/device"

	for attempt := 0; attempt < deviceUserCodeAttempts; attempt++ {
		userCode, err := generateDeviceUserCode()
		if err != nil {
			return nil, err
		}
		_, err = s.db.ExecContext(ctx, `INSERT INTO device_authorizations
			(device_code_hash, user_code_hash, device_name, ip, created_at, expires_at)
			VALUES (?, ?, ?, ?, ?, ?)`,
			hashDeviceSecret(deviceCode),
			hashDeviceSecret(userCode),
			deviceName,
			ip,
			now.Unix(),
			now.Add(DeviceCodeTTL).Unix(),
		)
		if err == nil {
			return &DeviceStart{
				DeviceCode:              deviceCode,
				UserCode:                userCode,
				VerificationURI:         verificationURI,
				VerificationURIComplete: verificationURI + "?code=" + userCode,
				ExpiresIn:               int(DeviceCodeTTL.Seconds()),
				Interval:                int(DevicePollInterval.Seconds()),
			}, nil
		}
		if !strings.Contains(err.Error(), "UNIQUE constraint failed") {
			return nil, err
		}
	}
	return nil, fmt.Errorf("could not allocate a unique user code")
}

// LookupByUserCode resolves a browser-entered code to its current state.
func (s *DeviceStore) LookupByUserCode(ctx context.Context, raw string) (*DeviceRequest, error) {
	code := NormalizeUserCode(raw)
	if !ValidUserCode(code) {
		return nil, ErrDeviceCodeInvalid
	}
	if s == nil || s.db == nil {
		return nil, fmt.Errorf("device auth store unavailable")
	}
	var deviceName, ip string
	var expiresAt int64
	var userID, approvedAt, deniedAt sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT device_name, ip, expires_at, user_id, approved_at, denied_at
		FROM device_authorizations WHERE user_code_hash = ?`,
		hashDeviceSecret(code),
	).Scan(&deviceName, &ip, &expiresAt, &userID, &approvedAt, &deniedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrDeviceNotFound
	}
	if err != nil {
		return nil, err
	}
	now := s.clock().Unix()
	state := "pending"
	switch {
	case approvedAt.Valid:
		state = "approved"
	case deniedAt.Valid:
		state = "denied"
	case expiresAt <= now:
		state = "expired"
	}
	req := &DeviceRequest{
		UserCode:   code,
		DeviceName: deviceName,
		IP:         ip,
		State:      state,
		ExpiresAt:  time.Unix(expiresAt, 0).UTC(),
	}
	if userID.Valid {
		req.ApprovedBy = userID.Int64
	}
	return req, nil
}

// Approve binds a pending authorization to userID. Re-approving a live
// request by the same user is idempotent; every other non-pending state is
// rejected.
func (s *DeviceStore) Approve(ctx context.Context, userID int64, raw string) error {
	code := NormalizeUserCode(raw)
	if !ValidUserCode(code) {
		return ErrDeviceCodeInvalid
	}
	if s == nil || s.db == nil {
		return fmt.Errorf("device auth store unavailable")
	}
	now := s.clock().Unix()
	hash := hashDeviceSecret(code)
	res, err := s.db.ExecContext(ctx, `UPDATE device_authorizations
		SET user_id = ?, approved_at = ?
		WHERE user_code_hash = ?
		  AND user_id IS NULL
		  AND approved_at IS NULL
		  AND denied_at IS NULL
		  AND consumed_at IS NULL
		  AND expires_at > ?`,
		userID, now, hash, now)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 1 {
		return nil
	}
	// No row updated: allow repeating an approval by the same user while the
	// request is still live (and unconsumed); otherwise report not found.
	var existingUser, approvedAt, deniedAt, consumedAt sql.NullInt64
	var expiresAt int64
	err = s.db.QueryRowContext(ctx, `SELECT user_id, approved_at, denied_at, consumed_at, expires_at
		FROM device_authorizations WHERE user_code_hash = ?`, hash).
		Scan(&existingUser, &approvedAt, &deniedAt, &consumedAt, &expiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrDeviceNotFound
	}
	if err != nil {
		return err
	}
	if existingUser.Valid && existingUser.Int64 == userID &&
		approvedAt.Valid && !deniedAt.Valid && !consumedAt.Valid && expiresAt > now {
		return nil
	}
	return ErrDeviceNotFound
}

// Deny marks a pending authorization as denied. Denying an already denied
// request is idempotent.
func (s *DeviceStore) Deny(ctx context.Context, raw string) error {
	code := NormalizeUserCode(raw)
	if !ValidUserCode(code) {
		return ErrDeviceCodeInvalid
	}
	if s == nil || s.db == nil {
		return fmt.Errorf("device auth store unavailable")
	}
	now := s.clock().Unix()
	hash := hashDeviceSecret(code)
	res, err := s.db.ExecContext(ctx, `UPDATE device_authorizations
		SET denied_at = ?
		WHERE user_code_hash = ?
		  AND approved_at IS NULL
		  AND consumed_at IS NULL
		  AND denied_at IS NULL
		  AND expires_at > ?`,
		now, hash, now)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 1 {
		return nil
	}
	var deniedAt, approvedAt, consumedAt sql.NullInt64
	var expiresAt int64
	err = s.db.QueryRowContext(ctx, `SELECT denied_at, approved_at, consumed_at, expires_at
		FROM device_authorizations WHERE user_code_hash = ?`, hash).
		Scan(&deniedAt, &approvedAt, &consumedAt, &expiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrDeviceNotFound
	}
	if err != nil {
		return err
	}
	if deniedAt.Valid && !approvedAt.Valid && !consumedAt.Valid {
		return nil
	}
	return ErrDeviceNotFound
}

func (s *DeviceStore) inspectDeviceCode(ctx context.Context, hash string, now int64) (DevicePollResult, error) {
	var userID, approvedAt, deniedAt, consumedAt, lastPolled sql.NullInt64
	var expiresAt int64
	var deviceName string
	err := s.db.QueryRowContext(ctx, `SELECT user_id, approved_at, denied_at, consumed_at,
		expires_at, last_polled_at, device_name
		FROM device_authorizations WHERE device_code_hash = ?`, hash).
		Scan(&userID, &approvedAt, &deniedAt, &consumedAt, &expiresAt, &lastPolled, &deviceName)
	if errors.Is(err, sql.ErrNoRows) {
		return DevicePollResult{Status: DeviceStatusInvalid}, nil
	}
	if err != nil {
		return DevicePollResult{}, err
	}
	res := DevicePollResult{
		Device:  deviceName,
		Expires: time.Unix(expiresAt, 0).UTC(),
	}
	switch {
	case consumedAt.Valid:
		res.Status = DeviceStatusInvalid
	case deniedAt.Valid:
		res.Status = DeviceStatusAccessDenied
	case expiresAt <= now:
		res.Status = DeviceStatusExpired
	case approvedAt.Valid && userID.Valid:
		res.Status = DeviceStatusApproved
		res.UserID = userID.Int64
	default:
		res.Status = DeviceStatusPending
	}
	return res, nil
}

// Poll reports the current state of a device authorization and enforces the
// poll interval through slow_down. On approval it returns DeviceStatusApproved
// only; the handler must still call ConsumeApproved atomically.
func (s *DeviceStore) Poll(ctx context.Context, deviceCode string) (DevicePollResult, error) {
	deviceCode = strings.TrimSpace(deviceCode)
	if deviceCode == "" {
		return DevicePollResult{Status: DeviceStatusInvalid}, nil
	}
	if s == nil || s.db == nil {
		return DevicePollResult{}, fmt.Errorf("device auth store unavailable")
	}
	s.Cleanup(ctx)
	now := s.clock().Unix()
	hash := hashDeviceSecret(deviceCode)
	res, err := s.inspectDeviceCode(ctx, hash, now)
	if err != nil {
		return DevicePollResult{}, err
	}
	if res.Status != DeviceStatusPending {
		return res, nil
	}
	var lastPolled sql.NullInt64
	if err := s.db.QueryRowContext(ctx, `SELECT last_polled_at FROM device_authorizations
		WHERE device_code_hash = ?`, hash).Scan(&lastPolled); err != nil {
		return DevicePollResult{}, err
	}
	// Always record this poll so polling faster than the interval keeps
	// receiving slow_down until the caller backs off.
	if _, err := s.db.ExecContext(ctx, `UPDATE device_authorizations
		SET last_polled_at = ? WHERE device_code_hash = ?`, now, hash); err != nil {
		return DevicePollResult{}, err
	}
	if lastPolled.Valid && now-lastPolled.Int64 < int64(DevicePollInterval.Seconds()) {
		res.Status = DeviceStatusSlowDown
		return res, nil
	}
	return res, nil
}

// ConsumeApproved atomically marks an approved authorization as consumed and
// returns the approving user ID. Only one concurrent caller can win; every
// other caller receives the appropriate terminal status.
func (s *DeviceStore) ConsumeApproved(ctx context.Context, deviceCode string) (DevicePollResult, error) {
	deviceCode = strings.TrimSpace(deviceCode)
	if deviceCode == "" {
		return DevicePollResult{Status: DeviceStatusInvalid}, nil
	}
	if s == nil || s.db == nil {
		return DevicePollResult{}, fmt.Errorf("device auth store unavailable")
	}
	now := s.clock().Unix()
	hash := hashDeviceSecret(deviceCode)
	res, err := s.db.ExecContext(ctx, `UPDATE device_authorizations
		SET consumed_at = ?
		WHERE device_code_hash = ?
		  AND user_id IS NOT NULL
		  AND approved_at IS NOT NULL
		  AND denied_at IS NULL
		  AND consumed_at IS NULL
		  AND expires_at > ?`,
		now, hash, now)
	if err != nil {
		return DevicePollResult{}, err
	}
	if n, _ := res.RowsAffected(); n == 1 {
		var userID int64
		var deviceName string
		if err := s.db.QueryRowContext(ctx, `SELECT user_id, device_name FROM device_authorizations
			WHERE device_code_hash = ?`, hash).Scan(&userID, &deviceName); err != nil {
			return DevicePollResult{Status: DeviceStatusInvalid}, nil
		}
		return DevicePollResult{Status: DeviceStatusApproved, UserID: userID, Device: deviceName}, nil
	}
	return s.inspectDeviceCode(ctx, hash, now)
}
