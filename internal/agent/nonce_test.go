package agent

import (
	"encoding/hex"
	"testing"
)

func TestRandomNonce(t *testing.T) {
	a := randomNonce()
	b := randomNonce()
	if len(a) != 32 {
		t.Fatalf("nonce length = %d, want 32 hex chars", len(a))
	}
	if _, err := hex.DecodeString(a); err != nil {
		t.Fatalf("nonce not valid hex: %v", err)
	}
	if a == b {
		t.Fatalf("expected distinct random nonces, got %q twice", a)
	}
}
