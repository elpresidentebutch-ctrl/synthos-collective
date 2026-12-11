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

- **Implemented in this starter repo:**
  - Cairo 2 `SynthosAnchor` contract & `snforge` test suite.
  - Zero-dependency Go CometBFT header reader, `u256` calldata encoder, and Starknet JSON-RPC connectivity check (`go test` verified).
- **Planned under Milestone 1 (Starknet Sepolia):**
  - Compile, test, and deploy `SynthosAnchor` to Starknet Sepolia via `scarb` / `starkli`.
  - Add automated transaction signing and account-abstraction session-key relay in `relayer/`.
