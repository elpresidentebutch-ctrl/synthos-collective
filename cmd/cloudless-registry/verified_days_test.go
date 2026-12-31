package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"
)

func TestVerifiedDaysRoundsDownToOneDecimal(t *testing.T) {
	day := 24 * time.Hour
	for _, tc := range []struct {
		uptime time.Duration
		want   float64
	}{
		{0, 0},
		{-time.Hour, 0},
		{36*time.Hour + 39*time.Minute, 1.5}, // the dashboard showed 1.5276041782407408
		{day, 1},
		{time.Duration(29.96 * float64(day)), 29.9}, // never shows 30.0 early
		{30 * day, 30},
	} {
		if got := verifiedDays(tc.uptime); got != tc.want {
			t.Errorf("verifiedDays(%v) = %v, want %v", tc.uptime, got, tc.want)
		}
	}
}

func TestCurrentConsecutiveUptime(t *testing.T) {
	now := time.Now()
	fresh := peer{
		LastHeartbeatAt:     now.Add(-30 * time.Second).UnixMilli(),
		ConsecutiveUptimeMS: int64((36*time.Hour + 39*time.Minute) / time.Millisecond),
	}
	if got := currentConsecutiveUptime(fresh, now); got != 36*time.Hour+39*time.Minute {
		t.Fatalf("fresh streak = %v, want 36h39m", got)
	}

	gapped := peer{
		LastHeartbeatAt:     now.Add(-streakGraceAfter - time.Second).UnixMilli(),
		ConsecutiveUptimeMS: int64((36 * time.Hour) / time.Millisecond),
	}
	if got := currentConsecutiveUptime(gapped, now); got != 0 {
		t.Fatalf("gapped streak = %v, want 0", got)
	}

	never := peer{ConsecutiveUptimeMS: 10_000}
	if got := currentConsecutiveUptime(never, now); got != 0 {
		t.Fatalf("never-heartbeat streak = %v, want 0", got)
	}
}

func TestWritePeerList_EmitsStreakFields(t *testing.T) {
	s := newEmptyRegistry()
	now := time.Now()
	s.state.Peers["active-node"] = peer{
		Name:                "active-node",
		LastSeen:            now.Add(-15 * time.Second).UnixMilli(),
		LastHeartbeatAt:     now.Add(-15 * time.Second).UnixMilli(),
		ConsecutiveUptimeMS: int64((24 * time.Hour) / time.Millisecond),
	}
	s.state.Peers["stale-node"] = peer{
		Name:                "stale-node",
		LastSeen:            now.Add(-16 * time.Minute).UnixMilli(),
		LastHeartbeatAt:     now.Add(-16 * time.Minute).UnixMilli(),
		ConsecutiveUptimeMS: int64((48 * time.Hour) / time.Millisecond),
	}

	rec := httptest.NewRecorder()
	s.writePeerList(rec, false)

	var body struct {
		Peers []map[string]any `json:"peers"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	byName := map[string]map[string]any{}
	for _, p := range body.Peers {
		byName[p["name"].(string)] = p
	}
	if got := byName["active-node"]["consecutive_uptime_s"]; got != float64(86400) {
		t.Errorf("active consecutive_uptime_s = %v, want 86400", got)
	}
	if got := byName["active-node"]["uptime_streak_days"]; got != float64(1) {
		t.Errorf("active uptime_streak_days = %v, want 1", got)
	}
	// Fields must be present (even as 0) so the frontend doesn't fall back to localStorage.
	if v, ok := byName["stale-node"]["consecutive_uptime_s"]; !ok || v != float64(0) {
		t.Errorf("stale consecutive_uptime_s = %v (present=%v), want 0 (present=true)", v, ok)
	}
	if v, ok := byName["stale-node"]["uptime_streak_days"]; !ok || v != float64(0) {
		t.Errorf("stale uptime_streak_days = %v (present=%v), want 0 (present=true)", v, ok)
	}
}

func TestCurrentConsecutiveUptime_GracePeriodAndRestartPersistence(t *testing.T) {
	now := time.Now()
	tenMinGap := peer{
		LastHeartbeatAt:     now.Add(-10 * time.Minute).UnixMilli(),
		ConsecutiveUptimeMS: int64((24 * time.Hour) / time.Millisecond),
	}
	if got := currentConsecutiveUptime(tenMinGap, now); got != 24*time.Hour {
		t.Fatalf("10m gap streak = %v, want 24h (within 15m grace)", got)
	}

	sixteenMinGap := peer{
		LastHeartbeatAt:     now.Add(-16 * time.Minute).UnixMilli(),
		ConsecutiveUptimeMS: int64((24 * time.Hour) / time.Millisecond),
	}
	if got := currentConsecutiveUptime(sixteenMinGap, now); got != 0 {
		t.Fatalf("16m gap streak = %v, want 0 (exceeded 15m grace)", got)
	}

	// Simulate registry restart: persist state to disk and load into a new server.
	stateFile := filepath.Join(t.TempDir(), "registry-state.json")
	s1 := newEmptyRegistry()
	s1.stateFile = stateFile
	s1.state.Peers["steady-node"] = peer{
		Name:                "steady-node",
		LastSeen:            now.Add(-30 * time.Second).UnixMilli(),
		LastHeartbeatAt:     now.Add(-30 * time.Second).UnixMilli(),
		ConsecutiveUptimeMS: int64((48 * time.Hour) / time.Millisecond),
	}
	if err := s1.persist(); err != nil {
		t.Fatalf("persist: %v", err)
	}

	s2 := newEmptyRegistry()
	s2.stateFile = stateFile
	if err := s2.load(); err != nil {
		t.Fatalf("load: %v", err)
	}
	reloaded := s2.state.Peers["steady-node"]
	if got := currentConsecutiveUptime(reloaded, now); got != 48*time.Hour {
		t.Fatalf("after restart streak = %v, want 48h", got)
	}
}

func TestLimitRequest_UsesForwardedClientIP(t *testing.T) {
	rl := newRegistryRateLimiter()
	h := limitRequest(rl, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	// Exhaust client A's burst behind local reverse proxy 127.0.0.1.
	for i := 0; i < registryRateBurst; i++ {
		req := httptest.NewRequest(http.MethodGet, "/api/nodes", nil)
		req.RemoteAddr = "127.0.0.1:54321"
		req.Header.Set("X-Forwarded-For", "198.51.100.10")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("client A req %d code = %d, want 200", i, rec.Code)
		}
	}

	// Client A should now be limited.
	reqA := httptest.NewRequest(http.MethodGet, "/api/nodes", nil)
	reqA.RemoteAddr = "127.0.0.1:54321"
	reqA.Header.Set("X-Forwarded-For", "198.51.100.10")
	recA := httptest.NewRecorder()
	h.ServeHTTP(recA, reqA)
	if recA.Code != http.StatusTooManyRequests {
		t.Fatalf("client A over burst code = %d, want 429", recA.Code)
	}

	// Client B behind the exact same proxy IP must NOT be blocked.
	reqB := httptest.NewRequest(http.MethodGet, "/api/nodes", nil)
	reqB.RemoteAddr = "127.0.0.1:54322"
	reqB.Header.Set("X-Forwarded-For", "203.0.113.25")
	recB := httptest.NewRecorder()
	h.ServeHTTP(recB, reqB)
	if recB.Code != http.StatusOK {
		t.Fatalf("client B code = %d, want 200", recB.Code)
	}
}

func TestLimitRequest_IgnoresForwardedHeadersFromNonLoopback(t *testing.T) {
	rl := newRegistryRateLimiter()
	h := limitRequest(rl, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	// Direct non-loopback client spoofing a different X-Forwarded-For on every request.
	for i := 0; i < registryRateBurst; i++ {
		req := httptest.NewRequest(http.MethodGet, "/api/nodes", nil)
		req.RemoteAddr = "198.51.100.77:54321"
		req.Header.Set("X-Forwarded-For", "203.0.113."+string(rune('1'+(i%9))))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("direct client req %d code = %d, want 200", i, rec.Code)
		}
	}

	// Next request with yet another spoofed header must still be blocked by RemoteAddr.
	reqSpoof := httptest.NewRequest(http.MethodGet, "/api/nodes", nil)
	reqSpoof.RemoteAddr = "198.51.100.77:54322"
	reqSpoof.Header.Set("X-Forwarded-For", "192.0.2.99")
	reqSpoof.Header.Set("CF-Connecting-IP", "192.0.2.100")
	recSpoof := httptest.NewRecorder()
	h.ServeHTTP(recSpoof, reqSpoof)
	if recSpoof.Code != http.StatusTooManyRequests {
		t.Fatalf("spoofed direct client code = %d, want 429", recSpoof.Code)
	}
}
