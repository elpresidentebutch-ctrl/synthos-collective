# SynthosAnchor on Starknet Sepolia (testnet)

**Status:** ✅ deployed on December 28, 2026, and anchoring real `synthos-mainnet-1` blocks.

This is a **testnet** deployment: Sepolia STRK has no monetary value. Starknet mainnet comes later (see milestones in [README.md](README.md)).

## Contract
| Item | Value |
| :--- | :--- |
| Network | Starknet Sepolia (`SN_SEPOLIA`) |
| Contract address | [`0x0197db76784d8b0be9321d31d0ea7aeebdab74cd68307ba9b5c33ecf3b1858c1`](https://sepolia.voyager.online/contract/0x0197db76784d8b0be9321d31d0ea7aeebdab74cd68307ba9b5c33ecf3b1858c1) |
| Class hash | [`0x043737ee7b79f9fbb7508862562eb2a4c57783283652825a14d6c5fcd80955cf`](https://sepolia.voyager.online/class/0x043737ee7b79f9fbb7508862562eb2a4c57783283652825a14d6c5fcd80955cf) |
| Declare tx | [`0x05657dae…a6f1f`](https://sepolia.voyager.online/tx/0x05657dae97bf75b23fed48a1ff337719a08c4ba1877ce89a1c0d582d338a6f1f) |
| Deploy tx | [`0x046193e3…ca250`](https://sepolia.voyager.online/tx/0x046193e326d69670c48b19001ff2ffdbca5e647cce17bc5a97d0249b5e6ca250) |
| Constructor `chain_id` | `'synthos-mainnet-1'` (`0x73796e74686f732d6d61696e6e65742d31`) |
| Owner / relayer | SYNTHOS testnet account [`0x07172ec1…1ac2`](https://sepolia.voyager.online/contract/0x07172ec1c2c803a684ede2e3a557dbd98513d8fd8805d46b8a6c8d9f017e1ac2) |
| Built with | Scarb 2.22.0, Starknet Foundry (sncast) 0.65.0 |

## First anchored SYNTHOS mainnet blocks
Each row is a real `synthos-mainnet-1` block, read from the public SYNTHOS endpoint `https://rpc.ishamwilliamsblockchains.com/status` and written to the contract with `anchor(height, block_hash, app_hash, block_time)`. SYNTHOS reports its block hash as `tip` and its state commitment as `state_root`; these map to the contract's `block_hash` and `app_hash` fields.

| SYNTHOS height | `block_hash` (tip) | `app_hash` (state_root) | Starknet tx |
| :--- | :--- | :--- | :--- |
| 679,610 | `0x5d3f8468…89a4c3` | `0xa984c779…569785` | [0x0462a407…](https://sepolia.voyager.online/tx/0x0462a407d1243409b3221d8ae587ffddd663014bcd9d1cd400ded9e9baa75d09) |
| 679,612 | `0x6b85e935…370af2` | `0x9c3d8c29…48e042` | [0x067ffce1…](https://sepolia.voyager.online/tx/0x067ffce1268a116b563b9f78f7f76cd781a7aee1ee430df3079c6c3947d350d9) |
| 679,617 | `0x1feac866…65df8a` | `0xbab8d472…571dc0` | [0x0540896b…](https://sepolia.voyager.online/tx/0x0540896b151c9bb29bc9e2a298be07c2529869112edaa0ab1870687433221630) |
| 679,720 | `0xba5624f6…9c255f` | `0x00eb1c6d…1468b8` | [0x062f5a17…](https://sepolia.voyager.online/tx/0x062f5a172a78fc6236d7e81e2ad75b506a4f49c6ced9f8010686d5c3a87a94a9) |
| 679,884 | `0x359a716c…63345c` | `0xf85d9ed7…db182d` | [0x07708218…](https://sepolia.voyager.online/tx/0x0770821870fe77d757b1c5768f661a8d4d89ec773cfeffc9d9a287b310f22025) |

The first three anchors were submitted manually with `sncast invoke`. Height 679,720 was sent by the automated job in [`deploy/starknet-anchor/`](../deploy/starknet-anchor/) during testing. Since Dec 29, 2026 that job runs hourly on the SYNTHOS server (679,884 was its first run there), so this table shows only the first anchors; `anchor_count` on the contract gives the current total.

## Source verification

The contract source is **verified on Voyager** (Scarb 2.22.0, package `synthos_anchor`, `src/lib.cairo`): the class deployed on Sepolia, [`0x043737ee…955cf`](https://sepolia.voyager.online/class/0x043737ee7b79f9fbb7508862562eb2a4c57783283652825a14d6c5fcd80955cf), was compiled by Voyager from this repository's source and matched. Verification job `3412493c-5379-4ec9-a690-620f681405d7`, submitted with `sncast verify --verifier voyager`.
