#!/usr/bin/env bash
# Installs the hourly SYNTHOS -> Starknet anchor job on the SYNTHOS server.
# Run as root from a checkout of the synthos-collective repo:
#   sudo bash deploy/starknet-anchor/install.sh
# It does not touch validators, CometBFT, Caddy or the registry.
set -euo pipefail

SNCAST_VERSION="v0.65.0"
SNCAST_SHA256="fcc34cdaa18d3c8898d6413463bac9b8df012200052eea1ec62600dcf930d994"
SNCAST_URL="https://github.com/foundry-rs/starknet-foundry/releases/download/${SNCAST_VERSION}/starknet-foundry-${SNCAST_VERSION}-x86_64-unknown-linux-gnu.tar.gz"

REPO_ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
SRC="$REPO_ROOT/deploy/starknet-anchor"
BIN=/opt/synthos-starknet/bin
ETC=/etc/synthos-starknet
STATE=/var/lib/synthos-starknet
export PATH="/usr/local/go/bin:$PATH"

[ "$(id -u)" -eq 0 ] || { echo "Run as root (sudo)."; exit 1; }

echo "==> Creating service user and folders"
id synthos-anchor >/dev/null 2>&1 || useradd --system --home "$STATE" --shell /usr/sbin/nologin synthos-anchor
install -d -m 755 "$BIN"
install -d -m 750 -o root -g synthos-anchor "$ETC"
install -d -m 750 -o synthos-anchor -g synthos-anchor "$STATE"

echo "==> Installing sncast $SNCAST_VERSION (checksum-verified)"
tmp="$(mktemp -d)"
curl -fsSL -o "$tmp/snf.tgz" "$SNCAST_URL"
echo "$SNCAST_SHA256  $tmp/snf.tgz" | sha256sum -c -
tar -xzf "$tmp/snf.tgz" -C "$tmp"
install -m 755 "$(find "$tmp" -type f -name sncast | head -n1)" "$BIN/sncast"
rm -rf "$tmp"

echo "==> Building the Go relayer"
( cd "$REPO_ROOT/starknet-anchor/relayer" && go test ./... && CGO_ENABLED=0 go build -trimpath -o "$BIN/synthos-anchor-relayer" . )

echo "==> Installing the anchor script and systemd units"
install -m 755 "$SRC/synthos-starknet-anchor.sh" "$BIN/synthos-starknet-anchor.sh"
install -m 644 "$SRC/synthos-starknet-anchor.service" /etc/systemd/system/
install -m 644 "$SRC/synthos-starknet-anchor.timer" /etc/systemd/system/
[ -e "$ETC/anchor.env" ] || install -m 640 -o root -g synthos-anchor "$SRC/anchor.env.example" "$ETC/anchor.env"
systemctl daemon-reload

ACCOUNTS="$ETC/sepolia-accounts.json"
if [ ! -f "$ACCOUNTS" ]; then
    echo
    echo "!! Relayer account file missing: $ACCOUNTS"
    echo "   Copy it from your PC, then re-run this installer. The timer is NOT enabled yet."
    exit 0
fi
chown synthos-anchor:synthos-anchor "$ACCOUNTS"
chmod 600 "$ACCOUNTS"

echo "==> Test run (anchors the latest SYNTHOS block if it is not already anchored)"
systemctl start synthos-starknet-anchor.service || true
journalctl -u synthos-starknet-anchor.service -n 8 --no-pager || true

echo "==> Enabling the hourly timer"
systemctl enable --now synthos-starknet-anchor.timer
systemctl list-timers synthos-starknet-anchor.timer --no-pager
echo "Done. Logs: journalctl -u synthos-starknet-anchor.service"
