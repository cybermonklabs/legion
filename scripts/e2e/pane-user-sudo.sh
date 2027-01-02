#!/usr/bin/env bash
set -euo pipefail

script=$(cd "$(dirname "$0")" && pwd)/$(basename "$0")
root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/pane-rig.sh
. "$root/scripts/e2e/lib/pane-rig.sh"
# shellcheck source-path=SCRIPTDIR source=lib/pane-user-box.sh
. "$root/scripts/e2e/lib/pane-user-box.sh"
# shellcheck source-path=SCRIPTDIR source=lib/go-tests-passed.sh
. "$root/scripts/e2e/lib/go-tests-passed.sh"

tree=PANE-1
first_issue=PANE-2
second_issue=PANE-3
third_issue=PANE-4
stop_grace=3
probe_interval=5

phase=${PANE_USER_SUDO_PHASE:-}


provision_the_box() {
  pane_user_box_provision pane-user-sudo "${PANE_USER_SUDO_EVIDENCE_DIR:-}"
  pane_user_box_become_the_daemon_user "$script" \
    PANE_USER_SUDO_PHASE=daemon-user \
    PANE_USER_SUDO_EVIDENCE_DIR="$evidence"
}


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

the_daemon_found_it() {
  local claim state stored pane
  claim=$(pane_rig_claim "$1") || fail "the daemon lists no claim $1"
  state=$(pane_rig_at "$claim" state)
  pane=$(pane_rig_at "$claim" locator.tmux.pane)
  [ "$state" = starting ] ||
    fail "the claim $1 is in the state $state, and a claim whose agent has not registered is starting"
  stored=$(psql_env LEGION_E2E_PG_DSN -X -q -At -v ON_ERROR_STOP=1 2>>"$evidence/logs/psql.log" <<SQL
\connect "$database"
select state from claims where token = '$1';
SQL
  ) ||
    fail "the stored state of the claim $1 could not be read; see $evidence/logs/psql.log"
  [ "$stored" = shim_connected ] ||
    fail "the store holds the claim $1 as $stored, and a claim whose shim said hello and whose agent has not registered is shim_connected"
  [ -n "$pane" ] || fail "the claim $1 names no pane"
  [ "$(pane_rig_at "$claim" processGone)" != true ] ||
    fail "the daemon's probe reports the process of the claim $1 gone"
  observed "legion claims list shows $1 on pane $pane in the state $state, and the store holds it as $stored: its shim's hello reached the daemon on $state_dir/worker-stream.sock, and the daemon's probe finds its process"
}

the_go_row() {
  local package=$1 name=$2 status=0 log=$evidence/logs/go-$2.log
  GOTMPDIR=$work/gotmp \
    LEGION_TEST_PANE_USER=$pane_account \
    LEGION_TEST_SUDO=$sudo_path \
    LEGION_TEST_LEGION=$legion_binary \
    LEGION_TEST_PG_DSN=$LEGION_E2E_PG_DSN \
    go -C "$root/packages/daemon" test $("$root/packages/envoy/scripts/nats-server-stamp.sh") -v -count=1 -run "^($name)\$" \
    -exec "$work/open-to-the-pane-user" "./$package/" >"$log" 2>&1 || status=$?
  if [ "$status" != 0 ] || ! go_tests_passed "$log" "$name" >/dev/null; then
    note "go test -v -count=1 -run '^($name)\$' ./$package/ exited $status, and a row that passes exits 0 with a --- PASS line of its own; see $log"
    go_rows_failed+=("$name")
    return 1
  fi
  observed "$(grep -m1 "^--- PASS: $name (" "$log") (go test -v -count=1 -run '^($name)\$' ./$package/)"
}

shim_stops_its_tree="[worker-shim] the daemon's shutdown: stopping the worker's process tree"

keep_what_the_pane_says() {
  local claim=$1 pane=$2
  said=$evidence/logs/pane-$claim.log
  : >"$said"
  TMUX_TMPDIR=$tmux_tmpdir tmux -L "$daemon_socket" pipe-pane -o -t "$pane" "cat >>$(printf '%q' "$said")" ||
    fail "the output of the pane $pane of $claim could not be sent to $said"
}

the_shim_stops() {
  local claim=$1 stub=$2 pane_pid pane_start pane said started elapsed grace_ms=$((stop_grace * 1000))
  pane_pid=$(pane_rig_pane_pid "$claim") || fail "the pane of the claim $claim is gone"
  pane_start=$(proc_start "$pane_pid")
  pane=$(pane_rig_at "$(pane_rig_claim "$claim")" locator.tmux.pane)
  keep_what_the_pane_says "$claim" "$pane"
  started=$(date +%s%3N)
  pane_rig_stop "$claim"
  elapsed=$(($(date +%s%3N) - started))
  # shellcheck disable=SC2034 # until_true (lib/rig.sh) runs it when a wait below gives up
  timeout_hook=what_the_stop_left
  until_true 60 "the pane of the claim $claim to be gone" pane_user_box_gone "$pane_pid" "$pane_start"
  [ "$elapsed" -lt "$grace_ms" ] ||
    fail "the stop of $claim took ${elapsed}ms, the whole of its ${grace_ms}ms stop grace: its shim did not kill its process tree"
  until_true 10 "the shim of $claim to have said in its pane, whose output is $said, that it stops the process tree on the daemon's shutdown" \
    grep -qsF "$shim_stops_its_tree" "$said"
  observed "the stop of $claim returned in ${elapsed}ms, inside its ${grace_ms}ms stop grace, and its pane's process $pane_pid is gone: ${stub}its shim said that it stops the process tree on the daemon's shutdown"
}

the_stub_ignores_sigterm() {
  local claim=$1 stub_pid ignored
  stub_pid=$(pane_rig_at "$(pane_rig_report "$claim")" pid)
  ignored=$(awk '$1 == "SigIgn:" { print $2 }' "/proc/$stub_pid/status") ||
    fail "the signals that the stub of $claim, pid $stub_pid, ignores could not be read"
  ((0x$ignored & 1 << 14)) ||
    fail "the stub of $claim, pid $stub_pid, does not ignore SIGTERM: its SigIgn is $ignored"
}

the_daemon_kills_the_pane() {
  local claim=$1 stub_pid shim_pid pane_pid pane_start pane panes said processes pid start started elapsed grace_ms=$((stop_grace * 1000))
  stub_pid=$(pane_rig_at "$(pane_rig_report "$claim")" pid)
  shim_pid=$(proc_parent "$stub_pid")
  pane_pid=$(pane_rig_pane_pid "$claim") || fail "the pane of the claim $claim is gone"
  pane_start=$(proc_start "$pane_pid")
  pane=$(pane_rig_at "$(pane_rig_claim "$claim")" locator.tmux.pane)
  processes=$(printf '%s %s\n' "$pane_pid" "$pane_start" && proc_descendants "$pane_pid" "$pane_start") ||
    fail "the processes of the pane $pane of $claim could not be read"
  for pid in "$shim_pid" "$stub_pid"; do
    grep -q "^$pid " <<<"$processes" ||
      fail "the pane $pane of $claim holds no process $pid, its shim or its stub: $processes"
  done
  keep_what_the_pane_says "$claim" "$pane"
  TMUX_TMPDIR=$tmux_tmpdir tmux -L "$daemon_socket" send-keys -t "$pane" C-s ||
    fail "Ctrl-S could not be sent to the pane $pane of $claim"
  started=$(date +%s%3N)
  pane_rig_stop "$claim"
  elapsed=$(($(date +%s%3N) - started))
  panes=$(TMUX_TMPDIR=$tmux_tmpdir tmux -L "$daemon_socket" list-panes -a -F '#{pane_id}') ||
    fail "the panes of the daemon's tmux server could not be listed after the stop of $claim"
  if grep -qxF "$pane" <<<"$panes"; then
    what_the_stop_left
    fail "the stop of $claim returned after ${elapsed}ms and left its pane $pane, so the daemon did not kill it"
  fi
  # shellcheck disable=SC2034 # until_true (lib/rig.sh) runs it when a wait below gives up
  timeout_hook=what_the_stop_left
  while read -r pid start; do
    until_true 60 "the process $pid of the pane of $claim to be gone" pane_user_box_gone "$pid" "$start"
  done <<<"$processes"
  ! grep -qsF "$shim_stops_its_tree" "$said" ||
    fail "the shim of $claim said in its pane, whose output is $said, that it stops the process tree, so Ctrl-S had not stopped the terminal it writes to"
  [ "$elapsed" -ge "$grace_ms" ] ||
    fail "the stop of $claim took ${elapsed}ms, less than its ${grace_ms}ms stop grace, though Ctrl-S had stopped the terminal its shim writes to before it stops anything"
  observed "the stop of $claim took ${elapsed}ms, the whole of its ${grace_ms}ms stop grace, because its stub ignored SIGTERM and the end of its input and its shim hung on a terminal that Ctrl-S had stopped, and the daemon then killed the pane: all $(wc -l <<<"$processes") processes of it are gone, the shim $shim_pid and the stub $stub_pid among them"
}

the_run() {
  local report claim token first second third
  pane_user_box_daemon pane-user-sudo pane-user-sudo "${PANE_USER_SUDO_EVIDENCE_DIR:-}" \
    "worker_stop_timeout_seconds: $stop_grace"

  begin the-panes
  pane_rig_reads "$work/legion.yaml" "$work/operator-token" "$nats_token" "$pgpass" "$client_key" \
    "/proc/$daemon_pid/environ"
  pane_rig_ignores_sigterm "$second_issue"
  pane_rig_ignores_sigterm "$third_issue"
  token=$(pane_rig_spawn "$tree" "$tree" architect)
  first=$(pane_rig_spawn "$tree" "$first_issue" implementer)
  second=$(pane_rig_spawn "$tree" "$second_issue" tester)
  third=$(pane_rig_spawn "$tree" "$third_issue" reviewer)
  note "the tree's root claim is $token; the stops are read on $first, $second and $third"
  for claim in "$token" "$first" "$second" "$third"; do
    until_true 180 "the pane of the claim $claim to be recorded" pane_rig_pane_pid "$claim"
    until_true 180 "the stub of the claim $claim to write its report" pane_rig_report "$claim"
  done
  pass

  begin each-pane-is-the-pane-users
  for claim in "$token" "$first" "$second" "$third"; do
    report=$(pane_rig_report "$claim") || fail "the stub of the claim $claim wrote no report"
    printf '%s\n' "$report" >"$evidence/answers/report-$claim.json"
    the_pane_user_ran_it "stub of $claim" "$report"
    the_pane_read_what_it_may "stub of $claim" "$report"
  done
  pass

  begin the-daemon-finds-each-pane
  note "waiting $((2 * probe_interval))s, two of the daemon's probe intervals, before reading the claims back"
  sleep "$((2 * probe_interval))"
  for claim in "$token" "$first" "$second" "$third"; do
    the_daemon_found_it "$claim"
  done
  pass

  begin the-first-claim-is-stopped
  the_shim_stops "$first" ""
  pass

  begin the-second-claim-is-killed
  the_stub_ignores_sigterm "$second"
  the_shim_stops "$second" "its stub ignored SIGTERM and the end of its input, and "
  pass

  begin the-third-claim-is-killed-by-the-daemon
  the_stub_ignores_sigterm "$third"
  the_daemon_kills_the_pane "$third"
  pass

  begin the-pane-user-has-nothing-left
  pane_rig_close "$token"
  until_true 120 "every process of the pane user $pane_account to be gone" pane_user_box_nothing_left
  observed "with the tree closed, ps -u $pane_account lists no process at all"
  pass

  begin the-go-rows-under-the-sudo-rule
  mkdir -p "$work/gotmp"
  chmod a+x "$work/gotmp"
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
  the_go_row internal/runtime/tmux TestRealTmuxALauncherPaneUnderThePaneUser || true
  the_go_row internal/daemon TestRealBootProbeThroughTheSudoRule || true
  the_go_row cmd/legion TestTheRealSwitchRoundTripsEachOpWithTheHost || true
  the_go_row cmd/legion TestTheRealSwitchEndsAHelperThatWillNotStop || true
  the_go_row cmd/legion TestTheRealSwitchReapsItsOwnSudoWhereTheEndFails || true
  the_go_row cmd/legion TestTheRealSwitchEndsAWaitForAHeldClonesLockAtTheActsDeadline || true
  [ "${#go_rows_failed[@]}" -eq 0 ] ||
    fail "${#go_rows_failed[@]} of the eight Go rows did not pass: ${go_rows_failed[*]}; see each one's log under $evidence/logs"
  pass
}

if [ "$phase" = daemon-user ]; then
  the_run
  run_end
else
  trap 'pane_rig_cleanup "$?"' EXIT
  provision_the_box
fi
