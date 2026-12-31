package main

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"
)

// pruneInactivePeers used to call persist while still holding s.mu's write
// lock. persist takes s.mu.RLock to snapshot the state, and RWMutex is not
// reentrant, so the first prune that removed a peer froze the registry.
func TestPruneInactivePeersPersistsWithoutDeadlock(t *testing.T) {
	s := newEmptyRegistry()
	s.stateFile = filepath.Join(t.TempDir(), "registry-state.json")
	old := time.Now().Add(-2 * time.Hour).UnixMilli()
	s.state.Peers["stale-node"] = peer{Name: "stale-node", LastSeen: old, RegisteredAt: old}

	done := make(chan int, 1)
	go func() { done <- s.pruneInactivePeers(time.Minute) }()

	select {
	case pruned := <-done:
		if pruned != 1 {
			t.Fatalf("pruned %d peers, want 1", pruned)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("pruneInactivePeers deadlocked while persisting")
	}

	// The registry must still be usable afterwards.
	locked := make(chan struct{})
	go func() { s.mu.Lock(); s.mu.Unlock(); close(locked) }()
	select {
	case <-locked:
	case <-time.After(5 * time.Second):
		t.Fatal("registry lock still held after pruning")
	}
}

func TestHandlePrunePeers_RequiresPostAndAuth(t *testing.T) {
	s := newEmptyRegistry()
	s.secret = "super-secret-admin-token"
	s.stateFile = filepath.Join(t.TempDir(), "registry-state.json")

	// 1. GET is rejected with 405 Method Not Allowed
	{
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/peers/prune", nil)
		req.Header.Set("X-Registry-Secret", "super-secret-admin-token")
		s.handlePrunePeers(rec, req)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("GET code = %d, want 405 Method Not Allowed", rec.Code)
		}
	}

	// 2. POST without secret is rejected with 401 Unauthorized
	{
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/peers/prune", nil)
		s.handlePrunePeers(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("POST without secret code = %d, want 401 Unauthorized", rec.Code)
		}
	}

	// 3. POST with wrong secret is rejected with 401 Unauthorized
	{
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/peers/prune", nil)
		req.Header.Set("X-Registry-Secret", "wrong-secret")
		s.handlePrunePeers(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("POST with wrong secret code = %d, want 401 Unauthorized", rec.Code)
		}
	}

	// 4. POST with correct secret is accepted with 200 OK
	{
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/peers/prune", nil)
		req.Header.Set("X-Registry-Secret", "super-secret-admin-token")
		s.handlePrunePeers(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("POST with correct secret code = %d, want 200 OK", rec.Code)
		}
	}
}

func TestPruneInactivePeers_LowHeartbeatRetention(t *testing.T) {
	s := newEmptyRegistry()
	s.stateFile = filepath.Join(t.TempDir(), "registry-state.json")
	now := time.Now()

	// 1. Offline 25h with only 1 signed heartbeat -> PRUNED.
	s.state.Peers["one-shot"] = peer{
		Name:             "one-shot",
		LastSeen:         now.Add(-25 * time.Hour).UnixMilli(),
		LastHeartbeatAt:  now.Add(-25 * time.Hour).UnixMilli(),
		LastNonce:        "n1",
		ValidHeartbeats:  1,
		VerifiedUptimeMS: 0,
	}
	// 2. Offline 25h with 20 signed heartbeats -> PRUNED.
	s.state.Peers["short-test"] = peer{
		Name:             "short-test",
		LastSeen:         now.Add(-25 * time.Hour).UnixMilli(),
		LastHeartbeatAt:  now.Add(-25 * time.Hour).UnixMilli(),
		LastNonce:        "n2",
		ValidHeartbeats:  lowHeartbeatPruneThreshold,
		VerifiedUptimeMS: 5 * 60 * 1000,
	}
	// 3. Offline 2h with 1 signed heartbeat -> KEPT (within 24h restart grace).
	s.state.Peers["recent-new-node"] = peer{
		Name:             "recent-new-node",
		LastSeen:         now.Add(-2 * time.Hour).UnixMilli(),
		LastHeartbeatAt:  now.Add(-2 * time.Hour).UnixMilli(),
		LastNonce:        "n3",
		ValidHeartbeats:  1,
		VerifiedUptimeMS: 0,
	}
	// 4. Offline 5 days with >20 signed heartbeats -> KEPT (30-day protection).
	s.state.Peers["established-node"] = peer{
		Name:             "established-node",
		LastSeen:         now.Add(-5 * 24 * time.Hour).UnixMilli(),
		LastHeartbeatAt:  now.Add(-5 * 24 * time.Hour).UnixMilli(),
		LastNonce:        "n4",
		ValidHeartbeats:  100,
		VerifiedUptimeMS: 30 * 60 * 1000,
	}
	// 5. Offline 31 days with >20 signed heartbeats -> PRUNED.
	s.state.Peers["ancient-node"] = peer{
		Name:             "ancient-node",
		LastSeen:         now.Add(-31 * 24 * time.Hour).UnixMilli(),
		LastHeartbeatAt:  now.Add(-31 * 24 * time.Hour).UnixMilli(),
		LastNonce:        "n5",
		ValidHeartbeats:  500,
		VerifiedUptimeMS: 2 * 60 * 60 * 1000,
	}

	pruned := s.pruneInactivePeers(staleAfter)
	if pruned != 3 {
		t.Fatalf("pruned %d peers, want 3", pruned)
	}
	for _, wantKept := range []string{"recent-new-node", "established-node"} {
		if _, ok := s.state.Peers[wantKept]; !ok {
			t.Errorf("expected %q to be kept, but it was pruned", wantKept)
		}
	}
	for _, wantGone := range []string{"one-shot", "short-test", "ancient-node"} {
		if _, ok := s.state.Peers[wantGone]; ok {
			t.Errorf("expected %q to be pruned, but it is still present", wantGone)
		}
		if _, ok := s.state.ArchivedPeers[wantGone]; !ok {
			t.Errorf("expected %q to be preserved in ArchivedPeers", wantGone)
		}
	}
}

func TestPruneInactivePeers_ArchivePreservesHistoryOnReturn(t *testing.T) {
	s := newEmptyRegistry()
	s.stateFile = filepath.Join(t.TempDir(), "registry-state.json")
	old := time.Now().Add(-31 * 24 * time.Hour).UnixMilli()
	pubHex := "0102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f20"
	s.state.Peers["returning-node"] = peer{
		Name:                 "returning-node",
		PublicKey:            pubHex,
		Role:                 "validator_candidate",
		LastSeen:             old,
		RegisteredAt:         old,
		FirstHeartbeatAt:     old,
		LastHeartbeatAt:      old,
		LastNonce:            "1000-00000001",
		ValidHeartbeats:      5000,
		VerifiedUptimeMS:     int64((32 * 24 * time.Hour) / time.Millisecond),
		PayoutAddress:        "0x1111111111111111111111111111111111111111",
		LastRewardPaidEpoch:  "2026-11",
		LastRewardPaidAt:     old,
		TotalRewardsPaidSYN:  10000,
		LastRewardTxHash:     "0xabc123",
		RewardUptimeAtPaidMS: int64((30 * 24 * time.Hour) / time.Millisecond),
	}

	if pruned := s.pruneInactivePeers(ghostPruneAfter); pruned != 1 {
		t.Fatalf("pruned %d peers, want 1", pruned)
	}
	if _, ok := s.state.Peers["returning-node"]; ok {
		t.Fatal("expected returning-node removed from live Peers")
	}
	if _, ok := s.state.ArchivedPeers["returning-node"]; !ok {
		t.Fatal("expected returning-node preserved in ArchivedPeers")
	}

	// Re-register with the same ID and public key: all history must come back.
	postJSON(t, s.handleAPINodeRegister, "/api/nodes/register", map[string]any{
		"publicId":   "returning-node",
		"public_key": pubHex,
		"role":       "validator_candidate",
	}, http.StatusOK)
	restored, ok := s.state.Peers["returning-node"]
	if !ok {
		t.Fatal("expected returning-node restored to live Peers")
	}
	if _, stillArchived := s.state.ArchivedPeers["returning-node"]; stillArchived {
		t.Fatal("expected returning-node removed from ArchivedPeers after restore")
	}
	if restored.VerifiedUptimeMS != int64((32*24*time.Hour)/time.Millisecond) {
		t.Errorf("VerifiedUptimeMS = %d, want 32d", restored.VerifiedUptimeMS)
	}
	if restored.PayoutAddress != "0x1111111111111111111111111111111111111111" {
		t.Errorf("PayoutAddress = %q, lost on restore", restored.PayoutAddress)
	}
	if restored.ValidHeartbeats != 5000 {
		t.Errorf("ValidHeartbeats = %d, want 5000", restored.ValidHeartbeats)
	}
	if restored.TotalRewardsPaidSYN != 10000 || restored.LastRewardPaidEpoch != "2026-11" || restored.LastRewardTxHash != "0xabc123" {
		t.Errorf("reward history lost on restore: paid=%d epoch=%q tx=%q", restored.TotalRewardsPaidSYN, restored.LastRewardPaidEpoch, restored.LastRewardTxHash)
	}
}

func TestPruneInactivePeers_GhostCutoffOneHour(t *testing.T) {
	s := newEmptyRegistry()
	s.stateFile = filepath.Join(t.TempDir(), "registry-state.json")
	now := time.Now()
	s.state.Peers["ghost-30m"] = peer{
		Name:         "ghost-30m",
		RegisteredAt: now.Add(-30 * time.Minute).UnixMilli(),
		LastSeen:     0,
	}
	s.state.Peers["ghost-65m"] = peer{
		Name:         "ghost-65m",
		RegisteredAt: now.Add(-65 * time.Minute).UnixMilli(),
		LastSeen:     0,
	}
	if pruned := s.pruneInactivePeers(ghostPruneAfter); pruned != 1 {
		t.Fatalf("pruned %d peers, want 1", pruned)
	}
	if _, ok := s.state.Peers["ghost-30m"]; !ok {
		t.Error("expected ghost-30m (< 1h) to be kept")
	}
	if _, ok := s.state.Peers["ghost-65m"]; ok {
		t.Error("expected ghost-65m (> 1h) to be pruned")
	}
	if _, ok := s.state.ArchivedPeers["ghost-65m"]; !ok {
		t.Error("expected ghost-65m to be archived")
	}
}
