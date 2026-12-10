package legacyapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cometbft/cometbft/rpc/client/local"

	"synthos-collective/cometapp/app"
	"synthos-collective/cometapp/devnode"
	"synthos-collective/internal/chain"
)

func TestSynthosProof_TestnetPrototype(t *testing.T) {
	dir, err := os.MkdirTemp("", "synthos-proof-testnet-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	home := filepath.Join(dir, "node")
	key, err := devnode.ValidatorKey(home)
	if err != nil {
		t.Fatal(err)
	}

	sealer := newWallet(t)
	operator := newWallet(t)
	proofAddr := chain.Address("0x50524f4f46000000000000000000000000000000")

	g := app.Genesis{
		Chain: chain.Genesis{
			ChainID:   "synthos-testnet-proof-proto",
			TxChainID: testTxChainID,
			Alloc: map[chain.Address]uint64{
				sealer.addr:   1_000_000,
				operator.addr: 1_000_000,
			},
		},
		Staking: chain.ValidatorStakingParams{
			EnabledFromHeight: 1,
			MinSelfBond:       1_000,
			UnbondingBlocks:   20,
			EpochBlocks:       3,
			SlashFractionBps:  500,
			ReporterRewardBps: 1_000,
		},
		Validators: []app.GenesisValidator{
			{Operator: operator.addr, ConsensusPubKey: key, SelfBond: 10_000, Moniker: "testnet-1"},
		},
	}
	if err := devnode.WriteGenesis(home, g, time.Now()); err != nil {
		t.Fatal(err)
	}

	n, a, err := devnode.Start(home, devnode.Options{
		P2PAddr:       "tcp://127.0.0.1:0",
		BlockInterval: 150 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = n.Stop(); n.Wait() })

	comet := local.New(n)
	srv := httptest.NewServer((&Server{App: a, Comet: comet, RequestsPerSecond: -1}).Handler())
	t.Cleanup(srv.Close)

	// Hash sample document bytes (mirrors browser-side SHA-256)
	sampleDoc := []byte("SYNTHOS Proof™ Phase A Testnet Prototype Document")
	sum := sha256.Sum256(sampleDoc)
	docHash := hex.EncodeToString(sum[:])

	// Build 1 SYN-unit transfer to PROOF address with synthos_proof metadata
	tx := sealer.tx(t, proofAddr, 0, 1, 10, map[string]string{
		"type": "synthos_proof",
		"hash": docHash,
		"v":    "1",
	})
	rawTx, err := json.Marshal(tx)
	if err != nil {
		t.Fatal(err)
	}

	resp, err := http.Post(srv.URL+"/submitTx", "application/json", bytes.NewReader(rawTx))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("submitTx status = %d", resp.StatusCode)
	}

	var submitOut struct {
		OK     bool   `json:"ok"`
		TxHash string `json:"tx_hash"`
		Code   uint32 `json:"code"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&submitOut); err != nil {
		t.Fatal(err)
	}
	if !submitOut.OK || submitOut.Code != 0 || submitOut.TxHash == "" {
		t.Fatalf("unexpected submitTx response: %+v", submitOut)
	}

	// Fetch back by CometBFT tx_id once committed
	txHashBytes, err := hex.DecodeString(strings.TrimPrefix(submitOut.TxHash, "0x"))
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var foundTx chain.Tx
	var blockHeight int64
	var blockTime time.Time
	for {
		txRes, err := comet.Tx(ctx, txHashBytes, false)
		if err == nil && txRes.Height > 0 {
			if txRes.TxResult.Code != 0 {
				t.Fatalf("committed tx failed with code %d: %s", txRes.TxResult.Code, txRes.TxResult.Log)
			}
			if err := json.Unmarshal(txRes.Tx, &foundTx); err != nil {
				t.Fatalf("unmarshal committed tx: %v", err)
			}
			blockHeight = txRes.Height
			blk, err := comet.Block(ctx, &blockHeight)
			if err != nil {
				t.Fatalf("fetch block %d: %v", blockHeight, err)
			}
			blockTime = blk.Block.Time
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("timed out waiting for tx %s to commit", submitOut.TxHash)
		case <-time.After(100 * time.Millisecond):
		}
	}

	metaJSON, _ := json.Marshal(foundTx.Metadata)
	t.Logf("TESTNET PROOF RECEIPT: tx_id=%s synthos_tx_id=%s block_height=%d block_time=%s hash=%s to=%s amount=%d fee=%d metadata=%s",
		submitOut.TxHash, foundTx.ID, blockHeight, blockTime.UTC().Format(time.RFC3339), docHash, foundTx.To, foundTx.Amount, foundTx.Fee, string(metaJSON))

	// Verify metadata round-trip
	gotMeta := make(map[string]string)
	for _, kv := range foundTx.Metadata {
		gotMeta[kv.Key] = kv.Value
	}
	if gotMeta["type"] != "synthos_proof" || gotMeta["hash"] != docHash || gotMeta["v"] != "1" {
		t.Fatalf("metadata mismatch: %+v", gotMeta)
	}
}

func TestSynthosProof_ExternalTestnetNode(t *testing.T) {
	exePath := filepath.Join("..", "synthos-comet.exe")
	if _, err := os.Stat(exePath); err != nil {
		t.Skipf("synthos-comet.exe not found at %s: %v", exePath, err)
	}

	dir, err := os.MkdirTemp("", "synthos-ext-testnet-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	home := filepath.Join(dir, "node")
	key, err := devnode.ValidatorKey(home)
	if err != nil {
		t.Fatal(err)
	}

	sealer := newWallet(t)
	attacker := newWallet(t)
	operator := newWallet(t)
	proofAddr := chain.Address("0x50524f4f46000000000000000000000000000000")

	g := app.Genesis{
		Chain: chain.Genesis{
			ChainID:   "synthos-testnet-proof-ext",
			TxChainID: testTxChainID,
			Alloc: map[chain.Address]uint64{
				sealer.addr:   1_000_000,
				attacker.addr: 1_000_000,
				operator.addr: 1_000_000,
			},
		},
		Staking: chain.ValidatorStakingParams{
			EnabledFromHeight: 1,
			MinSelfBond:       1_000,
			UnbondingBlocks:   20,
			EpochBlocks:       3,
			SlashFractionBps:  500,
			ReporterRewardBps: 1_000,
		},
		Validators: []app.GenesisValidator{
			{Operator: operator.addr, ConsensusPubKey: key, SelfBond: 10_000, Moniker: "ext-testnet-1"},
		},
	}
	if err := devnode.WriteGenesis(home, g, time.Now()); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command(exePath,
		"start",
		"--home", home,
		"--p2p", "tcp://127.0.0.1:36656",
		"--rpc", "tcp://127.0.0.1:36657",
		"--api", "127.0.0.1:18080",
		"--moniker", "ext-testnet-1",
	)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start external synthos-comet.exe: %v", err)
	}
	t.Cleanup(func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
			_, _ = cmd.Process.Wait()
		}
	})

	apiURL := "http://127.0.0.1:18080"
	rpcURL := "http://127.0.0.1:36657"

	// Wait for external node to produce at least block 1
	deadline := time.Now().Add(15 * time.Second)
	for {
		resp, err := http.Get(apiURL + "/status")
		if err == nil {
			var st struct {
				Height int64 `json:"height"`
			}
			_ = json.NewDecoder(resp.Body).Decode(&st)
			resp.Body.Close()
			if st.Height >= 1 {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for external testnet node to produce block 1")
		}
		time.Sleep(200 * time.Millisecond)
	}

	submitAndFetch := func(tx chain.Tx) (txID string, height string, execCode uint32, committed chain.Tx) {
		rawTx, err := json.Marshal(tx)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := http.Post(apiURL+"/submitTx", "application/json", bytes.NewReader(rawTx))
		if err != nil {
			t.Fatalf("submitTx: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("submitTx status = %d", resp.StatusCode)
		}
		var sub struct {
			OK     bool   `json:"ok"`
			TxHash string `json:"tx_hash"`
			Code   uint32 `json:"code"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&sub); err != nil {
			t.Fatal(err)
		}
		if !sub.OK || sub.Code != 0 {
			t.Fatalf("submitTx failed: %+v", sub)
		}

		pollEnd := time.Now().Add(25 * time.Second)
		for {
			r, err := http.Get(fmt.Sprintf("%s/tx?hash=%s", rpcURL, sub.TxHash))
			if err == nil {
				var rpcRes struct {
					Result *struct {
						Height   string `json:"height"`
						Tx       string `json:"tx"`
						TxResult struct {
							Code uint32 `json:"code"`
						} `json:"tx_result"`
					} `json:"result"`
				}
				_ = json.NewDecoder(r.Body).Decode(&rpcRes)
				r.Body.Close()
				if rpcRes.Result != nil && rpcRes.Result.Tx != "" {
					txBytes, err := base64.StdEncoding.DecodeString(rpcRes.Result.Tx)
					if err != nil {
						t.Fatal(err)
					}
					if err := json.Unmarshal(txBytes, &committed); err != nil {
						t.Fatal(err)
					}
					return sub.TxHash, rpcRes.Result.Height, rpcRes.Result.TxResult.Code, committed
				}
			}
			if time.Now().After(pollEnd) {
				t.Fatalf("timed out waiting for tx %s on external RPC", sub.TxHash)
			}
			time.Sleep(200 * time.Millisecond)
		}
	}

	// Send & verify 3 official proofs
	docs := []string{
		"SYNTHOS Proof™ Testnet Doc #1",
		"SYNTHOS Proof™ Testnet Doc #2",
		"SYNTHOS Proof™ Testnet Doc #3",
	}
	for i, doc := range docs {
		sum := sha256.Sum256([]byte(doc))
		docHash := hex.EncodeToString(sum[:])
		tx := sealer.tx(t, proofAddr, uint64(i), 1, 10, map[string]string{
			"type": "synthos_proof",
			"hash": docHash,
			"v":    "1",
		})
		txID, h, code, committed := submitAndFetch(tx)
		if err := VerifyOfficialProofTx(committed, code, sealer.addr, proofAddr, docHash); err != nil {
			t.Fatalf("official proof #%d failed verification: %v", i+1, err)
		}
		t.Logf("OFFICIAL PROOF #%d VERIFIED: tx_id=%s height=%s hash=%s from=%s", i+1, txID, h, docHash, committed.From)
	}

	// Send 1 forged proof from attacker to the same PROOF address; must FAIL official verification
	forgedSum := sha256.Sum256([]byte("Forged Document"))
	forgedHash := hex.EncodeToString(forgedSum[:])
	forgedTx := attacker.tx(t, proofAddr, 0, 1, 10, map[string]string{
		"type": "synthos_proof",
		"hash": forgedHash,
		"v":    "1",
	})
	forgedID, forgedH, forgedCode, committedForged := submitAndFetch(forgedTx)
	if err := VerifyOfficialProofTx(committedForged, forgedCode, sealer.addr, proofAddr, forgedHash); err == nil {
		t.Fatalf("forged proof %s unexpectedly passed official verification", forgedID)
	} else {
		t.Logf("FORGED PROOF REJECTED AS EXPECTED: tx_id=%s height=%s from=%s err=%v", forgedID, forgedH, committedForged.From, err)
	}
}
