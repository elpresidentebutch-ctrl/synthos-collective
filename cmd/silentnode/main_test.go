package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"synthos-collective/internal/wallet"
)

func TestLoadOrCreateNodeKey_AutoCreates12WordWallet(t *testing.T) {
	tmp := t.TempDir()
	prevKeyPath := cliKeyPath
	prevPayout := cliPayoutAddress
	prevNodeID := cliNodeID
	t.Cleanup(func() {
		cliKeyPath = prevKeyPath
		cliPayoutAddress = prevPayout
		cliNodeID = prevNodeID
	})

	cliKeyPath = filepath.Join(tmp, "silent-node-key.json")
	cliPayoutAddress = ""
	cliNodeID = ""

	key, _, created, mnemonic, recPath, err := loadOrCreateNodeKey()
	if err != nil {
		t.Fatalf("loadOrCreateNodeKey failed: %v", err)
	}
	if !created {
		t.Fatalf("expected created=true on first run")
	}
	if !strings.HasPrefix(key.PayoutAddress, "0x") || len(key.PayoutAddress) != 42 {
		t.Fatalf("expected valid 0x payout address, got %q", key.PayoutAddress)
	}

	words := strings.Fields(mnemonic)
	if len(words) != 12 {
		t.Fatalf("expected 12-word mnemonic, got %d words", len(words))
	}

	w, err := wallet.FromMnemonic(mnemonic, "")
	if err != nil {
		t.Fatalf("FromMnemonic failed: %v", err)
	}
	derivedAddr, err := w.Address()
	if err != nil {
		t.Fatalf("Address failed: %v", err)
	}
	if string(derivedAddr) != key.PayoutAddress {
		t.Fatalf("derived address %s != payout address %s", derivedAddr, key.PayoutAddress)
	}

	recBody, err := os.ReadFile(recPath)
	if err != nil {
		t.Fatalf("expected recovery sheet at %s: %v", recPath, err)
	}
	if !strings.Contains(string(recBody), key.PayoutAddress) || !strings.Contains(string(recBody), words[0]) {
		t.Fatalf("recovery sheet missing address or mnemonic words")
	}

	// Second load must preserve the same NodeID and PayoutAddress without regenerating
	key2, _, created2, mnemonic2, _, err := loadOrCreateNodeKey()
	if err != nil {
		t.Fatalf("second loadOrCreateNodeKey failed: %v", err)
	}
	if created2 {
		t.Fatalf("expected created=false on second run")
	}
	if mnemonic2 != "" {
		t.Fatalf("expected no new mnemonic on second run, got %q", mnemonic2)
	}
	if key2.NodeID != key.NodeID || key2.PayoutAddress != key.PayoutAddress {
		t.Fatalf("expected preserved identity/wallet, got (%s, %s) vs (%s, %s)", key2.NodeID, key2.PayoutAddress, key.NodeID, key.PayoutAddress)
	}
}
