# SYNTHOS → Starknet hourly anchor (server job)

Every hour this job reads the latest `synthos-mainnet-1` block from the local SYNTHOS node and records it on the `SynthosAnchor` contract on Starknet (currently **Sepolia testnet**, contract [`0x0197db76…1858c1`](https://sepolia.voyager.online/contract/0x0197db76784d8b0be9321d31d0ea7aeebdab74cd68307ba9b5c33ecf3b1858c1)).

## What it does each run
1. `synthos-anchor-relayer` (Go, in `starknet-anchor/relayer/`) reads the node's `/status` (`height`, `tip`, `state_root`, `latest_block_time`) and refuses to continue unless `chain_id` is `synthos-mainnet-1`.
2. It asks the contract for `latest_height`. If the SYNTHOS height is not newer, it does nothing.
3. Otherwise `sncast` signs and sends `anchor(height, block_hash = tip, app_hash = state_root, block_time)` and waits for Starknet to accept it.
4. A file lock prevents two runs from overlapping. Each anchor is logged to `/var/lib/synthos-starknet/anchors.log` and the systemd journal.

It runs as an unprivileged `synthos-anchor` user and does not touch validators, CometBFT, Caddy or the registry.

## Files
| File | Purpose |
| :--- | :--- |
| `install.sh` | Installs everything (checksum-verified `sncast` v0.65.0, builds the relayer, systemd units) |
| `synthos-starknet-anchor.sh` | The job itself |
| `synthos-starknet-anchor.service` / `.timer` | Runs the job hourly (with up to 2 minutes of random delay) |
| `anchor.env.example` | Settings, copied to `/etc/synthos-starknet/anchor.env` |

## Install (as root, on the SYNTHOS server)
```bash
git clone https://github.com/elpresidentebutch-ctrl/synthos-collective.git /opt/synthos-starknet/src
# copy the relayer's sncast accounts file to /etc/synthos-starknet/sepolia-accounts.json (never commit it)
sudo bash /opt/synthos-starknet/src/deploy/starknet-anchor/install.sh
```

## Operate
```bash
systemctl list-timers synthos-starknet-anchor.timer      # next run
journalctl -u synthos-starknet-anchor.service -n 20      # recent runs
sudo systemctl start synthos-starknet-anchor.service     # run now
sudo systemctl disable --now synthos-starknet-anchor.timer   # pause
```

Cost on Sepolia: free test STRK from the [Starknet faucet](https://starknet-faucet.vercel.app/). One anchor uses roughly 0.05 test STRK.
