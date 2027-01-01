# SYNTHOS Proof™ — Dedicated Host Deploy Checklist (Testnet)

> **Hold Status:** Do not deploy until Jim provisions the dedicated non-validator host and resolves DNS (IONOS). Never deploy on a validator machine or touch `synthos-mainnet-1`.

## 1. Recommended Server Size & Monthly Cost Estimate

| Component | Spec | Est. Monthly Cost |
| :--- | :--- | :--- |
| **Dedicated VPS** (non-validator, Ubuntu 24.04 LTS) | 2 vCPU, 2–4 GB RAM, 40–60 GB NVMe SSD (e.g., Hetzner CX22/CPX11, DigitalOcean Basic, or Vultr Cloud Compute) | **\$5 – \$12 / mo** |
| **Domain / DNS** | `proof-testnet.ishamwilliamsblockchains.com` A record via IONOS | Existing domain |
| **TLS Certificates** | Automatic Let's Encrypt via Caddy | **\$0** |
| **Total Estimate** | | **\$5 – \$12 / mo** |

*(Runs both an isolated `synthos-testnet-1` non-validator full node and `synthos-proof` on the same host, or just `synthos-proof` if pointing at an existing testnet RPC.)*

---

## 2. Step-by-Step: Fresh Server to HTTPS

1. **Provision & Harden Server**
   - Create Ubuntu 24.04 LTS VPS (non-validator).
   - Point DNS `A` record `proof-testnet.ishamwilliamsblockchains.com` → `<SERVER_IP>` in IONOS.
   - Configure UFW firewall:
     ```bash
     ufw allow 22/tcp
     ufw allow 80/tcp
     ufw allow 443/tcp
     ufw enable
     ```
     *(Keep `8443`, `18090`, and `37657` bound to `127.0.0.1` only.)*

2. **Create Unprivileged Service User & Directories**
   ```bash
   useradd --system --no-create-home --shell /usr/sbin/nologin synthos-proof
   mkdir -p /etc/synthos-proof /var/lib/synthos-proof
   chown synthos-proof:synthos-proof /var/lib/synthos-proof
   chmod 700 /etc/synthos-proof
   ```

3. **Connect Isolated Testnet Node**
   - Run an isolated `synthos-comet` full node (`chain_id: synthos-testnet-1`) with its own home directory (e.g., `/var/lib/synthos-testnet`), non-validator mode, RPC on `127.0.0.1:37657`, and LegacyAPI on `127.0.0.1:18090`.
   - Confirm `/status` reports `chain_id: "synthos-testnet-1"` and `catching_up: false`.

4. **Install Binary & Generate Root-Only Sealer Key**
   - Copy Linux `synthos-proof` binary to `/usr/local/bin/synthos-proof` (`chmod 755`).
   - Generate keypair and admin token (prints **only** `SEALER_ADDRESS` and `ADMIN_TOKEN_LAST4`):
     ```bash
     /usr/local/bin/synthos-proof keygen --env-out /etc/synthos-proof/secrets.env
     chmod 600 /etc/synthos-proof/secrets.env
     chown root:root /etc/synthos-proof/secrets.env
     ```
   - Fund the printed `SEALER_ADDRESS` with **testnet SYN only** (e.g., via testnet faucet).

5. **Install & Start Systemd Service**
   - Copy `deploy/synthos-proof/synthos-proof.service` to `/etc/systemd/system/synthos-proof.service`.
   - Enable and start:
     ```bash
     systemctl daemon-reload
     systemctl enable --now synthos-proof
     systemctl status synthos-proof
     ```
   - Verify locally: `curl -s http://127.0.0.1:8443/health`

6. **Enable HTTPS via Caddy**
   - Install Caddy (`apt install -y caddy`).
   - Copy `deploy/synthos-proof/Caddyfile.example` to `/etc/caddy/Caddyfile`.
   - Reload Caddy:
     ```bash
     systemctl reload caddy
     ```
   - Verify HTTPS externally: `curl -s https://proof-testnet.ishamwilliamsblockchains.com/health`

7. **Private Smoke Test (Before Step 2/3)**
   - Run a private `curl` seal test from your terminal using the server-side admin token (never placed in browser/website code):
     ```bash
     curl -s -X POST https://proof-testnet.ishamwilliamsblockchains.com/api/seal \
       -H "Authorization: Bearer <ADMIN_TOKEN>" \
       -H "Content-Type: application/json" \
       -d '{"hash":"<64-char-lowercase-sha256>"}'
     ```
   - Confirm `POST /api/request-seal` returns `503` (disabled until Step 3 Stripe).
   - Download `/api/certificate/<hash>` and confirm `"TESTNET — NOT A REAL PROOF"` watermark is present.
