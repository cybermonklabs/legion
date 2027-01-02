#!/usr/bin/env bash
set -euo pipefail
root=$(pwd -P)
out="$TMPDIR/readback-evidence"
bin="$TMPDIR/readback-bin"
mkdir -p "$out" "$bin"
subject=$(git rev-parse HEAD)
test "$subject" = 3cd5468c82196a32093ac3630ea4f3526bc9b8ee
test "$(git rev-parse HEAD^{tree})" = 676dde79d2c237305f95f3188f93acb18af343f4
git show -s --format='%H%n%P' "$subject" > "$out/source"
export LEGION_TEST_PG_DSN="$DATABASE_URL"
export LEGION_E2E_REPO_ROOT="$root"
mapfile -t stamp < <(bash packages/envoy/scripts/nats-server-stamp.sh)
package=$(go -C packages/daemon list -f '{{.ImportPath}}' ./internal/daemon)
test -z "$(gofmt -l packages/daemon/internal/daemon/readback_order_c01_test.go)"
go -C packages/daemon test -c -tags e2e "${stamp[@]}" -o "$bin/daemon.test" ./internal/daemon
go -C packages/envoy build "${stamp[@]}" -o "$bin/natsd" ./internal/testnats/cmd/natsd
( cd "$bin" && sha256sum daemon.test natsd ) | tee "$out/binaries.sha256"
for binary in "$bin"/*; do go version -m "$binary" >> "$out/buildinfo"; done
"$bin/natsd" -js -a 127.0.0.1 -p -1 -m -1 -sd "$TMPDIR/nats-store" > "$out/nats.log" 2>&1 &
nats_pid=$!
stop_nats() {
  kill "$nats_pid" 2>/dev/null || true
  wait "$nats_pid" || true
}
trap stop_nats EXIT
for ((i=0; i<100; i++)); do
  if grep -q 'Server is ready' "$out/nats.log"; then break; fi
  if ! kill -0 "$nats_pid" 2>/dev/null; then break; fi
  sleep 0.05
done
grep -q 'Server is ready' "$out/nats.log"
export LEGION_TEST_NATS_URL=$(awk '/Listening for client connections on/{print "nats://" $NF;exit}' "$out/nats.log")
export LEGION_TEST_NATS_MONITOR_URL=$(awk '/Starting http monitor on/{print "http://" $NF;exit}' "$out/nats.log")
test -n "$LEGION_TEST_NATS_URL" && test -n "$LEGION_TEST_NATS_MONITOR_URL"
selector='^TestReadbackOrdersOneIssuesEventReadsWithoutHoldingAnother$'
name=TestReadbackOrdersOneIssuesEventReadsWithoutHoldingAnother
printf 'Running %s on %s without a result cache\n' "$name" "$subject"
exit_status=0
(
  cd "$root/packages/daemon/internal/daemon"
  go tool test2json -t -p "$package" "$bin/daemon.test" -test.v=test2json -test.count=1 -test.timeout=3m -test.run "$selector"
) > "$out/test.jsonl" 2> "$out/test.stderr" || exit_status=$?
jq -r 'select(.Action == "output" and (.Output | test("C01|A1|A2|B issue=|durable ACK floor"))) | .Output' "$out/test.jsonl" > "$out/order-trace.log"
jq -c 'select(.Test and (.Action == "run" or .Action == "pass" or .Action == "fail" or .Action == "skip")) | {Test,Action,Elapsed}' "$out/test.jsonl" | tee "$out/test-results.jsonl"
jq -r 'select(.Action == "output" and (.Output | test("[.]go:[0-9]+:|subtest may have called FailNow|could not settle the notification"))) | .Output' "$out/test.jsonl" > "$out/diagnostic-lines.log"
awk 'NF {print; n++} n >= 10 {exit}' "$out/diagnostic-lines.log"
result=$(jq -rs --arg name "$name" '[.[]|select(.Test==$name and (.Action=="pass" or .Action=="fail" or .Action=="skip"))|.Action] | if length == 1 then .[0] else "missing" end' "$out/test.jsonl")
hashes=$(jq -Rn '[inputs | capture("(?<sha256>[0-9a-f]{64})  (?<name>.+)")]' < "$out/binaries.sha256")
observed=$(jq -sc . "$out/test-results.jsonl")
jq -n --arg subject "$subject" --arg parents "$(git show -s --format=%P "$subject")" --arg leg proposal \
  --arg selector "$selector" --arg result "$result" --argjson exit "$exit_status" --argjson binaries "$hashes" --argjson observed "$observed" \
  '{check_sha256:"61f3f1c68092879a0fd8b67f4a12f28576c3ffb3c82d66cd21e5e8fed5887f7f",subject_sha:$subject,subject_parents:($parents|split(" ")),leg:$leg,selector:$selector,terminal_verdict:$result,exit:$exit,binaries:$binaries,observed:$observed,faults:[]}' > "$out/manifest.json"
if [[ $result != missing ]]; then printf '%s\n' C01 >> "$LEGION_E2E_CASE_RECEIPTS"; fi
[[ "$result" == pass && "$exit_status" == 0 ]]
