package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"synthos-collective/internal/chain"
)

type mockChainClient struct {
	chainID     string
	txChainID   uint64
	baseFee     uint64
	nonces      map[chain.Address]uint64
	balances    map[chain.Address]uint64
	txs         map[string]CommittedTx
	submitCount atomic.Int32
}

func newMockChain() *mockChainClient {
	return &mockChainClient{
		chainID:   "synthos-testnet-1",
		txChainID: 20261001,
		baseFee:   10,
		nonces:    make(map[chain.Address]uint64),
		balances:  make(map[chain.Address]uint64),
		txs:       make(map[string]CommittedTx),
	}
}

func (m *mockChainClient) Status(context.Context) (ChainStatus, error) {
	return ChainStatus{
		ChainID:   m.chainID,
		TxChainID: m.txChainID,
		Height:    42,
		BaseFee:   m.baseFee,
	}, nil
}

func (m *mockChainClient) AccountNonce(_ context.Context, addr chain.Address) (uint64, error) {
	return m.nonces[addr], nil
}

func (m *mockChainClient) AccountBalance(_ context.Context, addr chain.Address) (uint64, error) {
	return m.balances[addr], nil
}

func (m *mockChainClient) SubmitTx(_ context.Context, tx chain.Tx) (string, error) {
	m.submitCount.Add(1)
	if err := tx.Verify(); err != nil {
		return "", err
	}
	m.txs[tx.ID] = CommittedTx{
		Tx:           tx,
		ExecCode:     0,
		Height:       100 + int64(m.submitCount.Load()),
		BlockTimeUTC: "2026-12-08T04:00:00Z",
	}
	m.nonces[tx.From] = tx.Nonce + 1
	return tx.ID, nil
}

func (m *mockChainClient) FetchTx(_ context.Context, txID string) (CommittedTx, error) {
	c, ok := m.txs[txID]
	if !ok {
		return CommittedTx{}, errors.New("tx not found")
	}
	return c, nil
}

func newTestKey(t *testing.T) (ed25519.PrivateKey, chain.Address) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return priv, chain.AddressFromPublicKey(pub)
}

func shaHex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func TestBuildProofTx_MetadataAndFeeModelV3(t *testing.T) {
	priv, addr := newTestKey(t)
	sealer := NewSealer(priv, newMockChain())
	h := shaHex("hello synthos")

	txLowFee, err := sealer.BuildProofTx(20261001, 0, 2, h)
	if err != nil {
		t.Fatalf("BuildProofTx: %v", err)
	}
	if txLowFee.Fee != chain.MIN_FEE {
		t.Fatalf("expected Fee=%d (Fee Model V3 floor), got %d", chain.MIN_FEE, txLowFee.Fee)
	}
	if txLowFee.Amount != 1 || txLowFee.From != addr || txLowFee.To != chain.ProofSinkAddress {
		t.Fatalf("unexpected tx transfer fields: %+v", txLowFee)
	}
	if len(txLowFee.Metadata) != 3 ||
		txLowFee.Metadata[0].Key != "hash" || txLowFee.Metadata[0].Value != h ||
		txLowFee.Metadata[1].Key != "type" || txLowFee.Metadata[1].Value != "synthos_proof" ||
		txLowFee.Metadata[2].Key != "v" || txLowFee.Metadata[2].Value != "1" {
		t.Fatalf("unexpected metadata format: %+v", txLowFee.Metadata)
	}

	txHighFee, err := sealer.BuildProofTx(20261001, 1, 25, h)
	if err != nil {
		t.Fatalf("BuildProofTx high fee: %v", err)
	}
	if txHighFee.Fee != 25 {
		t.Fatalf("expected Fee=25 when baseFee=25, got %d", txHighFee.Fee)
	}
}

func TestHashValidationAndAuth(t *testing.T) {
	priv, addr := newTestKey(t)
	mc := newMockChain()
	idx, _ := NewProofIndex("")
	srv := &Server{
		Client:      mc,
		Sealer:      NewSealer(priv, mc),
		SealerAddr:  addr,
		Index:       idx,
		Authorizer:  AdminTokenAuthorizer{Token: "secret-admin-token"},
		RateLimiter: newIPRateLimiter(60, 20),
	}
	h := srv.Handler()

	// Missing auth token -> 401
	req := httptest.NewRequest(http.MethodPost, "/api/seal", strings.NewReader(`{"hash":"`+shaHex("a")+`"}`))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", rec.Code)
	}

	// Invalid hashes -> 400
	badHashes := []string{
		"",
		"abc",
		strings.ToUpper(shaHex("a")),
		strings.Repeat("g", 64),
	}
	for _, bh := range badHashes {
		req := httptest.NewRequest(http.MethodPost, "/api/seal", strings.NewReader(`{"hash":"`+bh+`"}`))
		req.Header.Set("Authorization", "Bearer secret-admin-token")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for bad hash %q, got %d", bh, rec.Code)
		}
	}
}

func TestDuplicateSealingAndRestartPersistence(t *testing.T) {
	priv, addr := newTestKey(t)
	mc := newMockChain()
	indexFile := filepath.Join(t.TempDir(), "proofs.json")
	idx, err := NewProofIndex(indexFile)
	if err != nil {
		t.Fatal(err)
	}

	srv := &Server{
		Client:     mc,
		Sealer:     NewSealer(priv, mc),
		SealerAddr: addr,
		Index:      idx,
		Authorizer: AdminTokenAuthorizer{Token: "tok"},
	}
	h := srv.Handler()
	docHash := shaHex("duplicate-doc")

	sealOnce := func() ProofRecord {
		req := httptest.NewRequest(http.MethodPost, "/api/seal", strings.NewReader(`{"hash":"`+docHash+`"}`))
		req.Header.Set("Authorization", "Bearer tok")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("seal status=%d body=%s", rec.Code, rec.Body.String())
		}
		var out ProofRecord
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	first := sealOnce()
	second := sealOnce()
	if first.TxID == "" || first.TxID != second.TxID {
		t.Fatalf("expected identical tx_id on duplicate seal, got %q vs %q", first.TxID, second.TxID)
	}
	if mc.submitCount.Load() != 1 {
		t.Fatalf("expected exactly 1 on-chain tx for duplicate seal, got %d", mc.submitCount.Load())
	}

	// Simulate service restart by reloading ProofIndex from disk
	reloadedIdx, err := NewProofIndex(indexFile)
	if err != nil {
		t.Fatal(err)
	}
	srv2 := &Server{Client: mc, SealerAddr: addr, Index: reloadedIdx}
	req := httptest.NewRequest(http.MethodGet, "/api/proof/"+docHash, nil)
	rec := httptest.NewRecorder()
	srv2.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 after restart, got %d", rec.Code)
	}
	var got ProofRecord
	_ = json.Unmarshal(rec.Body.Bytes(), &got)
	if got.TxID != first.TxID {
		t.Fatalf("reloaded tx_id mismatch: got %s, want %s", got.TxID, first.TxID)
	}
}

func TestVerifyTamperForgeryAndCertificatePDF(t *testing.T) {
	sealerPriv, sealerAddr := newTestKey(t)
	attackerPriv, attackerAddr := newTestKey(t)
	mc := newMockChain()
	idx, _ := NewProofIndex("")

	srv := &Server{
		Client:     mc,
		Sealer:     NewSealer(sealerPriv, mc),
		SealerAddr: sealerAddr,
		Index:      idx,
		Authorizer: AdminTokenAuthorizer{Token: "tok"},
	}
	h := srv.Handler()
	docHash := shaHex("original-contract-v1")

	// Seal official proof
	req := httptest.NewRequest(http.MethodPost, "/api/seal", strings.NewReader(`{"hash":"`+docHash+`"}`))
	req.Header.Set("Authorization", "Bearer tok")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var sealed ProofRecord
	_ = json.Unmarshal(rec.Body.Bytes(), &sealed)

	// Verify matching hash -> match=true
	vReq := httptest.NewRequest(http.MethodGet, "/api/verify?tx_id="+sealed.TxID+"&hash="+docHash, nil)
	vRec := httptest.NewRecorder()
	h.ServeHTTP(vRec, vReq)
	var vOut struct {
		Match  bool   `json:"match"`
		Reason string `json:"reason"`
	}
	_ = json.Unmarshal(vRec.Body.Bytes(), &vOut)
	if !vOut.Match {
		t.Fatalf("expected match=true, got false (%s)", vOut.Reason)
	}

	// Tamper: 1-byte change -> match=false
	tamperHash := shaHex("original-contract-v2")
	tReq := httptest.NewRequest(http.MethodGet, "/api/verify?tx_id="+sealed.TxID+"&hash="+tamperHash, nil)
	tRec := httptest.NewRecorder()
	h.ServeHTTP(tRec, tReq)
	_ = json.Unmarshal(tRec.Body.Bytes(), &vOut)
	if vOut.Match {
		t.Fatal("expected match=false for tampered hash")
	}

	// Forgery: proof-shaped tx from non-sealer -> match=false
	attackerPub := "0x" + hex.EncodeToString(attackerPriv.Public().(ed25519.PublicKey))
	forgedTx := chain.Tx{
		ChainID:   mc.txChainID,
		From:      attackerAddr,
		To:        chain.ProofSinkAddress,
		Amount:    1,
		Fee:       10,
		Nonce:     0,
		PublicKey: attackerPub,
		Metadata: []chain.KeyValuePair{
			{Key: "hash", Value: docHash},
			{Key: "type", Value: "synthos_proof"},
			{Key: "v", Value: "1"},
		},
	}
	if err := forgedTx.Sign(attackerPriv); err != nil {
		t.Fatal(err)
	}
	forgedID, err := mc.SubmitTx(context.Background(), forgedTx)
	if err != nil {
		t.Fatal(err)
	}
	fReq := httptest.NewRequest(http.MethodGet, "/api/verify?tx_id="+forgedID+"&hash="+docHash, nil)
	fRec := httptest.NewRecorder()
	h.ServeHTTP(fRec, fReq)
	_ = json.Unmarshal(fRec.Body.Bytes(), &vOut)
	if vOut.Match {
		t.Fatal("expected forged tx from non-sealer to be REJECTED (match=false)")
	}

	// Certificate PDF generation
	cReq := httptest.NewRequest(http.MethodGet, "/api/certificate/"+docHash, nil)
	cRec := httptest.NewRecorder()
	h.ServeHTTP(cRec, cReq)
	if cRec.Code != http.StatusOK {
		t.Fatalf("certificate status=%d body=%s", cRec.Code, cRec.Body.String())
	}
	if ct := cRec.Header().Get("Content-Type"); ct != "application/pdf" {
		t.Fatalf("expected application/pdf, got %q", ct)
	}
	if !bytes.HasPrefix(cRec.Body.Bytes(), []byte("%PDF-")) {
		t.Fatal("certificate response is not a valid PDF")
	}
}

func TestCORSAndRateLimit(t *testing.T) {
	priv, addr := newTestKey(t)
	mc := newMockChain()
	mc.balances[addr] = 189
	idx, _ := NewProofIndex("")
	srv := &Server{
		Client:      mc,
		SealerAddr:  addr,
		Sealer:      NewSealer(priv, mc),
		Index:       idx,
		RateLimiter: newIPRateLimiter(60, 10),
	}
	h := srv.Handler()

	// Allowed read-only origins on /api/health
	allowed := []string{
		"https://ishamwilliamsblockchains.com",
		"https://www.ishamwilliamsblockchains.com",
		"https://synthoscollective.lovable.app",
		"https://preview-123.lovable.app",
		"https://id-preview--abc.lovableproject.com",
	}
	for _, orig := range allowed {
		req := httptest.NewRequest(http.MethodGet, "/api/health", nil)
		req.Header.Set("Origin", orig)
		req.RemoteAddr = "203.0.113.10:1234"
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Header().Get("Access-Control-Allow-Origin") != orig {
			t.Fatalf("expected CORS header for %s, got %q", orig, rec.Header().Get("Access-Control-Allow-Origin"))
		}
		var body struct {
			OK               bool   `json:"ok"`
			ChainID          string `json:"chain_id"`
			LatestHeight     int64  `json:"latest_height"`
			SealerBalanceSYN uint64 `json:"sealer_balance_syn"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &body)
		if !body.OK || body.SealerBalanceSYN != 189 || body.LatestHeight != 42 {
			t.Fatalf("unexpected /api/health body: %+v", body)
		}
	}

	// Disallowed origins on read-only endpoints
	for _, bad := range []string{"https://evil.example.com", "http://localhost:3000", "http://ishamwilliamsblockchains.com"} {
		req := httptest.NewRequest(http.MethodGet, "/api/health", nil)
		req.Header.Set("Origin", bad)
		req.RemoteAddr = "203.0.113.10:1234"
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Fatalf("unexpected CORS header for disallowed origin %s", bad)
		}
	}

	// POST /api/seal must NEVER emit browser CORS headers even for allowed origin
	sealReq := httptest.NewRequest(http.MethodOptions, "/api/seal", nil)
	sealReq.Header.Set("Origin", "https://ishamwilliamsblockchains.com")
	sealReq.RemoteAddr = "203.0.113.10:1234"
	sealRec := httptest.NewRecorder()
	h.ServeHTTP(sealRec, sealReq)
	if sealRec.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Fatalf("POST /api/seal must not emit CORS headers")
	}

	// Exhaust remaining burst (10 - 9 = 1) then trigger 429
	for i := 0; i < 2; i++ {
		req := httptest.NewRequest(http.MethodGet, "/api/health", nil)
		req.RemoteAddr = "203.0.113.10:1234"
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if i == 1 && rec.Code != http.StatusTooManyRequests {
			t.Fatalf("expected 429 on rate limit exceeded, got %d", rec.Code)
		}
	}
}

func TestPublicRequestSealDisabledAndTestnetWatermark(t *testing.T) {
	priv, addr := newTestKey(t)
	mc := newMockChain()
	idx, _ := NewProofIndex("")
	srv := &Server{
		Client:     mc,
		Sealer:     NewSealer(priv, mc),
		SealerAddr: addr,
		Index:      idx,
		Authorizer: AdminTokenAuthorizer{Token: "tok"},
	}
	h := srv.Handler()

	// Public /api/request-seal must return 503 until Step 3 Stripe is wired
	req := httptest.NewRequest(http.MethodPost, "/api/request-seal", strings.NewReader(`{"hash":"`+shaHex("pub")+`"}`))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 on /api/request-seal before Step 3, got %d", rec.Code)
	}

	// Testnet PDF vs mainnet PDF: testnet includes watermark (larger compressed stream)
	testnetPDF, err := GenerateCertificatePDF(ProofRecord{
		Hash:         shaHex("wm"),
		TxID:         "0x" + shaHex("tx"),
		Height:       10,
		BlockTimeUTC: "2026-12-08T05:00:00Z",
		ChainID:      "synthos-testnet-1",
		Sealer:       string(addr),
	})
	if err != nil {
		t.Fatalf("testnet pdf: %v", err)
	}
	mainnetPDF, err := GenerateCertificatePDF(ProofRecord{
		Hash:         shaHex("wm"),
		TxID:         "0x" + shaHex("tx"),
		Height:       10,
		BlockTimeUTC: "2026-12-08T05:00:00Z",
		ChainID:      mainnetChainID,
		Sealer:       string(addr),
	})
	if err != nil {
		t.Fatalf("mainnet pdf: %v", err)
	}
	if !bytes.HasPrefix(testnetPDF, []byte("%PDF-")) || !bytes.HasPrefix(mainnetPDF, []byte("%PDF-")) {
		t.Fatal("expected valid PDF output")
	}
	if len(testnetPDF) <= len(mainnetPDF) {
		t.Fatalf("expected testnet watermarked PDF (%d bytes) to be larger than mainnet PDF (%d bytes)", len(testnetPDF), len(mainnetPDF))
	}
}

func TestAllowMainnetFlag(t *testing.T) {
	priv, _ := newTestKey(t)
	mc := newMockChain()
	mc.chainID = "synthos-mainnet-1"
	sealer := NewSealer(priv, mc)

	if _, err := sealer.Seal(context.Background(), shaHex("m1")); err == nil {
		t.Fatal("expected Seal on synthos-mainnet-1 to fail when allowMainnet=false")
	}

	sealer.allowMainnet = true
	rec, err := sealer.Seal(context.Background(), shaHex("m1"))
	if err != nil {
		t.Fatalf("expected Seal on synthos-mainnet-1 to succeed when allowMainnet=true, got: %v", err)
	}
	if rec.ChainID != "synthos-mainnet-1" {
		t.Fatalf("expected chain_id=synthos-mainnet-1, got %q", rec.ChainID)
	}
}

type mockStripeClient struct {
	testMode      bool
	createCount   atomic.Int32
	refundCount   atomic.Int32
	lastRefundPI  string
	failSubmit    bool
}

func (m *mockStripeClient) IsTestMode() bool { return m.testMode }

func (m *mockStripeClient) CreateCheckoutSession(_ context.Context, hash, _, _ string) (CheckoutSessionResult, error) {
	n := m.createCount.Add(1)
	return CheckoutSessionResult{
		SessionID:   fmt.Sprintf("cs_test_%d", n),
		CheckoutURL: fmt.Sprintf("https://checkout.stripe.com/c/pay/cs_test_%d", n),
	}, nil
}

func (m *mockStripeClient) RefundPaymentIntent(_ context.Context, pi string) (string, error) {
	m.refundCount.Add(1)
	m.lastRefundPI = pi
	return "re_test_auto_1", nil
}

func signStripeWebhook(payload []byte, secret string, ts int64) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(fmt.Sprintf("%d.", ts)))
	mac.Write(payload)
	return fmt.Sprintf("t=%d,v1=%s", ts, hex.EncodeToString(mac.Sum(nil)))
}

type failingChainClient struct {
	*mockChainClient
}

func (f *failingChainClient) SubmitTx(context.Context, chain.Tx) (string, error) {
	return "", errors.New("simulated chain broadcast failure")
}

func TestStripeTestModeKeyGuard(t *testing.T) {
	if _, err := NewHTTPStripeClient("sk_live_12345", false); err == nil {
		t.Fatal("expected sk_live_ key to be rejected when allowLive=false")
	}
	liveClient, err := NewHTTPStripeClient("sk_live_12345", true)
	if err != nil || liveClient.IsTestMode() {
		t.Fatalf("expected sk_live_ key to succeed when allowLive=true, got err=%v", err)
	}
	sc, err := NewHTTPStripeClient("sk_test_12345", false)
	if err != nil || !sc.IsTestMode() {
		t.Fatalf("expected sk_test_ key to succeed, got err=%v", err)
	}
}

func TestStripeCheckoutWebhookReplayDuplicateAndLowBalance(t *testing.T) {
	priv, addr := newTestKey(t)
	mc := newMockChain()
	mc.balances[addr] = 49 // Below 50 SYN minimum!
	idx, _ := NewProofIndex("")
	sessStore, _ := NewSessionStore("")
	stripe := &mockStripeClient{testMode: true}
	whSecret := "whsec_test_secret_1234"

	srv := &Server{
		Client:              mc,
		Sealer:              NewSealer(priv, mc),
		SealerAddr:          addr,
		Index:               idx,
		Sessions:            sessStore,
		Stripe:              stripe,
		StripeWebhookSecret: whSecret,
		TestCheckoutEnabled: true,
	}
	h := srv.Handler()
	docHash := shaHex("stripe-doc-1")

	// 1. Low balance (< 50 SYN) -> 503 temporarily unavailable & /api/health flags low_balance=true
	reqLow := httptest.NewRequest(http.MethodPost, "/api/request-seal", strings.NewReader(`{"hash":"`+docHash+`"}`))
	reqLow.Header.Set("Origin", "https://ishamwilliamsblockchains.com")
	recLow := httptest.NewRecorder()
	h.ServeHTTP(recLow, reqLow)
	if recLow.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when sealer balance < 50 SYN, got %d", recLow.Code)
	}
	if recLow.Header().Get("Access-Control-Allow-Origin") != "https://ishamwilliamsblockchains.com" {
		t.Fatalf("expected CORS header on /api/request-seal")
	}

	hReq := httptest.NewRequest(http.MethodGet, "/api/health", nil)
	hRec := httptest.NewRecorder()
	h.ServeHTTP(hRec, hReq)
	var healthOut struct {
		LowBalance    bool `json:"low_balance"`
		StripeEnabled bool `json:"stripe_enabled"`
		TestMode      bool `json:"test_mode"`
	}
	_ = json.Unmarshal(hRec.Body.Bytes(), &healthOut)
	if !healthOut.LowBalance || !healthOut.StripeEnabled || !healthOut.TestMode {
		t.Fatalf("unexpected health flags: %+v", healthOut)
	}

	// Fund sealer to 200 SYN -> /api/request-seal creates Checkout Session
	mc.balances[addr] = 200
	req1 := httptest.NewRequest(http.MethodPost, "/api/request-seal", strings.NewReader(`{"hash":"`+docHash+`"}`))
	rec1 := httptest.NewRecorder()
	h.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("expected 200 from /api/request-seal, got %d: %s", rec1.Code, rec1.Body.String())
	}
	var csOut struct {
		AlreadySealed bool   `json:"already_sealed"`
		SessionID     string `json:"session_id"`
		CheckoutURL   string `json:"checkout_url"`
	}
	_ = json.Unmarshal(rec1.Body.Bytes(), &csOut)
	if csOut.AlreadySealed || csOut.SessionID == "" || csOut.CheckoutURL == "" {
		t.Fatalf("unexpected checkout response: %+v", csOut)
	}

	// 2. Webhook with bad signature -> 400
	evtBody := []byte(fmt.Sprintf(`{"type":"checkout.session.completed","data":{"object":{"id":%q,"payment_status":"paid","payment_intent":"pi_test_1","metadata":{"hash":%q}}}}`, csOut.SessionID, docHash))
	badWh := httptest.NewRequest(http.MethodPost, "/api/stripe/webhook", bytes.NewReader(evtBody))
	badWh.Header.Set("Stripe-Signature", "t=1,v1=deadbeef")
	badRec := httptest.NewRecorder()
	h.ServeHTTP(badRec, badWh)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on bad webhook sig, got %d", badRec.Code)
	}

	// 3. Valid webhook delivered TWICE -> sealed ONCE, replay is idempotent
	for i := 0; i < 2; i++ {
		whReq := httptest.NewRequest(http.MethodPost, "/api/stripe/webhook", bytes.NewReader(evtBody))
		whReq.Header.Set("Stripe-Signature", signStripeWebhook(evtBody, whSecret, time.Now().Unix()))
		whRec := httptest.NewRecorder()
		h.ServeHTTP(whRec, whReq)
		if whRec.Code != http.StatusOK {
			t.Fatalf("webhook #%d status=%d body=%s", i+1, whRec.Code, whRec.Body.String())
		}
	}
	if mc.submitCount.Load() != 1 {
		t.Fatalf("expected exactly 1 on-chain seal after webhook replay, got %d", mc.submitCount.Load())
	}

	// 4. GET /api/session/{id} -> status=sealed with proof
	sReq := httptest.NewRequest(http.MethodGet, "/api/session/"+csOut.SessionID, nil)
	sRec := httptest.NewRecorder()
	h.ServeHTTP(sRec, sReq)
	if sRec.Code != http.StatusOK {
		t.Fatalf("GET /api/session status=%d", sRec.Code)
	}
	var sessOut SessionRecord
	_ = json.Unmarshal(sRec.Body.Bytes(), &sessOut)
	if sessOut.Status != SessionStatusSealed || sessOut.Proof == nil || sessOut.Proof.Hash != docHash {
		t.Fatalf("unexpected session record: %+v", sessOut)
	}

	// 5. Same file requested again -> returns already_sealed=true, NO new Checkout Session
	prevCreates := stripe.createCount.Load()
	dupReq := httptest.NewRequest(http.MethodPost, "/api/request-seal", strings.NewReader(`{"hash":"`+docHash+`"}`))
	dupRec := httptest.NewRecorder()
	h.ServeHTTP(dupRec, dupReq)
	var dupOut struct {
		AlreadySealed bool         `json:"already_sealed"`
		Proof         *ProofRecord `json:"proof"`
	}
	_ = json.Unmarshal(dupRec.Body.Bytes(), &dupOut)
	if !dupOut.AlreadySealed || dupOut.Proof == nil || dupOut.Proof.TxID != sessOut.Proof.TxID {
		t.Fatalf("expected already_sealed=true with existing proof, got %+v", dupOut)
	}
	if stripe.createCount.Load() != prevCreates {
		t.Fatalf("expected no new Stripe checkout session for duplicate hash")
	}
}

func TestStripeWebhookAutoRefundOnSealFailure(t *testing.T) {
	priv, addr := newTestKey(t)
	fc := &failingChainClient{mockChainClient: newMockChain()}
	fc.balances[addr] = 200
	idx, _ := NewProofIndex("")
	sessStore, _ := NewSessionStore("")
	stripe := &mockStripeClient{testMode: true}
	whSecret := "whsec_test_refund_1234"

	srv := &Server{
		Client:              fc,
		Sealer:              NewSealer(priv, fc),
		SealerAddr:          addr,
		Index:               idx,
		Sessions:            sessStore,
		Stripe:              stripe,
		StripeWebhookSecret: whSecret,
		TestCheckoutEnabled: true,
	}
	h := srv.Handler()
	docHash := shaHex("fail-seal-doc")
	evtBody := []byte(fmt.Sprintf(`{"type":"checkout.session.completed","data":{"object":{"id":"cs_test_fail_1","payment_status":"paid","payment_intent":"pi_test_fail_1","metadata":{"hash":%q}}}}`, docHash))

	whReq := httptest.NewRequest(http.MethodPost, "/api/stripe/webhook", bytes.NewReader(evtBody))
	whReq.Header.Set("Stripe-Signature", signStripeWebhook(evtBody, whSecret, time.Now().Unix()))
	whRec := httptest.NewRecorder()
	h.ServeHTTP(whRec, whReq)
	if whRec.Code != http.StatusOK {
		t.Fatalf("expected 200 after auto-refund, got %d", whRec.Code)
	}
	if stripe.refundCount.Load() != 1 || stripe.lastRefundPI != "pi_test_fail_1" {
		t.Fatalf("expected 1 automatic refund for pi_test_fail_1, got count=%d pi=%q", stripe.refundCount.Load(), stripe.lastRefundPI)
	}
	rec, ok := sessStore.Get("cs_test_fail_1")
	if !ok || rec.Status != SessionStatusRefunded || rec.RefundID != "re_test_auto_1" {
		t.Fatalf("expected session status=refunded, got %+v", rec)
	}
}

func TestTestModeCheckoutGuardAnd10SealCap(t *testing.T) {
	priv, addr := newTestKey(t)
	mc := newMockChain()
	mc.balances[addr] = 500
	idx, _ := NewProofIndex("")
	sessStore, _ := NewSessionStore("")
	stripe := &mockStripeClient{testMode: true}

	srv := &Server{
		Client:              mc,
		Sealer:              NewSealer(priv, mc),
		SealerAddr:          addr,
		Index:               idx,
		Sessions:            sessStore,
		Stripe:              stripe,
		StripeWebhookSecret: "whsec_test_cap",
		TestCheckoutEnabled: false,
	}
	h := srv.Handler()

	// 1. TEST_CHECKOUT_ENABLED=false -> 503
	reqDisabled := httptest.NewRequest(http.MethodPost, "/api/request-seal", strings.NewReader(`{"hash":"`+shaHex("cap0")+`"}`))
	recDisabled := httptest.NewRecorder()
	h.ServeHTTP(recDisabled, reqDisabled)
	if recDisabled.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when TEST_CHECKOUT_ENABLED=false, got %d", recDisabled.Code)
	}

	// 2. Enable test checkout, seed 10 test-mode sealed sessions -> 11th returns 503
	srv.TestCheckoutEnabled = true
	for i := 0; i < maxTestModeSeals; i++ {
		_ = sessStore.Put(SessionRecord{
			SessionID: fmt.Sprintf("cs_test_seed_%d", i),
			Hash:      shaHex(fmt.Sprintf("seed-%d", i)),
			Status:    SessionStatusSealed,
			TestMode:  true,
		})
	}
	reqCap := httptest.NewRequest(http.MethodPost, "/api/request-seal", strings.NewReader(`{"hash":"`+shaHex("cap11")+`"}`))
	recCap := httptest.NewRecorder()
	h.ServeHTTP(recCap, reqCap)
	if recCap.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 after %d test-mode seals, got %d", maxTestModeSeals, recCap.Code)
	}
}

func TestFounderPassSealingLimitsAndCORS(t *testing.T) {
	priv, addr := newTestKey(t)
	mc := newMockChain()
	mc.balances[addr] = 500
	idx, _ := NewProofIndex("")
	founderCode := "SP-FOUNDER-test-code-12345"
	sum := sha256.Sum256([]byte(founderCode))
	founderHash := hex.EncodeToString(sum[:])

	var logBuf bytes.Buffer
	srv := &Server{
		Client:             mc,
		Sealer:             NewSealer(priv, mc),
		SealerAddr:         addr,
		Index:              idx,
		FounderTokenSHA256: founderHash,
		FounderPassEnabled: true,
		Logger:             log.New(&logBuf, "", 0),
	}
	h := srv.Handler()

	// 1. Wrong code -> 401
	badReq := httptest.NewRequest(http.MethodPost, "/api/founder-seal", strings.NewReader(`{"hash":"`+shaHex("f0")+`"}`))
	badReq.Header.Set("Authorization", "Bearer wrong-code")
	badRec := httptest.NewRecorder()
	h.ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for wrong founder code, got %d", badRec.Code)
	}

	// 2. Valid code + CORS from www.ishamwilliamsblockchains.com -> 200 & sealed
	firstHash := shaHex("f1")
	okReq := httptest.NewRequest(http.MethodPost, "/api/founder-seal", strings.NewReader(`{"hash":"`+firstHash+`"}`))
	okReq.Header.Set("Authorization", "Bearer "+founderCode)
	okReq.Header.Set("Origin", "https://www.ishamwilliamsblockchains.com")
	okRec := httptest.NewRecorder()
	h.ServeHTTP(okRec, okReq)
	if okRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for valid founder code, got %d: %s", okRec.Code, okRec.Body.String())
	}
	if okRec.Header().Get("Access-Control-Allow-Origin") != "https://www.ishamwilliamsblockchains.com" {
		t.Fatalf("expected CORS header on /api/founder-seal")
	}
	if strings.Contains(logBuf.String(), founderCode) {
		t.Fatal("founder code must NEVER appear in logs")
	}

	// 3. Duplicate hash returns existing proof without consuming daily quota
	dupReq := httptest.NewRequest(http.MethodPost, "/api/founder-seal", strings.NewReader(`{"hash":"`+firstHash+`"}`))
	dupReq.Header.Set("Authorization", "Bearer "+founderCode)
	dupRec := httptest.NewRecorder()
	h.ServeHTTP(dupRec, dupReq)
	if dupRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for duplicate founder seal, got %d", dupRec.Code)
	}

	// 4. Seal 24 more unique hashes (total 25) -> 26th must be refused (429)
	for i := 2; i <= 25; i++ {
		r := httptest.NewRequest(http.MethodPost, "/api/founder-seal", strings.NewReader(`{"hash":"`+shaHex(fmt.Sprintf("f%d", i))+`"}`))
		r.Header.Set("Authorization", "Bearer "+founderCode)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("expected 200 for founder seal #%d, got %d: %s", i, w.Code, w.Body.String())
		}
	}
	r26 := httptest.NewRequest(http.MethodPost, "/api/founder-seal", strings.NewReader(`{"hash":"`+shaHex("f26")+`"}`))
	r26.Header.Set("Authorization", "Bearer "+founderCode)
	w26 := httptest.NewRecorder()
	h.ServeHTTP(w26, r26)
	if w26.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 on 26th founder seal in a day, got %d", w26.Code)
	}

	// 5. FOUNDER_PASS_ENABLED=0 -> 503
	srv.FounderPassEnabled = false
	offReq := httptest.NewRequest(http.MethodPost, "/api/founder-seal", strings.NewReader(`{"hash":"`+shaHex("f27")+`"}`))
	offReq.Header.Set("Authorization", "Bearer "+founderCode)
	offRec := httptest.NewRecorder()
	h.ServeHTTP(offRec, offReq)
	if offRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when FOUNDER_PASS_ENABLED=0, got %d", offRec.Code)
	}
}

func TestOffChainMetadataNotOnChainAndVerify(t *testing.T) {
	priv, addr := newTestKey(t)
	mc := newMockChain()
	idx, _ := NewProofIndex(filepath.Join(t.TempDir(), "proofs.json"))
	srv := &Server{
		Client:     mc,
		Sealer:     NewSealer(priv, mc),
		SealerAddr: addr,
		Index:      idx,
		Authorizer: AdminTokenAuthorizer{Token: "tok"},
	}
	h := srv.Handler()
	docHash := shaHex("ngo-doc")

	// Reject title > 120 chars and description > 300 chars
	tooLongTitle := fmt.Sprintf(`{"hash":%q,"title":%q}`, docHash, strings.Repeat("A", 121))
	reqBadT := httptest.NewRequest(http.MethodPost, "/api/seal", strings.NewReader(tooLongTitle))
	reqBadT.Header.Set("Authorization", "Bearer tok")
	recBadT := httptest.NewRecorder()
	h.ServeHTTP(recBadT, reqBadT)
	if recBadT.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for >120 char title, got %d", recBadT.Code)
	}

	tooLongDesc := fmt.Sprintf(`{"hash":%q,"title":"OK","description":%q}`, docHash, strings.Repeat("B", 301))
	reqBadD := httptest.NewRequest(http.MethodPost, "/api/seal", strings.NewReader(tooLongDesc))
	reqBadD.Header.Set("Authorization", "Bearer tok")
	recBadD := httptest.NewRecorder()
	h.ServeHTTP(recBadD, reqBadD)
	if recBadD.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for >300 char description, got %d", recBadD.Code)
	}

	// Seal with title, description, and path-prefixed file_name
	payload := fmt.Sprintf(`{"hash":%q,"title":"New Green Oil Trust Website, newgreenoiltrust.com","description":"Full-page snapshot captured Dec 29, 2026.","file_name":"C:\\Users\\alice\\NewGreenOilTrust_website_snapshot_2026-12-30.pdf"}`, docHash)
	req := httptest.NewRequest(http.MethodPost, "/api/seal", strings.NewReader(payload))
	req.Header.Set("Authorization", "Bearer tok")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("seal failed: %d %s", rec.Code, rec.Body.String())
	}
	var sealed ProofRecord
	if err := json.Unmarshal(rec.Body.Bytes(), &sealed); err != nil {
		t.Fatal(err)
	}
	if sealed.Title != "New Green Oil Trust Website, newgreenoiltrust.com" ||
		sealed.Description != "Full-page snapshot captured Dec 29, 2026." ||
		sealed.FileName != "NewGreenOilTrust_website_snapshot_2026-12-30.pdf" {
		t.Fatalf("unexpected sealed metadata: %+v", sealed)
	}

	// Confirm on-chain tx metadata does NOT contain title, description, or file_name
	committed, err := mc.FetchTx(context.Background(), sealed.TxID)
	if err != nil {
		t.Fatalf("fetch tx: %v", err)
	}
	if len(committed.Tx.Metadata) != 3 {
		t.Fatalf("expected only 3 on-chain metadata entries (hash/type/v), got %+v", committed.Tx.Metadata)
	}
	for _, kv := range committed.Tx.Metadata {
		if kv.Key == "title" || kv.Key == "description" || kv.Key == "file_name" {
			t.Fatalf("off-chain metadata leaked on-chain: %+v", kv)
		}
	}

	// Verify endpoint returns off-chain title, description, and file_name
	vReq := httptest.NewRequest(http.MethodGet, "/api/verify?tx_id="+sealed.TxID+"&hash="+docHash, nil)
	vRec := httptest.NewRecorder()
	h.ServeHTTP(vRec, vReq)
	var vOut struct {
		Match       bool   `json:"match"`
		Title       string `json:"title"`
		Description string `json:"description"`
		FileName    string `json:"file_name"`
	}
	if err := json.Unmarshal(vRec.Body.Bytes(), &vOut); err != nil {
		t.Fatal(err)
	}
	if !vOut.Match || vOut.Title != sealed.Title || vOut.Description != sealed.Description || vOut.FileName != sealed.FileName {
		t.Fatalf("unexpected /api/verify metadata: %+v", vOut)
	}
}

func TestStripeCheckoutPreservesOffChainMetadata(t *testing.T) {
	priv, addr := newTestKey(t)
	mc := newMockChain()
	mc.balances[addr] = 500
	idx, _ := NewProofIndex("")
	sessStore, _ := NewSessionStore("")
	stripe := &mockStripeClient{testMode: true}
	whSecret := "whsec_meta_test"

	srv := &Server{
		Client:              mc,
		Sealer:              NewSealer(priv, mc),
		SealerAddr:          addr,
		Index:               idx,
		Sessions:            sessStore,
		Stripe:              stripe,
		StripeWebhookSecret: whSecret,
		TestCheckoutEnabled: true,
	}
	h := srv.Handler()
	docHash := shaHex("paid-meta-doc")

	reqBody := fmt.Sprintf(`{"hash":%q,"title":"Board Resolution 2026-04","description":"Signed minutes","file_name":"board_res_2026_04.docx"}`, docHash)
	req := httptest.NewRequest(http.MethodPost, "/api/request-seal", strings.NewReader(reqBody))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("request-seal status=%d body=%s", rec.Code, rec.Body.String())
	}
	var csOut struct {
		SessionID string `json:"session_id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &csOut)

	// Webhook only passes metadata.hash; server recovers title/description/file_name from SessionStore
	evtBody := []byte(fmt.Sprintf(`{"type":"checkout.session.completed","data":{"object":{"id":%q,"payment_status":"paid","payment_intent":"pi_meta_1","metadata":{"hash":%q}}}}`, csOut.SessionID, docHash))
	whReq := httptest.NewRequest(http.MethodPost, "/api/stripe/webhook", bytes.NewReader(evtBody))
	whReq.Header.Set("Stripe-Signature", signStripeWebhook(evtBody, whSecret, time.Now().Unix()))
	whRec := httptest.NewRecorder()
	h.ServeHTTP(whRec, whReq)
	if whRec.Code != http.StatusOK {
		t.Fatalf("webhook status=%d body=%s", whRec.Code, whRec.Body.String())
	}

	stored, ok := idx.Get(docHash)
	if !ok || stored.Title != "Board Resolution 2026-04" || stored.Description != "Signed minutes" || stored.FileName != "board_res_2026_04.docx" {
		t.Fatalf("expected metadata persisted after Stripe webhook, got %+v", stored)
	}
}

func TestLegacyUntitledProofAndCertificateSinglePage(t *testing.T) {
	priv, addr := newTestKey(t)
	mc := newMockChain()
	idx, _ := NewProofIndex("")
	srv := &Server{
		Client:     mc,
		Sealer:     NewSealer(priv, mc),
		SealerAddr: addr,
		Index:      idx,
		Authorizer: AdminTokenAuthorizer{Token: "tok"},
	}
	h := srv.Handler()

	// Seal legacy proof without title/description/file_name
	docHash := shaHex("legacy-doc")
	req := httptest.NewRequest(http.MethodPost, "/api/seal", strings.NewReader(`{"hash":"`+docHash+`"}`))
	req.Header.Set("Authorization", "Bearer tok")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var sealed ProofRecord
	_ = json.Unmarshal(rec.Body.Bytes(), &sealed)
	if sealed.Title != UntitledDocumentTitle {
		t.Fatalf("expected %q for untitled proof response, got %q", UntitledDocumentTitle, sealed.Title)
	}

	// GET /api/proof and GET /api/verify both report "Untitled document"
	pReq := httptest.NewRequest(http.MethodGet, "/api/proof/"+docHash, nil)
	pRec := httptest.NewRecorder()
	h.ServeHTTP(pRec, pReq)
	var pOut ProofRecord
	_ = json.Unmarshal(pRec.Body.Bytes(), &pOut)
	if pOut.Title != UntitledDocumentTitle {
		t.Fatalf("expected /api/proof title=%q, got %q", UntitledDocumentTitle, pOut.Title)
	}

	vReq := httptest.NewRequest(http.MethodGet, "/api/verify?tx_id="+sealed.TxID+"&hash="+docHash, nil)
	vRec := httptest.NewRecorder()
	h.ServeHTTP(vRec, vReq)
	var vOut struct {
		Match bool   `json:"match"`
		Title string `json:"title"`
	}
	_ = json.Unmarshal(vRec.Body.Bytes(), &vOut)
	if !vOut.Match || vOut.Title != UntitledDocumentTitle {
		t.Fatalf("expected /api/verify match=true title=%q, got %+v", UntitledDocumentTitle, vOut)
	}

	// Stress-test PDF generation: max-length title (120) + description (300) + filename (180), single page
	cases := []ProofRecord{
		{
			Hash:         "f82adfa0f244cd07ff7beade841634795f3fba188481ac714cf4dbd537aff632",
			TxID:         "0x876fe6e1d85f555cd9fa006b6107da48bbc6d358461f2dc9d8c023eeaba12b7f",
			Height:       690259,
			BlockTimeUTC: "2026-12-30T06:39:27Z",
			ChainID:      mainnetChainID,
			Sealer:       "0x441421cf094833652892e97bb9b915550aa5b40a",
			Title:        "New Green Oil Trust Website, newgreenoiltrust.com",
			Description:  "Full-page snapshot of the New Green Oil Trust website (No More Toilet to Tap), founded by Sarah Eggleston, captured December 29, 2026.",
			FileName:     "NewGreenOilTrust_website_snapshot_2026-12-30.pdf",
		},
		{
			Hash:         docHash,
			TxID:         sealed.TxID,
			Height:       101,
			BlockTimeUTC: "2026-12-30T06:39:27Z",
			ChainID:      mainnetChainID,
			Sealer:       string(addr),
		},
		{
			Hash:         docHash,
			TxID:         sealed.TxID,
			Height:       101,
			BlockTimeUTC: "2026-12-30T06:39:27Z",
			ChainID:      "synthos-testnet-1",
			Sealer:       string(addr),
			Title:        strings.Repeat("Long Title Word ", 7) + "End12345",
			Description:  strings.Repeat("Detailed description sentence for stress testing certificate wrapping. ", 4) + "Final check.",
			FileName:     strings.Repeat("very_long_file_name_", 6) + "2026-12-30.pdf",
		},
	}
	for i, c := range cases {
		pdfBytes, err := GenerateCertificatePDF(c)
		if err != nil {
			t.Fatalf("case %d pdf error: %v", i, err)
		}
		if !bytes.HasPrefix(pdfBytes, []byte("%PDF-")) {
			t.Fatalf("case %d not a PDF", i)
		}
		if !bytes.Contains(pdfBytes, []byte("/Count 1")) {
			t.Fatalf("case %d expected single-page PDF (/Count 1)", i)
		}
	}
}
