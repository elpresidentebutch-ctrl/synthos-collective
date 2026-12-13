package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"strings"
	"testing"
	"time"

	"synthos-collective/internal/chain"
)

type mockMintStripe struct {
	testMode      bool
	lastPrice     int64
	lastItemID    string
	sessionID     string
	refundCalled  bool
	refundSession string
}

func (m *mockMintStripe) IsTestMode() bool { return m.testMode }

func (m *mockMintStripe) CreateCheckoutSession(_ context.Context, hash, successURL, cancelURL string) (CheckoutSessionResult, error) {
	return CheckoutSessionResult{SessionID: "cs_proof_1", CheckoutURL: "https://checkout.stripe.test/proof"}, nil
}

func (m *mockMintStripe) CreateMintCheckoutSession(_ context.Context, priceCents int64, itemID, hash, title, successURL, cancelURL string) (CheckoutSessionResult, error) {
	m.lastPrice = priceCents
	m.lastItemID = itemID
	if m.sessionID == "" {
		m.sessionID = "cs_test_mint_1"
	}
	return CheckoutSessionResult{SessionID: m.sessionID, CheckoutURL: "https://checkout.stripe.test/" + m.sessionID}, nil
}

func (m *mockMintStripe) RefundPaymentIntent(_ context.Context, pi string) (string, error) {
	m.refundCalled = true
	m.refundSession = pi
	return "re_test_1", nil
}

func newMultipartMintRequest(t *testing.T, url string, fields map[string]string, fileName, mimeType string, fileBytes []byte) *http.Request {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	for k, v := range fields {
		if err := mw.WriteField(k, v); err != nil {
			t.Fatal(err)
		}
	}
	h := make(textproto.MIMEHeader)
	h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="file"; filename="%s"`, fileName))
	h.Set("Content-Type", mimeType)
	fw, err := mw.CreatePart(h)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(fileBytes); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, url, &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	return req
}

func TestBuildMintTx_FitsMetadataLimits(t *testing.T) {
	priv, _ := newTestKey(t)
	sealer := NewSealer(priv, newMockChain())
	meta := chain.MintMetadata{
		CollectionID:  "synthos-v1",
		ItemID:        "mint-abcdef123456",
		EditionNumber: 1,
		EditionCount:  25,
		Creator:       "James Isham Williams Sr.",
		Owner:         "James Isham Williams Sr.",
		Hash:          shaHex("song-bytes"),
		Title:         "Midnight Signal",
		MetaHash:      shaHex("meta-json"),
	}
	tx, err := sealer.BuildMintTx(20261001, 0, 10, meta)
	if err != nil {
		t.Fatalf("BuildMintTx: %v", err)
	}
	if err := chain.ValidateMetadataLimits(tx.Metadata); err != nil {
		t.Fatalf("ValidateMetadataLimits: %v", err)
	}
	parsed, err := chain.VerifyOfficialMintTx(tx, 0, sealer.Address(), chain.MintSinkAddress, meta.Hash)
	if err != nil {
		t.Fatalf("VerifyOfficialMintTx: %v", err)
	}
	if parsed["item_id"] != meta.ItemID || parsed["edition_count"] != "25" {
		t.Fatalf("unexpected parsed metadata: %+v", parsed)
	}
}

func TestMintEndToEnd_StripeTestMode_Verify_Report_Hide(t *testing.T) {
	priv, sealerAddr := newTestKey(t)
	mc := newMockChain()
	mc.balances[sealerAddr] = 1000
	sealer := NewSealer(priv, mc)
	sealer.pollInterval = time.Millisecond

	idx, err := NewProofIndex("")
	if err != nil {
		t.Fatal(err)
	}
	mints, err := NewMintStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	stripeMock := &mockMintStripe{testMode: true, sessionID: "cs_test_mint_99"}
	whSecret := "whsec_test_secret_123"

	srv := &Server{
		Client:              mc,
		Sealer:              sealer,
		SealerAddr:          sealerAddr,
		Index:               idx,
		Mints:               mints,
		MintStripe:          stripeMock,
		Stripe:              stripeMock,
		StripeWebhookSecret: whSecret,
		TestCheckoutEnabled: true,
		MintPriceCents:      500,
		Authorizer:          AdminTokenAuthorizer{Token: "admin-secret-token"},
		SiteURL:             "https://ishamwilliamsblockchains.com",
		Logger:              log.New(io.Discard, "", 0),
	}
	h := srv.Handler()

	// 1. Missing rights confirmation must fail.
	pngBytes := []byte("\x89PNG\r\n\x1a\nfake-png-content-for-test")
	fileSum := sha256.Sum256(pngBytes)
	fileHash := hex.EncodeToString(fileSum[:])

	badReq := newMultipartMintRequest(t, "/api/mint/request", map[string]string{
		"title":            "Test Track",
		"creator":          "Creator A",
		"edition_count":    "10",
		"rights_confirmed": "false",
	}, "cover.png", "image/png", pngBytes)
	badResp := httptest.NewRecorder()
	h.ServeHTTP(badResp, badReq)
	if badResp.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 without rights confirmation, got %d: %s", badResp.Code, badResp.Body.String())
	}

	// 2. Valid mint request creates $5.00 (500 cents) Stripe test session.
	req := newMultipartMintRequest(t, "/api/mint/request", map[string]string{
		"title":            "Test Artwork",
		"description":      "Limited digital collectible.",
		"creator":          "Creator A",
		"edition_count":    "10",
		"hash":             fileHash,
		"rights_confirmed": "true",
	}, "cover.png", "image/png", pngBytes)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("mint request failed %d: %s", rec.Code, rec.Body.String())
	}
	if stripeMock.lastPrice != 500 {
		t.Fatalf("expected 500 cents ($5.00), got %d", stripeMock.lastPrice)
	}

	var reqOut struct {
		SessionID string `json:"session_id"`
		ItemID    string `json:"item_id"`
		Hash      string `json:"hash"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &reqOut); err != nil {
		t.Fatal(err)
	}

	// 3. Deliver Stripe checkout.session.completed webhook.
	whPayload, _ := json.Marshal(map[string]any{
		"type": "checkout.session.completed",
		"data": map[string]any{
			"object": map[string]any{
				"id":             reqOut.SessionID,
				"payment_status": "paid",
				"payment_intent": "pi_test_123",
				"metadata": map[string]string{
					"kind":    "synthos_mint",
					"item_id": reqOut.ItemID,
					"hash":    reqOut.Hash,
				},
			},
		},
	})
	whReq := httptest.NewRequest(http.MethodPost, "/api/stripe/webhook", bytes.NewReader(whPayload))
	whReq.Header.Set("Stripe-Signature", signStripeWebhook(whPayload, whSecret, time.Now().Unix()))
	whRec := httptest.NewRecorder()
	h.ServeHTTP(whRec, whReq)
	if whRec.Code != http.StatusOK {
		t.Fatalf("webhook failed %d: %s", whRec.Code, whRec.Body.String())
	}

	// 4. Poll mint session -> status=minted.
	sessRec := httptest.NewRecorder()
	h.ServeHTTP(sessRec, httptest.NewRequest(http.MethodGet, "/api/mint/session/"+reqOut.SessionID, nil))
	if sessRec.Code != http.StatusOK {
		t.Fatalf("session get failed %d", sessRec.Code)
	}
	var sessOut struct {
		Status string     `json:"status"`
		Mint   MintRecord `json:"mint"`
	}
	if err := json.Unmarshal(sessRec.Body.Bytes(), &sessOut); err != nil {
		t.Fatal(err)
	}
	if sessOut.Status != "minted" || sessOut.Mint.TxID == "" {
		t.Fatalf("expected minted session with tx_id, got %+v", sessOut)
	}

	// 5. Public item, media, and PDF certificate endpoints work.
	itemRec := httptest.NewRecorder()
	h.ServeHTTP(itemRec, httptest.NewRequest(http.MethodGet, "/api/mint/"+reqOut.ItemID, nil))
	if itemRec.Code != http.StatusOK {
		t.Fatalf("public item failed %d", itemRec.Code)
	}

	mediaRec := httptest.NewRecorder()
	h.ServeHTTP(mediaRec, httptest.NewRequest(http.MethodGet, "/api/mint/media/"+reqOut.ItemID, nil))
	if mediaRec.Code != http.StatusOK || !bytes.Equal(mediaRec.Body.Bytes(), pngBytes) {
		t.Fatalf("media mismatch code=%d len=%d", mediaRec.Code, mediaRec.Body.Len())
	}

	certRec := httptest.NewRecorder()
	h.ServeHTTP(certRec, httptest.NewRequest(http.MethodGet, "/api/mint/certificate/"+reqOut.ItemID, nil))
	if certRec.Code != http.StatusOK || !strings.HasPrefix(certRec.Body.String(), "%PDF-") {
		t.Fatalf("expected PDF certificate, got code=%d", certRec.Code)
	}

	// 6. Verify page endpoints (/api/proof/<hash> and /api/verify) accept minted items.
	proofRec := httptest.NewRecorder()
	h.ServeHTTP(proofRec, httptest.NewRequest(http.MethodGet, "/api/proof/"+reqOut.Hash, nil))
	if proofRec.Code != http.StatusOK {
		t.Fatalf("expected /api/proof/<hash> to find minted item, got %d", proofRec.Code)
	}

	verifyRec := httptest.NewRecorder()
	h.ServeHTTP(verifyRec, httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/verify?tx_id=%s&hash=%s", sessOut.Mint.TxID, reqOut.Hash), nil))
	if verifyRec.Code != http.StatusOK {
		t.Fatalf("verify failed %d", verifyRec.Code)
	}
	var verOut struct {
		Match bool   `json:"match"`
		Kind  string `json:"kind"`
	}
	if err := json.Unmarshal(verifyRec.Body.Bytes(), &verOut); err != nil || !verOut.Match || verOut.Kind != "synthos_mint" {
		t.Fatalf("expected match=true kind=synthos_mint, got %s", verifyRec.Body.String())
	}

	// 7. Report item works publicly; Hide requires admin token.
	repReq := httptest.NewRequest(http.MethodPost, "/api/mint/"+reqOut.ItemID+"/report", strings.NewReader(`{"reason":"copyright"}`))
	repRec := httptest.NewRecorder()
	h.ServeHTTP(repRec, repReq)
	if repRec.Code != http.StatusOK {
		t.Fatalf("report failed %d", repRec.Code)
	}

	unauthHide := httptest.NewRequest(http.MethodPost, "/api/mint/"+reqOut.ItemID+"/hide", strings.NewReader(`{"hidden":true}`))
	unauthRec := httptest.NewRecorder()
	h.ServeHTTP(unauthRec, unauthHide)
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthenticated hide, got %d", unauthRec.Code)
	}

	authHide := httptest.NewRequest(http.MethodPost, "/api/mint/"+reqOut.ItemID+"/hide", strings.NewReader(`{"hidden":true}`))
	authHide.Header.Set("Authorization", "Bearer admin-secret-token")
	authRec := httptest.NewRecorder()
	h.ServeHTTP(authRec, authHide)
	if authRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for admin hide, got %d: %s", authRec.Code, authRec.Body.String())
	}

	hiddenItem := httptest.NewRecorder()
	h.ServeHTTP(hiddenItem, httptest.NewRequest(http.MethodGet, "/api/mint/"+reqOut.ItemID, nil))
	if hiddenItem.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for hidden item, got %d", hiddenItem.Code)
	}
}
