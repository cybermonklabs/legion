#!/usr/bin/env bash
set -euo pipefail
root=$(pwd -P)
out="$TMPDIR/readback-evidence"
bin="$TMPDIR/readback-bin"
mkdir -p "$out" "$bin"
subject=$(git rev-parse HEAD)
case "$1:$subject" in
  proposal:3cd5468c82196a32093ac3630ea4f3526bc9b8ee) ;;
  *) printf 'unexpected leg or subject %s %s\n' "$1" "$subject" >&2; exit 2 ;;
esac
leg=$1
parents=$(git show -s --format=%P "$subject")
test "$parents" = "d9846d8fbdee9219580937e46cb2fcb2806e0c7b 0bbca8acecd2d768072c973fb0f50ecf14aa8103"
test "$(git rev-parse HEAD^{tree})" = "676dde79d2c237305f95f3188f93acb18af343f4"
check=61f3f1c68092879a0fd8b67f4a12f28576c3ffb3c82d66cd21e5e8fed5887f7f
printf '%s\n' "$subject" > "$out/subject"
printf '%s\n' "$parents" > "$out/parents"
export LEGION_TEST_PG_DSN="$DATABASE_URL" BROKER_TEST_DATABASE_URL="$DATABASE_URL" DISPATCH_TEST_DATABASE_URL="$DATABASE_URL"
export LEGION_E2E_REPO_ROOT="$root"
export LEGION_E2E_PREBUILT_ENVOY="$bin"
mapfile -t stamp < <(bash packages/envoy/scripts/nats-server-stamp.sh)
package=$(go -C packages/daemon list -f '{{.ImportPath}}' ./internal/daemon)
go -C packages/daemon test -c -tags e2e "${stamp[@]}" -o "$bin/daemon.test" ./internal/daemon
go -C packages/envoy build -tags testhooks -o "$bin/dispatch" ./cmd/dispatch
go -C packages/envoy build -o "$bin/listener" ./cmd/listener
go -C packages/envoy build "${stamp[@]}" -o "$bin/fixturebuckets" ./internal/testnats/cmd/fixturebuckets
go -C packages/envoy build "${stamp[@]}" -o "$bin/natsd" ./internal/testnats/cmd/natsd
( cd "$bin" && sha256sum daemon.test dispatch listener fixturebuckets natsd ) | tee "$out/binaries.sha256"
for binary in "$bin"/*; do go version -m "$binary" >> "$out/buildinfo"; done
binary_hashes=$(jq -Rn '[inputs | capture("(?<sha256>[0-9a-f]{64})  (?<name>.+)")]' < "$out/binaries.sha256")
server_pid=
stop_server() {
  if [[ -n $server_pid ]]; then
    kill "$server_pid" 2>/dev/null || true
    wait "$server_pid" || true
    server_pid=
  fi
}
trap stop_server EXIT
status=0
run_case() {
  local id=$1 test=$2 subtest=$3 reason='' terminal='' go_status=0 regex actual nats_url monitor_url
  local dest="$out/$id"
  mkdir -p "$dest"
  "$bin/natsd" -js -a 127.0.0.1 -p -1 -m -1 -sd "$TMPDIR/nats-$id" > "$dest/nats.log" 2>&1 &
  server_pid=$!
  for ((i=0; i<100; i++)); do
    if grep -q 'Server is ready' "$dest/nats.log"; then break; fi
    if ! kill -0 "$server_pid" 2>/dev/null; then break; fi
    sleep 0.05
  done
  nats_url=$(awk '/Listening for client connections on/{print "nats://" $NF;exit}' "$dest/nats.log")
  monitor_url=$(awk '/Starting http monitor on/{print "http://" $NF;exit}' "$dest/nats.log")
  regex="^${test}\$"
  actual=$test
  if [[ -n $subtest ]]; then
    regex+="/^${subtest//./\\.}\$"
    actual+="/$subtest"
  fi
  if [[ -n $nats_url ]] && grep -q 'Server is ready' "$dest/nats.log"; then
    export LEGION_TEST_NATS_URL="$nats_url" LEGION_TEST_NATS_MONITOR_URL="$monitor_url"
    export LEGION_E2E_NATS_URL="$nats_url" LEGION_E2E_DAEMON_LOG="$dest/daemon.log"
    export LEGION_E2E_COMPOSED_EVIDENCE="$dest" LEGION_E2E_COMPOSED_CASES=outside-verified-close
    (
      cd "$root/packages/daemon/internal/daemon"
      go tool test2json -t -p "$package" "$bin/daemon.test" -test.v=test2json -test.count=1 -test.timeout=6m -test.run "$regex"
    ) > "$dest/test.jsonl" 2> "$dest/test.stderr" || go_status=$?
    terminal=$(jq -rs --arg test "$actual" '[.[] | select(.Test == $test and (.Action == "pass" or .Action == "fail" or .Action == "skip")) | .Action] | if length == 1 then .[0] else "missing" end' "$dest/test.jsonl")
    if [[ $terminal == pass && $go_status != 0 ]]; then terminal=fail; reason='test process exited nonzero'; fi
    if [[ $id == C38 || $id == C39 ]] && [[ $terminal == pass ]] && ! test -s "$dest/outside-verified-close-complete.json"; then
      terminal=missing
      reason='Close case did not retain its completion receipt'
    fi
  else
    terminal=missing
    reason='JetStream fixture did not start'
  fi
  stop_server
  jq -n --arg check "$check" --arg subject "$subject" --arg parents "$parents" --arg case "$id" \
    --arg leg "$leg" --arg test "$test" --arg subtest "$subtest" --arg verdict "$terminal" --arg reason "$reason" \
    --argjson exit "$go_status" --argjson binaries "$binary_hashes" \
    '{check_sha256:$check,subject_sha:$subject,subject_parents:($parents|split(" ")),case:$case,leg:$leg,binaries:$binaries,test:$test,subtest:$subtest,terminal_verdict:$verdict,exit:$exit,reason:$reason,faults:[],evidence:(""+$case)}' > "$dest/manifest.json"
  printf 'READBACK_CASE '
  jq -c . "$dest/manifest.json"
  if [[ $terminal != missing ]]; then
    printf '%s\n' "$id" >> "$LEGION_E2E_CASE_RECEIPTS"
  fi
  if [[ $terminal != pass ]]; then
    status=1
    if [[ -s "$dest/test.jsonl" ]]; then jq -r 'select(.Action=="output") | .Output' "$dest/test.jsonl" | tail -45; fi
    if [[ -s "$dest/test.stderr" ]]; then sed -n '1,35p' "$dest/test.stderr"; fi
  fi
}
pids=()
launch_case() {
  (
    trap stop_server EXIT
    run_case "$@"
    exit "$status"
  ) > "$out/$1.report" 2>&1 &
  pids+=("$!")
}
launch_case C02 TestAForgedDispatchEventAppliesNothing an_artifact.approved_naming_a_person
launch_case C03 TestAForgedDispatchEventAppliesNothing an_ask.answered_naming_a_person
launch_case C04 TestAForgedDispatchEventAppliesNothing an_issue.updated_with_a_sequence_above_Dispatch\'s
launch_case C05 TestAForgedDispatchEventAppliesNothing a_copy_of_a_stored_event\'s_payload_under_an_id_not_stored_yet
launch_case C06 TestAForgedDispatchEventAppliesNothing an_id_stored_for_another_issue
launch_case C22 TestAForgedRankCueLeavesTheRealCueItsInvalidation a_gap_id
launch_case C23 TestAForgedRankCueLeavesTheRealCueItsInvalidation a_forged_future_foreign_issue_event
launch_case C38 TestComposedWorkflowsLive outside-verified-close
for pid in "${pids[@]}"; do
  wait "$pid" || status=1
done
for report in "$out"/*.report; do
  cat "$report"
done
exit "$status"
