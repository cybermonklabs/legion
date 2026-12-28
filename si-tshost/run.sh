#!/usr/bin/env bash
# run.sh: every check of the TypeScript host, in the checkout that holds this directory.
P=$(dirname "$(readlink -f "$0")")
REPO=${REPO:-$(git -C "$P" rev-parse --show-toplevel)}
cd "$REPO" || exit 2
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
HOST=scripts/e2e/session-path-host.ts
bad=0
step() { local name=$1 want=$2; shift 2; echo "=== $name: $*"; "$@" 2>&1; local rc=$?; echo "=== $name rc=$rc want=$want"; [ $rc = "$want" ] || bad=1; }
step install 0 /work/bin/rt-npm-cache bun install --frozen-lockfile
step gen-api 0 bun packages/contracts/scripts/gen-api.ts
step typecheck 0 bun x --no-install tsgo --noEmit -p scripts/e2e/lib
step biome 0 bunx biome check --diagnostic-level=warn --max-diagnostics=none $HOST
step bundle 0 bun build $HOST --target=bun --format=esm --outfile="$(mktemp -d)/session-path-host.js"
echo '{"broker":"http://127.0.0.1:1","session":7}' > "$P/wrong.json"
step no-config 1 bun $HOST
step wrong-config 1 bun $HOST "$P/wrong.json"
step gofmt 0 test -z "$(gofmt -l packages/envoy/cmd/cipherd)"
step vet 0 go -C packages/envoy vet ./cmd/cipherd
for i in 1 2 3; do
	step "host $i" 0 go -C packages/envoy test -count=1 -v -timeout 10m -run '^TestATypeScriptHostComesBackOnItsSessionsPathByItself$' ./cmd/cipherd
done
exit $bad
