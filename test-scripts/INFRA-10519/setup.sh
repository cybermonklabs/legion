#!/usr/bin/env bash
# setup.sh <checkout> <ref>: makes $RIG: the stand-in for GitHub and the dev stack of <ref>, both commands, and a new key for the test App.
set -euo pipefail
K=$(cd "$(dirname "$0")" && pwd) RIG=${RIG:-$TMPDIR/rig-10519} repo=$1 ref=$2
mkdir -p "$RIG"/{builds,src,clihome,stack-logs,out,cli-older,cli-newer}
git -C "$repo" archive --format=tar "$ref" packages/envoy/scripts packages/contracts packages/dispatch/e2e scripts | tar -x -C "$RIG/src"
sed -i 's/deadline=$((SECONDS + 60))/deadline=$((SECONDS + 300))/' "$RIG/src/packages/envoy/scripts/dev-stack.sh"
[ -f "$RIG/app.pem" ] || openssl genpkey -algorithm RSA -pkeyopt rsa_keygen_bits:2048 -out "$RIG/app.pem" 2>/dev/null
echo '{"dependencies":{"@sjawhar/pi-envoy":"44.0.0"}}' >"$RIG/cli-older/package.json"
echo '{"dependencies":{"@sjawhar/pi-envoy":"48.6.0"}}' >"$RIG/cli-newer/package.json"
mkdir -p "$RIG/cli-december"; echo '{"dependencies":{"@sjawhar/pi-envoy":"29.1.0"}}' >"$RIG/cli-december/package.json"
for d in cli-older cli-newer cli-december; do (cd "$RIG/$d" && bun install --ignore-scripts >/dev/null); test -e "$RIG/$d/node_modules/@sjawhar/pi-envoy/bin/dispatch"; done
echo "$RIG is ready"
