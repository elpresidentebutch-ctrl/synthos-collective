package chain

import (
	"crypto/ed25519"
	"strings"
	"testing"

	"synthos-collective/internal/crypto"
)

func TestAddressFromPublicKey_Deterministic(t *testing.T) {
	pub := make(ed25519.PublicKey, ed25519.PublicKeySize)
	for i := range pub {
		pub[i] = byte(i)
	}
	a1 := AddressFromPublicKey(pub)
	a2 := AddressFromPublicKey(pub)
	if a1 != a2 {
		t.Fatalf("address not deterministic: %q vs %q", a1, a2)
	}
	if len(string(a1)) < 42 { // 0x + 40 hex
		t.Fatalf("unexpected address format: %q", a1)
	}
}

func TestTx_SignVerifyRoundTrip(t *testing.T) {
	kp, err := crypto.NewKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	pubHex := crypto.PublicKeyHex(kp.Public)
	from := AddressFromPublicKey(kp.Public)

	tx := Tx{
		ChainID:   1,
		From:      from,
		To:        Address("0x" + "11"),
		Amount:    100,
		Fee:       1,
		Nonce:     0,
		PublicKey: pubHex,
	}
	if err := tx.Sign(kp.Private); err != nil {
		t.Fatal(err)
	}
	if tx.ID == "" || tx.Signature == "" {
		t.Fatal("expected ID and signature")
	}
	if err := tx.Verify(); err != nil {
		t.Fatal(err)
	}
}

func TestTx_Verify_FromMismatch(t *testing.T) {
	kp, err := crypto.NewKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	other, err := crypto.NewKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	tx := Tx{
		ChainID:   1,
		From:      AddressFromPublicKey(other.Public),
		To:        Address("0x22"),
		Amount:    1,
		Fee:       1,
		Nonce:     0,
		PublicKey: crypto.PublicKeyHex(kp.Public),
	}
	if err := tx.Sign(kp.Private); err != ErrTxFromMismatch {
		t.Fatalf("expected ErrTxFromMismatch, got %v", err)
	}
}

func TestTx_Verify_Invalid(t *testing.T) {
	tx := Tx{From: "0x1", To: "0x2", Amount: 0}
	if err := tx.Verify(); err == nil {
		t.Fatal("expected error for zero amount")
	}
}

func TestApplyTx_SelfTransferHeightGated(t *testing.T) {
	kp, err := crypto.NewKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	addr := AddressFromPublicKey(kp.Public)
	pubHex := crypto.PublicKeyHex(kp.Public)

	// Below activation height: preserves historical behavior (amount dropped on writeback)
	stBefore := NewState()
	stBefore.Set(addr, Account{
		Balance: 1000,
		Assets:  map[string]uint64{"TOKEN": 500},
		Nonce:   0,
	})
	txBefore := Tx{
		ChainID:   1,
		From:      addr,
		To:        addr,
		Amount:    250,
		Fee:       10,
		Nonce:     0,
		PublicKey: pubHex,
	}
	if err := txBefore.Sign(kp.Private); err != nil {
		t.Fatal(err)
	}
	if err := ApplyTransaction(stBefore, txBefore, TxContext{Height: uint64(SelfTransferFixActivationHeight - 1)}); err != nil {
		t.Fatalf("pre-activation self-transfer failed: %v", err)
	}
	gotBefore := stBefore.Get(addr)
	if gotBefore.Balance != 740 {
		t.Fatalf("pre-activation balance = %d, want 740 (old - amount - fee)", gotBefore.Balance)
	}

	// At/above activation height: SYN self-transfer leaves old(1000) - fee(10) = 990
	stAfter := NewState()
	stAfter.Set(addr, Account{
		Balance: 1000,
		Assets:  map[string]uint64{"TOKEN": 500},
		Nonce:   0,
	})
	txAfter := Tx{
		ChainID:   1,
		From:      addr,
		To:        addr,
		Amount:    250,
		Fee:       10,
		Nonce:     0,
		PublicKey: pubHex,
	}
	if err := txAfter.Sign(kp.Private); err != nil {
		t.Fatal(err)
	}
	if err := ApplyTransaction(stAfter, txAfter, TxContext{Height: uint64(SelfTransferFixActivationHeight)}); err != nil {
		t.Fatalf("post-activation SYN self-transfer failed: %v", err)
	}
	gotAfter := stAfter.Get(addr)
	if gotAfter.Balance != 990 {
		t.Fatalf("post-activation SYN self-transfer balance = %d, want 990", gotAfter.Balance)
	}
	if gotAfter.Nonce != 1 {
		t.Fatalf("post-activation SYN self-transfer nonce = %d, want 1", gotAfter.Nonce)
	}

	// At/above activation height: custom asset self-transfer leaves balance = 990 - fee(10) = 980, asset = 500
	assetTx := Tx{
		ChainID:   1,
		From:      addr,
		To:        addr,
		Amount:    200,
		Fee:       10,
		Nonce:     1,
		PublicKey: pubHex,
		AssetID:   "TOKEN",
	}
	if err := assetTx.Sign(kp.Private); err != nil {
		t.Fatal(err)
	}
	if err := ApplyTransaction(stAfter, assetTx, TxContext{Height: uint64(SelfTransferFixActivationHeight)}); err != nil {
		t.Fatalf("post-activation asset self-transfer failed: %v", err)
	}
	gotAfter = stAfter.Get(addr)
	if gotAfter.Balance != 980 {
		t.Fatalf("post-activation asset self-transfer balance = %d, want 980", gotAfter.Balance)
	}
	if gotAfter.Assets["TOKEN"] != 500 {
		t.Fatalf("post-activation asset self-transfer TOKEN = %d, want 500", gotAfter.Assets["TOKEN"])
	}
	if gotAfter.Nonce != 2 {
		t.Fatalf("post-activation asset self-transfer nonce = %d, want 2", gotAfter.Nonce)
	}
}

func TestApplyTransaction_MetadataLimitsHeightGated(t *testing.T) {
	kp, err := crypto.NewKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	addr := AddressFromPublicKey(kp.Public)
	pubHex := crypto.PublicKeyHex(kp.Public)
	to := Address("0x2222222222222222222222222222222222222222")

	makeSigned := func(nonce uint64, md []KeyValuePair) Tx {
		tx := Tx{
			ChainID:   1,
			From:      addr,
			To:        to,
			Amount:    1,
			Fee:       10,
			Nonce:     nonce,
			PublicKey: pubHex,
			Metadata:  md,
		}
		if err := tx.Sign(kp.Private); err != nil {
			t.Fatal(err)
		}
		return tx
	}

	oversizedVal := []KeyValuePair{{Key: "blob", Value: strings.Repeat("a", MaxMetadataValueBytes+1)}}

	// Below activation height: oversized metadata is allowed
	stBefore := NewState()
	stBefore.Set(addr, Account{Balance: 1000, Assets: map[string]uint64{}})
	if err := ApplyTransaction(stBefore, makeSigned(0, oversizedVal), TxContext{Height: uint64(MetadataLimitActivationHeight - 1)}); err != nil {
		t.Fatalf("pre-activation oversized metadata should be allowed, got: %v", err)
	}

	// At activation height: oversized value, oversized key, >16 entries, and >4KB total are rejected
	stAfter := NewState()
	stAfter.Set(addr, Account{Balance: 1000, Assets: map[string]uint64{}})
	ctxAfter := TxContext{Height: uint64(MetadataLimitActivationHeight)}

	if err := ApplyTransaction(stAfter, makeSigned(0, oversizedVal), ctxAfter); err == nil {
		t.Fatal("expected error for metadata value > 512 bytes")
	}
	oversizedKey := []KeyValuePair{{Key: strings.Repeat("k", MaxMetadataKeyBytes+1), Value: "v"}}
	if err := ApplyTransaction(stAfter, makeSigned(0, oversizedKey), ctxAfter); err == nil {
		t.Fatal("expected error for metadata key > 64 bytes")
	}
	tooMany := make([]KeyValuePair, MaxMetadataEntries+1)
	for i := range tooMany {
		tooMany[i] = KeyValuePair{Key: "k", Value: "v"}
	}
	if err := ApplyTransaction(stAfter, makeSigned(0, tooMany), ctxAfter); err == nil {
		t.Fatal("expected error for metadata > 16 entries")
	}
	tooBigTotal := make([]KeyValuePair, 9) // 9 * (2 + 500) = 4518 > 4096
	for i := range tooBigTotal {
		tooBigTotal[i] = KeyValuePair{Key: "k1", Value: strings.Repeat("b", 500)}
	}
	if err := ApplyTransaction(stAfter, makeSigned(0, tooBigTotal), ctxAfter); err == nil {
		t.Fatal("expected error for total metadata > 4096 bytes")
	}

	// Valid synthos_proof metadata passes at activation height
	validProof := []KeyValuePair{
		{Key: "type", Value: "synthos_proof"},
		{Key: "hash", Value: strings.Repeat("a", 64)},
		{Key: "v", Value: "1"},
	}
	if err := ApplyTransaction(stAfter, makeSigned(0, validProof), ctxAfter); err != nil {
		t.Fatalf("valid proof metadata failed at activation height: %v", err)
	}
}
