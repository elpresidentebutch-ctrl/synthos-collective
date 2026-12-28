package main

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"
)

// CometStatusResponse models the subset of CometBFT /status JSON we need.
type CometStatusResponse struct {
	Result struct {
		NodeInfo struct {
			Network string `json:"network"`
		} `json:"node_info"`
		SyncInfo struct {
			LatestBlockHash   string `json:"latest_block_hash"`
			LatestAppHash     string `json:"latest_app_hash"`
			LatestBlockHeight string `json:"latest_block_height"`
			LatestBlockTime   string `json:"latest_block_time"`
		} `json:"sync_info"`
	} `json:"result"`
}

// BlockAnchor holds a parsed CometBFT block header ready for Starknet anchoring.
type BlockAnchor struct {
	ChainID   string
	Height    uint64
	BlockHash [32]byte
	AppHash   [32]byte
	BlockTime uint64
}

// U256Limbs represents a 256-bit unsigned integer split into Starknet u256 (low, high) 128-bit felts.
type U256Limbs struct {
	Low  string
	High string
}

// SplitU256 converts a 32-byte big-endian hash into Starknet u256 (low 128 bits, high 128 bits) hex felts.
func SplitU256(b [32]byte) U256Limbs {
	high := new(big.Int).SetBytes(b[:16])
	low := new(big.Int).SetBytes(b[16:])
	return U256Limbs{
		Low:  "0x" + low.Text(16),
		High: "0x" + high.Text(16),
	}
}

// ParseHex32 decodes a 64-character hex string (with optional 0x prefix) into a 32-byte array.
func ParseHex32(s string) ([32]byte, error) {
	var out [32]byte
	clean := strings.TrimPrefix(strings.TrimSpace(s), "0x")
	clean = strings.TrimPrefix(clean, "0X")
	raw, err := hex.DecodeString(clean)
	if err != nil {
		return out, fmt.Errorf("invalid hex: %w", err)
	}
	if len(raw) != 32 {
		return out, fmt.Errorf("expected 32 bytes, got %d", len(raw))
	}
	copy(out[:], raw)
	return out, nil
}

// BuildCalldata formats SynthosAnchor::anchor(height, block_hash, app_hash, block_time) calldata.
func BuildCalldata(a BlockAnchor) []string {
	bh := SplitU256(a.BlockHash)
	ah := SplitU256(a.AppHash)
	return []string{
		fmt.Sprintf("0x%x", a.Height),
		bh.Low,
		bh.High,
		ah.Low,
		ah.High,
		fmt.Sprintf("0x%x", a.BlockTime),
	}
}

// FetchCometStatus queries a CometBFT /status endpoint and extracts the latest committed header.
func FetchCometStatus(client *http.Client, cometRPC string) (BlockAnchor, error) {
	var anchor BlockAnchor
	url := strings.TrimRight(cometRPC, "/") + "/status"
	resp, err := client.Get(url)
	if err != nil {
		return anchor, fmt.Errorf("requesting %s: %w", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return anchor, fmt.Errorf("unexpected HTTP status %d from %s", resp.StatusCode, url)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return anchor, fmt.Errorf("reading response: %w", err)
	}
	return ParseStatus(body)
}

// SynthosStatus models the native SYNTHOS node /status JSON (as served by
// https://rpc.ishamwilliamsblockchains.com/status), where the block hash is
// reported as "tip" and the state commitment as "state_root".
type SynthosStatus struct {
	ChainID         string          `json:"chain_id"`
	Height          json.RawMessage `json:"height"`
	Tip             string          `json:"tip"`
	StateRoot       string          `json:"state_root"`
	LatestBlockTime string          `json:"latest_block_time"`
}

// ParseSynthosStatus parses the native SYNTHOS /status JSON into a BlockAnchor.
func ParseSynthosStatus(raw []byte) (BlockAnchor, error) {
	var anchor BlockAnchor
	var s SynthosStatus
	if err := json.Unmarshal(raw, &s); err != nil {
		return anchor, fmt.Errorf("unmarshaling SYNTHOS status JSON: %w", err)
	}
	hs := strings.Trim(strings.TrimSpace(string(s.Height)), `"`)
	h, err := strconv.ParseUint(hs, 10, 64)
	if err != nil || h == 0 {
		return anchor, fmt.Errorf("invalid height %q", hs)
	}
	t, err := time.Parse(time.RFC3339Nano, s.LatestBlockTime)
	if err != nil {
		return anchor, fmt.Errorf("invalid latest_block_time %q: %w", s.LatestBlockTime, err)
	}
	bh, err := ParseHex32(s.Tip)
	if err != nil {
		return anchor, fmt.Errorf("invalid tip: %w", err)
	}
	ah, err := ParseHex32(s.StateRoot)
	if err != nil {
		return anchor, fmt.Errorf("invalid state_root: %w", err)
	}
	anchor.ChainID = s.ChainID
	anchor.Height = h
	anchor.BlockHash = bh
	anchor.AppHash = ah
	anchor.BlockTime = uint64(t.Unix())
	return anchor, nil
}

// ParseStatus accepts either a CometBFT /status response (with
// result.sync_info) or a native SYNTHOS /status response (with tip/state_root).
func ParseStatus(raw []byte) (BlockAnchor, error) {
	var probe struct {
		Result *json.RawMessage `json:"result"`
		Tip    string           `json:"tip"`
	}
	if err := json.Unmarshal(raw, &probe); err != nil {
		return BlockAnchor{}, fmt.Errorf("unmarshaling status JSON: %w", err)
	}
	if probe.Result == nil && probe.Tip != "" {
		return ParseSynthosStatus(raw)
	}
	return ParseCometStatus(raw)
}

// SncastArgs formats the anchor as sncast --arguments for
// SynthosAnchor::anchor(height, block_hash, app_hash, block_time).
func SncastArgs(a BlockAnchor) string {
	return fmt.Sprintf("%d, 0x%x_u256, 0x%x_u256, %d", a.Height, a.BlockHash, a.AppHash, a.BlockTime)
}

// ParseCometStatus parses raw CometBFT /status JSON into a BlockAnchor.
func ParseCometStatus(raw []byte) (BlockAnchor, error) {
	var anchor BlockAnchor
	var parsed CometStatusResponse
	if err := json.Unmarshal(raw, &parsed); err != nil {
		return anchor, fmt.Errorf("unmarshaling status JSON: %w", err)
	}
	h, err := strconv.ParseUint(parsed.Result.SyncInfo.LatestBlockHeight, 10, 64)
	if err != nil {
		return anchor, fmt.Errorf("invalid block height %q: %w", parsed.Result.SyncInfo.LatestBlockHeight, err)
	}
	t, err := time.Parse(time.RFC3339Nano, parsed.Result.SyncInfo.LatestBlockTime)
	if err != nil {
		return anchor, fmt.Errorf("invalid block time %q: %w", parsed.Result.SyncInfo.LatestBlockTime, err)
	}
	bh, err := ParseHex32(parsed.Result.SyncInfo.LatestBlockHash)
	if err != nil {
		return anchor, fmt.Errorf("invalid latest_block_hash: %w", err)
	}
	ah, err := ParseHex32(parsed.Result.SyncInfo.LatestAppHash)
	if err != nil {
		return anchor, fmt.Errorf("invalid latest_app_hash: %w", err)
	}
	anchor.ChainID = parsed.Result.NodeInfo.Network
	anchor.Height = h
	anchor.BlockHash = bh
	anchor.AppHash = ah
	anchor.BlockTime = uint64(t.Unix())
	return anchor, nil
}

// FetchStarknetChainID queries starknet_chainId from a Starknet JSON-RPC node.
func FetchStarknetChainID(client *http.Client, starknetRPC string) (string, error) {
	payload := `{"jsonrpc":"2.0","method":"starknet_chainId","params":[],"id":1}`
	resp, err := client.Post(starknetRPC, "application/json", bytes.NewBufferString(payload))
	if err != nil {
		return "", fmt.Errorf("posting starknet_chainId: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("unexpected HTTP status %d from Starknet RPC", resp.StatusCode)
	}
	var rpcResp struct {
		Result string `json:"result"`
		Error  *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<16)).Decode(&rpcResp); err != nil {
		return "", fmt.Errorf("decoding Starknet RPC response: %w", err)
	}
	if rpcResp.Error != nil {
		return "", fmt.Errorf("starknet RPC error %d: %s", rpcResp.Error.Code, rpcResp.Error.Message)
	}
	return rpcResp.Result, nil
}

func main() {
	cometRPC := flag.String("comet-rpc", "https://rpc.ishamwilliamsblockchains.com", "SYNTHOS node or CometBFT RPC base URL (its /status endpoint is read)")
	starknetRPC := flag.String("starknet-rpc", "", "Optional Starknet Sepolia/Mainnet JSON-RPC URL to verify connectivity")
	contractAddr := flag.String("contract", "<STARKNET_ANCHOR_ADDRESS>", "Deployed SynthosAnchor contract address on Starknet")
	emit := flag.String("emit", "text", "Output format: text (human readable) or sncast (one line: height<TAB>sncast --arguments)")
	expectChain := flag.String("expect-chain", "", "If set, refuse to anchor unless the source chain_id matches this value")
	flag.Parse()

	client := &http.Client{Timeout: 10 * time.Second}

	anchor, err := FetchCometStatus(client, *cometRPC)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error reading chain status: %v\n", err)
		os.Exit(1)
	}
	if *expectChain != "" && anchor.ChainID != *expectChain {
		fmt.Fprintf(os.Stderr, "Refusing to anchor: source chain_id %q does not match expected %q\n", anchor.ChainID, *expectChain)
		os.Exit(2)
	}

	if *emit == "sncast" {
		fmt.Printf("%d\t%s\n", anchor.Height, SncastArgs(anchor))
		return
	}

	if *starknetRPC != "" {
		snChain, err := FetchStarknetChainID(client, *starknetRPC)
		if err != nil {
			fmt.Fprintf(os.Stderr, "Error querying Starknet RPC: %v\n", err)
			os.Exit(1)
		}
		fmt.Printf("Starknet RPC connected (chain_id=%s)\n", snChain)
	}

	calldata := BuildCalldata(anchor)
	fmt.Printf("Source Chain:   %s\n", anchor.ChainID)
	fmt.Printf("Height:         %d\n", anchor.Height)
	fmt.Printf("Block Hash:     0x%x\n", anchor.BlockHash)
	fmt.Printf("App Hash:       0x%x\n", anchor.AppHash)
	fmt.Printf("Block Time:     %d\n\n", anchor.BlockTime)
	fmt.Printf("Raw calldata for %s anchor():\n%s\n\n", *contractAddr, strings.Join(calldata, " "))
	fmt.Printf("sncast invoke --contract-address %s --function anchor --arguments '%s'\n", *contractAddr, SncastArgs(anchor))
}
