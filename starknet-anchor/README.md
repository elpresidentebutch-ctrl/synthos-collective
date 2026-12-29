# SYNTHOS Collective™ — CometBFT / Cosmos-to-Starknet Anchor Starter

**License:** Apache-2.0  
**First Deployment Target:** SYNTHOS Collective™ (`synthos-mainnet-1`)  
**Author:** James Isham Williams Sr.™

A lightweight, open-source starter repository for anchoring **CometBFT / Cosmos-SDK** block headers and `app_hash` state commitments onto **Starknet** using Cairo 2 smart contracts and a zero-dependency Go relayer.

---

## Architecture

```text
┌────────────────────────────────────┐       ┌──────────────────────────────────┐
│  CometBFT / Cosmos L1 Chain        │       │  Go Relayer (relayer/main.go)    │
│  (e.g. synthos-mainnet-1)          │──────▶│  - Polls /status JSON-RPC        │
│  - height, block_hash, app_hash    │       │  - Splits 32-byte hashes -> u256 │
└────────────────────────────────────┘       │  - Formats Starknet calldata     │
                                             └────────────────┬─────────────────┘
                                                              │ starkli / JSON-RPC
                                                              ▼
                                             ┌──────────────────────────────────┐
                                             │  Starknet (Cairo 2 Contract)     │
                                             │  SynthosAnchor (src/lib.cairo)   │
                                             │  - Stores (height -> Anchor)     │
                                             │  - Enforces monotonic heights    │
                                             │  - Emits Anchored events         │
                                             └──────────────────────────────────┘
```

---

## Repository Contents

| Path | Description |
| :--- | :--- |
| `Scarb.toml` | Scarb package manifest targeting `starknet-contract` (Sierra + CASM) with `snforge_std`. |
| `src/lib.cairo` | Cairo 2 `SynthosAnchor` contract mirroring SYNTHOS Collective™'s Base anchor pattern (`anchor`, `latest`, `get_anchor`, `set_relayer`, `transfer_ownership`). |
| `tests/test_anchor.cairo` | Starknet Foundry (`snforge`) unit test suite covering happy-path anchoring, monotonic height checks, zero-hash rejection, and access control. |
| `relayer/` | Pure-Go (zero external dependencies) CometBFT `/status` reader, `u256` limb splitter, and Starknet JSON-RPC client with unit tests. |

---

## Quick Start

### 1. Build & Test the Cairo Contract (requires Scarb & Starknet Foundry)
```bash
scarb build
snforge test
```

### 2. Run the Go Relayer & Tests (requires Go 1.22+)
```bash
cd relayer
go test -v ./...
go run . -comet-rpc https://rpc.ishamwilliamsblockchains.com
```

---

## Current Status & Grant Scope

_Last updated: December 28, 2026 (Sepolia deployment)_

### Done
- ✅ **Contract builds:** `SynthosAnchor` compiles to Sierra + CASM with `scarb build` (Scarb 2.22.0, Cairo 2.22.0).
- ✅ **Contract tests pass: 5 / 5** with `snforge test` (Starknet Foundry 0.65.0). The suite covers:
  - anchoring a block (happy path)
  - rejecting a non-increasing height
  - rejecting a zero hash
  - rejecting calls from anyone but the relayer
  - letting only the owner change the relayer
- ✅ **Go relayer tests pass** with `go test ./...` (`/status` reader, `u256` limb splitter, calldata encoder).
- 📄 Full output, tool versions and source fingerprints: [`TEST_RESULTS.md`](TEST_RESULTS.md).
- ✅ **Deployed to Starknet Sepolia testnet:** [`0x0197db76…1858c1`](https://sepolia.voyager.online/contract/0x0197db76784d8b0be9321d31d0ea7aeebdab74cd68307ba9b5c33ecf3b1858c1). Details in [`SEPOLIA_DEPLOYMENT.md`](SEPOLIA_DEPLOYMENT.md).
- ✅ **Contract source verified on Voyager:** the deployed class matches `src/lib.cairo` in this repo.
- ✅ **First real SYNTHOS blocks anchored:** `synthos-mainnet-1` heights 679,610, 679,612 and 679,617 were stored on the Sepolia contract manually with `sncast`.
- ✅ **Automated hourly anchoring is live:** the relayer reads the SYNTHOS `/status` format, and an hourly job on the SYNTHOS server ([`deploy/starknet-anchor/`](../deploy/starknet-anchor/)) anchors each new block with `sncast`. Running since Dec 29, 2026 (first server anchor: height 679,884).

### Next milestones (not yet done)
1. **Independent verification guide:** document step by step how anyone can check a SYNTHOS block against its Starknet anchor.
2. **Starknet mainnet:** deploy `SynthosAnchor` to mainnet and point the hourly job at it.

SYNTHOS already anchors hourly block fingerprints to Base mainnet (see the main [README](../README.md)); this contract brings the same pattern to Starknet.
