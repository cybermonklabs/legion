# shellcheck shell=bash disable=SC2154 # root is the caller's (see the header)

# shellcheck source-path=SCRIPTDIR source=transcript.sh
. "$root/scripts/e2e/lib/transcript.sh"
# shellcheck source-path=SCRIPTDIR source=run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"
# shellcheck source-path=SCRIPTDIR source=loopback-dsn.sh
. "$root/scripts/e2e/lib/loopback-dsn.sh"
# shellcheck source-path=SCRIPTDIR source=go-tests-passed.sh
. "$root/scripts/e2e/lib/go-tests-passed.sh"
# shellcheck source-path=SCRIPTDIR source=../../../packages/envoy/scripts/lib/nats-host.sh
. "$root/packages/envoy/scripts/lib/nats-host.sh"
# shellcheck source-path=SCRIPTDIR source=nats-server.sh
. "$root/scripts/e2e/lib/nats-server.sh"

require_dispatch_cli() {
  command -v bun >/dev/null || {
    echo "FAIL prerequisites: bun is not on PATH; the dispatch CLI the proof drives runs under it" >&2
    exit 1
  }
  [ -d "$root/node_modules" ] || {
    echo "FAIL prerequisites: $root/node_modules is missing; run \`bun install\` at the checkout's root first" >&2
    exit 1
  }
  export LEGION_E2E_REPO_ROOT="$root"
}

check_jj() {
  local jj=${LEGION_JJ_PATH:-jj} said
  said=$("$jj" --version 2>/dev/null) || fail "$jj --version failed, so this run cannot tell its jj is 0.38 or later"
  [[ "$said" =~ ^jj\ ([0-9]+)\.([0-9]+)\.[0-9]+ ]] ||
    fail "$jj --version printed '${said%%$'\n'*}', which names no release, so this run cannot tell its jj is 0.38 or later"
  ((BASH_REMATCH[1] > 0 || BASH_REMATCH[2] >= 38)) ||
    fail "$jj is jj ${BASH_REMATCH[1]}.${BASH_REMATCH[2]}, below 0.38, the oldest jj the daemon's boot starts with"
}

# runfile PATH prints PATH as a file this run can open: a Bazel test names its declared files by
# their runfiles path, relative to TEST_SRCDIR; an absolute path, or any path outside Bazel, as given.
runfile() {
  case $1 in
    /*) printf '%s\n' "$1" ;;
    *) printf '%s\n' "${TEST_SRCDIR:+$TEST_SRCDIR/}$1" ;;
  esac
}

key_leaks() {
  local -
  set +x
  local key needle
  key=$(<"$1") || return 1
  [ -n "$key" ] || return 1
  needle=${key:0:8}
  [[ ! "$key" =~ ^[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+$ ]] || needle=${key%%.*}
  { grep -rFoa -f <(printf '%s\n' "$needle") "$2" || true; } | wc -l
}

nats_version=v2.15.4
nats_envoy=$root/packages/envoy

proof_label=''
evidence=''
work=''
driver=''
nats_pid=''
port_nats=''
check=setup
started=''
check_started=''

begin() { check=$1; check_started=$SECONDS; echo "== $check"; }
note() { echo "   $*"; }
pass() { echo "ok $check ($((SECONDS - check_started))s)"; }
refuse() { echo "FAIL $check: $*" >&2; exit 2; }
fail() { echo "FAIL $check: $*" >&2; exit 1; }

build_daemon_driver() {
  local ldflags=() race=()
  [ -z "${2:-}" ] || ldflags=(-ldflags "-X github.com/sjawhar/legion/daemon/internal/api.contractOrder=$2")
  [ "${LEGION_E2E_RACE:-}" != 1 ] || race=(-race)
  go -C "$root/packages/daemon" test -c -tags e2e "${race[@]}" "${ldflags[@]}" -o "$1" ./internal/daemon
}

# fetch_head_and_main fetches the history of HEAD and of main into root with no blobs, unshallowing
# a shallow clone (CI's checkout): a merge order (scripts/daemon-contract-order.sh --stamp) and a
# merge base with main read both. It answers the fetch's status, and its caller says what the
# failure stops. owner-steps-client.sh, stale-plugin-background.sh,
# stale-plugin-background-controls.sh and stale-plugin-background-limit-controls.sh call it.
fetch_head_and_main() {
  local fetch=(git -C "$root" fetch --quiet --no-tags --filter=blob:none)
  if [ "$(git -C "$root" rev-parse --is-shallow-repository)" = true ]; then
    fetch+=(--unshallow origin "$(git -C "$root" rev-parse HEAD)" refs/heads/main:refs/remotes/origin/main)
  else
    fetch+=(origin refs/heads/main:refs/remotes/origin/main)
  fi
  "${fetch[@]}"
}

require_test_pg_dsn() {
  local db_host tool
  [ -n "${LEGION_TEST_PG_DSN:+set}" ] ||
    refuse "LEGION_TEST_PG_DSN is required: it names the PostgreSQL the daemon migrates and runs on (postgres://<user>@<host>:<port>/<database>?sslmode=disable). This script starts no database."
  for tool in "$@"; do
    command -v "$tool" >/dev/null || fail "$tool is not on PATH"
  done
  unset PGHOSTADDR PGSERVICE PGSERVICEFILE
  require_loopback_env db_host LEGION_TEST_PG_DSN "this run creates and drops a database there" ||
    refuse "$db_host"
}

start_nats_broker() {
  mkdir -p "$work/nats-store"
  : >"$evidence/nats.log"
  : >"$evidence/daemon.log"
  local loopbackhost=${LEGION_E2E_LOOPBACKHOST:-}
  [ -z "$loopbackhost" ] || loopbackhost=$(runfile "$loopbackhost")
  claim_nats_host "$work/bin" "$loopbackhost" || fail "no loopback address could be claimed for the nats-server (above)"
  "$nats_bin" -js -a "$nats_host" -p -1 -sd "$work/nats-store" >>"$evidence/nats.log" 2>&1 &
  nats_pid=$!
  for _ in $(seq 1 120); do
    grep -q 'Server is ready' "$evidence/nats.log" && break
    kill -0 "$nats_pid" 2>/dev/null || fail "the nats-server exited at startup; see $evidence/nats.log"
    sleep 0.5
  done
  grep -q 'Server is ready' "$evidence/nats.log" || fail "the nats-server was not ready within 60s; see $evidence/nats.log"
  port_nats=$(awk -F: '/Listening for client connections on/ {print $NF; exit}' "$evidence/nats.log")
  [ -n "$port_nats" ] || fail "the nats-server logged no client port; see $evidence/nats.log"
  note "JetStream on nats://$nats_host:$port_nats, store $work/nats-store, log $evidence/nats.log"
}

cleanup() {
  local status=$? verdict_status=0
  if [ -n "$nats_pid" ] && kill -0 "$nats_pid" 2>/dev/null; then
    kill -TERM "$nats_pid" 2>/dev/null || true
    wait "$nats_pid" 2>/dev/null || true
  fi
  release_nats_host
  rm -rf "$work"
  { (run_verdict "$status" \
    "$proof_label e2e: PASS in $((SECONDS - started))s (evidence: $evidence)" \
    "$proof_label e2e: FAIL at $check after $((SECONDS - started))s (evidence: $evidence)") 2>&3 ||
    verdict_status=$?; } 3>&2 2>/dev/null
  transcript_close
  exit "$verdict_status"
}

live_daemon_proof() {
  local slug=$2 test_name=$3 timeout=${5:-20m} handed=${6:-} stamp=${7:-} nats_bin missing
  if [ -n "${LEGION_E2E_DRIVER:-}" ]; then
    [ -n "$handed" ] || handed=$(runfile "$LEGION_E2E_DRIVER")
    # A driver Bazel built names no directory of this tree in its compiled paths, so the run names
    # the checkout it reads (LEGION_E2E_CHECKOUT_ROOT, live_agent_proof_test.go's proofCheckoutRoot).
    export LEGION_E2E_CHECKOUT_ROOT="${LEGION_E2E_CHECKOUT_ROOT:-$root}"
  fi
  proof_label=$1
  evidence=${4:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-$slug-evidence.XXXXXXXX")}
  mkdir -p "$evidence"
  transcript_to "$evidence/transcript.log"
  started=$SECONDS
  check_started=$SECONDS
  trap cleanup EXIT

  work=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-$slug.$$.XXXXXXXX")
  driver=${handed:-$work/$slug.test}

  begin prerequisites
  if [ -n "$handed" ] && [ -n "${LEGION_E2E_NATS_BIN:-}" ] && [ -n "${LEGION_E2E_LOOPBACKHOST:-}" ]; then
    require_test_pg_dsn awk python3
    note "store LEGION_TEST_PG_DSN (set; not printed); the driver, the nats-server and loopbackhost are handed, so this run builds no Go program"
  else
    require_test_pg_dsn go awk python3
    note "go $(go version | awk '{print $3}'), store LEGION_TEST_PG_DSN (set; not printed)"
  fi
  require_nats_server
  pass

  begin broker
  start_nats_broker
  pass

  begin driver
  if [ -z "$handed" ]; then
    build_daemon_driver "$driver" "$stamp" || fail "the driver did not build"
    if [ -n "$stamp" ]; then
      note "built $(basename "$driver") from $root/packages/daemon with -tags e2e and the merge order $stamp"
    else
      note "built $(basename "$driver") from $root/packages/daemon with -tags e2e"
    fi
  else
    note "the caller built $driver with -tags e2e and handed it over; this check builds nothing"
  fi
  if [ -n "${driver_timeout_flag:-}" ]; then
    timeout=$("$driver" -test.count=1 "$driver_timeout_flag") || fail "the driver did not print its deadline ($driver_timeout_flag)"
    note "the driver's $driver_timeout_flag gives the deadline $timeout"
  fi
  pass

  begin proof
  LEGION_E2E_NATS_URL="nats://$nats_host:$port_nats" \
    LEGION_E2E_DAEMON_LOG="$evidence/daemon.log" \
    TMPDIR="$work" \
    "$driver" -test.count=1 -test.timeout="$timeout" -test.v \
    -test.run "^$test_name\$" 2>&1 | tee "$evidence/proof.log" ||
    fail "the proof's driver failed; see $evidence/proof.log and $evidence/daemon.log"
  missing=$(go_tests_passed "$evidence/proof.log" "$test_name") ||
    fail "the proof's driver printed no --- PASS line for $missing: it skipped, or -test.run matched no test; see $evidence/proof.log"
  pass
  run_end
}
