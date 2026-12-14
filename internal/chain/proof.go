package chain

import (
	"errors"
	"fmt"
	"regexp"
)

// ProofSinkAddress is the dedicated non-spending destination address for
// official SYNTHOS Proof™ timestamp transactions.
const ProofSinkAddress = Address("0x50524f4f46000000000000000000000000000000")

var sha256LowerHexRe = regexp.MustCompile(`^[0-9a-f]{64}$`)

// IsValidSHA256Hex reports whether s is a 64-character lowercase hex SHA-256 digest.
func IsValidSHA256Hex(s string) bool {
	return sha256LowerHexRe.MatchString(s)
}

// VerifyOfficialProofTx validates that a committed transaction is an official
// SYNTHOS Proof™ issued by the sealing service's published address.
func VerifyOfficialProofTx(tx Tx, execCode uint32, sealerAddr, proofAddr Address, expectedHash string) error {
	if execCode != 0 {
		return fmt.Errorf("proof tx failed on-chain with code %d", execCode)
	}
	if err := tx.Verify(); err != nil {
		return fmt.Errorf("invalid tx signature or fields: %w", err)
	}
	if sealerAddr == "" || tx.From != sealerAddr {
		return fmt.Errorf("unauthorized proof sender: got %q, want %q", tx.From, sealerAddr)
	}
	if proofAddr == "" || tx.To != proofAddr {
		return fmt.Errorf("invalid proof destination: got %q, want %q", tx.To, proofAddr)
	}

	meta := make(map[string]string, len(tx.Metadata))
	for _, kv := range tx.Metadata {
		meta[kv.Key] = kv.Value
	}
	if meta["type"] != "synthos_proof" {
		return fmt.Errorf("invalid metadata type %q", meta["type"])
	}
	if meta["v"] != "1" {
		return fmt.Errorf("unsupported proof version %q", meta["v"])
	}
	hash := meta["hash"]
	if !sha256LowerHexRe.MatchString(hash) {
		return errors.New("metadata hash must be 64 lowercase hex characters")
	}
	if expectedHash != "" && hash != expectedHash {
		return fmt.Errorf("hash mismatch: got %s, want %s", hash, expectedHash)
	}
	return nil
}
