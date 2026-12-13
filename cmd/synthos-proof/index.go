package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
)

// ProofRecord stores the on-chain receipt for a sealed SHA-256 fingerprint.
type ProofRecord struct {
	Hash         string `json:"hash"`
	TxID         string `json:"tx_id"`
	Height       int64  `json:"height"`
	BlockTimeUTC string `json:"block_time_utc"`
	ChainID      string `json:"chain_id"`
	Sealer       string `json:"sealer"`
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
