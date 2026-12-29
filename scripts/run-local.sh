#!/usr/bin/env bash
# Start pay-gw and order-svc from a workspace (default: ./workspace) for manual use.
# Usage: scripts/run-local.sh [workspace-dir]     (Ctrl-C stops both)
# Listens on 127.0.0.1:8090 (pay-gw) and 127.0.0.1:8080 (order-svc); pay-gw
# settles every intent as succeeded after PAYGW_AUTO_SETTLE_MS (default 1000 here)
# and sends the webhook to order-svc. Stop any older copy first, or the new one
# cannot bind and you talk to the old one.
# The binaries are built into a temporary directory that is removed on exit,
# so nothing is left behind in the workspace.
set -euo pipefail
ws="$(cd "${1:-$(dirname "$0")/../workspace}" && pwd)"
cd "$ws"
exe=""; [ "$(go env GOOS)" = "windows" ] && exe=".exe"
bin_dir="$(mktemp -d)"
gw=""; ord=""
cleanup() {
  [ -n "$gw" ] && kill "$gw" 2>/dev/null
  [ -n "$ord" ] && kill "$ord" 2>/dev/null
  wait 2>/dev/null
  rm -rf "$bin_dir"
}
trap cleanup EXIT
trap 'exit 130' INT TERM
go build -o "$bin_dir/pay-gw$exe" ./cmd/pay-gw
go build -o "$bin_dir/order-svc$exe" ./cmd/order-svc
PAYGW_ADDR=127.0.0.1:8090 PAYGW_CALLBACK_URL=http://127.0.0.1:8080/webhooks/paylink \
  PAYGW_AUTO_SETTLE_MS="${PAYGW_AUTO_SETTLE_MS:-1000}" "$bin_dir/pay-gw$exe" & gw=$!
ORDER_ADDR=127.0.0.1:8080 PAYLINK_URL=http://127.0.0.1:8090 "$bin_dir/order-svc$exe" & ord=$!
echo "pay-gw http://127.0.0.1:8090   order-svc http://127.0.0.1:8080"
wait
