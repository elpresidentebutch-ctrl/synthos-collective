package chain

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
)

// MintSinkAddress is the dedicated non-spending destination address for
// official SYNTHOS Mint™ collectible transactions.
const MintSinkAddress = Address("0x4d494e5400000000000000000000000000000000")

const (
	MaxMintEditionCount = 100
	MaxMintTitleBytes   = 120
	MaxMintCreatorBytes = 100
	MaxMintOwnerBytes   = 100
)

var mintIDRe = regexp.MustCompile(`^[a-zA-Z0-9_-]{4,64}$`)

// IsValidMintID reports whether s is a safe item or collection identifier.
func IsValidMintID(s string) bool {
	return mintIDRe.MatchString(s)
}

// MintMetadata holds the on-chain metadata fields for a SYNTHOS Mint™ tx.
type MintMetadata struct {
	CollectionID  string
	ItemID        string
	EditionNumber int
	EditionCount  int
	Creator       string
	Owner         string
	Hash          string
	Title         string
	MetaHash      string
}

// ValidateMintMetadata checks that m is well-formed and fits within chain metadata limits.
func ValidateMintMetadata(m MintMetadata) error {
	if !IsValidMintID(m.CollectionID) {
		return errors.New("collection_id must be 4-64 alphanumeric/dash/underscore characters")
	}
	if !IsValidMintID(m.ItemID) {
		return errors.New("item_id must be 4-64 alphanumeric/dash/underscore characters")
	}
	if m.EditionCount < 1 || m.EditionCount > MaxMintEditionCount {
		return fmt.Errorf("edition_count must be between 1 and %d", MaxMintEditionCount)
	}
	if m.EditionNumber < 1 || m.EditionNumber > m.EditionCount {
		return errors.New("edition_number must be between 1 and edition_count")
	}
	if len(m.Creator) == 0 || len(m.Creator) > MaxMintCreatorBytes {
		return fmt.Errorf("creator must be 1-%d bytes", MaxMintCreatorBytes)
	}
	if len(m.Owner) == 0 || len(m.Owner) > MaxMintOwnerBytes {
		return fmt.Errorf("owner must be 1-%d bytes", MaxMintOwnerBytes)
	}
	if len(m.Title) == 0 || len(m.Title) > MaxMintTitleBytes {
		return fmt.Errorf("title must be 1-%d bytes", MaxMintTitleBytes)
	}
	if !IsValidSHA256Hex(m.Hash) {
		return errors.New("hash must be 64 lowercase hex characters")
	}
	if !IsValidSHA256Hex(m.MetaHash) {
		return errors.New("meta_hash must be 64 lowercase hex characters")
	}
	return nil
}

// MintMetadataPairs returns sorted KeyValuePair entries for a SYNTHOS Mint™ transaction.
func MintMetadataPairs(m MintMetadata) []KeyValuePair {
	return []KeyValuePair{
		{Key: "collection_id", Value: m.CollectionID},
		{Key: "creator", Value: m.Creator},
		{Key: "edition_count", Value: strconv.Itoa(m.EditionCount)},
		{Key: "edition_number", Value: strconv.Itoa(m.EditionNumber)},
		{Key: "hash", Value: m.Hash},
		{Key: "item_id", Value: m.ItemID},
		{Key: "meta_hash", Value: m.MetaHash},
		{Key: "owner", Value: m.Owner},
		{Key: "title", Value: m.Title},
		{Key: "type", Value: "synthos_mint"},
		{Key: "v", Value: "1"},
	}
}

// VerifyOfficialMintTx validates that a committed transaction is an official
// SYNTHOS Mint™ record issued by the sealing service's published address.
func VerifyOfficialMintTx(tx Tx, execCode uint32, sealerAddr, mintAddr Address, expectedHash string) (map[string]string, error) {
	if execCode != 0 {
		return nil, fmt.Errorf("mint tx failed on-chain with code %d", execCode)
	}
	if err := tx.Verify(); err != nil {
		return nil, fmt.Errorf("invalid tx signature or fields: %w", err)
	}
	if sealerAddr == "" || tx.From != sealerAddr {
		return nil, fmt.Errorf("unauthorized mint sender: got %q, want %q", tx.From, sealerAddr)
	}
	if mintAddr == "" || tx.To != mintAddr {
		return nil, fmt.Errorf("invalid mint destination: got %q, want %q", tx.To, mintAddr)
	}

	meta := make(map[string]string, len(tx.Metadata))
	for _, kv := range tx.Metadata {
		meta[kv.Key] = kv.Value
	}
	if meta["type"] != "synthos_mint" {
		return nil, fmt.Errorf("invalid metadata type %q", meta["type"])
	}
	if meta["v"] != "1" {
		return nil, fmt.Errorf("unsupported mint version %q", meta["v"])
	}
	if !IsValidMintID(meta["item_id"]) {
		return nil, errors.New("missing or invalid metadata item_id")
	}
	if !IsValidSHA256Hex(meta["hash"]) {
		return nil, errors.New("metadata hash must be 64 lowercase hex characters")
	}
	if !IsValidSHA256Hex(meta["meta_hash"]) {
		return nil, errors.New("metadata meta_hash must be 64 lowercase hex characters")
	}
	if expectedHash != "" && meta["hash"] != expectedHash {
		return nil, fmt.Errorf("hash mismatch: got %s, want %s", meta["hash"], expectedHash)
	}
	return meta, nil
}
