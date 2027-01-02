# Runs inside the Job: main's test of two object passes with the shortened wait, ten times, and its file whole.
set -u
cd "$(git rev-parse --show-toplevel)"; echo "$PATCH" | base64 -d > /tmp/patch.py; python3 -I /tmp/patch.py packages/envoy/internal/dispatch/docs/object_nodes_test.go && git diff --stat
cd packages/envoy; go test -c -tags testhooks -o /tmp/docs.test ./internal/dispatch/docs || { echo '=== BUILD FAILED'; exit 1; }
cd internal/dispatch/docs; echo "=== built $(date +%T)"
run() { timeout 9m /tmp/docs.test -test.v -test.count="$2" -test.timeout 8m -test.run "$3" > "/tmp/$1.out" 2>&1; echo "=== $1 exit $? $(date +%T): $(grep -cE '^--- PASS' "/tmp/$1.out") pass, $(grep -cE '^--- FAIL' "/tmp/$1.out") fail"; grep -E '^ *--- FAIL|_test\.go:[0-9]+: |^panic' "/tmp/$1.out" | grep -vE 'storetest:|cloned from' | head -12 | cut -c1-400; grep -E '^ *--- PASS' "/tmp/$1.out" | sort -t'(' -k2 -rn | head -6; }
run two 10 '^TestTwoObjectPassesAtOnceStateANodeAsOnePassDoes$'
run file 2 '^(TestADocumentLeftToTheIndexGetsItWhileAnObjectPassRuns|TestADebtRecordedWhileAnObjectPassRunsStaysForTheNext)$'
