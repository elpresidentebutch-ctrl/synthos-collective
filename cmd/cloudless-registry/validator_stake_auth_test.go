package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"synthos-collective/internal/chain"
)

func TestValidatorStakeRequiresOwnershipSignaturesOrAdminSecret(t *testing.T) {
	nodePub, nodePriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	opPub, opPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	opAddr := string(chain.AddressFromPublicKey(opPub))

	s := &server{
		secret: "test-admin-secret",
		state: registryState{
			Peers: map[string]peer{
				"syn-stake-test": {
					Name:      "syn-stake-test",
					PublicKey: hex.EncodeToString(nodePub),
					Role:      "validator_candidate",
				},
			},
			Mailbox:             map[string][]mailboxMessage{},
			EarlyAccessPayments: map[string]earlyAccessPaymentIntent{
				"intent-1": {
					ID:             "intent-1",
					SynthosAddress: opAddr,
					SynAmount:      validatorMinimumBondSYN,
					Status:         "syn_allocated",
				},
			},
		},
	}

	// 1. Unsigned request must be rejected with 401 and must not mutate peer.
	unsignedBody, _ := json.Marshal(map[string]any{
		"node_id":          "syn-stake-test",
		"operator_address": opAddr,
		"bond_amount_syn":  validatorMinimumBondSYN,
	})
	req := httptest.NewRequest(http.MethodPost, "/api/validators/stake", bytes.NewReader(unsignedBody))
	rec := httptest.NewRecorder()
	s.handleAPIValidatorStake(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unsigned stake request, got %d (%s)", rec.Code, rec.Body.String())
	}
	s.mu.RLock()
	p := s.state.Peers["syn-stake-test"]
	s.mu.RUnlock()
	if p.ValidatorApproved || p.Role == "validator" || p.BondedSYN != 0 {
		t.Fatalf("unsigned stake request mutated peer state: %+v", p)
	}

	// 2. Properly signed request from both operator and node must succeed.
	ts := time.Now().UTC().Format(time.RFC3339)
	nonce := "stake-nonce-1"
	msg := canonicalValidatorStakeMessage("syn-stake-test", opAddr, validatorMinimumBondSYN, ts, nonce)
	signedBody, _ := json.Marshal(map[string]any{
		"node_id":             "syn-stake-test",
		"operator_address":    opAddr,
		"bond_amount_syn":     validatorMinimumBondSYN,
		"operator_public_key": hex.EncodeToString(opPub),
		"operator_signature":  hex.EncodeToString(ed25519.Sign(opPriv, msg)),
		"node_signature":      hex.EncodeToString(ed25519.Sign(nodePriv, msg)),
		"timestamp":           ts,
		"nonce":               nonce,
	})
	req2 := httptest.NewRequest(http.MethodPost, "/api/validators/stake", bytes.NewReader(signedBody))
	rec2 := httptest.NewRecorder()
	s.handleAPIValidatorStake(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("expected 200 for dual-signed stake request, got %d (%s)", rec2.Code, rec2.Body.String())
	}
	s.mu.RLock()
	p2 := s.state.Peers["syn-stake-test"]
	s.mu.RUnlock()
	if !p2.ValidatorApproved || p2.Role != "validator" || p2.BondedSYN != validatorMinimumBondSYN {
		t.Fatalf("expected validator promotion after dual-signed stake, got %+v", p2)
	}
}

func TestRegisterRejectsEmptySynPrefixAndHeartbeatRejectsBogusState(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s := &server{
		secret: "test-admin-secret",
		state: registryState{
			Peers: map[string]peer{
				"syn-validnode01": {
					Name:      "syn-validnode01",
					PublicKey: hex.EncodeToString(pub),
					Role:      "validator_candidate",
				},
			},
			Mailbox:             map[string][]mailboxMessage{},
			EarlyAccessPayments: map[string]earlyAccessPaymentIntent{},
		},
	}

	// 1. Registering "syn-" must fail with 400.
	regBody, _ := json.Marshal(map[string]any{
		"node_id":    "syn-",
		"public_key": hex.EncodeToString(pub),
	})
	regReq := httptest.NewRequest(http.MethodPost, "/api/nodes/register", bytes.NewReader(regBody))
	regRec := httptest.NewRecorder()
	s.handleAPINodeRegister(regRec, regReq)
	if regRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for empty syn- node_id, got %d (%s)", regRec.Code, regRec.Body.String())
	}

	// 2. Heartbeat with height=2 and non-hex "probe-state" must fail with 400.
	ts := time.Now().UTC().Format(time.RFC3339)
	nonce := "0000001798113000000-00000001"
	msg := canonicalHeartbeatMessage("syn-validnode01", 2, "probe-tip", "probe-state", ts, nonce)
	hbBody, _ := json.Marshal(map[string]any{
		"node_id":    "syn-validnode01",
		"height":     2,
		"tip":        "probe-tip",
		"state_root": "probe-state",
		"timestamp":  ts,
		"nonce":      nonce,
		"signature":  hex.EncodeToString(ed25519.Sign(priv, msg)),
	})
	hbReq := httptest.NewRequest(http.MethodPost, "/api/nodes/heartbeat", bytes.NewReader(hbBody))
	hbRec := httptest.NewRecorder()
	s.handleAPINodeHeartbeat(hbRec, hbReq)
	if hbRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for bogus probe-state heartbeat, got %d (%s)", hbRec.Code, hbRec.Body.String())
	}
}
