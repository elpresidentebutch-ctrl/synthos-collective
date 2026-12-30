package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
)

// SessionStatus values for Stripe Checkout -> SYNTHOS Proof™ sealing.
const (
	SessionStatusPending  = "pending"
	SessionStatusSealed   = "sealed"
	SessionStatusRefunded = "refunded"
)

// SessionRecord tracks a Stripe Checkout Session and its seal/refund outcome.
type SessionRecord struct {
	SessionID     string       `json:"session_id"`
	Hash          string       `json:"hash"`
	Title         string       `json:"title,omitempty"`
	Description   string       `json:"description,omitempty"`
	FileName      string       `json:"file_name,omitempty"`
	Status        string       `json:"status"`
	TestMode      bool         `json:"test_mode,omitempty"`
	PaymentIntent string       `json:"payment_intent,omitempty"`
	Proof         *ProofRecord `json:"proof,omitempty"`
	RefundID      string       `json:"refund_id,omitempty"`
	Error         string       `json:"error,omitempty"`
	UpdatedAt     string       `json:"updated_at"`
}

// SessionStore persists Stripe Checkout session states atomically to disk.
type SessionStore struct {
	mu       sync.RWMutex
	path     string
	sessions map[string]SessionRecord
}

// NewSessionStore loads an existing sessions JSON file or initializes an empty store.
func NewSessionStore(path string) (*SessionStore, error) {
	s := &SessionStore{
		path:     path,
		sessions: make(map[string]SessionRecord),
	}
	if path == "" {
		return s, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return s, nil
		}
		return nil, err
	}
	if len(data) == 0 {
		return s, nil
	}
	if err := json.Unmarshal(data, &s.sessions); err != nil {
		return nil, err
	}
	if s.sessions == nil {
		s.sessions = make(map[string]SessionRecord)
	}
	return s, nil
}

// Get returns the SessionRecord for sessionID, if present.
func (s *SessionStore) Get(sessionID string) (SessionRecord, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	rec, ok := s.sessions[sessionID]
	return rec, ok
}

// CountTestSealed returns how many test-mode sessions have been sealed.
func (s *SessionStore) CountTestSealed() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	n := 0
	for _, rec := range s.sessions {
		if rec.TestMode && rec.Status == SessionStatusSealed {
			n++
		}
	}
	return n
}

// Put stores rec under rec.SessionID and persists atomically to disk.
func (s *SessionStore) Put(rec SessionRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sessions[rec.SessionID] = rec
	if s.path == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o750); err != nil {
		return err
	}
	data, err := json.MarshalIndent(s.sessions, "", "  ")
	if err != nil {
		return err
	}
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, s.path)
}
