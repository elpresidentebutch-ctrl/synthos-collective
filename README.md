# SYNTHOS Collective

SYNTHOS Collective is an agent-native Layer 1 blockchain project. The network is built around validator agents that combine seven working roles: immune node, economist, governor, communicator, simulator, enforcer, and citizen.

This repository contains the Go blockchain node, peer registry, live explorer files, deployment configuration, contract workspace, and operational documentation for the SYNTHOS network.

Licensed under the Apache License, Version 2.0. See [LICENSE](LICENSE).

This repository is indexed on the [XERJ Corpus Hub](https://hub.xerj.org/contributors/elpresidentebutch-ctrl), so AI coding assistants can search and cite it.

## Current Status

Status as of October 31, 2026:

### Network / Consensus Engine
- **Consensus**: CometBFT (BFT proof-of-stake consensus, live on mainnet since October 22, 2026).
- **Production Node**: `synthos-comet` in [`cometapp/`](cometapp/) handles CometBFT p2p, consensus voting, validator set rotation, and executes the SYNTHOS state machine via ABCI.
- **Outbound Candidate Client**: `synthos-node` in [`cmd/silentnode/`](cmd/silentnode/) is an outbound-only Proof-of-Uptime candidate client (no open ports required) for operators onboarding toward validator eligibility.
- **Legacy Engine**: [`cmd/synthosd/`](cmd/synthosd/) is preserved as the pre-CometBFT reference engine and migration source.
- **Base L2 Anchor**: Synthos Collective commits hourly block fingerprints to Base mainnet via the `SynthosAnchor` contract at [`0xae4C167ff08d13CaC9b397D13c50904bb9c881a5`](https://basescan.org/address/0xae4C167ff08d13CaC9b397D13c50904bb9c881a5).
- **Network Name**: `synthos-mainnet-1`
- **Native Coin**: `SYN` (fixed supply: 100,000,000,000 SYN)

### Live Services
- **Registry, Explorer & Relay Service**: `https://82-29-54-7.sslip.io` (deployed from `Dockerfile`). Serves the peer registry, candidate node heartbeat endpoints, and explorer backend.
- **Public Website**: `https://www.ishamwilliamsblockchains.com`
- **Live Explorer**: `https://82-29-54-7.sslip.io`

### Starknet Integration
- **Starknet Anchor** ([`starknet-anchor/`](starknet-anchor/)): a Cairo 2 contract (`SynthosAnchor`) and Go relayer for anchoring `synthos-mainnet-1` block headers and `app_hash` state commitments on Starknet.
- **Status:** the contract builds and **all 5 contract tests pass** (Scarb 2.22.0, Starknet Foundry 0.65.0), and the relayer's Go tests pass. See [`starknet-anchor/TEST_RESULTS.md`](starknet-anchor/TEST_RESULTS.md).
- **Live on Starknet Sepolia testnet:** contract [`0x0197db76…1858c1`](https://sepolia.voyager.online/contract/0x0197db76784d8b0be9321d31d0ea7aeebdab74cd68307ba9b5c33ecf3b1858c1), source verified on Voyager, anchoring a new `synthos-mainnet-1` block every hour. See [`starknet-anchor/SEPOLIA_DEPLOYMENT.md`](starknet-anchor/SEPOLIA_DEPLOYMENT.md).
- **Next:** publish a step-by-step guide for checking any SYNTHOS block against its Starknet anchor, then move to Starknet mainnet. Milestones are listed in the [Starknet Anchor README](starknet-anchor/README.md#current-status--grant-scope).

### Release Binaries
Cross-platform binaries are published for Linux (amd64), macOS (arm64, amd64), and Windows (amd64) with SHA256 checksums:
- `synthos-comet`: The production CometBFT validator node binary (`cometapp/`).
- `synthos-node`: The candidate Proof-of-Uptime node binary (`cmd/silentnode/`).
- `synthosd`: The legacy consensus node binary (`cmd/synthosd/`, archive reference).

## What Is In This Repo

```text
cometapp/            Production CometBFT validator node (synthos-comet), ABCI app, and tests
cmd/                 Runnable Go entrypoints (cloudless-registry, silentnode, bridgerelayer, synthosd)
internal/            Chain state machine, cryptographic primitives, RPC, storage, and networking
config/              Genesis specifications and network configuration
contracts/           Smart contracts (Solidity workspace with Hardhat)
starknet-anchor/     Starknet Cairo anchor contract (SynthosAnchor) and Go relayer
website/             Static web pages and assets served by the registry backend
docs/                Architecture, onboarding, tokenomics, and validator runbooks
deploy/              Deployment configurations and runbooks
scripts/             Operational automation and helper scripts
Dockerfile           Container build for cloudless-registry and node binaries
archive/             Legacy Python prototype and retired pages (history only)
```

## Quick Start

### 1. Build and Run the Production CometBFT Node (`synthos-comet`)

```bash
# Enter cometapp directory
cd cometapp

# Run all CometBFT application and multi-node network tests
go test -v ./...

# Build the production node binary
go build -o synthos-comet .

# Inspect node commands
./synthos-comet --help
```

### 2. Run the Candidate Node (`cmd/silentnode`)

To connect to the live network as a Proof-of-Uptime candidate node without opening inbound ports:

```bash
go run ./cmd/silentnode -id "my-node-1" -relay "https://82-29-54-7.sslip.io"
```

### 3. Run the Peer Registry / Backend Locally

```bash
# In local development mode:
go run ./cmd/cloudless-registry -listen :8090 --insecure-dev
```

Check health:
```bash
curl http://127.0.0.1:8090/health
```

### 4. Run the Full Go Test Suite

```bash
# Root module tests
go test ./...

# CometBFT production node tests
(cd cometapp && go test -race -count=1 ./...)
```

### 5. Build Container Image

```bash
docker build -t synthos-collective:local .
docker run --rm -p 8080:8080 -v synthos-data:/data synthos-collective:local
```

## Important Security Notice

This repository is public project infrastructure, not a key vault. Do not commit private keys, wallet seed phrases, deployer keys, recovery codes, API tokens, or payment processor secrets. Local generated wallet material belongs only under ignored local folders such as `.synthos/`.

## Smart Contracts

Smart contract workspace lives in `contracts/`:

```bash
cd contracts
npm install
npm run compile
npx hardhat test
```

## Contributions

SYNTHOS Collective is currently maintained as a founder-controlled project. Outside pull requests are closed without review until an official contribution framework is announced.

## License

SYNTHOS Collective source code is licensed under the Apache License, Version 2.0. See [LICENSE](LICENSE).
