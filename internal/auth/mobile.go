package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"
)

const (
	mobileAuthCodeTTL     = 2 * time.Minute
	sqliteTimeLayout      = "2006-01-02 15:04:05"
	mobileAuthCallbackURL = "gitlens://auth"
)

// ErrInvalidMobileAuthCode is returned for unknown, expired, or already-used
// mobile handoff codes.
var ErrInvalidMobileAuthCode = errors.New("invalid mobile auth code")

// MobileAuthStore persists one-time codes handed from the OIDC callback to the
// mobile app's exchange request. Only the SHA-256 hash of each code is stored.
type MobileAuthStore struct {
	db *sql.DB
}

func NewMobileAuthStore(db *sql.DB) *MobileAuthStore {
	store := &MobileAuthStore{db: db}
	if err := store.init(); err != nil {
		log.Printf("Failed to initialize mobile auth store: %v", err)
	}
	return store
}

func (s *MobileAuthStore) init() error {
	if s == nil || s.db == nil {
		return fmt.Errorf("nil database")
	}
	_, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS mobile_auth_codes (
		code_hash TEXT PRIMARY KEY,
		user_id TEXT NOT NULL,
		created_at DATETIME NOT NULL,
		expires_at DATETIME NOT NULL,
		used_at DATETIME NULL
	)`)
	return err
}

func hashMobileAuthCode(code string) string {
	sum := sha256.Sum256([]byte(code))
	return hex.EncodeToString(sum[:])
}

func generateMobileAuthCode() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// CreateMobileAuthCode issues a single-use code for userID. The raw code is
// returned once to the callback redirect; only its hash is persisted.
func (s *MobileAuthStore) CreateMobileAuthCode(userID int64) (string, error) {
	if s == nil || s.db == nil {
		return "", fmt.Errorf("mobile auth store unavailable")
	}
	code, err := generateMobileAuthCode()
	if err != nil {
		return "", err
	}
	now := time.Now().UTC()
	// Opportunistic cleanup; failure must not block issuing a new code.
	_, _ = s.db.Exec(
		`DELETE FROM mobile_auth_codes WHERE expires_at <= ?`,
		now.Format(sqliteTimeLayout),
	)
	_, err = s.db.Exec(
		`INSERT INTO mobile_auth_codes (code_hash, user_id, created_at, expires_at, used_at)
		 VALUES (?, ?, ?, ?, NULL)`,
		hashMobileAuthCode(code),
		strconv.FormatInt(userID, 10),
		now.Format(sqliteTimeLayout),
		now.Add(mobileAuthCodeTTL).Format(sqliteTimeLayout),
	)
	if err != nil {
		return "", err
	}
	return code, nil
}

// ConsumeMobileAuthCode atomically marks a code as used and returns its user
// ID. It rejects unknown, expired, and already-used codes; the single UPDATE
// ensures concurrent redeems can only succeed once.
func (s *MobileAuthStore) ConsumeMobileAuthCode(code string) (int64, error) {
	code = strings.TrimSpace(code)
	if code == "" || s == nil || s.db == nil {
		return 0, ErrInvalidMobileAuthCode
	}
	now := time.Now().UTC().Format(sqliteTimeLayout)
	hash := hashMobileAuthCode(code)
	res, err := s.db.Exec(
		`UPDATE mobile_auth_codes
		 SET used_at = ?
		 WHERE code_hash = ? AND used_at IS NULL AND expires_at > ?`,
		now, hash, now,
	)
	if err != nil {
		return 0, err
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	if affected != 1 {
		return 0, ErrInvalidMobileAuthCode
	}
	var userIDRaw string
	if err := s.db.QueryRow(
		`SELECT user_id FROM mobile_auth_codes WHERE code_hash = ?`, hash,
	).Scan(&userIDRaw); err != nil {
		return 0, ErrInvalidMobileAuthCode
	}
	userID, err := strconv.ParseInt(userIDRaw, 10, 64)
	if err != nil {
		return 0, ErrInvalidMobileAuthCode
	}
	return userID, nil
}
