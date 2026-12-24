#!/usr/bin/env bash
# The proof that the daemon of this change ships before the listener of this change: a hook prompt
# to a released role reaches the role's woken session when the daemon and the listener are both
# this checkout's, and is lost when the daemon is an earlier build's and the listener this
# checkout's. This checkout's listener refuses, with 404 and nothing kept, a role publish that names
# no source session while no live session holds the role, and the daemon's hook prompts name none.
# The daemon publishes a released role's prompt once its wake has launched the pod and before the
# woken session has claimed the role, so the publish meets that refusal. An earlier build's daemon
# ends the prompt's row at the 404, as it did when the listener kept the prompt and answered 202,
# so nothing reaches the woken session. This checkout's daemon keeps the row waiting on its backoff
# until the woken session holds the role, and delivers the prompt once.
#
#   LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     bash scripts/e2e/hook-prompt-two-builds.sh --base-commit <rev>
#
# --base-commit is required and names the commit of the earlier daemon: the daemon release
# before this change, legion-v23.21.0, or any later commit that still ends a hook prompt's row at
# the listener's 404. Its tree is taken with `git archive` into the run's own work directory, so
# the checkout is never touched. Every case runs the one Go test that drives a released role's
# hook prompts through a real daemon, a real listener binary, a real nats-server and a real
# PostgreSQL:
# TestIdleReleaseAndWake/TheHookPromptsOfAReleasedRoleReachItsWokenSessionOnce
# (packages/daemon/internal/daemon/idle_release_just_released_test.go). The test builds the
# listener from the packages/envoy of the checkout that LEGION_E2E_REPO_ROOT names, or else of the
# checkout it runs in (packages/daemon/internal/testbuild's RootEnv). When using this checkout's
# listener with older tests, the archived rig provisions its own NATS before starting it.
#
# LEGION_TEST_PG_DSN is required and must name a loopback host: the test creates and drops
# databases there, and lib/loopback-dsn.sh's require_loopback_env refuses any other host with exit
# 2 before the run takes or builds anything. The test is skipped without it, and a skipped test is
# never read as a pass or a loss: each case reads the subtest's own `--- PASS` or `--- FAIL` line.
# LEGION_TEST_NATS_URL and LEGION_TEST_NATS_MONITOR_URL are required and name a loopback JetStream
# nats-server 2.15.3 or later, since outside Bazel no nats_jetstream service gives
# packages/daemon/internal/testnats a server. The test empties that server's streams.
# Each case writes its `go test -v` output under TMPDIR; a failed run keeps the work directory.
#
# The three cases, in the order the run makes them:
#
#   base-alone              the earlier daemon with the earlier listener: the base tree's test
#                           passes, so the base's rig works and the base's listener kept the
#                           prompt for the woken session. This is the control that the loss below
#                           is the listener's.
#   earlier-daemon-loses    the earlier daemon with this checkout's listener: the base tree's test
#                           fails, and its failure is the line that says no message reached the
#                           woken session. The test's earlier steps, which hold that both rows
#                           ended while the woken process was held before it registered, passed:
#                           the rows ended at the 404, and the prompts were lost.
#   this-build              this checkout's daemon with this checkout's listener: this checkout's
#                           test passes, so the rows waited and the woken session got each prompt
#                           once.
#
# --legacy-case selects one proof with the daemon at 2326c5d65772d3fbd040d91e70b8c8c314f32a88
# and this checkout's listener. Only the archived tests receive the fixture. The keep and
# keep-with-stopped-agent cases require two 202s and delivery. The refuse control requires two
# 404s and the old delivery failure. Each legacy case prints its complete Go test output.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
started=$SECONDS
check=setup
subtest='TheHookPromptsOfAReleasedRoleReachItsWokenSessionOnce'
lost_line='timed out waiting for the message reaching the woken session'
legacy_sha='2326c5d65772d3fbd040d91e70b8c8c314f32a88'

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

base_commit=''
base_given=false
legacy_case=''
while [ $# -gt 0 ]; do
  case "$1" in
    --base-commit)
      [ $# -ge 2 ] || refuse "--base-commit takes the commit of the earlier daemon"
      base_commit=$2
      base_given=true
      shift 2
      ;;
    --base-commit=*)
      base_commit=${1#--base-commit=}
      base_given=true
      shift
      ;;
    --legacy-case)
      [ -z "$legacy_case" ] || refuse "--legacy-case may be given only once"
      case "${2:-}" in
        keep|refuse|keep-with-stopped-agent) legacy_case=$2 ;;
        *) refuse "--legacy-case takes keep, refuse or keep-with-stopped-agent" ;;
      esac
      shift 2
      ;;
    *) refuse "unknown argument '$1': use --base-commit <rev> [--legacy-case <mode>]" ;;
  esac
done

# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"
# shellcheck source-path=SCRIPTDIR source=lib/loopback-dsn.sh
. "$root/scripts/e2e/lib/loopback-dsn.sh"

work=''
cleanup() {
  local status=$?
  trap - EXIT
  set +e
  local label="hook prompt two builds e2e" verdict=PASS
  if [ -n "$legacy_case" ]; then
    label+=" (legacy-case $legacy_case)"
  fi
  if [ "$legacy_case" = refuse ]; then
    verdict="EXPECTED REFUSAL"
  fi
  if [ -n "$work" ]; then
    if run_passed "$status"; then
      rm -rf -- "$work"
    else
      echo "the work directory is kept: $work" >&2
    fi
  fi
  run_verdict "$status" "$label: $verdict in $((SECONDS - started))s" \
    "$label: FAIL at $check after $((SECONDS - started))s"
}
trap cleanup EXIT

# The base-only control runs unmodified. Before a mixed run, give an older archived rig the same
# provisioning step as the current rig. Its EnvoyBinary builds fixturebuckets from this checkout
# through LEGION_E2E_REPO_ROOT, and the rig passes the URL of the server it just started or reset.
# That fixturebuckets applies the whole topology table, whose byte limits the test's NATS, with no
# file store limit of its own, cannot reserve; an archived rig passes it no -max-bytes-cap, so
# run_subtest gives it the cap in FIXTUREBUCKETS_MAX_BYTES_CAP (fixture_max_bytes_cap), which the
# current rig's own -max-bytes-cap overrides.
provision_in_archived_rig() {
  local rig=packages/daemon/internal/daemon/idle_rig_listener_test.go
  if grep -Fxq $'\ttestbuild.ProvisionFixtureBuckets(t, natsURL)' "$work/base/$rig"; then
    return
  fi
  GIT_CEILING_DIRECTORIES=$work git -C "$work/base" apply - <<'PATCH' ||
diff --git a/packages/daemon/internal/daemon/idle_rig_listener_test.go b/packages/daemon/internal/daemon/idle_rig_listener_test.go
--- a/packages/daemon/internal/daemon/idle_rig_listener_test.go
+++ b/packages/daemon/internal/daemon/idle_rig_listener_test.go
@@ -47,5 +47,9 @@
 	t.Helper()
 	binary := testbuild.EnvoyBinary(t, "./cmd/listener")
+	provision := testbuild.EnvoyBinary(t, "./internal/testnats/cmd/fixturebuckets")
+	if output, err := exec.Command(provision, "-url", natsURL).CombinedOutput(); err != nil {
+		t.Fatalf("fixturebuckets could not provision %s: %v\n%s", natsURL, err, output)
+	}
 	// The listener's HOME is also where it runs, and the only path the test writes under it is
 	// the log below.
 	home := testtmp.Dir(t, "listener.log")
PATCH
    fail "could not add NATS provisioning to the archived idle listener rig"
}

# fixture_max_bytes_cap is the byte limit cap an archived rig's fixturebuckets takes, 256 MiB, the
# one the current rig passes (testbuild's fixtureMaxBytesCap).
fixture_max_bytes_cap=$((256 << 20))

# run_subtest TREE LISTENER LOG runs the subtest from TREE's packages/daemon with the listener
# built from LISTENER's packages/envoy, writing `go test -v`'s output to LOG, and prints the
# subtest's result:
#   - PASS: its `--- PASS` line and a `go test` that exited 0;
#   - FAIL: its `--- FAIL` line and a `go test` that exited non-zero;
#   - SKIP: a `--- SKIP` line for the subtest or its parent, since `go test` exits 0 for a test
#     that was skipped;
#   - UNKNOWN: anything else, such as a PASS line beside a non-zero exit (the parent test or the
#     binary failed after the subtest) or a run that printed no line of the subtest at all.
# No case takes SKIP or UNKNOWN as its result.
run_subtest() {
  local tree=$1 listener=$2 log=$3 status=0
  (
    cd "$tree/packages/daemon"
    FIXTUREBUCKETS_MAX_BYTES_CAP=$fixture_max_bytes_cap LEGION_E2E_REPO_ROOT=$listener \
      go test -v -count=1 -timeout 30m -run "^TestIdleReleaseAndWake\$/^$subtest\$" ./internal/daemon/
  ) >"$log" 2>&1 || status=$?
  if grep -q -E -- "^[[:blank:]]*--- SKIP: TestIdleReleaseAndWake( |/$subtest )" "$log"; then
    echo SKIP
  elif [ "$status" -eq 0 ] && grep -q -E -- "^[[:blank:]]*--- PASS: TestIdleReleaseAndWake/$subtest " "$log"; then
    echo PASS
  elif [ "$status" -ne 0 ] && grep -q -E -- "^[[:blank:]]*--- FAIL: TestIdleReleaseAndWake/$subtest " "$log"; then
    echo FAIL
  else
    echo UNKNOWN
  fi
}

# Read the variable by name so an invalid URL with credentials is not echoed under bash -x.
is_loopback_nats_url() {
  local -
  set +x
  local name=$1 scheme=$2 host='(127\.0\.0\.1|\[::1\])'
  [[ ${!name} =~ ^${scheme}://${host}:([1-9][0-9]{0,4})$ ]] && (( BASH_REMATCH[2] <= 65535 ))
}

run_legacy_case() {
  begin "legacy-$legacy_case"
  provision_in_archived_rig
  local archived_tests="$work/base/packages/daemon/internal/daemon"
  local scenario="$archived_tests/idle_release_just_released_test.go"
  # Keep Git from discovering the current checkout if TMPDIR is inside it.
  GIT_CEILING_DIRECTORIES=$work git -C "$work/base" apply -- \
    "$root/scripts/e2e/testdata/hook-prompt-two-builds-legacy.patch" ||
    fail "could not apply the archived test fixture"
  if [ ! -s "$archived_tests/hook_listener_compat_test.go" ] ||
    ! grep -Fxq $'\tprepareHookCompat(t, rig, issue, session)' "$scenario" ||
    ! grep -Fxq $'\trequireHookCompatStatus(t, rig, issue)' "$scenario"; then
    fail "the archived test fixture did not install both assertions"
  fi

  local keep=1 want_result=PASS want_status=202 outcome=accepted
  if [ "$legacy_case" = refuse ]; then
    keep=0 want_result=FAIL want_status=404 outcome=role_no_source_session
  fi
  local log="$work/legacy-$legacy_case.log" result
  result=$(LEGION_TEST_HOOK_COMPAT_CASE=$legacy_case ENVOY_KEEP_ROLE_WITHOUT_SOURCE_SESSION=$keep \
    run_subtest "$work/base" "$root" "$log")
  note "the earlier daemon with this checkout's listener: $result ($log)"
  cat -- "$log"
  [ "$result" = "$want_result" ] || fail "the archived subtest reported $result, expected $want_result"

  local test_log='^[[:blank:]]+[^[:space:]]+\.go:[0-9]+: '
  grep -Eq -- "${test_log}historical daemon hook replies: \\[$want_status $want_status\\] \\($outcome, no source session\\)$" "$log" ||
    fail "the archived subtest did not record both expected HTTP $want_status replies"
  if [ "$legacy_case" = keep-with-stopped-agent ]; then
    grep -Eq -- "${test_log}stopped agent registry read: session=[^[:space:]]+ role_token=[^[:space:]]+ live=false answering=true$" "$log" ||
      fail "the archived subtest did not confirm a matching stopped agent and answering project"
  elif [ "$legacy_case" = refuse ]; then
    grep -Fq -- "$lost_line" "$log" ||
      fail "the archived subtest failed, but did not time out waiting for delivery to the woken session"
  fi
  pass
}

begin prerequisites
if [ "$base_given" != true ] || [ -z "$base_commit" ]; then
  refuse "--base-commit is required: it names the commit of the earlier daemon, such as legion-v23.21.0"
fi
[ -n "${LEGION_TEST_PG_DSN:+set}" ] ||
  refuse "LEGION_TEST_PG_DSN is unset: it names the loopback PostgreSQL the test creates its databases on"
unset PGHOSTADDR PGSERVICE PGSERVICEFILE
db_host=''
require_loopback_env db_host LEGION_TEST_PG_DSN "this run creates and drops databases there" ||
  refuse "$db_host"
# This checkout's rig makes its fixture repositories with jj (the this-build case), as the doc says.
for tool in go git tar grep jj; do
  command -v "$tool" >/dev/null || refuse "no $tool on PATH"
done
case "${LEGION_TEST_NATS_URL:+set}:${LEGION_TEST_NATS_MONITOR_URL:+set}" in
  :)
    refuse "set LEGION_TEST_NATS_URL and LEGION_TEST_NATS_MONITOR_URL to a loopback JetStream nats-server 2.15.3 or later: outside Bazel no nats_jetstream service gives the test one"
    ;;
  set:set)
    is_loopback_nats_url LEGION_TEST_NATS_URL nats ||
      refuse "LEGION_TEST_NATS_URL must be nats://127.0.0.1:<port> or nats://[::1]:<port>"
    is_loopback_nats_url LEGION_TEST_NATS_MONITOR_URL http ||
      refuse "LEGION_TEST_NATS_MONITOR_URL must be http://127.0.0.1:<port> or http://[::1]:<port>"
    ;;
  *) refuse "set both LEGION_TEST_NATS_URL and LEGION_TEST_NATS_MONITOR_URL" ;;
esac
base_sha=$(git -C "$root" rev-parse --verify "$base_commit^{commit}" 2>/dev/null) ||
  refuse "--base-commit '$base_commit' names no commit of this repository"
if [ -n "$legacy_case" ] && [ "$base_sha" != "$legacy_sha" ]; then
  refuse "--legacy-case requires --base-commit $legacy_sha"
fi
note "PostgreSQL on $db_host; earlier daemon $base_sha; this checkout $(git -C "$root" rev-parse HEAD)"
pass

begin base-tree
work=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-hook-prompt-two-builds.XXXXXXXX")
mkdir "$work/base"
git -C "$root" archive "$base_sha" | tar -x -C "$work/base" || fail "could not take the tree of $base_sha"
grep -q "\"$subtest\"" "$work/base/packages/daemon/internal/daemon/idle_release_and_wake_test.go" ||
  fail "the tree of $base_sha has no subtest $subtest to run"
note "work directory $work"
pass

if [ -n "$legacy_case" ]; then
  run_legacy_case
  run_end
  exit 0
fi

# The original comparison checks the listener's default behavior.
unset ENVOY_KEEP_ROLE_WITHOUT_SOURCE_SESSION

begin base-alone
result=$(run_subtest "$work/base" "$work/base" "$work/base-alone.log")
note "the earlier daemon with the earlier listener: $result ($work/base-alone.log)"
[ "$result" = PASS ] || fail "the base tree's own run did not pass ($result), so the loss below would say nothing about the listener"
pass

begin earlier-daemon-loses
provision_in_archived_rig
result=$(run_subtest "$work/base" "$root" "$work/earlier-daemon-loses.log")
note "the earlier daemon with this checkout's listener: $result ($work/earlier-daemon-loses.log)"
[ "$result" = FAIL ] || fail "the earlier daemon's run against this checkout's listener did not fail ($result)"
grep -q -- "$lost_line" "$work/earlier-daemon-loses.log" ||
  fail "the earlier daemon's run failed, but not on the line that says no message reached the woken session"
note "$(grep -m1 -- "$lost_line" "$work/earlier-daemon-loses.log" | sed 's/^[[:space:]]*//')"
pass

begin this-build
result=$(run_subtest "$root" "$root" "$work/this-build.log")
note "this checkout's daemon with this checkout's listener: $result ($work/this-build.log)"
[ "$result" = PASS ] || fail "this checkout's run did not pass ($result)"
pass
run_end
