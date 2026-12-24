package auth

import (
	"context"
	"database/sql"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

func newDeviceTestStore(t *testing.T) (*DeviceStore, *sql.DB) {
	t.Helper()
	db, err := sql.Open("sqlite3", "file:"+t.TempDir()+"/device.db?_fk=1")
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	store := NewDeviceStore(db)
	if store == nil {
		t.Fatal("nil store")
	}
	return store, db
}

func TestNormalizeAndValidateUserCode(t *testing.T) {
	cases := map[string]string{
		"k7m4qx":    "K7M4QX",
		" K7M-4QX ": "K7M4QX",
		"k7m_4qx":   "K7M4QX",
		"k7m 4 qx":  "K7M4QX",
	}
	for in, want := range cases {
		if got := NormalizeUserCode(in); got != want {
			t.Errorf("NormalizeUserCode(%q) = %q, want %q", in, got, want)
		}
		if !ValidUserCode(want) {
			t.Errorf("ValidUserCode(%q) = false", want)
		}
	}
	for _, bad := range []string{"", "ABCDE", "ABCDEFG", "ABC123", "K7M4QI", "K7M4QO", "K7M4Q0", "K7M4Q1", "K7M4Q!", "k7m4q"} {
		norm := NormalizeUserCode(bad)
		if ValidUserCode(norm) {
			t.Errorf("ValidUserCode(%q) accepted (normalized %q)", bad, norm)
		}
	}
}

func TestDeviceAlphabetExcludesAmbiguousCharacters(t *testing.T) {
	if len(DeviceUserCodeAlphabet) != 32 {
		t.Fatalf("alphabet length = %d, want 32", len(DeviceUserCodeAlphabet))
	}
	if got := DeviceUserCodeLength; got != 6 {
		t.Fatalf("code length = %d, want 6", got)
	}
	for _, ch := range []string{"I", "O", "0", "1"} {
		if strings.Contains(DeviceUserCodeAlphabet, ch) {
			t.Errorf("alphabet must not contain %q", ch)
		}
	}
	if FormatUserCode("K7M4QX") != "K7M-4QX" {
		t.Errorf("FormatUserCode = %q", FormatUserCode("K7M4QX"))
	}
}

func TestDeviceStartStoresOnlyHashes(t *testing.T) {
	store, db := newDeviceTestStore(t)
	start, err := store.Start(context.Background(), "203.0.113.9", "Pixel 9", "https://gitlens.example.com/")
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	if len(start.UserCode) != 6 || !ValidUserCode(start.UserCode) {
		t.Fatalf("bad user code %q", start.UserCode)
	}
	if len(start.DeviceCode) != 43 {
		t.Fatalf("device code length = %d, want 43", len(start.DeviceCode))
	}
	if start.ExpiresIn != 600 || start.Interval != 2 {
		t.Fatalf("expires_in=%d interval=%d", start.ExpiresIn, start.Interval)
	}
	if start.VerificationURI != "https://gitlens.example.com/auth/device" {
		t.Fatalf("verification uri = %q", start.VerificationURI)
	}
	if !strings.HasSuffix(start.VerificationURIComplete, "/auth/device?code="+start.UserCode) {
		t.Fatalf("complete uri = %q", start.VerificationURIComplete)
	}
	var deviceHash, userHash, deviceName, ip string
	var createdAt, expiresAt int64
	if err := db.QueryRow(`SELECT device_code_hash, user_code_hash, device_name, ip, created_at, expires_at FROM device_authorizations`).
		Scan(&deviceHash, &userHash, &deviceName, &ip, &createdAt, &expiresAt); err != nil {
		t.Fatal(err)
	}
	if deviceHash == start.DeviceCode || userHash == start.UserCode {
		t.Fatal("raw codes must not be stored")
	}
	if deviceHash != hashDeviceSecret(start.DeviceCode) || userHash != hashDeviceSecret(start.UserCode) {
		t.Fatal("stored hashes do not match SHA-256 of codes")
	}
	if deviceName != "Pixel 9" || ip != "203.0.113.9" {
		t.Fatalf("metadata = %q %q", deviceName, ip)
	}
	if expiresAt-createdAt != 600 {
		t.Fatalf("ttl = %d", expiresAt-createdAt)
	}
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM device_authorizations WHERE device_code_hash=? OR user_code_hash=?`, start.DeviceCode, start.UserCode).Scan(&count); err != nil || count != 0 {
		t.Fatalf("raw codes found in database (count=%d err=%v)", count, err)
	}
}

func TestDeviceLifecycleApprovePollConsumeSingleUse(t *testing.T) {
	store, _ := newDeviceTestStore(t)
	ctx := context.Background()
	start, err := store.Start(ctx, "198.51.100.7", "Living room TV", "https://gitlens.example.com")
	if err != nil {
		t.Fatal(err)
	}

	res, err := store.Poll(ctx, start.DeviceCode)
	if err != nil || res.Status != DeviceStatusPending {
		t.Fatalf("first poll = %v err %v", res.Status, err)
	}
	res, err = store.Poll(ctx, start.DeviceCode)
	if err != nil || res.Status != DeviceStatusSlowDown {
		t.Fatalf("immediate second poll = %v err %v", res.Status, err)
	}
	store.now = func() time.Time { return time.Now().Add(3 * time.Second) }
	res, err = store.Poll(ctx, start.DeviceCode)
	if err != nil || res.Status != DeviceStatusPending {
		t.Fatalf("after interval poll = %v err %v", res.Status, err)
	}

	// Approval accepts grouped/lowercase input and normalizes it.
	if err := store.Approve(ctx, 42, strings.ToLower(FormatUserCode(start.UserCode))); err != nil {
		t.Fatalf("approve: %v", err)
	}
	lookup, err := store.LookupByUserCode(ctx, FormatUserCode(start.UserCode))
	if err != nil || lookup.State != "approved" || lookup.DeviceName != "Living room TV" || lookup.ApprovedBy != 42 {
		t.Fatalf("lookup = %+v err %v", lookup, err)
	}
	res, err = store.Poll(ctx, start.DeviceCode)
	if err != nil || res.Status != DeviceStatusApproved || res.UserID != 42 {
		t.Fatalf("approved poll = %+v err %v", res, err)
	}
	consumed, err := store.ConsumeApproved(ctx, start.DeviceCode)
	if err != nil || consumed.Status != DeviceStatusApproved || consumed.UserID != 42 {
		t.Fatalf("consume = %+v err %v", consumed, err)
	}
	// Second consume and any later poll are invalid_grant.
	consumed, err = store.ConsumeApproved(ctx, start.DeviceCode)
	if err != nil || consumed.Status != DeviceStatusInvalid {
		t.Fatalf("second consume = %+v err %v", consumed, err)
	}
	res, err = store.Poll(ctx, start.DeviceCode)
	if err != nil || res.Status != DeviceStatusInvalid {
		t.Fatalf("poll after consume = %+v err %v", res, err)
	}
	if err := store.Approve(ctx, 42, start.UserCode); err == nil {
		t.Fatal("approving consumed request should fail")
	}
}

func TestDeviceApproveIdempotentAndOtherUserRejected(t *testing.T) {
	store, _ := newDeviceTestStore(t)
	ctx := context.Background()
	start, _ := store.Start(ctx, "1.2.3.4", "Laptop", "https://g.example")
	if err := store.Approve(ctx, 7, start.UserCode); err != nil {
		t.Fatal(err)
	}
	if err := store.Approve(ctx, 7, start.UserCode); err != nil {
		t.Fatalf("same user re-approve should be idempotent: %v", err)
	}
	if err := store.Approve(ctx, 8, start.UserCode); err == nil {
		t.Fatal("different user must not take over an approved request")
	}
	lookup, _ := store.LookupByUserCode(ctx, start.UserCode)
	if lookup.ApprovedBy != 7 {
		t.Fatalf("owner changed: %d", lookup.ApprovedBy)
	}
}

func TestDeviceDenyLifecycle(t *testing.T) {
	store, _ := newDeviceTestStore(t)
	ctx := context.Background()
	start, _ := store.Start(ctx, "1.2.3.4", "TV", "https://g.example")
	if err := store.Deny(ctx, FormatUserCode(start.UserCode)); err != nil {
		t.Fatalf("deny: %v", err)
	}
	if err := store.Deny(ctx, start.UserCode); err != nil {
		t.Fatalf("idempotent deny: %v", err)
	}
	res, err := store.Poll(ctx, start.DeviceCode)
	if err != nil || res.Status != DeviceStatusAccessDenied {
		t.Fatalf("poll denied = %+v err %v", res, err)
	}
	if err := store.Approve(ctx, 5, start.UserCode); err == nil {
		t.Fatal("denied request must not be approvable")
	}
	if err := store.Deny(ctx, "ABCDEF"); err == nil {
		t.Fatal("denying unknown code should fail")
	}
}

func TestDeviceExpiry(t *testing.T) {
	store, _ := newDeviceTestStore(t)
	ctx := context.Background()
	start, _ := store.Start(ctx, "1.2.3.4", "TV", "https://g.example")
	store.now = func() time.Time { return time.Now().Add(DeviceCodeTTL + time.Second) }

	if err := store.Approve(ctx, 1, start.UserCode); err == nil {
		t.Fatal("approve after expiry should fail")
	}
	if err := store.Deny(ctx, start.UserCode); err == nil {
		t.Fatal("deny after expiry should fail")
	}
	res, err := store.Poll(ctx, start.DeviceCode)
	if err != nil || res.Status != DeviceStatusExpired {
		t.Fatalf("expired poll = %+v err %v", res, err)
	}
	lookup, err := store.LookupByUserCode(ctx, start.UserCode)
	if err != nil || lookup.State != "expired" {
		t.Fatalf("lookup = %+v err %v", lookup, err)
	}
}

func TestDevicePollUnknownAndBadCodes(t *testing.T) {
	store, _ := newDeviceTestStore(t)
	ctx := context.Background()
	res, err := store.Poll(ctx, "not-a-real-code")
	if err != nil || res.Status != DeviceStatusInvalid {
		t.Fatalf("unknown poll = %+v err %v", res, err)
	}
	res, _ = store.Poll(ctx, "")
	if res.Status != DeviceStatusInvalid {
		t.Fatal("empty poll should be invalid")
	}
	if _, err := store.LookupByUserCode(ctx, "XX"); err != ErrDeviceCodeInvalid {
		t.Fatalf("bad lookup err = %v", err)
	}
	if _, err := store.LookupByUserCode(ctx, "ZZZZZZ"); err != ErrDeviceNotFound {
		t.Fatalf("unknown lookup err = %v", err)
	}
	if err := store.Approve(ctx, 1, "ABC12"); err != ErrDeviceCodeInvalid {
		t.Fatalf("bad approve err = %v", err)
	}
}

func TestDeviceConsumeApprovedConcurrentSingleUse(t *testing.T) {
	store, _ := newDeviceTestStore(t)
	ctx := context.Background()
	start, _ := store.Start(ctx, "1.2.3.4", "TV", "https://g.example")
	if err := store.Approve(ctx, 9, start.UserCode); err != nil {
		t.Fatal(err)
	}
	var winners atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := store.ConsumeApproved(ctx, start.DeviceCode)
			if err == nil && res.Status == DeviceStatusApproved && res.UserID == 9 {
				winners.Add(1)
			}
		}()
	}
	wg.Wait()
	if winners.Load() != 1 {
		t.Fatalf("winners = %d, want 1", winners.Load())
	}
}

func TestDeviceCleanupPrunesOldRows(t *testing.T) {
	store, db := newDeviceTestStore(t)
	ctx := context.Background()
	now := time.Unix(1_800_000_000, 0).UTC()
	store.now = func() time.Time { return now }
	old := now.Add(-25 * time.Hour).Unix()
	for _, row := range []struct {
		dev, user string
		expires   int64
	}{
		{"old-expired", "u1", old},
		{"old-consumed", "u2", now.Add(time.Hour).Unix()},
	} {
		if _, err := db.Exec(`INSERT INTO device_authorizations
			(device_code_hash, user_code_hash, device_name, ip, created_at, expires_at, consumed_at)
			VALUES (?, ?, '', '', ?, ?, ?)`,
			hashDeviceSecret(row.dev), hashDeviceSecret(row.user), old, row.expires,
			map[bool]any{true: old, false: nil}[row.dev == "old-consumed"]); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.Start(ctx, "1.2.3.4", "Fresh", "https://g.example"); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM device_authorizations`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("rows after cleanup = %d, want 1", count)
	}
}
