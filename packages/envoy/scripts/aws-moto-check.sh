#!/usr/bin/env bash
set -euo pipefail

binary="${1:-}"
if [ -n "$binary" ]; then
  binary="$(cd "$(dirname "$binary")" && pwd)/$(basename "$binary")"
  [ -x "$binary" ] || { echo "aws-moto-check.sh: $binary is not an executable" >&2; exit 2; }
fi
cd "$(dirname "$0")/.."
work="$(mktemp -d)"
moto_pid=""
awaiting_moto=""
cleanup() {
  if [ -n "$awaiting_moto" ]; then
    echo "aws-moto-check.sh: stopped while waiting for moto to answer:" >&2
    cat "$work/moto.log" >&2 || true
  fi
  if [ -n "$moto_pid" ]; then
    kill "$moto_pid" 2>/dev/null || true
    wait "$moto_pid" 2>/dev/null || true
  fi
  rm -rf "$work"
}
trap cleanup EXIT

: >"$work/moto.log"
MOTO_ACCOUNT_ID=111122223333 uvx --from 'moto[server]==5.2.5' moto_server -H 127.0.0.1 -p 0 >"$work/moto.log" 2>&1 &
moto_pid=$!

awaiting_moto=true
while :; do
  port="$(sed -n 's|^ \* Running on http://127\.0\.0\.1:\([1-9][0-9]*\)$|\1|p' "$work/moto.log" | head -n 1)"
  if [ -n "$port" ]; then
    url="http://127.0.0.1:$port"
    curl -sf --max-time 10 "$url/moto-api/" >/dev/null 2>&1 && kill -0 "$moto_pid" 2>/dev/null && break
  fi
  if ! kill -0 "$moto_pid" 2>/dev/null; then
    awaiting_moto=""
    echo "aws-moto-check.sh: moto exited before it answered:" >&2
    cat "$work/moto.log" >&2
    exit 1
  fi
  sleep 0.5
done
awaiting_moto=""
echo "aws-moto-check.sh: moto answers at $url; running ${binary:-the CLI built from this tree}"

status=0
AGENT_SECRETS_MOTO_URL="$url" AGENT_SECRETS_BINARY="$binary" go test -tags moto,testhooks -run '^TestTheBuiltCLIAgainstMoto$' -count=1 -v ./cmd/cipher/ || status=$?
exit "$status"
