package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"synthos-collective/internal/chain"
)

// SealAuthorizer gates POST /api/seal.
// Step 1 uses AdminTokenAuthorizer.
// Step 3 (Stripe) will plug in a PaidSealAuthorizer implementing this interface
// (verifying a Stripe Checkout Session / PaymentIntent or paid API credit).
type SealAuthorizer interface {
	AuthorizeSeal(r *http.Request) error
}

// AdminTokenAuthorizer requires a server-side admin bearer token.
type AdminTokenAuthorizer struct {
	Token string
}

func (a AdminTokenAuthorizer) AuthorizeSeal(r *http.Request) error {
	if a.Token == "" {
		return fmt.Errorf("sealing is disabled: admin token not configured")
	}
	got := strings.TrimSpace(r.Header.Get("Authorization"))
	if strings.HasPrefix(strings.ToLower(got), "bearer ") {
		got = strings.TrimSpace(got[7:])
	} else {
		got = strings.TrimSpace(r.Header.Get("X-Admin-Token"))
	}
	if len(got) == 0 || subtle.ConstantTimeCompare([]byte(got), []byte(a.Token)) != 1 {
		return fmt.Errorf("unauthorized: valid admin token required")
	}
	return nil
}

// ipRateLimiter implements a simple per-IP token bucket.
type ipRateLimiter struct {
	mu      sync.Mutex
	buckets map[string]*tokenBucket
	rate    float64 // tokens per second
	burst   float64
}

type tokenBucket struct {
	tokens float64
	last   time.Time
}

func newIPRateLimiter(perMinute int, burst int) *ipRateLimiter {
	if perMinute <= 0 {
		return nil
	}
	if burst <= 0 {
		burst = 1
	}
	return &ipRateLimiter{
		buckets: make(map[string]*tokenBucket),
		rate:    float64(perMinute) / 60.0,
		burst:   float64(burst),
	}
}

func (l *ipRateLimiter) allow(ip string) bool {
	if l == nil {
		return true
	}
	now := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()

	if len(l.buckets) > 10000 {
		cutoff := now.Add(-10 * time.Minute)
		for k, b := range l.buckets {
			if b.last.Before(cutoff) {
				delete(l.buckets, k)
			}
		}
	}

	b, ok := l.buckets[ip]
	if !ok {
		l.buckets[ip] = &tokenBucket{tokens: l.burst - 1, last: now}
		return true
	}
	elapsed := now.Sub(b.last).Seconds()
	b.tokens += elapsed * l.rate
	if b.tokens > l.burst {
		b.tokens = l.burst
	}
	b.last = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

const (
	defaultMinSealerBalance uint64 = 50
	maxTestModeSeals        int    = 10
	maxFounderSealsPerDay   int    = 25

	maxTitleRunes       int = 120
	maxDescriptionRunes int = 300
	maxFileNameRunes    int = 255
	maxSealBodyBytes        = 8192
)

// DocumentMetadata holds optional off-chain document metadata linked to a proof.
// It is stored off-chain in the proof index and never written on-chain.
type DocumentMetadata struct {
	Title       string
	Description string
	FileName    string
}

type sealRequestBody struct {
	Hash             string `json:"hash"`
	Title            string `json:"title"`
	Description      string `json:"description"`
	FileName         string `json:"file_name"`
	FilenameAlt      string `json:"filename"`
	OriginalFileName string `json:"original_file_name"`
	Code             string `json:"code"`
}

func cleanSingleLine(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	prevSpace := false
	for _, r := range strings.TrimSpace(s) {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			if !prevSpace {
				b.WriteByte(' ')
				prevSpace = true
			}
			continue
		}
		b.WriteRune(r)
		prevSpace = false
	}
	return strings.TrimSpace(b.String())
}

func cleanMultiline(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	prevSpace := false
	for _, r := range strings.TrimSpace(s) {
		if r == '\r' || r == '\n' || r == '\t' || unicode.IsControl(r) || unicode.IsSpace(r) {
			if !prevSpace {
				b.WriteByte(' ')
				prevSpace = true
			}
			continue
		}
		b.WriteRune(r)
		prevSpace = false
	}
	return strings.TrimSpace(b.String())
}

func cleanFileName(s string) string {
	s = cleanSingleLine(s)
	if s == "" {
		return ""
	}
	// Strip any client-side directory paths (Windows or POSIX).
	s = strings.ReplaceAll(s, "\\", "/")
	s = path.Base(s)
	if s == "." || s == "/" {
		return ""
	}
	return s
}

func sanitizeDocumentMetadata(title, description, fileName string) (DocumentMetadata, error) {
	t := cleanSingleLine(title)
	if utf8.RuneCountInString(t) > maxTitleRunes {
		return DocumentMetadata{}, fmt.Errorf("title must be %d characters or fewer", maxTitleRunes)
	}
	d := cleanMultiline(description)
	if utf8.RuneCountInString(d) > maxDescriptionRunes {
		return DocumentMetadata{}, fmt.Errorf("description must be %d characters or fewer", maxDescriptionRunes)
	}
	f := cleanFileName(fileName)
	if utf8.RuneCountInString(f) > maxFileNameRunes {
		return DocumentMetadata{}, fmt.Errorf("file_name must be %d characters or fewer", maxFileNameRunes)
	}
	return DocumentMetadata{
		Title:       t,
		Description: d,
		FileName:    f,
	}, nil
}

func parseSealRequestWithCode(r *http.Request) (string, DocumentMetadata, string, error) {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxSealBodyBytes))
	if err != nil {
		return "", DocumentMetadata{}, "", fmt.Errorf("failed to read request body")
	}
	var req sealRequestBody
	if err := json.Unmarshal(body, &req); err != nil {
		return "", DocumentMetadata{}, "", fmt.Errorf("invalid JSON body")
	}
	if !chain.IsValidSHA256Hex(req.Hash) {
		return "", DocumentMetadata{}, "", fmt.Errorf("hash must be 64 lowercase hex characters")
	}
	fn := req.FileName
	if fn == "" {
		fn = req.FilenameAlt
	}
	if fn == "" {
		fn = req.OriginalFileName
	}
	meta, err := sanitizeDocumentMetadata(req.Title, req.Description, fn)
	if err != nil {
		return "", DocumentMetadata{}, "", err
	}
	return req.Hash, meta, req.Code, nil
}

func parseSealRequest(r *http.Request) (string, DocumentMetadata, error) {
	hash, meta, _, err := parseSealRequestWithCode(r)
	return hash, meta, err
}

func applyMetadata(rec *ProofRecord, meta DocumentMetadata) {
	rec.Title = meta.Title
	rec.Description = meta.Description
	rec.FileName = meta.FileName
}

// Server serves the SYNTHOS Proof™ HTTP API.
type Server struct {
	Client              ChainClient
	Sealer              *Sealer
	SealerAddr          chain.Address
	Index               *ProofIndex
	Sessions            *SessionStore
	Vouchers            *VoucherStore
	VoucherFailLimiter  *failedAttemptLimiter
	Now                 func() time.Time
	Authorizer          SealAuthorizer
	PaidAuthorizer      SealAuthorizer // Optional legacy hook
	FounderTokenSHA256  string
	FounderPassEnabled  bool
	MaxFounderPerDay    int
	Stripe              StripeClient
	StripeWebhookSecret string
	TestCheckoutEnabled bool
	SiteURL             string
	MinSealerBalance    uint64
	RateLimiter         *ipRateLimiter
	TrustProxy          bool
	Logger              *log.Logger
	ExpectedChainID     string

	sealMu         sync.Mutex
	sessionMu      sync.Mutex
	founderDayMu   sync.Mutex
	founderDay     string
	founderDayUsed int
}

// Handler returns the configured HTTP handler with CORS, rate limiting, and logging.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/health", s.handleHealth)
	mux.HandleFunc("/api/health", s.handleHealth)
	mux.HandleFunc("/api/seal", s.handleSeal)
	mux.HandleFunc("/api/founder-seal", s.handleFounderSeal)
	mux.HandleFunc("/api/voucher-seal", s.handleVoucherSeal)
	mux.HandleFunc("/api/request-seal", s.handleRequestSeal)
	mux.HandleFunc("/api/stripe/webhook", s.handleStripeWebhook)
	mux.HandleFunc("/api/session/", s.handleGetSession)
	mux.HandleFunc("/api/proof/", s.handleGetProof)
	mux.HandleFunc("/api/verify", s.handleVerify)
	mux.HandleFunc("/api/certificate/", s.handleCertificate)

	return s.withLogging(s.withCORS(s.withRateLimit(mux)))
}

func (s *Server) minBalance() uint64 {
	if s.MinSealerBalance > 0 {
		return s.MinSealerBalance
	}
	return defaultMinSealerBalance
}

func (s *Server) siteURL() string {
	if s.SiteURL != "" {
		return strings.TrimRight(s.SiteURL, "/")
	}
	return "https://ishamwilliamsblockchains.com"
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	chainID := s.ExpectedChainID
	var latestHeight int64
	var sealerBalance uint64
	ok := true

	if s.Client != nil {
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		if st, err := s.Client.Status(ctx); err == nil {
			if st.ChainID != "" {
				chainID = st.ChainID
			}
			latestHeight = st.Height
		} else {
			ok = false
		}
		if s.SealerAddr != "" {
			if bal, err := s.Client.AccountBalance(ctx, s.SealerAddr); err == nil {
				sealerBalance = bal
			} else {
				ok = false
			}
		}
	}
	lowBalance := sealerBalance < s.minBalance()
	stripeEnabled := s.Stripe != nil && s.StripeWebhookSecret != ""
	testMode := s.Stripe != nil && s.Stripe.IsTestMode()
	testSealsUsed := 0
	if s.Sessions != nil {
		testSealsUsed = s.Sessions.CountTestSealed()
	}

	status := http.StatusOK
	if !ok {
		status = http.StatusServiceUnavailable
	}
	writeJSON(w, status, map[string]any{
		"ok":                    ok,
		"chain_id":              chainID,
		"latest_height":         latestHeight,
		"sealer_balance_syn":    sealerBalance,
		"low_balance":           lowBalance,
		"stripe_enabled":        stripeEnabled,
		"test_mode":             testMode,
		"test_checkout_enabled": s.TestCheckoutEnabled,
		"test_seals_used":       testSealsUsed,
		"test_seals_limit":      maxTestModeSeals,
	})
}

func (s *Server) handleSeal(w http.ResponseWriter, r *http.Request) {
	s.sealWithAuthorizer(w, r, s.Authorizer, http.StatusUnauthorized)
}

func (s *Server) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Server) handleVoucherSeal(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.Vouchers == nil {
		writeError(w, http.StatusServiceUnavailable, "free voucher codes are disabled")
		return
	}

	now := s.now()
	ip := s.clientIP(r)
	if s.VoucherFailLimiter != nil && s.VoucherFailLimiter.isBlocked(ip, now) {
		writeError(w, http.StatusTooManyRequests, "too many invalid code attempts — please try again in an hour")
		return
	}

	hash, meta, bodyCode, err := parseSealRequestWithCode(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	rawCode := strings.TrimSpace(bodyCode)
	if rawCode == "" {
		rawCode = strings.TrimSpace(r.Header.Get("X-Voucher-Code"))
	}
	if rawCode == "" {
		auth := strings.TrimSpace(r.Header.Get("Authorization"))
		if strings.HasPrefix(strings.ToLower(auth), "bearer ") {
			rawCode = strings.TrimSpace(auth[7:])
		}
	}

	codeHash, voucherRec, rErr := s.Vouchers.Reserve(rawCode, now)
	if rErr != nil {
		switch rErr {
		case errVoucherNotFound:
			if s.VoucherFailLimiter != nil {
				s.VoucherFailLimiter.recordFailure(ip, now)
			}
			writeError(w, http.StatusUnauthorized, "invalid free code — please check the code and try again")
		case errVoucherUsed:
			writeError(w, http.StatusConflict, "this free code has already been used")
		case errVoucherRevoked:
			writeError(w, http.StatusGone, "this free code is no longer valid")
		case errVoucherExpired:
			writeError(w, http.StatusGone, "this free code has expired")
		case errVoucherReserved:
			writeError(w, http.StatusConflict, "this free code is currently being redeemed — please wait a moment")
		default:
			writeError(w, http.StatusBadRequest, rErr.Error())
		}
		return
	}

	markedUsed := false
	defer func() {
		if !markedUsed {
			s.Vouchers.Release(codeHash)
		}
	}()

	s.sealMu.Lock()
	if existing, ok := s.Index.Get(hash); ok {
		s.sealMu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{
			"already_sealed": true,
			"proof":          existing.WithDisplayTitle(),
		})
		return
	}

	rec, err := s.Sealer.Seal(r.Context(), hash)
	if err != nil {
		s.sealMu.Unlock()
		writeError(w, http.StatusBadGateway, "sealing failed — your code was not used, please try again")
		return
	}
	applyMetadata(&rec, meta)
	indexErr := s.Index.Put(rec)
	s.sealMu.Unlock()

	if markErr := s.Vouchers.MarkUsed(codeHash, rec.TxID, now); markErr != nil {
		if s.Logger != nil {
			s.Logger.Printf("voucher_mark_used_error batch=%s tx_id=%s err=%v", voucherRec.Batch, rec.TxID, markErr)
		}
	} else {
		markedUsed = true
	}

	if indexErr != nil {
		writeError(w, http.StatusInternalServerError, "sealed on-chain but failed to persist index: "+indexErr.Error())
		return
	}
	if s.Logger != nil {
		s.Logger.Printf("voucher_seal batch=%s hash=%s time=%s tx_id=%s", voucherRec.Batch, rec.Hash, rec.BlockTimeUTC, rec.TxID)
	}
	writeJSON(w, http.StatusOK, rec.WithDisplayTitle())
}

func (s *Server) handleFounderSeal(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !s.FounderPassEnabled || strings.TrimSpace(s.FounderTokenSHA256) == "" {
		writeError(w, http.StatusServiceUnavailable, "founder pass is disabled")
		return
	}

	got := strings.TrimSpace(r.Header.Get("Authorization"))
	if strings.HasPrefix(strings.ToLower(got), "bearer ") {
		got = strings.TrimSpace(got[7:])
	} else {
		got = strings.TrimSpace(r.Header.Get("X-Founder-Token"))
	}
	sum := sha256.Sum256([]byte(got))
	gotHex := hex.EncodeToString(sum[:])
	wantHex := strings.ToLower(strings.TrimSpace(s.FounderTokenSHA256))
	if len(got) == 0 || len(gotHex) != len(wantHex) || subtle.ConstantTimeCompare([]byte(gotHex), []byte(wantHex)) != 1 {
		writeError(w, http.StatusUnauthorized, "invalid founder code")
		return
	}

	hash, meta, err := parseSealRequest(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	s.sealMu.Lock()
	defer s.sealMu.Unlock()

	if existing, ok := s.Index.Get(hash); ok {
		writeJSON(w, http.StatusOK, existing.WithDisplayTitle())
		return
	}

	limit := s.MaxFounderPerDay
	if limit <= 0 {
		limit = maxFounderSealsPerDay
	}
	today := time.Now().UTC().Format("2006-01-02")
	s.founderDayMu.Lock()
	if s.founderDay != today {
		s.founderDay = today
		s.founderDayUsed = 0
	}
	if s.founderDayUsed >= limit {
		s.founderDayMu.Unlock()
		writeError(w, http.StatusTooManyRequests, fmt.Sprintf("daily founder seal limit (%d) reached", limit))
		return
	}
	s.founderDayUsed++
	s.founderDayMu.Unlock()

	rec, err := s.Sealer.Seal(r.Context(), hash)
	if err != nil {
		writeError(w, http.StatusBadGateway, "sealing failed: "+err.Error())
		return
	}
	applyMetadata(&rec, meta)
	if err := s.Index.Put(rec); err != nil {
		writeError(w, http.StatusInternalServerError, "sealed on-chain but failed to persist index: "+err.Error())
		return
	}
	if s.Logger != nil {
		s.Logger.Printf("founder_seal hash=%s time=%s tx_id=%s", rec.Hash, rec.BlockTimeUTC, rec.TxID)
	}
	writeJSON(w, http.StatusOK, rec.WithDisplayTitle())
}

// handleRequestSeal creates a Stripe Checkout Session for a $1 SYNTHOS Proof™ seal.
// If the hash is already sealed, it returns the existing proof with no charge.
func (s *Server) handleRequestSeal(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.Stripe == nil {
		writeError(w, http.StatusServiceUnavailable, "public sealing is disabled until Stripe is configured")
		return
	}
	if s.Stripe.IsTestMode() {
		if !s.TestCheckoutEnabled {
			writeError(w, http.StatusServiceUnavailable, "test checkout is currently disabled")
			return
		}
		if s.Sessions != nil && s.Sessions.CountTestSealed() >= maxTestModeSeals {
			writeError(w, http.StatusServiceUnavailable, "test-mode seal limit reached")
			return
		}
	}

	hash, meta, err := parseSealRequest(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	if existing, ok := s.Index.Get(hash); ok {
		writeJSON(w, http.StatusOK, map[string]any{
			"already_sealed": true,
			"proof":          existing.WithDisplayTitle(),
		})
		return
	}

	if s.Client != nil && s.SealerAddr != "" {
		bal, err := s.Client.AccountBalance(r.Context(), s.SealerAddr)
		if err != nil || bal < s.minBalance() {
			writeError(w, http.StatusServiceUnavailable, "temporarily unavailable")
			return
		}
	}

	successURL := s.siteURL() + "/prove/success?session_id={CHECKOUT_SESSION_ID}"
	cancelURL := s.siteURL() + "/prove"
	sess, err := s.Stripe.CreateCheckoutSession(r.Context(), hash, successURL, cancelURL)
	if err != nil {
		if s.Logger != nil {
			s.Logger.Printf("stripe checkout create error: %v", err)
		}
		writeError(w, http.StatusBadGateway, "unable to start checkout session")
		return
	}

	if s.Sessions != nil {
		_ = s.Sessions.Put(SessionRecord{
			SessionID:   sess.SessionID,
			Hash:        hash,
			Title:       meta.Title,
			Description: meta.Description,
			FileName:    meta.FileName,
			Status:      SessionStatusPending,
			TestMode:    s.Stripe.IsTestMode(),
			UpdatedAt:   time.Now().UTC().Format(time.RFC3339),
		})
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"already_sealed": false,
		"session_id":     sess.SessionID,
		"checkout_url":   sess.CheckoutURL,
		"test_mode":      s.Stripe.IsTestMode(),
	})
}

func (s *Server) handleStripeWebhook(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if s.Stripe == nil || s.StripeWebhookSecret == "" {
		writeError(w, http.StatusServiceUnavailable, "stripe webhook not configured")
		return
	}

	payload, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		writeError(w, http.StatusBadRequest, "failed to read webhook body")
		return
	}
	if err := VerifyStripeSignature(payload, r.Header.Get("Stripe-Signature"), s.StripeWebhookSecret, time.Now()); err != nil {
		writeError(w, http.StatusBadRequest, "invalid webhook signature")
		return
	}

	var evt struct {
		Type string `json:"type"`
		Data struct {
			Object struct {
				ID            string            `json:"id"`
				PaymentStatus string            `json:"payment_status"`
				PaymentIntent string            `json:"payment_intent"`
				Metadata      map[string]string `json:"metadata"`
			} `json:"object"`
		} `json:"data"`
	}
	if err := json.Unmarshal(payload, &evt); err != nil {
		writeError(w, http.StatusBadRequest, "invalid webhook JSON")
		return
	}

	if evt.Type != "checkout.session.completed" || evt.Data.Object.PaymentStatus != "paid" {
		writeJSON(w, http.StatusOK, map[string]any{"received": true})
		return
	}

	sessionID := evt.Data.Object.ID
	piID := evt.Data.Object.PaymentIntent
	hash := strings.TrimSpace(strings.ToLower(evt.Data.Object.Metadata["hash"]))
	if sessionID == "" || !chain.IsValidSHA256Hex(hash) {
		writeError(w, http.StatusBadRequest, "missing valid session id or metadata.hash")
		return
	}

	s.sessionMu.Lock()
	defer s.sessionMu.Unlock()

	var existingSess SessionRecord
	var hasSess bool
	if s.Sessions != nil {
		existingSess, hasSess = s.Sessions.Get(sessionID)
		if hasSess && (existingSess.Status == SessionStatusSealed || existingSess.Status == SessionStatusRefunded) {
			writeJSON(w, http.StatusOK, map[string]any{"received": true, "status": existingSess.Status})
			return
		}
	}

	var meta DocumentMetadata
	if hasSess {
		meta = DocumentMetadata{
			Title:       existingSess.Title,
			Description: existingSess.Description,
			FileName:    existingSess.FileName,
		}
	}
	if meta.Title == "" && meta.Description == "" && meta.FileName == "" {
		fn := evt.Data.Object.Metadata["file_name"]
		if fn == "" {
			fn = evt.Data.Object.Metadata["filename"]
		}
		if m, err := sanitizeDocumentMetadata(evt.Data.Object.Metadata["title"], evt.Data.Object.Metadata["description"], fn); err == nil {
			meta = m
		}
	}

	if s.Stripe.IsTestMode() {
		if !s.TestCheckoutEnabled || (s.Sessions != nil && s.Sessions.CountTestSealed() >= maxTestModeSeals) {
			refundID, _ := s.Stripe.RefundPaymentIntent(r.Context(), piID)
			if s.Sessions != nil {
				_ = s.Sessions.Put(SessionRecord{
					SessionID:     sessionID,
					Hash:          hash,
					Title:         meta.Title,
					Description:   meta.Description,
					FileName:      meta.FileName,
					Status:        SessionStatusRefunded,
					TestMode:      true,
					PaymentIntent: piID,
					RefundID:      refundID,
					Error:         "test-mode sealing disabled or limit reached",
					UpdatedAt:     time.Now().UTC().Format(time.RFC3339),
				})
			}
			writeJSON(w, http.StatusOK, map[string]any{"received": true, "status": SessionStatusRefunded})
			return
		}
	}

	rec, sealErr := s.sealWithRetry(r.Context(), hash, meta, 3)
	if sealErr == nil {
		if s.Sessions != nil {
			displayRec := rec.WithDisplayTitle()
			_ = s.Sessions.Put(SessionRecord{
				SessionID:     sessionID,
				Hash:          hash,
				Title:         meta.Title,
				Description:   meta.Description,
				FileName:      meta.FileName,
				Status:        SessionStatusSealed,
				TestMode:      s.Stripe.IsTestMode(),
				PaymentIntent: piID,
				Proof:         &displayRec,
				UpdatedAt:     time.Now().UTC().Format(time.RFC3339),
			})
		}
		writeJSON(w, http.StatusOK, map[string]any{"received": true, "status": SessionStatusSealed})
		return
	}

	// Sealing failed after retries: automatically refund payment so we never keep
	// money for a seal that did not happen.
	if s.Logger != nil {
		s.Logger.Printf("sealing failed for session=%s after retries (%v); issuing automatic refund", sessionID, sealErr)
	}
	refundID, refErr := s.Stripe.RefundPaymentIntent(r.Context(), piID)
	errMsg := sealErr.Error()
	if refErr != nil {
		errMsg = fmt.Sprintf("seal failed (%v); refund failed (%v)", sealErr, refErr)
		if s.Logger != nil {
			s.Logger.Printf("automatic refund failed for session=%s: %v", sessionID, refErr)
		}
	}
	if s.Sessions != nil {
		_ = s.Sessions.Put(SessionRecord{
			SessionID:     sessionID,
			Hash:          hash,
			Title:         meta.Title,
			Description:   meta.Description,
			FileName:      meta.FileName,
			Status:        SessionStatusRefunded,
			PaymentIntent: piID,
			RefundID:      refundID,
			Error:         errMsg,
			UpdatedAt:     time.Now().UTC().Format(time.RFC3339),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"received": true, "status": SessionStatusRefunded})
}

func (s *Server) sealWithRetry(ctx context.Context, hash string, meta DocumentMetadata, attempts int) (ProofRecord, error) {
	if attempts < 1 {
		attempts = 1
	}
	var lastErr error
	for i := 0; i < attempts; i++ {
		s.sealMu.Lock()
		if existing, ok := s.Index.Get(hash); ok {
			s.sealMu.Unlock()
			return existing, nil
		}
		rec, err := s.Sealer.Seal(ctx, hash)
		if err == nil {
			applyMetadata(&rec, meta)
			err = s.Index.Put(rec)
		}
		s.sealMu.Unlock()
		if err == nil {
			return rec, nil
		}
		lastErr = err
		if i < attempts-1 {
			select {
			case <-ctx.Done():
				return ProofRecord{}, ctx.Err()
			case <-time.After(500 * time.Millisecond):
			}
		}
	}
	return ProofRecord{}, lastErr
}

func (s *Server) handleGetSession(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	sessionID := strings.TrimSpace(strings.TrimPrefix(r.URL.Path, "/api/session/"))
	if sessionID == "" || strings.Contains(sessionID, "/") {
		writeError(w, http.StatusBadRequest, "invalid session_id")
		return
	}
	if s.Sessions == nil {
		writeError(w, http.StatusNotFound, "session not found")
		return
	}
	rec, ok := s.Sessions.Get(sessionID)
	if !ok {
		writeError(w, http.StatusNotFound, "session not found")
		return
	}
	if rec.Proof != nil {
		p := rec.Proof.WithDisplayTitle()
		rec.Proof = &p
	}
	writeJSON(w, http.StatusOK, rec)
}

func (s *Server) sealWithAuthorizer(w http.ResponseWriter, r *http.Request, auth SealAuthorizer, rejectStatus int) {
	if r.Method != http.MethodPost {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if auth != nil {
		if err := auth.AuthorizeSeal(r); err != nil {
			writeError(w, rejectStatus, err.Error())
			return
		}
	}

	hash, meta, err := parseSealRequest(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}

	// Serialize sealing per hash to ensure idempotency without duplicate txs.
	s.sealMu.Lock()
	defer s.sealMu.Unlock()

	if existing, ok := s.Index.Get(hash); ok {
		writeJSON(w, http.StatusOK, existing.WithDisplayTitle())
		return
	}

	// Step 3 (Stripe) hook: before sealing a new hash, verify payment/credit here
	// or inside SealAuthorizer when transitioning from admin-only to paid seals.

	rec, err := s.Sealer.Seal(r.Context(), hash)
	if err != nil {
		writeError(w, http.StatusBadGateway, "sealing failed: "+err.Error())
		return
	}
	applyMetadata(&rec, meta)
	if err := s.Index.Put(rec); err != nil {
		writeError(w, http.StatusInternalServerError, "sealed on-chain but failed to persist index: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, rec.WithDisplayTitle())
}

func (s *Server) handleGetProof(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	hash := strings.TrimPrefix(r.URL.Path, "/api/proof/")
	if !chain.IsValidSHA256Hex(hash) {
		writeError(w, http.StatusBadRequest, "hash must be 64 lowercase hex characters")
		return
	}
	rec, ok := s.Index.Get(hash)
	if !ok {
		writeError(w, http.StatusNotFound, "proof not found in local index")
		return
	}
	writeJSON(w, http.StatusOK, rec.WithDisplayTitle())
}

func (s *Server) handleVerify(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	txID := strings.TrimSpace(r.URL.Query().Get("tx_id"))
	hash := strings.TrimSpace(r.URL.Query().Get("hash"))
	if txID == "" {
		writeError(w, http.StatusBadRequest, "tx_id query parameter is required")
		return
	}
	if hash != "" && !chain.IsValidSHA256Hex(hash) {
		writeJSON(w, http.StatusOK, map[string]any{
			"match":  false,
			"reason": "hash must be 64 lowercase hex characters",
			"tx_id":  txID,
			"hash":   hash,
		})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()

	committed, err := s.Client.FetchTx(ctx, txID)
	if err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"match":  false,
			"reason": "on-chain lookup failed: " + err.Error(),
			"tx_id":  txID,
			"hash":   hash,
		})
		return
	}

	if err := chain.VerifyOfficialProofTx(committed.Tx, committed.ExecCode, s.SealerAddr, chain.ProofSinkAddress, hash); err != nil {
		writeJSON(w, http.StatusOK, map[string]any{
			"match":          false,
			"reason":         err.Error(),
			"tx_id":          txID,
			"height":         committed.Height,
			"block_time_utc": committed.BlockTimeUTC,
			"hash":           hash,
			"sealer":         string(s.SealerAddr),
			"proof_address":  string(chain.ProofSinkAddress),
		})
		return
	}

	var onChainHash string
	for _, kv := range committed.Tx.Metadata {
		if kv.Key == "hash" {
			onChainHash = kv.Value
			break
		}
	}

	title := UntitledDocumentTitle
	var description, fileName string
	if s.Index != nil {
		indexed, ok := s.Index.Get(onChainHash)
		if !ok {
			indexed, ok = s.Index.GetByTxID(txID)
		}
		if ok {
			title = indexed.DisplayTitle()
			description = indexed.Description
			fileName = indexed.FileName
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"match":          true,
		"reason":         "official SYNTHOS Proof™ verified on-chain",
		"tx_id":          txID,
		"height":         committed.Height,
		"block_time_utc": committed.BlockTimeUTC,
		"hash":           onChainHash,
		"title":          title,
		"description":    description,
		"file_name":      fileName,
		"sealer":         string(s.SealerAddr),
		"proof_address":  string(chain.ProofSinkAddress),
	})
}

func (s *Server) handleCertificate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	hash := strings.TrimPrefix(r.URL.Path, "/api/certificate/")
	if !chain.IsValidSHA256Hex(hash) {
		writeError(w, http.StatusBadRequest, "hash must be 64 lowercase hex characters")
		return
	}
	rec, ok := s.Index.Get(hash)
	if !ok {
		writeError(w, http.StatusNotFound, "proof not found in local index")
		return
	}

	pdfBytes, err := GenerateCertificatePDF(rec)
	if err != nil {
		writeError(w, http.StatusInternalServerError, "failed to generate certificate: "+err.Error())
		return
	}
	w.Header().Set("Content-Type", "application/pdf")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="synthos-proof-%s.pdf"`, hash[:8]))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(pdfBytes)
}

func (s *Server) withCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// POST /api/seal and POST /api/stripe/webhook are strictly server-to-server:
		// never emit browser CORS headers on them.
		if methods, allowHeaders, ok := corsPolicyForPath(r.URL.Path); ok {
			origin := r.Header.Get("Origin")
			if isAllowedOrigin(origin) {
				w.Header().Set("Access-Control-Allow-Origin", origin)
				w.Header().Set("Vary", "Origin")
				w.Header().Set("Access-Control-Allow-Methods", methods)
				w.Header().Set("Access-Control-Allow-Headers", allowHeaders)
				w.Header().Set("Access-Control-Expose-Headers", "Content-Disposition")
			}
			if r.Method == http.MethodOptions {
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func corsPolicyForPath(path string) (methods, allowHeaders string, ok bool) {
	switch {
	case path == "/api/founder-seal":
		return "POST, OPTIONS", "Content-Type, Authorization, X-Founder-Token", true
	case path == "/api/voucher-seal":
		return "POST, OPTIONS", "Content-Type, Authorization, X-Voucher-Code", true
	case path == "/api/request-seal":
		return "POST, OPTIONS", "Content-Type", true
	case path == "/health" ||
		path == "/api/health" ||
		path == "/api/verify" ||
		strings.HasPrefix(path, "/api/proof/") ||
		strings.HasPrefix(path, "/api/certificate/") ||
		strings.HasPrefix(path, "/api/session/"):
		return "GET, OPTIONS", "Content-Type", true
	default:
		return "", "", false
	}
}

func isAllowedOrigin(origin string) bool {
	if origin == "" {
		return false
	}
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "https" || u.Port() != "" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	switch host {
	case "ishamwilliamsblockchains.com",
		"www.ishamwilliamsblockchains.com",
		"synthoscollective.lovable.app":
		return true
	}
	if strings.HasSuffix(host, ".lovable.app") && len(host) > len(".lovable.app") {
		return true
	}
	if strings.HasSuffix(host, ".lovableproject.com") && len(host) > len(".lovableproject.com") {
		return true
	}
	return false
}

func (s *Server) withRateLimit(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s.RateLimiter != nil && !s.RateLimiter.allow(s.clientIP(r)) {
			writeError(w, http.StatusTooManyRequests, "rate limit exceeded")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) withLogging(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		rw := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rw, r)
		if s.Logger != nil {
			s.Logger.Printf("%s %s status=%d ip=%s dur=%s",
				r.Method, r.URL.Path, rw.status, s.clientIP(r), time.Since(start).Round(time.Millisecond))
		}
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (r *statusRecorder) WriteHeader(code int) {
	r.status = code
	r.ResponseWriter.WriteHeader(code)
}

func (s *Server) clientIP(r *http.Request) string {
	if s.TrustProxy {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			parts := strings.Split(xff, ",")
			if ip := strings.TrimSpace(parts[0]); ip != "" {
				return ip
			}
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}
