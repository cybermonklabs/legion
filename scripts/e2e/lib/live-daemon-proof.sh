# shellcheck shell=bash disable=SC2154 # root is the caller's (see the header)
# The run a whole-daemon live proof makes around its driver: every entry script that sources
# this file differs from the others only in what its driver proves, so each is this run;
# merged-root-waits.sh and no-required-checks.sh have gone with the daemon's merge and its read of
# a base branch's required checks. Sourced by the entry script, never run. The entry script sets
# `set -euo pipefail` and
# root, the checkout it sources this file from, and calls live_daemon_proof as its last command.
# approved-version-news.sh makes this run too, but not as its last command: it calls
# live_daemon_proof in a subshell of its own, with root set there to the tree the driver is built
# from (its checkout, or a scratch tree of a base commit), and reads the subshell's status and the
# driver's proof.log afterwards, to count the proof's checks and judge its negative control. In a
# run of both parts it hands each part's run the driver its plan check built (DRIVER).
# busy-relaunch-delivery.sh's negative control also calls it in a subshell of its own, whose root
# is a `git archive` of the base commit, so this run's EXIT trap is that subshell's and the script
# goes on to read the run's proof.log.
#
# live_daemon_proof LABEL SLUG TEST EVIDENCE [TIMEOUT [DRIVER [STAMP]]] runs four checks, each
# printing `== <check>`, what it observed and `ok <check> (<s>s)`; the first that fails prints
# `FAIL <check>: <why>` and ends the run non-zero. Exit 2 is an input of the caller's the run
# refuses. Exit 1 is every other failure.
# prerequisites wants LEGION_TEST_PG_DSN, the PostgreSQL the daemon migrates and runs on, which
# nothing here starts or prints, go, awk and python3, the libpq lib/loopback-dsn.py loads
# (require_test_pg_dsn, given the tools), and a nats-server: LEGION_E2E_NATS_BIN's, or nats_version
# put in place for the run (require_nats_server): the default v2.15.4 built from packages/envoy,
# another release fetched from the nats-server row of .github/ci-tools.yaml and held to its
# sha256; lib/live-rig.sh's run makes those two
# checks through the same two helpers. It refuses two inputs with exit 2, before the driver is built and
# before the broker starts: a LEGION_TEST_PG_DSN that is unset, and one whose host is not
# loopback, which lib/loopback-dsn.sh's require_loopback_dsn reads. Exit 2 covers one fault of the
# host as well: lib/loopback-dsn.py refuses every DSN where this machine has no libpq, the parser
# it asks which host a DSN names, and this file answers that refusal as it answers the other two.
# The refusal line tells that case apart, and names libpq and the package to install. The status
# does not: the helper answers every refusal with one status, so a status of its own here would
# need this file to read the helper's wording, or to ask for libpq a second time. broker starts
# that nats-server with JetStream on a port the kernel picks, on a loopback address the run claims
# (packages/envoy/scripts/lib/nats-host.sh; 127.0.0.1 off Linux). driver builds the daemon package's
# `-tags e2e` test binary (build_daemon_driver), unless the caller hands it DRIVER, a binary it
# built that way before the run: the check then notes DRIVER and builds nothing. proof runs the
# one test TEST against them and holds that it passed: the driver exits 0 and prints its own
# `--- PASS: TEST (` line, which go_tests_passed (lib/go-tests-passed.sh) reads, since a driver
# that skipped, or whose -test.run matched no test, exits 0 too. It runs under the test binary's
# own deadline TIMEOUT (a Go duration; 20m when the caller gives none, or gives it empty):
# approved-version-news.sh's part two runs real model sessions for longer than that. A caller that
# sets driver_timeout_flag before the call has the driver check ask the driver instead, once it is
# built or handed over: the check runs DRIVER with that one flag and takes what it prints as
# TIMEOUT, and fails when the driver exits non-zero (check-states.sh's -states.bound). The driver
# check builds with STAMP when the caller gives one
# (build_daemon_driver's second argument); a handed DRIVER uses its caller's stamp.
# A Bazel target (scripts/e2e/lib/proofs.bzl) hands the run what it would otherwise build:
# LEGION_E2E_DRIVER, the daemon package's `-tags e2e` test binary, stands for DRIVER where the
# caller gives none; LEGION_E2E_NATS_BIN names the nats-server; LEGION_E2E_LOOPBACKHOST names the
# loopbackhost claim_nats_host runs. Each may be a runfiles path (rlocationpath), which the run reads
# under TEST_SRCDIR (runfile). A run handed all three builds no Go program, so it needs no go.
#
# SLUG names the run's own files: the work directory legion-e2e-SLUG.<pid>.* under TMPDIR (or /tmp
# when it is unset), which holds the broker's store and the driver binary SLUG.test, where the
# driver check builds one, and is removed on any exit, and the evidence directory
# legion-e2e-SLUG-evidence.* beside it when EVIDENCE, the directory the caller named, is empty.
# The evidence directory is kept and printed; it holds the transcript (lib/transcript.sh), the
# nats-server's log, the daemon's own, which the driver writes through LEGION_E2E_DAEMON_LOG, and
# the driver's output. On any exit the nats-server is stopped and its address is released.
# The run prints `LABEL e2e: PASS in <n>s (evidence: <dir>)` only when live_daemon_proof reached
# its own last statement and the shell exits 0. Every other exit prints `LABEL e2e: FAIL at <check>
# after <n>s (evidence: <dir>)` on stderr. lib/run-verdict.sh holds that rule and its reason: bash
# runs the EXIT trap with status 0 when a signal (TERM, INT or HUP) ends the shell, so the status
# alone would read such a run as a pass. A run that ended before its last check with status 0
# says so on the line before its FAIL line, and exits 1, or with the signal's status when a signal
# ended it. The PASS or FAIL line is the run's last: cleanup then waits until the transcript's tee
# has written it and every line before it (lib/transcript.sh's transcript_close) before the shell
# exits, so a caller that makes the run in a subshell, or in a shell of its own as
# plan-guidance.sh makes its control, prints its own next line after all of the run's. A run that
# a signal ended does not wait (transcript_close says why), so there the caller's next line can
# come before the run's last lines. bash's report of a job that HUP or TERM ended (it writes none
# for INT), such as the `Hangup` line a group HUP leaves for the proof's pipeline or the
# `Terminated` line a group TERM leaves for the driver check's build, never follows the PASS or
# FAIL line: cleanup's one wait after that line, its wait for the verdict, reports to /dev/null.

# shellcheck source-path=SCRIPTDIR source=transcript.sh
. "$root/scripts/e2e/lib/transcript.sh"
# lib/run-verdict.sh holds the end mark live_daemon_proof's last statement sets (run_end) and the
# last line cleanup prints from it (run_verdict).
# shellcheck source-path=SCRIPTDIR source=run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"
# lib/loopback-dsn.sh holds require_loopback_dsn, the guard prerequisites reads LEGION_TEST_PG_DSN
# with, through require_loopback_env. It needs nothing of this file's.
# shellcheck source-path=SCRIPTDIR source=loopback-dsn.sh
. "$root/scripts/e2e/lib/loopback-dsn.sh"
# lib/go-tests-passed.sh holds go_tests_passed, which proof reads the driver's own `--- PASS` line
# with. It needs nothing of this file's.
# shellcheck source-path=SCRIPTDIR source=go-tests-passed.sh
. "$root/scripts/e2e/lib/go-tests-passed.sh"
# packages/envoy/scripts/lib/nats-host.sh claims the loopback address the broker listens on. It is
# sourced here, while root is this checkout: busy-relaunch-delivery.sh's negative control calls
# live_daemon_proof with root at a base tree that may have no such file, and claim_nats_host builds
# from the checkout the file is in.
# shellcheck source-path=SCRIPTDIR source=../../../packages/envoy/scripts/lib/nats-host.sh
. "$root/packages/envoy/scripts/lib/nats-host.sh"
# lib/nats-server.sh holds build_nats_server and fetch_nats_release, which require_nats_server
# puts the nats-server in place with. It needs nothing of this file's.
# shellcheck source-path=SCRIPTDIR source=nats-server.sh
. "$root/scripts/e2e/lib/nats-server.sh"

# require_dispatch_cli refuses a host where the proof's driver could not run the `dispatch` CLI,
# with exit 1 and a FAIL line of its own, before the run builds or starts anything: that CLI is
# this checkout's (packages/envoy-client/bin/dispatch.ts), which runs under bun out of the
# checkout's node_modules. It then exports LEGION_E2E_REPO_ROOT, the checkout the driver builds
# Dispatch from and runs the CLI out of, which the driver binary needs because it runs from the
# directory the caller ran the entry script in, not the package's. An entry script whose driver
# drives the CLI calls it after sourcing this file and before live_daemon_proof, so the refusal
# comes before the run's own checks.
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

# check_jj fails the run unless the jj the daemon runs is 0.38 or later: LEGION_JJ_PATH where it is
# set, which the daemon reads first (packages/daemon/internal/daemon/tools.go, toolEnv), and the jj
# on PATH otherwise. approved-version-news.sh calls it in its arguments check: each of its runs
# boots the whole daemon over the tmux runtime with a project, and its boot refuses a jj older than
# that (tools.go, minimumJJ), deep inside a driver the run has built by then. The release is read
# as the daemon reads it: `jj <major>.<minor>.<patch>` opening the first line of `jj --version`, a
# build's suffix after it ignored.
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

# key_leaks KEY_FILE EVIDENCE prints how many times the key in the file KEY_FILE, or a part of it,
# occurs in the evidence directory EVIDENCE, and prints nothing of the key: grep reads what it
# looks for from a pipe, and only the count of matches leaves it. approved-version-news.sh calls it
# in its key-leak check, once its runs ended. It looks for
# the key's first 8 characters, or, where the key is a JWT (three base64url parts joined by dots),
# for its header, the part before its first dot: a JWT's first 8 characters are those of every JWT
# whose header names its algorithm first, so they would count any token the evidence holds. The
# key stands in a variable of this function alone, which turns the shell's xtrace off for itself
# (`local -`) before it reads the file, so a run under `bash -x` writes no part of the key into
# its transcript. It fails, and prints no count, where the key file cannot be read or holds
# nothing: its caller runs it in a command substitution, where bash clears -e, so a read that
# failed would otherwise count the empty key's no characters and pass the check.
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

# The nats-server the run builds when the caller names none: v2.15.4, the version
# packages/envoy/go.mod pins and the clustered hub runs. The daemon refuses a nats-server below
# v2.11.12, v2.12.4 or v2.14.0 (packages/envoy/natsversion). It is the pin of this checkout's
# packages/envoy, named here while root is this checkout: a caller may set root to a base tree,
# whose go.mod can pin another version. A caller may also set nats_version to another release it
# needs, which must then be the release the nats-server row of .github/ci-tools.yaml pins;
# nats_pin keeps this file's own, which alone require_nats_server holds to packages/envoy's pin.
nats_version=v2.15.4
nats_pin=$nats_version
nats_envoy=$root/packages/envoy

# The run's state, global rather than live_daemon_proof's own because cleanup reads it from the
# EXIT trap, after live_daemon_proof has returned.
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
# refuse is for an input of the caller's (exit 2); fail is for the box the run is on, or a step
# that did not hold (exit 1).
refuse() { echo "FAIL $check: $*" >&2; exit 2; }
fail() { echo "FAIL $check: $*" >&2; exit 1; }

# build_daemon_driver OUT [STAMP] builds every proof's driver, the daemon package's `-tags e2e`
# test binary, from root's packages/daemon into OUT. The driver check builds with it, and so does
# a caller that builds the driver before the run and hands it over as DRIVER. STAMP, when given
# and not empty, is the merge order `scripts/daemon-contract-order.sh --stamp` printed, which the
# build writes into the binary (`-X` of api.contractOrder). Cross-tree proofs need this order
# because the paired release's contract numbers follow main's merge order, not entry id order.
# LEGION_E2E_RACE=1 enables the race detector for this driver without changing other builds.
build_daemon_driver() {
  local ldflags=() race=()
  [ -z "${2:-}" ] || ldflags=(-ldflags "-X github.com/sjawhar/legion/daemon/internal/api.contractOrder=$2")
  [ "${LEGION_E2E_RACE:-}" != 1 ] || race=(-race)
  go -C "$root/packages/daemon" test -c -tags e2e "${race[@]}" "${ldflags[@]}" -o "$1" ./internal/daemon
}

# require_test_pg_dsn TOOL... is the store's part of the prerequisites both runs make,
# live_daemon_proof's and lib/live-rig.sh's live_rig_proof, in the order both made it: it refuses,
# through refuse (exit 2), a LEGION_TEST_PG_DSN that is unset; fails (exit 1) for each TOOL, the
# caller's own list, that is not on PATH; and then refuses a LEGION_TEST_PG_DSN whose host is not
# loopback (lib/loopback-dsn.sh's require_loopback_env). The loopback guard runs
# lib/loopback-dsn.py, so each caller's TOOLs name python3.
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

# require_nats_server is the nats-server's part of the prerequisites both runs make: it sets the
# caller's nats_bin to LEGION_E2E_NATS_BIN, or, when that names none, to nats_version put into the
# run's own $work/bin: built at nats_envoy's pin (build_nats_server) where nats_version is
# nats_pin, else the release the nats-server row of .github/ci-tools.yaml pins, refused where that
# is not nats_version (fetch_nats_release). It fails (exit 1) when it can put none in place or
# nats_bin names no executable, and notes the server's version.
require_nats_server() {
  nats_bin=${LEGION_E2E_NATS_BIN:-}
  # Controls can start their broker before live_daemon_proof runs.
  case $nats_bin in
    ''|/*) ;;
    *) nats_bin=${TEST_SRCDIR:+$TEST_SRCDIR/}$nats_bin ;;
  esac
  if [ -z "$nats_bin" ]; then
    note "LEGION_E2E_NATS_BIN names none; putting nats-server $nats_version into $work/bin"
    nats_bin=$work/bin/nats-server
    if [ "$nats_version" = "$nats_pin" ]; then
      build_nats_server "$nats_envoy" "$nats_version" "$nats_bin" ||
        fail "could not build nats-server $nats_version; name a binary in LEGION_E2E_NATS_BIN instead"
    else
      fetch_nats_release "$nats_version" "$nats_bin" ||
        fail "could not fetch nats-server $nats_version; name a binary in LEGION_E2E_NATS_BIN instead"
    fi
  fi
  [ -x "$nats_bin" ] || fail "no executable nats-server at $nats_bin"
  note "nats-server $("$nats_bin" --version)"
}

# start_nats_broker keeps its pid and port in the run's state for cleanup and the driver.
start_nats_broker() {
  mkdir -p "$work/nats-store"
  # Both logs are this run's, whatever an evidence directory a caller named already holds: the port
  # below is read back out of the broker's.
  : >"$evidence/nats.log"
  : >"$evidence/daemon.log"
  # The port is the kernel's own pick (`-p -1`), read back from the line the server logs once it is
  # listening: the server binds it before anything else can take it, which no free-port pick can
  # promise, and a pod with no `ss` runs the proof all the same. The address is the run's own
  # (claim_nats_host), so no client of another stack on this machine reaches the server.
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
  # run_verdict prints the run's last line and ends the shell it runs in, here a subshell of its
  # own, so that this shell can then wait until the transcript's tee has written that line and
  # every one before it (transcript_close), and exit with run_verdict's status. bash writes its
  # report of a job that HUP or TERM ended (a HUP's `Hangup` line, a foreground job's `Terminated`
  # line; never one for INT) on its stderr at the end of the wait that reaps the job. A group HUP
  # can leave the proof's pipeline, and a group TERM the driver check's build, unreaped until the
  # wait for this subshell reaps it, and that wait ends after the verdict line. So this shell's
  # stderr is /dev/null for that wait, and the subshell writes the verdict to the run's stderr
  # through fd 3.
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
    # The `legion` a target hands the driver (buildProofLegion), which the driver opens by path.
    if [ -n "${LEGION_E2E_LEGION_BINARY:-}" ]; then
      LEGION_E2E_LEGION_BINARY=$(runfile "$LEGION_E2E_LEGION_BINARY")
      export LEGION_E2E_LEGION_BINARY
    fi
    if [ -n "${LEGION_E2E_PI_ENVOY:-}" ]; then
      LEGION_E2E_PI_ENVOY=$(runfile "$LEGION_E2E_PI_ENVOY")
      LEGION_E2E_PI_LEGION=$(runfile "${LEGION_E2E_PI_LEGION:?}")
      export LEGION_E2E_PI_ENVOY LEGION_E2E_PI_LEGION
    fi
  fi
  proof_label=$1
  evidence=${4:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-$slug-evidence.XXXXXXXX")}
  mkdir -p "$evidence"
  transcript_to "$evidence/transcript.log"
  # The trap is set as soon as the transcript is, so a run that ends at any later command, the
  # mktemp below included, prints its FAIL line and waits for the transcript (cleanup).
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
  # The build is the branch a test that holds takes: a signal that ends the shell in the build
  # leaves the EXIT trap that test's status 0, as in any other check, so the last line says the
  # run stopped before its end (lib/run-verdict.sh).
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
    # -test.count=1 comes first, as in the proof's own start below, so the word after the driver's
    # name is no file a `source` could read (lib/source-scan.ts); the driver parses it and then
    # exits at the caller's flag, before any test runs.
    timeout=$("$driver" -test.count=1 "$driver_timeout_flag") || fail "the driver did not print its deadline ($driver_timeout_flag)"
    note "the driver's $driver_timeout_flag gives the deadline $timeout"
  fi
  pass

  begin proof
  # The driver's steps print their own `== <name>` / `ok <name>` pair between this check's, so the
  # run's checks and the proof's read alike. The daemon's own log goes to the evidence directory
  # rather than into them.
  LEGION_E2E_NATS_URL="nats://$nats_host:$port_nats" \
    LEGION_E2E_DAEMON_LOG="$evidence/daemon.log" \
    TMPDIR="$work" \
    "$driver" -test.count=1 -test.timeout="$timeout" -test.v \
    -test.run "^$test_name\$" 2>&1 | tee "$evidence/proof.log" ||
    fail "the proof's driver failed; see $evidence/proof.log and $evidence/daemon.log"
  # A driver that skipped, or whose -test.run matched nothing, exits 0 having proved nothing.
  missing=$(go_tests_passed "$evidence/proof.log" "$test_name") ||
    fail "the proof's driver printed no --- PASS line for $missing: it skipped, or -test.run matched no test; see $evidence/proof.log"
  pass
  run_end
}
