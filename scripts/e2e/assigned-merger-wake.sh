#!/usr/bin/env bash
# The live proof that a merger assigned to its issue's current merging entry still receives each
# message it is owed after its pod is released, while a new version of its tree's approved spec
# waits for a person, and that the same closed design gate still holds work that has not started.
# It runs one Go test, TestAssignedMergerWakeLive
# (packages/daemon/internal/daemon/assigned_merger_wake_live_test.go), on the idle rig
# (idle_rig_test.go): a real daemon over a real PostgreSQL and a real nats-server, the real Envoy
# listener built from packages/envoy, real jj, and one real `legion launcher` per role with
# scripted agents. The test seeds two issues of one tree in merging, each with a merger assigned to
# its current merging entry, lets the idle tick release both pods, and closes the tree's design
# gate with a new spec version. It sends a merge-queue removal to the first merger and a CI
# settlement to the second through the daemon's intake, and holds that each merger's resumed
# session receives its message once while the gate stays closed and neither issue leaves merging.
# In the same window it queues an unstarted member's first phase and a merger's start into
# merging, and holds that the executor records each one's design-gate wait and launches neither.
#
#   LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     bash scripts/e2e/assigned-merger-wake.sh [--controls]
#
# With no argument the run tests the checkout the script is in. It prints the checkout's commit,
# every line the test logs from its own file (the commit, each assignment, release, gate, event,
# recorded wait and assertion, and a failure), then one check per assertion below. It passes only
# when `go test` exited 0, its output holds the test's own `--- PASS: TestAssignedMergerWakeLive`
# line, and the test logged every assertion:
#
#   removal-delivered     the first merger's resumed session received the removal once
#   settlement-delivered  the second merger's resumed session received the settlement once
#   first-phase-held      the unstarted member's first phase recorded its design-gate wait and
#                         launched nothing
#   merger-start-held     the merger's start into merging recorded its design-gate wait and
#                         launched nothing
#   gate-stayed-closed    after each delivery and after the two held starts, the gate still
#                         waited on the new version and both issues stood in merging
#
# --controls runs only the two live negative controls. For each, the tree of the checkout's HEAD
# is taken with `git archive` into the run's work directory, so a control tests the committed tree
# and never an uncommitted edit; one patch of scripts/e2e/assigned-merger-wake/ is applied there,
# and the same test runs in that tree:
#
#   held-message-gate  held-message-gate.patch restores the design-gate check deliverHeld made
#                      before it woke any released merger: the test must fail waiting for the
#                      removal to reach its merger
#   start-row-gate     start-row-gate.patch restores the design-gate check designGateHoldsStart
#                      made for every merger start: the removal must still arrive, and the test
#                      must fail waiting for the settlement to reach its merger
#
# A control counts only when the test logged both events and then failed on that line. A patch
# that does not apply, a tree that does not build, a skip, a failure before the events or on
# another line, and the test binary's own timeout are each a setup failure, and the run fails.
# --controls refuses to start while either patch is missing. first-phase-gate.patch, the third
# patch there, is the control of a unit case (TestUnstartedWorkStillWaitsForTheDesignGate's
# unstarted-first-phase), not of this script.
#
# LEGION_TEST_PG_DSN is required and must name a loopback host: the test creates and drops
# databases there, and lib/loopback-dsn.sh's require_loopback_env refuses any other host with exit
# 2 before the run builds anything. go, git, jj, python3 and grep must be on PATH, and tar for
# --controls. When both LEGION_TEST_NATS_URL and LEGION_TEST_NATS_MONITOR_URL are set, each must
# name 127.0.0.1 or [::1] with a port, and the test uses that server and empties its streams; one
# set without the other is refused. With neither set, the run starts a nats-server of its own with
# JetStream: LEGION_E2E_NATS_BIN's, or nats-server v2.15.3 installed with `go install` into the
# run's own GOBIN. The test's internal/testnats refuses a server older than 2.15.3, so this run
# refuses such a LEGION_E2E_NATS_BIN before it builds anything. The server listens on 127.0.0.1 at
# a client port and an HTTP monitoring port the kernel picks, the run exports both URLs as the two
# LEGION_TEST_NATS_* variables, and the server stops on any exit. No container starts.
#
# ASSIGNED_MERGER_WAKE_EVIDENCE_DIR (default a fresh directory under TMPDIR, kept and printed)
# keeps transcript.log, each `go test -v` output and the run's own server's nats.log. The work
# directory under TMPDIR, which holds that server's store and GOBIN and each control's tree, is
# removed after a pass and kept after a failure. The last line is the verdict, PASS only for a run
# that reached its end (lib/run-verdict.sh). Exit 0 is a pass, 2 a refused input, and 1 any other
# failure.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
started=$SECONDS
check=setup
test_name=TestAssignedMergerWakeLive
test_file=packages/daemon/internal/daemon/assigned_merger_wake_live_test.go
patches=$root/scripts/e2e/assigned-merger-wake
controls=(held-message-gate start-row-gate)
nats_version=v2.15.3
# Above the rig's setup and the driver's five-minute bound on each wait (assignedWakeLimit), so a
# message that never comes ends the run at the driver's own wait, not at the binary's deadline.
test_timeout=20m
# The prefix `go test -v` gives every line the test logs from its own file.
driver_line='^[[:blank:]]+assigned_merger_wake_live_test\.go:[0-9]+: '
# A lost delivery's line ends with the issue's outbox rows, or with why the driver read none.
removal_lost="timed out waiting for the removal to reach .+'s resumed merger session while the design gate is closed([;,] .+)?$"
settlement_lost="timed out waiting for the settlement to reach .+'s resumed merger session while the design gate is closed([;,] .+)?$"
removal_received="assertion: .+'s resumed merger session .+ received the removal once$"

begin() {
  check=$1
  echo "== $check"
}
note() { echo "   $*"; }
pass() { echo "ok $check"; }
fail() {
  echo "FAIL $check: $*" >&2
  exit 1
}
refuse() {
  echo "FAIL $check: $*" >&2
  exit 2
}

mode=candidate
while [ $# -gt 0 ]; do
  case "$1" in
    --controls)
      mode=controls
      shift
      ;;
    *) refuse "unknown argument '$1': run with no argument for the candidate, or with --controls" ;;
  esac
done

# shellcheck source-path=SCRIPTDIR source=lib/transcript.sh
. "$root/scripts/e2e/lib/transcript.sh"
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"
# shellcheck source-path=SCRIPTDIR source=lib/loopback-dsn.sh
. "$root/scripts/e2e/lib/loopback-dsn.sh"
# shellcheck source-path=SCRIPTDIR source=lib/report-port.sh
. "$root/scripts/e2e/lib/report-port.sh"

label="assigned merger wake e2e"
[ "$mode" = candidate ] || label+=" (controls)"
evidence=${ASSIGNED_MERGER_WAKE_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-assigned-merger-wake-evidence.XXXXXXXX")}
mkdir -p "$evidence"
transcript_to "$evidence/transcript.log"

work=''
nats_pid=''
cleanup() {
  local status=$? verdict_status=0
  trap - EXIT
  set +e
  if [ -n "$nats_pid" ] && kill -0 "$nats_pid" 2>/dev/null; then
    kill -TERM "$nats_pid"
    wait "$nats_pid" 2>/dev/null
  fi
  if [ -n "$work" ]; then
    if run_passed "$status"; then
      rm -rf -- "$work"
    else
      echo "the work directory is kept: $work" >&2
    fi
  fi
  # The verdict is printed from a subshell so this shell can then wait for the transcript's tee
  # to write it (transcript_close), as lib/live-daemon-proof.sh's cleanup does.
  { (run_verdict "$status" "$label: PASS in $((SECONDS - started))s (evidence: $evidence)" \
    "$label: FAIL at $check after $((SECONDS - started))s (evidence: $evidence)") 2>&3 ||
    verdict_status=$?; } 3>&2 2>/dev/null
  transcript_close
  exit "$verdict_status"
}
trap cleanup EXIT

# Read the variable by name so an invalid URL with credentials is not echoed under bash -x.
is_loopback_nats_url() {
  local -
  set +x
  local name=$1 scheme=$2 host='(127\.0\.0\.1|\[::1\])'
  [[ ${!name} =~ ^${scheme}://${host}:([1-9][0-9]{0,4})$ ]] && (( BASH_REMATCH[2] <= 65535 ))
}

# nats_release_taken SAID says whether SAID, what `nats-server --version` printed, names release
# 2.15.3 or later. A prerelease of 2.15.3 comes before that release, as internal/testnats reads it.
nats_release_taken() {
  [[ $1 =~ v([0-9]+)\.([0-9]+)\.([0-9]+)(-[^[:space:]]+)? ]] || return 1
  local release=$((10#${BASH_REMATCH[1]} * 1000000 + 10#${BASH_REMATCH[2]} * 1000 + 10#${BASH_REMATCH[3]}))
  [ "$release" -gt 2015003 ] || { [ "$release" -eq 2015003 ] && [ -z "${BASH_REMATCH[4]}" ]; }
}

# run_driver TREE LOG runs the test from TREE's packages/daemon, with the listener built from
# TREE's packages/envoy, writing `go test -v`'s output to LOG, and prints the test's result:
#   - PASS: its `--- PASS` line and a `go test` that exited 0;
#   - FAIL: its `--- FAIL` line and a `go test` that exited non-zero;
#   - SKIP: its `--- SKIP` line, since `go test` exits 0 for a test that was skipped;
#   - UNKNOWN: anything else, such as a build failure, a pattern that matched no test, a PASS line
#     beside a non-zero exit, or the binary's timeout, which prints no `---` line for the test.
run_driver() {
  local tree=$1 log=$2 status=0
  (
    cd "$tree/packages/daemon"
    LEGION_E2E_REPO_ROOT=$tree go test -v -count=1 -timeout "$test_timeout" \
      -run "^$test_name\$" ./internal/daemon/
  ) >"$log" 2>&1 || status=$?
  if grep -q -E -- "^--- SKIP: $test_name " "$log"; then
    echo SKIP
  elif [ "$status" -eq 0 ] && grep -q -E -- "^--- PASS: $test_name " "$log"; then
    echo PASS
  elif [ "$status" -ne 0 ] && grep -q -E -- "^--- FAIL: $test_name " "$log"; then
    echo FAIL
  else
    echo UNKNOWN
  fi
}

# driver_lines LOG [PATTERN] prints each line the test logged from its own file, or only those
# matching PATTERN after the file's prefix, its indent dropped.
driver_lines() {
  local line
  while IFS= read -r line; do
    note "${line#"${line%%[![:blank:]]*}"}"
  done < <(grep -E -- "$driver_line${2:-}" "$1" || true)
}

# expect_logged LOG CHECK COUNT PATTERN is the check CHECK: the test logged a line matching
# PATTERN, after its file's prefix, exactly COUNT times.
expect_logged() {
  local log=$1 count=$3 pattern=$4 found
  begin "$2"
  found=$(grep -c -E -- "$driver_line$pattern" "$log" || true)
  [ "$found" -eq "$count" ] ||
    fail "the test logged $found lines matching '$pattern', want $count; see $log"
  driver_lines "$log" "$pattern"
  pass
}

# run_control NAME LOST [ARRIVED] is the control NAME: the test, run in HEAD's tree with NAME.patch
# applied, logged both events, logged a line matching ARRIVED where one is given, and failed at a
# line matching LOST.
run_control() {
  local name=$1 lost=$2 arrived=${3:-} tree=$work/$1 log=$evidence/$1.log result
  local setup="setup failure, not a control result:"
  begin "$name"
  mkdir "$tree"
  git -C "$root" archive "$head" | tar -x -C "$tree" || fail "$setup could not take the tree of $head"
  # Keep git from finding the checkout above the tree when TMPDIR is inside it.
  GIT_CEILING_DIRECTORIES=$work git -C "$tree" apply -- "$patches/$name.patch" ||
    fail "$setup $name.patch does not apply to the tree of $head"
  note "the tree of $head with $name.patch applied: $tree"
  result=$(run_driver "$tree" "$log")
  driver_lines "$log"
  note "go test in that tree: $result ($log)"
  if grep -q -- '^panic: test timed out after ' "$log"; then
    fail "$setup the test binary reached its $test_timeout timeout; see $log"
  fi
  case "$result" in
    FAIL) ;;
    PASS) fail "the test passed with $name.patch applied, so this control does not show the change is needed" ;;
    *) fail "$setup the test reported $result; see $log" ;;
  esac
  if ! grep -q -E -- "${driver_line}event: merge-queue removal " "$log" ||
    ! grep -q -E -- "${driver_line}event: CI settlement " "$log"; then
    fail "$setup the test failed before it sent both events; see $log"
  fi
  if [ -n "$arrived" ]; then
    grep -q -E -- "$driver_line$arrived" "$log" ||
      fail "the test failed before the delivery this control leaves alone arrived; see $log"
  fi
  grep -q -E -- "$driver_line$lost" "$log" ||
    fail "the test failed, but not on the line '$lost'; see $log"
  pass
}

begin prerequisites
tools=(go git jj python3 grep)
[ "$mode" = candidate ] || tools+=(tar)
for tool in "${tools[@]}"; do
  command -v "$tool" >/dev/null || refuse "no $tool on PATH"
done
[ -n "${LEGION_TEST_PG_DSN:+set}" ] ||
  refuse "LEGION_TEST_PG_DSN is unset: it names the loopback PostgreSQL the test creates its databases on"
unset PGHOSTADDR PGSERVICE PGSERVICEFILE
db_host=''
require_loopback_env db_host LEGION_TEST_PG_DSN "this run creates and drops databases there" ||
  refuse "$db_host"
own_nats=false
case "${LEGION_TEST_NATS_URL:+set}:${LEGION_TEST_NATS_MONITOR_URL:+set}" in
  :)
    own_nats=true
    if [ -n "${LEGION_E2E_NATS_BIN:-}" ]; then
      [ -x "$LEGION_E2E_NATS_BIN" ] || refuse "LEGION_E2E_NATS_BIN names no executable: $LEGION_E2E_NATS_BIN"
      said=$("$LEGION_E2E_NATS_BIN" --version 2>&1) || refuse "$LEGION_E2E_NATS_BIN --version failed: $said"
      nats_release_taken "$said" ||
        refuse "LEGION_E2E_NATS_BIN is '$said', and the test's internal/testnats takes nats-server 2.15.3 or later"
    fi
    ;;
  set:set)
    is_loopback_nats_url LEGION_TEST_NATS_URL nats ||
      refuse "LEGION_TEST_NATS_URL must be nats://127.0.0.1:<port> or nats://[::1]:<port>"
    is_loopback_nats_url LEGION_TEST_NATS_MONITOR_URL http ||
      refuse "LEGION_TEST_NATS_MONITOR_URL must be http://127.0.0.1:<port> or http://[::1]:<port>"
    ;;
  *) refuse "set both LEGION_TEST_NATS_URL and LEGION_TEST_NATS_MONITOR_URL, or neither" ;;
esac
if [ "$mode" = controls ]; then
  for name in "${controls[@]}"; do
    [ -f "$patches/$name.patch" ] ||
      refuse "--controls needs scripts/e2e/assigned-merger-wake/$name.patch, and this checkout has none"
  done
fi
head=$(git -C "$root" rev-parse --verify 'HEAD^{commit}' 2>/dev/null) ||
  refuse "$root has no HEAD commit for this run to name"
grep -q "^func $test_name(" "$root/$test_file" || fail "$test_file has no $test_name"
note "commit $head"
if [ "$mode" = candidate ] && [ -n "$(git -C "$root" status --porcelain --untracked-files=no)" ]; then
  note "the working tree differs from $head, and the candidate run tests the working tree"
fi
note "PostgreSQL on $db_host; $(go version); $(jj --version); evidence $evidence"
pass

work=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-assigned-merger-wake.XXXXXXXX")

begin broker
if [ "$own_nats" = true ]; then
  nats_bin=${LEGION_E2E_NATS_BIN:-}
  if [ -z "$nats_bin" ]; then
    note "LEGION_E2E_NATS_BIN names none; installing nats-server $nats_version into $work/bin"
    # The toolchain's own go under its own GOROOT, as lib/live-daemon-proof.sh's
    # require_nats_server runs it: mise's go shim can replace a caller's GOBIN.
    goroot=$(go env GOROOT) || fail "go env GOROOT failed"
    mkdir -p "$work/bin"
    GOBIN="$work/bin" GOROOT=$goroot "$goroot/bin/go" install "github.com/nats-io/nats-server/v2@$nats_version" ||
      fail "could not install nats-server $nats_version; name a binary in LEGION_E2E_NATS_BIN instead"
    nats_bin=$work/bin/nats-server
  fi
  note "$("$nats_bin" --version 2>&1) at $nats_bin"
  # The log exists before the start, so the first read below never meets a missing file.
  : >"$evidence/nats.log"
  "$nats_bin" -js -a 127.0.0.1 -p -1 -m -1 -sd "$work/nats" >>"$evidence/nats.log" 2>&1 &
  nats_pid=$!
  for _ in {1..120}; do
    grep -q 'Server is ready' "$evidence/nats.log" && break
    kill -0 "$nats_pid" 2>/dev/null || fail "the nats-server exited at startup; see $evidence/nats.log"
    sleep 0.5
  done
  grep -q 'Server is ready' "$evidence/nats.log" || fail "the nats-server was not ready within 60s; see $evidence/nats.log"
  client_port='' monitor_port=''
  reported_port "$evidence/nats.log" 'Listening for client connections on [^ ]*:' client_port ||
    fail "the nats-server logged no client port; see $evidence/nats.log"
  reported_port "$evidence/nats.log" 'Starting http monitor on [^ ]*:' monitor_port ||
    fail "the nats-server logged no monitoring port; see $evidence/nats.log"
  export LEGION_TEST_NATS_URL=nats://127.0.0.1:$client_port
  export LEGION_TEST_NATS_MONITOR_URL=http://127.0.0.1:$monitor_port
  note "JetStream on $LEGION_TEST_NATS_URL, monitoring on $LEGION_TEST_NATS_MONITOR_URL, log $evidence/nats.log"
else
  note "the caller's JetStream on $LEGION_TEST_NATS_URL, monitoring on $LEGION_TEST_NATS_MONITOR_URL"
fi
pass

if [ "$mode" = controls ]; then
  run_control held-message-gate "$removal_lost"
  run_control start-row-gate "$settlement_lost" "$removal_received"
else
  begin candidate
  log=$evidence/candidate.log
  result=$(run_driver "$root" "$log")
  driver_lines "$log"
  note "go test in $root: $result ($log)"
  [ "$result" = PASS ] || fail "the test did not pass ($result); see $log"
  pass

  expect_logged "$log" removal-delivered 1 "$removal_received"
  expect_logged "$log" settlement-delivered 1 "assertion: .+'s resumed merger session .+ received the settlement once$"
  expect_logged "$log" first-phase-held 1 "assertion: the planner start of .+ \(entry 1 from admitted\) recorded its design-gate wait and launched nothing$"
  expect_logged "$log" merger-start-held 1 "assertion: the merger start of .+ \(entry 1 from reviewing\) recorded its design-gate wait and launched nothing$"
  expect_logged "$log" gate-stayed-closed 3 "assertion: the spec gate of .+ is closed and 2 mergers' issues stand in merging$"
fi
run_end
