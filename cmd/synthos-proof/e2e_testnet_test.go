package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"synthos-collective/internal/chain"
)

// TestIsolatedTestnetE2E runs the full end-to-end suite against an isolated
// local synthos-comet.exe testnet node (never touching mainnet or live validators).
// Run with: SYNTHOS_E2E=1 go test ./cmd/synthos-proof -run TestIsolatedTestnetE2E -v
func TestIsolatedTestnetE2E(t *testing.T) {
	if os.Getenv("SYNTHOS_E2E") != "1" {
		t.Skip("set SYNTHOS_E2E=1 to run isolated testnet E2E suite")
	}

	repoRoot := filepath.Clean(filepath.Join("..", ".."))
	cometExe := filepath.Join(repoRoot, "cometapp", "synthos-comet.exe")
	if _, err := os.Stat(cometExe); err != nil {
		t.Fatalf("synthos-comet.exe not found at %s: %v", cometExe, err)
	}

	workDir := t.TempDir()
	proofExe := filepath.Join(workDir, "synthos-proof.exe")
	buildCmd := exec.Command("go", "build", "-o", proofExe, ".")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("build synthos-proof.exe: %v\n%s", err, string(out))
	}

	nodeHome := filepath.Join(workDir, "node")
	secretsEnv := filepath.Join(workDir, "secrets.env")
	indexPath := filepath.Join(workDir, "proofs.json")
	appGenPath := filepath.Join(workDir, "app_genesis.json")

	// 1. Generate brand-new sealer keypair via synthos-proof keygen
	keygenOut, err := exec.Command(proofExe, "keygen", "--env-out", secretsEnv).CombinedOutput()
	if err != nil {
		t.Fatalf("keygen: %v (%s)", err, string(keygenOut))
	}
	sealerAddr, adminToken, sealerKeyHex, err := e2eParseSecrets(secretsEnv)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("SEALER_ADDRESS=%s ADMIN_TOKEN_LAST4=%s", sealerAddr, adminToken[len(adminToken)-4:])

	// 2. Generate isolated testnet validator key & operator/attacker keys
	valOut, err := exec.Command(cometExe, "validator-key", "--home", nodeHome).CombinedOutput()
	if err != nil {
		t.Fatalf("validator-key: %v (%s)", err, string(valOut))
	}
	valPubKey := strings.TrimSpace(string(valOut))

	opPub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	opAddr := chain.AddressFromPublicKey(opPub)

	attPub, attPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	attAddr := chain.AddressFromPublicKey(attPub)

	// 3. Write isolated testnet app_genesis.json (NOT mainnet!)
	const txChainID uint64 = 20261207
	appGen := map[string]any{
		"chain": map[string]any{
			"chain_id":    "synthos-testnet-proof-1",
			"tx_chain_id": txChainID,
			"alloc": map[string]uint64{
				string(sealerAddr): 1_000_000,
				string(opAddr):     1_000_000,
				string(attAddr):    1_000_000,
			},
		},
		"staking": map[string]any{
			"enabled_from_height":   1,
			"min_self_bond":         1_000,
			"unbonding_blocks":      20,
			"max_active_validators": 0,
			"consensus_from_height": 0,
			"epoch_blocks":          10,
			"slash_fraction_bps":    500,
			"reporter_reward_bps":   1_000,
		},
		"validators": []map[string]any{
			{
				"operator":          string(opAddr),
				"consensus_pub_key": valPubKey,
				"self_bond":         10_000,
				"moniker":           "proof-testnet-1",
			},
		},
	}
	genBytes, err := json.MarshalIndent(appGen, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(appGenPath, genBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	if initOut, err := exec.Command(cometExe, "init", "--home", nodeHome, "--genesis", appGenPath).CombinedOutput(); err != nil {
		t.Fatalf("comet init: %v (%s)", err, string(initOut))
	}

	// 4. Start isolated testnet node on dynamically allocated free ports
	p2pPort := e2eFreePort(t)
	rpcPort := e2eFreePort(t)
	apiPort := e2eFreePort(t)
	proofPort := e2eFreePort(t)

	nodeAPI := fmt.Sprintf("http://127.0.0.1:%d", apiPort)
	cometRPC := fmt.Sprintf("http://127.0.0.1:%d", rpcPort)
	nodeCmd := exec.Command(cometExe, "start",
		"--home", nodeHome,
		"--p2p", fmt.Sprintf("tcp://127.0.0.1:%d", p2pPort),
		"--rpc", fmt.Sprintf("tcp://127.0.0.1:%d", rpcPort),
		"--api", fmt.Sprintf("127.0.0.1:%d", apiPort),
		"--moniker", "proof-testnet-1",
		"--empty-block-interval", "1s",
		"--commit-wait", "200ms",
		"--log-level", "main:error,*:error",
	)
	var nodeBuf bytes.Buffer
	nodeCmd.Stdout = &nodeBuf
	nodeCmd.Stderr = &nodeBuf
	if err := nodeCmd.Start(); err != nil {
		t.Fatalf("start comet node: %v", err)
	}
	t.Cleanup(func() {
		if nodeCmd.Process != nil {
			_ = nodeCmd.Process.Kill()
			_, _ = nodeCmd.Process.Wait()
		}
	})

	if err := e2eWaitNodeReady(nodeAPI); err != nil {
		t.Fatalf("%v\nnode logs:\n%s", err, nodeBuf.String())
	}
	t.Log("ISOLATED TESTNET NODE READY (chain_id=synthos-testnet-proof-1)")

	// 5. Start synthos-proof service
	proofListen := fmt.Sprintf("127.0.0.1:%d", proofPort)
	proofBase := "http://" + proofListen
	startProof := func() *exec.Cmd {
		cmd := exec.Command(proofExe, "serve",
			"--listen", proofListen,
			"--node-api", nodeAPI,
			"--comet-rpc", cometRPC,
			"--index", indexPath,
		)
		cmd.Env = append(os.Environ(),
			"SYNTHOS_PROOF_SEALER_KEY="+sealerKeyHex,
			"SYNTHOS_PROOF_ADMIN_TOKEN="+adminToken,
		)
		var outBuf bytes.Buffer
		cmd.Stdout = &outBuf
		cmd.Stderr = &outBuf
		if err := cmd.Start(); err != nil {
			t.Fatalf("start proof service: %v", err)
		}
		if err := e2eWaitProofReady(proofBase); err != nil {
			_ = cmd.Process.Kill()
			_, _ = cmd.Process.Wait()
			t.Fatalf("proof service failed: %v\nlogs:\n%s", err, outBuf.String())
		}
		return cmd
	}

	proofCmd := startProof()
	stopProof := func() {
		if proofCmd != nil && proofCmd.Process != nil {
			_ = proofCmd.Process.Kill()
			_, _ = proofCmd.Process.Wait()
			proofCmd = nil
		}
	}
	t.Cleanup(stopProof)

	// 6. E2E Test: Seal 3 different files' fingerprints -> verify each = MATCH
	files := [][]byte{
		[]byte("SYNTHOS Proof Testnet Document #1 - Master Agreement v1.0"),
		[]byte("SYNTHOS Proof Testnet Document #2 - Architecture Spec"),
		[]byte("SYNTHOS Proof Testnet Document #3 - Audit Snapshot 2026-12-07"),
	}
	var sealed []ProofRecord
	for i, content := range files {
		sum := sha256.Sum256(content)
		h := hex.EncodeToString(sum[:])
		recBytes, err := e2ePostSeal(proofBase, adminToken, h)
		if err != nil {
			t.Fatalf("seal file #%d: %v", i+1, err)
		}
		var out ProofRecord
		if err := json.Unmarshal(recBytes, &out); err != nil {
			t.Fatal(err)
		}
		match, reason, err := e2eGetVerify(proofBase, out.TxID, h)
		if err != nil {
			t.Fatalf("verify file #%d: %v", i+1, err)
		}
		if !match {
			t.Fatalf("file #%d verify expected MATCH, got false (%s)", i+1, reason)
		}
		sealed = append(sealed, out)
		t.Logf("E2E_SEAL_%d: hash=%s tx_id=%s height=%d time=%s verify=MATCH",
			i+1, out.Hash, out.TxID, out.Height, out.BlockTimeUTC)
	}

	// 7. Tamper Test: change 1 byte of file #1 -> verify does NOT match
	tampered := append([]byte(nil), files[0]...)
	tampered[len(tampered)-1] ^= 0x01
	tSum := sha256.Sum256(tampered)
	tHash := hex.EncodeToString(tSum[:])
	tMatch, tReason, err := e2eGetVerify(proofBase, sealed[0].TxID, tHash)
	if err != nil {
		t.Fatalf("tamper verify: %v", err)
	}
	if tMatch {
		t.Fatal("tamper test failed: expected match=false")
	}
	t.Logf("TAMPER_TEST: tx_id=%s tampered_hash=%s match=%v reason=%s",
		sealed[0].TxID, tHash, tMatch, tReason)

	// 8. Forgery Test: proof-shaped tx from NON-sealer address -> verify = REJECTED
	forgedTx := chain.Tx{
		ChainID:   txChainID,
		From:      attAddr,
		To:        chain.ProofSinkAddress,
		Amount:    1,
		Fee:       10,
		Nonce:     0,
		PublicKey: "0x" + hex.EncodeToString(attPub),
		Metadata: []chain.KeyValuePair{
			{Key: "hash", Value: sealed[0].Hash},
			{Key: "type", Value: "synthos_proof"},
			{Key: "v", Value: "1"},
		},
	}
	if err := forgedTx.Sign(attPriv); err != nil {
		t.Fatal(err)
	}
	forgedRaw, _ := json.Marshal(forgedTx)
	subResp, err := http.Post(nodeAPI+"/submitTx", "application/json", bytes.NewReader(forgedRaw))
	if err != nil {
		t.Fatalf("submit forged tx: %v", err)
	}
	var subOut struct {
		OK     bool   `json:"ok"`
		TxHash string `json:"tx_hash"`
		Code   uint32 `json:"code"`
	}
	_ = json.NewDecoder(subResp.Body).Decode(&subOut)
	subResp.Body.Close()
	if !subOut.OK || subOut.Code != 0 {
		t.Fatalf("forged tx submit failed: %+v", subOut)
	}
	if err := e2eWaitTxCommitted(cometRPC, subOut.TxHash); err != nil {
		t.Fatal(err)
	}
	fMatch, fReason, err := e2eGetVerify(proofBase, subOut.TxHash, sealed[0].Hash)
	if err != nil {
		t.Fatalf("forgery verify: %v", err)
	}
	if fMatch {
		t.Fatal("forgery test failed: expected REJECTED (match=false)")
	}
	t.Logf("FORGERY_TEST: forged_tx_id=%s from=%s match=%v reason=%s",
		subOut.TxHash, attAddr, fMatch, fReason)

	// 9. Duplicate Test: seal file #1 again -> same tx_id, no second tx (nonce stays 3)
	dupRaw, err := e2ePostSeal(proofBase, adminToken, sealed[0].Hash)
	if err != nil {
		t.Fatalf("duplicate seal: %v", err)
	}
	var dupOut ProofRecord
	if err := json.Unmarshal(dupRaw, &dupOut); err != nil {
		t.Fatal(err)
	}
	if dupOut.TxID != sealed[0].TxID {
		t.Fatalf("duplicate seal returned different tx_id: %s vs %s", dupOut.TxID, sealed[0].TxID)
	}
	nonceAfterDup, err := e2eGetAccountNonce(nodeAPI, sealerAddr)
	if err != nil {
		t.Fatal(err)
	}
	if nonceAfterDup != 3 {
		t.Fatalf("expected sealer nonce=3 after 3 unique + 1 duplicate seal, got %d", nonceAfterDup)
	}
	t.Logf("DUPLICATE_TEST: hash=%s returned_tx_id=%s sealer_nonce=%d (no second tx)",
		sealed[0].Hash, dupOut.TxID, nonceAfterDup)

	// 10. Restart Test: stop and restart synthos-proof, then GET /api/proof/{hash}
	stopProof()
	proofCmd = startProof()
	pResp, err := http.Get(proofBase + "/api/proof/" + sealed[0].Hash)
	if err != nil {
		t.Fatalf("GET /api/proof after restart: %v", err)
	}
	defer pResp.Body.Close()
	if pResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/proof after restart status=%d", pResp.StatusCode)
	}
	var afterRestart ProofRecord
	_ = json.NewDecoder(pResp.Body).Decode(&afterRestart)
	if afterRestart.TxID != sealed[0].TxID || afterRestart.Height != sealed[0].Height {
		t.Fatalf("after restart mismatch: got %+v, want %+v", afterRestart, sealed[0])
	}
	t.Logf("RESTART_TEST: GET /api/proof/%s status=200 tx_id=%s height=%d",
		sealed[0].Hash, afterRestart.TxID, afterRestart.Height)

	// 11. Save Sample Certificate PDF to D:\Jim's Files\SYNTHOS Proof\
	pdfDir := `D:\Jim's Files\SYNTHOS Proof`
	if err := os.MkdirAll(pdfDir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", pdfDir, err)
	}
	pdfPath := filepath.Join(pdfDir, "SYNTHOS-Proof-Sample-Certificate.pdf")
	cResp, err := http.Get(proofBase + "/api/certificate/" + sealed[0].Hash)
	if err != nil {
		t.Fatalf("GET certificate: %v", err)
	}
	defer cResp.Body.Close()
	if cResp.StatusCode != http.StatusOK {
		t.Fatalf("certificate HTTP %d", cResp.StatusCode)
	}
	pdfBytes, err := io.ReadAll(cResp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(pdfBytes, []byte("%PDF-")) {
		t.Fatal("certificate is not valid PDF")
	}
	if err := os.WriteFile(pdfPath, pdfBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("CERTIFICATE_PDF_SAVED: path=%s bytes=%d", pdfPath, len(pdfBytes))
}

func e2eParseSecrets(path string) (addr chain.Address, token string, privHex string, err error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", "", "", err
	}
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "SYNTHOS_PROOF_SEALER_KEY=") {
			privHex = strings.TrimPrefix(line, "SYNTHOS_PROOF_SEALER_KEY=")
		}
		if strings.HasPrefix(line, "SYNTHOS_PROOF_ADMIN_TOKEN=") {
			token = strings.TrimPrefix(line, "SYNTHOS_PROOF_ADMIN_TOKEN=")
		}
	}
	privBytes, err := hex.DecodeString(privHex)
	if err != nil {
		return "", "", "", err
	}
	priv := ed25519.PrivateKey(privBytes)
	addr = chain.AddressFromPublicKey(priv.Public().(ed25519.PublicKey))
	return addr, token, privHex, nil
}

func e2eWaitNodeReady(nodeAPI string) error {
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := http.Get(nodeAPI + "/status")
		if err == nil {
			var st struct {
				Height int64 `json:"height"`
			}
			_ = json.NewDecoder(resp.Body).Decode(&st)
			resp.Body.Close()
			if st.Height >= 1 {
				return nil
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	return fmt.Errorf("timed out waiting for isolated testnet node")
}

func e2eWaitProofReady(base string) error {
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := http.Get(base + "/health")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
		}
		time.Sleep(150 * time.Millisecond)
	}
	return fmt.Errorf("timed out waiting for synthos-proof")
}

func e2ePostSeal(base, token, hash string) ([]byte, error) {
	req, _ := http.NewRequest(http.MethodPost, base+"/api/seal", strings.NewReader(`{"hash":"`+hash+`"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d: %s", resp.StatusCode, string(b))
	}
	return b, nil
}

func e2eGetVerify(base, txID, hash string) (bool, string, error) {
	resp, err := http.Get(fmt.Sprintf("%s/api/verify?tx_id=%s&hash=%s", base, txID, hash))
	if err != nil {
		return false, "", err
	}
	defer resp.Body.Close()
	var out struct {
		Match  bool   `json:"match"`
		Reason string `json:"reason"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return false, "", err
	}
	return out.Match, out.Reason, nil
}

func e2eWaitTxCommitted(cometRPC, txHash string) error {
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := http.Get(fmt.Sprintf("%s/tx?hash=%s", cometRPC, txHash))
		if err == nil {
			var res struct {
				Result *struct {
					Height string `json:"height"`
				} `json:"result"`
			}
			_ = json.NewDecoder(resp.Body).Decode(&res)
			resp.Body.Close()
			if res.Result != nil && res.Result.Height != "" {
				return nil
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	return fmt.Errorf("timed out waiting for tx %s", txHash)
}

func e2eGetAccountNonce(nodeAPI string, addr chain.Address) (uint64, error) {
	resp, err := http.Get(fmt.Sprintf("%s/account?address=%s", nodeAPI, addr))
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	var out struct {
		Nonce uint64 `json:"nonce"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return 0, err
	}
	return out.Nonce, nil
}

func e2eFreePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("allocate free port: %v", err)
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port
}
