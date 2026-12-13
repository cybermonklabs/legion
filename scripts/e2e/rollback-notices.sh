#!/usr/bin/env bash
# The live proof that a rollback onto the release before runs over this change's database once
# this release has drained its relaunch attempts, and that the wrapper refuses to start the
# release before while one is unresolved. Runs of the daemon package's `-tags e2e` driver, over
# one PostgreSQL database of the run's own and one nats-server of the run's own, in this order:
#
#   fixture              the build of --base-commit, the release before, migrates the empty
#                        database, records a tree with one claim in each state and runs on it
#                        (rollback_live_test.go, copied into that commit's tree);
#   seed                 this change's build migrates that database forward and writes every fact
#                        it adds, a relaunch attempt of each shape among them
#                        (rollback_forward_live_test.go);
#   refusal              with this release halted, the project-scoped read of unresolved attempts
#                        names the pending stop and the queued and reserved continuations, and the
#                        wrapper refuses to start the release before (start_release_before);
#   drain                this change's daemon starts, settles and drains those attempts, and halts;
#   precondition         the same read names nothing;
#   activity rollback    the statement the activity-date migration's header names for a rollback
#                        runs, and the release before's ordering column holds the session's time;
#   rollback             the wrapper starts the release before's daemon, which delivers the held
#                        role message and a canary tick to a registered controller once each, with
#                        no decode failure;
#   roll forward         this change's daemon starts again: every attempt row and reach record is
#                        retained, no attempt begins and no continuation or allowance moves.
#
# --new-commit builds the seed, the drain, the reads and the roll-forward from that commit's tree
# instead of this checkout, with this checkout's two driver files copied into it.
#
# Run it from a checkout on a Linux host with go, git, tar, psql, awk and python3, as
#   LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     bash scripts/e2e/rollback-notices.sh --base-commit <the release before> [--new-commit <rev>]
# --base-commit is a commit the checkout's git holds, or a full commit id, which the run fetches
# from the public repository with no credential into a repository of its own, so a shallow
# checkout works. LEGION_TEST_PG_DSN names a loopback PostgreSQL server the run may create a
# database on, which it drops on any exit; lib/loopback-dsn.sh refuses any other host with exit 2,
# before anything is built or started. The broker is LEGION_E2E_NATS_BIN's nats-server, or the
# pinned one the run installs into a GOBIN of its own. ROLLBACK_NOTICES_EVIDENCE_DIR (default a
# fresh directory under TMPDIR, or /tmp) keeps the transcript, the nats-server's log, each run's
# driver output, each daemon's own log, each precondition read and the drain's snapshot, and is
# printed. It needs no kube context, no tmux, no agent and no model.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/transcript.sh
. "$root/scripts/e2e/lib/transcript.sh"
# shellcheck source-path=SCRIPTDIR source=lib/loopback-dsn.sh
. "$root/scripts/e2e/lib/loopback-dsn.sh"
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"

# The nats-server the run installs when the caller names none: lib/live-daemon-proof.sh's pin.
nats_version=v2.15.1

# The two driver files, relative to packages/daemon: the release before's runs are built with the
# first, and only this change's tree compiles the second.
rollback_driver=internal/daemon/rollback_live_test.go
forward_driver=internal/daemon/rollback_forward_live_test.go

# The public repository a base commit the checkout's git lacks is fetched from.
public_repository=https://github.com/cybermonklabs/legion.git

base_commit=''
new_commit=''
evidence=''
work=''
nats_pid=''
database=''
# require_loopback_dsn and run_database_url (lib/loopback-dsn.sh) assign these two.
db_host=''
database_url=''
check=setup
check_started=$SECONDS
started=$SECONDS

begin() { check=$1; check_started=$SECONDS; echo "== $check"; }
note() { echo "   $*"; }
pass() { echo "ok $check ($((SECONDS - check_started))s)"; }
# refuse is for an input of the caller's (exit 2); fail is for the box the run is on, or a step that
# did not hold (exit 1).
refuse() { echo "FAIL $check: $*" >&2; exit 2; }
fail() { echo "FAIL $check: $*" >&2; exit 1; }

# cleanup prints the run's last line through lib/run-verdict.sh: PASS only for a run that reached
# run_end, the script's last statement, so a run a signal ended reads FAIL.
cleanup() {
  local status=$?
  set +e
  if [ -n "$nats_pid" ] && kill -0 "$nats_pid" 2>/dev/null; then
    kill -TERM "$nats_pid" 2>/dev/null
    wait "$nats_pid" 2>/dev/null
  fi
  if [ -n "$database" ]; then
    psql "$LEGION_TEST_PG_DSN" -X -q -v ON_ERROR_STOP=1 -c "drop database if exists $database with (force)" >/dev/null ||
      echo "could not drop the run's database $database" >&2
  fi
  [ -z "$work" ] || rm -rf "$work"
  run_verdict "$status" \
    "rollback notices e2e: PASS in $((SECONDS - started))s (evidence: $evidence)" \
    "rollback notices e2e: FAIL at $check after $((SECONDS - started))s (evidence: ${evidence:-none})"
}
trap cleanup EXIT

while [ $# -gt 0 ]; do
  case "$1" in
    --base-commit | --new-commit)
      [ $# -ge 2 ] || refuse "$1 takes a commit"
      if [ "$1" = --base-commit ]; then base_commit=$2; else new_commit=$2; fi
      shift 2
      ;;
    --base-commit=*) base_commit=${1#--base-commit=}; shift ;;
    --new-commit=*) new_commit=${1#--new-commit=}; shift ;;
    *) refuse "unknown argument '$1': this script takes --base-commit <rev> and --new-commit <rev>" ;;
  esac
done

evidence=${ROLLBACK_NOTICES_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-rollback-notices-evidence.XXXXXXXX")}
mkdir -p "$evidence"
transcript_to "$evidence/transcript.log"

begin prerequisites
[ -n "$base_commit" ] || refuse "--base-commit is required: it names the release before this change, whose daemon the rollback runs"
[ -n "${LEGION_TEST_PG_DSN:-}" ] ||
  refuse "LEGION_TEST_PG_DSN is required: it names the PostgreSQL server this run creates its database on (postgres://<user>@<host>:<port>/<database>?sslmode=disable). This script starts no database."
for tool in go git tar psql awk python3; do
  command -v "$tool" >/dev/null || fail "$tool is not on PATH"
done
# require_loopback_dsn in lib/loopback-dsn.sh says why a caller of the loopback guard clears these
# three, and why the call comes after the tool check above.
unset PGHOSTADDR PGSERVICE PGSERVICEFILE
require_loopback_dsn db_host LEGION_TEST_PG_DSN "$LEGION_TEST_PG_DSN" "this run creates and drops a database there" ||
  refuse "$db_host"
work=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-rollback-notices.$$.XXXXXXXX")
base_from=checkout
if base_sha=$(git -C "$root" rev-parse --verify "$base_commit^{commit}" 2>/dev/null); then
  :
elif [[ $base_commit =~ ^[0-9a-f]{40}$ ]]; then
  base_sha=$base_commit
  base_from=public
else
  refuse "--base-commit '$base_commit' names no commit of this repository, and is no full commit id to fetch"
fi
new_sha=''
if [ -n "$new_commit" ]; then
  new_sha=$(git -C "$root" rev-parse --verify "$new_commit^{commit}" 2>/dev/null) ||
    refuse "--new-commit '$new_commit' names no commit of this repository"
fi
nats_bin=${LEGION_E2E_NATS_BIN:-}
if [ -z "$nats_bin" ]; then
  note "LEGION_E2E_NATS_BIN names none; installing nats-server $nats_version into this run's own GOBIN"
  # The toolchain's own go, under its own GOROOT, for the reason lib/live-daemon-proof.sh gives.
  goroot=$(go env GOROOT) || fail "go names no GOROOT"
  GOBIN="$work/bin" GOROOT=$goroot "$goroot/bin/go" install "github.com/nats-io/nats-server/v2@$nats_version" ||
    fail "could not install nats-server $nats_version; name a binary in LEGION_E2E_NATS_BIN instead"
  nats_bin=$work/bin/nats-server
fi
[ -x "$nats_bin" ] || fail "no executable nats-server at $nats_bin"
note "go $(go version | awk '{print $3}'), nats-server $("$nats_bin" --version), database host $db_host (DSN not printed)"
note "the release before: $base_sha (from the $base_from); this change: ${new_sha:-this checkout, $(git -C "$root" rev-parse HEAD)}"
printf '%s\n' "$base_sha" >"$evidence/base.sha"
pass

begin database
database=legion_rollback_$$_$(od -An -N4 -tx1 /dev/urandom | tr -d ' \n')
run_database_url database_url LEGION_TEST_PG_DSN "$LEGION_TEST_PG_DSN" "$database" "this run creates and drops a database there" ||
  refuse "$database_url"
psql "$LEGION_TEST_PG_DSN" -X -q -v ON_ERROR_STOP=1 -c "create database $database" >/dev/null ||
  fail "could not create the run's database $database"
project=RB$(od -An -N5 -tx1 /dev/urandom | tr -d ' \n' | tr '[:lower:]' '[:upper:]')
note "database $database, project $project"
pass

begin broker
mkdir -p "$work/nats-store"
: >"$evidence/nats.log"
# The port is the kernel's own pick, read back from the line the server logs once it listens, as
# lib/live-daemon-proof.sh reads it.
"$nats_bin" -js -a 127.0.0.1 -p -1 -sd "$work/nats-store" >>"$evidence/nats.log" 2>&1 &
nats_pid=$!
for _ in $(seq 1 120); do
  grep -q 'Server is ready' "$evidence/nats.log" && break
  kill -0 "$nats_pid" 2>/dev/null || fail "the nats-server exited at startup; see $evidence/nats.log"
  sleep 0.5
done
grep -q 'Server is ready' "$evidence/nats.log" || fail "the nats-server was not ready within 60s; see $evidence/nats.log"
port_nats=$(awk -F: '/Listening for client connections on/ {print $NF; exit}' "$evidence/nats.log")
[ -n "$port_nats" ] || fail "the nats-server logged no client port; see $evidence/nats.log"
note "JetStream on nats://127.0.0.1:$port_nats"
pass

begin drivers
# Each tree other than this checkout is the commit's own, taken out of a repository rather than
# checked out, so this working copy is never touched; the driver files are this checkout's.
new_tree=$root
if [ -n "$new_sha" ]; then
  new_tree=$work/new
  mkdir -p "$new_tree"
  git -C "$root" archive "$new_sha" | tar -x -C "$new_tree" || fail "could not take the tree of $new_sha"
  cp "$root/packages/daemon/$rollback_driver" "$new_tree/packages/daemon/$rollback_driver"
  cp "$root/packages/daemon/$forward_driver" "$new_tree/packages/daemon/$forward_driver"
fi
mkdir -p "$work/base"
if [ "$base_from" = checkout ]; then
  git -C "$root" archive "$base_sha" | tar -x -C "$work/base" || fail "could not take the tree of $base_sha"
else
  git init -q "$work/repo"
  git -C "$work/repo" -c credential.helper= -c core.askPass= -c protocol.version=2 -c maintenance.auto=false -c gc.auto=0 \
    fetch -q --depth=1 "$public_repository" "$base_sha" >"$evidence/base-fetch.log" 2>&1 ||
    fail "could not fetch $base_sha from $public_repository; see $evidence/base-fetch.log"
  git -C "$work/repo" archive "$base_sha" | tar -x -C "$work/base" || fail "could not take the tree of $base_sha"
fi
[ ! -e "$work/base/packages/daemon/$forward_driver" ] ||
  fail "$base_sha already holds $forward_driver; it is no release before this change"
cp "$root/packages/daemon/$rollback_driver" "$work/base/packages/daemon/$rollback_driver"
go -C "$new_tree/packages/daemon" test -c -tags e2e -o "$work/new.test" ./internal/daemon ||
  fail "this change's driver did not build from $new_tree"
go -C "$work/base/packages/daemon" test -c -tags e2e -o "$work/base.test" ./internal/daemon ||
  fail "the release before's driver did not build from $base_sha"
note "built new.test from ${new_sha:-this checkout} and base.test from $base_sha, each with -tags e2e"
pass

# run_driver NAME DRIVER TEST runs the one test TEST of DRIVER over the run's database, project and
# broker, with the daemon's log in the evidence directory under NAME, and holds that it passed. The
# precondition read writes its answer to precondition-NAME.txt and the drain its snapshot beside it.
run_driver() {
  local name=$1 driver=$2 test_name=$3
  : >"$evidence/$name-daemon.log"
  LEGION_E2E_NATS_URL="nats://127.0.0.1:$port_nats" \
    LEGION_E2E_DAEMON_LOG="$evidence/$name-daemon.log" \
    LEGION_E2E_ROLLBACK_DSN="$database_url" \
    LEGION_E2E_ROLLBACK_PROJECT="$project" \
    LEGION_E2E_ROLLBACK_PRECONDITION="$evidence/precondition-$name.txt" \
    LEGION_E2E_ROLLBACK_SNAPSHOT="$evidence/drain-snapshot.json" \
    TMPDIR="$work" \
    "$driver" -test.count=1 -test.timeout=20m -test.v -test.run "^$test_name\$" 2>&1 | tee "$evidence/$name.log" ||
    fail "the $name run failed; see $evidence/$name.log and $evidence/$name-daemon.log"
  # A driver that skipped, or whose -test.run matched nothing, exits 0 having proved nothing.
  grep -q "^--- PASS: $test_name" "$evidence/$name.log" ||
    fail "the $name run ran no step: it skipped, or -test.run matched no test; see $evidence/$name.log"
}

# read_unresolved NAME runs the project-scoped read of unresolved relaunch attempts with this
# release halted, keeps them in precondition-NAME.txt, one line each, and sets unresolved_count to
# how many it names. It runs in this shell, so a failed read ends the run rather than reading as
# none.
unresolved_count=''
read_unresolved() {
  local name=$1
  unresolved_count=''
  run_driver "$name" "$work/new.test" TestTheRollbackPreconditionReadsTheProjectsUnresolvedAttemptsLive
  [ -f "$evidence/precondition-$name.txt" ] || fail "the precondition read $name wrote no answer"
  unresolved_count=$(wc -l <"$evidence/precondition-$name.txt")
  unresolved_count=${unresolved_count//[[:space:]]/}
}

# start_release_before NAME is the only way this run starts the release before: it reads the
# project's unresolved attempts first (read-NAME), and refuses with status 3, starting nothing,
# while any is pending or owns a queued or reserved continuation, since the release before cannot
# enforce one.
start_release_before() {
  local name=$1
  read_unresolved "read-$name"
  if [ "$unresolved_count" != 0 ]; then
    note "refused to start the release before: $unresolved_count unresolved relaunch attempts (precondition-read-$name.txt)"
    return 3
  fi
  run_driver "$name" "$work/base.test" TestARollbackDaemonLeavesTheNoticesItCannotDecodeLive
}

begin fixture
run_driver fixture "$work/base.test" TestARollbackFixtureIsRecordedByTheReleaseBeforeLive
pass

begin seed
run_driver seed "$work/new.test" TestARollbackSeedIsWrittenByTheNewerReleaseLive
pass

begin refusal
status=0
start_release_before refused-rollback || status=$?
[ "$status" -eq 3 ] || fail "the wrapper did not refuse to start the release before over unresolved attempts (status $status)"
for shape in ' dispatching ' ' queued$' ' reserved$'; do
  grep -Eq "$shape" "$evidence/precondition-read-refused-rollback.txt" ||
    fail "the precondition read named no '$shape' attempt; see $evidence/precondition-read-refused-rollback.txt"
done
[ ! -s "$evidence/refused-rollback-daemon.log" ] || fail "the release before wrote a log while the wrapper refused to start it"
pass

begin drain
run_driver drain "$work/new.test" TestTheNewerReleaseDrainsItsRelaunchAttemptsLive
pass

begin precondition
read_unresolved drained
[ "$unresolved_count" = 0 ] || fail "$unresolved_count relaunch attempts are unresolved after the drain; see $evidence/precondition-drained.txt"
pass

begin "activity rollback"
run_driver activity-rollback "$work/new.test" TestTheActivityRollbackStatementRestoresTheSessionOrderLive
pass

begin rollback
start_release_before rollback || fail "the release before did not run over the drained database"
pass

begin "roll forward"
run_driver forward "$work/new.test" TestARolledForwardDaemonDeliversTheNoticesTheRollbackLeftLive
pass
run_end
