# shellcheck shell=bash disable=SC2154 # root is the caller's (see the header)
# The helpers lib/live-rig.sh's run takes, for the live proofs on the daemon's rig
# (packages/daemon/internal/daemon/RIG.md). Sourced, never run: lib/live-rig.sh sources it, after
# its caller set `set -euo pipefail` and root, the checkout. The whole-daemon live proofs that once
# made a run of this file's own (live_daemon_proof) are Go tests now, which ci.yaml's daemon-live
# job runs by name (.dispatch/architecture/daemon.md), so this file holds what lib/live-rig.sh's
# run took from it: the check helpers (begin, note, pass, refuse, fail) over the run's state, the driver's build
# (build_daemon_driver), the store's and the nats-server's prerequisites (require_test_pg_dsn,
# require_nats_server), the nats-server pin (nats_version), and the four libraries below.

# shellcheck source-path=SCRIPTDIR source=transcript.sh
. "$root/scripts/e2e/lib/transcript.sh"
# lib/run-verdict.sh holds the end mark a run's last statement sets (run_end) and the last line its
# EXIT trap prints from it (run_verdict).
# shellcheck source-path=SCRIPTDIR source=run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"
# lib/loopback-dsn.sh holds require_loopback_dsn, the guard require_test_pg_dsn reads
# LEGION_TEST_PG_DSN with, through require_loopback_env. It needs nothing of this file's.
# shellcheck source-path=SCRIPTDIR source=loopback-dsn.sh
. "$root/scripts/e2e/lib/loopback-dsn.sh"
# lib/go-tests-passed.sh holds go_tests_passed, which a run reads the driver's own `--- PASS` line
# with. It needs nothing of this file's.
# shellcheck source-path=SCRIPTDIR source=go-tests-passed.sh
. "$root/scripts/e2e/lib/go-tests-passed.sh"

# The nats-server the run installs when the caller names none: v2.15.1, the version
# packages/envoy/go.mod pins and the VM hub runs. The daemon refuses a nats-server below v2.11.12,
# v2.12.4 or v2.14.0 (packages/envoy/natsversion).
nats_version=v2.15.1

# The run's state, global because the caller's EXIT trap reads it after its run has returned.
# lib/live-rig.sh alone sets and reads the first four.
# shellcheck disable=SC2034
proof_label='' evidence='' driver='' started=''
work=''
check=setup
check_started=''

begin() { check=$1; check_started=$SECONDS; echo "== $check"; }
note() { echo "   $*"; }
pass() { echo "ok $check ($((SECONDS - check_started))s)"; }
# refuse is for an input of the caller's (exit 2); fail is for the box the run is on, or a step
# that did not hold (exit 1).
refuse() { echo "FAIL $check: $*" >&2; exit 2; }
fail() { echo "FAIL $check: $*" >&2; exit 1; }

# build_daemon_driver OUT builds a proof's driver, the daemon package's `-tags e2e` test binary,
# from root's packages/daemon into OUT.
build_daemon_driver() {
  go -C "$root/packages/daemon" test -c -tags e2e -o "$1" ./internal/daemon
}

# require_test_pg_dsn TOOL... is the store's part of a run's prerequisites: it refuses, through
# refuse (exit 2), a LEGION_TEST_PG_DSN that is unset; fails (exit 1) for each TOOL, the caller's own
# list, that is not on PATH; and then refuses a LEGION_TEST_PG_DSN whose host is not loopback
# (lib/loopback-dsn.sh's require_loopback_env). The loopback guard runs lib/loopback-dsn.py, so each
# caller's TOOLs name python3.
require_test_pg_dsn() {
  local db_host tool
  [ -n "${LEGION_TEST_PG_DSN:+set}" ] ||
    refuse "LEGION_TEST_PG_DSN is required: it names the PostgreSQL the daemon migrates and runs on (postgres://<user>@<host>:<port>/<database>?sslmode=disable). This script starts no database."
  for tool in "$@"; do
    command -v "$tool" >/dev/null || fail "$tool is not on PATH"
  done
  # require_loopback_dsn in lib/loopback-dsn.sh says why a caller of the loopback guard clears
  # these three, and why the call comes after the tool check above. The call names the variable
  # and not its value (require_loopback_env), so a run under `bash -x` traces no DSN.
  unset PGHOSTADDR PGSERVICE PGSERVICEFILE
  require_loopback_env db_host LEGION_TEST_PG_DSN "this run creates and drops a database there" ||
    refuse "$db_host"
}

# require_nats_server is the nats-server's part of a run's prerequisites: it sets the caller's
# nats_bin to LEGION_E2E_NATS_BIN, or to nats_version installed with `go install` into the run's
# own GOBIN ($work/bin) when that names none, fails (exit 1) when it can install none or nats_bin
# names no executable, and notes the server's version.
require_nats_server() {
  nats_bin=${LEGION_E2E_NATS_BIN:-}
  if [ -z "$nats_bin" ]; then
    note "LEGION_E2E_NATS_BIN names none; installing nats-server $nats_version into this run's own GOBIN"
    # The toolchain's own go, under its own GOROOT. mise's go shim replaces a caller's GOBIN when
    # go.set_gobin is true, and, on mise before 2026.9.0, in any shell `mise activate` set up.
    # Separately, an activated shell exports mise's Go's GOROOT, whose compiler a newer toolchain's
    # go refuses.
    local goroot
    goroot=$(go env GOROOT) || fail "go env GOROOT failed"
    GOBIN="$work/bin" GOROOT=$goroot "$goroot/bin/go" install "github.com/nats-io/nats-server/v2@$nats_version" ||
      fail "could not install nats-server $nats_version; name a binary in LEGION_E2E_NATS_BIN instead"
    nats_bin=$work/bin/nats-server
  fi
  [ -x "$nats_bin" ] || fail "no executable nats-server at $nats_bin"
  note "nats-server $("$nats_bin" --version)"
}
