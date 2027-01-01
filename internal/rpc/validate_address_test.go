package rpc

import "testing"

func TestValidateAddress(t *testing.T) {
	valid := "0x0123456789abcdef0123456789abcdef01234567"
	if err := validateAddress(valid); err != nil {
		t.Fatalf("expected valid address, got error: %v", err)
	}
	for _, bad := range []string{
		"",
		"0123456789abcdef0123456789abcdef01234567",
		"0x1234",
		"0xzzzz456789abcdef0123456789abcdef01234567",
		"0x0123456789abcdef0123456789abcdef0123456700",
	} {
		if err := validateAddress(bad); err == nil {
			t.Errorf("expected error for invalid address %q, got nil", bad)
		}
	}
}
