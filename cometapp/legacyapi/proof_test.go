package legacyapi

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"

	"synthos-collective/internal/chain"
)

func TestVerifyOfficialProofTx(t *testing.T) {
	sealer := newWallet(t)
	attacker := newWallet(t)
	proofAddr := chain.Address("0x50524f4f46000000000000000000000000000000")

	sum := sha256.Sum256([]byte("official document"))
	docHash := hex.EncodeToString(sum[:])

	validTx := sealer.tx(t, proofAddr, 0, 1, 10, map[string]string{
		"type": "synthos_proof",
		"hash": docHash,
		"v":    "1",
	})
	if err := VerifyOfficialProofTx(validTx, 0, sealer.addr, proofAddr, docHash); err != nil {
		t.Fatalf("expected valid official proof to pass, got: %v", err)
	}

	// Forged proof from another sender targeting the same PROOF address and hash MUST fail
	forgedTx := attacker.tx(t, proofAddr, 0, 1, 10, map[string]string{
		"type": "synthos_proof",
		"hash": docHash,
		"v":    "1",
	})
	if err := VerifyOfficialProofTx(forgedTx, 0, sealer.addr, proofAddr, docHash); err == nil {
		t.Fatal("expected forged proof from unauthorized sender to FAIL official verification")
	}

	// Non-zero execution code must fail
	if err := VerifyOfficialProofTx(validTx, 1, sealer.addr, proofAddr, docHash); err == nil {
		t.Fatal("expected non-zero execCode to fail")
	}

	// Wrong destination address must fail
	wrongTo := sealer.tx(t, attacker.addr, 1, 1, 10, map[string]string{
		"type": "synthos_proof",
		"hash": docHash,
		"v":    "1",
	})
	if err := VerifyOfficialProofTx(wrongTo, 0, sealer.addr, proofAddr, docHash); err == nil {
		t.Fatal("expected wrong destination address to fail")
	}

	// Uppercase hash must fail (requires 64 lowercase hex)
	upperHash := sealer.tx(t, proofAddr, 2, 1, 10, map[string]string{
		"type": "synthos_proof",
		"hash": strings.ToUpper(docHash),
		"v":    "1",
	})
	if err := VerifyOfficialProofTx(upperHash, 0, sealer.addr, proofAddr, ""); err == nil {
		t.Fatal("expected uppercase hash to fail")
	}

	// Wrong version must fail
	wrongVer := sealer.tx(t, proofAddr, 3, 1, 10, map[string]string{
		"type": "synthos_proof",
		"hash": docHash,
		"v":    "2",
	})
	if err := VerifyOfficialProofTx(wrongVer, 0, sealer.addr, proofAddr, docHash); err == nil {
		t.Fatal("expected wrong version to fail")
	}
}
