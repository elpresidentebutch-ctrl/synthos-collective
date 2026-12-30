package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"synthos-collective/internal/chain"
)

type controllableChainClient struct {
	*mockChainClient
	failSubmit atomic.Bool
	submitHook func()
}

func (c *controllableChainClient) SubmitTx(ctx context.Context, tx chain.Tx) (string, error) {
	if c.submitHook != nil {
		c.submitHook()
	}
	if c.failSubmit.Load() {
		return "", errors.New("simulated node outage")
	}
	return c.mockChainClient.SubmitTx(ctx, tx)
}

func newVoucherTestServer(t *testing.T) (*Server, *controllableChainClient, *VoucherStore, *time.Time) {
	t.Helper()
	priv, addr := newTestKey(t)
	mc := &controllableChainClient{mockChainClient: newMockChain()}
	dir := t.TempDir()
	idx, err := NewProofIndex(filepath.Join(dir, "proofs.json"))
	if err != nil {
		t.Fatal(err)
	}
	vs, err := NewVoucherStore(filepath.Join(dir, "vouchers.json"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	srv := &Server{
		Client:             mc,
		Sealer:             NewSealer(priv, mc),
		SealerAddr:         addr,
		Index:              idx,
		Vouchers:           vs,
		VoucherFailLimiter: newFailedAttemptLimiter(voucherMaxWrongPerHour, time.Hour),
		Now:                func() time.Time { return now },
	}
	return srv, mc, vs, &now
}

func postVoucherSeal(h http.Handler, ip string, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/voucher-seal", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = ip + ":54321"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestVoucherCodeFormatAndHashOnlyStorage(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, "vouchers.json")
	vs, err := NewVoucherStore(storePath)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	codes, err := vs.CreateBatch("linkedin-jan-2027", 25, now.Add(90*24*time.Hour), now)
	if err != nil {
		t.Fatal(err)
	}
	if len(codes) != 25 {
		t.Fatalf("expected 25 codes, got %d", len(codes))
	}
	rawJSON, err := os.ReadFile(storePath)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range codes {
		if !strings.HasPrefix(c, "SP-FREE-") || len(c) != len("SP-FREE-XXXX-XXXX") {
			t.Fatalf("unexpected code format: %q", c)
		}
		if strings.ContainsAny(c[8:], "0O1IL") {
			t.Fatalf("code contains look-alike character: %q", c)
		}
		if strings.Contains(string(rawJSON), c) {
			t.Fatalf("plaintext code %q leaked into store file", c)
		}
	}
}

func TestVoucherValidAndReusedAndOffChainMetadata(t *testing.T) {
	srv, mc, vs, now := newVoucherTestServer(t)
	h := srv.Handler()

	codes, err := vs.CreateBatch("test", 1, now.Add(90*24*time.Hour), *now)
	if err != nil {
		t.Fatal(err)
	}
	code := codes[0]
	docHash := shaHex("free-stamp-doc-1")

	body := fmt.Sprintf(`{"hash":%q,"code":%q,"title":"My Free Proof","description":"Stamped with voucher","file_name":"demo_file.pdf"}`,
		docHash, strings.ToLower("  "+code+"  "))
	rec := postVoucherSeal(h, "203.0.113.10", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for valid code, got %d: %s", rec.Code, rec.Body.String())
	}
	var sealed ProofRecord
	if err := json.Unmarshal(rec.Body.Bytes(), &sealed); err != nil {
		t.Fatal(err)
	}
	if sealed.Title != "My Free Proof" || sealed.Description != "Stamped with voucher" || sealed.FileName != "demo_file.pdf" {
		t.Fatalf("unexpected metadata on voucher proof: %+v", sealed)
	}

	// Confirm metadata was NOT written on-chain
	committed, err := mc.FetchTx(context.Background(), sealed.TxID)
	if err != nil {
		t.Fatal(err)
	}
	if len(committed.Tx.Metadata) != 3 {
		t.Fatalf("expected only 3 on-chain metadata keys, got %+v", committed.Tx.Metadata)
	}

	// Confirm voucher record marked used with tx_id and used_at
	list := vs.List("test", VoucherStatusUsed)
	if len(list) != 1 || list[0].TxID != sealed.TxID || list[0].UsedAt == "" {
		t.Fatalf("expected voucher marked used with tx_id, got %+v", list)
	}

	// Reusing the same code fails with 409
	docHash2 := shaHex("free-stamp-doc-2")
	rec2 := postVoucherSeal(h, "203.0.113.11", fmt.Sprintf(`{"hash":%q,"code":%q}`, docHash2, code))
	if rec2.Code != http.StatusConflict {
		t.Fatalf("expected 409 for reused code, got %d: %s", rec2.Code, rec2.Body.String())
	}
	if mc.submitCount.Load() != 1 {
		t.Fatalf("expected only 1 on-chain tx, got %d", mc.submitCount.Load())
	}
}

func TestVoucherWrongCodeBruteForceLimit(t *testing.T) {
	srv, _, _, _ := newVoucherTestServer(t)
	h := srv.Handler()
	docHash := shaHex("brute-force-doc")

	for i := 0; i < voucherMaxWrongPerHour; i++ {
		rec := postVoucherSeal(h, "198.51.100.7", fmt.Sprintf(`{"hash":%q,"code":"SP-FREE-XXXX-XXXX"}`, docHash))
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: expected 401, got %d: %s", i+1, rec.Code, rec.Body.String())
		}
	}
	// 6th attempt from same IP is blocked with 429
	blocked := postVoucherSeal(h, "198.51.100.7", fmt.Sprintf(`{"hash":%q,"code":"SP-FREE-YYYY-YYYY"}`, docHash))
	if blocked.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 after %d wrong codes, got %d: %s", voucherMaxWrongPerHour, blocked.Code, blocked.Body.String())
	}
	// Different IP is unaffected
	otherIP := postVoucherSeal(h, "198.51.100.8", fmt.Sprintf(`{"hash":%q,"code":"SP-FREE-YYYY-YYYY"}`, docHash))
	if otherIP.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 from different IP, got %d", otherIP.Code)
	}
}

func TestVoucherExpiredAndRevoked(t *testing.T) {
	srv, _, vs, now := newVoucherTestServer(t)
	h := srv.Handler()

	codes, err := vs.CreateBatch("exp-rev", 2, now.Add(24*time.Hour), *now)
	if err != nil {
		t.Fatal(err)
	}
	revokedCode, expiringCode := codes[0], codes[1]

	ok, err := vs.RevokeByHash(HashVoucherCode(revokedCode), *now)
	if err != nil || !ok {
		t.Fatalf("revoke failed: ok=%v err=%v", ok, err)
	}
	recRev := postVoucherSeal(h, "203.0.113.20", fmt.Sprintf(`{"hash":%q,"code":%q}`, shaHex("rev-doc"), revokedCode))
	if recRev.Code != http.StatusGone {
		t.Fatalf("expected 410 for revoked code, got %d: %s", recRev.Code, recRev.Body.String())
	}

	*now = now.Add(25 * time.Hour)
	recExp := postVoucherSeal(h, "203.0.113.21", fmt.Sprintf(`{"hash":%q,"code":%q}`, shaHex("exp-doc"), expiringCode))
	if recExp.Code != http.StatusGone {
		t.Fatalf("expected 410 for expired code, got %d: %s", recExp.Code, recExp.Body.String())
	}
}

func TestVoucherConcurrentRedemptionOnlyOneSucceeds(t *testing.T) {
	srv, mc, vs, now := newVoucherTestServer(t)
	h := srv.Handler()

	codes, err := vs.CreateBatch("race", 1, now.Add(90*24*time.Hour), *now)
	if err != nil {
		t.Fatal(err)
	}
	code := codes[0]

	// Hold the first SubmitTx open briefly so the second request collides mid-seal.
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	mc.submitHook = func() {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release
	}

	var wg sync.WaitGroup
	var res1, res2 *httptest.ResponseRecorder
	wg.Add(2)

	go func() {
		defer wg.Done()
		res1 = postVoucherSeal(h, "203.0.113.30", fmt.Sprintf(`{"hash":%q,"code":%q}`, shaHex("race-doc-1"), code))
	}()

	<-entered
	go func() {
		defer wg.Done()
		res2 = postVoucherSeal(h, "203.0.113.31", fmt.Sprintf(`{"hash":%q,"code":%q}`, shaHex("race-doc-2"), code))
	}()

	time.Sleep(40 * time.Millisecond)
	close(release)
	wg.Wait()

	okCount, conflictCount := 0, 0
	for _, r := range []*httptest.ResponseRecorder{res1, res2} {
		switch r.Code {
		case http.StatusOK:
			okCount++
		case http.StatusConflict:
			conflictCount++
		default:
			t.Fatalf("unexpected status %d: %s", r.Code, r.Body.String())
		}
	}
	if okCount != 1 || conflictCount != 1 {
		t.Fatalf("expected 1x200 and 1x409, got ok=%d conflict=%d", okCount, conflictCount)
	}
	if mc.submitCount.Load() != 1 {
		t.Fatalf("expected exactly 1 on-chain tx, got %d", mc.submitCount.Load())
	}
}

func TestVoucherFailedSealReleasesCodeForRetry(t *testing.T) {
	srv, mc, vs, now := newVoucherTestServer(t)
	h := srv.Handler()

	codes, err := vs.CreateBatch("retry", 1, now.Add(90*24*time.Hour), *now)
	if err != nil {
		t.Fatal(err)
	}
	code := codes[0]
	docHash := shaHex("retry-doc")

	mc.failSubmit.Store(true)
	rec1 := postVoucherSeal(h, "203.0.113.40", fmt.Sprintf(`{"hash":%q,"code":%q}`, docHash, code))
	if rec1.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 on failed seal, got %d: %s", rec1.Code, rec1.Body.String())
	}

	// Code must still be unused and redeemable on retry.
	unused := vs.List("retry", VoucherStatusUnused)
	if len(unused) != 1 {
		t.Fatalf("expected code released back to unused, got %+v", unused)
	}

	mc.failSubmit.Store(false)
	rec2 := postVoucherSeal(h, "203.0.113.40", fmt.Sprintf(`{"hash":%q,"code":%q,"title":"Retried Doc"}`, docHash, code))
	if rec2.Code != http.StatusOK {
		t.Fatalf("expected 200 on retry, got %d: %s", rec2.Code, rec2.Body.String())
	}
	used := vs.List("retry", VoucherStatusUsed)
	if len(used) != 1 {
		t.Fatalf("expected code marked used after retry, got %+v", used)
	}
}

func TestVoucherReloadsCodesCreatedWhileServerRunning(t *testing.T) {
	srv, _, vs, now := newVoucherTestServer(t)
	h := srv.Handler()

	// Simulate an external CLI process (`voucher-create`) writing to the same
	// vouchers.json file while the server is already running.
	cliStore, err := NewVoucherStore(vs.path)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(15 * time.Millisecond)
	codes, err := cliStore.CreateBatch("live-batch", 1, now.Add(90*24*time.Hour), *now)
	if err != nil {
		t.Fatal(err)
	}

	// Running server must redeem the newly created code without restarting.
	body := fmt.Sprintf(`{"hash":%q,"code":%q,"title":"Hot Reload Proof"}`, shaHex("hot-reload-doc"), codes[0])
	rec := postVoucherSeal(h, "203.0.113.50", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for code created while server running, got %d: %s", rec.Code, rec.Body.String())
	}

	// Verify the CLI view sees the code as used on disk.
	used := cliStore.List("live-batch", VoucherStatusUsed)
	if len(used) != 1 {
		t.Fatalf("expected CLI store to see code marked used, got %+v", used)
	}
}

func TestVoucherExactExpiresAndShortID(t *testing.T) {
	exp, err := parseVoucherExpires("2027-02-01T07:59:00Z")
	if err != nil {
		t.Fatalf("parseVoucherExpires RFC3339: %v", err)
	}
	if got := exp.Format(time.RFC3339); got != "2027-02-01T07:59:00Z" {
		t.Fatalf("unexpected parsed expiry: %s", got)
	}
	if exp2, err := parseVoucherExpires("2027-02-01 07:59 UTC"); err != nil || !exp2.Equal(exp) {
		t.Fatalf("expected '2027-02-01 07:59 UTC' to match %v, got %v err=%v", exp, exp2, err)
	}
	if _, err := parseVoucherExpires("not-a-date"); err == nil {
		t.Fatal("expected error for invalid --expires value")
	}

	dir := t.TempDir()
	storePath := filepath.Join(dir, "vouchers.json")
	vs, err := NewVoucherStore(storePath)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	codes, err := vs.CreateBatch("exact-exp", 3, exp, now)
	if err != nil {
		t.Fatal(err)
	}
	rawJSON, err := os.ReadFile(storePath)
	if err != nil {
		t.Fatal(err)
	}
	list := vs.List("exact-exp", VoucherStatusUnused)
	if len(list) != 3 {
		t.Fatalf("expected 3 unused records, got %d", len(list))
	}
	for _, c := range codes {
		if strings.Contains(string(rawJSON), c) {
			t.Fatalf("full plaintext code %q leaked into store file", c)
		}
		wantShort := "…" + c[len(c)-4:]
		if got := VoucherShortID(c); got != wantShort {
			t.Fatalf("expected short_id %q, got %q", wantShort, got)
		}
	}
	for _, r := range list {
		if r.ExpiresAt != "2027-02-01T07:59:00Z" {
			t.Fatalf("expected exact ExpiresAt 2027-02-01T07:59:00Z, got %q", r.ExpiresAt)
		}
		if !strings.HasPrefix(r.ShortID, "…") || len([]rune(r.ShortID)) != 5 {
			t.Fatalf("unexpected stored ShortID %q", r.ShortID)
		}
	}
}
