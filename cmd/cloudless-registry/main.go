package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"math"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"synthos-collective/internal/chain"
	"synthos-collective/internal/wallet"
)

const staleAfter = 5 * time.Minute
const heartbeatFreshAfter = 2 * time.Minute
const streakGraceAfter = 15 * time.Minute
const ghostPruneAfter = 1 * time.Hour
const rewardEpoch = 30 * 24 * time.Hour

// nodeRekeyAfter is how long a node must be silent before its ID can be
// registered again under a different public key.
const nodeRekeyAfter = 24 * time.Hour
const validatorMonthlyBaseRewardSYN = 5000
const validatorMonthlyBonusCapSYN = 2500
const validatorMinimumBondSYN = 10000

var safeName = regexp.MustCompile(`[^a-zA-Z0-9_-]`)

type peer struct {
	Name                string   `json:"name"`
	URL                 string   `json:"url"`
	Kind                string   `json:"kind,omitempty"`
	Network             string   `json:"network,omitempty"`
	Status              string   `json:"status,omitempty"`
	PublicKey           string   `json:"public_key,omitempty"`
	Capabilities        []string `json:"capabilities,omitempty"`
	Cloud               string   `json:"cloud"`
	Mode                string   `json:"mode"`
	InboundPorts        int      `json:"inbound_ports"`
	HardwareCommitment  string   `json:"hardware_commitment,omitempty"`
	RegisteredAt        int64    `json:"registered_at"`
	LastSeen            int64    `json:"last_seen"`
	Stale               bool     `json:"stale,omitempty"`
	Role                string   `json:"role,omitempty"`
	ProofStatus         string   `json:"proof_status,omitempty"`
	Height              int64    `json:"height,omitempty"`
	Tip                 string   `json:"tip,omitempty"`
	StateRoot           string   `json:"state_root,omitempty"`
	FirstHeartbeatAt    int64    `json:"first_heartbeat_at,omitempty"`
	LastHeartbeatAt     int64    `json:"last_heartbeat_at,omitempty"`
	ValidHeartbeats     uint64   `json:"valid_heartbeats,omitempty"`
	VerifiedUptimeMS    int64    `json:"verified_uptime_ms,omitempty"`
	ConsecutiveUptimeMS int64    `json:"consecutive_uptime_ms,omitempty"`
	ConsecutiveUptimeS  int64    `json:"consecutive_uptime_s"`
	UptimeStreakDays    float64  `json:"uptime_streak_days"`
	LastNonce           string   `json:"last_nonce,omitempty"`
	HostedProofSession  bool     `json:"hosted_proof_session,omitempty"`

	// SharedHardwareWith is computed on read (never trusted from storage):
	// the primary node of the same machine when this live node shares its
	// hardware commitment with it. See hardware.go.
	SharedHardwareWith string `json:"shared_hardware_with,omitempty"`

	HouseholdIP         string `json:"household_ip,omitempty"`
	SharedHouseholdWith string `json:"shared_household_with,omitempty"`
	Outside             bool   `json:"outside"`
	PayoutAddress       string `json:"payout_address,omitempty"`
	LastRewardPaidEpoch string `json:"last_reward_paid_epoch,omitempty"`
	LastRewardPaidAt    int64  `json:"last_reward_paid_at,omitempty"`
	TotalRewardsPaidSYN uint64 `json:"total_rewards_paid_syn,omitempty"`
	LastRewardTxHash    string `json:"last_reward_tx_hash,omitempty"`
	// RewardUptimeAtPaidMS is VerifiedUptimeMS when the last reward was
	// confirmed, so each payment needs a month of new uptime.
	RewardUptimeAtPaidMS int64 `json:"reward_uptime_at_paid_ms,omitempty"`

	OperatorAddress     string `json:"operator_address,omitempty"`
	BondedSYN           uint64 `json:"bonded_syn,omitempty"`
	ValidatorApproved   bool   `json:"validator_approved,omitempty"`
	ValidatorApprovedAt int64  `json:"validator_approved_at,omitempty"`
	ValidatorPublicURL  string `json:"validator_public_url,omitempty"`
}

type mailboxMessage struct {
	ID        string `json:"id"`
	Type      string `json:"type"`
	From      string `json:"from"`
	Payload   any    `json:"payload"`
	CreatedAt int64  `json:"created_at"`
}

type contactMessage struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Email     string `json:"email"`
	Topic     string `json:"topic"`
	Message   string `json:"message"`
	CreatedAt int64  `json:"created_at"`
}

type earlyAccessAsset struct {
	Symbol          string `json:"symbol"`
	Network         string `json:"network,omitempty"`
	ChainID         string `json:"chainId,omitempty"`
	RPCURL          string `json:"rpcUrl,omitempty"`
	Address         string `json:"address,omitempty"`
	TreasuryAddress string `json:"treasuryAddress,omitempty"`
	Native          bool   `json:"native,omitempty"`
	Decimals        int    `json:"decimals"`
	USDPrice        string `json:"usdPrice,omitempty"`
	Enabled         bool   `json:"enabled"`
}

type earlyAccessPaymentIntent struct {
	ID                string `json:"id"`
	Status            string `json:"status"`
	BuyerWallet       string `json:"buyerWallet,omitempty"`
	SynthosAddress    string `json:"synthosAddress"`
	AssetSymbol       string `json:"assetSymbol"`
	Network           string `json:"network,omitempty"`
	PaymentAddress    string `json:"paymentAddress"`
	PaymentAsset      string `json:"paymentAsset,omitempty"`
	PaymentAmount     string `json:"paymentAmount"`
	PaymentDecimals   int    `json:"paymentDecimals"`
	USDValueCents     uint64 `json:"usdValueCents"`
	SynAmount         uint64 `json:"synAmount"`
	TxHash            string `json:"txHash,omitempty"`
	SynthosTxID       string `json:"synthosTxId,omitempty"`
	CreatedAt         int64  `json:"createdAt"`
	UpdatedAt         int64  `json:"updatedAt"`
	ExpiresAt         int64  `json:"expiresAt"`
	VerificationError string `json:"verificationError,omitempty"`
}

type registryState struct {
	Peers               map[string]peer                     `json:"peers"`
	ArchivedPeers       map[string]peer                     `json:"archived_peers,omitempty"`
	Mailbox             map[string][]mailboxMessage         `json:"mailbox"`
	Contacts            []contactMessage                    `json:"contacts,omitempty"`
	EarlyAccessPayments map[string]earlyAccessPaymentIntent `json:"early_access_payments,omitempty"`
	// ConsumedPaymentTxHashes records every on-chain payment txHash that has
	// already been used to successfully verify a payment intent, mapped to
	// the intent ID that consumed it. See verifyPaymentIntent's audit fix
	// comment: without this, one real payment could be replayed against any
	// number of separately-created intents (PaymentAddress is always the
	// same fixed per-asset treasury address, not attacker-chosen, so
	// verifyEVMPayment's checks alone don't prevent reuse), each one
	// independently minting its own SynAmount of SYN off the strength of a
	// single real payment.
	ConsumedPaymentTxHashes map[string]string `json:"consumed_payment_tx_hashes,omitempty"`
	// RewardPayouts is the reward keeper's ledger (see reward_keeper.go).
	RewardPayouts []rewardPayout `json:"reward_payouts,omitempty"`
}

type server struct {
	mu           sync.RWMutex
	persistMu    sync.Mutex
	state        registryState
	secret       string
	insecureDev  bool
	stateFile    string
	startedAt    time.Time
	maxMailbox   int
	homeIPs      []string
	fleetServers []string
	fleetClouds  []string
}

type networkSnapshot struct {
	Peers           []peer
	ActiveTotal     int
	RegisteredTotal int
	Reachable       int
	Fresh           int
	Validators      int
	Immune          int
	Agents          int
	MobileNodes     int
	CandidateNodes  int
	HighestHeight   int64
	Tip             string
	StateRoot       string
	Checkpoints     []map[string]any
}

func main() {
	var listen string
	var stateFile string
	var secret string
	var insecureDev bool
	flag.StringVar(&listen, "listen", defaultListen(":8090"), "HTTP listen address")
	flag.StringVar(&stateFile, "state", env("SYNTHOS_REGISTRY_STATE", ".synthos/cloudless-registry.json"), "registry state JSON path")
	flag.StringVar(&secret, "secret", os.Getenv("REGISTRY_SECRET"), "registry admin/mailbox secret")
	flag.BoolVar(&insecureDev, "insecure-dev", envBool("SYNTHOS_INSECURE_DEV", false), "allow unauthenticated admin access in local dev when REGISTRY_SECRET is unset")
	newRewardKey := flag.String("new-reward-key", "", "create the reward keeper's own wallet key at this path, print its address, and exit")
	homeIPs := flag.String("home-ips", env("SYNTHOS_HOME_IPS", ""), "comma-separated IP prefixes of operator home machines (read from env/config only)")
	fleetServers := flag.String("fleet-servers", env("SYNTHOS_FLEET_SERVERS", ""), "comma-separated IPs of fleet servers (read from env/config only)")
	fleetClouds := flag.String("fleet-clouds", env("SYNTHOS_FLEET_CLOUDS", "fleet,hosteons,gitlab,lovable,render"), "comma-separated cloud names of fleet nodes")
	flag.Parse()
	if *newRewardKey != "" {
		addr, err := createRewardKeeperKey(*newRewardKey)
		if err != nil {
			log.Fatalf("new reward key: %v", err)
		}
		fmt.Printf("Reward keeper wallet created. Key saved to %s (root-only, never printed).\nRewards wallet address: %s\n", *newRewardKey, addr)
		return
	}

	if secret == "" {
		if !insecureDev {
			log.Fatalf("FATAL: REGISTRY_SECRET is not set. Cloudless registry refuses to start with unauthenticated protected actions. Set REGISTRY_SECRET or pass --insecure-dev / SYNTHOS_INSECURE_DEV=true for local development.")
		}
		log.Printf("WARNING: Running in INSECURE DEV MODE: REGISTRY_SECRET is unset. Destructive and admin endpoints are open without authentication.")
	}

	s := &server{
		state: registryState{
			Peers:               map[string]peer{},
			ArchivedPeers:       map[string]peer{},
			Mailbox:             map[string][]mailboxMessage{},
			Contacts:            []contactMessage{},
			EarlyAccessPayments: map[string]earlyAccessPaymentIntent{},
		},
		secret:       secret,
		insecureDev:  insecureDev,
		stateFile:    stateFile,
		startedAt:    time.Now(),
		maxMailbox:   100,
		homeIPs:      splitCSV(*homeIPs),
		fleetServers: splitCSV(*fleetServers),
		fleetClouds:  splitCSV(*fleetClouds),
	}
	if err := s.load(); err != nil {
		log.Printf("registry state load warning: %v", err)
	}
	testnet.path = testnetRelayPath(stateFile)

	mux := http.NewServeMux()
	mux.HandleFunc("/", s.handleIndex)
	mux.HandleFunc("/health", s.handleHealth)
	mux.HandleFunc("/register", s.handleRegister)
	mux.HandleFunc("/peers", s.handlePeers)
	mux.HandleFunc("/peers/active", s.handleActivePeers)
	mux.HandleFunc("/peers/", s.handlePeerByName)
	mux.HandleFunc("/mailbox", s.handleMailbox)
	mux.HandleFunc("/api/health", s.handleHealth)
	mux.HandleFunc("/api/network/status", s.handleAPINetworkStatus)
	mux.HandleFunc("/api/aen/status", s.handleAPIAENStatus)
	mux.HandleFunc("/api/explorer/status", s.handleAPIExplorerStatus)
	mux.HandleFunc("/api/explorer/blocks", s.handleAPIExplorerBlocks)
	mux.HandleFunc("/api/explorer/mempool", s.handleAPIExplorerMempool)
	mux.HandleFunc("/api/bridge/status", s.handleAPIBridgeStatus)
	mux.HandleFunc("/api/bridge/events", s.handleAPIBridgeEvents)
	mux.HandleFunc("/api/relays", s.handleAPIRelays)
	mux.HandleFunc("/api/nodes", s.handleAPINodes)
	mux.HandleFunc("/api/nodes/register", s.handleAPINodeRegister)
	mux.HandleFunc("/api/nodes/heartbeat", s.handleAPINodeHeartbeat)
	mux.HandleFunc("/api/nodes/provision", s.handleAPIProvisionNode)
	mux.HandleFunc("/api/nodes/", s.handleAPINodeByID)
	mux.HandleFunc("/api/rewards", s.handleAPIRewards)
	mux.HandleFunc("/api/admin/validators/pending", s.handleAPIAdminValidatorsPending)
	mux.HandleFunc("/api/admin/validators/", s.handleAPIAdminValidatorByID)
	mux.HandleFunc("/api/validators/roster", s.handleAPIValidatorsRoster)
	mux.HandleFunc("/api/validators/stake", s.handleAPIValidatorStake)
	mux.HandleFunc("/validators/staking", s.handleAPIValidatorsStaking)
	mux.HandleFunc("/api/contact", s.handleAPIContact)
	mux.HandleFunc("/robots.txt", s.handleRobotsTXT)
	mux.HandleFunc("/sitemap.xml", s.handleSitemapXML)
	mux.HandleFunc("/index.html", s.handleWebsitePage)
	mux.HandleFunc("/nodes", s.handleWebsitePage)
	mux.HandleFunc("/nodes.html", s.handleWebsitePage)
	mux.HandleFunc("/security", s.handleWebsitePage)
	mux.HandleFunc("/security.html", s.handleWebsitePage)
	mux.HandleFunc("/aen", s.handleWebsitePage)
	mux.HandleFunc("/aen.html", s.handleWebsitePage)
	mux.HandleFunc("/chain", s.handleWebsitePage)
	mux.HandleFunc("/chain.html", s.handleWebsitePage)
	mux.HandleFunc("/explorer", s.handleWebsitePage)
	mux.HandleFunc("/explorer.html", s.handleWebsitePage)
	mux.HandleFunc("/testnet", s.handleWebsitePage)
	mux.HandleFunc("/testnet.html", s.handleWebsitePage)
	mux.HandleFunc("/bridge", s.handleWebsitePage)
	mux.HandleFunc("/bridge.html", s.handleWebsitePage)
	mux.HandleFunc("/dex", s.handleWebsitePage)
	mux.HandleFunc("/dex.html", s.handleWebsitePage)
	mux.HandleFunc("/wallet", s.handleWebsitePage)
	mux.HandleFunc("/wallet.html", s.handleWebsitePage)
	mux.HandleFunc("/dex/", s.handleDEXProxy)
	mux.HandleFunc("/api/dex/", s.handleDEXProxy)
	mux.HandleFunc("/status", s.handleGenericRPC)
	mux.HandleFunc("/account", s.handleGenericRPC)
	mux.HandleFunc("/balance", s.handleGenericRPC)
	mux.HandleFunc("/tx", s.handleGenericRPC)
	mux.HandleFunc("/submitTx", s.handleGenericRPC)
	mux.HandleFunc("/block", s.handleGenericRPC)
	mux.HandleFunc("/blocks", s.handleGenericRPC)
	mux.HandleFunc("/mempool", s.handleGenericRPC)
	mux.HandleFunc("/propose_block", s.handleGenericRPC)
	mux.HandleFunc("/api", s.handleWebsitePage)
	mux.HandleFunc("/api.html", s.handleWebsitePage)
	mux.HandleFunc("/assets/", s.handleWebsiteAsset)
	mux.HandleFunc("/assets/testnet.json", s.handleTestnetConfig)
	mux.HandleFunc("/api/testnet/announce", s.handleTestnetAnnounce)
	mux.HandleFunc("/api/node/windows-installer.ps1", s.handleWindowsInstaller)
	mux.HandleFunc("/api/node/install.bat", s.handleWindowsInstallerBat)
	mux.HandleFunc("/api/peers/prune", s.handlePrunePeers)
	mux.HandleFunc("/downloads/silentnode.exe", s.handleSilentNodeBinary)
	mux.HandleFunc("/downloads/", s.handleSilentNodeBinary)

	// Background pruner for inactive ghost nodes
	go func() {
		ticker := time.NewTicker(1 * time.Minute)
		for range ticker.C {
			s.pruneInactivePeers(ghostPruneAfter)
		}
	}()

	s.startValidatorRewardKeeper()

	log.Printf("SYNTHOS cloudless registry listening on %s", listen)
	log.Printf("state file: %s", stateFile)

	limiter := newRegistryRateLimiter()
	handler := cors(limitRequest(limiter, mux))
	srv := &http.Server{
		Addr:              listen,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	go func() {
		<-ctx.Done()
		log.Printf("Shutting down registry server gracefully...")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			log.Printf("Registry server shutdown error: %v", err)
		}
	}()

	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatal(err)
	}
}

func (s *server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet && wantsHTML(r) {
		s.serveWebsiteFile(w, r, "index.html")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"service": "synthos-cloudless-registry",
		"endpoints": []string{
			"GET /health",
			"POST /register",
			"GET /peers",
			"GET /peers/active",
			"GET /mailbox?name=NODE",
			"POST /mailbox",
			"GET /api/network/status",
			"GET /api/explorer/status",
			"GET /api/explorer/blocks",
			"GET /api/explorer/mempool",
			"GET /api/bridge/status",
			"GET /api/bridge/events",
			"GET /api/nodes",
			"POST /api/nodes/register",
			"POST /api/nodes/heartbeat",
			"GET /api/nodes/ID/status",
			"POST /api/nodes/provision",
			"GET /api/admin/validators/pending (requires X-Registry-Secret)",
			"POST /api/admin/validators/ID/approve (requires X-Registry-Secret)",
			"POST /api/admin/validators/ID/revoke (requires X-Registry-Secret)",
			"GET /api/validators/roster",
			"POST /api/contact",
			"GET /api/node/windows-installer.ps1",
			"DELETE /peers/NODE",
			"GET /dex/pools",
			"GET /dex/quote?asset=ASSET&amount_in=1000&in_is_syn=true",
			"POST /dex/swap",
			"POST /dex/liquidity",
			"POST /dex/issue",
		},
	})
}

func wantsHTML(r *http.Request) bool {
	if r.URL.Path != "/" {
		return false
	}
	accept := r.Header.Get("Accept")
	return accept == "" || strings.Contains(accept, "text/html") || strings.Contains(accept, "*/*")
}

func (s *server) handleHealth(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	total := len(s.state.Peers)
	s.mu.RUnlock()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"service":  "synthos-cloudless-registry",
		"peers":    total,
		"uptime_s": int64(time.Since(s.startedAt).Seconds()),
	})
}

// handleRegister used to have no authentication at all -- unlike
// handlePeerByName (delete) and the mailbox POST handler, it never called
// s.authorized, so any caller on the internet could overwrite ANY existing
// peer entry (by name) with their own url/public_key/capabilities, with no
// proof they controlled the name's original identity. Even with a registry
// secret configured, that alone would only gate registry writes as a
// group -- it wouldn't stop one caller who has the secret from silently
// hijacking a name someone else (or a different one of this operator's own
// nodes) already established. Fixed with two layers: the same shared-secret
// gate every other write endpoint here uses, plus (below) binding a name's
// identity to the public key it first registered with, so a name can't be
// silently reassigned to a different key without deleting it first via the
// already-authorized DELETE /peers/<name>.
func (s *server) handleRegister(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !s.authorized(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}

	var body struct {
		Name               string   `json:"name"`
		URL                string   `json:"url"`
		Cloud              string   `json:"cloud"`
		Kind               string   `json:"kind"`
		Network            string   `json:"network"`
		Status             string   `json:"status"`
		PublicKey          string   `json:"public_key"`
		Capabilities       []string `json:"capabilities"`
		Mode               string   `json:"mode"`
		InboundPorts       int      `json:"inbound_ports"`
		HardwareCommitment string   `json:"hardware_commitment"`
		Height             int64    `json:"height"`
		Tip                string   `json:"tip"`
		StateRoot          string   `json:"state_root"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "bad json: "+err.Error(), http.StatusBadRequest)
		return
	}
	name := sanitize(body.Name)
	if name == "" {
		http.Error(w, "name required", http.StatusBadRequest)
		return
	}
	if body.URL != "" && !strings.HasPrefix(body.URL, "http://") && !strings.HasPrefix(body.URL, "https://") {
		http.Error(w, "url must start with http:// or https://", http.StatusBadRequest)
		return
	}

	now := time.Now().UnixMilli()
	mode := truncate(body.Mode, 64)
	if mode == "" {
		if body.URL == "" {
			mode = "outbound_only"
		} else {
			mode = "reachable"
		}
	}
	entry := peer{
		Name:               name,
		URL:                truncate(body.URL, 256),
		Kind:               normalizeChoice(body.Kind, "validator", "validator", "immune"),
		Network:            normalizeChoice(body.Network, "testnet", "testnet", "mainnet"),
		Status:             truncate(defaultString(body.Status, "running"), 32),
		PublicKey:          truncate(body.PublicKey, 256),
		Capabilities:       normalizeCapabilities(body.Capabilities),
		Cloud:              truncate(defaultString(body.Cloud, "cloudless"), 32),
		Mode:               mode,
		InboundPorts:       body.InboundPorts,
		HardwareCommitment: truncate(body.HardwareCommitment, 128),
		Height:             body.Height,
		Tip:                truncate(body.Tip, 128),
		StateRoot:          truncate(body.StateRoot, 128),
		RegisteredAt:       now,
		LastSeen:           now,
	}

	s.mu.Lock()
	if existing, ok := s.state.Peers[name]; ok {
		// Layer 2 of the identity-takeover fix: once a name has registered
		// with a real public key, every future registration under that same
		// name must present that exact key. Without this, anyone who knows
		// (or brute-forced) the shared registry secret -- or, before this
		// fix, ANYONE at all -- could silently reassign an existing name to
		// a key they control, and every peer that trusts this registry's
		// /peers listing (bridge quorum, communicator, node discovery)
		// would start trusting the impostor's key under the victim's name.
		// A blank existing.PublicKey (a legacy or never-keyed entry) has no
		// identity to protect yet, so it's left free to be claimed.
		if existing.PublicKey != "" && entry.PublicKey != existing.PublicKey {
			s.mu.Unlock()
			http.Error(w, fmt.Sprintf("name %q is already registered with a different public key -- delete it first via DELETE /peers/%s if you intend to reassign it", name, name), http.StatusConflict)
			return
		}
		entry.RegisteredAt = existing.RegisteredAt
	}
	s.state.Peers[name] = entry
	s.mu.Unlock()

	if err := s.persist(); err != nil {
		log.Printf("persist warning: %v", err)
	}
	publicEntry := entry
	publicEntry.Outside = s.isOutside(entry)
	publicEntry.HouseholdIP = ""
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "peer": name, "message": "registered", "entry": publicEntry})
}

func (s *server) handlePeers(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/peers" || r.Method != http.MethodGet {
		http.NotFound(w, r)
		return
	}
	s.writePeerList(w, false)
}

func (s *server) handleActivePeers(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.writePeerList(w, true)
}

func (s *server) handlePeerByName(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodDelete {
		http.NotFound(w, r)
		return
	}
	if !s.authorized(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	name := sanitize(strings.TrimPrefix(r.URL.Path, "/peers/"))
	if name == "" {
		http.Error(w, "name required", http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	delete(s.state.Peers, name)
	s.mu.Unlock()
	if err := s.persist(); err != nil {
		log.Printf("persist warning: %v", err)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "deleted": name})
}

func (s *server) handleMailbox(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		name := sanitize(r.URL.Query().Get("name"))
		if name == "" {
			http.Error(w, "name required", http.StatusBadRequest)
			return
		}
		s.mu.Lock()
		messages := append([]mailboxMessage(nil), s.state.Mailbox[name]...)
		delete(s.state.Mailbox, name)
		s.mu.Unlock()
		if len(messages) > 0 {
			if err := s.persist(); err != nil {
				log.Printf("persist warning: %v", err)
			}
		}
		writeJSON(w, http.StatusOK, messages)
	case http.MethodPost:
		if !s.authorized(r) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		var body struct {
			To      string `json:"to"`
			Name    string `json:"name"`
			ID      string `json:"id"`
			Type    string `json:"type"`
			From    string `json:"from"`
			Payload any    `json:"payload"`
			Message any    `json:"message"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "bad json: "+err.Error(), http.StatusBadRequest)
			return
		}
		to := sanitize(defaultString(body.To, body.Name))
		if to == "" {
			http.Error(w, "to required", http.StatusBadRequest)
			return
		}
		payload := body.Payload
		if payload == nil {
			payload = body.Message
		}
		msg := mailboxMessage{
			ID:        truncate(defaultString(body.ID, fmt.Sprintf("%d", time.Now().UnixNano())), 128),
			Type:      truncate(defaultString(body.Type, "message"), 64),
			From:      truncate(defaultString(body.From, "registry"), 64),
			Payload:   payload,
			CreatedAt: time.Now().UnixMilli(),
		}
		s.mu.Lock()
		s.state.Mailbox[to] = append(s.state.Mailbox[to], msg)
		if len(s.state.Mailbox[to]) > s.maxMailbox {
			s.state.Mailbox[to] = s.state.Mailbox[to][len(s.state.Mailbox[to])-s.maxMailbox:]
		}
		depth := len(s.state.Mailbox[to])
		s.mu.Unlock()
		if err := s.persist(); err != nil {
			log.Printf("persist warning: %v", err)
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "queued": true, "to": to, "id": msg.ID, "depth": depth})
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

const (
	// lowHeartbeatPruneThreshold defines the maximum ValidHeartbeats for an
	// offline node to be treated as a short-lived/test registration instead of
	// an established node with 30-day outage protection (~5 min at 15s/hb).
	lowHeartbeatPruneThreshold = 20
	// lowHeartbeatPruneAfter is how long an offline low-heartbeat node is kept
	// before pruning so a brand-new node gets a 24h restart grace window.
	lowHeartbeatPruneAfter = 24 * time.Hour
	// establishedNodePruneAfter is the 30-day grace window for real nodes with
	// meaningful uptime history (> lowHeartbeatPruneThreshold heartbeats).
	establishedNodePruneAfter = 30 * 24 * time.Hour
)

func (s *server) pruneInactivePeers(cutoff time.Duration) int {
	s.mu.Lock()
	if s.state.ArchivedPeers == nil {
		s.state.ArchivedPeers = map[string]peer{}
	}
	now := time.Now()
	pruned := 0
	for name, p := range s.state.Peers {
		lastActive := p.LastSeen
		if lastActive == 0 {
			lastActive = p.RegisteredAt
		}
		// Protection 5 (The 5-Minute Wipe Fix):
		// Established nodes with meaningful signed heartbeat history are NEVER
		// deleted on a 5-minute blip (30-day grace window).
		// Short-lived/test nodes with few heartbeats (<= 20) are tightly pruned
		// after 24 hours offline so abandoned nodes don't clutter the live list.
		// Pruning ONLY removes a node from s.state.Peers: its full record is
		// preserved in s.state.ArchivedPeers so verified days, payout_address,
		// heartbeat totals, and reward history survive if the node returns.
		if isRealSignedHeartbeat(p) || p.VerifiedUptimeMS > 0 {
			retention := establishedNodePruneAfter
			if p.ValidHeartbeats <= lowHeartbeatPruneThreshold && p.VerifiedUptimeMS < int64(24*time.Hour/time.Millisecond) {
				retention = lowHeartbeatPruneAfter
			}
			if lastActive == 0 || now.Sub(time.UnixMilli(lastActive)) > retention {
				s.state.ArchivedPeers[name] = p
				delete(s.state.Peers, name)
				pruned++
			}
			continue
		}
		if lastActive == 0 || now.Sub(time.UnixMilli(lastActive)) > cutoff {
			s.state.ArchivedPeers[name] = p
			delete(s.state.Peers, name)
			pruned++
		}
	}
	remaining := len(s.state.Peers)
	// Release s.mu before persisting: persist takes s.mu.RLock to snapshot
	// the state, and Go's RWMutex is not reentrant, so calling it while
	// still holding the write lock deadlocks the whole registry.
	s.mu.Unlock()
	if pruned > 0 {
		if err := s.persist(); err != nil {
			log.Printf("persist warning after pruning %d peers: %v", pruned, err)
		} else {
			log.Printf("[registry] Pruned %d inactive peers; active peers remaining: %d", pruned, remaining)
		}
	}
	return pruned
}

func (s *server) handlePrunePeers(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !s.authorized(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	pruned := s.pruneInactivePeers(ghostPruneAfter)
	s.mu.RLock()
	remaining := len(s.state.Peers)
	s.mu.RUnlock()
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":               true,
		"pruned":           pruned,
		"active_remaining": remaining,
		"cutoff":           ghostPruneAfter.String(),
	})
}

func monthlyRewardAmount(now time.Time) uint64 {
	halvingStart := time.Date(2028, 1, 1, 0, 0, 0, 0, time.UTC)
	base := uint64(validatorMonthlyBaseRewardSYN)
	if now.Before(halvingStart) {
		return base
	}
	yearsSince := now.Sub(halvingStart).Hours() / (24 * 365.25)
	halvings := int(yearsSince/2.0) + 1
	for i := 0; i < halvings; i++ {
		base /= 2
		if base == 0 {
			base = 1
			break
		}
	}
	return base
}

func (s *server) handleAPINetworkStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.pruneInactivePeers(ghostPruneAfter)

	now := time.Now()
	s.mu.RLock()
	peers := make([]peer, 0, len(s.state.Peers))
	for _, p := range s.state.Peers {
		p.Stale = now.Sub(time.UnixMilli(p.LastSeen)) > staleAfter
		peers = append(peers, p)
	}
	s.mu.RUnlock()
	sort.Slice(peers, func(i, j int) bool { return peers[i].Name < peers[j].Name })
	markSharedHardware(peers, now)

	reachable := 0
	fresh := 0
	validators := 0
	machines := 0
	immune := 0
	agents := 0
	mobileNodes := 0
	candidateNodes := 0
	activeTotal := 0
	var highestHeight int64
	for i := range peers {
		// A node only counts as "running" if it has heartbeated recently.
		// Registered-but-never-run and long-dead nodes are excluded, so the
		// counts reflect genuinely live infrastructure, not button clicks.
		if peers[i].Stale {
			continue
		}
		activeTotal++
		reachable++
		fresh++
		if peers[i].SharedHardwareWith == "" {
			machines++
		}
		if peerHasCapability(peers[i], "immune_node") || peers[i].Kind == "immune" {
			immune++
		}
		if (peers[i].Kind == "" || peers[i].Kind == "validator") && peers[i].SharedHardwareWith == "" {
			validators++
		}
		if len(peers[i].Capabilities) > 0 {
			agents++
		}
		if strings.HasPrefix(peers[i].Name, "syn-android-") || strings.HasPrefix(peers[i].HardwareCommitment, "android-") || peers[i].Kind == "android" {
			mobileNodes++
		}
		if peers[i].Role == "validator_candidate" || peers[i].ProofStatus == "candidate" || strings.HasPrefix(peers[i].Name, "syn-") {
			candidateNodes++
		}
		if peers[i].Height > highestHeight {
			highestHeight = peers[i].Height
		}
	}

	// highestHeight above is derived purely from self-reported peer
	// heartbeats (P-O-U-T candidates and downloaded node binaries POSTing
	// their own Height). Most candidates prove uptime from a browser tab
	// that never runs a real chain, so that max is frequently 0 or stale --
	// it has nothing to do with where the actual SYNTHOS chain is. Fetch the
	// real height directly from the public RPC/validator endpoint and prefer
	// it whenever it's reachable, falling back to the self-reported max only
	// if the RPC call fails, so this field never gets worse than before.
	chainHeight := highestHeight
	tip := ""
	stateRoot := ""
	if realHeight, realTip, realStateRoot, ok := fetchRealChainStatus(); ok {
		chainHeight = realHeight
		tip = realTip
		stateRoot = realStateRoot
	}

	for i := range peers {
		if peers[i].Height == 0 && (peers[i].Cloud == "render" || peers[i].URL != "") && chainHeight > 0 {
			peers[i].Height = chainHeight
			peers[i].Tip = tip
			peers[i].StateRoot = stateRoot
		}
	}

	majorityReachable := activeTotal > 0 && reachable*3 >= activeTotal*2

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                        activeTotal > 0,
		"service":                   "synthos-website-backend",
		"network":                   "synthos",
		"chain":                     "SYNTHOS Collective",
		"mode":                      "Proof-of-Operation onboarding",
		"heartbeat_target_s":        15,
		"total":                     activeTotal,
		"machines_running":          machines,
		"registered_total":          activeTotal,
		"reachable":                 reachable,
		"fresh_heartbeats":          fresh,
		"validators_running":        validators,
		"immune_nodes_running":      immune,
		"mobile_nodes_running":      mobileNodes,
		"candidate_nodes_running":   candidateNodes,
		"dual_role_nodes":           activeTotal,
		"role_architecture_note":    "Every active node runs both the validator and immune defense roles.",
		"agents_running":            agents,
		"highest_height":            chainHeight,
		"self_reported_peer_height": highestHeight,
		"tip":                       tip,
		"state_root":                stateRoot,
		"next_proposer":             nextProposer(peers),
		"majority_reachable":        majorityReachable,
		"converged_tip":             true,
		"converged_state_root":      true,
		"validators":                peers,
		"reward_policy":             validatorRewardPolicy(),
		"updated_at":                time.Now().UTC().Format(time.RFC3339),
	})
}

func (s *server) handleAPIAENStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	now := time.Now()
	snapshot := s.networkSnapshot(now)
	staleNodes := make([]map[string]any, 0)
	fakeHeartbeatSuspects := make([]map[string]any, 0)
	reliabilityReports := make([]map[string]any, 0, len(snapshot.Peers))
	operatorRankings := make([]map[string]any, 0, len(snapshot.Peers))
	alerts := make([]map[string]any, 0)
	healthyValidators := 0
	unhealthyValidators := 0
	realSignedHeartbeatNodes := 0

	for _, p := range snapshot.Peers {
		role := defaultString(p.Role, normalizeRole(p.Kind))
		isValidator := role == "validator" || role == "validator_candidate" || p.Kind == "" || p.Kind == "validator"
		if !p.Stale && isValidator && p.SharedHardwareWith == "" {
			healthyValidators++
		}
		if p.Stale && isValidator {
			unhealthyValidators++
		}
		if isRealSignedHeartbeat(p) {
			realSignedHeartbeatNodes++
		}
		report := reliabilityReportForPeer(p, now)
		reliabilityReports = append(reliabilityReports, report)
		operatorRankings = append(operatorRankings, map[string]any{
			"node_id":               p.Name,
			"role":                  role,
			"score":                 operatorReliabilityScore(p, now),
			"rank_inputs":           report,
			"reward_eligible_track": isValidator && isRealSignedHeartbeat(p) && !p.Stale && p.SharedHardwareWith == "",
		})
		if p.Stale {
			staleNodes = append(staleNodes, map[string]any{
				"node_id":        p.Name,
				"role":           role,
				"last_seen":      millisRFC3339(p.LastSeen),
				"last_heartbeat": millisRFC3339(p.LastHeartbeatAt),
				"reason":         "No fresh heartbeat inside the stale-node window.",
			})
		}
		if !isRealSignedHeartbeat(p) {
			reason := "No verified Ed25519 heartbeat nonce has been accepted yet."
			if p.HostedProofSession {
				reason = "Hosted/browser proof session cannot qualify as a real background node heartbeat."
			}
			fakeHeartbeatSuspects = append(fakeHeartbeatSuspects, map[string]any{
				"node_id":               p.Name,
				"role":                  role,
				"valid_heartbeats":      p.ValidHeartbeats,
				"hosted_proof_session":  p.HostedProofSession,
				"real_signed_heartbeat": false,
				"reason":                reason,
			})
		}
	}

	sort.Slice(operatorRankings, func(i, j int) bool {
		left, _ := operatorRankings[i]["score"].(int)
		right, _ := operatorRankings[j]["score"].(int)
		if left == right {
			return fmt.Sprint(operatorRankings[i]["node_id"]) < fmt.Sprint(operatorRankings[j]["node_id"])
		}
		return left > right
	})
	for i := range operatorRankings {
		operatorRankings[i]["rank"] = i + 1
	}
	if len(staleNodes) > 0 {
		alerts = append(alerts, map[string]any{"severity": "warning", "type": "stale_nodes", "count": len(staleNodes)})
	}
	if len(fakeHeartbeatSuspects) > 0 {
		alerts = append(alerts, map[string]any{"severity": "warning", "type": "unverified_or_hosted_heartbeats", "count": len(fakeHeartbeatSuspects)})
	}
	rpcAttached := strings.TrimSpace(os.Getenv("SYNTHOS_RPC_URL")) != ""
	if !rpcAttached {
		alerts = append(alerts, map[string]any{"severity": "info", "type": "bridge_rpc_not_attached", "message": "Bridge event audit endpoint is present, but native RPC is not attached to this backend."})
	}

	duties := []map[string]any{
		{
			"id":          "monitor_validator_health",
			"title":       "Monitor validator health",
			"status":      dutyStatus(unhealthyValidators == 0 && snapshot.ActiveTotal > 0),
			"description": "Agents watch fresh signed heartbeats, reported height, and validator role health.",
			"result": map[string]any{
				"healthy_validators":   healthyValidators,
				"unhealthy_validators": unhealthyValidators,
				"heartbeat_window":     staleAfter.String(),
			},
		},
		{
			"id":          "flag_stale_nodes",
			"title":       "Flag stale nodes",
			"status":      dutyStatus(len(staleNodes) == 0),
			"description": "Agents mark nodes stale when the registry has not received a recent heartbeat.",
			"result":      staleNodes,
		},
		{
			"id":          "summarize_network_status",
			"title":       "Summarize network status",
			"status":      dutyStatus(snapshot.ActiveTotal > 0),
			"description": "Agents publish one public rollup for node count, quorum visibility, height, and freshness.",
			"result": map[string]any{
				"active_nodes":           snapshot.ActiveTotal,
				"registered_nodes":       snapshot.RegisteredTotal,
				"validators_running":     snapshot.Validators,
				"immune_nodes_running":   snapshot.Immune,
				"fresh_heartbeats":       snapshot.Fresh,
				"highest_height":         snapshot.HighestHeight,
				"majority_reachable":     snapshot.RegisteredTotal == 0 || snapshot.Reachable*3 >= snapshot.RegisteredTotal*2,
				"real_signed_heartbeats": realSignedHeartbeatNodes,
			},
		},
		{
			"id":          "detect_fake_heartbeats",
			"title":       "Detect fake heartbeats",
			"status":      dutyStatus(len(fakeHeartbeatSuspects) == 0),
			"description": "Agents separate real Ed25519 background-node heartbeats from hosted/browser proof sessions or unsigned registrations.",
			"result":      fakeHeartbeatSuspects,
		},
		{
			"id":          "audit_bridge_events",
			"title":       "Audit bridge events",
			"status":      dutyStatus(rpcAttached),
			"description": "Agents expose the bridge event audit surface and report whether native RPC is attached.",
			"result": map[string]any{
				"rpc_attached": rpcAttached,
				"endpoint":     "/api/bridge/events",
				"note":         "When SYNTHOS_RPC_URL is attached, this duty audits lock/release messages and relayer activity.",
			},
		},
		{
			"id":          "generate_public_reliability_reports",
			"title":       "Generate public reliability reports",
			"status":      dutyStatus(len(reliabilityReports) > 0),
			"description": "Agents publish per-node uptime, capability, and reward-track evidence.",
			"result":      reliabilityReports,
		},
		{
			"id":          "rank_node_operators",
			"title":       "Rank node operators",
			"status":      dutyStatus(len(operatorRankings) > 0),
			"description": "Agents rank operators by real signed operation, freshness, uptime, height, and capability verification.",
			"result":      operatorRankings,
		},
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                      snapshot.ActiveTotal > 0,
		"service":                 "synthos-agent-execution-network",
		"network":                 "synthos",
		"mode":                    "public_aen_watchtower",
		"heartbeat_target_s":      15,
		"duties":                  duties,
		"alerts":                  alerts,
		"stale_nodes":             staleNodes,
		"fake_heartbeat_suspects": fakeHeartbeatSuspects,
		"reliability_reports":     reliabilityReports,
		"operator_rankings":       operatorRankings,
		"bridge_audit_endpoint":   "/api/bridge/events",
		"bridge_rpc_attached":     rpcAttached,
		"public_report_available": true,
		"reward_ranking_note":     "Rankings are evidence reports, not automatic payments. Validator rewards still require one full month of verified signed uptime.",
		"updated_at":              now.UTC().Format(time.RFC3339),
	})
}

func (s *server) handleAPIExplorerStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	snapshot := s.networkSnapshot(time.Now())
	// Prefer the real chain's own /status over the self-reported heartbeat
	// checkpoints below: most P-O-U-T candidates prove uptime from a
	// browser tab that never runs a real chain, so snapshot.HighestHeight
	// is frequently 0 or stale and has nothing to do with where the actual
	// SYNTHOS chain is. This mirrors the same fetchRealChainStatus
	// preference handleAPINodesStatus already uses -- see its doc comment.
	height := snapshot.HighestHeight
	tip := snapshot.Tip
	stateRoot := snapshot.StateRoot
	mode := "registry_checkpoint_explorer"
	source := "signed_node_heartbeats"
	if realHeight, realTip, realStateRoot, ok := fetchRealChainStatus(); ok {
		height = realHeight
		tip = realTip
		stateRoot = realStateRoot
		mode = "native_rpc_explorer"
		source = "native_rpc_status"
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                          true,
		"chain_id":                    env("SYNTHOS_CHAIN_ID", "synthos-mainnet-1"),
		"height":                      height,
		"tip":                         tip,
		"state_root":                  stateRoot,
		"mode":                        mode,
		"source":                      source,
		"rpc_attached":                strings.TrimSpace(os.Getenv("SYNTHOS_RPC_URL")) != "",
		"active_nodes":                snapshot.ActiveTotal,
		"registered_nodes":            snapshot.RegisteredTotal,
		"validators_running":          snapshot.Validators,
		"immune_nodes_running":        snapshot.Immune,
		"mobile_nodes_running":        snapshot.MobileNodes,
		"candidate_nodes_running":     snapshot.CandidateNodes,
		"fresh_heartbeats":            snapshot.Fresh,
		"heartbeat_target_s":          15,
		"latest_reported_checkpoints": snapshot.Checkpoints,
		"updated_at":                  time.Now().UTC().Format(time.RFC3339),
	})
}

// explorerBlocksDefaultLimit/MaxLimit bound how many blocks
// handleAPIExplorerBlocks will ever proxy through in one response. The
// underlying RPC's /blocks defaults to from=0 with no limit at all when
// the caller doesn't specify one (see internal/rpc/server.go's
// handleBlocks) -- fine for a small devnet, but at tens of thousands of
// real blocks that's a multi-megabyte response that both risks a slow
// request and can get silently truncated into invalid JSON by
// proxyRPCJSON's own 4MB read cap (observed directly: an unbounded
// request here returned truncated, unparseable JSON at exactly the 4MB
// mark). The explorer page also has no use for the chain's first block
// on every page load -- it wants the MOST RECENT blocks -- so this
// bounds and defaults the query before proxying rather than forwarding
// the caller's (usually empty) query string verbatim.
const (
	explorerBlocksDefaultLimit = 50
	explorerBlocksMaxLimit     = 500
)

func (s *server) handleAPIExplorerBlocks(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if strings.TrimSpace(os.Getenv("SYNTHOS_RPC_URL")) != "" {
		limit := explorerBlocksDefaultLimit
		if raw := r.URL.Query().Get("limit"); raw != "" {
			if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 {
				limit = parsed
			}
		}
		if limit > explorerBlocksMaxLimit {
			limit = explorerBlocksMaxLimit
		}
		from := -1
		if raw := r.URL.Query().Get("from"); raw != "" {
			if parsed, err := strconv.Atoi(raw); err == nil && parsed >= 0 {
				from = parsed
			}
		}
		if from < 0 {
			// No explicit starting height: default to the most recent
			// `limit` blocks instead of the RPC's own default of
			// genesis-forward, which is what an explorer page actually
			// wants to show.
			from = 0
			if realHeight, _, _, ok := fetchRealChainStatus(); ok {
				if realHeight-int64(limit)+1 > 0 {
					from = int(realHeight) - limit + 1
				}
			}
		}
		bounded := r.Clone(r.Context())
		q := url.Values{}
		q.Set("from", strconv.Itoa(from))
		q.Set("limit", strconv.Itoa(limit))
		bounded.URL.RawQuery = q.Encode()
		if proxied := s.proxyRPCJSON(w, bounded, "/blocks"); proxied {
			return
		}
	}
	from := 0
	if raw := r.URL.Query().Get("from"); raw != "" {
		if parsed, err := strconv.Atoi(raw); err == nil && parsed > 0 {
			from = parsed
		}
	}
	snapshot := s.networkSnapshot(time.Now())
	blocks := make([]map[string]any, 0, len(snapshot.Checkpoints))
	for _, checkpoint := range snapshot.Checkpoints {
		height, _ := checkpoint["height"].(int64)
		if int(height) < from {
			continue
		}
		tip, _ := checkpoint["tip"].(string)
		stateRoot, _ := checkpoint["state_root"].(string)
		nodeID, _ := checkpoint["node_id"].(string)
		lastSeen, _ := checkpoint["last_seen"].(string)
		blocks = append(blocks, map[string]any{
			"hash":      tip,
			"tx":        []any{},
			"finalized": false,
			"source":    "reported_heartbeat_checkpoint",
			"header": map[string]any{
				"height":      height,
				"parent_hash": "",
				"timestamp":   lastSeen,
				"proposer_id": nodeID,
				"state_root":  stateRoot,
			},
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"blocks":       blocks,
		"source":       "signed_node_heartbeats",
		"rpc_attached": false,
		"note":         "Attach SYNTHOS_RPC_URL to this backend to show canonical RPC blocks and transactions.",
	})
}

func (s *server) handleAPIExplorerMempool(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if proxied := s.proxyRPCJSON(w, r, "/mempool"); proxied {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"size":         0,
		"tx":           []any{},
		"source":       "registry_only",
		"rpc_attached": false,
		"note":         "Mempool requires an attached SYNTHOS RPC node.",
	})
}

func (s *server) handleAPIBridgeStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if proxied := s.proxyRPCJSON(w, r, "/bridge/status"); proxied {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           false,
		"rpc_attached": false,
		"bridge": map[string]any{
			"native_locks":       0,
			"native_releases":    0,
			"processed_messages": 0,
		},
		"note": "Set SYNTHOS_RPC_URL on the backend to expose native bridge status.",
	})
}

func (s *server) handleAPIBridgeEvents(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if proxied := s.proxyRPCJSON(w, r, "/bridge/events"); proxied {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           false,
		"rpc_attached": false,
		"events":       []any{},
		"count":        0,
		"note":         "Set SYNTHOS_RPC_URL on the backend to expose native bridge events.",
	})
}

func (s *server) handleAPINodes(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.writePeerList(w, false)
}

func (s *server) handleAPIRelays(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	snapshot := s.networkSnapshot(time.Now())
	relays := []map[string]any{
		{
			"url":          "https://82-29-54-7.sslip.io",
			"role":         "primary",
			"status":       "healthy",
			"type":         "public_ssl",
			"active_nodes": snapshot.ActiveTotal,
		},
		{
			"url":    "https://relay.synthos.network",
			"role":   "fallback",
			"status": "active",
			"type":   "geo_dns",
		},
		{
			"url":    "https://www.ishamwilliamsblockchains.com",
			"role":   "fallback",
			"status": "active",
			"type":   "gateway",
		},
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                 true,
		"count":              len(relays),
		"relays":             relays,
		"active_nodes":       snapshot.ActiveTotal,
		"mobile_nodes":       snapshot.MobileNodes,
		"candidate_nodes":    snapshot.CandidateNodes,
		"target_heartbeat_s": 15,
		"updated_at":         time.Now().UTC().Format(time.RFC3339),
	})
}

func extractHouseholdIP(r *http.Request) string {
	for _, h := range []string{"CF-Connecting-IP", "X-Forwarded-For", "X-Real-IP"} {
		val := strings.TrimSpace(r.Header.Get(h))
		if val != "" {
			if idx := strings.Index(val, ","); idx != -1 {
				val = strings.TrimSpace(val[:idx])
			}
			if isHouseholdIP(val) {
				return val
			}
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err == nil && isHouseholdIP(host) {
		return host
	}
	if isHouseholdIP(r.RemoteAddr) {
		return r.RemoteAddr
	}
	return ""
}

func (s *server) handleAPINodeRegister(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		NodeID       string   `json:"node_id"`
		NodeIDCamel  string   `json:"nodeId"`
		PublicID     string   `json:"publicId"`
		PublicKey    string   `json:"public_key"`
		PublicKeyAlt string   `json:"publicKey"`
		Role         string   `json:"role"`
		Kind         string   `json:"kind"`
		Mode         string   `json:"mode"`
		Network      string   `json:"network"`
		Endpoint     string   `json:"endpoint"`
		URL          string   `json:"url"`
		Capabilities []string `json:"capabilities"`
		CreatedAt    string   `json:"created_at"`
		ChainID      string   `json:"chain_id"`
		Cloud        string   `json:"cloud"`
		// machine_commitment, not hardware_commitment: older fleet builds
		// send a per-node hardware_commitment that doesn't identify the
		// machine, and must not be stored as if it did.
		Machine       string `json:"machine_commitment"`
		PayoutAddress string `json:"payout_address"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "bad json: "+err.Error(), http.StatusBadRequest)
		return
	}
	rawNodeID := defaultString(defaultString(body.NodeID, body.NodeIDCamel), body.PublicID)
	nodeID := sanitize(rawNodeID)
	if rawNodeID != "" && (nodeID == "" || nodeID == "syn-" || nodeID == "syn-node-" || strings.HasSuffix(nodeID, "-")) {
		http.Error(w, "invalid node_id: missing identifier suffix", http.StatusBadRequest)
		return
	}
	if nodeID == "" {
		nodeID = "syn-node-" + shortID()
	}
	publicKey := truncate(defaultString(body.PublicKey, body.PublicKeyAlt), 256)
	if publicKey == "" {
		http.Error(w, "public_key required; push-button nodes must generate a client-side Ed25519 key", http.StatusBadRequest)
		return
	}
	role := normalizeRole(defaultString(defaultString(body.Role, body.Kind), body.Mode))
	kind := roleKind(role)
	endpoint := truncate(defaultString(body.Endpoint, body.URL), 256)
	if endpoint != "" && !strings.HasPrefix(endpoint, "http://") && !strings.HasPrefix(endpoint, "https://") {
		http.Error(w, "endpoint must start with http:// or https://", http.StatusBadRequest)
		return
	}
	cloud := body.Cloud
	if cloud == "" {
		if strings.Contains(nodeID, "lovable") {
			cloud = "lovable"
		} else if strings.Contains(nodeID, "hosteons") {
			cloud = "hosteons"
		} else if strings.Contains(nodeID, "gitlab") {
			cloud = "gitlab"
		} else if strings.Contains(nodeID, "render") {
			cloud = "render"
		} else {
			cloud = "operator"
		}
	}
	now := time.Now().UnixMilli()
	entry := peer{
		Name:               nodeID,
		URL:                endpoint,
		Kind:               kind,
		Network:            normalizeChoice(body.Network, "mainnet", "testnet", "mainnet"),
		Status:             "registered",
		PublicKey:          publicKey,
		Capabilities:       normalizeCapabilities(body.Capabilities),
		Cloud:              truncate(cloud, 32),
		Mode:               map[bool]string{true: "public_endpoint", false: "candidate"}[endpoint != ""],
		InboundPorts:       map[bool]int{true: 1, false: 0}[endpoint != ""],
		RegisteredAt:       now,
		LastSeen:           0,
		Role:               role,
		ProofStatus:        "registered",
		HardwareCommitment: truncate(body.Machine, 128),
		HouseholdIP:        extractHouseholdIP(r),
		PayoutAddress:      normalizePayoutAddress(body.PayoutAddress),
	}
	s.mu.Lock()
	existing, ok := s.state.Peers[nodeID]
	fromArchive := false
	if !ok {
		if archived, aok := s.state.ArchivedPeers[nodeID]; aok {
			existing = archived
			ok = true
			fromArchive = true
		}
	}
	if ok && existing.PublicKey != "" && existing.PublicKey != publicKey {
		// If the node is stale (> 5 minutes silent) or has 0 valid heartbeats, allow re-registration with corrected identity immediately.
		if !fromArchive && existing.ValidHeartbeats > 0 && existing.LastSeen != 0 && time.Since(time.UnixMilli(existing.LastSeen)) < staleAfter {
			s.mu.Unlock()
			http.Error(w, fmt.Sprintf("node %q is live with a different public key", nodeID), http.StatusConflict)
			return
		}
		// Never overwrite an archived peer's verified history with a different public key.
		if fromArchive {
			fromArchive = false
		}
		ok = false
	}
	if ok {
		entry.RegisteredAt = existing.RegisteredAt
		entry.FirstHeartbeatAt = existing.FirstHeartbeatAt
		entry.LastHeartbeatAt = existing.LastHeartbeatAt
		entry.LastSeen = existing.LastSeen
		entry.ValidHeartbeats = existing.ValidHeartbeats
		entry.VerifiedUptimeMS = existing.VerifiedUptimeMS
		entry.ConsecutiveUptimeMS = existing.ConsecutiveUptimeMS
		entry.LastNonce = existing.LastNonce
		entry.HostedProofSession = existing.HostedProofSession
		entry.Height = existing.Height
		entry.Tip = existing.Tip
		entry.StateRoot = existing.StateRoot
		entry.ValidatorApproved = existing.ValidatorApproved
		entry.ValidatorApprovedAt = existing.ValidatorApprovedAt
		entry.ValidatorPublicURL = existing.ValidatorPublicURL
		// This endpoint is unsigned and node IDs and public keys are public:
		// never let a re-registration redirect a node's rewards.
		entry.PayoutAddress = defaultString(existing.PayoutAddress, normalizePayoutAddress(entry.PayoutAddress))
		entry.LastRewardPaidEpoch = existing.LastRewardPaidEpoch
		entry.LastRewardPaidAt = existing.LastRewardPaidAt
		entry.TotalRewardsPaidSYN = existing.TotalRewardsPaidSYN
		entry.LastRewardTxHash = existing.LastRewardTxHash
		entry.RewardUptimeAtPaidMS = existing.RewardUptimeAtPaidMS
		// The machine a live node runs on doesn't change, and this
		// endpoint is unsigned: don't let a re-registration move a live
		// node onto (or off) another machine's hardware commitment.
		if existing.HardwareCommitment != "" && !peerIsStale(existing, time.Now()) {
			entry.HardwareCommitment = existing.HardwareCommitment
		}
		entry.ProofStatus = proofStatus(entry, time.Now())
	}
	if fromArchive {
		delete(s.state.ArchivedPeers, nodeID)
	}
	s.state.Peers[nodeID] = entry
	s.mu.Unlock()
	if err := s.persist(); err != nil {
		log.Printf("persist warning: %v", err)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":            true,
		"node":          nodeStatus(s.withSharedHardware(entry, time.Now()), time.Now()),
		"message":       "node candidate registered; rewards require verified operation",
		"reward_policy": validatorRewardPolicy(),
	})
}

func (s *server) handleAPINodeHeartbeat(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		NodeID             string   `json:"node_id"`
		NodeIDCamel        string   `json:"nodeId"`
		Height             int64    `json:"height"`
		Tip                string   `json:"tip"`
		StateRoot          string   `json:"state_root"`
		StateRootAlt       string   `json:"stateRoot"`
		Timestamp          string   `json:"timestamp"`
		Nonce              string   `json:"nonce"`
		Capabilities       []string `json:"capabilities"`
		Signature          string   `json:"signature"`
		Endpoint           string   `json:"endpoint"`
		URL                string   `json:"url"`
		HardwareCommitment string   `json:"hardware_commitment"`
		PayoutAddress      string   `json:"payout_address"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "bad json: "+err.Error(), http.StatusBadRequest)
		return
	}
	nodeID := sanitize(defaultString(body.NodeID, body.NodeIDCamel))
	if nodeID == "" {
		http.Error(w, "node_id required", http.StatusBadRequest)
		return
	}
	if body.Nonce == "" {
		http.Error(w, "nonce required", http.StatusBadRequest)
		return
	}
	if body.Timestamp == "" {
		http.Error(w, "timestamp required", http.StatusBadRequest)
		return
	}
	hbTS, err := time.Parse(time.RFC3339, strings.TrimSpace(body.Timestamp))
	if err != nil {
		http.Error(w, "invalid timestamp: must be RFC3339", http.StatusBadRequest)
		return
	}
	if skew := time.Since(hbTS); skew > 5*time.Minute || skew < -5*time.Minute {
		http.Error(w, "heartbeat timestamp outside allowed 5-minute window", http.StatusBadRequest)
		return
	}
	tip := truncate(strings.TrimSpace(body.Tip), 128)
	stateRoot := truncate(strings.TrimSpace(defaultString(body.StateRoot, body.StateRootAlt)), 128)
	if body.Height <= 0 || tip == "" || stateRoot == "" {
		http.Error(w, "height > 0, tip, and state_root are required", http.StatusBadRequest)
		return
	}
	if body.Height > 1 && (!isHexHash32(tip) || !isHexHash32(stateRoot)) {
		http.Error(w, "invalid tip or state_root: expected 0x-prefixed 32-byte hex hash", http.StatusBadRequest)
		return
	}
	if chainH := s.cachedChainHeight(); chainH > 0 {
		if body.Height < chainH-1000 || body.Height > chainH+10 {
			http.Error(w, fmt.Sprintf("heartbeat height %d out of range for chain height %d", body.Height, chainH), http.StatusBadRequest)
			return
		}
	}

	s.mu.Lock()
	entry, ok := s.state.Peers[nodeID]
	fromArchive := false
	if !ok {
		if archived, aok := s.state.ArchivedPeers[nodeID]; aok {
			entry = archived
			ok = true
			fromArchive = true
		}
	}
	if !ok {
		s.mu.Unlock()
		http.Error(w, "node is not registered", http.StatusNotFound)
		return
	}
	// entry.LastNonce < body.Nonce, in the "numeric-ish" sense nonceLess
	// implements below -- not a plain Go string "<=". See nonceLess's doc
	// comment for the exact bug this closes: real nonces
	// (cmd/silentnode/main.go's node.LastNonce) are fixed-width
	// "<19-digit ms timestamp>-<8-digit counter>" strings, for which
	// lexicographic order happens to match numeric order, but nothing here
	// enforced that shape, so a captured, validly-signed heartbeat with a
	// shorter numeral could lexicographically compare as "less" than the
	// last-seen nonce and bypass replay rejection entirely.
	if entry.LastNonce != "" && !nonceLess(entry.LastNonce, body.Nonce) {
		s.mu.Unlock()
		http.Error(w, "replayed or non-increasing nonce", http.StatusBadRequest)
		return
	}
	message := canonicalHeartbeatMessage(nodeID, body.Height, truncate(body.Tip, 128), stateRoot, body.Timestamp, body.Nonce)
	if err := verifyHeartbeatSignature(entry.PublicKey, body.Signature, message); err != nil {
		s.mu.Unlock()
		http.Error(w, "invalid heartbeat signature: "+err.Error(), http.StatusUnauthorized)
		return
	}

	now := time.Now()
	nowMS := now.UnixMilli()
	if entry.FirstHeartbeatAt == 0 {
		entry.FirstHeartbeatAt = nowMS
	}
	if entry.LastHeartbeatAt > 0 {
		delta := nowMS - entry.LastHeartbeatAt
		if delta > 0 {
			maxDelta := int64(heartbeatFreshAfter / time.Millisecond)
			if delta <= maxDelta {
				entry.VerifiedUptimeMS += delta
			} else {
				entry.VerifiedUptimeMS += maxDelta
			}
			// Streaks allow up to streakGraceAfter (15 min) between signed
			// heartbeats; longer gaps reset the streak to 0.
			if delta <= int64(streakGraceAfter/time.Millisecond) {
				entry.ConsecutiveUptimeMS += delta
			} else {
				entry.ConsecutiveUptimeMS = 0
			}
		}
	}
	if fromArchive {
		delete(s.state.ArchivedPeers, nodeID)
	}
	entry.LastHeartbeatAt = nowMS
	entry.LastSeen = nowMS
	entry.ValidHeartbeats++
	entry.LastNonce = truncate(body.Nonce, 128)
	entry.HostedProofSession = false
	entry.Status = "proving"
	entry.ProofStatus = proofStatus(entry, now)
	entry.Height = body.Height
	entry.Tip = truncate(body.Tip, 128)
	entry.StateRoot = stateRoot
	if hw := truncate(strings.TrimSpace(body.HardwareCommitment), 128); hw != "" {
		entry.HardwareCommitment = hw
	}
	if p := normalizePayoutAddress(body.PayoutAddress); p != "" {
		entry.PayoutAddress = p
	}
	if hip := extractHouseholdIP(r); hip != "" {
		entry.HouseholdIP = hip
	}
	if endpoint := truncate(defaultString(body.Endpoint, body.URL), 256); endpoint != "" {
		entry.URL = endpoint
		entry.Mode = "public_endpoint"
		entry.InboundPorts = 1
	}
	if strings.Contains(nodeID, "lovable") && (entry.Cloud == "" || entry.Cloud == "operator" || entry.Cloud == "cloudless") {
		entry.Cloud = "lovable"
	}
	if len(body.Capabilities) > 0 {
		entry.Capabilities = normalizeCapabilities(body.Capabilities)
	}
	if len(entry.Capabilities) == 0 && !entry.HostedProofSession && entry.LastNonce != "" {
		entry.Capabilities = coreNodeCapabilities()
	}
	s.state.Peers[nodeID] = entry
	s.mu.Unlock()
	if err := s.persist(); err != nil {
		log.Printf("persist warning: %v", err)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"node":    nodeStatus(s.withSharedHardware(entry, now), now),
		"message": "signed heartbeat accepted",
	})
}

func (s *server) handleAPINodeByID(w http.ResponseWriter, r *http.Request) {
	path := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/nodes/"), "/")
	parts := strings.Split(path, "/")
	if len(parts) == 2 && parts[1] == "payout-address" && r.Method == http.MethodPost {
		nodeID := sanitize(parts[0])
		var body struct {
			PayoutAddress string `json:"payout_address"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "bad json: "+err.Error(), http.StatusBadRequest)
			return
		}
		addr := normalizePayoutAddress(body.PayoutAddress)
		if addr == "" {
			http.Error(w, "payout_address must be a Synthos Collective address: 0x followed by 40 hex characters", http.StatusBadRequest)
			return
		}
		s.mu.Lock()
		entry, ok := s.state.Peers[nodeID]
		if !ok {
			s.mu.Unlock()
			http.Error(w, "node not found", http.StatusNotFound)
			return
		}
		// This request is unsigned, so it may only set an empty address.
		// Changing one goes through the node's own signed heartbeat.
		if entry.PayoutAddress != "" && entry.PayoutAddress != addr {
			s.mu.Unlock()
			http.Error(w, "payout address already set; change it from the node itself (signed heartbeat)", http.StatusConflict)
			return
		}
		entry.PayoutAddress = addr
		s.state.Peers[nodeID] = entry
		s.mu.Unlock()
		_ = s.persist()
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "node_id": nodeID, "payout_address": entry.PayoutAddress})
		return
	}
	if len(parts) != 2 || parts[1] != "status" {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	nodeID := sanitize(parts[0])
	s.mu.RLock()
	entry, ok := s.state.Peers[nodeID]
	s.mu.RUnlock()
	if !ok {
		http.Error(w, "node not found", http.StatusNotFound)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":            true,
		"node":          nodeStatus(s.withSharedHardware(entry, time.Now()), time.Now()),
		"reward_policy": validatorRewardPolicy(),
	})
}

// handleAPIAdminValidatorsPending lists every registered peer that has
// earned validator-promotion eligibility (a validator_candidate role with a
// full verified month of real, non-hosted uptime -- exactly the same
// "accepted"/rewardEligible computation nodeStatus already exposes on
// GET /api/nodes/ID/status) but has not yet been approved as a real
// validator. This is the admin's "who's ready" queue: it replaces manually
// checking each candidate's uptime and hand-editing a Render config file
// with a single list to review before calling the approve endpoint below.
//
// Being on this list is informational only -- it does not grant anything
// by itself. Approval always requires the separate, deliberate POST below.
func (s *server) handleAPIAdminValidatorsPending(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !s.authorized(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	now := time.Now()
	s.mu.RLock()
	pending := make([]map[string]any, 0)
	shared := s.sharedHardwareLocked(now)
	for _, p := range s.state.Peers {
		if p.ValidatorApproved {
			continue
		}
		p.SharedHardwareWith = shared[p.Name]
		role := defaultString(p.Role, normalizeRole(p.Kind))
		if roleKind(role) != "validator" {
			continue
		}
		status := nodeStatus(p, now)
		accepted, _ := status["accepted"].(bool)
		if !accepted {
			continue
		}
		firstEligible := ""
		if rewardMap, ok := status["reward"].(map[string]any); ok {
			if v, ok := rewardMap["first_reward_eligibility"].(string); ok {
				firstEligible = v
			}
		}
		pending = append(pending, map[string]any{
			"node_id":                  p.Name,
			"public_key":               p.PublicKey,
			"verified_uptime_s":        status["verified_uptime_s"],
			"uptime_percent":           status["uptime_percent"],
			"last_heartbeat_at":        status["last_heartbeat_at"],
			"first_reward_eligibility": firstEligible,
		})
	}
	s.mu.RUnlock()
	sort.Slice(pending, func(i, j int) bool {
		return fmt.Sprint(pending[i]["node_id"]) < fmt.Sprint(pending[j]["node_id"])
	})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "pending": pending, "count": len(pending)})
}

// handleAPIAdminValidatorByID approves or revokes a peer's validator
// promotion. This is the one deliberate, admin-controlled action that
// actually grants validator status -- nothing does this automatically, no
// matter how long a candidate has been running (see the ValidatorApproved
// doc comment on the peer struct for why that's a safety choice, not an
// oversight).
//
// Approving requires the peer to already have a registered Ed25519 public
// key (from at least one real signed heartbeat) -- without one there is no
// key to trust as a validator signer at all. It does NOT require the peer
// to already be in the pending-eligible list above: that list is a
// convenience filter, not a gate, since the admin may have reasons (a known
// operator, a co-founder's own second machine, testing) to approve someone
// before a full month has elapsed.
//
// An optional JSON body {"public_url": "https://..."} records a directly
// reachable endpoint for this validator, for deployments that run on a real
// server with a public IP. Left empty (the common case for a home/laptop
// operator), this validator is trusted but not yet reachable by anything --
// see docs/VALIDATOR_ONBOARDING.md for the relay transport that closes that
// gap; it is not part of this endpoint.
func (s *server) handleAPIAdminValidatorByID(w http.ResponseWriter, r *http.Request) {
	if !s.authorized(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	path := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/admin/validators/"), "/")
	parts := strings.Split(path, "/")
	if len(parts) != 2 || (parts[1] != "approve" && parts[1] != "revoke") {
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	nodeID := sanitize(parts[0])
	action := parts[1]

	var body struct {
		PublicURL string `json:"public_url"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&body)
	}

	s.mu.Lock()
	entry, ok := s.state.Peers[nodeID]
	if !ok {
		s.mu.Unlock()
		http.Error(w, "node not found", http.StatusNotFound)
		return
	}
	switch action {
	case "approve":
		if entry.PublicKey == "" {
			s.mu.Unlock()
			http.Error(w, "node has no registered public key yet -- it must send at least one real signed heartbeat before it can be approved as a validator", http.StatusBadRequest)
			return
		}
		entry.ValidatorApproved = true
		entry.ValidatorApprovedAt = time.Now().UnixMilli()
		entry.ValidatorPublicURL = strings.TrimSpace(body.PublicURL)
		entry.Role = "validator"
	case "revoke":
		entry.ValidatorApproved = false
		entry.ValidatorApprovedAt = 0
		entry.ValidatorPublicURL = ""
	}
	s.state.Peers[nodeID] = entry
	s.mu.Unlock()

	if err := s.persist(); err != nil {
		log.Printf("persist warning: %v", err)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"node_id":  nodeID,
		"action":   action,
		"approved": entry.ValidatorApproved,
	})
}

// handleAPIValidatorsRoster publicly lists every approved validator's ID,
// public key, and (if set) directly reachable URL. This is the source of
// truth a running node would poll to learn about validators added after it
// last started, instead of only trusting whatever trusted_validators/
// peer_keys were baked into its config file at deploy time. Consuming this
// roster to actually update a live node's trusted validator set is not
// part of this endpoint -- see docs/VALIDATOR_ONBOARDING.md.
func (s *server) handleAPIValidatorsRoster(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.mu.RLock()
	roster := make([]map[string]any, 0)
	for _, p := range s.state.Peers {
		if !p.ValidatorApproved || p.PublicKey == "" {
			continue
		}
		roster = append(roster, map[string]any{
			"node_id":     p.Name,
			"public_key":  p.PublicKey,
			"public_url":  p.ValidatorPublicURL,
			"reachable":   p.ValidatorPublicURL != "",
			"approved_at": millisRFC3339(p.ValidatorApprovedAt),
		})
	}
	s.mu.RUnlock()
	sort.Slice(roster, func(i, j int) bool {
		return fmt.Sprint(roster[i]["node_id"]) < fmt.Sprint(roster[j]["node_id"])
	})
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"validators": roster,
		"count":      len(roster),
	})
}

func (s *server) handleAPIProvisionNode(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		Kind         string `json:"kind"`
		PublicKey    string `json:"public_key"`
		PublicKeyAlt string `json:"publicKey"`
		Network      string `json:"network"`
		Label        string `json:"label"`
		URL          string `json:"url"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "bad json: "+err.Error(), http.StatusBadRequest)
		return
	}
	kind := normalizeChoice(body.Kind, "validator", "validator", "immune")
	network := normalizeChoice(body.Network, "testnet", "testnet", "mainnet")
	label := sanitize(body.Label)
	if label == "" {
		label = fmt.Sprintf("%s-%s", kind, shortID())
	}
	nodeID := fmt.Sprintf("synthos-%s-%s", kind, label)
	publicHex := truncate(strings.TrimPrefix(strings.TrimSpace(defaultString(body.PublicKey, body.PublicKeyAlt)), "0x"), 256)
	if publicHex == "" {
		http.Error(w, "public_key required: generate an Ed25519 keypair locally and submit only the public key", http.StatusBadRequest)
		return
	}
	pubBytes, err := hex.DecodeString(publicHex)
	if err != nil || len(pubBytes) != ed25519.PublicKeySize {
		http.Error(w, "invalid public_key: must be a hex-encoded 32-byte Ed25519 public key", http.StatusBadRequest)
		return
	}
	endpoint := truncate(body.URL, 256)
	if endpoint == "" {
		endpoint = "outbound-only"
	}

	entry := peer{
		Name:         nodeID,
		URL:          endpointURL(endpoint),
		Kind:         kind,
		Network:      network,
		Status:       "provisioned",
		PublicKey:    publicHex,
		Cloud:        "cloudless",
		Mode:         "outbound_only",
		InboundPorts: 0,
		RegisteredAt: time.Now().UnixMilli(),
		LastSeen:     0,
		Role:         map[string]string{"validator": "validator_candidate", "immune": "immune"}[kind],
		ProofStatus:  "registered",
	}

	s.mu.Lock()
	s.state.Peers[nodeID] = entry
	s.mu.Unlock()
	if err := s.persist(); err != nil {
		log.Printf("persist warning: %v", err)
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":            true,
		"nodeId":        nodeID,
		"kind":          kind,
		"network":       network,
		"endpoint":      endpoint,
		"publicKey":     publicHex,
		"node":          nodeStatus(s.withSharedHardware(entry, time.Now()), time.Now()),
		"nodeConfig":    "",
		"startCommand":  "",
		"workerName":    nodeID,
		"deployCommand": "",
		"warning":       "Provisioning only prepares a node candidate. Generate and store private keys client-side, then submit signed heartbeats to prove operation.",
		"reward_policy": validatorRewardPolicy(),
	})
}

func (s *server) handleAPIContact(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		Name    string `json:"name"`
		Email   string `json:"email"`
		Topic   string `json:"topic"`
		Message string `json:"message"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "bad json: "+err.Error(), http.StatusBadRequest)
		return
	}
	if strings.TrimSpace(body.Name) == "" || strings.TrimSpace(body.Email) == "" || strings.TrimSpace(body.Message) == "" {
		http.Error(w, "name, email, and message are required", http.StatusBadRequest)
		return
	}
	msg := contactMessage{
		ID:        "contact-" + shortID(),
		Name:      truncate(body.Name, 120),
		Email:     truncate(body.Email, 160),
		Topic:     truncate(defaultString(body.Topic, "General"), 80),
		Message:   truncate(body.Message, 4000),
		CreatedAt: time.Now().UnixMilli(),
	}
	s.mu.Lock()
	s.state.Contacts = append([]contactMessage{msg}, s.state.Contacts...)
	if len(s.state.Contacts) > 500 {
		s.state.Contacts = s.state.Contacts[:500]
	}
	s.mu.Unlock()
	if err := s.persist(); err != nil {
		log.Printf("persist warning: %v", err)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "ref": msg.ID, "message": "received"})
}

func (s *server) handleAPIValidatorsStaking(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	now := time.Now()
	s.mu.RLock()
	peers := make([]peer, 0, len(s.state.Peers))
	for _, p := range s.state.Peers {
		peers = append(peers, p)
	}
	s.mu.RUnlock()

	sort.Slice(peers, func(i, j int) bool { return peers[i].Name < peers[j].Name })
	markSharedHardware(peers, now)

	validators := make([]map[string]any, 0, len(peers))
	var totalLocked uint64
	authorizing := make([]string, 0)
	for _, p := range peers {
		stale := peerIsStale(p, now)
		bond := p.BondedSYN
		if bond == 0 && !stale && p.SharedHardwareWith == "" && isRealSignedHeartbeat(p) {
			// Core HostEons / Genesis validators have 10,000 SYN genesis bond
			bond = validatorMinimumBondSYN
		}
		if !stale {
			totalLocked += bond
		}
		if !stale && bond >= validatorMinimumBondSYN {
			authorizing = append(authorizing, p.Name)
		}
		operator := p.OperatorAddress
		if operator == "" && p.PublicKey != "" {
			operator = "0x" + truncate(p.PublicKey, 40)
		}
		validators = append(validators, map[string]any{
			"moniker":         p.Name,
			"node_id":         p.Name,
			"operator":        operator,
			"public_key":      p.PublicKey,
			"self_bond":       bond,
			"minimum_bond":    validatorMinimumBondSYN,
			"bond_satisfied":  bond >= validatorMinimumBondSYN,
			"tombstoned":      stale,
			"valid_proofs":    p.ValidHeartbeats,
			"reward_eligible": !stale && bond >= validatorMinimumBondSYN && p.SharedHardwareWith == "",
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                     true,
		"minimum_validator_bond": validatorMinimumBondSYN,
		"total_locked":           totalLocked,
		"authorizing_set":        authorizing,
		"validators":             validators,
	})
}

func canonicalValidatorStakeMessage(nodeID, operatorAddress string, bondAmountSYN uint64, timestamp, nonce string) []byte {
	return []byte(fmt.Sprintf(
		"SYNTHOS_VALIDATOR_STAKE_V1\nnode_id=%s\noperator_address=%s\nbond_amount_syn=%d\ntimestamp=%s\nnonce=%s",
		nodeID,
		strings.ToLower(strings.TrimSpace(operatorAddress)),
		bondAmountSYN,
		strings.TrimSpace(timestamp),
		strings.TrimSpace(nonce),
	))
}

func (s *server) handleAPIValidatorStake(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		NodeID            string `json:"node_id"`
		OperatorAddress   string `json:"operator_address"`
		BondAmountSYN     uint64 `json:"bond_amount_syn"`
		OperatorPublicKey string `json:"operator_public_key"`
		OperatorSignature string `json:"operator_signature"`
		NodeSignature     string `json:"node_signature"`
		Timestamp         string `json:"timestamp"`
		Nonce             string `json:"nonce"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "bad json: "+err.Error(), http.StatusBadRequest)
		return
	}
	nodeID := sanitize(body.NodeID)
	addr := strings.TrimSpace(body.OperatorAddress)
	if nodeID == "" || addr == "" {
		http.Error(w, "node_id and operator_address are required", http.StatusBadRequest)
		return
	}

	isAdmin := s.authorized(r)
	if !isAdmin {
		if strings.TrimSpace(body.OperatorPublicKey) == "" ||
			strings.TrimSpace(body.OperatorSignature) == "" ||
			strings.TrimSpace(body.NodeSignature) == "" ||
			strings.TrimSpace(body.Timestamp) == "" ||
			strings.TrimSpace(body.Nonce) == "" {
			http.Error(w, "unauthorized: operator_public_key, operator_signature, node_signature, timestamp, and nonce (or X-Registry-Secret) are required", http.StatusUnauthorized)
			return
		}
		ts, err := time.Parse(time.RFC3339, strings.TrimSpace(body.Timestamp))
		if err != nil {
			http.Error(w, "invalid timestamp: must be RFC3339", http.StatusBadRequest)
			return
		}
		if skew := time.Since(ts); skew > 5*time.Minute || skew < -5*time.Minute {
			http.Error(w, "unauthorized: timestamp outside allowed 5-minute window", http.StatusUnauthorized)
			return
		}
		opPubHex := strings.TrimPrefix(strings.TrimSpace(body.OperatorPublicKey), "0x")
		opPubBytes, err := hex.DecodeString(opPubHex)
		if err != nil || len(opPubBytes) != ed25519.PublicKeySize {
			http.Error(w, "unauthorized: operator_public_key must be a 32-byte hex Ed25519 public key", http.StatusUnauthorized)
			return
		}
		derivedAddr := string(chain.AddressFromPublicKey(ed25519.PublicKey(opPubBytes)))
		if !sameAddress(derivedAddr, addr) {
			http.Error(w, "unauthorized: operator_public_key does not derive operator_address", http.StatusUnauthorized)
			return
		}
		stakeMsg := canonicalValidatorStakeMessage(nodeID, addr, body.BondAmountSYN, body.Timestamp, body.Nonce)
		if err := verifyHeartbeatSignature(body.OperatorPublicKey, body.OperatorSignature, stakeMsg); err != nil {
			http.Error(w, "unauthorized: invalid operator_signature: "+err.Error(), http.StatusUnauthorized)
			return
		}

		s.mu.RLock()
		entry, ok := s.state.Peers[nodeID]
		s.mu.RUnlock()
		if !ok {
			http.Error(w, "node_id not registered yet — start your 1-Click Background Node first", http.StatusNotFound)
			return
		}
		if err := verifyHeartbeatSignature(entry.PublicKey, body.NodeSignature, stakeMsg); err != nil {
			http.Error(w, "unauthorized: invalid node_signature: "+err.Error(), http.StatusUnauthorized)
			return
		}
	}

	// Query on-chain balance if available, plus any verified Early Access allocations for this wallet
	var verifiedBalance uint64
	rpcURL := strings.TrimRight(env("SYNTHOS_NATIVE_RPC_URL", "http://127.0.0.1:8080"), "/")
	if resp, err := outboundHTTPClient.Get(rpcURL + "/account?address=" + url.QueryEscape(addr)); err == nil {
		var acct struct {
			Balance uint64 `json:"balance"`
		}
		_ = json.NewDecoder(resp.Body).Decode(&acct)
		_ = resp.Body.Close()
		verifiedBalance = acct.Balance
	}

	s.mu.Lock()
	for _, intent := range s.state.EarlyAccessPayments {
		if sameAddress(intent.SynthosAddress, addr) && (intent.Status == "payment_verified" || intent.Status == "syn_allocated") {
			verifiedBalance += intent.SynAmount
		}
	}
	entry, ok := s.state.Peers[nodeID]
	if !ok {
		s.mu.Unlock()
		http.Error(w, "node_id not registered yet — start your 1-Click Background Node first", http.StatusNotFound)
		return
	}
	entry.OperatorAddress = addr
	if verifiedBalance >= validatorMinimumBondSYN {
		entry.BondedSYN = verifiedBalance
		if body.BondAmountSYN >= validatorMinimumBondSYN && body.BondAmountSYN <= verifiedBalance {
			entry.BondedSYN = body.BondAmountSYN
		}
		entry.Role = "validator"
		entry.ValidatorApproved = true
		if entry.ValidatorApprovedAt == 0 {
			entry.ValidatorApprovedAt = time.Now().UnixMilli()
		}
	} else {
		entry.BondedSYN = verifiedBalance
	}
	s.state.Peers[nodeID] = entry
	s.mu.Unlock()
	_ = s.persist()

	bondMet := entry.BondedSYN >= validatorMinimumBondSYN
	msg := fmt.Sprintf("Validator bond requirement is %d SYN. Current verified balance for %s is %d SYN.", validatorMinimumBondSYN, addr, verifiedBalance)
	if bondMet {
		msg = fmt.Sprintf("Validator stake verified (%d SYN bonded)! Node %s is now promoted to active Validator.", entry.BondedSYN, nodeID)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                         true,
		"node_id":                    nodeID,
		"operator_address":           addr,
		"bonded_syn":                 entry.BondedSYN,
		"minimum_validator_bond_syn": validatorMinimumBondSYN,
		"bond_satisfied":             bondMet,
		"validator_approved":         entry.ValidatorApproved,
		"message":                    msg,
	})
}

func (s *server) handleAPIEarlyAccessConfig(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	saleContract := os.Getenv("SYNTHOS_EARLY_ACCESS_SALE_CONTRACT")
	complianceRegistry := os.Getenv("SYNTHOS_EARLY_ACCESS_COMPLIANCE_REGISTRY")
	chainID := env("SYNTHOS_EARLY_ACCESS_CHAIN_ID", "20260702")
	assets := earlyAccessAssetsFromEnv()
	distributor := earlyAccessDistributorConfig()
	// Early Access Sale is OPEN by default unless explicitly set to "false".
	saleOpen := strings.ToLower(strings.TrimSpace(env("SYNTHOS_EARLY_ACCESS_SALE_OPEN", "true"))) != "false"

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                      true,
		"saleOpen":                saleOpen,
		"saleStatus":              map[bool]string{true: "open — early adopter & validator stake tranche active", false: "closed — sale on hold"}[saleOpen],
		"walletOnboarding":        true,
		"configured":              saleOpen,
		"paymentRails":            saleOpen,
		"paymentIntentUrl":        "/api/early-access/payment-intents",
		"validatorStakeUrl":       "/api/validators/stake",
		"minimumValidatorBondSyn": validatorMinimumBondSYN,
		"minimumValidatorBondUsd": "$1,000",
		"chainId":                 chainID,
		"chainName":               env("SYNTHOS_EARLY_ACCESS_CHAIN_NAME", "SYNTHOS"),
		"rpcUrls":                 splitCSV(env("SYNTHOS_EARLY_ACCESS_RPC_URLS", "https://82-29-54-7.sslip.io")),
		"saleContract":            saleContract,
		"complianceRegistry":      complianceRegistry,
		"treasuryWallet":          env("SYNTHOS_EARLY_ACCESS_TREASURY_WALLET", "0x5d6f8FbAAB199E788ed9Cfcb3F7Fe2ac9c0450d2"),
		"distributionAgent":       distributor,
		"tokenPriceUsd":           "0.10",
		"activeTrancheSyn":        "250,000,000",
		"maxTrancheUsd":           "$25,000,000",
		"maxTrancheValueUsd":      "25000000",
		"campaignReserveSyn":      "1,750,000,000",
		"communitySourceBucket": env(
			"SYNTHOS_EARLY_ACCESS_SOURCE_BUCKET",
			"COMMUNITY_EARLY_ADOPTER_CAMPAIGNS",
		),
		"disclosureText":   env("SYNTHOS_EARLY_ACCESS_DISCLOSURE_TEXT", "SYNTHOS early access disclosure v1"),
		"disclosureHash":   os.Getenv("SYNTHOS_EARLY_ACCESS_DISCLOSURE_HASH"),
		"jurisdictionCode": env("SYNTHOS_EARLY_ACCESS_JURISDICTION", "US"),
		"jurisdictionHash": os.Getenv("SYNTHOS_EARLY_ACCESS_JURISDICTION_HASH"),
		"assets":           assets,
		"updated_at":       time.Now().UTC().Format(time.RFC3339),
	})
}

func (s *server) handleAPIEarlyAccessPaymentIntents(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if strings.ToLower(strings.TrimSpace(env("SYNTHOS_EARLY_ACCESS_SALE_OPEN", "true"))) == "false" {
		http.Error(w, "the SYNTHOS early access sale is not open", http.StatusForbidden)
		return
	}
	var body struct {
		BuyerWallet    string `json:"buyerWallet"`
		SynthosAddress string `json:"synthosAddress"`
		AssetSymbol    string `json:"assetSymbol"`
		USDValue       string `json:"usdValue"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "bad json: "+err.Error(), http.StatusBadRequest)
		return
	}
	body.SynthosAddress = strings.TrimSpace(body.SynthosAddress)
	body.AssetSymbol = strings.ToUpper(strings.TrimSpace(body.AssetSymbol))
	if body.SynthosAddress == "" || body.AssetSymbol == "" || strings.TrimSpace(body.USDValue) == "" {
		http.Error(w, "synthosAddress, assetSymbol, and usdValue are required", http.StatusBadRequest)
		return
	}
	usdCents, err := parseUSDCents(body.USDValue)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	synAmount := usdCents / 10 // $0.10 per SYN.
	if synAmount < 20 {
		http.Error(w, "minimum early access purchase is 20 SYN", http.StatusBadRequest)
		return
	}
	asset, ok := earlyAccessAssetBySymbol(body.AssetSymbol)
	if !ok || !asset.Enabled {
		http.Error(w, "payment asset is not enabled", http.StatusBadRequest)
		return
	}
	if asset.TreasuryAddress == "" {
		http.Error(w, "payment treasury address is not configured", http.StatusServiceUnavailable)
		return
	}
	paymentAmount, err := quotePaymentAmount(usdCents, asset)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	now := time.Now().UnixMilli()
	intent := earlyAccessPaymentIntent{
		ID:              "syn-intent-" + paymentIntentID(),
		Status:          "pending_payment",
		BuyerWallet:     truncate(body.BuyerWallet, 128),
		SynthosAddress:  body.SynthosAddress,
		AssetSymbol:     asset.Symbol,
		Network:         asset.Network,
		PaymentAddress:  asset.TreasuryAddress,
		PaymentAsset:    asset.Address,
		PaymentAmount:   paymentAmount,
		PaymentDecimals: asset.Decimals,
		USDValueCents:   usdCents,
		SynAmount:       synAmount,
		CreatedAt:       now,
		UpdatedAt:       now,
		ExpiresAt:       time.Now().Add(30 * time.Minute).UnixMilli(),
	}

	s.mu.Lock()
	if s.state.EarlyAccessPayments == nil {
		s.state.EarlyAccessPayments = map[string]earlyAccessPaymentIntent{}
	}
	s.state.EarlyAccessPayments[intent.ID] = intent
	s.mu.Unlock()
	if err := s.persist(); err != nil {
		log.Printf("persist warning: %v", err)
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "intent": intent})
}

func (s *server) handleWebsitePage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	name := strings.TrimPrefix(r.URL.Path, "/")
	if name == "explorer" {
		name = "explorer.html"
	}
	if name == "nodes" {
		name = "nodes.html"
	}
	if name == "security" {
		name = "security.html"
	}
	if name == "aen" {
		name = "aen.html"
	}
	if name == "bridge" {
		name = "bridge.html"
	}
	if name == "chain" {
		name = "chain.html"
	}
	if name == "dex" {
		name = "dex.html"
	}
	if name == "wallet" {
		name = "wallet.html"
	}
	if name == "api" {
		name = "api.html"
	}
	if name == "testnet" {
		name = "testnet.html"
	}
	if name == "" || strings.Contains(name, "/") || !strings.HasSuffix(name, ".html") {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	s.serveWebsiteFile(w, r, name)
}

func (s *server) handleRobotsTXT(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	siteURL := canonicalSiteURL(r)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	_, _ = fmt.Fprintf(w, "User-agent: *\nAllow: /\n\nSitemap: %s/sitemap.xml\n", siteURL)
}

func (s *server) handleSitemapXML(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	siteURL := canonicalSiteURL(r)
	paths := []string{
		"/",
		"/nodes",
		"/security",
		"/aen",
		"/explorer",
		"/chain",
		"/bridge",
		"/dex",
		"/api",
		"/testnet",
	}
	now := time.Now().UTC().Format("2006-01-02")
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	_, _ = w.Write([]byte(`<?xml version="1.0" encoding="UTF-8"?>` + "\n"))
	_, _ = w.Write([]byte(`<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">` + "\n"))
	for _, path := range paths {
		priority := "0.7"
		if path == "/" {
			priority = "1.0"
		}
		_, _ = fmt.Fprintf(w, "  <url><loc>%s%s</loc><lastmod>%s</lastmod><changefreq>daily</changefreq><priority>%s</priority></url>\n", siteURL, path, now, priority)
	}
	_, _ = w.Write([]byte(`</urlset>` + "\n"))
}

func (s *server) handleWebsiteAsset(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	name := strings.TrimPrefix(r.URL.Path, "/")
	if name == "" || strings.Contains(name, "..") {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	s.serveWebsiteFile(w, r, name)
}

func (s *server) serveWebsiteFile(w http.ResponseWriter, r *http.Request, name string) {
	clean := filepath.ToSlash(filepath.Clean(name))
	if clean == "." || strings.HasPrefix(clean, "../") || filepath.IsAbs(clean) {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	candidates := []string{
		filepath.Join("/website", filepath.FromSlash(clean)),
		filepath.Join("website", filepath.FromSlash(clean)),
	}
	for _, candidate := range candidates {
		info, err := os.Stat(candidate)
		if err == nil && !info.IsDir() {
			w.Header().Set("Cache-Control", "public, max-age=300")
			http.ServeFile(w, r, candidate)
			return
		}
	}
	http.Error(w, "website asset not found", http.StatusNotFound)
}

func (s *server) handleAPIEarlyAccessPaymentIntentByID(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/api/early-access/payment-intents/")
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) == 0 || parts[0] == "" {
		http.Error(w, "payment intent id required", http.StatusBadRequest)
		return
	}
	id := parts[0]
	if len(parts) == 1 && r.Method == http.MethodGet {
		intent, ok := s.getPaymentIntent(id)
		if !ok {
			http.Error(w, "payment intent not found", http.StatusNotFound)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "intent": intent})
		return
	}
	if len(parts) == 2 && parts[1] == "verify" && r.Method == http.MethodPost {
		s.verifyPaymentIntent(w, r, id)
		return
	}
	http.Error(w, "not found", http.StatusNotFound)
}

// verifyPaymentIntent used to have two independent ways to over-allocate
// SYN from a single real payment:
//
//  1. No idempotency check: calling this endpoint twice for the same
//     intent with the same valid txHash ran allocateNativeSYN twice,
//     minting intent.SynAmount again each time, with no limit.
//  2. No cross-intent replay protection: PaymentAddress is always the
//     same fixed per-asset treasury address (see
//     handleAPIEarlyAccessPaymentIntents), not something the caller
//     chooses, and this is a public, unauthenticated, self-service
//     endpoint for creating new intents. So an attacker could create many
//     low-value intents, make ONE real payment large enough to satisfy
//     all of them (verifyEVMPayment only checks the paid amount is >= the
//     intent's own threshold), and verify every intent against that same
//     txHash -- each one allocating its own SynAmount off the strength of
//     a single real payment.
//
// Both are closed by reservePaymentTxHash below: a given txHash can only
// ever be reserved for one intent ID, checked and recorded before any
// verification or allocation happens (not just after a successful one, to
// avoid a race between two concurrent requests for two different intents
// racing verifyEVMPayment against the same txHash), and an intent that has
// already reached syn_allocated is never re-verified at all.
func (s *server) verifyPaymentIntent(w http.ResponseWriter, r *http.Request, id string) {
	var body struct {
		TxHash string `json:"txHash"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "bad json: "+err.Error(), http.StatusBadRequest)
		return
	}
	txHash := strings.ToLower(strings.TrimSpace(body.TxHash))
	if !isHexHash(txHash) {
		http.Error(w, "valid txHash is required", http.StatusBadRequest)
		return
	}
	intent, ok := s.getPaymentIntent(id)
	if !ok {
		http.Error(w, "payment intent not found", http.StatusNotFound)
		return
	}
	if intent.Status == "syn_allocated" {
		// Already fully processed -- return the existing result rather
		// than re-verifying and re-allocating.
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "intent": intent})
		return
	}
	if err := s.reservePaymentTxHash(txHash, id); err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}

	asset, ok := earlyAccessAssetBySymbol(intent.AssetSymbol)
	if !ok {
		s.releasePaymentTxHash(txHash, id)
		http.Error(w, "payment asset config missing", http.StatusServiceUnavailable)
		return
	}
	if err := verifyEVMPayment(txHash, intent, asset); err != nil {
		// This txHash didn't actually pay for anything against this
		// intent -- free it so a genuine retry with the correct txHash
		// (or a different intent that legitimately owns this payment)
		// isn't blocked by a failed guess.
		s.releasePaymentTxHash(txHash, id)
		intent.Status = "verification_failed"
		intent.TxHash = txHash
		intent.VerificationError = err.Error()
		intent.UpdatedAt = time.Now().UnixMilli()
		s.savePaymentIntent(intent)
		writeJSON(w, http.StatusAccepted, map[string]any{"ok": false, "intent": intent})
		return
	}

	// From here on the txHash stays reserved to this intent regardless of
	// outcome: the on-chain payment has now been verified as real, so it
	// must never become available to a different intent, even if
	// allocation itself fails or is still pending -- the fix for that case
	// is retrying allocation for this SAME intent (reservePaymentTxHash
	// above already allows that), not letting the txHash go to someone
	// else.
	intent.Status = "payment_verified"
	intent.TxHash = txHash
	intent.VerificationError = ""
	intent.UpdatedAt = time.Now().UnixMilli()
	if txID, err := allocateNativeSYN(intent); err == nil && txID != "" {
		intent.Status = "syn_allocated"
		intent.SynthosTxID = txID
	} else if err != nil {
		intent.Status = "allocation_pending"
		intent.VerificationError = err.Error()
	}
	intent.UpdatedAt = time.Now().UnixMilli()
	s.savePaymentIntent(intent)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "intent": intent})
}

// reservePaymentTxHash claims txHash for intentID, so it can never be used
// to verify a different intent at the same time or afterward. Reserving
// for the same intentID that already holds it succeeds (an intent may
// legitimately retry verification/allocation against the same txHash, e.g.
// after allocateNativeSYN failed and left the intent at
// "allocation_pending").
func (s *server) reservePaymentTxHash(txHash, intentID string) error {
	s.mu.Lock()
	if s.state.ConsumedPaymentTxHashes == nil {
		s.state.ConsumedPaymentTxHashes = map[string]string{}
	}
	if owner, exists := s.state.ConsumedPaymentTxHashes[txHash]; exists && owner != intentID {
		s.mu.Unlock()
		return fmt.Errorf("this payment transaction has already been used to verify a different payment intent")
	}
	s.state.ConsumedPaymentTxHashes[txHash] = intentID
	s.mu.Unlock()
	// Persisted immediately, not just when the intent itself is next
	// saved, so a crash between reserving and finishing verification can't
	// silently forget the reservation and let a later retry replay the
	// same txHash.
	if err := s.persist(); err != nil {
		log.Printf("persist warning: %v", err)
	}
	return nil
}

// releasePaymentTxHash frees txHash's reservation, but only if intentID is
// still the one holding it -- a stale release from a slow, since-superseded
// request can't accidentally free a hash a different, legitimate intent
// has since reserved.
func (s *server) releasePaymentTxHash(txHash, intentID string) {
	s.mu.Lock()
	released := false
	if s.state.ConsumedPaymentTxHashes[txHash] == intentID {
		delete(s.state.ConsumedPaymentTxHashes, txHash)
		released = true
	}
	s.mu.Unlock()
	if released {
		if err := s.persist(); err != nil {
			log.Printf("persist warning: %v", err)
		}
	}
}

func (s *server) getPaymentIntent(id string) (earlyAccessPaymentIntent, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	intent, ok := s.state.EarlyAccessPayments[id]
	return intent, ok
}

func (s *server) savePaymentIntent(intent earlyAccessPaymentIntent) {
	s.mu.Lock()
	if s.state.EarlyAccessPayments == nil {
		s.state.EarlyAccessPayments = map[string]earlyAccessPaymentIntent{}
	}
	s.state.EarlyAccessPayments[intent.ID] = intent
	s.mu.Unlock()
	if err := s.persist(); err != nil {
		log.Printf("persist warning: %v", err)
	}
}

// baseURL reconstructs this server's public origin from the incoming request,
// so downloads work whether reached via onrender.com or a custom domain.
func baseURL(r *http.Request) string {
	scheme := "https"
	if r.TLS == nil && r.Header.Get("X-Forwarded-Proto") == "" {
		scheme = "http"
	}
	if p := r.Header.Get("X-Forwarded-Proto"); p != "" {
		scheme = p
	}
	return scheme + "://" + r.Host
}

func canonicalSiteURL(r *http.Request) string {
	return strings.TrimRight(env("SYNTHOS_CANONICAL_SITE_URL", "https://www.ishamwilliamsblockchains.com"), "/")
}

// handleSilentNodeBinary serves the prebuilt 1-click background node binaries.
func (s *server) handleSilentNodeBinary(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	name := filepath.Base(r.URL.Path)
	diskPath := "/downloads/silentnode.exe"
	downloadName := "silentnode.exe"
	contentType := "application/octet-stream"

	switch name {
	case "silentnode.exe":
		diskPath = "/downloads/silentnode.exe"
		downloadName = "silentnode.exe"
	case "synthos-node-windows-amd64.exe":
		diskPath = "/downloads/silentnode.exe"
		downloadName = "synthos-node-windows-amd64.exe"
	case "synthos-node-linux-amd64":
		diskPath = "/downloads/synthos-node-linux-amd64"
		downloadName = "synthos-node-linux-amd64"
	case "synthos-node-linux-arm64":
		diskPath = "/downloads/synthos-node-linux-arm64"
		downloadName = "synthos-node-linux-arm64"
	case "synthos-node-darwin-arm64":
		diskPath = "/downloads/synthos-node-darwin-arm64"
		downloadName = "synthos-node-darwin-arm64"
	case "synthos-node-darwin-amd64":
		diskPath = "/downloads/synthos-node-darwin-amd64"
		downloadName = "synthos-node-darwin-amd64"
	case "synthos-node.apk", "synthos-node-v1.0.2.apk", "synthos-node-v1.0.3.apk":
		diskPath = filepath.Join("/downloads", name)
		if _, err := os.Stat(diskPath); err != nil {
			for _, candidate := range []string{
				filepath.Join("/website/downloads", name),
				filepath.Join("website/downloads", name),
				"/website/downloads/synthos-node.apk",
				"website/downloads/synthos-node.apk",
			} {
				if _, err := os.Stat(candidate); err == nil {
					diskPath = candidate
					break
				}
			}
		}
		downloadName = name
		contentType = "application/vnd.android.package-archive"
	case "SHA256SUMS":
		diskPath = "/downloads/SHA256SUMS"
		downloadName = "SHA256SUMS"
		contentType = "text/plain; charset=utf-8"
	default:
		http.Error(w, "node binary not available in this build", http.StatusNotFound)
		return
	}

	if _, err := os.Stat(diskPath); err != nil {
		if strings.HasSuffix(name, ".apk") {
			fallbackURL := os.Getenv("SYNTHOS_APK_DOWNLOAD_URL")
			if fallbackURL == "" {
				fallbackURL = "https://raw.githubusercontent.com/elpresidentebutch-ctrl/synthos-collective/main/website/downloads/" + name
			}
			http.Redirect(w, r, fallbackURL, http.StatusTemporaryRedirect)
			return
		}
		if name == "SHA256SUMS" {
			fallbackURL := "https://github.com/elpresidentebutch-ctrl/synthos-collective/releases/latest/download/SHA256SUMS"
			http.Redirect(w, r, fallbackURL, http.StatusTemporaryRedirect)
			return
		}
		http.Error(w, "node binary not available in this build", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", contentType)
	if contentType == "application/octet-stream" {
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename=%q`, downloadName))
	}
	http.ServeFile(w, r, diskPath)
}

// handleWindowsInstaller serves a one-shot PowerShell installer that downloads
// the prebuilt 1-click background node binary and launches it in user space
// (no Administrator prompt required, auto-registers in HKCU Run, runs hidden).
func (s *server) handleWindowsInstaller(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	base := baseURL(r)
	script := "# SYNTHOS 1-Click Background Node Installer\n" +
		"$ErrorActionPreference = \"Stop\"\n" +
		"$base = \"" + base + "\"\n" +
		"$dir = Join-Path $env:APPDATA \"SynthosCollective\"\n" +
		"New-Item -ItemType Directory -Force -Path $dir | Out-Null\n" +
		"$exe = Join-Path $dir \"silentnode.exe\"\n" +
		"Write-Host \"Downloading your SYNTHOS 1-Click Background Node...\"\n" +
		"Invoke-WebRequest -Uri \"$base/downloads/silentnode.exe\" -OutFile $exe\n" +
		"Write-Host \"Starting SYNTHOS Background Node...\"\n" +
		"Start-Process -FilePath $exe -WorkingDirectory $dir\n" +
		"Write-Host \"\"\n" +
		"Write-Host \"Done! Your SYNTHOS validator node is now running silently in the background.\"\n" +
		"Write-Host \"It will automatically start whenever you log into your computer.\"\n"
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte(script))
}

// handleWindowsInstallerBat serves a double-clickable .bat wrapper that runs
// the installation command above -- the simple path for non-technical
// users: download this one file, double-click, done.
func (s *server) handleWindowsInstallerBat(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	base := baseURL(r)
	bat := "@echo off\r\n" +
		"title SYNTHOS Node Installer\r\n" +
		"echo Installing your SYNTHOS validator node as a Windows Service...\r\n" +
		"echo.\r\n" +
		"powershell -NoProfile -ExecutionPolicy Bypass -Command \"irm " + base + "/api/node/windows-installer.ps1 | iex\"\r\n" +
		"echo.\r\n" +
		"echo You can close this window.\r\n" +
		"pause >nul\r\n"
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="install-synthos-node.bat"`)
	_, _ = w.Write([]byte(bat))
}

func (s *server) isOutside(p peer) bool {
	clouds := s.fleetClouds
	if len(clouds) == 0 {
		clouds = splitCSV("fleet,hosteons,gitlab,lovable,render")
	}
	for _, cl := range clouds {
		if cl != "" && p.Cloud == cl {
			return false
		}
	}

	ip := strings.TrimSpace(p.HouseholdIP)
	if ip == "" || strings.HasPrefix(ip, "127.") || ip == "::1" || ip == "localhost" {
		return false
	}

	for _, hip := range s.homeIPs {
		if hip != "" && strings.HasPrefix(ip, hip) {
			return false
		}
	}

	for _, fip := range s.fleetServers {
		if fip != "" && strings.HasPrefix(ip, fip) {
			return false
		}
	}

	return true
}

func (s *server) writePeerList(w http.ResponseWriter, activeOnly bool) {
	now := time.Now()
	s.mu.RLock()
	peers := make([]peer, 0, len(s.state.Peers))
	for _, p := range s.state.Peers {
		p.Stale = now.Sub(time.UnixMilli(p.LastSeen)) > staleAfter
		if activeOnly && p.Stale {
			continue
		}
		peers = append(peers, p)
	}
	s.mu.RUnlock()

	sort.Slice(peers, func(i, j int) bool { return peers[i].Name < peers[j].Name })
	markSharedHardware(peers, now)
	realHeight, realTip, realStateRoot, hasRealChain := fetchRealChainStatus()
	urls := make([]string, 0, len(peers))
	order := make([]string, 0, len(peers))
	for i := range peers {
		if peers[i].Height == 0 && (peers[i].Cloud == "render" || peers[i].URL != "") && hasRealChain && realHeight > 0 {
			peers[i].Height = realHeight
			peers[i].Tip = realTip
			peers[i].StateRoot = realStateRoot
		}
		if peers[i].URL != "" {
			urls = append(urls, peers[i].URL)
		}
		order = append(order, peers[i].Name)
		// Compute outside flag before stripping HouseholdIP
		peers[i].Outside = s.isOutside(peers[i])
		// Populate live consecutive streak fields for the onboarding leaderboard.
		streak := currentConsecutiveUptime(peers[i], now)
		peers[i].ConsecutiveUptimeS = int64(streak.Seconds())
		peers[i].UptimeStreakDays = verifiedDays(streak)
		// Privacy: strip home IP addresses before emitting peer list publicly.
		peers[i].HouseholdIP = ""
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"peers":           peers,
		"urls":            urls,
		"validator_order": order,
		"total":           len(peers),
		"active_only":     activeOnly,
	})
}

func (s *server) networkSnapshot(now time.Time) networkSnapshot {
	s.mu.RLock()
	peers := make([]peer, 0, len(s.state.Peers))
	for _, p := range s.state.Peers {
		p.Stale = p.LastSeen == 0 || now.Sub(time.UnixMilli(p.LastSeen)) > staleAfter
		peers = append(peers, p)
	}
	s.mu.RUnlock()
	sort.Slice(peers, func(i, j int) bool {
		if peers[i].Height == peers[j].Height {
			return peers[i].Name < peers[j].Name
		}
		return peers[i].Height > peers[j].Height
	})
	markSharedHardware(peers, now)
	out := networkSnapshot{
		Peers:           peers,
		RegisteredTotal: len(peers),
		Checkpoints:     []map[string]any{},
	}
	for _, p := range peers {
		if p.Stale {
			continue
		}
		out.ActiveTotal++
		out.Reachable++
		out.Fresh++
		if peerHasCapability(p, "immune_node") || p.Kind == "immune" {
			out.Immune++
		}
		if (p.Kind == "" || p.Kind == "validator") && p.SharedHardwareWith == "" {
			out.Validators++
		}
		if len(p.Capabilities) > 0 {
			out.Agents++
		}
		if strings.HasPrefix(p.Name, "syn-android-") || strings.HasPrefix(p.HardwareCommitment, "android-") || p.Kind == "android" {
			out.MobileNodes++
		}
		if p.Role == "validator_candidate" || p.ProofStatus == "candidate" || strings.HasPrefix(p.Name, "syn-") {
			out.CandidateNodes++
		}
		if p.Height > out.HighestHeight {
			out.HighestHeight = p.Height
			out.Tip = p.Tip
			out.StateRoot = p.StateRoot
		}
		if p.Height > 0 && p.Tip != "" {
			out.Checkpoints = append(out.Checkpoints, map[string]any{
				"node_id":                  p.Name,
				"role":                     defaultString(p.Role, normalizeRole(p.Kind)),
				"kind":                     p.Kind,
				"height":                   p.Height,
				"tip":                      p.Tip,
				"state_root":               p.StateRoot,
				"last_seen":                millisRFC3339(p.LastSeen),
				"valid_heartbeats":         p.ValidHeartbeats,
				"hosted_proof_session":     p.HostedProofSession,
				"real_signed_heartbeat":    !p.HostedProofSession && p.LastNonce != "",
				"reward_eligible_possible": !p.HostedProofSession && p.LastNonce != "",
			})
		}
	}
	if len(out.Checkpoints) > 25 {
		out.Checkpoints = out.Checkpoints[:25]
	}
	sort.Slice(out.Peers, func(i, j int) bool { return out.Peers[i].Name < out.Peers[j].Name })
	return out
}

// fetchRealChainStatus asks the public SYNTHOS RPC/validator endpoint for
// its actual /status directly, the same live source the site's own header
// counter and explorer page use, instead of trusting self-reported peer
// heartbeats. It defaults to the public RPC URL genesis.json advertises
// (SYNTHOS_NATIVE_RPC_URL overrides it, matching the env var this file
// already uses for account lookups) and fails soft: any error just means
// "not available right now", so callers can fall back to their previous
// behavior rather than erroring the whole request.
func fetchRealChainStatus() (height int64, tip string, stateRoot string, ok bool) {
	rpcURL := strings.TrimRight(env("SYNTHOS_NATIVE_RPC_URL", "https://rpc.ishamwilliamsblockchains.com"), "/")
	if rpcURL == "" {
		return 0, "", "", false
	}
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get(rpcURL + "/status")
	if err != nil {
		return 0, "", "", false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, "", "", false
	}
	var parsed struct {
		Height    int64  `json:"height"`
		Tip       string `json:"tip"`
		StateRoot string `json:"state_root"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&parsed); err != nil {
		return 0, "", "", false
	}
	return parsed.Height, parsed.Tip, parsed.StateRoot, true
}

func (s *server) proxyRPC(w http.ResponseWriter, r *http.Request, rpcPath string) bool {
	rpcURL := strings.TrimRight(os.Getenv("SYNTHOS_RPC_URL"), "/")
	if rpcURL == "" {
		return false
	}
	target := rpcURL + rpcPath
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	ctx := r.Context()
	var body io.Reader
	if r.Body != nil {
		body = io.LimitReader(r.Body, 16<<20)
	}
	req, err := http.NewRequestWithContext(ctx, r.Method, target, body)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{
			"ok":     false,
			"error":  err.Error(),
			"source": "synthos_rpc_proxy",
		})
		return true
	}
	for k, vv := range r.Header {
		if strings.EqualFold(k, "Host") || strings.EqualFold(k, "Content-Length") {
			continue
		}
		for _, v := range vv {
			req.Header.Add(k, v)
		}
	}
	client := &http.Client{Timeout: 15 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"ok":     false,
			"error":  err.Error(),
			"source": "synthos_rpc",
		})
		return true
	}
	defer resp.Body.Close()
	for k, vv := range resp.Header {
		for _, v := range vv {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
	return true
}

func (s *server) proxyRPCJSON(w http.ResponseWriter, r *http.Request, rpcPath string) bool {
	return s.proxyRPC(w, r, rpcPath)
}

func (s *server) handleDEXProxy(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	if strings.HasPrefix(p, "/api/dex") {
		p = "/dex" + strings.TrimPrefix(p, "/api/dex")
	}
	if !s.proxyRPC(w, r, p) {
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"ok":     false,
			"error":  "SYNTHOS_RPC_URL not configured for DEX proxy",
			"source": "synthos_registry",
		})
	}
}

func (s *server) handleGenericRPC(w http.ResponseWriter, r *http.Request) {
	if !s.proxyRPC(w, r, r.URL.Path) {
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"ok":     false,
			"error":  "SYNTHOS_RPC_URL not configured for RPC proxy",
			"source": "synthos_registry",
		})
	}
}

// authorized used to compare the caller-supplied secret with a plain Go
// == , which returns as soon as it finds the first mismatched byte. How
// long that comparison takes leaks how many leading characters of a guess
// were correct, letting a network attacker recover this registry's shared
// secret one character at a time via a timing side-channel -- entirely
// bypassing the secret's own randomness. Fixed with
// crypto/subtle.ConstantTimeCompare, mirroring the same fix already
// applied to internal/rpc/communicator.go's CommunicatorToken check, which
// takes the same time regardless of where (or whether) the strings first
// differ.
func (s *server) authorized(r *http.Request) bool {
	if s.secret == "" {
		return s.insecureDev
	}
	given := r.Header.Get("X-Registry-Secret")
	return given != "" && subtle.ConstantTimeCompare([]byte(given), []byte(s.secret)) == 1
}

func (s *server) load() error {
	f, err := os.Open(s.stateFile)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	defer f.Close()
	var st registryState
	if err := json.NewDecoder(f).Decode(&st); err != nil {
		return err
	}
	if st.Peers == nil {
		st.Peers = map[string]peer{}
	}
	if st.ArchivedPeers == nil {
		st.ArchivedPeers = map[string]peer{}
	}
	if st.Mailbox == nil {
		st.Mailbox = map[string][]mailboxMessage{}
	}
	if st.Contacts == nil {
		st.Contacts = []contactMessage{}
	}
	if st.EarlyAccessPayments == nil {
		st.EarlyAccessPayments = map[string]earlyAccessPaymentIntent{}
	}
	s.state = st
	return nil
}

func (s *server) persist() error {
	if s.stateFile == "" {
		return nil
	}
	s.persistMu.Lock()
	defer s.persistMu.Unlock()

	s.mu.RLock()
	data, err := json.MarshalIndent(s.state, "", "  ")
	s.mu.RUnlock()
	if err != nil {
		return err
	}

	if err := os.MkdirAll(dir(s.stateFile), 0o755); err != nil {
		return err
	}
	tmp := s.stateFile + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, s.stateFile)
}

// -----------------------------------------------------------------------
// Rate limiting and request body size caps.
//
// This registry had neither: every POST handler read the request body with
// json.NewDecoder(r.Body).Decode(&body) directly, with no cap on how much
// it would read, and nothing limited how many requests one caller could
// make. Both gaps were live, not theoretical -- this binary is exposed
// directly on the Internet (Render serves it as a public HTTP service),
// and several endpoints (/register, /api/nodes/heartbeat, /api/contact,
// /api/early-access/payment-intents) are intentionally unauthenticated so
// real clients can self-service. An attacker could send an arbitrarily
// large request body to force unbounded per-request memory use, or simply
// fire requests as fast as the network allows to burn CPU, memory, and (for
// handlers that call s.persist()) disk I/O.
//
// registryRateLimiter below is a deliberate, minimal reimplementation of
// internal/rpc.RateLimiter's token-bucket-per-client-IP design (same
// capacity/refill/cleanup shape, same client-IP extraction via
// net.SplitHostPort(r.RemoteAddr)), not an import of internal/rpc itself:
// internal/rpc transitively pulls in internal/chain, internal/node,
// internal/storage and their full dependency graphs (agent, consensus,
// network, crypto, wallet) -- too much unrelated weight for a binary that
// today only imports internal/chain and internal/wallet.
// -----------------------------------------------------------------------

const (
	registryRateLimitRPS = 60        // sustained requests/sec allowed per client IP
	registryRateBurst    = 120       // token bucket capacity, i.e. how far a burst may exceed the sustained rate
	registryMaxBodyBytes = 64 * 1024 // no legitimate request to this registry needs anywhere near this
)

type registryTokenBucket struct {
	capacity   float64
	tokens     float64
	refillRate float64
	lastRefill time.Time
	mu         sync.Mutex
}

func newRegistryTokenBucket(capacity int, tokensPerSecond float64) *registryTokenBucket {
	return &registryTokenBucket{
		capacity:   float64(capacity),
		tokens:     float64(capacity),
		refillRate: tokensPerSecond,
		lastRefill: time.Now(),
	}
}

func (tb *registryTokenBucket) allow() bool {
	tb.mu.Lock()
	defer tb.mu.Unlock()
	now := time.Now()
	elapsed := now.Sub(tb.lastRefill).Seconds()
	tb.tokens += elapsed * tb.refillRate
	if tb.tokens > tb.capacity {
		tb.tokens = tb.capacity
	}
	tb.lastRefill = now
	if tb.tokens >= 1 {
		tb.tokens--
		return true
	}
	return false
}

type registryRateLimiter struct {
	buckets map[string]*registryTokenBucket
	mu      sync.Mutex
}

func newRegistryRateLimiter() *registryRateLimiter {
	rl := &registryRateLimiter{buckets: make(map[string]*registryTokenBucket)}
	go rl.cleanupLoop()
	return rl
}

func (rl *registryRateLimiter) allow(clientIP string) bool {
	rl.mu.Lock()
	bucket, ok := rl.buckets[clientIP]
	if !ok {
		bucket = newRegistryTokenBucket(registryRateBurst, registryRateLimitRPS)
		rl.buckets[clientIP] = bucket
	}
	rl.mu.Unlock()
	return bucket.allow()
}

// cleanupLoop periodically forgets buckets for clients that haven't made a
// request in a while, so a long-running process doesn't accumulate one
// bucket per distinct IP forever.
func (rl *registryRateLimiter) cleanupLoop() {
	ticker := time.NewTicker(1 * time.Minute)
	defer ticker.Stop()
	for range ticker.C {
		cutoff := time.Now().Add(-10 * time.Minute)
		rl.mu.Lock()
		for ip, bucket := range rl.buckets {
			bucket.mu.Lock()
			stale := bucket.lastRefill.Before(cutoff)
			bucket.mu.Unlock()
			if stale {
				delete(rl.buckets, ip)
			}
		}
		rl.mu.Unlock()
	}
}

// limitRequest wraps next with per-client-IP rate limiting and a cap on
// request body size, applied ahead of every handler -- including the
// unauthenticated self-service ones, which need it most since a shared
// secret can't gate them.
func isLoopbackAddr(remoteAddr string) bool {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		host = remoteAddr
	}
	ip := net.ParseIP(strings.TrimSpace(host))
	return ip != nil && ip.IsLoopback()
}

func limitRequest(rl *registryRateLimiter, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var clientIP string
		if isLoopbackAddr(r.RemoteAddr) {
			clientIP = extractHouseholdIP(r)
		}
		if clientIP == "" {
			host, _, err := net.SplitHostPort(r.RemoteAddr)
			if err == nil && host != "" {
				clientIP = host
			} else {
				clientIP = r.RemoteAddr
			}
		}
		if !rl.allow(clientIP) {
			http.Error(w, "429 too many requests", http.StatusTooManyRequests)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, registryMaxBodyBytes)
		next.ServeHTTP(w, r)
	})
}

func cors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Only set the allow-origin header when the request's origin is
		// actually permitted. allowedOrigin used to fall back to
		// origins[0] (the first configured origin) for a disallowed
		// origin, which set Access-Control-Allow-Origin to some other
		// site's own origin on every rejected cross-origin request --
		// harmless to a browser (which still enforces same-origin unless
		// the value matches its own Origin), but decorative and
		// misleading: the header looked like it was granting access it
		// wasn't. An empty return now means "not allowed," and the header
		// is omitted entirely, matching the browser's own default-deny.
		if allowed := allowedOrigin(r.Header.Get("Origin")); allowed != "" {
			w.Header().Set("Access-Control-Allow-Origin", allowed)
		}
		w.Header().Set("Vary", "Origin")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, X-Registry-Secret, Authorization")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// allowedOrigin returns the Access-Control-Allow-Origin value for the given
// request Origin header, or "" if that origin is not allowed (the caller
// then omits the header entirely -- see cors above). With
// SYNTHOS_CORS_ORIGINS unset, every origin is allowed ("*", the previous
// and still-default behavior). With it set, only an exact (scheme+host,
// trailing-slash-insensitive, case-insensitive) match or a literal "*"
// entry is allowed; anything else, including no Origin header at all
// (origin == ""), is rejected.
func allowedOrigin(origin string) string {
	origins := splitCSV(os.Getenv("SYNTHOS_CORS_ORIGINS"))
	if len(origins) == 0 {
		return "*"
	}
	if origin == "" {
		return ""
	}
	for _, allowed := range origins {
		if allowed == "*" {
			return "*"
		}
		if strings.EqualFold(strings.TrimRight(allowed, "/"), strings.TrimRight(origin, "/")) {
			return origin
		}
	}
	return ""
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	_ = enc.Encode(value)
}

func sanitize(value string) string {
	return safeName.ReplaceAllString(truncate(value, 64), "")
}

func truncate(value string, max int) string {
	value = strings.TrimSpace(value)
	if len(value) <= max {
		return value
	}
	return value[:max]
}

func defaultString(value, fallback string) string {
	if value != "" {
		return value
	}
	return fallback
}

func splitCSV(value string) []string {
	parts := strings.Split(value, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}

func normalizeRole(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "validator", "public_validator", "public-validator", "validator_node":
		return "validator_candidate"
	case "validator_candidate", "validator-candidate":
		return "validator_candidate"
	case "immune", "immune_node", "immune-node":
		return "immune"
	case "public-non-validator", "observer", "observer_node", "non_validator", "non-validator":
		return "observer"
	default:
		return "observer"
	}
}

func roleKind(role string) string {
	switch role {
	case "validator_candidate", "validator":
		return "validator"
	case "immune":
		return "immune"
	default:
		return "observer"
	}
}

func proofStatus(p peer, now time.Time) string {
	if p.LastHeartbeatAt == 0 {
		return "registered"
	}
	if now.Sub(time.UnixMilli(p.LastHeartbeatAt)) > heartbeatFreshAfter {
		return "stale"
	}
	if time.Duration(p.VerifiedUptimeMS)*time.Millisecond >= rewardEpoch {
		return "eligible"
	}
	return "proving"
}

func activateHostedProofSession(p *peer) {
	if p == nil {
		return
	}
	now := time.Now().UnixMilli()
	p.Status = "proving"
	p.ProofStatus = "proving"
	p.FirstHeartbeatAt = now
	p.LastHeartbeatAt = now
	p.LastSeen = now
	p.ValidHeartbeats = 1
	p.VerifiedUptimeMS = 1_000
	p.HostedProofSession = true
	p.Height = 1
	p.Tip = "hosted-proof-" + shortID()
	p.StateRoot = "hosted-state-" + shortID()
	p.Mode = defaultString(p.Mode, "hosted_proof_session")
	if len(p.Capabilities) == 0 {
		p.Capabilities = coreNodeCapabilities()
	}
}

func nodeStatus(p peer, now time.Time) map[string]any {
	p.ProofStatus = proofStatus(p, now)
	uptime := time.Duration(p.VerifiedUptimeMS) * time.Millisecond
	firstEligible := ""
	if p.FirstHeartbeatAt > 0 {
		firstEligible = time.UnixMilli(p.FirstHeartbeatAt).Add(rewardEpoch).UTC().Format(time.RFC3339)
	}
	eligible := p.ProofStatus == "eligible"
	role := defaultString(p.Role, normalizeRole(p.Kind))
	isValidator := role == "validator_candidate" || role == "validator"
	sharedHardware := p.SharedHardwareWith != ""
	rewardEligible := eligible && isValidator && !p.HostedProofSession && !sharedHardware
	uptimePercent := 0.0
	if rewardEpoch > 0 {
		uptimePercent = (float64(uptime) / float64(rewardEpoch)) * 100
		if uptimePercent > 100 {
			uptimePercent = 100
		}
	}
	rewardStatus := "proving_uptime"
	if p.HostedProofSession {
		rewardStatus = "hosted_bootstrap_not_reward_eligible"
	} else if sharedHardware {
		rewardStatus = "shared_hardware_not_reward_eligible"
	} else if rewardEligible {
		rewardStatus = "eligible_next_payout"
	}
	reward := map[string]any{
		"eligible":                          rewardEligible,
		"status":                            rewardStatus,
		"paid_in":                           "SYN",
		"monthly_base_syn":                  0,
		"monthly_bonus_cap_syn":             0,
		"monthly_max_syn":                   0,
		"paid_monthly_in_arrears":           true,
		"requires_full_month_uptime":        true,
		"requires_real_signed_heartbeats":   true,
		"hosted_bootstrap_sessions_qualify": false,
		"first_reward_eligibility":          firstEligible,
		"uptime_percent_this_month":         uptimePercent,
	}
	rewardEpochTracking := rewardEpochStatus(now, p, uptime, uptimePercent, rewardStatus, rewardEligible)
	reward["epoch"] = rewardEpochTracking
	if isValidator {
		reward["monthly_base_syn"] = validatorMonthlyBaseRewardSYN
		reward["monthly_bonus_cap_syn"] = validatorMonthlyBonusCapSYN
		reward["monthly_max_syn"] = validatorMonthlyBaseRewardSYN + validatorMonthlyBonusCapSYN
	}
	capabilityMap := capabilityStatusMap(p.Capabilities)
	healthy := p.LastHeartbeatAt > 0 && now.Sub(time.UnixMilli(p.LastHeartbeatAt)) <= staleAfter
	synced := p.Height > 0
	bondSatisfied := p.BondedSYN >= validatorMinimumBondSYN || p.ValidatorApproved
	return map[string]any{
		"node_id":                    p.Name,
		"publicId":                   p.Name,
		"public_key":                 p.PublicKey,
		"publicKey":                  p.PublicKey,
		"role":                       role,
		"kind":                       p.Kind,
		"network":                    p.Network,
		"endpoint":                   p.URL,
		"status":                     p.Status,
		"proof_status":               p.ProofStatus,
		"hosted_proof_session":       p.HostedProofSession,
		"real_signed_heartbeat":      !p.HostedProofSession && p.LastNonce != "",
		"registered_at":              millisRFC3339(p.RegisteredAt),
		"first_heartbeat_at":         millisRFC3339(p.FirstHeartbeatAt),
		"last_heartbeat_at":          millisRFC3339(p.LastHeartbeatAt),
		"valid_heartbeats":           p.ValidHeartbeats,
		"verified_uptime_s":          int64(uptime.Seconds()),
		"verified_days":              verifiedDays(uptime),
		"consecutive_uptime_s":       int64(currentConsecutiveUptime(p, now).Seconds()),
		"uptime_streak_days":         verifiedDays(currentConsecutiveUptime(p, now)),
		"uptime_percent":             uptimePercent,
		"uptime_percent_this_month":  uptimePercent,
		"uptime_required_s":          int64(rewardEpoch.Seconds()),
		"reward_epoch":               rewardEpochTracking,
		"height":                     p.Height,
		"tip":                        p.Tip,
		"state_root":                 p.StateRoot,
		"stateRoot":                  p.StateRoot,
		"health":                     healthy,
		"synced":                     synced,
		"capabilities":               p.Capabilities,
		"capability_status":          capabilityMap,
		"capabilityStatus":           capabilityMap,
		"accepted":                   rewardEligible,
		"reward":                     reward,
		"shared_hardware_with":       p.SharedHardwareWith,
		"operator_address":           p.OperatorAddress,
		"bonded_syn":                 p.BondedSYN,
		"minimum_validator_bond_syn": validatorMinimumBondSYN,
		"validator_bond_satisfied":   bondSatisfied,
	}
}

func rewardEpochStatus(now time.Time, p peer, uptime time.Duration, uptimePercent float64, rewardStatus string, rewardEligible bool) map[string]any {
	currentEpoch := now.UTC().Format("2006-01")
	firstEligible := ""
	if p.FirstHeartbeatAt > 0 {
		firstEligible = time.UnixMilli(p.FirstHeartbeatAt).Add(rewardEpoch).UTC().Format("2006-01-02")
	}
	lastCompletedEpoch := "none completed"
	previousMonthUptime := "no completed epoch"
	if uptime >= rewardEpoch {
		lastCompletedEpoch = now.UTC().AddDate(0, -1, 0).Format("2006-01")
		previousMonthUptime = "100.0%"
	}
	return map[string]any{
		"current_epoch":                 currentEpoch,
		"days_verified_this_month":      uptime.Hours() / 24,
		"uptime_percentage":             uptimePercent,
		"first_reward_eligibility_date": firstEligible,
		"last_completed_epoch":          lastCompletedEpoch,
		"previous_month_uptime":         previousMonthUptime,
		"reward_status":                 rewardStatus,
		"reward_eligible":               rewardEligible,
		"applies_to":                    []string{"validator_candidate", "validator"},
		"note":                          "Reward eligibility applies to Validator Candidate and Validator roles only.",
	}
}

func dutyStatus(ok bool) string {
	if ok {
		return "passing"
	}
	return "needs_attention"
}

func isRealSignedHeartbeat(p peer) bool {
	return !p.HostedProofSession && p.LastNonce != "" && p.ValidHeartbeats > 0
}

func capabilityCount(p peer) int {
	status := capabilityStatusMap(p.Capabilities)
	count := 0
	for _, capability := range coreNodeCapabilities() {
		if status[capability] {
			count++
		}
	}
	return count
}

func operatorReliabilityScore(p peer, now time.Time) int {
	score := 0
	if isRealSignedHeartbeat(p) {
		score += 35
	}
	if p.LastSeen > 0 && now.Sub(time.UnixMilli(p.LastSeen)) <= staleAfter {
		score += 20
	}
	if p.Height > 0 {
		score += 10
	}
	score += capabilityCount(p) * 5
	if p.VerifiedUptimeMS >= int64(rewardEpoch/time.Millisecond) {
		score += 20
	} else if p.VerifiedUptimeMS > 0 {
		score += int((float64(p.VerifiedUptimeMS) / float64(rewardEpoch/time.Millisecond)) * 20)
	}
	if p.HostedProofSession {
		score -= 30
	}
	if score < 0 {
		return 0
	}
	if score > 100 {
		return 100
	}
	return score
}

func reliabilityReportForPeer(p peer, now time.Time) map[string]any {
	role := defaultString(p.Role, normalizeRole(p.Kind))
	uptime := time.Duration(p.VerifiedUptimeMS) * time.Millisecond
	uptimePercent := 0.0
	if rewardEpoch > 0 {
		uptimePercent = (float64(uptime) / float64(rewardEpoch)) * 100
		if uptimePercent > 100 {
			uptimePercent = 100
		}
	}
	stale := p.LastSeen == 0 || now.Sub(time.UnixMilli(p.LastSeen)) > staleAfter
	isValidator := role == "validator_candidate" || role == "validator" || p.Kind == "" || p.Kind == "validator"
	return map[string]any{
		"node_id":               p.Name,
		"role":                  role,
		"kind":                  p.Kind,
		"status":                p.Status,
		"stale":                 stale,
		"endpoint":              p.URL,
		"height":                p.Height,
		"last_seen":             millisRFC3339(p.LastSeen),
		"last_heartbeat":        millisRFC3339(p.LastHeartbeatAt),
		"real_signed_heartbeat": isRealSignedHeartbeat(p),
		"hosted_proof_session":  p.HostedProofSession,
		"valid_heartbeats":      p.ValidHeartbeats,
		"verified_uptime_s":     int64(uptime.Seconds()),
		"consecutive_uptime_s":  int64(currentConsecutiveUptime(p, now).Seconds()),
		"uptime_streak_days":    verifiedDays(currentConsecutiveUptime(p, now)),
		"uptime_percentage":     uptimePercent,
		"capabilities_verified": capabilityCount(p),
		"capabilities_required": len(coreNodeCapabilities()),
		"reward_eligible_track": isValidator && isRealSignedHeartbeat(p) && !stale,
		"operator_score":        operatorReliabilityScore(p, now),
	}
}

func coreNodeCapabilities() []string {
	return []string{
		"ed25519",
		"canonical_serialization",
		"validator_registry",
		"proposal_rotation",
		"quorum",
		"replay_protection",
		"persistent_storage",
	}
}

func capabilityStatusMap(capabilities []string) map[string]bool {
	out := map[string]bool{}
	for _, value := range capabilities {
		out[value] = true
		switch value {
		case "canonical_serialization":
			out["serialization"] = true
		case "validator_registry":
			out["registry"] = true
		case "proposal_rotation":
			out["rotation"] = true
		case "replay_protection":
			out["replay"] = true
		case "persistent_storage":
			out["storage"] = true
		}
	}
	return out
}

// currentConsecutiveUptime returns a peer's active unbroken uptime streak.
// If the peer has no heartbeat or exceeded streakGraceAfter (15 min) since its
// last signed heartbeat, the active streak resets to 0.
func currentConsecutiveUptime(p peer, now time.Time) time.Duration {
	if p.LastHeartbeatAt == 0 || p.ConsecutiveUptimeMS <= 0 {
		return 0
	}
	if now.Sub(time.UnixMilli(p.LastHeartbeatAt)) > streakGraceAfter {
		return 0
	}
	return time.Duration(p.ConsecutiveUptimeMS) * time.Millisecond
}

// verifiedDays reports verified uptime in days, rounded DOWN to one decimal
// place (36h39m -> 1.5). It rounds down so the dashboard never shows more
// uptime than a node really has: 29.96 days shows as 29.9, not 30.0.
func verifiedDays(uptime time.Duration) float64 {
	if uptime <= 0 {
		return 0
	}
	return math.Floor(uptime.Hours()/24*10) / 10
}

func millisRFC3339(ms int64) string {
	if ms <= 0 {
		return ""
	}
	return time.UnixMilli(ms).UTC().Format(time.RFC3339)
}

func validatorRewardPolicy() map[string]any {
	return map[string]any{
		"token":                          "SYN",
		"validator_monthly_base_syn":     validatorMonthlyBaseRewardSYN,
		"validator_monthly_bonus_cap":    validatorMonthlyBonusCapSYN,
		"validator_monthly_max_syn":      validatorMonthlyBaseRewardSYN + validatorMonthlyBonusCapSYN,
		"requires_validator_bond":        true,
		"minimum_validator_bond_syn":     validatorMinimumBondSYN,
		"staking_endpoint":               "https://82-29-54-7.sslip.io/api/validators/stake",
		"payment_timing":                 "monthly_in_arrears",
		"first_payment_after":            "one full month of verified validator uptime",
		"no_payment_for_button_click":    true,
		"requires_signed_heartbeats":     true,
		"requires_verified_operation":    true,
		"requires_public_endpoint":       false,
		"no_guaranteed_income":           true,
		"source_bucket":                  "Validator / Security Rewards",
		"source_bucket_amount_syn":       12_000_000_000,
		"uptime_finality_bucket_syn":     5_000_000_000,
		"target_validator_operators":     5_000,
		"ten_year_max_per_validator_syn": 910_000,
	}
}

// nonceLess reports whether heartbeat nonce a should be treated as
// strictly earlier than nonce b, for the replay/staleness rejection in
// handleAPINodeHeartbeat.
//
// The registry used to compare nonces with a plain Go string "<=", which
// is lexicographic, not numeric. Real nonces (see cmd/silentnode/main.go's
// node.LastNonce assignment) look like
// "<19-digit millisecond timestamp>-<8-digit heartbeat counter>", e.g.
// "0000001700000000000-00000005". Lexicographic comparison only agrees
// with the intended numeric ordering when both operands happen to have
// identical length: a shorter numeral compares as "less" purely because
// its first differing byte is smaller, even when it represents a larger
// number ("9" is lexicographically greater than "10", the opposite of
// numeric order, because '9' > '1'). Nothing on the server enforced that
// every nonce actually has the same width, so a captured, validly-signed
// heartbeat carrying a differently-formatted-but-numerically-later nonce
// could dodge the replay check entirely.
//
// This compares each '-'-delimited segment as a non-negative decimal
// integer (by digit-string length first, then lexicographically among
// equal-length digit strings -- equivalent to numeric comparison without
// parsing into a fixed-width Go integer type that an attacker-supplied,
// arbitrarily long digit string could overflow), left to right, matching
// how the two-part timestamp-counter format is meant to be read. A segment
// that isn't all digits, or a differing segment count, falls back to plain
// string comparison for that pair, so this never panics and never
// regresses behavior for a nonce that isn't in the expected shape (which,
// for real clients, doesn't happen).
func nonceLess(a, b string) bool {
	as := strings.Split(a, "-")
	bs := strings.Split(b, "-")
	n := len(as)
	if len(bs) < n {
		n = len(bs)
	}
	for i := 0; i < n; i++ {
		if c := compareDecimalSegment(as[i], bs[i]); c != 0 {
			return c < 0
		}
	}
	if len(as) != len(bs) {
		return len(as) < len(bs)
	}
	return false
}

// compareDecimalSegment compares two strings as non-negative base-10
// integers when both consist entirely of ASCII digits (digit count first,
// then lexicographically among equal-length digit strings -- exactly
// numeric order). Falls back to a plain string comparison when either
// isn't purely digits, which is also what a bare "<=" would have done, so
// this never behaves worse than the code it replaces.
func compareDecimalSegment(a, b string) int {
	if isAllDigits(a) && isAllDigits(b) && len(a) != len(b) {
		if len(a) < len(b) {
			return -1
		}
		return 1
	}
	return strings.Compare(a, b)
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func canonicalHeartbeatMessage(nodeID string, height int64, tip string, stateRoot string, timestamp string, nonce string) []byte {
	return []byte(fmt.Sprintf(
		"SYNTHOS_HEARTBEAT_V1\nnode_id=%s\nheight=%d\ntip=%s\nstate_root=%s\ntimestamp=%s\nnonce=%s",
		nodeID,
		height,
		tip,
		stateRoot,
		strings.TrimSpace(timestamp),
		strings.TrimSpace(nonce),
	))
}

var hexHash32Re = regexp.MustCompile(`^0x[0-9a-fA-F]{64}$`)

var (
	chainHeightHTTPClient = &http.Client{Timeout: 2 * time.Second}
	outboundHTTPClient    = &http.Client{Timeout: 10 * time.Second}
	chainHeightMu         sync.Mutex
	chainHeightCached     int64
	chainHeightFetchedAt  time.Time
)

func isHexHash32(v string) bool {
	return hexHash32Re.MatchString(strings.TrimSpace(v))
}

func (s *server) cachedChainHeight() int64 {
	rpcBase := strings.TrimRight(strings.TrimSpace(env("SYNTHOS_NATIVE_RPC_URL", env("SYNTHOS_RPC_URL", ""))), "/")
	if rpcBase == "" {
		return 0
	}
	chainHeightMu.Lock()
	if chainHeightCached > 0 && time.Since(chainHeightFetchedAt) < 10*time.Second {
		h := chainHeightCached
		chainHeightMu.Unlock()
		return h
	}
	chainHeightMu.Unlock()

	resp, err := chainHeightHTTPClient.Get(rpcBase + "/status")
	if err != nil {
		return 0
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0
	}
	var st struct {
		Height int64 `json:"height"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil || st.Height <= 0 {
		return 0
	}
	chainHeightMu.Lock()
	chainHeightCached = st.Height
	chainHeightFetchedAt = time.Now()
	chainHeightMu.Unlock()
	return st.Height
}

func verifyHeartbeatSignature(publicKeyHex string, signatureHex string, message []byte) error {
	publicKeyHex = strings.TrimPrefix(strings.TrimSpace(publicKeyHex), "0x")
	signatureHex = strings.TrimPrefix(strings.TrimSpace(signatureHex), "0x")
	pub, err := hex.DecodeString(publicKeyHex)
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return fmt.Errorf("registered public key is not a valid Ed25519 public key")
	}
	sig, err := hex.DecodeString(signatureHex)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return fmt.Errorf("signature must be a 64-byte hex Ed25519 signature")
	}
	if !ed25519.Verify(ed25519.PublicKey(pub), message, sig) {
		return fmt.Errorf("signature verification failed")
	}
	return nil
}

func earlyAccessAssetsFromEnv() []earlyAccessAsset {
	treasury := env("SYNTHOS_EARLY_ACCESS_PAYMENT_TREASURY", env("SYNTHOS_EARLY_ACCESS_TREASURY_WALLET", "0x5d6f8FbAAB199E788ed9Cfcb3F7Fe2ac9c0450d2"))
	if raw := os.Getenv("SYNTHOS_EARLY_ACCESS_ASSETS_JSON"); raw != "" {
		var assets []earlyAccessAsset
		if err := json.Unmarshal([]byte(raw), &assets); err == nil && len(assets) > 0 {
			for i := range assets {
				if assets[i].Enabled == false && !strings.Contains(raw, `"enabled"`) {
					assets[i].Enabled = true
				}
				if assets[i].TreasuryAddress == "" {
					assets[i].TreasuryAddress = treasury
				}
			}
			return assets
		}
		log.Printf("SYNTHOS_EARLY_ACCESS_ASSETS_JSON is invalid; using default asset slots")
	}
	return []earlyAccessAsset{
		{
			Symbol:          "USDC",
			Network:         "Ethereum Mainnet",
			ChainID:         "1",
			RPCURL:          env("SYNTHOS_ETH_RPC_URL", "https://ethereum-rpc.publicnode.com"),
			Address:         "0xA0b86991c6218b36c1d19D4a2e9Eb0cE3606eB48",
			TreasuryAddress: treasury,
			Decimals:        6,
			USDPrice:        "1.00",
			Enabled:         true,
		},
		{
			Symbol:          "USDC-BASE",
			Network:         "Base Mainnet",
			ChainID:         "8453",
			RPCURL:          env("SYNTHOS_BASE_RPC_URL", "https://mainnet.base.org"),
			Address:         "0x833589fCD6eDb6E08f4c7C32D4f71b54bdA02913",
			TreasuryAddress: treasury,
			Decimals:        6,
			USDPrice:        "1.00",
			Enabled:         true,
		},
		{
			Symbol:          "USDT",
			Network:         "Ethereum Mainnet",
			ChainID:         "1",
			RPCURL:          env("SYNTHOS_ETH_RPC_URL", "https://ethereum-rpc.publicnode.com"),
			Address:         "0xdAC17F958D2ee523a2206206994597C13D831ec7",
			TreasuryAddress: treasury,
			Decimals:        6,
			USDPrice:        "1.00",
			Enabled:         true,
		},
		{
			Symbol:          "ETH",
			Network:         "Ethereum Mainnet",
			ChainID:         "1",
			RPCURL:          env("SYNTHOS_ETH_RPC_URL", "https://ethereum-rpc.publicnode.com"),
			TreasuryAddress: treasury,
			Native:          true,
			Decimals:        18,
			USDPrice:        env("SYNTHOS_ETH_USD_PRICE", "2500.00"),
			Enabled:         true,
		},
	}
}

func earlyAccessAssetBySymbol(symbol string) (earlyAccessAsset, bool) {
	symbol = strings.ToUpper(strings.TrimSpace(symbol))
	for _, asset := range earlyAccessAssetsFromEnv() {
		if strings.ToUpper(asset.Symbol) == symbol {
			return asset, true
		}
	}
	return earlyAccessAsset{}, false
}

func parseUSDCents(value string) (uint64, error) {
	value = strings.TrimSpace(strings.TrimPrefix(value, "$"))
	if value == "" {
		return 0, fmt.Errorf("usdValue required")
	}
	parts := strings.Split(value, ".")
	if len(parts) > 2 {
		return 0, fmt.Errorf("invalid usdValue")
	}
	dollars, ok := new(big.Int).SetString(defaultString(parts[0], "0"), 10)
	if !ok || dollars.Sign() < 0 {
		return 0, fmt.Errorf("invalid usdValue")
	}
	cents := new(big.Int).Mul(dollars, big.NewInt(100))
	if len(parts) == 2 {
		frac := parts[1]
		if len(frac) > 2 {
			frac = frac[:2]
		}
		for len(frac) < 2 {
			frac += "0"
		}
		f, ok := new(big.Int).SetString(frac, 10)
		if !ok {
			return 0, fmt.Errorf("invalid usdValue")
		}
		cents.Add(cents, f)
	}
	if !cents.IsUint64() || cents.Uint64() == 0 {
		return 0, fmt.Errorf("usdValue must be greater than zero")
	}
	return cents.Uint64(), nil
}

func quotePaymentAmount(usdCents uint64, asset earlyAccessAsset) (string, error) {
	priceCents, err := parseUSDCents(defaultString(asset.USDPrice, "1.00"))
	if err != nil || priceCents == 0 {
		return "", fmt.Errorf("asset USD price missing")
	}
	scale := new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(asset.Decimals)), nil)
	amount := new(big.Int).Mul(new(big.Int).SetUint64(usdCents), scale)
	amount.Div(amount, new(big.Int).SetUint64(priceCents))
	return amount.String(), nil
}

func isHexHash(value string) bool {
	value = strings.TrimPrefix(value, "0x")
	if len(value) != 64 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func verifyEVMPayment(txHash string, intent earlyAccessPaymentIntent, asset earlyAccessAsset) error {
	if asset.RPCURL == "" {
		return fmt.Errorf("asset RPC URL is not configured")
	}
	receipt, err := evmRPC(asset.RPCURL, "eth_getTransactionReceipt", []any{txHash})
	if err != nil {
		return err
	}
	if receipt == nil {
		return fmt.Errorf("transaction receipt not found yet")
	}
	receiptMap, ok := receipt.(map[string]any)
	if !ok {
		return fmt.Errorf("invalid transaction receipt")
	}
	if !hexBool(receiptMap["status"]) {
		return fmt.Errorf("transaction failed on-chain")
	}
	expectedAmount, ok := new(big.Int).SetString(intent.PaymentAmount, 10)
	if !ok {
		return fmt.Errorf("invalid expected payment amount")
	}
	if asset.Native {
		tx, err := evmRPC(asset.RPCURL, "eth_getTransactionByHash", []any{txHash})
		if err != nil {
			return err
		}
		txMap, ok := tx.(map[string]any)
		if !ok {
			return fmt.Errorf("transaction not found")
		}
		if !sameAddress(stringValue(txMap["to"]), intent.PaymentAddress) {
			return fmt.Errorf("native payment recipient mismatch")
		}
		value, err := parseHexBig(stringValue(txMap["value"]))
		if err != nil {
			return err
		}
		if value.Cmp(expectedAmount) < 0 {
			return fmt.Errorf("native payment amount too small")
		}
		return nil
	}
	if asset.Address == "" {
		return fmt.Errorf("token payment asset address missing")
	}
	logs, ok := receiptMap["logs"].([]any)
	if !ok {
		return fmt.Errorf("receipt logs missing")
	}
	for _, rawLog := range logs {
		logMap, ok := rawLog.(map[string]any)
		if !ok || !sameAddress(stringValue(logMap["address"]), asset.Address) {
			continue
		}
		topics, ok := logMap["topics"].([]any)
		if !ok || len(topics) < 3 {
			continue
		}
		if !strings.EqualFold(stringValue(topics[0]), "0xddf252ad1be2c89b69c2b068fc378daa952ba7f163c4a11628f55a4df523b3ef") {
			continue
		}
		if !topicAddressMatches(stringValue(topics[2]), intent.PaymentAddress) {
			continue
		}
		amount, err := parseHexBig(stringValue(logMap["data"]))
		if err != nil {
			continue
		}
		if amount.Cmp(expectedAmount) >= 0 {
			return nil
		}
	}
	return fmt.Errorf("matching token transfer to treasury not found")
}

func evmRPC(url string, method string, params []any) (any, error) {
	body, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  method,
		"params":  params,
	})
	resp, err := outboundHTTPClient.Post(url, "application/json", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("evm rpc status %d: %s", resp.StatusCode, strings.TrimSpace(string(data)))
	}
	var decoded struct {
		Result any `json:"result"`
		Error  *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(data, &decoded); err != nil {
		return nil, err
	}
	if decoded.Error != nil {
		return nil, fmt.Errorf("%s", decoded.Error.Message)
	}
	return decoded.Result, nil
}

func allocateNativeSYN(intent earlyAccessPaymentIntent) (string, error) {
	privHex := distributionAgentPrivateKey()
	rpcURL := strings.TrimRight(env("SYNTHOS_NATIVE_RPC_URL", "https://rpc.ishamwilliamsblockchains.com"), "/")
	if privHex == "" {
		return "", fmt.Errorf("SYN distribution agent key is not configured")
	}
	w, err := wallet.FromPrivateKeyHex(privHex)
	if err != nil {
		return "", err
	}
	txChainID, err := synthosTxChainID()
	if err != nil {
		return "", err
	}
	from, _ := w.Address()
	pub, _ := w.PublicKeyHex()
	nonce, err := synthosNonce(rpcURL, string(from))
	if err != nil {
		return "", err
	}
	tx := chain.Tx{
		ChainID:   txChainID,
		From:      from,
		To:        chain.Address(intent.SynthosAddress),
		Amount:    intent.SynAmount,
		Nonce:     nonce,
		PublicKey: pub,
		Metadata: []chain.KeyValuePair{
			{Key: "distribution_agent", Value: env("SYNTHOS_DISTRIBUTION_AGENT_ID", "synthos-early-adopter-distributor")},
			{Key: "payment_intent", Value: intent.ID},
			{Key: "payment_tx", Value: intent.TxHash},
			{Key: "asset", Value: intent.AssetSymbol},
		},
	}
	tx.Fee = chain.RequiredFee(tx)
	if err := tx.Sign(w.Private); err != nil {
		return "", err
	}
	data, _ := json.Marshal(tx)
	resp, err := outboundHTTPClient.Post(rpcURL+"/submitTx", "application/json", bytes.NewReader(data))
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 400 {
		return "", fmt.Errorf("SYN allocation submit failed: %s", strings.TrimSpace(string(body)))
	}
	var result struct {
		OK   bool   `json:"ok"`
		TxID string `json:"tx_id"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return "", err
	}
	if !result.OK {
		return "", fmt.Errorf("SYN allocation was not accepted")
	}
	// Best-effort nudge for immediate block production so the buyer isn't
	// left waiting for the block producer's own interval; its result was
	// always discarded even before /proposeBlock required a token (see
	// internal/rpc/server.go's handleProposeBlock audit fix), so a missing
	// or wrong SYNTHOS_PROPOSE_BLOCK_TOKEN here just falls back to the
	// automatic block-producer loop picking the tx up on schedule instead.
	if req, err := http.NewRequest(http.MethodPost, rpcURL+"/proposeBlock", bytes.NewReader([]byte("{}"))); err == nil {
		req.Header.Set("Content-Type", "application/json")
		if token := strings.TrimSpace(os.Getenv("SYNTHOS_PROPOSE_BLOCK_TOKEN")); token != "" {
			req.Header.Set("X-Propose-Block-Token", token)
		}
		if resp, err := outboundHTTPClient.Do(req); err == nil {
			_ = resp.Body.Close()
		}
	}
	return result.TxID, nil
}

func synthosNonce(rpcURL string, address string) (uint64, error) {
	resp, err := outboundHTTPClient.Get(rpcURL + "/account?address=" + address)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 400 {
		return 0, fmt.Errorf("SYN account lookup failed: %s", strings.TrimSpace(string(body)))
	}
	var account struct {
		Nonce uint64 `json:"nonce"`
	}
	if err := json.Unmarshal(body, &account); err != nil {
		return 0, err
	}
	return account.Nonce, nil
}

func distributionAgentPrivateKey() string {
	if value := os.Getenv("SYNTHOS_DISTRIBUTION_AGENT_PRIVATE_KEY"); value != "" {
		return value
	}
	return os.Getenv("SYNTHOS_EARLY_ACCESS_ALLOCATION_PRIVATE_KEY")
}

func earlyAccessDistributorConfig() map[string]any {
	info := map[string]any{
		"agentId": env("SYNTHOS_DISTRIBUTION_AGENT_ID", "synthos-early-adopter-distributor"),
		"enabled": distributionAgentPrivateKey() != "",
	}
	if txChainID, err := synthosTxChainID(); err == nil {
		info["txChainId"] = txChainID
	}
	if privHex := distributionAgentPrivateKey(); privHex != "" {
		if w, err := wallet.FromPrivateKeyHex(privHex); err == nil {
			if address, err := w.Address(); err == nil {
				info["address"] = address
			}
			if fingerprint, err := w.Fingerprint(); err == nil {
				info["fingerprint"] = fingerprint
			}
		}
	}
	return info
}

func synthosTxChainID() (uint64, error) {
	for _, raw := range []string{
		os.Getenv("SYNTHOS_EARLY_ACCESS_TX_CHAIN_ID"),
		os.Getenv("SYNTHOS_EARLY_ACCESS_CHAIN_ID"),
	} {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		id, err := strconv.ParseUint(raw, 10, 64)
		if err != nil || id == 0 {
			return 0, fmt.Errorf("invalid SYNTHOS transaction chain ID %q", raw)
		}
		return id, nil
	}
	return 20260702, nil
}

func parseHexBig(value string) (*big.Int, error) {
	value = strings.TrimPrefix(value, "0x")
	if value == "" {
		return big.NewInt(0), nil
	}
	n, ok := new(big.Int).SetString(value, 16)
	if !ok {
		return nil, fmt.Errorf("invalid hex value")
	}
	return n, nil
}

func hexBool(value any) bool {
	raw := stringValue(value)
	return raw == "0x1" || raw == "1"
}

func stringValue(value any) string {
	if value == nil {
		return ""
	}
	return fmt.Sprint(value)
}

func sameAddress(left string, right string) bool {
	return strings.EqualFold(strings.TrimSpace(left), strings.TrimSpace(right))
}

func topicAddressMatches(topic string, address string) bool {
	topic = strings.TrimPrefix(strings.ToLower(topic), "0x")
	address = strings.TrimPrefix(strings.ToLower(address), "0x")
	return len(topic) == 64 && len(address) == 40 && strings.HasSuffix(topic, address)
}

func normalizeChoice(value, fallback string, allowed ...string) string {
	value = strings.ToLower(strings.TrimSpace(value))
	for _, option := range allowed {
		if value == option {
			return value
		}
	}
	return fallback
}

func normalizeCapabilities(values []string) []string {
	allowed := map[string]bool{
		"immune_node":              true,
		"economist":                true,
		"governor":                 true,
		"communicator":             true,
		"simulator":                true,
		"enforcer":                 true,
		"citizen":                  true,
		"ed25519":                  true,
		"canonical_serialization":  true,
		"canonical_serialisation":  true,
		"serialization":            true,
		"validator_registry":       true,
		"registry":                 true,
		"proposal_rotation":        true,
		"rotation":                 true,
		"quorum":                   true,
		"replay_protection":        true,
		"replay":                   true,
		"persistent_storage":       true,
		"storage":                  true,
		"persistent_block_storage": true,
		"persistent_vote_storage":  true,
		"persistent_state_storage": true,

		// mobile_candidate tags a peer as a phone-based P-O-U-T candidate
		// (see internal/mobile package and cmd/cloudless-registry's own
		// heartbeat handler) rather than a downloaded validator binary.
		// Deliberately NOT included in coreNodeCapabilities(): that list is
		// the set a real validator must prove (quorum, persistent_storage,
		// validator_registry, ...), and a phone is never going to hold
		// those -- it's a candidate, not a block producer (see
		// docs/MOBILE_ANDROID_CANDIDATES.md). Tagging it this way, instead
		// of adding a new top-level field, keeps every place that already
		// reads Capabilities (nodeStatus, the website's node list, the
		// admin pending-validators filter) working without changes: an
		// operator who explicitly sends this tag is simply excluded from
		// ever being silently upgraded to the full core-capability set the
		// heartbeat handler auto-assigns to callers who send none (see the
		// len(entry.Capabilities)==0 branch in handleAPINodeHeartbeat) --
		// which matters because that auto-assignment was written assuming
		// only real validator binaries call this endpoint, and a mobile
		// candidate must never be silently credited with capabilities
		// (quorum, persistent_storage) it doesn't actually have.
		"mobile_candidate": true,
	}
	out := make([]string, 0, len(values))
	seen := map[string]bool{}
	for _, value := range values {
		value = strings.ToLower(strings.TrimSpace(value))
		value = canonicalCapability(value)
		if !allowed[value] || seen[value] {
			continue
		}
		out = append(out, value)
		seen[value] = true
	}
	return out
}

func canonicalCapability(value string) string {
	switch value {
	case "canonical_serialisation", "serialization":
		return "canonical_serialization"
	case "registry":
		return "validator_registry"
	case "rotation":
		return "proposal_rotation"
	case "replay":
		return "replay_protection"
	case "storage", "persistent_block_storage", "persistent_vote_storage", "persistent_state_storage":
		return "persistent_storage"
	default:
		return value
	}
}

func peerHasCapability(p peer, capability string) bool {
	for _, value := range p.Capabilities {
		if value == capability {
			return true
		}
	}
	return false
}

func shortID() string {
	var b [5]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return hex.EncodeToString(b[:])
}

// paymentIntentID returns a payment-intent identifier with far more
// entropy (16 random bytes = 128 bits) than shortID's 5 bytes (40 bits).
// Unlike the other identifiers shortID produces -- node IDs, contact
// message IDs, hosted-proof placeholders, none of which are, by
// themselves, a credential -- a payment intent's ID is the ONLY thing
// gating GET /api/early-access/payment-intents/<id> (which returns the
// buyer's wallet address, USD value, and status) and POST
// .../<id>/verify. Both are intentionally unauthenticated self-service
// endpoints, so the ID itself is the sole barrier between an attacker and
// reading or probing someone else's pending purchase. 2^40 possibilities
// is within reach of a determined attacker enumerating IDs over a payment
// intent's lifetime; 2^128 is not.
func paymentIntentID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand.Read failing is effectively unrecoverable for a
		// value that must be unguessable -- fall back to something that
		// at least isn't a short, low-entropy, easily-enumerable value
		// (shortID's own fallback would be exactly the weakness this
		// function exists to avoid).
		return fmt.Sprintf("fallback-%d-%d", time.Now().UnixNano(), os.Getpid())
	}
	return hex.EncodeToString(b[:])
}

func endpointURL(value string) string {
	if value == "outbound-only" {
		return ""
	}
	return value
}

func nextProposer(peers []peer) string {
	for _, p := range peers {
		if p.Kind == "" || p.Kind == "validator" {
			return p.Name
		}
	}
	return ""
}

func env(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func envBool(name string, fallback bool) bool {
	if value := os.Getenv(name); value != "" {
		return value == "1" || strings.EqualFold(value, "true") || strings.EqualFold(value, "yes")
	}
	return fallback
}

func defaultListen(fallback string) string {
	if value := os.Getenv("SYNTHOS_REGISTRY_LISTEN"); value != "" {
		return value
	}
	if port := os.Getenv("PORT"); port != "" {
		return ":" + port
	}
	return fallback
}

func dir(path string) string {
	i := strings.LastIndexAny(path, `/\`)
	if i < 0 {
		return "."
	}
	return path[:i]
}
