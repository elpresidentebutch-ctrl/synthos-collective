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

	key, _, created, mnemonic, err := loadOrCreateNodeKey()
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

	// Ensure no plaintext recovery words file is written to disk
	if _, err := os.Stat(filepath.Join(tmp, "wallet-recovery-words.txt")); !os.IsNotExist(err) {
		t.Fatalf("plaintext wallet-recovery-words.txt must not be written to disk")
	}

	// Second load must preserve the same NodeID and PayoutAddress without regenerating
	key2, _, created2, mnemonic2, err := loadOrCreateNodeKey()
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

func TestRestoreWalletFromMnemonic_SetsNewPassword(t *testing.T) {
	tmp := t.TempDir()
	mnemonic, err := wallet.NewMnemonic(12)
	if err != nil {
		t.Fatalf("NewMnemonic failed: %v", err)
	}
	ksPath := filepath.Join(tmp, "wallet.keystore.json")
	nodeKeyPath := filepath.Join(tmp, "silent-node-key.json")

	// Reject short password
	if _, err := restoreWalletFromMnemonic(mnemonic, "short", ksPath, nodeKeyPath); err == nil {
		t.Fatalf("expected error for password shorter than 12 characters")
	}

	// Restore with valid 12-word phrase and new password
	addr, err := restoreWalletFromMnemonic(mnemonic, "new-strong-password-123", ksPath, nodeKeyPath)
	if err != nil {
		t.Fatalf("restoreWalletFromMnemonic failed: %v", err)
	}
	if !strings.HasPrefix(addr, "0x") || len(addr) != 42 {
		t.Fatalf("expected valid 0x address, got %q", addr)
	}

	// Verify keystore decrypts with the new password and matches address
	loaded, err := wallet.LoadKeystore(ksPath, "new-strong-password-123")
	if err != nil {
		t.Fatalf("LoadKeystore failed with new password: %v", err)
	}
	loadedAddr, err := loaded.Address()
	if err != nil {
		t.Fatalf("loaded.Address failed: %v", err)
	}
	if string(loadedAddr) != addr {
		t.Fatalf("restored address mismatch: %s != %s", loadedAddr, addr)
	}
}
