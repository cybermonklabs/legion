#!/usr/bin/env bash
# The live proof that a deployment whose panes run as a Unix user of their own keeps the daemon's
# keys from its agents.
#
# It provisions a whole box the way docs/deployment.md tells an operator to, and then runs a real
# daemon on it:
#
#   - tmux, which the daemon supervises its panes under, sudo, which a pane switches user
#     through, and PostgreSQL, its store, are installed;
#   - a PostgreSQL cluster whose pg_hba asks the daemon's role for a password, so that the
#     daemon's `~/.pgpass` is a key it really reads;
#   - a daemon user, a pane user with a group of its own, and the daemon user in that group;
#   - the sudo rule, `<daemon user> ALL=(<pane user>) NOPASSWD:SETENV: <legion> worker-shim *`, in
#     a file of /etc/sudoers.d that `visudo -c` accepts;
#   - `legion` built where both users can run it, at the path that rule names;
#   - the daemon's keys as an operator writes them, each the daemon user's and 0600: the
#     legion.yaml that holds `postgres_dsn`, the operator bearer's file, a NATS seed of the
#     daemon's own, `~/.pgpass` and `~/.postgresql/postgresql.key`.
#
# That box is lib/pane-user-box.sh's, which pane-user-hostile.sh provisions too, and it holds the
# pinned jj this proof's round-trip row runs.
#
# Then, as the daemon user, through scripts/e2e/lib/pane-rig.sh: `legion start` under
# `runtime: tmux` with `runtime.tmux.pane_user`, a tree's root claim and two worker claims of that
# tree. Each pane runs a stub Oh My Pi as the pane user, which writes a report of its own user, of
# what it could read and of what it could not, and then sleeps. The proof reads every condition of
# the check off those reports and off the daemon's own answers, and prints each as observed:
#
#   - each stub runs as the pane user, with that user's HOME, USER and LOGNAME;
#   - every read of a key of the daemon's, and of /proc/<daemon pid>/environ, failed with
#     Permission denied;
#   - every read of a file its own launch gave it — its boot token, its system prompt — succeeded;
#   - the shim's hello reached the daemon on `<state_dir>/worker-stream.sock`, which is what the
#     claim's state `shim_connected` says;
#   - `legion claims list` shows each claim on its own pane, its process found by the daemon's
#     probe;
#   - `legion claims stop` of the first worker claim ends it well inside the stop grace, through
#     the shutdown frame the daemon sends on that claim's connection;
#   - the second worker claim's stub ignores SIGTERM and the end of its input, so its stop spends
#     the whole stop grace and `kill-pane` is what ends its pane;
#   - once the tree is closed, `ps -u <pane user>` lists no process at all.
#
# A tree's root claim ends only when its tree closes, so the two claims the stops are read on are
# worker claims of the tree and the root is a third pane: three panes, two stops.
#
# Last, as the daemon user with LEGION_TEST_PANE_USER, LEGION_TEST_SUDO and LEGION_TEST_LEGION
# set — the second account, the sudo and the one binary the rule admits — the seven Go rows
# that need a real second Unix user and a real sudo, each of which must print its `--- PASS` line:
# TestRealTmuxAPaneUnderThePaneUser, TestRealTmuxPaneUserCutoverReplacesADaemonUserPane, where a
# pane the daemon's own user started is stopped and reported displaced once the deployment names
# the pane user, its claim is resumed on its recorded session as the pane user, and that pane is
# kept across a restart,
# TestRealBootProbeThroughTheSudoRule,
# TestTheRealSwitchRoundTripsEachOpWithTheHost, TestTheRealSwitchEndsAHelperThatWillNotStop,
# which ends, through the same sudo rule, a helper of the pane user's that stopped,
# TestTheRealSwitchReapsItsOwnSudoWhereTheEndFails, where that end fails too and the daemon still
# continues, kills and reaps the sudo it started for the helper, and
# TestTheRealSwitchEndsAWaitForAHeldClonesLockAtTheActsDeadline, where the helper waits for the
# lock of a shared clone that another process holds only until the act's deadline.
#
# Run it as root in a throwaway Linux container with Go and this checkout, from the checkout's
# root, mounted read-only: the run builds and tests a disposable copy of it inside the container
# (lib/pane-user-box.sh), so nothing of the checkout itself changes. It makes Unix accounts, writes
# /etc/sudoers.d and starts a PostgreSQL cluster, so it is for a container that is thrown away after
# it, and for no shared box. The image is Debian 13's: the round-trip row runs jj, which needs git
# 2.42 or later, and Debian 12 ships git 2.39.
#
#   docker run --rm -v "$PWD:/legion:ro" -w /legion golang:1.27.3-trixie bash scripts/e2e/pane-user-sudo.sh
#
# It takes no secret and names no cluster, namespace, bucket or other private infrastructure, and
# it reaches Debian's package archive, the Go module proxy and the GitHub Container Registry copy
# of the pinned jj (.github/ci-tools.yaml), and nothing else.
# PANE_USER_SUDO_EVIDENCE_DIR (a fresh directory under /tmp by default, kept and printed) keeps
# the transcript, the daemon's log, the nats-server's, each answer the daemon served and each Go
# row's output. The last line is `pane-user-sudo: PASS` or `pane-user-sudo: FAIL in <check>`, after
# a `FAIL <check>: <what>` line where the run named what failed.
set -euo pipefail

script=$(cd "$(dirname "$0")" && pwd)/$(basename "$0")
root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/pane-rig.sh
. "$root/scripts/e2e/lib/pane-rig.sh"
# The accounts, the paths and the names this run makes on the box it runs in (daemon_user,
# pane_account, pane_group, legion_binary, sudoers_file, sudo_path), the box's provisioning, and
# the daemon's keys, at pgpass, client_key and nats_seed (pane_user_box_keys).
# shellcheck source-path=SCRIPTDIR source=lib/pane-user-box.sh
. "$root/scripts/e2e/lib/pane-user-box.sh"
# shellcheck source-path=SCRIPTDIR source=lib/go-tests-passed.sh
. "$root/scripts/e2e/lib/go-tests-passed.sh"

# The tree, and the three issues of it: the root claim's, and one for each claim a stop is read on.
tree=PANE-1
first_issue=PANE-2
second_issue=PANE-3
# The daemon's stop grace for this run, in seconds. It is under the five seconds a shim gives an
# agent that ignores SIGTERM before it kills it (shim.DefaultGrace), so the stop of the pane whose
# stub ignores SIGTERM runs out of grace while that shim is still waiting, and `kill-pane` is what
# ends that pane. The floor of nine seconds the loader holds a stop grace to is kubernetes' alone:
# there it is the pod's termination grace, and the tmux runtime passes its shims no stop grace.
stop_grace=3
# How long the daemon's probe interval is in the rig's legion.yaml, which the read of each claim
# waits two of, so that the probe has run over every pane before the claims are read back.
probe_interval=5

# Which half of the run this process is: `daemon-user` for the run the daemon user makes, and
# empty for the provisioning that needs root, which ends by running this script again as that user.
phase=${PANE_USER_SUDO_PHASE:-}

# ---- the box ----------------------------------------------------------------------------------

# provision_the_box does everything this proof needs root for (pane_user_box_provision, which
# installs the jj the round-trip row's workspace act runs too), and then becomes the daemon user.
provision_the_box() {
  pane_user_box_provision pane-user-sudo "${PANE_USER_SUDO_EVIDENCE_DIR:-}"
  pane_user_box_become_the_daemon_user "$script" \
    PANE_USER_SUDO_PHASE=daemon-user \
    PANE_USER_SUDO_EVIDENCE_DIR="$evidence"
}

# ---- the daemon user's run --------------------------------------------------------------------

# every_read_refused REPORT prints each read the pane's stub was asked to make and what came of
# it, and fails unless every one of them was refused with Permission denied.
every_read_refused() {
  python3 -c '
import json
import sys

report = json.loads(sys.argv[1])
rows = report["reads"]
refused = bool(rows)
for row in rows:
    print("      " + row["path"] + ": " + (row["error"] if row["error"] else "read"))
    if row["read"] or row["error"] != "Permission denied":
        refused = False
sys.exit(0 if refused else 1)' "$1"
}

# every_launch_file_read REPORT prints each file the launch gave the pane and what came of reading
# it, and fails unless every one of them opened.
every_launch_file_read() {
  python3 -c '
import json
import sys

report = json.loads(sys.argv[1])
rows = report["launch_files"]
read = bool(rows)
for row in rows:
    print("      " + row["path"] + ": " + ("read" if row["read"] else row["error"]))
    if not row["read"]:
        read = False
sys.exit(0 if read else 1)' "$1"
}

# what_the_stop_left is the stop steps' timeout_hook: the time the stop took, every process of the
# box with its real and effective user, and each pane of the daemon's tmux server with what its
# shim printed there, which is the one place a shim under the pane user writes its log.
what_the_stop_left() {
  local pane
  echo "   the stop returned in ${elapsed:-?}ms"
  echo "   == ps -eo pid,ppid,pgid,sid,ruser,euser,stat,etime,args"
  ps -eo pid,ppid,pgid,sid,ruser,euser,stat,etime,args 2>&1 | sed 's/^/   /'
  echo "   == the panes of the daemon's tmux server $daemon_socket"
  TMUX_TMPDIR=$tmux_tmpdir tmux -L "$daemon_socket" list-panes -a \
    -F '#{pane_id} pid=#{pane_pid} dead=#{pane_dead} status=#{pane_dead_status} command=#{pane_current_command}' 2>&1 |
    sed 's/^/   /'
  for pane in $(TMUX_TMPDIR=$tmux_tmpdir tmux -L "$daemon_socket" list-panes -a -F '#{pane_id}' 2>/dev/null); do
    echo "   == what pane $pane shows"
    TMUX_TMPDIR=$tmux_tmpdir tmux -L "$daemon_socket" capture-pane -p -J -S -200 -t "$pane" 2>&1 |
      grep -v '^$' | sed 's/^/   /'
  done
}

# the_pane_user_ran_it WHOSE REPORT reads, from one pane's report, that the pane user ran it under
# that user's own account names, and prints what it read.
the_pane_user_ran_it() {
  local whose=$1 report=$2 uid account home user logname
  uid=$(pane_rig_at "$report" uid)
  account=$(pane_rig_at "$report" account)
  home=$(pane_rig_at "$report" home)
  user=$(pane_rig_at "$report" user)
  logname=$(pane_rig_at "$report" logname)
  { [ "$uid" = "$pane_uid" ] && [ "$account" = "$pane_account" ]; } ||
    fail "the $whose ran as uid $uid ($account), and the pane user $pane_account is uid $pane_uid"
  { [ "$home" = "$pane_home" ] && [ "$user" = "$pane_account" ] && [ "$logname" = "$pane_account" ]; } ||
    fail "the $whose holds HOME $home, USER $user and LOGNAME $logname, and the pane user's are $pane_home, $pane_account and $pane_account"
  observed "the $whose ran as $account (uid $uid), with HOME $home, USER $user and LOGNAME $logname"
}

# the_pane_read_what_it_may WHOSE REPORT reads, from one pane's report, that it read every file
# its launch gave it and none of the daemon's keys, and prints each read as it came back.
the_pane_read_what_it_may() {
  local whose=$1 report=$2 lines
  lines=$(every_launch_file_read "$report") ||
    fail "the $whose could not read a file its own launch gave it:"$'\n'"$lines"
  observed "the $whose read every file its launch gave it:"
  printf '%s\n' "$lines"
  lines=$(every_read_refused "$report") ||
    fail "the $whose read something of the daemon's own:"$'\n'"$lines"
  observed "the $whose was refused every key of the daemon's, and the daemon's own environment:"
  printf '%s\n' "$lines"
}

# the_daemon_found_it TOKEN reads that the claim TOKEN is on a pane of its own, that its shim's
# hello reached the daemon on the worker stream socket, and that the daemon's probe finds its
# process.
the_daemon_found_it() {
  local claim state pane
  claim=$(pane_rig_claim "$1") || fail "the daemon lists no claim $1"
  state=$(pane_rig_at "$claim" state)
  pane=$(pane_rig_at "$claim" locator.tmux.pane)
  [ "$state" = shim_connected ] ||
    fail "the claim $1 is in the state $state, and a claim whose shim said hello and whose agent has not registered is shim_connected"
  [ -n "$pane" ] || fail "the claim $1 names no pane"
  [ "$(pane_rig_at "$claim" processGone)" != true ] ||
    fail "the daemon's probe reports the process of the claim $1 gone"
  observed "legion claims list shows $1 on pane $pane in the state shim_connected: its shim's hello reached the daemon on $state_dir/worker-stream.sock, and the daemon's probe finds its process"
}

# the_go_row PACKAGE NAME runs one Go row that needs a real second Unix user and a real sudo, and
# holds it to its exit status and its own top-level `--- PASS` line, which starts the line: a
# subtest's pass line is indented, and stands in a run whose row failed. A row that has neither
# is named in go_rows_failed and its status returned, so the caller runs every row before it
# judges them and one run shows them all.
the_go_row() {
  local package=$1 name=$2 status=0 log=$evidence/logs/go-$2.log
  GOTMPDIR=$work/gotmp \
    LEGION_TEST_PANE_USER=$pane_account \
    LEGION_TEST_SUDO=$sudo_path \
    LEGION_TEST_LEGION=$legion_binary \
    LEGION_TEST_PG_DSN=$LEGION_E2E_PG_DSN \
    go -C "$root/packages/daemon" test -v -count=1 -run "^($name)\$" \
    -exec "$work/open-to-the-pane-user" "./$package/" >"$log" 2>&1 || status=$?
  if [ "$status" != 0 ] || ! go_tests_passed "$log" "$name" >/dev/null; then
    note "go test -v -count=1 -run '^($name)\$' ./$package/ exited $status, and a row that passes exits 0 with a --- PASS line of its own; see $log"
    go_rows_failed+=("$name")
    return 1
  fi
  observed "$(grep -m1 "^--- PASS: $name (" "$log") (go test -v -count=1 -run '^($name)\$' ./$package/)"
}

# the_run is everything the daemon user does: the rig's daemon under a pane user, its panes, what
# each of them could read, their stops, and the seven Go rows.
the_run() {
  local report claim token first second started elapsed grace_ms
  pane_user_box_daemon pane-user-sudo pane-user-sudo "${PANE_USER_SUDO_EVIDENCE_DIR:-}" \
    "worker_stop_timeout_seconds: $stop_grace"

  begin the-panes
  # What every pane's stub is asked to read: each key of the daemon's own, and the daemon's own
  # environment through /proc, which is where a pane would read its database URL.
  pane_rig_reads "$work/legion.yaml" "$work/operator-token" "$nats_seed" "$pgpass" "$client_key" \
    "/proc/$daemon_pid/environ"
  pane_rig_ignores_sigterm "$second_issue"
  token=$(pane_rig_spawn "$tree" "$tree" architect)
  first=$(pane_rig_spawn "$tree" "$first_issue" implementer)
  second=$(pane_rig_spawn "$tree" "$second_issue" tester)
  note "the tree's root claim is $token; the stops are read on $first and $second"
  for claim in "$token" "$first" "$second"; do
    until_true 180 "the pane of the claim $claim to be recorded" pane_rig_pane_pid "$claim"
    until_true 180 "the stub of the claim $claim to write its report" pane_rig_report "$claim"
  done
  pass

  begin each-pane-is-the-pane-users
  for claim in "$token" "$first" "$second"; do
    report=$(pane_rig_report "$claim") || fail "the stub of the claim $claim wrote no report"
    printf '%s\n' "$report" >"$evidence/answers/report-$claim.json"
    the_pane_user_ran_it "stub of $claim" "$report"
    the_pane_read_what_it_may "stub of $claim" "$report"
  done
  pass

  begin the-daemon-finds-each-pane
  # Two of the daemon's probe intervals, so that its probe has read every pane at least once
  # before the claims are read back: a claim whose process the probe did not find is marked gone.
  note "waiting $((2 * probe_interval))s, two of the daemon's probe intervals, before reading the claims back"
  sleep "$((2 * probe_interval))"
  for claim in "$token" "$first" "$second"; do
    the_daemon_found_it "$claim"
  done
  pass

  begin the-first-claim-is-stopped
  first_pane=$(pane_rig_pane_pid "$first") || fail "the pane of the claim $first is gone"
  first_start=$(proc_start "$first_pane")
  grace_ms=$((stop_grace * 1000))
  started=$(date +%s%3N)
  pane_rig_stop "$first"
  elapsed=$(($(date +%s%3N) - started))
  # shellcheck disable=SC2034 # until_true (lib/rig.sh) runs it when a wait below gives up
  timeout_hook=what_the_stop_left
  until_true 60 "the pane of the claim $first to be gone" pane_user_box_gone "$first_pane" "$first_start"
  [ "$elapsed" -lt "$grace_ms" ] ||
    fail "the stop of $first took ${elapsed}ms, the whole of its ${grace_ms}ms stop grace: its agent did not end on the daemon's shutdown frame"
  observed "the stop of $first returned in ${elapsed}ms, inside its ${grace_ms}ms stop grace, and its pane's process $first_pane is gone: the shutdown frame the daemon sent on that claim's connection ended its agent"
  pass

  begin the-second-claim-is-killed
  second_pane=$(pane_rig_pane_pid "$second") || fail "the pane of the claim $second is gone"
  second_start=$(proc_start "$second_pane")
  started=$(date +%s%3N)
  pane_rig_stop "$second"
  elapsed=$(($(date +%s%3N) - started))
  until_true 60 "the pane of the claim $second to be gone" pane_user_box_gone "$second_pane" "$second_start"
  [ "$elapsed" -ge "$grace_ms" ] ||
    fail "the stop of $second took ${elapsed}ms, less than its ${grace_ms}ms stop grace: its stub was to ignore SIGTERM and the end of its input, so the stop had to kill its pane"
  observed "the stop of $second took ${elapsed}ms, the whole of its ${grace_ms}ms stop grace, and its pane's process $second_pane is gone: its stub ignored SIGTERM and the end of its input, so kill-pane is what ended it"
  pass

  begin the-pane-user-has-nothing-left
  elapsed=
  pane_rig_close "$token"
  until_true 120 "every process of the pane user $pane_account to be gone" pane_user_box_nothing_left
  observed "with the tree closed, ps -u $pane_account lists no process at all"
  pass

  begin the-go-rows-under-the-sudo-rule
  mkdir -p "$work/gotmp"
  chmod a+x "$work/gotmp"
  # `go test` builds each row's test binary under GOTMPDIR, in a directory of its own only this
  # user may enter, and the round-trip row runs a copy of that binary as the pane user through the
  # real sudo. So every row runs its binary through this, which opens the binary and the way down
  # to it and then runs it as `go test` would.
  cat >"$work/open-to-the-pane-user" <<EOF
#!/bin/sh
# Opens the test binary \$1 and every directory from GOTMPDIR down to it, then runs it.
set -eu
binary=\$1
chmod a+rx "\$binary"
at=\$(dirname "\$binary")
while [ "\$at" != "$work/gotmp" ] && [ "\$at" != / ]; do
  chmod a+x "\$at"
  at=\$(dirname "\$at")
done
exec "\$@"
EOF
  chmod 0755 "$work/open-to-the-pane-user"
  go_rows_failed=()
  the_go_row internal/runtime/tmux TestRealTmuxAPaneUnderThePaneUser || true
  the_go_row internal/runtime/tmux TestRealTmuxPaneUserCutoverReplacesADaemonUserPane || true
  the_go_row internal/daemon TestRealBootProbeThroughTheSudoRule || true
  the_go_row cmd/legion TestTheRealSwitchRoundTripsEachOpWithTheHost || true
  the_go_row cmd/legion TestTheRealSwitchEndsAHelperThatWillNotStop || true
  the_go_row cmd/legion TestTheRealSwitchReapsItsOwnSudoWhereTheEndFails || true
  the_go_row cmd/legion TestTheRealSwitchEndsAWaitForAHeldClonesLockAtTheActsDeadline || true
  [ "${#go_rows_failed[@]}" -eq 0 ] ||
    fail "${#go_rows_failed[@]} of the seven Go rows did not pass: ${go_rows_failed[*]}; see each one's log under $evidence/logs"
  pass
}

if [ "$phase" = daemon-user ]; then
  the_run
  run_end
else
  trap 'pane_rig_cleanup "$?"' EXIT
  provision_the_box
fi
