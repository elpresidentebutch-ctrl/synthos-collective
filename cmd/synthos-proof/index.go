package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// UntitledDocumentTitle is displayed on certificates and verification responses
// for legacy proofs that were sealed before document titles were recorded.
const UntitledDocumentTitle = "Untitled document"

// ProofRecord stores the on-chain receipt and optional off-chain document
// metadata for a sealed SHA-256 fingerprint.
type ProofRecord struct {
	Hash         string `json:"hash"`
	TxID         string `json:"tx_id"`
	Height       int64  `json:"height"`
	BlockTimeUTC string `json:"block_time_utc"`
	ChainID      string `json:"chain_id"`
	Sealer       string `json:"sealer"`
	Title        string `json:"title,omitempty"`
	Description  string `json:"description,omitempty"`
	FileName     string `json:"file_name,omitempty"`
}

// DisplayTitle returns the trimmed document title, or UntitledDocumentTitle for
// proofs without a title.
func (r ProofRecord) DisplayTitle() string {
	if t := strings.TrimSpace(r.Title); t != "" {
		return t
	}
	return UntitledDocumentTitle
}

// WithDisplayTitle returns a copy of r with Title populated with
// UntitledDocumentTitle if no title is stored.
func (r ProofRecord) WithDisplayTitle() ProofRecord {
	r.Title = r.DisplayTitle()
	return r
}

// ProofIndex is a persistent, thread-safe local lookup index mapping SHA-256
// hex fingerprints to their on-chain proof receipts.
type ProofIndex struct {
	mu      sync.RWMutex
	path    string
	records map[string]ProofRecord
}

// NewProofIndex loads an existing JSON index from path or initializes an empty one.
func NewProofIndex(path string) (*ProofIndex, error) {
	idx := &ProofIndex{
		path:    path,
		records: make(map[string]ProofRecord),
	}
	if path == "" {
		return idx, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return idx, nil
		}
		return nil, err
	}
	if len(data) == 0 {
		return idx, nil
	}
	if err := json.Unmarshal(data, &idx.records); err != nil {
		return nil, err
	}
	if idx.records == nil {
		idx.records = make(map[string]ProofRecord)
	}
	return idx, nil
}

// Get returns the stored ProofRecord for hash, if present.
func (idx *ProofIndex) Get(hash string) (ProofRecord, bool) {
	idx.mu.RLock()
	defer idx.mu.RUnlock()
	rec, ok := idx.records[hash]
	return rec, ok
}

// GetByTxID returns the stored ProofRecord matching txID (case-insensitive, with
// or without 0x prefix), if present.
func (idx *ProofIndex) GetByTxID(txID string) (ProofRecord, bool) {
	want := normalizeTxID(txID)
	if want == "" {
		return ProofRecord{}, false
	}
	idx.mu.RLock()
	defer idx.mu.RUnlock()
	for _, rec := range idx.records {
		if normalizeTxID(rec.TxID) == want {
			return rec, true
		}
	}
	return ProofRecord{}, false
}

// Put stores rec under rec.Hash and persists the index atomically to disk.
func (idx *ProofIndex) Put(rec ProofRecord) error {
	idx.mu.Lock()
	defer idx.mu.Unlock()
	idx.records[rec.Hash] = rec
	if idx.path == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(idx.path), 0o750); err != nil {
		return err
	}
	data, err := json.MarshalIndent(idx.records, "", "  ")
	if err != nil {
		return err
	}
	tmp := idx.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, idx.path)
}
