package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-pdf/fpdf"
	"github.com/skip2/go-qrcode"

	"synthos-collective/internal/chain"
)

const (
	defaultMintPriceCents int64 = 500 // $5.00 flat
	defaultCollectionID         = "synthos-v1"
	maxImageBytes         int64 = 15 << 20  // 15 MB
	maxAudioBytes         int64 = 50 << 20  // 50 MB
	maxVideoBytes         int64 = 100 << 20 // 100 MB
	maxDescriptionBytes         = 2000
	mintDisclaimerText          = "SYNTHOS Mint™ records a digital collectible on the SYNTHOS blockchain. Not a legal notary or legal title."
)

// MintRecord stores the full off-chain and on-chain receipt for a minted collectible.
type MintRecord struct {
	ItemID        string `json:"item_id"`
	CollectionID  string `json:"collection_id"`
	Title         string `json:"title"`
	Description   string `json:"description"`
	Creator       string `json:"creator"`
	Owner         string `json:"owner"`
	EditionNumber int    `json:"edition_number"`
	EditionCount  int    `json:"edition_count"`
	MediaType     string `json:"media_type"` // "image", "audio", "video"
	MimeType      string `json:"mime_type"`
	FileExt       string `json:"file_ext"`
	FileSize      int64  `json:"file_size"`
	Hash          string `json:"hash"`
	MetaHash      string `json:"meta_hash"`
	TxID          string `json:"tx_id"`
	Height        int64  `json:"height"`
	BlockTimeUTC  string `json:"block_time_utc"`
	ChainID       string `json:"chain_id"`
	Sealer        string `json:"sealer"`
	Hidden        bool   `json:"hidden,omitempty"`
	CreatedAt     string `json:"created_at"`
}

// MintReport records a user's report on a public minted item.
type MintReport struct {
	ItemID    string `json:"item_id"`
	Reason    string `json:"reason"`
	CreatedAt string `json:"created_at"`
}

// PendingMint holds staged metadata before Stripe webhook confirmation.
type PendingMint struct {
	SessionID     string `json:"session_id"`
	ItemID        string `json:"item_id"`
	CollectionID  string `json:"collection_id"`
	Title         string `json:"title"`
	Description   string `json:"description"`
	Creator       string `json:"creator"`
	EditionCount  int    `json:"edition_count"`
	MediaType     string `json:"media_type"`
	MimeType      string `json:"mime_type"`
	FileExt       string `json:"file_ext"`
	FileSize      int64  `json:"file_size"`
	Hash          string `json:"hash"`
	MetaHash      string `json:"meta_hash"`
	Status        string `json:"status"` // "pending", "minted", "refunded"
	TestMode      bool   `json:"test_mode,omitempty"`
	PaymentIntent string `json:"payment_intent,omitempty"`
	RefundID      string `json:"refund_id,omitempty"`
	Error         string `json:"error,omitempty"`
	UpdatedAt     string `json:"updated_at"`
}

// MintStore persists minted collectibles, pending mint sessions, reports, and media files.
type MintStore struct {
	mu       sync.RWMutex
	dir      string
	items    map[string]MintRecord
	pending  map[string]PendingMint
	reports  []MintReport
	byTxID   map[string]string // tx_id -> item_id
	byHash   map[string]string // hash -> item_id
}

// NewMintStore initializes or loads MintStore from dir (empty dir = in-memory only for tests).
func NewMintStore(dir string) (*MintStore, error) {
	ms := &MintStore{
		dir:     dir,
		items:   make(map[string]MintRecord),
		pending: make(map[string]PendingMint),
		byTxID:  make(map[string]string),
		byHash:  make(map[string]string),
	}
	if dir == "" {
		return ms, nil
	}
	for _, sub := range []string{"staging", "media"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o750); err != nil {
			return nil, err
		}
	}
	if err := loadJSONFile(filepath.Join(dir, "mints.json"), &ms.items); err != nil {
		return nil, err
	}
	if err := loadJSONFile(filepath.Join(dir, "pending_mints.json"), &ms.pending); err != nil {
		return nil, err
	}
	if err := loadJSONFile(filepath.Join(dir, "reports.json"), &ms.reports); err != nil {
		return nil, err
	}
	for id, rec := range ms.items {
		if rec.TxID != "" {
			ms.byTxID[strings.ToLower(rec.TxID)] = id
		}
		if rec.Hash != "" {
			ms.byHash[rec.Hash] = id
		}
	}
	return ms, nil
}

func loadJSONFile(path string, dst any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if len(b) == 0 {
		return nil
	}
	return json.Unmarshal(b, dst)
}

func saveJSONFile(path string, v any) error {
	if path == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return err
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func (ms *MintStore) GetItem(id string) (MintRecord, bool) {
	ms.mu.RLock()
	defer ms.mu.RUnlock()
	rec, ok := ms.items[id]
	return rec, ok
}

func (ms *MintStore) GetByTxID(txID string) (MintRecord, bool) {
	ms.mu.RLock()
	defer ms.mu.RUnlock()
	id, ok := ms.byTxID[strings.ToLower(strings.TrimSpace(txID))]
	if !ok {
		return MintRecord{}, false
	}
	rec, ok := ms.items[id]
	return rec, ok
}

func (ms *MintStore) GetByHash(hash string) (MintRecord, bool) {
	ms.mu.RLock()
	defer ms.mu.RUnlock()
	id, ok := ms.byHash[strings.ToLower(strings.TrimSpace(hash))]
	if !ok {
		return MintRecord{}, false
	}
	rec, ok := ms.items[id]
	return rec, ok
}

func (ms *MintStore) PutItem(rec MintRecord) error {
	ms.mu.Lock()
	defer ms.mu.Unlock()
	ms.items[rec.ItemID] = rec
	if rec.TxID != "" {
		ms.byTxID[strings.ToLower(rec.TxID)] = rec.ItemID
	}
	if rec.Hash != "" {
		ms.byHash[rec.Hash] = rec.ItemID
	}
	if ms.dir == "" {
		return nil
	}
	return saveJSONFile(filepath.Join(ms.dir, "mints.json"), ms.items)
}

func (ms *MintStore) GetPending(sessionID string) (PendingMint, bool) {
	ms.mu.RLock()
	defer ms.mu.RUnlock()
	p, ok := ms.pending[sessionID]
	return p, ok
}

func (ms *MintStore) PutPending(p PendingMint) error {
	ms.mu.Lock()
	defer ms.mu.Unlock()
	ms.pending[p.SessionID] = p
	if ms.dir == "" {
		return nil
	}
	return saveJSONFile(filepath.Join(ms.dir, "pending_mints.json"), ms.pending)
}

func (ms *MintStore) AddReport(rep MintReport) error {
	ms.mu.Lock()
	defer ms.mu.Unlock()
	ms.reports = append(ms.reports, rep)
	if ms.dir == "" {
		return nil
	}
	return saveJSONFile(filepath.Join(ms.dir, "reports.json"), ms.reports)
}

func (ms *MintStore) CountTestMinted() int {
	ms.mu.RLock()
	defer ms.mu.RUnlock()
	n := 0
	for _, p := range ms.pending {
		if p.TestMode && p.Status == "minted" {
			n++
		}
	}
	return n
}

func (ms *MintStore) stagingPath(itemID, ext string) string {
	if ms.dir == "" {
		return ""
	}
	return filepath.Join(ms.dir, "staging", filepath.Base(itemID)+ext)
}

func (ms *MintStore) mediaPath(itemID, ext string) string {
	if ms.dir == "" {
		return ""
	}
	return filepath.Join(ms.dir, "media", filepath.Base(itemID)+ext)
}

func (ms *MintStore) PromoteMedia(itemID, ext string) error {
	if ms.dir == "" {
		return nil
	}
	src := ms.stagingPath(itemID, ext)
	dst := ms.mediaPath(itemID, ext)
	if _, err := os.Stat(dst); err == nil {
		return nil
	}
	return os.Rename(src, dst)
}

type mediaSpec struct {
	MediaType string
	Ext       string
	MaxBytes  int64
}

var allowedMintMedia = map[string]mediaSpec{
	"image/png":       {MediaType: "image", Ext: ".png", MaxBytes: maxImageBytes},
	"image/jpeg":      {MediaType: "image", Ext: ".jpg", MaxBytes: maxImageBytes},
	"image/webp":      {MediaType: "image", Ext: ".webp", MaxBytes: maxImageBytes},
	"image/gif":       {MediaType: "image", Ext: ".gif", MaxBytes: maxImageBytes},
	"audio/mpeg":      {MediaType: "audio", Ext: ".mp3", MaxBytes: maxAudioBytes},
	"audio/mp3":       {MediaType: "audio", Ext: ".mp3", MaxBytes: maxAudioBytes},
	"audio/wav":       {MediaType: "audio", Ext: ".wav", MaxBytes: maxAudioBytes},
	"audio/x-wav":     {MediaType: "audio", Ext: ".wav", MaxBytes: maxAudioBytes},
	"audio/flac":      {MediaType: "audio", Ext: ".flac", MaxBytes: maxAudioBytes},
	"audio/ogg":       {MediaType: "audio", Ext: ".ogg", MaxBytes: maxAudioBytes},
	"audio/mp4":       {MediaType: "audio", Ext: ".m4a", MaxBytes: maxAudioBytes},
	"video/mp4":       {MediaType: "video", Ext: ".mp4", MaxBytes: maxVideoBytes},
	"video/webm":      {MediaType: "video", Ext: ".webm", MaxBytes: maxVideoBytes},
	"video/quicktime": {MediaType: "video", Ext: ".mov", MaxBytes: maxVideoBytes},
}

func newMintItemID() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "mint-" + hex.EncodeToString(b), nil
}

func computeMetaHash(collectionID, itemID, title, description, creator string, editionCount int, mediaType, mimeType, fileHash string) string {
	payload, _ := json.Marshal(struct {
		CollectionID string `json:"collection_id"`
		ItemID       string `json:"item_id"`
		Title        string `json:"title"`
		Description  string `json:"description"`
		Creator      string `json:"creator"`
		EditionCount int    `json:"edition_count"`
		MediaType    string `json:"media_type"`
		MimeType     string `json:"mime_type"`
		Hash         string `json:"hash"`
	}{
		CollectionID: collectionID,
		ItemID:       itemID,
		Title:        title,
		Description:  description,
		Creator:      creator,
		EditionCount: editionCount,
		MediaType:    mediaType,
		MimeType:     mimeType,
		Hash:         fileHash,
	})
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:])
}

func (s *Server) mintStripeClient() MintStripeClient {
	if s.MintStripe != nil {
		return s.MintStripe
	}
	if ms, ok := s.Stripe.(MintStripeClient); ok {
		return ms
	}
	return nil
}

func (s *Server) mintPriceCents() int64 {
	if s.MintPriceCents > 0 {
		return s.MintPriceCents
	}
	return defaultMintPriceCents
}

func (s *Server) handleMintRequest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.Mints == nil {
		writeError(w, http.StatusServiceUnavailable, "minting is not configured")
		return
	}
	msClient := s.mintStripeClient()
	if msClient == nil {
		writeError(w, http.StatusServiceUnavailable, "public minting is disabled until Stripe is configured")
		return
	}
	if msClient.IsTestMode() {
		if !s.TestCheckoutEnabled {
			writeError(w, http.StatusServiceUnavailable, "test checkout is currently disabled")
			return
		}
		if s.Mints.CountTestMinted() >= maxTestModeSeals {
			writeError(w, http.StatusServiceUnavailable, "test-mode mint limit reached")
			return
		}
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxVideoBytes+(2<<20))
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		writeError(w, http.StatusBadRequest, "invalid or oversized upload (max 100 MB)")
		return
	}

	title := strings.TrimSpace(r.FormValue("title"))
	description := strings.TrimSpace(r.FormValue("description"))
	creator := strings.TrimSpace(r.FormValue("creator"))
	clientHash := strings.TrimSpace(strings.ToLower(r.FormValue("hash")))
	rightsConfirmed := strings.TrimSpace(r.FormValue("rights_confirmed")) == "true"
	edCount, err := strconv.Atoi(strings.TrimSpace(r.FormValue("edition_count")))
	if err != nil || edCount < 1 || edCount > chain.MaxMintEditionCount {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("edition_count must be between 1 and %d", chain.MaxMintEditionCount))
		return
	}
	if !rightsConfirmed {
		writeError(w, http.StatusBadRequest, "rights confirmation checkbox is required")
		return
	}
	if len(title) == 0 || len(title) > chain.MaxMintTitleBytes {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("title must be 1-%d characters", chain.MaxMintTitleBytes))
		return
	}
	if len(creator) == 0 || len(creator) > chain.MaxMintCreatorBytes {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("creator must be 1-%d characters", chain.MaxMintCreatorBytes))
		return
	}
	if len(description) > maxDescriptionBytes {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("description must be at most %d characters", maxDescriptionBytes))
		return
	}
	if clientHash != "" && !chain.IsValidSHA256Hex(clientHash) {
		writeError(w, http.StatusBadRequest, "hash must be 64 lowercase hex characters")
		return
	}

	file, hdr, err := r.FormFile("file")
	if err != nil {
		writeError(w, http.StatusBadRequest, "media file is required")
		return
	}
	defer file.Close()

	// Detect content type from header + first 512 bytes.
	sniffBuf := make([]byte, 512)
	n, err := io.ReadFull(file, sniffBuf)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		writeError(w, http.StatusBadRequest, "failed to read uploaded file")
		return
	}
	sniffBuf = sniffBuf[:n]
	mimeType := strings.ToLower(strings.TrimSpace(strings.Split(hdr.Header.Get("Content-Type"), ";")[0]))
	spec, ok := allowedMintMedia[mimeType]
	if !ok {
		detected := strings.ToLower(strings.TrimSpace(strings.Split(http.DetectContentType(sniffBuf), ";")[0]))
		spec, ok = allowedMintMedia[detected]
		if ok {
			mimeType = detected
		}
	}
	if !ok {
		writeError(w, http.StatusBadRequest, "unsupported file type; upload PNG, JPG, WEBP, GIF, MP3, WAV, FLAC, OGG, M4A, MP4, WEBM, or MOV")
		return
	}

	itemID, err := newMintItemID()
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to allocate item id")
		return
	}

	var outFile *os.File
	stagePath := s.Mints.stagingPath(itemID, spec.Ext)
	if stagePath != "" {
		outFile, err = os.OpenFile(stagePath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "failed to stage media file")
			return
		}
	}

	hasher := sha256.New()
	var totalSize int64
	copyChunk := func(p []byte) error {
		totalSize += int64(len(p))
		if totalSize > spec.MaxBytes {
			return fmt.Errorf("file exceeds max %d MB for %s", spec.MaxBytes>>20, spec.MediaType)
		}
		_, _ = hasher.Write(p)
		if outFile != nil {
			if _, wErr := outFile.Write(p); wErr != nil {
				return wErr
			}
		}
		return nil
	}
	if err := copyChunk(sniffBuf); err != nil {
		if outFile != nil {
			_ = outFile.Close()
			_ = os.Remove(stagePath)
		}
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	buf := make([]byte, 32*1024)
	for {
		nr, rErr := file.Read(buf)
		if nr > 0 {
			if cErr := copyChunk(buf[:nr]); cErr != nil {
				if outFile != nil {
					_ = outFile.Close()
					_ = os.Remove(stagePath)
				}
				writeError(w, http.StatusBadRequest, cErr.Error())
				return
			}
		}
		if errors.Is(rErr, io.EOF) {
			break
		}
		if rErr != nil {
			if outFile != nil {
				_ = outFile.Close()
				_ = os.Remove(stagePath)
			}
			writeError(w, http.StatusBadRequest, "error reading upload")
			return
		}
	}
	if outFile != nil {
		_ = outFile.Close()
	}

	computedHash := hex.EncodeToString(hasher.Sum(nil))
	if clientHash != "" && clientHash != computedHash {
		if stagePath != "" {
			_ = os.Remove(stagePath)
		}
		writeError(w, http.StatusBadRequest, "uploaded file SHA-256 does not match browser fingerprint")
		return
	}

	if s.Client != nil && s.SealerAddr != "" {
		bal, bErr := s.Client.AccountBalance(r.Context(), s.SealerAddr)
		if bErr != nil || bal < s.minBalance() {
			if stagePath != "" {
				_ = os.Remove(stagePath)
			}
			writeError(w, http.StatusServiceUnavailable, "temporarily unavailable")
			return
		}
	}

	metaHash := computeMetaHash(defaultCollectionID, itemID, title, description, creator, edCount, spec.MediaType, mimeType, computedHash)
	successURL := s.siteURL() + "/mint/success?session_id={CHECKOUT_SESSION_ID}"
	cancelURL := s.siteURL() + "/mint"

	sess, err := msClient.CreateMintCheckoutSession(r.Context(), s.mintPriceCents(), itemID, computedHash, title, successURL, cancelURL)
	if err != nil {
		if stagePath != "" {
			_ = os.Remove(stagePath)
		}
		if s.Logger != nil {
			s.Logger.Printf("mint stripe checkout error: %v", err)
		}
		writeError(w, http.StatusBadGateway, "unable to start checkout session")
		return
	}

	if err := s.Mints.PutPending(PendingMint{
		SessionID:    sess.SessionID,
		ItemID:       itemID,
		CollectionID: defaultCollectionID,
		Title:        title,
		Description:  description,
		Creator:      creator,
		EditionCount: edCount,
		MediaType:    spec.MediaType,
		MimeType:     mimeType,
		FileExt:      spec.Ext,
		FileSize:     totalSize,
		Hash:         computedHash,
		MetaHash:     metaHash,
		Status:       "pending",
		TestMode:     msClient.IsTestMode(),
		UpdatedAt:    time.Now().UTC().Format(time.RFC3339),
	}); err != nil {
		writeError(w, http.StatusInternalServerError, "failed to persist mint session")
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"session_id":   sess.SessionID,
		"item_id":      itemID,
		"hash":         computedHash,
		"checkout_url": sess.CheckoutURL,
		"test_mode":    msClient.IsTestMode(),
	})
}

func (s *Server) handleMintStripeWebhook(w http.ResponseWriter, r *http.Request, sessionID, piID string) {
	if s.Mints == nil {
		writeError(w, http.StatusServiceUnavailable, "mint store not configured")
		return
	}
	msClient := s.mintStripeClient()
	if msClient == nil {
		writeError(w, http.StatusServiceUnavailable, "mint stripe not configured")
		return
	}

	s.sessionMu.Lock()
	defer s.sessionMu.Unlock()

	pending, ok := s.Mints.GetPending(sessionID)
	if !ok {
		writeError(w, http.StatusBadRequest, "unknown mint session")
		return
	}
	if pending.Status == "minted" || pending.Status == "refunded" {
		writeJSON(w, http.StatusOK, map[string]any{"received": true, "status": pending.Status})
		return
	}

	if msClient.IsTestMode() {
		if !s.TestCheckoutEnabled || s.Mints.CountTestMinted() >= maxTestModeSeals {
			refundID, _ := msClient.RefundPaymentIntent(r.Context(), piID)
			pending.Status = "refunded"
			pending.PaymentIntent = piID
			pending.RefundID = refundID
			pending.Error = "test-mode minting disabled or limit reached"
			pending.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
			_ = s.Mints.PutPending(pending)
			writeJSON(w, http.StatusOK, map[string]any{"received": true, "status": "refunded"})
			return
		}
	}

	meta := chain.MintMetadata{
		CollectionID:  pending.CollectionID,
		ItemID:        pending.ItemID,
		EditionNumber: 1,
		EditionCount:  pending.EditionCount,
		Creator:       pending.Creator,
		Owner:         pending.Creator,
		Hash:          pending.Hash,
		Title:         pending.Title,
		MetaHash:      pending.MetaHash,
	}

	receipt, mintErr := s.mintWithRetry(r.Context(), meta, 3)
	if mintErr == nil {
		if err := s.Mints.PromoteMedia(pending.ItemID, pending.FileExt); err != nil && s.Logger != nil {
			s.Logger.Printf("promote media error item=%s: %v", pending.ItemID, err)
		}
		rec := MintRecord{
			ItemID:        pending.ItemID,
			CollectionID:  pending.CollectionID,
			Title:         pending.Title,
			Description:   pending.Description,
			Creator:       pending.Creator,
			Owner:         pending.Creator,
			EditionNumber: 1,
			EditionCount:  pending.EditionCount,
			MediaType:     pending.MediaType,
			MimeType:      pending.MimeType,
			FileExt:       pending.FileExt,
			FileSize:      pending.FileSize,
			Hash:          pending.Hash,
			MetaHash:      pending.MetaHash,
			TxID:          receipt.TxID,
			Height:        receipt.Height,
			BlockTimeUTC:  receipt.BlockTimeUTC,
			ChainID:       receipt.ChainID,
			Sealer:        receipt.Sealer,
			CreatedAt:     time.Now().UTC().Format(time.RFC3339),
		}
		_ = s.Mints.PutItem(rec)
		pending.Status = "minted"
		pending.PaymentIntent = piID
		pending.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
		_ = s.Mints.PutPending(pending)
		writeJSON(w, http.StatusOK, map[string]any{"received": true, "status": "minted", "item_id": pending.ItemID})
		return
	}

	if s.Logger != nil {
		s.Logger.Printf("mint failed for session=%s (%v); issuing automatic refund", sessionID, mintErr)
	}
	refundID, refErr := msClient.RefundPaymentIntent(r.Context(), piID)
	errMsg := mintErr.Error()
	if refErr != nil {
		errMsg = fmt.Sprintf("mint failed (%v); refund failed (%v)", mintErr, refErr)
	}
	pending.Status = "refunded"
	pending.PaymentIntent = piID
	pending.RefundID = refundID
	pending.Error = errMsg
	pending.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	_ = s.Mints.PutPending(pending)
	writeJSON(w, http.StatusOK, map[string]any{"received": true, "status": "refunded"})
}

func (s *Server) mintWithRetry(ctx context.Context, meta chain.MintMetadata, attempts int) (MintChainReceipt, error) {
	if attempts < 1 {
		attempts = 1
	}
	var lastErr error
	for i := 0; i < attempts; i++ {
		s.sealMu.Lock()
		rec, err := s.Sealer.Mint(ctx, meta)
		s.sealMu.Unlock()
		if err == nil {
			return rec, nil
		}
		lastErr = err
		if i < attempts-1 {
			select {
			case <-ctx.Done():
				return MintChainReceipt{}, ctx.Err()
			case <-time.After(500 * time.Millisecond):
			}
		}
	}
	return MintChainReceipt{}, lastErr
}

func (s *Server) handleMintSession(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.Mints == nil {
		writeError(w, http.StatusNotFound, "session not found")
		return
	}
	sessionID := strings.TrimSpace(strings.TrimPrefix(r.URL.Path, "/api/mint/session/"))
	if sessionID == "" || strings.Contains(sessionID, "/") {
		writeError(w, http.StatusBadRequest, "invalid session_id")
		return
	}
	pending, ok := s.Mints.GetPending(sessionID)
	if !ok {
		writeError(w, http.StatusNotFound, "session not found")
		return
	}
	resp := map[string]any{
		"session_id": pending.SessionID,
		"item_id":    pending.ItemID,
		"hash":       pending.Hash,
		"status":     pending.Status,
		"refund_id":  pending.RefundID,
		"error":      pending.Error,
	}
	if pending.Status == "minted" {
		if rec, ok := s.Mints.GetItem(pending.ItemID); ok {
			resp["mint"] = rec
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleMintItemOrAction(w http.ResponseWriter, r *http.Request) {
	if s.Mints == nil {
		writeError(w, http.StatusNotFound, "mint not found")
		return
	}
	tail := strings.TrimPrefix(r.URL.Path, "/api/mint/")
	parts := strings.Split(strings.Trim(tail, "/"), "/")
	if len(parts) == 0 || !chain.IsValidMintID(parts[0]) {
		writeError(w, http.StatusBadRequest, "invalid item id")
		return
	}
	itemID := parts[0]

	if len(parts) == 1 {
		if r.Method != http.MethodGet {
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		rec, ok := s.Mints.GetItem(itemID)
		if !ok || rec.Hidden {
			writeError(w, http.StatusNotFound, "collectible not found")
			return
		}
		writeJSON(w, http.StatusOK, rec)
		return
	}

	if len(parts) == 2 && parts[1] == "report" {
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		if _, ok := s.Mints.GetItem(itemID); !ok {
			writeError(w, http.StatusNotFound, "collectible not found")
			return
		}
		var req struct {
			Reason string `json:"reason"`
		}
		body, _ := io.ReadAll(io.LimitReader(r.Body, 2048))
		_ = json.Unmarshal(body, &req)
		reason := strings.TrimSpace(req.Reason)
		if reason == "" {
			reason = "user_reported"
		}
		if len(reason) > 500 {
			reason = reason[:500]
		}
		_ = s.Mints.AddReport(MintReport{
			ItemID:    itemID,
			Reason:    reason,
			CreatedAt: time.Now().UTC().Format(time.RFC3339),
		})
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "item_id": itemID})
		return
	}

	if len(parts) == 2 && parts[1] == "hide" {
		if r.Method != http.MethodPost {
			writeError(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
		if s.Authorizer == nil {
			writeError(w, http.StatusUnauthorized, "admin authorizer not configured")
			return
		}
		if err := s.Authorizer.AuthorizeSeal(r); err != nil {
			writeError(w, http.StatusUnauthorized, err.Error())
			return
		}
		rec, ok := s.Mints.GetItem(itemID)
		if !ok {
			writeError(w, http.StatusNotFound, "collectible not found")
			return
		}
		var req struct {
			Hidden *bool `json:"hidden"`
		}
		body, _ := io.ReadAll(io.LimitReader(r.Body, 1024))
		_ = json.Unmarshal(body, &req)
		if req.Hidden != nil {
			rec.Hidden = *req.Hidden
		} else {
			rec.Hidden = !rec.Hidden
		}
		if err := s.Mints.PutItem(rec); err != nil {
			writeError(w, http.StatusInternalServerError, "failed to update item")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "item_id": itemID, "hidden": rec.Hidden})
		return
	}

	writeError(w, http.StatusNotFound, "not found")
}

func (s *Server) handleMintMedia(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.Mints == nil {
		writeError(w, http.StatusNotFound, "media not found")
		return
	}
	itemID := strings.TrimSpace(strings.TrimPrefix(r.URL.Path, "/api/mint/media/"))
	if !chain.IsValidMintID(itemID) {
		writeError(w, http.StatusBadRequest, "invalid item id")
		return
	}
	rec, ok := s.Mints.GetItem(itemID)
	if !ok || rec.Hidden {
		writeError(w, http.StatusNotFound, "media not found")
		return
	}
	p := s.Mints.mediaPath(rec.ItemID, rec.FileExt)
	if p == "" {
		writeError(w, http.StatusNotFound, "media file unavailable")
		return
	}
	w.Header().Set("Content-Type", rec.MimeType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	http.ServeFile(w, r, p)
}

func (s *Server) handleMintCertificate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.Mints == nil {
		writeError(w, http.StatusNotFound, "collectible not found")
		return
	}
	itemID := strings.TrimSpace(strings.TrimPrefix(r.URL.Path, "/api/mint/certificate/"))
	if !chain.IsValidMintID(itemID) {
		writeError(w, http.StatusBadRequest, "invalid item id")
		return
	}
	rec, ok := s.Mints.GetItem(itemID)
	if !ok || rec.Hidden {
		writeError(w, http.StatusNotFound, "collectible not found")
		return
	}
	pdfBytes, err := GenerateMintCertificatePDF(rec)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to generate certificate: "+err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/pdf")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="synthos-mint-%s.pdf"`, rec.ItemID))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(pdfBytes)
}

// GenerateMintCertificatePDF renders a branded SYNTHOS Mint™ PDF certificate with QR code.
func GenerateMintCertificatePDF(rec MintRecord) ([]byte, error) {
	verifyURL := fmt.Sprintf("%s?tx=%s&hash=%s", verifyBaseURL, rec.TxID, rec.Hash)
	itemURL := fmt.Sprintf("https://ishamwilliamsblockchains.com/mint/%s", rec.ItemID)
	qrPNG, err := qrcode.Encode(verifyURL, qrcode.Medium, 256)
	if err != nil {
		return nil, fmt.Errorf("generate qr code: %w", err)
	}

	pdf := fpdf.New("P", "mm", "A4", "")
	pdf.SetMargins(18, 18, 18)
	pdf.AddPage()

	tr := pdf.UnicodeTranslatorFromDescriptor("")

	// Top accent bar
	pdf.SetFillColor(18, 28, 48)
	pdf.Rect(0, 0, 210, 32, "F")

	pdf.SetTextColor(255, 255, 255)
	pdf.SetFont("Helvetica", "B", 20)
	pdf.SetXY(18, 9)
	pdf.CellFormat(174, 9, tr("SYNTHOS Mint™"), "", 1, "L", false, 0, "")

	pdf.SetFont("Helvetica", "", 10)
	pdf.SetX(18)
	pdf.CellFormat(174, 6, tr("Digital Collectible Certificate — SYNTHOS Collective™"), "", 1, "L", false, 0, "")

	pdf.Ln(12)

	pdf.SetTextColor(20, 28, 40)
	pdf.SetFont("Helvetica", "B", 12)
	pdf.CellFormat(174, 8, tr("Collectible & On-Chain Record"), "", 1, "L", false, 0, "")
	pdf.SetDrawColor(200, 210, 225)
	pdf.Line(18, pdf.GetY(), 192, pdf.GetY())
	pdf.Ln(3)

	writeField := func(label, value string, mono bool) {
		pdf.SetFont("Helvetica", "B", 8.5)
		pdf.SetTextColor(90, 102, 120)
		pdf.CellFormat(174, 4.5, tr(label), "", 1, "L", false, 0, "")

		if mono {
			pdf.SetFont("Courier", "", 9)
		} else {
			pdf.SetFont("Helvetica", "", 10)
		}
		pdf.SetTextColor(18, 24, 34)
		pdf.MultiCell(174, 5, tr(value), "", "L", false)
		pdf.Ln(2)
	}

	writeField("Title", rec.Title, false)
	writeField("Creator", rec.Creator, false)
	writeField("Edition", fmt.Sprintf("Edition %d of %d", rec.EditionNumber, rec.EditionCount), false)
	writeField("Item ID", rec.ItemID, true)
	writeField("Public Item Page", itemURL, true)
	writeField("File Fingerprint (SHA-256)", rec.Hash, true)
	writeField("Transaction ID (tx_id)", rec.TxID, true)
	writeField("Block Height & Time (UTC)", fmt.Sprintf("%d  |  %s  |  %s", rec.Height, rec.BlockTimeUTC, rec.ChainID), false)

	pdf.Ln(2)

	qrY := pdf.GetY()
	pdf.RegisterImageOptionsReader("mint-verify-qr", fpdf.ImageOptions{ImageType: "PNG", ReadDpi: true}, bytes.NewReader(qrPNG))
	pdf.ImageOptions("mint-verify-qr", 18, qrY, 38, 38, false, fpdf.ImageOptions{ImageType: "PNG", ReadDpi: true}, 0, verifyURL)

	pdf.SetXY(62, qrY+3)
	pdf.SetFont("Helvetica", "B", 10)
	pdf.SetTextColor(18, 28, 48)
	pdf.CellFormat(130, 5.5, tr("Verify on SYNTHOS"), "", 1, "L", false, 0, "")

	pdf.SetX(62)
	pdf.SetFont("Helvetica", "", 8.5)
	pdf.SetTextColor(65, 75, 90)
	pdf.MultiCell(130, 4.5, tr("Scan the QR code or visit the link below to verify this collectible against the SYNTHOS blockchain:"), "", "L", false)

	pdf.SetX(62)
	pdf.SetFont("Courier", "", 7)
	pdf.SetTextColor(25, 80, 160)
	pdf.MultiCell(130, 4, tr(verifyURL), "", "L", false)

	pdf.SetY(262)
	pdf.SetDrawColor(210, 215, 225)
	pdf.Line(18, 258, 192, 258)
	pdf.SetFont("Helvetica", "I", 9)
	pdf.SetTextColor(80, 90, 105)
	pdf.MultiCell(174, 5, tr(mintDisclaimerText), "", "C", false)

	if rec.ChainID != mainnetChainID {
		pdf.SetFillColor(200, 35, 35)
		pdf.Rect(0, 32, 210, 8, "F")
		pdf.SetXY(18, 33)
		pdf.SetFont("Helvetica", "B", 10)
		pdf.SetTextColor(255, 255, 255)
		pdf.CellFormat(174, 6, tr(testnetWatermarkTxt), "", 0, "C", false, 0, "")

		pdf.SetAlpha(0.18, "Normal")
		pdf.SetFont("Helvetica", "B", 34)
		pdf.SetTextColor(200, 30, 30)
		pdf.TransformBegin()
		pdf.TransformRotate(32, 105, 155)
		pdf.SetXY(10, 148)
		pdf.CellFormat(190, 14, tr(testnetWatermarkTxt), "", 0, "C", false, 0, "")
		pdf.TransformEnd()
		pdf.SetAlpha(1.0, "Normal")
	}

	var out bytes.Buffer
	if err := pdf.Output(&out); err != nil {
		return nil, fmt.Errorf("render pdf: %w", err)
	}
	return out.Bytes(), nil
}
