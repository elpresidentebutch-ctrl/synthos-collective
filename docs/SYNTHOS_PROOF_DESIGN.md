# SYNTHOS Proof™ — Architecture & Flow Design (Phase A)

> **Status:** Design Document Only (No Mainnet Deployment)  
> **Author / Owner:** James Isham Williams Sr.™ — SYNTHOS Collective™

## 1. Overview

**SYNTHOS Proof™** provides tamper-evident, on-chain timestamping for arbitrary digital files without ever uploading the file contents to a server or storing them on-chain. A user hashes their file locally in the browser (SHA-256), submits only the 64-character hex digest to the **SYNTHOS Proof™** sealing service, and receives a verifiable receipt anchored to a **SYNTHOS Collective™** CometBFT block.

---

## 2. On-Chain Transaction Format

Because `Tx.validateBasic()` requires `Amount > 0` and `Fee > 0`, and unknown `Tx.Metadata` `"type"` values are ignored by state execution while still being stored in committed blocks:

- **From:** Sealing service's dedicated Ed25519 address (funded for gas/fees + 1 SYN-unit per proof).
- **To:** Dedicated `PROOF` burn/sink address (e.g., a deterministic zero-key or dedicated non-spending address such as `0x50524f4f46000000000000000000000000000000`, so `From != To` and the 1 SYN-unit is cleanly accounted for without relying on self-transfers).
- **Amount:** `1` SYN-unit (minimum allowed by `validateBasic()`).
- **Fee:** `>= RequiredFeeV3(tx, baseFee)`. Under Fee Model V3 (`height >= 380000`), because `metadata["type"] == "synthos_proof"` is not `""` or `"transfer"`, `RequiredFeeV3` returns `max(baseFee, FeeModelV3MinBaseFee)` (floor `10` SYN), with optional tip if blocks are congested.
- **AssetID:** `""` (native SYN).
- **Metadata (`[]KeyValuePair`, sorted by `Key` in `signingBytes()`):**
  ```json
  [
    { "key": "hash", "value": "<64-char lowercase sha256 hex>" },
    { "key": "type", "value": "synthos_proof" },
    { "key": "v",    "value": "1" }
  ]
  ```
- **Size & Height-Gated Metadata Limits:** Total serialized tx is well under CometBFT's `MaxTxBytes` and `legacyapi`'s 1 MiB (`defaultMaxBody`) limit. To prevent chain bloat via oversized metadata, `ApplyTransaction` will enforce height-gated limits starting at `MetadataLimitActivationHeight` (value TBD by James Isham Williams Sr.™):
  - Max `16` metadata entries (`MaxMetadataEntries`)
  - Max `64` bytes per key (`MaxMetadataKeyBytes`)
  - Max `512` bytes per value (`MaxMetadataValueBytes`)
  - Max `4,096` bytes total metadata (`MaxMetadataTotalBytes`)
  - Self-transfers (`From == To`) are likewise height-gated at `SelfTransferFixActivationHeight` so historical replay below activation remains bit-identical.

---

## 3. Sealing Service

### Key Management
- The sealing service generates and holds **its own dedicated Ed25519 keypair** directly on the server (e.g., `/etc/synthos-proof/sealer.key` with `0600` permissions owned by the unprivileged service user).
- **Never** store the sealer private key in Desktop, OneDrive-synced folders, or git repositories.
- Separate keys are used for testnet and mainnet.

### Nonce & Fee Management
- Maintain an in-memory serialized nonce queue (synchronized with `/account/<sealer_addr>` on startup and on nonce-mismatch retry) so concurrent proof requests do not collide on `Nonce`.
- Query `/status` (or `base_fee` from the node) before signing so `Fee >= max(baseFee, 10)`.

### Access Control & Rate Limiting (Admin-Gated Initial Launch)
- **Initial Mainnet Launch:** `POST /api/proof/seal` and the `/prove` UI are gated behind a server-side admin bearer token / API key (`SYNTHOS_PROOF_ADMIN_TOKEN`, stored only on the server, never in Desktop/OneDrive/git) so **only James Isham Williams Sr.™** (or explicitly issued client API keys) can trigger sealing. `/verify` and `GET /api/proof/verify` remain public so anyone can verify receipts.
- Per-IP / per-key token-bucket rate limit (e.g., 10 proofs/minute, configurable) plus a global daily cap to bound SYN fee spend.
- Input validation: `hash` must match `^[0-9a-f]{64}$` (case-normalized to lowercase); reject anything else with `400 Bad Request`.
- Idempotency: if `hash` is already in the Proof Index, return the existing receipt instead of spending another tx/fee.

### API Endpoints
- `POST /api/proof/seal`
  - Request: `{ "hash": "<64-char sha256 hex>" }`
  - Action: validates hex, checks index for existing proof, signs & broadcasts `synthos_proof` tx via CometBFT `broadcast_tx_commit` (or `broadcast_tx_sync` + poll `/tx?hash=...`), records receipt in Proof Index.
  - Response (`200 OK`):
    ```json
    {
      "tx_id": "0x...",
      "block_height": 381234,
      "block_time": "2026-12-03T21:30:00Z",
      "hash": "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
    }
    ```
- `GET /api/proof/verify?hash=<sha256>` (or `?tx_id=0x...`)
  - Looks up `tx_id` in the local Proof Index (if queried by `hash`), then **re-checks the transaction on-chain** via CometBFT RPC (`/tx?hash=...` and `/block?height=...`) to confirm all official **SYNTHOS Proof™** invariants:
    1. `tx_result.code == 0` (transaction succeeded).
    2. `tx.Verify()` succeeds (valid Ed25519 signature and tx ID).
    3. `tx.From == SEALER_ADDRESS` (the sealing service's published address — prevents forged proofs from arbitrary senders).
    4. `tx.To == PROOF_ADDRESS`.
    5. `tx.Metadata` contains `type=synthos_proof`, `v=1`, and `hash=<64 lowercase hex>` matching the queried SHA-256.
  - Returns `{ "verified": true, "tx_id": "...", "block_height": ..., "block_time": "...", "hash": "..." }` or `404` / `{ "verified": false }`.

---

## 4. Proof Index Storage

- Lightweight persistent key-value store (e.g., SQLite with WAL mode or BoltDB) mapping:
  - `hash (64-char hex)` → `{ tx_id, block_height, block_time, hash, created_at }`
- The index is an **accelerator**, not the source of truth: every `verify` request re-validates the transaction directly against CometBFT on-chain state so a stale or tampered index cannot forge a proof.

---

## 5. Prove & Verify Web Pages (Client-Side Privacy)

- **Prove Page (`/prove`):**
  - File dropzone / `<input type="file">`.
  - Computes SHA-256 **entirely in the browser** using `crypto.subtle.digest("SHA-256", arrayBuffer)` (or streaming chunked SHA-256 for large files).
  - **The file is never uploaded.** Only the 64-char hex digest is sent to `POST /api/proof/seal`.
  - Displays the returned receipt (`tx_id`, `block_height`, `block_time`, `hash`) with a downloadable `.json` receipt and a direct Verify link.
- **Verify Page (`/verify`):**
  - Accepts either a dropped file (hashed locally in the browser) or a pasted SHA-256 hash / `tx_id`.
  - Queries `GET /api/proof/verify` (which re-checks CometBFT on-chain) and displays the verification badge, block height, timestamp, and `tx_id`.

---

## 6. Optional Batching Mode (Hourly Merkle Root)

To reduce on-chain fee spend from `10 SYN` per proof to `10 SYN` per batch (analogous to Base checkpoints):

- **Queue & Schedule:** `POST /api/proof/seal` enqueues validated `hash` digests in a durable pending queue and returns an immediate `pending` ticket (or users opt into `instant` vs. `batched`). Every hour (or when `count` hits a threshold), the sealing service builds a binary SHA-256 Merkle tree over the queued leaves (sorted or ordered with `leaf_index`) and submits **one** proof transaction:
  - `From`: `SEALER_ADDRESS`, `To`: `PROOF_ADDRESS`, `Amount`: `1`, `Fee`: `>= max(baseFee, 10)`
  - `Metadata`:
    ```json
    [
      { "key": "count", "value": "<N>" },
      { "key": "root",  "value": "<64-char lowercase sha256 hex>" },
      { "key": "type",  "value": "synthos_proof_batch" },
      { "key": "v",     "value": "1" }
    ]
    ```
- **Batched Receipt:** Once the batch tx commits, each queued hash receives a receipt containing `{ tx_id, block_height, block_time, hash, merkle_root, leaf_index, merkle_path }`.
- **Verification:** `Verify` checks the on-chain `synthos_proof_batch` tx (`From == SEALER_ADDRESS`, `To == PROOF_ADDRESS`, `code == 0`, `v == "1"`) and recomputes the Merkle root from `hash` + `merkle_path` + `leaf_index` to confirm it equals the on-chain `root`.

---

## 7. Optional Future Upgrade: Native CometBFT Event Indexing

Currently, `cometapp/app/app.go` returns `&abcitypes.ExecTxResult{Code: 0}` with no `Events`. In a future coordinated validator upgrade, `FinalizeBlock` can emit a tx-level ABCI event when `metadataValue(tx.Metadata, "type") == "synthos_proof"`:

```go
abcitypes.Event{
    Type: "synthos_proof",
    Attributes: []abcitypes.EventAttribute{
        {Key: "hash", Value: hashHex, Index: true},
        {Key: "v", Value: version, Index: true},
    },
}
```

Once enabled across all validators, CometBFT's `tx_search?query="synthos_proof.hash='<sha256>'"` can resolve proofs directly from the node without relying on the service's Proof Index.

---

## 8. Post-Launch Commercial & Enterprise Roadmap (After Dec 6th Launch)

1. **Downloadable PDF Certificates (Client-Side):**
   - Generate a branded **SYNTHOS Proof™** PDF certificate directly in the browser from the JSON receipt (`tx_id`, `block_height`, `block_time`, `hash`, `SEALER_ADDRESS`, `PROOF_ADDRESS`, plus optional Merkle path for batched proofs and a QR code linking to `/verify`). No server-side document rendering required.
2. **Self-Serve API Keys & Billing (Stripe / Crypto):**
   - Transition from the initial admin-gated launch (`SYNTHOS_PROOF_ADMIN_TOKEN`) to tiered self-serve API keys with per-key rate limits, usage metering, and Stripe + crypto/SYN billing (pay-as-you-go packs, monthly API tiers, and dedicated enterprise plans).
3. **RFC 3161 / eIDAS Qualified Timestamps (Enterprise Compliance):**
   - Optional dual-stamping adapter for regulated EU/government buyers: pair each **SYNTHOS Proof™** on-chain receipt with an RFC 3161 / eIDAS-compliant TSA token so a single certificate satisfies both cryptographic blockchain verification and legacy PKI/legal standards.

