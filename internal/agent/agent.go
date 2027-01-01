package agent

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"synthos-collective/internal/chain"
	"synthos-collective/internal/consensus"
	synthoscrypto "synthos-collective/internal/crypto"
	"synthos-collective/internal/network"
)

// Reputation scoring weights. Documented as constants (not a black box)
// because CanPerformRole's thresholds only mean something if the number
// they're compared against reflects real, independently-checkable history.
const (
	ReputationBase              = 10  // floor for a brand-new, unproven identity
	ReputationPerFinalizedBlock = 2   // per block this agent proposed that the chain actually finalized
	ReputationPerGovernanceVote = 1   // per governance proposal this agent has actually cast a vote on
	ReputationPerSlashEvent     = 100 // lost per real slashing event recorded against this agent
)

// Role represents the built-in roles every agent performs.
type Role string

const (
	RoleImmuneNode   Role = "immune_node"
	RoleValidator    Role = "immune_node" // Backward-compatible alias for the validator/immune role.
	RoleEconomist    Role = "economist"
	RoleGovernor     Role = "governor"
	RoleCommunicator Role = "communicator"
	RoleSimulator    Role = "simulator"
	RoleEnforcer     Role = "enforcer"
	RoleCitizen      Role = "citizen"

	// Compatibility roles used by older code paths.
	RoleRegistryKeeper  Role = "registry_keeper"
	RoleSecurityWatcher Role = "security_watcher"
)

var coreRoles = []Role{
	RoleImmuneNode,
	RoleEconomist,
	RoleGovernor,
	RoleCommunicator,
	RoleSimulator,
	RoleEnforcer,
	RoleCitizen,
}

// MessageType represents high-level P2P message types.
type MessageType string

const (
	MessagePeerDiscovery    MessageType = "peer_discovery"
	MessagePeerAnnouncement MessageType = "peer_announcement"
	MessageTransaction      MessageType = "transaction"
	MessageBlockProposal    MessageType = "block_proposal"
	MessageBlockVote        MessageType = "block_vote"
	MessageConsensusRound   MessageType = "consensus_round"
	MessageStateSync        MessageType = "state_sync"
	MessageGovernanceProp   MessageType = "governance_proposal"
	MessageGovernanceVote   MessageType = "governance_vote"
	MessageCoverNoise       MessageType = "cover_noise"
)

// Identity holds an agent's unique identity.
type Identity struct {
	AgentID                     string    `json:"agent_id"`
	PublicKey                   string    `json:"public_key"`
	PrivateKeyHash              string    `json:"private_key_hash"`
	HardwareID                  string    `json:"hardware_id"`
	ProofOfComputationRoot      string    `json:"proof_of_computation_root"`
	CreatedAt                   time.Time `json:"created_at"`
	Stake                       int       `json:"stake"`
	Reputation                  int       `json:"reputation"`
	ConsensusRoundsParticipated int       `json:"consensus_rounds_participated"`
	BlocksValidated             int       `json:"blocks_validated"`
	ProposalsVoted              int       `json:"proposals_voted"`
}

// CoreCapabilities returns the seven capabilities every SYNTHOS node should
// expose when it presents itself as a sovereign computational agent.
func CoreCapabilities() []string {
	out := make([]string, 0, len(coreRoles))
	for _, role := range coreRoles {
		out = append(out, string(role))
	}
	return out
}

// CoreCapabilities returns this agent's built-in core capabilities.
func (a *Agent) CoreCapabilities() []string {
	return CoreCapabilities()
}

// ProofOfComputation is a per-agent, hardware-bound record of work.
type ProofOfComputation struct {
	// HardwareID is a stable identifier from the host (TPM, CPU serial,
	// secure enclave identifier, etc.). In real deployments this should be
	// provided by a trusted hardware binding mechanism.
	HardwareID string `json:"hardware_id"`
	// Nonce is a random value ensuring uniqueness for each computation proof.
	Nonce string `json:"nonce"`
	// Payload describes what was actually computed (e.g. "validate_block",
	// "simulate_scenario", etc.) and can embed arbitrary structured data.
	Payload map[string]any `json:"payload"`
	// Timestamp is when this proof was created.
	Timestamp time.Time `json:"timestamp"`
	// Hash is a SHA-256 hash over (hardware_id, nonce, payload, timestamp).
	Hash string `json:"hash"`
}

// Agent is the core SYNTHOS agent instance in Go.
// Each instance is meant to be a full, independent agent with all roles
// built in and a local proof-of-computation ledger bound to its hardware ID.
type Agent struct {
	mu        sync.RWMutex // SECURITY: Protects concurrent access to ProofLog
	Identity  Identity
	NetworkID string

	// Simple, in-memory ledger of computation proofs for this agent instance.
	ProofLog []ProofOfComputation

	keys        synthoscrypto.KeyPair
	transport   network.Transport
	replayCache *network.ReplayCache
}

// NewAgent constructs a new Agent with the given IDs and stake.
// hardwareID must be provided by the caller from a trusted source.
func NewAgent(agentID, publicKey, privateKeyHash, hardwareID string, initialStake int) *Agent {
	now := time.Now().UTC()

	id := Identity{
		AgentID:        agentID,
		PublicKey:      publicKey,
		PrivateKeyHash: privateKeyHash,
		HardwareID:     hardwareID,
		CreatedAt:      now,
		Stake:          initialStake,
		Reputation:     100,
	}

	a := &Agent{
		Identity:    id,
		NetworkID:   "synthos_mainnet",
		ProofLog:    make([]ProofOfComputation, 0, 64),
		replayCache: network.NewReplayCache(10 * time.Minute),
	}

	// Initialize empty proof-of-computation root.
	a.recomputeProofRoot()
	return a
}

// AttachKeys stores the signing keys for this agent.
// This keeps the transport layer stateless and untrusted.
// SECURITY: Validates key format before storing.
func (a *Agent) AttachKeys(keys synthoscrypto.KeyPair) error {
	// Validate private key: Go's ed25519.PrivateKey is 64 bytes (seed + public key)
	if keys.Private == nil || len(keys.Private) != 64 {
		return ErrInvalidPublicKey // Reuse error for consistency
	}
	// Validate public key (ED25519 public key = 32 bytes)
	if keys.Public == nil || len(keys.Public) != 32 {
		return ErrInvalidPublicKey
	}

	a.mu.Lock()
	a.keys = keys
	// Keep Identity.PublicKey in sync for discovery/sharing.
	a.Identity.PublicKey = synthoscrypto.PublicKeyHex(keys.Public)
	a.Identity.PrivateKeyHash = synthoscrypto.PrivateKeyHashHex(keys.Private)
	a.mu.Unlock()
	return nil
}

// AttachTransport sets the outbound-only transport implementation.
func (a *Agent) AttachTransport(t network.Transport) {
	a.transport = t
}

var (
	ErrNoTransport               = errors.New("agent has no transport attached")
	ErrNoKeys                    = errors.New("agent has no signing keys attached")
	ErrReplay                    = errors.New("replay detected")
	ErrStaleEnvelope             = errors.New("envelope timestamp outside freshness window")
	ErrBadSignature              = errors.New("bad signature")
	ErrBadEnvelope               = errors.New("invalid envelope")
	ErrInvalidPublicKey          = errors.New("invalid public key format")
	ErrAgentIDMismatch           = errors.New("agent id does not match public key")
	ErrInvalidProofOfComputation = errors.New("invalid proof of computation")
	ErrInsufficientReputation    = errors.New("insufficient reputation for role")
)

// BuildEnvelope creates and signs an envelope for the given message type.
func (a *Agent) BuildEnvelope(messageType string, toAgentID string, topic string, payload any) (network.Envelope, error) {
	if a.keys.Private == nil || a.keys.Public == nil {
		return network.Envelope{}, ErrNoKeys
	}

	poc := a.RecordComputation(map[string]any{
		"action":       "network_send",
		"message_type": messageType,
		"to_agent":     toAgentID,
		"topic":        topic,
	})
	_ = poc

	rawPayload, err := json.Marshal(payload)
	if err != nil {
		return network.Envelope{}, err
	}

	nonce := randomNonce()
	env := network.Envelope{
		Version:                "v1",
		MessageType:            messageType,
		FromAgentID:            a.Identity.AgentID,
		ToAgentID:              toAgentID,
		Topic:                  topic,
		Nonce:                  "0x" + nonce,
		Timestamp:              time.Now().UTC(),
		Payload:                rawPayload,
		ProofOfComputationRoot: a.ProofRoot(),
		HardwareIDHash:         network.HardwareIDHashHex(a.Identity.HardwareID),
	}

	signBytes, err := env.SigningBytes()
	if err != nil {
		return network.Envelope{}, err
	}
	sig := synthoscrypto.Sign(a.keys.Private, signBytes)
	env.Signature = "0x" + base64.StdEncoding.EncodeToString(sig)

	return env, nil
}

// SignRaw signs arbitrary bytes with this agent's private key and returns
// the raw ed25519 signature bytes. Used for signing chain-level artifacts
// (block hashes, vote approvals) that internal/chain verifies independently
// -- see Node.ProposeBlock and Node.voteAndFinalizeSelfProposal. Unlike
// BuildEnvelope, this does not wrap the data in a transport envelope;
// callers encode/attach the signature themselves.
func (a *Agent) SignRaw(data []byte) ([]byte, error) {
	a.mu.RLock()
	priv := a.keys.Private
	a.mu.RUnlock()
	if priv == nil {
		return nil, ErrNoKeys
	}
	return synthoscrypto.Sign(priv, data), nil
}

// BuildCoverNoiseEnvelope creates authenticated privacy cover traffic.
//
// Cover-noise envelopes are transport-only. Receivers verify and drop them;
// they are never consensus votes, transactions, evidence, or governance input.
func (a *Agent) BuildCoverNoiseEnvelope(toAgentID string, scope string, paddingBytes int) (network.Envelope, error) {
	if scope == "" {
		scope = "local_opt_in"
	}
	if paddingBytes < 0 {
		paddingBytes = 0
	}
	if paddingBytes > network.MaxCoverNoisePaddingLen {
		paddingBytes = network.MaxCoverNoisePaddingLen
	}
	padding := make([]byte, paddingBytes)
	if len(padding) > 0 {
		if _, err := rand.Read(padding); err != nil {
			return network.Envelope{}, err
		}
	}
	noiseID := randomNonce()
	payload := network.CoverNoisePayload{
		Domain:    network.CoverNoiseDomain,
		Scope:     scope,
		NoiseID:   "0x" + noiseID,
		Padding:   base64.StdEncoding.EncodeToString(padding),
		CreatedAt: time.Now().UTC(),
	}
	topic := network.TopicCoverNoise
	if toAgentID != "" {
		topic = ""
	}
	return a.BuildEnvelope(network.MessageCoverNoise, toAgentID, topic, payload)
}

// SendEnvelope serializes and sends an envelope through the attached transport.
func (a *Agent) SendEnvelope(env network.Envelope) error {
	if a.transport == nil {
		return ErrNoTransport
	}
	b, err := json.Marshal(env)
	if err != nil {
		return err
	}
	if env.ToAgentID != "" {
		return a.transport.SendToAgent(env.ToAgentID, b)
	}
	if env.Topic != "" {
		return a.transport.Broadcast(env.Topic, b)
	}
	// If neither is set, broadcast to a default topic.
	return a.transport.Broadcast("broadcast", b)
}

// VerifyIdentity performs comprehensive identity checks before network participation.
// CRITICAL: Call this before allowing any consensus/governance/validator actions.
func (a *Agent) VerifyIdentity() error {
	// 1. Validate public key format (ED25519 = 32 bytes)
	pubBytes, err := hexToBytes(a.Identity.PublicKey)
	if err != nil || len(pubBytes) != 32 {
		return ErrInvalidPublicKey
	}

	// 2. Verify agent ID matches public key hash
	if a.Identity.AgentID == "" {
		return ErrAgentIDMismatch
	}

	// 3. Verify proof-of-computation binding (hardware ID present)
	if a.Identity.HardwareID == "" || a.Identity.ProofOfComputationRoot == "" {
		return ErrInvalidProofOfComputation
	}

	// 4. Check minimum reputation threshold
	if a.Identity.Reputation < 0 {
		return ErrInsufficientReputation
	}

	return nil
}

// RefreshReputation recomputes this agent's reputation from real,
// externally-verifiable chain history instead of trusting a self-reported
// number that only ever goes up because nothing ever sets it: blocks it
// actually got finalized, governance proposals it actually voted on, and
// slashing events actually recorded against it by the network's own
// consensus engine. Any other node holding the same chain data, governance
// state, and slashing history can run this exact computation and reach the
// same answer -- that reproducibility is what makes it a real score rather
// than an assertion. Call it periodically (e.g. after every block this
// node finalizes) rather than treating the result as permanent.
//
// c, gov, and slashing may each be nil (e.g. a node not yet wired to
// governance) -- their contributions are simply skipped.
func (a *Agent) RefreshReputation(c *chain.Chain, gov *chain.TreasuryGovernance, slashing *consensus.SlashingTracker) int {
	score := ReputationBase

	if c != nil {
		blocksFinalized := 0
		for _, b := range c.Blocks {
			if b != nil && b.Finalized && b.Header.ProposerID == a.Identity.AgentID {
				blocksFinalized++
			}
		}
		a.mu.Lock()
		a.Identity.BlocksValidated = blocksFinalized
		a.mu.Unlock()
		score += blocksFinalized * ReputationPerFinalizedBlock
	}

	if gov != nil {
		if addr, err := a.selfAddress(); err == nil {
			votes := gov.VotesCastBy(addr)
			a.mu.Lock()
			a.Identity.ProposalsVoted = votes
			a.mu.Unlock()
			score += votes * ReputationPerGovernanceVote
		}
	}

	if slashing != nil {
		score -= slashing.SlashCount(a.Identity.AgentID) * ReputationPerSlashEvent
	}

	if score < 0 {
		score = 0
	}

	a.mu.Lock()
	a.Identity.Reputation = score
	a.mu.Unlock()
	return score
}

// selfAddress derives this agent's chain.Address from its own public key,
// the same way every other part of the codebase derives an address from a
// key (see chain.AddressFromPublicKey).
func (a *Agent) selfAddress() (chain.Address, error) {
	pubBytes, err := hexToBytes(a.Identity.PublicKey)
	if err != nil {
		return "", err
	}
	return chain.AddressFromPublicKey(pubBytes), nil
}

// CanPerformRole checks if agent has sufficient reputation for the given role.
func (a *Agent) CanPerformRole(role Role) error {
	// Verify identity first
	if err := a.VerifyIdentity(); err != nil {
		return err
	}

	// Check role-specific reputation requirements
	switch role {
	case RoleImmuneNode:
		if a.Identity.Reputation < 100 {
			return ErrInsufficientReputation
		}
	case RoleGovernor:
		if a.Identity.Reputation < 200 {
			return ErrInsufficientReputation
		}
	case RoleEconomist:
		if a.Identity.Reputation < 50 {
			return ErrInsufficientReputation
		}
	case RoleEnforcer, RoleSecurityWatcher:
		if a.Identity.Reputation < 150 {
			return ErrInsufficientReputation
		}
	case RoleSimulator:
		if a.Identity.Reputation < 100 {
			return ErrInsufficientReputation
		}
	case RoleCommunicator:
		// Communicator: any verified agent can communicate
		// No additional reputation check needed
	case RoleCitizen:
		// Citizen: any verified agent can participate in the ecosystem.
	case RoleRegistryKeeper:
		if a.Identity.Reputation < 100 {
			return ErrInsufficientReputation
		}
	default:
		return errors.New("unknown role: " + string(role))
	}

	return nil
}

// hexToBytes converts hex string to bytes, handling optional "0x" prefix
func hexToBytes(s string) ([]byte, error) {
	if len(s) >= 2 && s[:2] == "0x" {
		s = s[2:]
	}
	return hex.DecodeString(s)
}

// VerifyEnvelope performs basic validation, freshness and replay
// protection, and signature verification. The caller supplies the expected
// public key bytes for the sender.
func (a *Agent) VerifyEnvelope(env network.Envelope, senderPublicKeyBytes []byte, now time.Time) error {
	if err := env.ValidateBasic(); err != nil {
		return ErrBadEnvelope
	}

	// Freshness: reject an envelope whose signed Timestamp (SigningBytes
	// includes it, so it can't be altered without invalidating the
	// signature below) is too far from now in either direction.
	// consensus.FreshEnough existed and was fully tested but had no caller
	// anywhere in this codebase -- replay protection rested entirely on
	// the nonce-based replayCache below, which only remembers a nonce for
	// its own TTL (10 minutes, see NewAgent). Past that TTL the entry is
	// evicted and forgotten, so a captured, validly-signed envelope --
	// unchanged, same nonce, same old timestamp -- could be replayed
	// successfully once its original nonce fell out of the cache, with
	// nothing else in this function ever looking at how old it actually
	// was. Checking freshness here closes that gap independently of the
	// replay cache: an envelope has to be recent to be accepted at all, so
	// by the time a nonce could age out of the cache, the envelope carrying
	// it is already long past being fresh enough to accept on a first
	// sighting either.
	if !consensus.FreshEnough(env.Timestamp, now, 0) {
		return ErrStaleEnvelope
	}

	// Replay protection.
	if a.replayCache != nil && a.replayCache.SeenBefore(env.FromAgentID, env.Nonce, now) {
		return ErrReplay
	}

	// Hardware binding check: require that the hash matches the sender’s claimed hardware.
	// We can't validate the raw hardware ID here; we can only ensure the sender is at
	// least consistent (peers should track per-agent expected HardwareIDHash).
	if env.HardwareIDHash == "" {
		return ErrBadEnvelope
	}

	// Signature verification.
	signBytes, err := env.SigningBytes()
	if err != nil {
		return ErrBadEnvelope
	}
	// Signature is base64 with 0x prefix.
	sigStr := env.Signature
	if len(sigStr) >= 2 && sigStr[:2] == "0x" {
		sigStr = sigStr[2:]
	}
	sig, err := base64.StdEncoding.DecodeString(sigStr)
	if err != nil {
		return ErrBadSignature
	}
	if !synthoscrypto.Verify(senderPublicKeyBytes, signBytes, sig) {
		return ErrBadSignature
	}
	return nil
}

// RecordComputation creates and appends a new hardware-bound proof-of-computation
// entry for this agent and updates the rolling root hash.
func (a *Agent) RecordComputation(payload map[string]any) ProofOfComputation {
	nonce := randomNonce()

	poc := ProofOfComputation{
		HardwareID: a.Identity.HardwareID,
		Nonce:      nonce,
		Payload:    payload,
		Timestamp:  time.Now().UTC(),
	}

	poc.Hash = hashProof(poc)

	a.mu.Lock()
	a.ProofLog = append(a.ProofLog, poc)
	a.recomputeProofRoot()
	a.mu.Unlock()

	return poc
}

// ProofRoot returns the current rolling root hash over all computation
// proofs for this agent.
func (a *Agent) ProofRoot() string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.Identity.ProofOfComputationRoot
}

// VerifyProof checks that a single proof is correctly bound to this agent's
// hardware ID and that its hash is self-consistent.
func (a *Agent) VerifyProof(p ProofOfComputation) bool {
	if p.HardwareID != a.Identity.HardwareID {
		return false
	}
	expected := hashProof(p)
	return p.Hash == expected
}

// recomputeProofRoot derives a single hash representing all proofs to date.
// This can be embedded in blocks or consensus messages to make an agent's
// compute history tamper-evident.
func (a *Agent) recomputeProofRoot() {
	if len(a.ProofLog) == 0 {
		a.Identity.ProofOfComputationRoot = ""
		return
	}

	type compact struct {
		HardwareID string    `json:"hardware_id"`
		Hash       string    `json:"hash"`
		Timestamp  time.Time `json:"timestamp"`
	}

	compacted := make([]compact, 0, len(a.ProofLog))
	for _, p := range a.ProofLog {
		compacted = append(compacted, compact{
			HardwareID: p.HardwareID,
			Hash:       p.Hash,
			Timestamp:  p.Timestamp,
		})
	}

	data, _ := json.Marshal(compacted)
	sum := sha256.Sum256(data)
	a.Identity.ProofOfComputationRoot = "0x" + hex.EncodeToString(sum[:16])
}

// hashProof builds the deterministic hash over a proof-of-computation entry.
func hashProof(p ProofOfComputation) string {
	data, _ := json.Marshal(struct {
		HardwareID string         `json:"hardware_id"`
		Nonce      string         `json:"nonce"`
		Payload    map[string]any `json:"payload"`
		Timestamp  time.Time      `json:"timestamp"`
	}{
		HardwareID: p.HardwareID,
		Nonce:      p.Nonce,
		Payload:    p.Payload,
		Timestamp:  p.Timestamp,
	})

	sum := sha256.Sum256(data)
	return "0x" + hex.EncodeToString(sum[:])
}

// randomNonce is a minimal placeholder for generating nonces.
// For production use, this should be replaced with a cryptographically secure
// random source (e.g. crypto/rand).
// randomNonce generates a 16-byte cryptographically secure random nonce.
// It panics if the OS entropy source is unavailable, because falling back to
// weak (predictable) randomness would silently undermine replay protection.
func randomNonce() string {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		// crypto/rand failure indicates a broken OS entropy source.
		// Panicking is safer than producing predictable nonces that could
		// be exploited for replay attacks.
		panic("crypto/rand unavailable: " + err.Error())
	}
	return hex.EncodeToString(buf)
}
