#!/usr/bin/env bash
set -euo pipefail
mode=$1
root=$(pwd -P)
subject=$(git rev-parse HEAD)
if [[ $subject != 399f783af661eb4ec9d5489793411b889cd3bcde ]]; then
  printf 'unexpected Close subject %s\n' "$subject" >&2
  exit 2
fi
case "$mode" in close | observer) ;; *) exit 2 ;; esac
out="$TMPDIR/readback-evidence"
bin=$(mktemp -d "${TMPDIR%/}.readback-bin.XXXXXXXX")
mkdir -p "$out"
parents=$(git show -s --format=%P "$subject")
tree=$(git rev-parse "$subject^{tree}")
check=61f3f1c68092879a0fd8b67f4a12f28576c3ffb3c82d66cd21e5e8fed5887f7f
printf '%s\n' "$subject" > "$out/subject"
printf '%s\n' "$parents" > "$out/parents"
stamp_lines=$(bash packages/envoy/scripts/nats-server-stamp.sh)
mapfile -t stamp <<< "$stamp_lines"
package=$(go -C packages/daemon list -f '{{.ImportPath}}' ./internal/daemon)
unformatted=$(gofmt -l packages/daemon/internal/daemon/{readback_close_intake,composed_workflows_outside_close_live}_test.go)
if [[ -n $unformatted ]]; then
  printf 'unformatted Go files:\n%s\n' "$unformatted" >&2
  exit 2
fi
go -C packages/daemon test -c -tags e2e "${stamp[@]}" -o "$bin/daemon.test" ./internal/daemon
binary_names=(daemon.test)
if [[ $mode == close ]]; then
  go -C packages/envoy build -tags testhooks -o "$bin/dispatch" ./cmd/dispatch
  go -C packages/envoy build -o "$bin/listener" ./cmd/listener
  go -C packages/envoy build "${stamp[@]}" -o "$bin/fixturebuckets" ./internal/testnats/cmd/fixturebuckets
  go -C packages/envoy build "${stamp[@]}" -o "$bin/natsd" ./internal/testnats/cmd/natsd
  binary_names+=(dispatch listener fixturebuckets natsd)
fi
(cd "$bin" && sha256sum "${binary_names[@]}") > "$out/binaries.sha256"
cat "$out/binaries.sha256"
for name in "${binary_names[@]}"; do
  go version -m "$bin/$name" >> "$out/buildinfo"
done
binary_hashes=$(jq -Rn '[inputs | capture("(?<sha256>[0-9a-f]{64})  (?<name>.+)")]' < "$out/binaries.sha256")
daemon_sha=$(jq -er '.[] | select(.name == "daemon.test").sha256' <<< "$binary_hashes")
server_pid=
stop_server() {
  if [[ -n $server_pid ]]; then
    kill "$server_pid" 2>/dev/null || true
    wait "$server_pid" || true
    server_pid=
  fi
}
trap stop_server EXIT
start_server() {
  local id=$1 log=$2 i
  "$bin/natsd" -js -a 127.0.0.1 -p -1 -m -1 -sd "$bin/nats-$id" > "$log" 2>&1 &
  server_pid=$!
  for ((i=0; i<100; i++)); do
    if grep -q 'Server is ready' "$log"; then break; fi
    if ! kill -0 "$server_pid" 2>/dev/null; then break; fi
    sleep 0.05
  done
  grep -q 'Server is ready' "$log"
}

status=0
run_case() {
  local id=$1 test=$2 subtest=${3:-} reason='' terminal=missing go_status=0 regex selector nats_url monitor_url evidence
  local dest="$out/$id"
  local -a fixture=()
  mkdir -p "$dest"
  (cd "$bin" && sha256sum --check "$out/binaries.sha256") > "$dest/binary-verification.log"
  selector=$test
  regex="^${test}\$"
  if [[ -n $subtest ]]; then
    selector+="/$subtest"
    regex+="/^${subtest}\$"
    if start_server "$id" "$dest/nats.log"; then
      nats_url=$(awk '/Listening for client connections on/{print "nats://" $NF;exit}' "$dest/nats.log")
      monitor_url=$(awk '/Starting http monitor on/{print "http://" $NF;exit}' "$dest/nats.log")
      if [[ -n $nats_url && -n $monitor_url ]]; then
        fixture=(LEGION_TEST_PG_DSN="$DATABASE_URL" BROKER_TEST_DATABASE_URL="$DATABASE_URL" DISPATCH_TEST_DATABASE_URL="$DATABASE_URL"
          LEGION_TEST_NATS_URL="$nats_url" LEGION_TEST_NATS_MONITOR_URL="$monitor_url" LEGION_E2E_NATS_URL="$nats_url"
          LEGION_E2E_PREBUILT_ENVOY="$bin" LEGION_E2E_DAEMON_LOG="$dest/daemon.log" LEGION_E2E_COMPOSED_CASES="$subtest")
      else
        reason='JetStream fixture did not report its endpoints'
      fi
    else
      reason='JetStream fixture did not start'
    fi
  fi
  if [[ -z $reason ]]; then
    (
      cd "$root/packages/daemon/internal/daemon" &&
        env "${fixture[@]}" LEGION_E2E_REPO_ROOT="$root" LEGION_E2E_COMPOSED_EVIDENCE="$dest" \
          go tool test2json -t -p "$package" "$bin/daemon.test" -test.v=test2json -test.count=1 -test.timeout=6m -test.run "$regex"
    ) > "$dest/test.jsonl" 2> "$dest/test.stderr" || go_status=$?
    terminal=$(jq -rs --arg test "$selector" '[.[] | select(.Test == $test and (.Action == "pass" or .Action == "fail" or .Action == "skip")) | .Action] | if length == 1 then .[0] else "missing" end' "$dest/test.jsonl")
    if [[ $terminal == pass && $go_status != 0 ]]; then
      terminal=fail
      reason='test process exited nonzero'
    fi
    if [[ $terminal == pass && -n $subtest ]]; then
      for evidence in complete verified-close-event close-original-intake close-intake source-delivery executables; do
        if [[ ! -s $dest/$subtest-$evidence.json ]]; then
          terminal=missing
          reason="Close case did not retain its $evidence evidence"
          break
        fi
      done
      if [[ $terminal == pass ]] && ! jq -e --arg daemon "$daemon_sha" \
        --arg dispatch "$(jq -er '.[] | select(.name == "dispatch").sha256' <<< "$binary_hashes")" \
        '.daemon_and_worker == $daemon and .dispatch == $dispatch' "$dest/$subtest-executables.json" >/dev/null; then
        terminal=fail
        reason='the running Close fixture reported different executable digests'
      fi
    elif [[ $terminal == pass && ! -s $dest/close-observer-route.json ]]; then
      terminal=missing
      reason='observer case did not retain its client request'
    fi
  fi
  stop_server
  jq -n --arg check "$check" --arg subject "$subject" --arg parents "$parents" --arg tree "$tree" --arg case "$id" \
    --arg leg protected-main --arg test "$test" --arg subtest "$subtest" --arg selector "$selector" --arg regex "$regex" \
    --arg verdict "$terminal" --arg reason "$reason" --arg daemon_sha "$daemon_sha" \
    --argjson exit "$go_status" --argjson binaries "$binary_hashes" \
    '{check_sha256:$check,subject_sha:$subject,subject_tree:$tree,subject_parents:($parents|split(" ")),case:$case,leg:$leg,
      binaries:$binaries,daemon_test_sha256:$daemon_sha,test:$test,subtest:$subtest,selector:$selector,test_run:$regex,
      terminal_verdict:$verdict,exit:$exit,reason:$reason,evidence:$case}' > "$dest/manifest.json"
  printf 'READBACK_CASE '
  jq -c . "$dest/manifest.json"
  if [[ $terminal != missing ]]; then
    printf '%s\n' "$id" >> "$LEGION_E2E_CASE_RECEIPTS"
  fi
  if [[ $terminal != pass ]]; then
    status=1
    if [[ -s $dest/test.jsonl ]]; then
      jq -r 'select(.Action=="output") | .Output' "$dest/test.jsonl" | tail -45
    fi
    if [[ -s $dest/test.stderr ]]; then
      sed -n '1,35p' "$dest/test.stderr"
    fi
  fi
}

case "$mode" in
  close)
    run_case C38 TestComposedWorkflowsLive outside-verified-close
    run_case C39 TestComposedWorkflowsLive outside-verified-close
    ;;
  observer)
    run_case CLOSE-OBSERVER-ROUTE TestReadbackCloseObserverRoute
    ;;
esac
exit "$status"
