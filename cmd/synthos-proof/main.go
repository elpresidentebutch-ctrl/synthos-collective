package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"synthos-collective/internal/chain"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	switch os.Args[1] {
	case "keygen":
		runKeygen(os.Args[2:])
	case "founder-keygen":
		runFounderKeygen(os.Args[2:])
	case "serve":
		runServe(os.Args[2:])
	case "backfill":
		runBackfill(os.Args[2:])
	case "voucher-create":
		runVoucherCreate(os.Args[2:])
	case "voucher-list":
		runVoucherList(os.Args[2:])
	case "voucher-revoke":
		runVoucherRevoke(os.Args[2:])
	default:
		usage()
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, `SYNTHOS Proof™ Sealing Service — SYNTHOS Collective™

Usage:
  synthos-proof keygen   --out <path> [--env-out <path>]
  synthos-proof serve    [--listen 127.0.0.1:8443] [--node-api http://127.0.0.1:18090]
                         [--comet-rpc http://127.0.0.1:37657] [--index data/proofs.json]
                         [--key-file /etc/synthos-proof/sealer.key]
                         [--tls-cert cert.pem --tls-key key.pem]
                         [--rate-per-min 30] [--rate-burst 10] [--trust-proxy]
  synthos-proof backfill       --index <path> --hash <sha256> [--tx <tx_id>]
                               --title <title> [--description <desc>] [--file-name <name>]
  synthos-proof voucher-create --batch <name> --count <N> [--days 90 | --expires <RFC3339>] [--store <path>] [--out <file>]
  synthos-proof voucher-list   [--store <path>] [--batch <name>] [--status unused|used|revoked]
  synthos-proof voucher-revoke [--store <path>] (--code <code> | --hash <sha256> | --batch <name>)`)
	os.Exit(2)
}

func runKeygen(args []string) {
	fs := flag.NewFlagSet("keygen", flag.ExitOnError)
	outPath := fs.String("out", "", "path to write the 0600 sealer private key hex")
	envOut := fs.String("env-out", "", "optional path to write a 0600 secrets.env file")
	_ = fs.Parse(args)

	if *outPath == "" && *envOut == "" {
		log.Fatal("keygen requires --out or --env-out")
	}

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		log.Fatalf("generate key: %v", err)
	}
	privHex := hex.EncodeToString(priv)
	addr := chain.AddressFromPublicKey(pub)

	if *outPath != "" {
		if err := os.MkdirAll(filepath.Dir(*outPath), 0o700); err != nil {
			log.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(*outPath, []byte(privHex+"\n"), 0o600); err != nil {
			log.Fatalf("write key file: %v", err)
		}
	}

	if *envOut != "" {
		if err := os.MkdirAll(filepath.Dir(*envOut), 0o700); err != nil {
			log.Fatalf("mkdir: %v", err)
		}
		tokenBytes := make([]byte, 24)
		if _, err := rand.Read(tokenBytes); err != nil {
			log.Fatalf("generate admin token: %v", err)
		}
		adminToken := hex.EncodeToString(tokenBytes)
		content := fmt.Sprintf("SYNTHOS_PROOF_SEALER_KEY=%s\nSYNTHOS_PROOF_ADMIN_TOKEN=%s\n", privHex, adminToken)
		if err := os.WriteFile(*envOut, []byte(content), 0o600); err != nil {
			log.Fatalf("write env file: %v", err)
		}
		fmt.Printf("SEALER_ADDRESS=%s\nADMIN_TOKEN_LAST4=%s\n", addr, adminToken[len(adminToken)-4:])
		return
	}

	// Never print the private key; print only the public address.
	fmt.Printf("SEALER_ADDRESS=%s\n", addr)
}

func runFounderKeygen(args []string) {
	fs := flag.NewFlagSet("founder-keygen", flag.ExitOnError)
	envFile := fs.String("env-file", "/etc/synthos-proof/secrets.env", "path to secrets.env to update with FOUNDER_TOKEN_SHA256")
	_ = fs.Parse(args)

	raw := make([]byte, 24)
	if _, err := rand.Read(raw); err != nil {
		log.Fatalf("generate founder code: %v", err)
	}
	code := "SP-FOUNDER-" + hex.EncodeToString(raw)
	sum := sha256.Sum256([]byte(code))
	hashHex := hex.EncodeToString(sum[:])

	if *envFile != "" {
		existing, err := os.ReadFile(*envFile)
		if err != nil && !os.IsNotExist(err) {
			log.Fatalf("read %s: %v", *envFile, err)
		}
		var kept []string
		for _, line := range strings.Split(string(existing), "\n") {
			t := strings.TrimSpace(line)
			if t == "" || strings.HasPrefix(t, "FOUNDER_TOKEN_SHA256=") || strings.HasPrefix(t, "FOUNDER_PASS_ENABLED=") {
				continue
			}
			kept = append(kept, t)
		}
		kept = append(kept, "FOUNDER_TOKEN_SHA256="+hashHex, "FOUNDER_PASS_ENABLED=1")
		if err := os.WriteFile(*envFile, []byte(strings.Join(kept, "\n")+"\n"), 0o600); err != nil {
			log.Fatalf("write %s: %v", *envFile, err)
		}
	}
	fmt.Printf("FOUNDER_CODE (save in password manager, shown ONCE): %s\n", code)
	fmt.Printf("FOUNDER_TOKEN_SHA256=%s\n", hashHex)
}

func runBackfill(args []string) {
	fs := flag.NewFlagSet("backfill", flag.ExitOnError)
	indexPath := fs.String("index", envOr("SYNTHOS_PROOF_INDEX_PATH", "/var/lib/synthos-proof/proofs.json"), "path to persistent proof index JSON")
	hash := fs.String("hash", "", "64-char lowercase SHA-256 fingerprint to update")
	txID := fs.String("tx", "", "optional tx_id safety check (must match stored record)")
	title := fs.String("title", "", "document title (max 120 chars)")
	description := fs.String("description", "", "optional document description (max 300 chars)")
	fileName := fs.String("file-name", "", "original file name")
	_ = fs.Parse(args)

	h := strings.TrimSpace(strings.ToLower(*hash))
	if !chain.IsValidSHA256Hex(h) {
		log.Fatal("backfill requires valid 64-char lowercase hex --hash")
	}
	meta, err := sanitizeDocumentMetadata(*title, *description, *fileName)
	if err != nil {
		log.Fatalf("invalid metadata: %v", err)
	}

	idx, err := NewProofIndex(*indexPath)
	if err != nil {
		log.Fatalf("open proof index %s: %v", *indexPath, err)
	}
	rec, ok := idx.Get(h)
	if !ok {
		log.Fatalf("proof %s not found in %s", h, *indexPath)
	}
	if strings.TrimSpace(*txID) != "" && normalizeTxID(rec.TxID) != normalizeTxID(*txID) {
		log.Fatalf("tx_id mismatch for %s: index has %s, flag has %s", h, rec.TxID, *txID)
	}

	applyMetadata(&rec, meta)
	if err := idx.Put(rec); err != nil {
		log.Fatalf("persist backfilled record: %v", err)
	}
	out, _ := json.MarshalIndent(rec, "", "  ")
	fmt.Println(string(out))
}

func parseVoucherExpires(raw string) (time.Time, error) {
	s := strings.TrimSpace(raw)
	layouts := []string{
		time.RFC3339,
		"2006-01-02T15:04:05Z",
		"2006-01-02 15:04:05 UTC",
		"2006-01-02 15:04 UTC",
		"2006-01-02 15:04:05",
		"2006-01-02 15:04",
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("invalid --expires %q (use RFC3339 UTC, e.g. 2027-02-01T07:59:00Z)", raw)
}

func runVoucherCreate(args []string) {
	fs := flag.NewFlagSet("voucher-create", flag.ExitOnError)
	storePath := fs.String("store", envOr("SYNTHOS_PROOF_VOUCHERS_PATH", "/var/lib/synthos-proof/vouchers.json"), "path to voucher hash store JSON")
	batch := fs.String("batch", "", "batch name (e.g. linkedin-jan-2027)")
	count := fs.Int("count", 0, "number of single-use codes to create")
	days := fs.Int("days", defaultVoucherExpiryDays, "days until expiration (ignored if --expires is set)")
	expiresFlag := fs.String("expires", "", "exact UTC expiration timestamp (RFC3339, e.g. 2027-02-01T07:59:00Z)")
	outPath := fs.String("out", "", "path to save root-only (0600) plaintext codes file")
	_ = fs.Parse(args)

	if strings.TrimSpace(*batch) == "" || *count < 1 {
		log.Fatal("voucher-create requires --batch <name> and --count <N>")
	}

	now := time.Now().UTC()
	var expiresAt time.Time
	if strings.TrimSpace(*expiresFlag) != "" {
		parsed, err := parseVoucherExpires(*expiresFlag)
		if err != nil {
			log.Fatal(err)
		}
		expiresAt = parsed
	} else {
		if *days < 1 {
			log.Fatal("--days must be at least 1")
		}
		expiresAt = now.Add(time.Duration(*days) * 24 * time.Hour)
	}

	store, err := NewVoucherStore(*storePath)
	if err != nil {
		log.Fatalf("open voucher store %s: %v", *storePath, err)
	}
	codes, err := store.CreateBatch(*batch, *count, expiresAt, now)
	if err != nil {
		log.Fatalf("create batch: %v", err)
	}

	saveFile := strings.TrimSpace(*outPath)
	if saveFile == "" {
		safeBatch := strings.Map(func(r rune) rune {
			if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
				return r
			}
			return '-'
		}, strings.TrimSpace(*batch))
		saveFile = filepath.Join("/root", fmt.Sprintf("synthos-proof-vouchers-%s-%s.txt", safeBatch, now.Format("2006-01-02")))
	}
	if err := os.MkdirAll(filepath.Dir(saveFile), 0o700); err != nil {
		log.Fatalf("mkdir %s: %v", filepath.Dir(saveFile), err)
	}
	content := fmt.Sprintf("# SYNTHOS Proof™ free voucher codes (SHOWN ONCE)\n# batch: %s\n# created_at: %s\n# expires_at: %s\n%s\n",
		strings.TrimSpace(*batch), now.Format(time.RFC3339), expiresAt.Format(time.RFC3339), strings.Join(codes, "\n"))
	if err := os.WriteFile(saveFile, []byte(content), 0o600); err != nil {
		log.Fatalf("write codes file %s: %v", saveFile, err)
	}
	_ = os.Chmod(saveFile, 0o600)

	fmt.Printf("Created %d codes in batch %q (expires %s)\n", len(codes), strings.TrimSpace(*batch), expiresAt.Format(time.RFC3339))
	fmt.Printf("Saved root-only copy to: %s\n", saveFile)
	fmt.Println("PLAIN CODES (shown ONCE — store safely):")
	for _, c := range codes {
		fmt.Println(c)
	}
}

func runVoucherList(args []string) {
	fs := flag.NewFlagSet("voucher-list", flag.ExitOnError)
	storePath := fs.String("store", envOr("SYNTHOS_PROOF_VOUCHERS_PATH", "/var/lib/synthos-proof/vouchers.json"), "path to voucher hash store JSON")
	batch := fs.String("batch", "", "filter by batch name")
	status := fs.String("status", "", "filter by status (unused|used|revoked)")
	_ = fs.Parse(args)

	store, err := NewVoucherStore(*storePath)
	if err != nil {
		log.Fatalf("open voucher store %s: %v", *storePath, err)
	}
	records := store.List(*batch, *status)
	if len(records) == 0 {
		fmt.Println("No matching voucher codes found.")
		return
	}
	for _, r := range records {
		shortHash := r.CodeHash
		if len(shortHash) > 12 {
			shortHash = shortHash[:12]
		}
		shortID := r.ShortID
		if shortID == "" {
			shortID = "-"
		}
		fmt.Printf("short_id=%s hash=%s... batch=%s status=%s expires=%s used_at=%s tx_id=%s\n",
			shortID, shortHash, r.Batch, r.Status, r.ExpiresAt, r.UsedAt, r.TxID)
	}
}

func runVoucherRevoke(args []string) {
	fs := flag.NewFlagSet("voucher-revoke", flag.ExitOnError)
	storePath := fs.String("store", envOr("SYNTHOS_PROOF_VOUCHERS_PATH", "/var/lib/synthos-proof/vouchers.json"), "path to voucher hash store JSON")
	code := fs.String("code", "", "single plaintext code to revoke")
	hash := fs.String("hash", "", "single code SHA-256 hash to revoke")
	batch := fs.String("batch", "", "batch name to revoke all unused codes in")
	_ = fs.Parse(args)

	store, err := NewVoucherStore(*storePath)
	if err != nil {
		log.Fatalf("open voucher store %s: %v", *storePath, err)
	}
	now := time.Now().UTC()
	switch {
	case strings.TrimSpace(*code) != "":
		ok, err := store.RevokeByHash(HashVoucherCode(*code), now)
		if err != nil {
			log.Fatalf("revoke code: %v", err)
		}
		if !ok {
			log.Fatal("code not found")
		}
		fmt.Println("Revoked code.")
	case strings.TrimSpace(*hash) != "":
		ok, err := store.RevokeByHash(*hash, now)
		if err != nil {
			log.Fatalf("revoke hash: %v", err)
		}
		if !ok {
			log.Fatal("code hash not found")
		}
		fmt.Println("Revoked code hash.")
	case strings.TrimSpace(*batch) != "":
		n, err := store.RevokeBatch(*batch, now)
		if err != nil {
			log.Fatalf("revoke batch: %v", err)
		}
		fmt.Printf("Revoked %d unused code(s) in batch %q.\n", n, strings.TrimSpace(*batch))
	default:
		log.Fatal("voucher-revoke requires --code, --hash, or --batch")
	}
}

func runServe(args []string) {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	listen := fs.String("listen", envOr("SYNTHOS_PROOF_LISTEN", "127.0.0.1:8443"), "listen address")
	nodeAPI := fs.String("node-api", envOr("SYNTHOS_PROOF_NODE_API", "http://127.0.0.1:18090"), "testnet node LegacyAPI URL")
	cometRPC := fs.String("comet-rpc", envOr("SYNTHOS_PROOF_COMET_RPC", "http://127.0.0.1:37657"), "testnet CometBFT RPC URL")
	indexPath := fs.String("index", envOr("SYNTHOS_PROOF_INDEX_PATH", "proofs.json"), "path to persistent proof index JSON")
	sessionsPath := fs.String("sessions", envOr("SYNTHOS_PROOF_SESSIONS_PATH", "sessions.json"), "path to persistent Stripe sessions JSON")
	vouchersPath := fs.String("vouchers", envOr("SYNTHOS_PROOF_VOUCHERS_PATH", "vouchers.json"), "path to persistent voucher hashes JSON")
	siteURL := fs.String("site-url", envOr("STRIPE_RETURN_BASE", envOr("SYNTHOS_PROOF_SITE_URL", "https://www.ishamwilliamsblockchains.com")), "public website base URL for Stripe redirects")
	keyFile := fs.String("key-file", envOr("SYNTHOS_PROOF_SEALER_KEY_FILE", ""), "path to 0600 sealer private key file")
	tlsCert := fs.String("tls-cert", envOr("SYNTHOS_PROOF_TLS_CERT", ""), "TLS certificate PEM path (optional)")
	tlsKey := fs.String("tls-key", envOr("SYNTHOS_PROOF_TLS_KEY", ""), "TLS private key PEM path (optional)")
	ratePerMin := fs.Int("rate-per-min", envInt("SYNTHOS_PROOF_RATE_PER_MIN", 30), "per-IP requests per minute")
	rateBurst := fs.Int("rate-burst", envInt("SYNTHOS_PROOF_RATE_BURST", 10), "per-IP burst size")
	trustProxy := fs.Bool("trust-proxy", envOr("SYNTHOS_PROOF_TRUST_PROXY", "") == "true", "trust X-Forwarded-For header")
	allowMainnet := fs.Bool("allow-mainnet", false, "explicitly allow sealing on synthos-mainnet-1 (off by default)")
	allowLivePayments := fs.Bool("allow-live-payments", false, "explicitly allow sk_live_/rk_live_ Stripe keys (off by default)")
	_ = fs.Parse(args)

	priv, err := loadSealerKey(*keyFile)
	if err != nil {
		log.Fatalf("load sealer key: %v", err)
	}
	adminToken := strings.TrimSpace(os.Getenv("SYNTHOS_PROOF_ADMIN_TOKEN"))
	if adminToken == "" {
		log.Fatal("SYNTHOS_PROOF_ADMIN_TOKEN is required")
	}

	client := &HTTPChainClient{
		NodeAPIURL:  *nodeAPI,
		CometRPCURL: *cometRPC,
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	st, err := client.Status(ctx)
	cancel()
	if err != nil {
		log.Fatalf("failed to reach testnet node at %s: %v", *nodeAPI, err)
	}
	if st.ChainID == "synthos-mainnet-1" && !*allowMainnet {
		log.Fatal("REFUSING TO START: connected node is synthos-mainnet-1 (pass --allow-mainnet to enable)")
	}

	idx, err := NewProofIndex(*indexPath)
	if err != nil {
		log.Fatalf("open proof index: %v", err)
	}
	sessStore, err := NewSessionStore(*sessionsPath)
	if err != nil {
		log.Fatalf("open session store: %v", err)
	}
	voucherStore, err := NewVoucherStore(*vouchersPath)
	if err != nil {
		log.Fatalf("open voucher store: %v", err)
	}

	var stripeClient StripeClient
	stripeKey := strings.TrimSpace(os.Getenv("STRIPE_SECRET_KEY"))
	stripeWH := strings.TrimSpace(os.Getenv("STRIPE_WEBHOOK_SECRET"))
	sealPriceCents := envInt("SEAL_PRICE_CENTS", 134)
	if sealPriceCents <= 0 {
		sealPriceCents = 134
	}
	if stripeKey != "" {
		sc, err := NewHTTPStripeClient(stripeKey, *allowLivePayments)
		if err != nil {
			log.Fatalf("stripe configuration error: %v", err)
		}
		sc.PriceCents = int64(sealPriceCents)
		stripeClient = sc
	}

	testCheckoutEnabled := strings.TrimSpace(os.Getenv("TEST_CHECKOUT_ENABLED")) == "1"
	founderTokenHash := strings.TrimSpace(os.Getenv("FOUNDER_TOKEN_SHA256"))
	founderPassEnabled := strings.TrimSpace(os.Getenv("FOUNDER_PASS_ENABLED")) == "1"

	sealer := NewSealer(priv, client)
	sealer.allowMainnet = *allowMainnet
	logger := log.New(os.Stdout, "[synthos-proof] ", log.LstdFlags|log.LUTC)
	logger.Printf("starting on %s chain_id=%s sealer=%s admin_token=***%s stripe_enabled=%v founder_pass=%v return_base=%s stripe_key=***%s whsec=***%s",
		*listen, st.ChainID, sealer.Address(), last4(adminToken), stripeClient != nil && stripeWH != "", founderPassEnabled && founderTokenHash != "", *siteURL, last4(stripeKey), last4(stripeWH))

	srv := &Server{
		Client:              client,
		Sealer:              sealer,
		SealerAddr:          sealer.Address(),
		Index:               idx,
		Sessions:            sessStore,
		Vouchers:            voucherStore,
		VoucherFailLimiter:  newFailedAttemptLimiter(voucherMaxWrongPerHour, time.Hour),
		Authorizer:          AdminTokenAuthorizer{Token: adminToken},
		FounderTokenSHA256:  founderTokenHash,
		FounderPassEnabled:  founderPassEnabled,
		Stripe:              stripeClient,
		StripeWebhookSecret: stripeWH,
		TestCheckoutEnabled: testCheckoutEnabled,
		SiteURL:             *siteURL,
		RateLimiter:         newIPRateLimiter(*ratePerMin, *rateBurst),
		TrustProxy:          *trustProxy,
		Logger:              logger,
		ExpectedChainID:     st.ChainID,
	}

	httpSrv := &http.Server{
		Addr:              *listen,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      45 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	go func() {
		sigCh := make(chan os.Signal, 1)
		signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
		<-sigCh
		shutCtx, shutCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer shutCancel()
		_ = httpSrv.Shutdown(shutCtx)
	}()

	if *tlsCert != "" && *tlsKey != "" {
		err = httpSrv.ListenAndServeTLS(*tlsCert, *tlsKey)
	} else {
		err = httpSrv.ListenAndServe()
	}
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatalf("http server error: %v", err)
	}
}

func loadSealerKey(keyFile string) (ed25519.PrivateKey, error) {
	raw := strings.TrimSpace(os.Getenv("SYNTHOS_PROOF_SEALER_KEY"))
	if raw == "" && keyFile != "" {
		b, err := os.ReadFile(keyFile)
		if err != nil {
			return nil, err
		}
		raw = strings.TrimSpace(string(b))
	}
	if raw == "" {
		return nil, errors.New("set SYNTHOS_PROOF_SEALER_KEY or --key-file")
	}
	raw = strings.TrimPrefix(raw, "0x")
	b, err := hex.DecodeString(raw)
	if err != nil {
		return nil, fmt.Errorf("decode sealer key hex: %w", err)
	}
	switch len(b) {
	case ed25519.PrivateKeySize:
		return ed25519.PrivateKey(b), nil
	case ed25519.SeedSize:
		return ed25519.NewKeyFromSeed(b), nil
	default:
		return nil, fmt.Errorf("invalid ed25519 key length %d", len(b))
	}
}

func last4(s string) string {
	if len(s) <= 4 {
		return "****"
	}
	return s[len(s)-4:]
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func envInt(key string, fallback int) int {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
	}
	return fallback
}
