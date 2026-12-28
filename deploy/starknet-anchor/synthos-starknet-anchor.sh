#!/usr/bin/env bash
# Anchors the latest synthos-mainnet-1 block to the SynthosAnchor contract on Starknet.
# Run hourly by synthos-starknet-anchor.timer. Safe to run by hand: it skips if the
# latest SYNTHOS height is already anchored, and never runs twice at the same time.
set -euo pipefail

ENV_FILE="${SYNTHOS_ANCHOR_ENV:-/etc/synthos-starknet/anchor.env}"
# shellcheck disable=SC1090
[ -r "$ENV_FILE" ] && . "$ENV_FILE"

: "${STATUS_URL:=http://127.0.0.1:8080}"
: "${EXPECT_CHAIN:=synthos-mainnet-1}"
: "${STARKNET_RPC:=https://api.zan.top/public/starknet-sepolia/rpc/v0_10}"
: "${CONTRACT:=0x0197db76784d8b0be9321d31d0ea7aeebdab74cd68307ba9b5c33ecf3b1858c1}"
: "${ACCOUNTS_FILE:=/etc/synthos-starknet/sepolia-accounts.json}"
: "${ACCOUNT_NAME:=synthos-sepolia}"
: "${SNCAST:=/opt/synthos-starknet/bin/sncast}"
: "${RELAYER:=/opt/synthos-starknet/bin/synthos-anchor-relayer}"
: "${STATE_DIR:=/var/lib/synthos-starknet}"

log() { echo "[synthos-starknet-anchor] $*"; }

mkdir -p "$STATE_DIR"
exec 9>"$STATE_DIR/anchor.lock"
if ! flock -n 9; then
    log "another run is in progress; exiting"
    exit 0
fi

line="$("$RELAYER" -comet-rpc "$STATUS_URL" -emit sncast -expect-chain "$EXPECT_CHAIN")"
height="${line%%$'\t'*}"
args="${line#*$'\t'}"
case "$height" in ''|*[!0-9]*) log "could not read SYNTHOS height (got: $line)"; exit 1;; esac

latest_json="$("$SNCAST" --json call --url "$STARKNET_RPC" --contract-address "$CONTRACT" --function latest_height)"
latest="$(printf '%s' "$latest_json" | sed -n 's/.*"response":"\([0-9][0-9]*\)_u64".*/\1/p' | head -n1)"
case "$latest" in ''|*[!0-9]*) log "could not read latest anchored height (got: $latest_json)"; exit 1;; esac

if [ "$height" -le "$latest" ]; then
    log "SYNTHOS height $height already anchored (latest on Starknet: $latest); nothing to do"
    exit 0
fi

log "anchoring SYNTHOS height $height (previous anchor: $latest)"
out="$("$SNCAST" --json --wait --accounts-file "$ACCOUNTS_FILE" --account "$ACCOUNT_NAME" \
    invoke --url "$STARKNET_RPC" --contract-address "$CONTRACT" --function anchor \
    --arguments "$args" 2>&1)" || { log "invoke failed: $(printf '%s' "$out" | grep -iv private | tail -n 5)"; exit 1; }
tx="$(printf '%s' "$out" | grep -o '"transaction_hash":"0x[0-9a-fA-F]*"' | head -n1 | cut -d'"' -f4)"
log "anchored SYNTHOS height $height; Starknet tx ${tx:-unknown}"
echo "$(date -u +%FT%TZ) height=$height tx=${tx:-unknown}" >> "$STATE_DIR/anchors.log"
