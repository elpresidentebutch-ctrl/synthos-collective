package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"synthos-collective/internal/chain"
)

// ChainStatus holds the network parameters needed to construct and verify transactions.
type ChainStatus struct {
	ChainID   string `json:"chain_id"`
	TxChainID uint64 `json:"tx_chain_id"`
	Height    int64  `json:"height"`
	BaseFee   uint64 `json:"base_fee"`
}

// CommittedTx holds an on-chain transaction fetched directly from CometBFT RPC.
type CommittedTx struct {
	Tx           chain.Tx
	ExecCode     uint32
	Height       int64
	BlockTimeUTC string
}

// ChainClient abstracts node API and CometBFT RPC calls for sealing and verification.
type ChainClient interface {
	Status(ctx context.Context) (ChainStatus, error)
	AccountNonce(ctx context.Context, addr chain.Address) (uint64, error)
	AccountBalance(ctx context.Context, addr chain.Address) (uint64, error)
	SubmitTx(ctx context.Context, tx chain.Tx) (string, error)
	FetchTx(ctx context.Context, txID string) (CommittedTx, error)
}

// HTTPChainClient talks to a SYNTHOS LegacyAPI endpoint and CometBFT RPC endpoint.
type HTTPChainClient struct {
	NodeAPIURL  string
	CometRPCURL string
	HTTP        *http.Client
}

func (c *HTTPChainClient) httpClient() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 10 * time.Second}
}

func (c *HTTPChainClient) Status(ctx context.Context) (ChainStatus, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(c.NodeAPIURL, "/")+"/status", nil)
	if err != nil {
		return ChainStatus{}, err
	}
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return ChainStatus{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return ChainStatus{}, fmt.Errorf("node /status returned %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var st ChainStatus
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil {
		return ChainStatus{}, err
	}
	return st, nil
}

func (c *HTTPChainClient) AccountNonce(ctx context.Context, addr chain.Address) (uint64, error) {
	u := fmt.Sprintf("%s/account?address=%s", strings.TrimRight(c.NodeAPIURL, "/"), addr)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return 0, err
	}
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return 0, fmt.Errorf("node /account returned %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var acc struct {
		Nonce uint64 `json:"nonce"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&acc); err != nil {
		return 0, err
	}
	return acc.Nonce, nil
}

func (c *HTTPChainClient) AccountBalance(ctx context.Context, addr chain.Address) (uint64, error) {
	u := fmt.Sprintf("%s/account?address=%s", strings.TrimRight(c.NodeAPIURL, "/"), addr)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return 0, err
	}
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return 0, fmt.Errorf("node /account returned %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var acc struct {
		Balance uint64 `json:"balance"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&acc); err != nil {
		return 0, err
	}
	return acc.Balance, nil
}

func (c *HTTPChainClient) SubmitTx(ctx context.Context, tx chain.Tx) (string, error) {
	raw, err := json.Marshal(tx)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(c.NodeAPIURL, "/")+"/submitTx", bytes.NewReader(raw))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("submitTx HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var out struct {
		OK     bool   `json:"ok"`
		TxHash string `json:"tx_hash"`
		Code   uint32 `json:"code"`
		Log    string `json:"log"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return "", err
	}
	if !out.OK || out.Code != 0 || out.TxHash == "" {
		return "", fmt.Errorf("submitTx rejected (code=%d): %s", out.Code, out.Log)
	}
	return out.TxHash, nil
}

func (c *HTTPChainClient) FetchTx(ctx context.Context, txID string) (CommittedTx, error) {
	normalized := normalizeTxID(txID)
	if normalized == "" {
		return CommittedTx{}, errors.New("invalid tx_id")
	}
	u := fmt.Sprintf("%s/tx?hash=%s", strings.TrimRight(c.CometRPCURL, "/"), normalized)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return CommittedTx{}, err
	}
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return CommittedTx{}, err
	}
	defer resp.Body.Close()

	var rpcRes struct {
		Error *struct {
			Message string `json:"message"`
			Data    string `json:"data"`
		} `json:"error"`
		Result *struct {
			Height   string `json:"height"`
			Tx       string `json:"tx"`
			TxResult struct {
				Code uint32 `json:"code"`
				Log  string `json:"log"`
			} `json:"tx_result"`
		} `json:"result"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&rpcRes); err != nil {
		return CommittedTx{}, err
	}
	if rpcRes.Error != nil {
		return CommittedTx{}, fmt.Errorf("rpc /tx error: %s (%s)", rpcRes.Error.Message, rpcRes.Error.Data)
	}
	if rpcRes.Result == nil || rpcRes.Result.Tx == "" {
		return CommittedTx{}, errors.New("tx not found on-chain")
	}

	txBytes, err := base64.StdEncoding.DecodeString(rpcRes.Result.Tx)
	if err != nil {
		return CommittedTx{}, fmt.Errorf("decode tx bytes: %w", err)
	}
	var parsed chain.Tx
	if err := json.Unmarshal(txBytes, &parsed); err != nil {
		return CommittedTx{}, fmt.Errorf("unmarshal chain tx: %w", err)
	}
	h, err := strconv.ParseInt(rpcRes.Result.Height, 10, 64)
	if err != nil {
		return CommittedTx{}, fmt.Errorf("parse height %q: %w", rpcRes.Result.Height, err)
	}

	blockTime, err := c.fetchBlockTime(ctx, h)
	if err != nil {
		return CommittedTx{}, err
	}

	return CommittedTx{
		Tx:           parsed,
		ExecCode:     rpcRes.Result.TxResult.Code,
		Height:       h,
		BlockTimeUTC: blockTime,
	}, nil
}

func (c *HTTPChainClient) fetchBlockTime(ctx context.Context, height int64) (string, error) {
	u := fmt.Sprintf("%s/block?height=%d", strings.TrimRight(c.CometRPCURL, "/"), height)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return "", err
	}
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var blkRes struct {
		Result *struct {
			Block struct {
				Header struct {
					Time time.Time `json:"time"`
				} `json:"header"`
			} `json:"block"`
		} `json:"result"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&blkRes); err != nil {
		return "", err
	}
	if blkRes.Result == nil {
		return "", fmt.Errorf("block %d not found", height)
	}
	return blkRes.Result.Block.Header.Time.UTC().Format(time.RFC3339), nil
}

func normalizeTxID(txID string) string {
	s := strings.TrimSpace(strings.ToLower(txID))
	s = strings.TrimPrefix(s, "0x")
	if len(s) != 64 {
		return ""
	}
	if _, err := hex.DecodeString(s); err != nil {
		return ""
	}
	return "0x" + s
}

// Sealer signs and broadcasts official SYNTHOS Proof™ transactions.
type Sealer struct {
	mu           sync.Mutex
	priv         ed25519.PrivateKey
	pubHex       string
	addr         chain.Address
	client       ChainClient
	allowMainnet bool
	nonceLoaded  bool
	nextNonce    uint64
	pollInterval time.Duration
	commitWait   time.Duration
}

// NewSealer creates a Sealer for the given Ed25519 private key and chain client.
func NewSealer(priv ed25519.PrivateKey, client ChainClient) *Sealer {
	pub := priv.Public().(ed25519.PublicKey)
	return &Sealer{
		priv:         priv,
		pubHex:       "0x" + hex.EncodeToString(pub),
		addr:         chain.AddressFromPublicKey(pub),
		client:       client,
		pollInterval: 250 * time.Millisecond,
		commitWait:   30 * time.Second,
	}
}

// Address returns the sealer's public SYNTHOS address.
func (s *Sealer) Address() chain.Address {
	return s.addr
}

// BuildProofTx constructs and signs a 1-unit transfer to ProofSinkAddress with
// sorted synthos_proof metadata and Fee Model V3 fee = max(baseFee, 10).
func (s *Sealer) BuildProofTx(txChainID, nonce, baseFee uint64, hash string) (chain.Tx, error) {
	if !chain.IsValidSHA256Hex(hash) {
		return chain.Tx{}, errors.New("hash must be 64 lowercase hex characters")
	}
	fee := baseFee
	if fee < chain.MIN_FEE {
		fee = chain.MIN_FEE
	}
	tx := chain.Tx{
		ChainID:   txChainID,
		From:      s.addr,
		To:        chain.ProofSinkAddress,
		Amount:    1,
		Fee:       fee,
		Nonce:     nonce,
		PublicKey: s.pubHex,
		Metadata: []chain.KeyValuePair{
			{Key: "hash", Value: hash},
			{Key: "type", Value: "synthos_proof"},
			{Key: "v", Value: "1"},
		},
	}
	if err := tx.Sign(s.priv); err != nil {
		return chain.Tx{}, err
	}
	return tx, nil
}

// Seal submits a proof transaction for hash, waits for block inclusion, and
// confirms execution code == 0 before returning the ProofRecord.
func (s *Sealer) Seal(ctx context.Context, hash string) (ProofRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	st, err := s.client.Status(ctx)
	if err != nil {
		return ProofRecord{}, fmt.Errorf("chain status: %w", err)
	}
	if st.ChainID == "synthos-mainnet-1" && !s.allowMainnet {
		return ProofRecord{}, errors.New("refusing to seal on synthos-mainnet-1 without --allow-mainnet")
	}

	if !s.nonceLoaded {
		n, err := s.client.AccountNonce(ctx, s.addr)
		if err != nil {
			return ProofRecord{}, fmt.Errorf("fetch sealer nonce: %w", err)
		}
		s.nextNonce = n
		s.nonceLoaded = true
	}

	tx, err := s.BuildProofTx(st.TxChainID, s.nextNonce, st.BaseFee, hash)
	if err != nil {
		return ProofRecord{}, err
	}

	txID, err := s.client.SubmitTx(ctx, tx)
	if err != nil {
		// Resync nonce from chain on failure in case of drift.
		if n, nErr := s.client.AccountNonce(ctx, s.addr); nErr == nil {
			s.nextNonce = n
		} else {
			s.nonceLoaded = false
		}
		return ProofRecord{}, err
	}
	s.nextNonce++

	waitCtx, cancel := context.WithTimeout(ctx, s.commitWait)
	defer cancel()

	for {
		committed, err := s.client.FetchTx(waitCtx, txID)
		if err == nil && committed.Height > 0 {
			if committed.ExecCode != 0 {
				return ProofRecord{}, fmt.Errorf("proof tx %s failed on-chain with code %d", txID, committed.ExecCode)
			}
			return ProofRecord{
				Hash:         hash,
				TxID:         txID,
				Height:       committed.Height,
				BlockTimeUTC: committed.BlockTimeUTC,
				ChainID:      st.ChainID,
				Sealer:       string(s.addr),
			}, nil
		}
		select {
		case <-waitCtx.Done():
			return ProofRecord{}, fmt.Errorf("timed out waiting for tx %s inclusion: %w", txID, waitCtx.Err())
		case <-time.After(s.pollInterval):
		}
	}
}

// BuildMintTx constructs and signs a 1-unit transfer to MintSinkAddress with
// sorted synthos_mint metadata and Fee Model V3 fee = max(baseFee, 10).
func (s *Sealer) BuildMintTx(txChainID, nonce, baseFee uint64, meta chain.MintMetadata) (chain.Tx, error) {
	if err := chain.ValidateMintMetadata(meta); err != nil {
		return chain.Tx{}, err
	}
	fee := baseFee
	if fee < chain.MIN_FEE {
		fee = chain.MIN_FEE
	}
	tx := chain.Tx{
		ChainID:   txChainID,
		From:      s.addr,
		To:        chain.MintSinkAddress,
		Amount:    1,
		Fee:       fee,
		Nonce:     nonce,
		PublicKey: s.pubHex,
		Metadata:  chain.MintMetadataPairs(meta),
	}
	if err := tx.Sign(s.priv); err != nil {
		return chain.Tx{}, err
	}
	return tx, nil
}

// Mint submits a synthos_mint transaction, waits for block inclusion, and
// confirms execution code == 0 before returning the MintChainReceipt.
type MintChainReceipt struct {
	TxID         string `json:"tx_id"`
	Height       int64  `json:"height"`
	BlockTimeUTC string `json:"block_time_utc"`
	ChainID      string `json:"chain_id"`
	Sealer       string `json:"sealer"`
}

func (s *Sealer) Mint(ctx context.Context, meta chain.MintMetadata) (MintChainReceipt, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	st, err := s.client.Status(ctx)
	if err != nil {
		return MintChainReceipt{}, fmt.Errorf("chain status: %w", err)
	}
	if st.ChainID == "synthos-mainnet-1" && !s.allowMainnet {
		return MintChainReceipt{}, errors.New("refusing to mint on synthos-mainnet-1 without --allow-mainnet")
	}

	if !s.nonceLoaded {
		n, err := s.client.AccountNonce(ctx, s.addr)
		if err != nil {
			return MintChainReceipt{}, fmt.Errorf("fetch sealer nonce: %w", err)
		}
		s.nextNonce = n
		s.nonceLoaded = true
	}

	tx, err := s.BuildMintTx(st.TxChainID, s.nextNonce, st.BaseFee, meta)
	if err != nil {
		return MintChainReceipt{}, err
	}

	txID, err := s.client.SubmitTx(ctx, tx)
	if err != nil {
		if n, nErr := s.client.AccountNonce(ctx, s.addr); nErr == nil {
			s.nextNonce = n
		} else {
			s.nonceLoaded = false
		}
		return MintChainReceipt{}, err
	}
	s.nextNonce++

	waitCtx, cancel := context.WithTimeout(ctx, s.commitWait)
	defer cancel()

	for {
		committed, err := s.client.FetchTx(waitCtx, txID)
		if err == nil && committed.Height > 0 {
			if committed.ExecCode != 0 {
				return MintChainReceipt{}, fmt.Errorf("mint tx %s failed on-chain with code %d", txID, committed.ExecCode)
			}
			return MintChainReceipt{
				TxID:         txID,
				Height:       committed.Height,
				BlockTimeUTC: committed.BlockTimeUTC,
				ChainID:      st.ChainID,
				Sealer:       string(s.addr),
			}, nil
		}
		select {
		case <-waitCtx.Done():
			return MintChainReceipt{}, fmt.Errorf("timed out waiting for tx %s inclusion: %w", txID, waitCtx.Err())
		case <-time.After(s.pollInterval):
		}
	}
}
