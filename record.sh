set -uo pipefail
echo "pod: uid $(id -u), $(nproc) CPUs, $(uname -r)"
for tool in go bun node initdb pg_ctl openssl flock; do echo "tool $tool: $(command -v "$tool" || echo MISSING)"; done
[ -d /usr/lib/postgresql/18/bin ] && export PATH="$PATH:/usr/lib/postgresql/18/bin"
echo "browsers: ${PLAYWRIGHT_BROWSERS_PATH:-unset}: $(ls "${PLAYWRIGHT_BROWSERS_PATH:-/ms-playwright}" | tr '\n' ' ')"
root=$PWD
scratch=$(mktemp -d) || exit 70
bin=$scratch/e2e-bin
fresh=$scratch/fresh
mkdir -p "$bin" "$fresh"
/work/bin/rt-npm-cache bun install --frozen-lockfile > "$scratch/install.log" 2>&1 || { tail -40 "$scratch/install.log"; exit 71; }
echo "$(date -u +%T) installed"
cd "$root/packages/envoy" || exit 71
go build -tags testhooks -o "$bin/dispatch" ./cmd/dispatch || exit 72
for pair in cmd/cipherd:broker cmd/dev-oidc-issuer:dev-oidc-issuer internal/cipher/ciphertest/requestseed:requestseed internal/dispatch/store/cmd/connections:connections; do
  go build -o "$bin/${pair#*:}" "./${pair%%:*}" || exit 72
done
go build $(scripts/nats-server-stamp.sh) -o "$bin/natsd" ./internal/testnats/cmd/natsd || exit 72
echo "$(date -u +%T) servers built"
cd "$root/packages/dispatch" || exit 71
unset DATABASE_URL
export DISPATCH_E2E_PG_BIN=/usr/lib/postgresql/18/bin DISPATCH_E2E_SERVER_BIN=$bin/dispatch
export DISPATCH_E2E_ISSUER_BIN=$bin/dev-oidc-issuer DISPATCH_E2E_BROKER_BIN_DIR=$bin
DISPATCH_E2E_PG_CONNECTIONS=$("$bin/connections") || exit 72
export DISPATCH_E2E_PG_CONNECTIONS DISPATCH_E2E_STUB_RECORDINGS=$fresh LANG=C.UTF-8 LC_ALL=C.UTF-8
sed -i "s/^const QUIET_MS = 1_500;/const QUIET_MS = 5_000;/" e2e/stub/recording.ts && grep -n "^const QUIET_MS = 5_000;" e2e/stub/recording.ts || exit 73
bun run e2e:stub:record -- \
  e2e/inbox-drawer.stub.e2e.ts e2e/inbox-search.stub.e2e.ts e2e/inbox-threads.stub.e2e.ts e2e/keyboard.stub.e2e.ts \
  -g "toggles the drawer, is listed in|the drawer's box narrows its own list|the old Replies address opens the Inbox|g then i goes to the Inbox|an unfinished chord expires after a second" \
  --workers=2 --retries=0 --reporter=list --output="$scratch/test-results"
status=$?
echo "$(date -u +%T) recorded, exit $status"
(cd "$fresh" && find . -type f -exec sha256sum {} +)
tar -C "$fresh" -cf - . | gzip -9 | base64 -w 2000 | sed 's/^/CAPTURE:/'
exit "$status"
