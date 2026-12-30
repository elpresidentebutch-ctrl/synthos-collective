package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// VoucherStatus values for single-use free stamp codes.
const (
	VoucherStatusUnused  = "unused"
	VoucherStatusUsed    = "used"
	VoucherStatusRevoked = "revoked"
)

// Unambiguous uppercase alphabet (no 0/O, 1/I/L look-alikes).
const voucherAlphabet = "ABCDEFGHJKMNPQRSTUVWXYZ23456789"

const (
	defaultVoucherExpiryDays = 90
	voucherMaxWrongPerHour   = 5
)

var (
	errVoucherNotFound = errors.New("invalid free code")
	errVoucherUsed     = errors.New("this free code has already been used")
	errVoucherRevoked  = errors.New("this free code is no longer valid")
	errVoucherExpired  = errors.New("this free code has expired")
	errVoucherReserved = errors.New("this free code is currently being redeemed; please wait a moment")
)

// VoucherRecord stores only the SHA-256 hash and non-PII lifecycle metadata
// for a single-use SYNTHOS Proof™ free stamp code.
type VoucherRecord struct {
	CodeHash  string `json:"code_hash"`
	ShortID   string `json:"short_id,omitempty"`
	Batch     string `json:"batch"`
	Status    string `json:"status"`
	CreatedAt string `json:"created_at"`
	ExpiresAt string `json:"expires_at"`
	UsedAt    string `json:"used_at,omitempty"`
	TxID      string `json:"tx_id,omitempty"`
	RevokedAt string `json:"revoked_at,omitempty"`
}

// VoucherShortID returns the last 4 characters of a normalized voucher code
// prefixed with an ellipsis (e.g. "…XFJ7").
func VoucherShortID(raw string) string {
	norm := NormalizeVoucherCode(raw)
	if len(norm) <= 4 {
		return norm
	}
	return "…" + norm[len(norm)-4:]
}

// VoucherStore is a persistent, thread-safe store mapping SHA-256 hashes of
// free stamp codes to their VoucherRecord. Plaintext codes are never stored.
type VoucherStore struct {
	mu          sync.Mutex
	path        string
	records     map[string]VoucherRecord
	reserved    map[string]bool
	lastModTime time.Time
	lastSize    int64
}

// NewVoucherStore loads an existing JSON voucher store from path or initializes an empty one.
func NewVoucherStore(path string) (*VoucherStore, error) {
	s := &VoucherStore{
		path:     path,
		records:  make(map[string]VoucherRecord),
		reserved: make(map[string]bool),
	}
	if path == "" {
		return s, nil
	}
	if err := s.reloadLocked(true); err != nil {
		return nil, err
	}
	return s, nil
}

// reloadLocked reloads records from disk when force is true or when the file's
// modification time or size has changed since the last read/write.
// In-memory reservations in s.reserved are preserved across reloads.
func (s *VoucherStore) reloadLocked(force bool) error {
	if s.path == "" {
		return nil
	}
	info, err := os.Stat(s.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if !force && info.ModTime().Equal(s.lastModTime) && info.Size() == s.lastSize {
		return nil
	}
	data, err := os.ReadFile(s.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if len(data) == 0 {
		s.records = make(map[string]VoucherRecord)
		s.lastModTime = info.ModTime()
		s.lastSize = info.Size()
		return nil
	}
	var loaded map[string]VoucherRecord
	if err := json.Unmarshal(data, &loaded); err != nil {
		return err
	}
	if loaded == nil {
		loaded = make(map[string]VoucherRecord)
	}
	s.records = loaded
	s.lastModTime = info.ModTime()
	s.lastSize = info.Size()
	return nil
}

// NormalizeVoucherCode trims whitespace, uppercases, and returns a canonical
// SP-FREE-XXXX-XXXX code string (accepting with or without hyphens).
func NormalizeVoucherCode(raw string) string {
	s := strings.ToUpper(strings.TrimSpace(raw))
	s = strings.ReplaceAll(s, " ", "")
	return s
}

// HashVoucherCode computes the lowercase SHA-256 hex digest of a normalized code.
func HashVoucherCode(raw string) string {
	norm := NormalizeVoucherCode(raw)
	sum := sha256.Sum256([]byte(norm))
	return hex.EncodeToString(sum[:])
}

// GenerateVoucherCode creates a cryptographically random SP-FREE-XXXX-XXXX code
// with no look-alike characters.
func GenerateVoucherCode() (string, error) {
	max := big.NewInt(int64(len(voucherAlphabet)))
	buf := make([]byte, 8)
	for i := range buf {
		n, err := rand.Int(rand.Reader, max)
		if err != nil {
			return "", err
		}
		buf[i] = voucherAlphabet[n.Int64()]
	}
	return fmt.Sprintf("SP-FREE-%s-%s", string(buf[:4]), string(buf[4:])), nil
}

// CreateBatch generates count single-use codes, stores only their SHA-256 hashes,
// persists atomically (with backup + 0600 permissions), and returns the plain codes once.
func (s *VoucherStore) CreateBatch(batch string, count int, expiresAt time.Time, now time.Time) ([]string, error) {
	batch = strings.TrimSpace(batch)
	if batch == "" {
		return nil, errors.New("batch name is required")
	}
	if count < 1 || count > 10000 {
		return nil, errors.New("count must be between 1 and 10000")
	}
	if !expiresAt.After(now) {
		return nil, errors.New("expiration must be in the future")
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	_ = s.reloadLocked(false)

	plainCodes := make([]string, 0, count)
	created := now.UTC().Format(time.RFC3339)
	expires := expiresAt.UTC().Format(time.RFC3339)

	for len(plainCodes) < count {
		code, err := GenerateVoucherCode()
		if err != nil {
			return nil, err
		}
		h := HashVoucherCode(code)
		if _, exists := s.records[h]; exists {
			continue
		}
		s.records[h] = VoucherRecord{
			CodeHash:  h,
			ShortID:   VoucherShortID(code),
			Batch:     batch,
			Status:    VoucherStatusUnused,
			CreatedAt: created,
			ExpiresAt: expires,
		}
		plainCodes = append(plainCodes, code)
	}

	if err := s.saveLocked(); err != nil {
		return nil, err
	}
	return plainCodes, nil
}

// Reserve atomically validates and reserves a code in memory so two concurrent
// requests with the same code cannot both proceed. Caller must call MarkUsed or Release.
func (s *VoucherStore) Reserve(rawCode string, now time.Time) (string, VoucherRecord, error) {
	norm := NormalizeVoucherCode(rawCode)
	if norm == "" {
		return "", VoucherRecord{}, errVoucherNotFound
	}
	codeHash := HashVoucherCode(norm)

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.reloadLocked(false); err != nil {
		return "", VoucherRecord{}, fmt.Errorf("reload voucher store: %w", err)
	}

	rec, ok := s.records[codeHash]
	if !ok {
		return "", VoucherRecord{}, errVoucherNotFound
	}
	if rec.Status == VoucherStatusUsed {
		return "", VoucherRecord{}, errVoucherUsed
	}
	if rec.Status == VoucherStatusRevoked {
		return "", VoucherRecord{}, errVoucherRevoked
	}
	if exp, err := time.Parse(time.RFC3339, rec.ExpiresAt); err == nil && !now.UTC().Before(exp) {
		return "", VoucherRecord{}, errVoucherExpired
	}
	if s.reserved[codeHash] {
		return "", VoucherRecord{}, errVoucherReserved
	}
	s.reserved[codeHash] = true
	return codeHash, rec, nil
}

// Release clears an in-memory reservation after a failed seal or already-sealed hash
// so the code remains unused.
func (s *VoucherStore) Release(codeHash string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.reserved, codeHash)
}

// MarkUsed marks a reserved code as used with timestamp and tx_id, persists atomically
// with a backup, and releases the reservation.
func (s *VoucherStore) MarkUsed(codeHash string, txID string, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	defer delete(s.reserved, codeHash)
	_ = s.reloadLocked(false)

	rec, ok := s.records[codeHash]
	if !ok {
		return errVoucherNotFound
	}
	rec.Status = VoucherStatusUsed
	rec.UsedAt = now.UTC().Format(time.RFC3339)
	rec.TxID = txID
	s.records[codeHash] = rec
	return s.saveLocked()
}

// RevokeByHash revokes a single unused code by its SHA-256 hash.
func (s *VoucherStore) RevokeByHash(codeHash string, now time.Time) (bool, error) {
	h := strings.ToLower(strings.TrimSpace(codeHash))
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = s.reloadLocked(false)

	rec, ok := s.records[h]
	if !ok {
		return false, nil
	}
	if rec.Status != VoucherStatusUnused {
		return false, fmt.Errorf("code status is %s, cannot revoke", rec.Status)
	}
	rec.Status = VoucherStatusRevoked
	rec.RevokedAt = now.UTC().Format(time.RFC3339)
	s.records[h] = rec
	if err := s.saveLocked(); err != nil {
		return false, err
	}
	return true, nil
}

// RevokeBatch revokes all unused codes belonging to batch and returns how many were revoked.
func (s *VoucherStore) RevokeBatch(batch string, now time.Time) (int, error) {
	b := strings.TrimSpace(batch)
	if b == "" {
		return 0, errors.New("batch name is required")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = s.reloadLocked(false)

	revoked := 0
	ts := now.UTC().Format(time.RFC3339)
	for h, rec := range s.records {
		if rec.Batch == b && rec.Status == VoucherStatusUnused {
			rec.Status = VoucherStatusRevoked
			rec.RevokedAt = ts
			s.records[h] = rec
			revoked++
		}
	}
	if revoked == 0 {
		return 0, nil
	}
	if err := s.saveLocked(); err != nil {
		return 0, err
	}
	return revoked, nil
}

// List returns all records matching optional batch and status filters, sorted cleanly.
func (s *VoucherStore) List(batchFilter, statusFilter string) []VoucherRecord {
	b := strings.TrimSpace(batchFilter)
	st := strings.ToLower(strings.TrimSpace(statusFilter))

	s.mu.Lock()
	defer s.mu.Unlock()
	_ = s.reloadLocked(false)

	out := make([]VoucherRecord, 0, len(s.records))
	for _, rec := range s.records {
		if b != "" && rec.Batch != b {
			continue
		}
		if st != "" && strings.ToLower(rec.Status) != st {
			continue
		}
		out = append(out, rec)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Batch != out[j].Batch {
			return out[i].Batch < out[j].Batch
		}
		if out[i].CreatedAt != out[j].CreatedAt {
			return out[i].CreatedAt < out[j].CreatedAt
		}
		return out[i].CodeHash < out[j].CodeHash
	})
	return out
}

// saveLocked creates a 0600 backup copy of the existing file (if present) and writes
// the updated store atomically with 0600 permissions.
func (s *VoucherStore) saveLocked() error {
	if s.path == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o750); err != nil {
		return err
	}
	if existing, err := os.ReadFile(s.path); err == nil && len(existing) > 0 {
		bak := s.path + ".bak"
		if err := os.WriteFile(bak, existing, 0o600); err != nil {
			return fmt.Errorf("backup voucher store: %w", err)
		}
	}
	data, err := json.MarshalIndent(s.records, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, s.path); err != nil {
		return err
	}
	if info, err := os.Stat(s.path); err == nil {
		s.lastModTime = info.ModTime()
		s.lastSize = info.Size()
	}
	return nil
}

// failedAttemptLimiter limits repeated wrong-code attempts per IP in a rolling window.
type failedAttemptLimiter struct {
	mu       sync.Mutex
	maxCount int
	window   time.Duration
	attempts map[string][]time.Time
}

func newFailedAttemptLimiter(maxCount int, window time.Duration) *failedAttemptLimiter {
	if maxCount <= 0 {
		maxCount = voucherMaxWrongPerHour
	}
	if window <= 0 {
		window = time.Hour
	}
	return &failedAttemptLimiter{
		maxCount: maxCount,
		window:   window,
		attempts: make(map[string][]time.Time),
	}
}

func (l *failedAttemptLimiter) isBlocked(ip string, now time.Time) bool {
	if l == nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	kept := l.pruneLocked(ip, now)
	return len(kept) >= l.maxCount
}

func (l *failedAttemptLimiter) recordFailure(ip string, now time.Time) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	kept := l.pruneLocked(ip, now)
	l.attempts[ip] = append(kept, now)
}

func (l *failedAttemptLimiter) pruneLocked(ip string, now time.Time) []time.Time {
	cutoff := now.Add(-l.window)
	prev := l.attempts[ip]
	if len(prev) == 0 {
		return nil
	}
	kept := prev[:0]
	for _, t := range prev {
		if t.After(cutoff) {
			kept = append(kept, t)
		}
	}
	if len(kept) == 0 {
		delete(l.attempts, ip)
		return nil
	}
	l.attempts[ip] = kept
	return kept
}
