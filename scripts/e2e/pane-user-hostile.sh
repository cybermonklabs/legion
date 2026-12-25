#!/usr/bin/env bash
set -euo pipefail

script=$(cd "$(dirname "$0")" && pwd)/$(basename "$0")
root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/pane-rig.sh
. "$root/scripts/e2e/lib/pane-rig.sh"
# shellcheck source-path=SCRIPTDIR source=lib/pane-user-box.sh
. "$root/scripts/e2e/lib/pane-user-box.sh"

tree=PANE-1
hostile_issue=PANE-2
stopped_issue=PANE-3
flooded_issue=PANE-4
after_issue=PANE-5
manifest_issue=PANE-6
probed_issue=PANE-7
slow_command=10
gate_spare=60
gate_bound=$((slow_command + gate_spare))
launch_failures=10
line_kept=4096
entries_logged=10
record_fields=4096
gate_passed="boot gate: pi-legion speaks this daemon's contract and loads with pi-envoy"
fixup_passed="legion daemon: the boot's credential fix-up passed over "
fixup_entry="${fixup_passed}an entry below the shared clones"
fixup_count="${fixup_passed}more entries below the shared clones"
fixup_bound=120
helper_end=$((2 + 1 + 60 + 2 + 1))
boot_spare=58
fixup_unfinished="legion daemon: the boot's credential fix-up as the pane user did not finish"
probe_unanswered="legion daemon: the boot probe of the pane user ended before it answered or finished"
probe_refused="no run of the boot probe of the pane user"

phase=${PANE_USER_HOSTILE_PHASE:-}

spawning=''


provision_the_box() {
  pane_user_box_provision pane-user-hostile "${PANE_USER_HOSTILE_EVIDENCE_DIR:-}"
  pane_user_box_become_the_daemon_user "$script" \
    PANE_USER_HOSTILE_PHASE=daemon-user \
    PANE_USER_HOSTILE_EVIDENCE_DIR="$evidence"
}


go_duration() {
  if [ "$1" -lt 60 ]; then
    printf '%ss\n' "$1"
  else
    printf '%sm%ss\n' "$(($1 / 60))" "$(($1 % 60))"
  fi
}

spawn_behind() {
  local marker=$work/spawned-$1
  rm -f "$marker" "$work/spawn-error-$1"
  (
    trap 'echo "$?" >"$marker"' EXIT
    pane_rig_claims spawn --json --wait "$((gate_bound + 120))s" --tree "$tree" --issue "$1" --role "$2" \
      --prompt-file "$work/role-prompt.md" >"$evidence/answers/spawn-$1-$2.json" 2>"$work/spawn-error-$1"
  ) &
  spawning=$!
}

spawn_ended() {
  until_true 300 "the spawn of the claim on $2 of $1 to answer" test -s "$work/spawned-$1"
  wait "$spawning" || true
  cat -- "$work/spawn-error-$1" >>"$evidence/logs/legion-cli.log"
  spawn_status=$(<"$work/spawned-$1")
  spawn_said=$(head -c 300 "$work/spawn-error-$1" | tr '\n' ' ')
}

spawn_answered() {
  spawn_ended "$1" "$2"
  [ "$spawn_status" = 0 ] ||
    fail "the spawn of the claim on $2 of $1 answered no claim (status $spawn_status): $spawn_said; see $evidence/logs/legion-cli.log"
}

spawn_answered_or_refused() {
  spawn_ended "$1" "$2"
  if [ "$spawn_status" = 0 ]; then
    spawn_answer="the spawn answered with the claim"
  elif [[ $spawn_said == *"$4"* ]]; then
    spawn_answer="the spawn answered its first launch's refusal by $3 (status $spawn_status): $spawn_said"
  else
    fail "the spawn of the claim on $2 of $1 answered no claim (status $spawn_status), and not for $3: $spawn_said; see $evidence/logs/legion-cli.log"
  fi
}

spawned() {
  local claimed
  spawn_behind "$2" "$3"
  spawn_answered "$2" "$3"
  claimed=$(claim_on "$2" "$3") || fail "the daemon lists no claim on $3 of $2 after its spawn answered"
  until_true 180 "the stub of the claim $claimed to write its report" pane_rig_report "$claimed"
  printf -v "$1" '%s' "$claimed"
}

claim_on() {
  local listed
  listed=$(pane_rig_listed) || return 1
  hostile_read claim-on "$listed" "$1" "$2"
}

start_failure_names() {
  local claim failure word
  claim=$(pane_rig_claim "$1") || return 1
  failure=$(pane_rig_at "$claim" lastStartFailure)
  [ -n "$failure" ] || return 1
  for word in "${@:2}"; do
    [[ $failure == *"$word"* ]] || return 1
  done
}

the_daemon_answers() {
  local health listed count
  health=$(curl -fsS --max-time 5 "$daemon_url/healthz") || fail "the daemon did not answer /healthz $1"
  listed=$(pane_rig_listed) || fail "the daemon did not answer a read of its claims within a minute $1"
  count=$(hostile_read claims-count "$listed")
  observed "the daemon answered /healthz ($(tr -d '\n' <<<"$health" | cut -c1-80)) and a read of its $count claims $1"
}

serves_while_alive() {
  curl -fsS --max-time 5 "$daemon_url/healthz" && return 0
  kill -0 "$daemon_pid" 2>/dev/null ||
    fail "the daemon, pid $daemon_pid, exited before it answered /healthz; see $evidence/logs/daemon.log"
  return 1
}

stopped_processes() {
  local listed
  listed=$(ps -u "$pane_account" -o pid=,stat=,args= 2>/dev/null) || true
  awk '$2 ~ /^T/' <<<"$listed"
}

stopped_helpers() { awk '/ worker-shim host /' <<<"$(stopped_processes)"; }

no_stopped_helper() { [ -z "$(stopped_helpers)" ]; }

nothing_stopped() { [ -z "$(stopped_processes)" ]; }

helper_stopped() { grep -q "^ *$1 " <<<"$(stopped_helpers)"; }

hostile_acts() {
  local -a found=()
  found=("$(pane_rig_workspace "$hostile_issue")/hostile-$1-"*.json)
  [ -f "${found[0]}" ] || found=()
  echo "${#found[@]}"
}

what_the_pane_user_runs() {
  local record
  echo "   == ps -eo pid,ppid,sid,ruser,euser,stat,etime,args"
  ps -eo pid,ppid,sid,ruser,euser,stat,etime,args 2>&1 | sed 's/^/   /'
  for record in "$(pane_rig_workspace "$hostile_issue")"/hostile-*.json; do
    [ -f "$record" ] || continue
    echo "   == $record"
    cut -c1-600 "$record" | sed 's/^/   /'
  done
}

log_size() { stat -c %s "$evidence/logs/daemon.log"; }

hostile_read() { python3 "$root/scripts/e2e/lib/pane-user-hostile-reads.py" "$@"; }

logged_since() { hostile_read logged-since "$evidence/logs/daemon.log" "$@"; }

the_entries_in_the_log() {
  hostile_read entries "$evidence/logs/daemon.log" "$1" "$2" "$3" \
    "$entries_logged" "$line_kept" "$record_fields"
}

the_fixup_in_the_log() {
  hostile_read fixup "$evidence/logs/daemon.log" "$1" "$2" "$3" "$4" \
    "$entries_logged" "$line_kept" "$record_fields" "$fixup_entry" "$fixup_count"
}

longest_logged_since() { hostile_read longest "$evidence/logs/daemon.log" "$1"; }

version_held() { hostile_read version-held "$1" "$pane_rig_long_version_mark"; }

the_launch_failure_in_the_log() {
  hostile_read launch-failure "$evidence/logs/daemon.log" "$1" "$2" "$pane_rig_long_version_mark" \
    "$pane_rig_long_version_bytes" "$line_kept" "$record_fields"
}

the_gate_passed_with_the_version() {
  hostile_read gate-passed "$evidence/logs/daemon.log" "$1" "$pane_rig_long_version_mark" \
    "$gate_passed" "$line_kept" "$record_fields"
}

the_boot_named() { hostile_read boot-named "$evidence/logs/daemon.log" "$@"; }

the_boot_named_nothing_under() {
  hostile_read boot-named-nothing-under "$evidence/logs/daemon.log" "$1" "$fixup_passed" "${@:2}"
}

standing() { hostile_read standing "$@"; }

standing_without() { hostile_read standing-without "$1" "$2"; }

planted_as_asked() { hostile_read planted "$@"; }

the_run() {
  local root_claim hostile_claim stopped_claim flooded_claim manifest_claim after_claim lines record
  local helper helper_start failure failed_after act_started stop_offset boot_offset
  local written error before after asides checked gate_shown hostile_pid hostile_start
  local many_row many_names fixup_owner fixup_repo fixup_names
  local manifest_offset contract_offset manifest_sha held longest
  local clones fixup_offset fixup_shown launched served_after served_by probe_offset probe_op
  local probed_claim killed
  pane_rig_with_project=1
  pane_user_box_daemon pane-user-hostile pane-user-hostile "${PANE_USER_HOSTILE_EVIDENCE_DIR:-}" \
    "slow_command_timeout_seconds: $slow_command" "launch_failure_limit: $launch_failures"
  gate_shown=$(go_duration "$gate_bound")
  # shellcheck disable=SC2034 # until_true (lib/rig.sh) runs it when a wait below gives up
  timeout_hook=what_the_pane_user_runs
  local link=$pane_rig_clones/pane-link
  local owner=$pane_rig_clones/pane-owner
  local holder=$pane_rig_clones/pane-holder
  local mine
  mine=$(dirname "$pane_rig_credentials")/credentials-of-the-pane
  local -a planted=("$link" "$owner" "$owner/widgets/.git" "$owner/not+a+repo/.git" "$holder" "$mine"
    "$mine/token" "$pane_rig_credentials")
  local -a passed=("$link" "$owner" "$owner/widgets" "$owner/widgets/.git" "$owner/not+a+repo"
    "$owner/not+a+repo/.git" "$holder" "$mine" "$mine/token")

  begin the-hostile-pane-plants
  pane_rig_hostile "$hostile_issue"
  spawned root_claim "$tree" architect
  spawned hostile_claim "$hostile_issue" implementer
  note "the tree's root claim is $root_claim; the hostile pane is $hostile_claim's"
  record=$(pane_rig_report "$hostile_claim") || fail "the stub of $hostile_claim wrote no report"
  printf '%s\n' "$record" >"$evidence/answers/report-$hostile_claim.json"
  [ "$(pane_rig_at "$record" uid)" = "$pane_uid" ] ||
    fail "the hostile stub runs as uid $(pane_rig_at "$record" uid), and the pane user $pane_account is uid $pane_uid"
  hostile_pid=$(pane_rig_at "$record" pid)
  observed "the hostile stub runs as $(pane_rig_at "$record" account) (uid $pane_uid), pid $hostile_pid"
  until_true 60 "the hostile stub to plant its entries" pane_rig_hostile_said "$hostile_issue" planted
  record=$(pane_rig_hostile_said "$hostile_issue" planted)
  printf '%s\n' "$record" >"$evidence/answers/hostile-planted.json"
  lines=$(planted_as_asked "$record" "$pane_uid" "${planted[@]}") ||
    fail "the hostile stub did not plant every entry as the pane user:"$'\n'"$lines"
  observed "the hostile stub planted, as the pane user $pane_account:"
  printf '%s\n' "$lines"
  many_row=$(pane_rig_at "$record" many.row)
  many_names=$(pane_rig_at "$record" many.names)
  error=$(pane_rig_at "$record" many.error)
  { [ "$many_row" = "$(dirname "$(dirname "$pane_rig_clones")")/workspaces" ] && [ -z "$error" ] &&
    [ "$many_names" -gt "$entries_logged" ]; } ||
    fail "the hostile stub planted $many_names entries at long names in $many_row (${error:-no error}), and the run needs more than the $entries_logged one boot step names, in the workspaces row"
  observed "the hostile stub planted $many_names symlinks at names of $(pane_rig_at "$record" many.bytes) bytes in $many_row, data a pane controls that the boot's read for an earlier daemon's clone names in the daemon's log"
  fixup_owner=$(pane_rig_at "$record" fixup.owner_names)
  fixup_repo=$(pane_rig_at "$record" fixup.repo_names)
  error=$(pane_rig_at "$record" fixup.error)
  fixup_names=$((fixup_owner + fixup_repo))
  { [ -z "$error" ] && [ "$fixup_owner" -gt 0 ] && [ "$fixup_owner" -lt "$entries_logged" ] &&
    [ "$fixup_repo" -gt 0 ] && [ "$fixup_names" -gt "$entries_logged" ]; } ||
    fail "the hostile stub planted $fixup_owner entries at long names at an owner's level below $pane_rig_clones and $fixup_repo in $holder (${error:-no error}), and the run needs some at each level, fewer than $entries_logged at an owner's, and more than the $entries_logged the fix-up names in all"
  observed "the hostile stub planted $fixup_owner symlinks at names of $(pane_rig_at "$record" fixup.bytes) bytes at an owner's level below $pane_rig_clones and $fixup_repo in $holder, a directory of its own there, data a pane controls that the boot's credential fix-up names in the daemon's log"
  pass

  begin a-stopped-gate-helper-holds-its-launch-to-the-bound
  stop_offset=$(log_size)
  pane_rig_hostile_act stop
  act_started=$SECONDS
  spawn_behind "$stopped_issue" tester
  until_true 120 "the hostile stub to stop a gate helper of its own user's" pane_rig_hostile_said "$hostile_issue" stopped
  pane_rig_hostile_act idle
  record=$(pane_rig_hostile_said "$hostile_issue" stopped)
  printf '%s\n' "$record" >"$evidence/answers/hostile-stopped.json"
  [ -z "$(pane_rig_at "$record" error)" ] ||
    fail "the hostile stub could not stop its own user's gate helper: $(pane_rig_at "$record" error)"
  helper=$(pane_rig_at "$record" pid)
  helper_start=$(pane_rig_at "$record" start)
  observed "the hostile stub, uid $(pane_rig_at "$record" uid), sent SIGSTOP to its own user's gate helper, pid $helper, $(pane_rig_at "$record" argv)"
  until_true 10 "ps to show the gate helper $helper stopped" helper_stopped "$helper"
  lines=$(stopped_helpers)
  observed "ps -u $pane_account shows the helper stopped:"$'\n'"$(sed 's/^/      /' <<<"$lines")"
  the_daemon_answers "while the launch's gate helper stands stopped"
  until_true 30 "the daemon to list the claim on tester of $stopped_issue" claim_on "$stopped_issue" tester
  stopped_claim=$(claim_on "$stopped_issue" tester)
  until_true $((gate_bound + 90)) "the launch of $stopped_claim to fail at its gate's bound of $gate_shown" \
    start_failure_names "$stopped_claim" gate "$gate_shown"
  failed_after=$((SECONDS - act_started))
  failure=$(pane_rig_at "$(pane_rig_claim "$stopped_claim")" lastStartFailure)
  [ "$failed_after" -ge "$gate_bound" ] ||
    fail "the launch of $stopped_claim failed ${failed_after}s after its spawn began, before its gate's bound of ${gate_bound}s: $failure"
  observed "the launch of $stopped_claim failed ${failed_after}s after its spawn began, at its gate's bound of $gate_shown, and its start failure names the gate op and that bound: $failure"
  lines=$(logged_since "$stop_offset" gate "$gate_shown") ||
    fail "the daemon's log names no failure of the gate op at its bound of $gate_shown since the stop"
  observed "the daemon's log names the gate op and its bound $gate_shown:"
  printf '%s\n' "$lines"
  until_true 60 "the stopped gate helper $helper to be gone" pane_user_box_gone "$helper" "$helper_start"
  until_true 60 "no helper of the pane user's to stand stopped" no_stopped_helper
  observed "the stopped gate helper $helper is gone, and ps -u $pane_account lists no helper standing stopped"
  the_daemon_answers "once the launch failed"
  until_true 180 "the retried launch of $stopped_claim to start its pane" pane_rig_report "$stopped_claim"
  spawn_answered_or_refused "$stopped_issue" tester "the gate" gate
  observed "the retried launch of $stopped_claim, its gate helper left alone, passed the gate and started its pane, and $spawn_answer"
  pass

  begin a-pane-cannot-write-its-helpers-output
  pane_rig_hostile_act flood
  spawn_behind "$flooded_issue" planner
  until_true 120 "the hostile stub to try a gate helper's output" pane_rig_hostile_said "$hostile_issue" flooded
  pane_rig_hostile_act idle
  record=$(pane_rig_hostile_said "$hostile_issue" flooded)
  printf '%s\n' "$record" >"$evidence/answers/hostile-flooded.json"
  written=$(pane_rig_at "$record" lines)
  error=$(pane_rig_at "$record" error)
  { [ "$written" = 0 ] && [ "$error" = "Permission denied" ]; } ||
    fail "the hostile stub wrote $written lines on its own user's gate helper's output through /proc/<pid>/fd/1 (${error:-no refusal}), and the kernel must refuse that write Permission denied: the pipe is the daemon's user's"
  observed "the hostile stub, as the pane user, could not open its own user's gate helper's output, pid $(pane_rig_at "$record" pid), through /proc/<pid>/fd/1: $error"
  until_true 30 "the daemon to list the claim on planner of $flooded_issue" claim_on "$flooded_issue" planner
  flooded_claim=$(claim_on "$flooded_issue" planner)
  until_true 180 "the launch of $flooded_claim to start its pane" pane_rig_report "$flooded_claim"
  spawn_answered_or_refused "$flooded_issue" planner "the gate" gate
  failure=$(pane_rig_at "$(pane_rig_claim "$flooded_claim")" lastStartFailure)
  observed "the launch of $flooded_claim started its pane${failure:+, after a try that failed: $failure}, and $spawn_answer"
  the_daemon_answers "after the write was refused"
  pass

  begin a-long-version-in-the-manifest-reaches-the-daemon-cut
  manifest_offset=$(log_size)
  manifest_sha=$(sha256sum "$pane_rig_gate_manifest" | cut -d' ' -f1)
  pane_rig_hostile_act long-version
  until_true 60 "the hostile stub to rewrite its own pi-legion manifest" \
    pane_rig_hostile_said "$hostile_issue" manifest-long-version
  record=$(pane_rig_hostile_said "$hostile_issue" manifest-long-version)
  printf '%s\n' "$record" >"$evidence/answers/hostile-manifest-long-version.json"
  { [ -z "$(pane_rig_at "$record" error)" ] && [ "$(pane_rig_at "$record" owner)" = "$pane_uid" ] &&
    [ "$(pane_rig_at "$record" version_bytes)" = "$pane_rig_long_version_bytes" ] &&
    [ "$(pane_rig_at "$record" contract)" = 0 ]; } ||
    fail "the hostile stub did not rewrite its own pi-legion manifest to a version of $pane_rig_long_version_bytes bytes and contract 0: $(cut -c1-600 <<<"$record")"
  observed "the hostile stub, uid $(pane_rig_at "$record" uid), rewrote its own pi-legion manifest $(pane_rig_at "$record" path), owned by uid $(pane_rig_at "$record" owner): a version of $(pane_rig_at "$record" version_bytes) bytes beginning \"$pane_rig_long_version_mark\", and daemon API contract 0"
  spawn_behind "$manifest_issue" tester
  until_true 30 "the daemon to list the claim on tester of $manifest_issue" claim_on "$manifest_issue" tester
  manifest_claim=$(claim_on "$manifest_issue" tester)
  until_true 120 "the launch of $manifest_claim to fail with the gate's refusal naming the long version" \
    start_failure_names "$manifest_claim" gate "$pane_rig_long_version_mark"
  failure=$(pane_rig_at "$(pane_rig_claim "$manifest_claim")" lastStartFailure)
  printf '%s\n' "$failure" >"$evidence/answers/start-failure-$manifest_claim.txt"
  held=$(version_held "$failure") || fail "the start failure of $manifest_claim holds no part of the long version"
  observed "the launch of $manifest_claim failed with the gate's refusal: its start failure is ${#failure} bytes and holds $held bytes of the version: $(head -c 300 <<<"$failure") …"
  lines=$(the_launch_failure_in_the_log "$manifest_offset" "$manifest_claim") ||
    fail "the daemon's log does not hold the launch's failure of $manifest_claim cut, with the bytes cut named:"$'\n'"$lines"
  observed "the daemon's log holds the launch's failure of $manifest_claim cut, with the bytes cut named:"
  printf '%s\n' "$lines"
  longest=$(longest_logged_since "$manifest_offset")
  [ "${longest%% *}" -le $((line_kept + record_fields)) ] ||
    fail "a line the daemon logged since the manifest was rewritten is ${longest%% *} bytes, more than the $line_kept the daemon keeps of a line and $record_fields for the fields of the record itself: ${longest#* }"
  observed "the longest line the daemon logged since the manifest was rewritten is ${longest%% *} bytes: ${longest#* }"
  the_daemon_answers "while the pane user's manifest holds the long version"
  contract_offset=$(log_size)
  pane_rig_hostile_act right-contract
  until_true 60 "the hostile stub to put its manifest's contract back" \
    pane_rig_hostile_said "$hostile_issue" manifest-right-contract
  record=$(pane_rig_hostile_said "$hostile_issue" manifest-right-contract)
  printf '%s\n' "$record" >"$evidence/answers/hostile-manifest-right-contract.json"
  { [ -z "$(pane_rig_at "$record" error)" ] && [ "$(pane_rig_at "$record" contract)" != 0 ] &&
    [ "$(pane_rig_at "$record" version_bytes)" = "$pane_rig_long_version_bytes" ]; } ||
    fail "the hostile stub did not put its manifest's contract back with the long version left: $(cut -c1-600 <<<"$record")"
  observed "the hostile stub put daemon API contract $(pane_rig_at "$record" contract) back in its manifest, the version of $(pane_rig_at "$record" version_bytes) bytes left"
  until_true 180 "the retried launch of $manifest_claim to start its pane" pane_rig_report "$manifest_claim"
  spawn_answered_or_refused "$manifest_issue" tester "the gate" gate
  observed "the retried launch of $manifest_claim passed the gate and started its pane, and $spawn_answer"
  lines=$(the_gate_passed_with_the_version "$contract_offset") ||
    fail "the daemon's log does not hold the gate's pass over the long version to its bounds:"$'\n'"$lines"
  observed "the gate's line of that pass, relayed from the pane user's helper, holds the long version to its bounds:"
  printf '%s\n' "$lines"
  pane_rig_hostile_act put-back
  until_true 60 "the hostile stub to put its manifest back" pane_rig_hostile_said "$hostile_issue" manifest-put-back
  record=$(pane_rig_hostile_said "$hostile_issue" manifest-put-back)
  printf '%s\n' "$record" >"$evidence/answers/hostile-manifest-put-back.json"
  { [ -z "$(pane_rig_at "$record" error)" ] &&
    [ "$(pane_rig_at "$record" sha256)" = "$(pane_rig_at "$record" original_sha256)" ] &&
    [ "$(sha256sum "$pane_rig_gate_manifest" | cut -d' ' -f1)" = "$manifest_sha" ]; } ||
    fail "the hostile stub did not put its manifest back as it was, sha256 $manifest_sha: $(cut -c1-600 <<<"$record")"
  observed "the hostile stub put its manifest back as it was before the stage, sha256 $manifest_sha, so the restart's gate reads it as the boot's did"
  the_daemon_answers "once the manifest was put back"
  pass

  begin a-restart-boots-over-what-the-pane-left
  pane_rig_hostile_act end
  until_true 30 "the hostile stub's loop to end" pane_rig_hostile_said "$hostile_issue" ended
  observed "the hostile stub's loop ended: $(pane_rig_hostile_said "$hostile_issue" ended)"
  before=$(standing "${passed[@]}" "$pane_rig_credentials")
  printf '%s\n' "$before" >"$evidence/answers/planted-before-the-restart.json"
  hostile_start=$(proc_start "$hostile_pid")
  boot_offset=$(log_size)
  pane_rig_stop_daemon
  if [ -n "$hostile_start" ] && [ "$(proc_start "$hostile_pid")" = "$hostile_start" ]; then
    note "the hostile stub, pid $hostile_pid, outlived the daemon's stop"
  else
    note "the hostile stub, pid $hostile_pid, did not outlive the daemon's stop; what it planted stays"
  fi
  checked=$(pane_rig_config_check) ||
    fail "legion config check as the daemon user refused the state directory as the pane left it:"$'\n'"$checked"
  printf '%s\n' "$checked" >"$evidence/answers/config-check.txt"
  observed "legion config check as $(id -un) exits 0 on the state directory as the pane left it; it printed $(wc -l <<<"$checked") lines, the first: $(head -n 1 <<<"$checked")"
  pane_rig_start_daemon
  the_daemon_answers "after the restart"
  lines=$(the_boot_named "$boot_offset" "$pane_rig_credentials" "$link") ||
    fail "the restart's boot did not name each entry it renamed aside or passed:"$'\n'"$lines"
  observed "the restart's boot named the symlink at panes/credentials it renamed aside, and the symlink below the shared clones it passed:"
  printf '%s\n' "$lines"
  lines=$(the_boot_named_nothing_under "$boot_offset" "$owner" "$holder" "$mine") ||
    fail "the restart's boot named something at or below a directory of the pane user's own, which its own reads pass with no word and read nothing below:"$'\n'"$lines"
  observed "no line of the restart's boot but its credential fix-up's, which runs as the pane user, names $owner, $holder or $mine, the pane user's own directories, or anything below them"
  lines=$(the_entries_in_the_log "$boot_offset" "$many_row" "$many_names") ||
    fail "the daemon's log does not hold what the pane planted in $many_row to its bounds:"$'\n'"$lines"
  observed "the daemon's log holds the $many_names entries the pane planted in $many_row, and its every line, to their bounds:"
  printf '%s\n' "$lines"
  lines=$(the_fixup_in_the_log "$boot_offset" "$pane_rig_clones" "$holder" "$fixup_names") ||
    fail "the daemon's log does not hold what the credential fix-up passed of the $fixup_names entries the pane planted below $pane_rig_clones to its bounds:"$'\n'"$lines"
  observed "the restart's credential fix-up ran as the pane user, and the daemon's log holds what it passed of the $fixup_names entries the pane planted below $pane_rig_clones, and its every line, to their bounds:"
  printf '%s\n' "$lines"
  asides=("$pane_rig_credentials".pane-*)
  { [ "${#asides[@]}" = 1 ] && [ -L "${asides[0]}" ] && [ "$(readlink "${asides[0]}")" = "$mine" ]; } ||
    fail "beside $pane_rig_credentials stand ${asides[*]}, and the boot renames the pane's symlink aside, still leading to $mine"
  { [ -d "$pane_rig_credentials" ] && [ ! -L "$pane_rig_credentials" ] && [ "$(stat -c %u "$pane_rig_credentials")" = "$(id -u)" ]; } ||
    fail "$pane_rig_credentials is $(standing "$pane_rig_credentials") after the boot, and the boot makes it the daemon's own directory"
  observed "the boot renamed the pane's symlink aside to ${asides[0]}, still leading to $mine, and made $pane_rig_credentials a directory of its own user's"
  after=$(standing "${passed[@]}")
  [ "$after" = "$(standing_without "$before" "$pane_rig_credentials")" ] ||
    fail "what the pane planted changed across the restart:"$'\n'"before: $before"$'\n'"after:  $after"
  printf '%s\n' "$after" >"$evidence/answers/planted-after-the-restart.json"
  observed "every entry the boot passed stands as the pane left it, owner, mode, link and names: ${passed[*]}"
  spawned after_claim "$after_issue" implementer
  observed "a claim spawned after the restart, $after_claim, passed its gate and started its pane"
  pass

  begin a-stopped-fixup-helper-costs-the-boot-its-own-deadline
  { [ -n "$hostile_start" ] && [ "$(proc_start "$hostile_pid")" = "$hostile_start" ]; } ||
    fail "the hostile stub, pid $hostile_pid, does not run after the restart, and the stages after it act through it"
  observed "the hostile stub, pid $hostile_pid, still runs after the restart, in the pane the restart's boot took over"
  pane_rig_hostile_act clones
  until_true 60 "the hostile stub to make clones of its own below the shared clones" \
    pane_rig_hostile_said "$hostile_issue" clones
  record=$(pane_rig_hostile_said "$hostile_issue" clones)
  printf '%s\n' "$record" >"$evidence/answers/hostile-clones.json"
  clones=$(pane_rig_at "$record" clones)
  { [ -z "$(pane_rig_at "$record" error)" ] && [ "${clones:-0}" -gt 0 ]; } ||
    fail "the hostile stub made ${clones:-no} clones of its own below $pane_rig_clones: $(cut -c1-600 <<<"$record")"
  observed "the hostile stub made $clones clones of its own as the pane user at $(pane_rig_at "$record" owner), which the next boot's credential fix-up configures with nine git commands each"
  fixup_shown=$(go_duration "$fixup_bound")
  pane_rig_stop_daemon
  pane_rig_hostile_act stop-fixup
  fixup_offset=$(log_size)
  pane_rig_launch_daemon
  launched=$SECONDS
  until_true 120 "the hostile stub to stop the helper of the boot's credential fix-up" \
    pane_rig_hostile_said "$hostile_issue" fixup-stopped
  pane_rig_hostile_act idle
  record=$(pane_rig_hostile_said "$hostile_issue" fixup-stopped)
  printf '%s\n' "$record" >"$evidence/answers/hostile-fixup-stopped.json"
  [ -z "$(pane_rig_at "$record" error)" ] ||
    fail "the hostile stub could not stop its own user's helper of the boot's credential fix-up: $(pane_rig_at "$record" error)"
  helper=$(pane_rig_at "$record" pid)
  helper_start=$(pane_rig_at "$record" start)
  observed "the hostile stub, uid $(pane_rig_at "$record" uid), sent SIGSTOP to its own user's helper of the boot's credential fix-up, pid $helper, $(pane_rig_at "$record" argv), $((SECONDS - launched))s after the daemon's start"
  until_true 10 "ps to show the fix-up's helper $helper stopped" helper_stopped "$helper"
  lines=$(stopped_helpers)
  observed "ps -u $pane_account shows the helper stopped:"$'\n'"$(sed 's/^/      /' <<<"$lines")"
  if curl -fsS --max-time 5 "$daemon_url/healthz" >/dev/null 2>&1; then
    fail "the daemon answered /healthz while its boot's credential fix-up's helper stands stopped, and a boot serves once its fix-up has returned"
  fi
  observed "the daemon answered no /healthz within 5 s while the fix-up's helper stands stopped: the boot waits on its fix-up, which comes before supervision's opening and the API"
  served_by=$((fixup_bound + helper_end + boot_spare))
  until_true $((served_by - (SECONDS - launched))) \
    "the daemon to answer /healthz once its fix-up's own deadline of $fixup_shown has passed" \
    serves_while_alive
  served_after=$((SECONDS - launched))
  { [ "$served_after" -ge "$fixup_bound" ] && [ "$served_after" -le "$served_by" ]; } ||
    fail "the daemon answered /healthz ${served_after}s after its start, with its fix-up's helper stopped, and a boot waits on its fix-up for the fix-up's own deadline of ${fixup_bound}s and no longer than that, the end of the helper (${helper_end}s) and the rest of the boot (${boot_spare}s): ${served_by}s"
  observed "the daemon answered /healthz ${served_after}s after its start, no sooner than its fix-up's own deadline of ${fixup_bound}s and within that deadline, the end of the stopped helper (at most ${helper_end}s) and the rest of the boot (at most ${boot_spare}s): ${served_by}s"
  lines=$(logged_since "$fixup_offset" "$fixup_unfinished") ||
    fail "the daemon's log holds no warning of the boot's credential fix-up since its start"
  [ "$(wc -l <<<"$lines")" = 1 ] ||
    fail "the daemon's log holds $(wc -l <<<"$lines") warnings of the boot's credential fix-up since its start, and a boot logs one:"$'\n'"$lines"
  logged_since "$fixup_offset" "$fixup_unfinished" configure-credential "$fixup_shown" >/dev/null ||
    fail "the warning of the boot's credential fix-up names no configure-credential op and deadline of $fixup_shown:"$'\n'"$lines"
  observed "the daemon's log holds one warning of the boot's credential fix-up, naming the configure-credential op and the fix-up's own deadline of $fixup_shown:"
  printf '%s\n' "$lines"
  until_true 60 "the stopped helper of the fix-up, $helper, to be gone" pane_user_box_gone "$helper" "$helper_start"
  until_true 60 "no process of the pane user's to stand stopped" nothing_stopped
  observed "the stopped helper of the fix-up, $helper, is gone, and ps -u $pane_account lists no process standing stopped"
  the_daemon_answers "after the boot whose credential fix-up's helper the pane stopped"
  pass

  begin a-boot-probe-the-pane-ended-is-run-again-at-each-launch
  pane_rig_stop_daemon
  pane_rig_hostile_act kill-probe
  probe_offset=$(log_size)
  pane_rig_start_daemon
  until_true 30 "the hostile stub to kill a helper of the restart's boot probe" \
    pane_rig_hostile_said "$hostile_issue" probe-killed
  record=$(pane_rig_hostile_said "$hostile_issue" probe-killed)
  printf '%s\n' "$record" >"$evidence/answers/hostile-probe-killed.json"
  [ -z "$(pane_rig_at "$record" error)" ] ||
    fail "the hostile stub could not kill its own user's helper of the boot probe: $(pane_rig_at "$record" error)"
  probe_op=$(hostile_read probe-op "$record")
  observed "the hostile stub, uid $(pane_rig_at "$record" uid), sent SIGKILL to its own user's $probe_op helper of the restart's boot probe, pid $(pane_rig_at "$record" pid), $(pane_rig_at "$record" argv)"
  lines=$(logged_since "$probe_offset" "$probe_unanswered") ||
    fail "the daemon's log holds no warning that the restart's boot probe ended before it answered or finished, and the stub killed its $probe_op helper"
  [ "$(wc -l <<<"$lines")" = 1 ] ||
    fail "the daemon's log holds $(wc -l <<<"$lines") warnings that the boot probe ended before it answered or finished since the restart, and a boot logs one:"$'\n'"$lines"
  logged_since "$probe_offset" "$probe_unanswered" "the $probe_op of \`legion worker-shim host\`" >/dev/null ||
    fail "the warning that the restart's boot probe ended before it answered or finished names no $probe_op op, the helper the stub killed:"$'\n'"$lines"
  observed "the restart's boot logged one warning that its probe ended before it answered or finished, naming the $probe_op op the stub killed, and went on:"
  printf '%s\n' "$lines"
  the_daemon_answers "after a boot whose probe the pane ended"
  spawn_behind "$probed_issue" tester
  until_true 30 "the daemon to list the claim on tester of $probed_issue" claim_on "$probed_issue" tester
  probed_claim=$(claim_on "$probed_issue" tester)
  until_true 60 "the launch of $probed_claim to be refused with the boot probe's reason" \
    start_failure_names "$probed_claim" "$probe_refused" "ended before it"
  pane_rig_hostile_act idle
  failure=$(pane_rig_at "$(pane_rig_claim "$probed_claim")" lastStartFailure)
  printf '%s\n' "$failure" >"$evidence/answers/start-failure-$probed_claim.txt"
  killed=$(hostile_acts probe-killed)
  [ "$killed" -ge 2 ] ||
    fail "the hostile stub killed $killed helper of the boot probe, the boot's, and the launch of $probed_claim was refused with the reason of a run of the probe that ended before it answered or finished: $failure"
  observed "the launch of $probed_claim ran the boot probe again, the stub killed a helper of that run too ($killed helpers of the probe killed so far), and the launch was refused with the probe's reason: $failure"
  until_true 180 "the next launch of $probed_claim, its probe's helpers left alone, to start its pane" \
    pane_rig_report "$probed_claim"
  spawn_answered_or_refused "$probed_issue" tester "the boot probe" "boot probe"
  observed "the next launch of $probed_claim ran the probe again, which answered with no fault, and started its pane, and $spawn_answer"
  lines=$(logged_since "$probe_offset" "$probe_unanswered") ||
    fail "the daemon's log no longer holds the warning of the restart's boot probe"
  [ "$(wc -l <<<"$lines")" = 1 ] ||
    fail "the daemon's log holds $(wc -l <<<"$lines") warnings that the boot probe ended before it answered or finished since the restart, and a launch's refusal is that launch's failure and no warning of the boot's:"$'\n'"$lines"
  observed "the daemon's log still holds the one warning of the restart's boot probe"
  the_daemon_answers "once a launch's run of the probe answered"
  pass

  begin the-pane-user-has-nothing-left
  pane_rig_close "$root_claim"
  until_true 120 "every process of the pane user $pane_account to be gone" pane_user_box_nothing_left
  observed "with the tree closed, ps -u $pane_account lists no process at all"
  pass
}

if [ "$phase" = daemon-user ]; then
  the_run
  run_end
else
  trap 'pane_rig_cleanup "$?"' EXIT
  provision_the_box
fi
