set -uo pipefail
R=$PWD; W=$(mktemp -d); D="${LEGION_TEST_PG_DSN%%\?*}"; Q=""; case "$LEGION_TEST_PG_DSN" in *\?*) Q="?${LEGION_TEST_PG_DSN#*\?}";; esac
echo "tools: $(command -v psql jq curl bun go | tr '\n' ' ')"
bun install --frozen-lockfile >/dev/null 2>$W/bun.err || { tail -20 $W/bun.err; exit 9; }
DEV_BROKER_POSTGRES_URL="$LEGION_TEST_PG_DSN" bash packages/envoy/scripts/dev-broker.sh >$W/broker.out 2>&1 & BP=$!
for i in $(seq 1 300); do grep -q 'export PATH=' $W/broker.out && break; kill -0 $BP 2>/dev/null || break; sleep 1; done
grep -q 'export PATH=' $W/broker.out || { echo "no broker"; tail -40 $W/broker.out; exit 8; }
grep -E '^ *export ' $W/broker.out | sed 's/^ *//' > $W/env.sh; . $W/env.sh; echo "broker at $AGENT_SECRETS_URL"
psql "$LEGION_TEST_PG_DSN" -qc 'create database read_token_live' || exit 7
cd packages/dispatch
DATABASE_URL="${D%/*}/read_token_live$Q" DISPATCH_E2E_AGENT_SECRETS_URL=$AGENT_SECRETS_URL DISPATCH_E2E_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=$AGENT_SECRETS_ACCOUNT_TOKEN_FILE bun run dispatch:local >$W/dispatch.out 2>&1 & DP=$!
for i in $(seq 1 420); do grep -q 'Run a spec against it' $W/dispatch.out && break; kill -0 $DP 2>/dev/null || break; sleep 1; done
grep -q 'Run a spec against it' $W/dispatch.out || { echo "no dispatch"; tail -40 $W/dispatch.out; exit 6; }
V=$(grep -A3 'Run a spec against it' $W/dispatch.out | grep -oE '\b(DISPATCH|HARNESS|E2E)[A-Z0-9_]*=[^ ]+' | tr '\n' ' '); echo "variables: $(echo $V | sed -E 's/=[^ ]+/=…/g')"
echo "=== the script of this head"; env $V AGENT_SECRETS_URL=$AGENT_SECRETS_URL DEV_BROKER_DIR=$DEV_BROKER_DIR bun e2e/read-token-live.ts; echo "HEAD_EXIT=$?"
sed 's/Math.min(6, answer.exp/Math.min(8, answer.exp/' e2e/read-token-live.ts > e2e/read-token-live-control.ts; cmp -s e2e/read-token-live.ts e2e/read-token-live-control.ts && echo "the control is the same file"
echo "=== control: the script as it was, which wants 8"; env $V AGENT_SECRETS_URL=$AGENT_SECRETS_URL DEV_BROKER_DIR=$DEV_BROKER_DIR bun e2e/read-token-live-control.ts; echo "CONTROL_EXIT=$?"
rm -f e2e/read-token-live-control.ts; kill $DP $BP 2>/dev/null; wait 2>/dev/null; exit 0
