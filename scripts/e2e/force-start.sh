#!/usr/bin/env bash
# Running-system Force start proof. Run in a build-cluster Job, never an issue pod.
# The e2e-tagged TestForceStartRunningStack boots one real Dispatch API/web app,
# secrets broker, JetStream bus and full daemon with the real Sandbox runtime.
# The existing Kubernetes API/launcher fixtures stand in for the cluster and the
# model. They record actual shimwire prompt delivery, not a queued outbox row.
#
# Required test-only inputs:
#   LEGION_TEST_PG_DSN: isolated loopback PostgreSQL with pgvector and CREATEDB.
#   LEGION_E2E_FORCE_START_BROWSER: absolute Chromium/Chrome executable.
#   LEGION_E2E_FORCE_START_OUT: absolute directory for non-secret artifacts only.
# Optional: LEGION_TEST_NATS_URL and LEGION_TEST_NATS_MONITOR_URL together, with
#   LEGION_E2E_FORCE_START_NATS_RESTART naming a secret-free executable that
#   restarts that same isolated server on the same ports and JetStream store.
# Without external NATS, this harness runs a nats-server of its own through
#   force-start-nats.sh and provides that restart executable itself. It uses
#   testnats's external-server mode. Optional then:
#   LEGION_E2E_FORCE_START_NATS_SERVER: absolute nats-server executable, else the
#   nats-server on PATH. It must be 2.15.3 or later, the oldest server
#   packages/daemon/internal/testnats runs on; the script refuses an older one.
# BROKER_TEST_DATABASE_URL is set to LEGION_TEST_PG_DSN. No deployed service is used.
#
# Remote commands this script runs, sequentially:
#   bun install --frozen-lockfile (only when node_modules is absent)
#   (cd packages/dispatch && bun run build:contracts && bun run build:web)
#   (cd packages/daemon && go build -o <private>/bin/legion ./cmd/legion)
#   (cd packages/daemon && GOGC=20 GOMAXPROCS=2 go test -p=1 -parallel=1 -tags e2e
#     -count=1 -timeout 45m -v -run '^TestForceStartRunningStack$' ./internal/daemon)
# LEGION_E2E_FORCE_START_RUN may narrow that last -run for one independent fault.
# The harness still requires the top-level test's own PASS line. A skip is no pass.
#
# Cookies drive the page and API. Pages observe real /auth/whoami permission answers
# for granted, ungranted, revoked and failed-refresh identities. Only the older-server
# case removes force_start from that real answer. Every operation request remains real.
# Personal/broker/shared/pod tokens prove browser-identity refusal and their API authority.
# The Go test drives the pages, the API and both commands through
# packages/dispatch/e2e/force-start-driver.ts, run by bun inside the
# @legion/dispatch-e2e workspace, where @playwright/test resolves. A driver that fails
# or stops early has its real error in go-test.log, with each credential withheld.
#
# Output: first-prompt-<issue>.json correlates request/act/decision/permit/task/entry;
# page cases write desktop/phone PNGs, result PNGs and a header-free HTTP trace;
# command cases write stdout/stderr/exit JSON. The run also keeps daemon-trace.jsonl,
# stack-http.json, http-trace.ndjson, grants-*.json, owner boot logs, signal-source.json,
# capacity snapshots, intake-pause records, restart-point records and go-test.log.
# No cookie, token, token hash or private key is an output artifact or Job input.
# All credentials are minted inside the Job, in private mktemp directories outside
# OUT, and removed by their owning fixtures. Upload only OUT, never TMPDIR/private.
# The old-build row, global List/Board controls and production observation are not
# this script's proof. They have separate acceptance owners.
set -u
root=$(cd "$(dirname "$0")/../.." && pwd)
fail() { printf '%s\n' "Force start proof: $*" >&2; exit 1; }
: "${TMPDIR:?private temporary directory required}"
: "${LEGION_TEST_PG_DSN:?isolated PostgreSQL DSN required}"
: "${LEGION_E2E_FORCE_START_BROWSER:?browser executable required}"
: "${LEGION_E2E_FORCE_START_OUT:?non-secret output directory required}"
for tool in bun go psql python3 jj git; do command -v "$tool" >/dev/null || fail "$tool is not on PATH"; done
[ -x "$LEGION_E2E_FORCE_START_BROWSER" ] || fail "browser is not executable"
case "$LEGION_E2E_FORCE_START_OUT" in /*) ;; *) fail "output directory must be absolute" ;; esac
# Without external NATS this script runs its own bus, which testnats refuses below 2.15.3
# (oldestServer). The check reads `nats-server: v<major>.<minor>.<patch>` from --version, before
# any build, and orders it as testnats orders /varz's version: a prerelease of 2.15.3 is older.
nats_server=''
if [ -z "${LEGION_TEST_NATS_URL:-}" ] && [ -z "${LEGION_TEST_NATS_MONITOR_URL:-}" ]; then
  nats_remedy='set LEGION_E2E_FORCE_START_NATS_SERVER to the absolute path of a nats-server 2.15.3 or later'
  nats_server=${LEGION_E2E_FORCE_START_NATS_SERVER:-$(command -v nats-server)}
  [ -n "$nats_server" ] || fail "LEGION_E2E_FORCE_START_NATS_SERVER is unset and no nats-server is on PATH; $nats_remedy"
  case "$nats_server" in /*) ;; *) fail "the nats-server $nats_server is no absolute path; $nats_remedy" ;; esac
  [[ -f $nats_server && -x $nats_server ]] || fail "the nats-server $nats_server is no executable file; $nats_remedy"
  said=$("$nats_server" --version 2>/dev/null) || fail "$nats_server --version failed, so this run cannot tell it is 2.15.3 or later; $nats_remedy"
  [[ "$said" =~ ^nats-server:\ v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?$ ]] ||
    fail "$nats_server --version printed '${said%%$'\n'*}', which names no release; $nats_remedy"
  nats_major=${BASH_REMATCH[1]} nats_minor=${BASH_REMATCH[2]} nats_patch=${BASH_REMATCH[3]} nats_prerelease=${BASH_REMATCH[4]}
  ((nats_major > 2 || (nats_major == 2 && (nats_minor > 15 || (nats_minor == 15 && (nats_patch > 3 || (nats_patch == 3 && ${#nats_prerelease} == 0))))))) ||
    fail "$nats_server is nats-server ${said#nats-server: }, older than 2.15.3, the oldest packages/daemon/internal/testnats runs its tests on; $nats_remedy"
fi
# shellcheck source-path=SCRIPTDIR source=lib/loopback-dsn.sh
. "$root/scripts/e2e/lib/loopback-dsn.sh"
# shellcheck source-path=SCRIPTDIR source=lib/go-tests-passed.sh
. "$root/scripts/e2e/lib/go-tests-passed.sh"
unset PGHOSTADDR PGSERVICE PGSERVICEFILE
db_host=''
require_loopback_dsn db_host LEGION_TEST_PG_DSN "$LEGION_TEST_PG_DSN" "this proof creates and drops only isolated test databases" || fail "$db_host"
work=$(mktemp -d "${TMPDIR:-/tmp}/force-start-private.XXXXXXXX") || exit 1
owns_bus=0
cleanup() {
  if [ "$owns_bus" = 1 ]; then bash "$root/scripts/e2e/force-start-nats.sh" stop "$work/nats" "$nats_server"; fi
  rm -rf -- "$work"
}
trap cleanup EXIT
mkdir -p "$work/bin" "$LEGION_E2E_FORCE_START_OUT" || exit 1
export BROKER_TEST_DATABASE_URL=$LEGION_TEST_PG_DSN
export GOCACHE=${GOCACHE:-${TMPDIR:-/tmp}/go-build}
export GOMODCACHE=${GOMODCACHE:-${TMPDIR:-/tmp}/go-mod}
export BUN_INSTALL_CACHE_DIR=${BUN_INSTALL_CACHE_DIR:-${TMPDIR:-/tmp}/bun-cache}
export GOMAXPROCS=2
if [ ! -d "$root/node_modules" ]; then (cd "$root" && bun install --frozen-lockfile) || exit 1; fi
(cd "$root/packages/dispatch" && bun run build:contracts && bun run build:web) || exit 1
(cd "$root/packages/daemon" && go build -o "$work/bin/legion" ./cmd/legion) || exit 1
printf '#!/usr/bin/env bash\nexec bun %q "$@"\n' "$root/packages/envoy-client/bin/dispatch.ts" > "$work/bin/dispatch"
chmod 700 "$work/bin/dispatch" || exit 1
export PATH="$work/bin:$PATH"
export LEGION_E2E_FORCE_START_LEGION="$work/bin/legion"
if [ -n "$nats_server" ]; then
  owns_bus=1
  bash "$root/scripts/e2e/force-start-nats.sh" start "$work/nats" "$nats_server" || exit 1
  read -r client < "$work/nats/client-port"
  read -r monitor < "$work/nats/monitor-port"
  export LEGION_TEST_NATS_URL="nats://127.0.0.1:$client"
  export LEGION_TEST_NATS_MONITOR_URL="http://127.0.0.1:$monitor"
  printf '#!/usr/bin/env bash\nexec bash %q restart %q %q\n' "$root/scripts/e2e/force-start-nats.sh" "$work/nats" "$nats_server" > "$work/restart-nats"
  chmod 700 "$work/restart-nats" || exit 1
  export LEGION_E2E_FORCE_START_NATS_RESTART="$work/restart-nats"
else
  : "${LEGION_TEST_NATS_URL:?both external NATS inputs are required}"
  : "${LEGION_TEST_NATS_MONITOR_URL:?both external NATS inputs are required}"
  : "${LEGION_E2E_FORCE_START_NATS_RESTART:?external bus needs its isolated restart executable}"
fi
run=${LEGION_E2E_FORCE_START_RUN:-'^TestForceStartRunningStack$'}
test_timeout=${LEGION_E2E_FORCE_START_TIMEOUT:-45m}
(cd "$root/packages/daemon" && GOGC=20 go test -p=1 -parallel=1 -tags e2e -count=1 -timeout "$test_timeout" -v -run "$run" ./internal/daemon) 2>&1 | tee "$LEGION_E2E_FORCE_START_OUT/go-test.log"
status=${PIPESTATUS[0]}
[ "$status" = 0 ] || exit "$status"
missing=$(go_tests_passed "$LEGION_E2E_FORCE_START_OUT/go-test.log" TestForceStartRunningStack) || fail "no top-level PASS for $missing"
printf '%s\n' "Force start running stack: PASS"
