# on the runner: repeat-test.sh ; the job test many times, alone, under load and beside the other tests of the job
set -uo pipefail
cd packages/envoy && go test -tags testhooks -c -o /work/tmp/store.test ./internal/dispatch/store || exit 9
cd internal/dispatch/store
one='^TestATableCopyTriesItsOpenTextsAgainBetweenItsBatches$'
run() {
  /work/tmp/store.test -test.run "$one" -test.count="$1" -test.v >/work/tmp/out.txt 2>&1
  echo "RESULT $2: $(grep -c '^--- PASS' /work/tmp/out.txt) pass, $(grep -c '^--- FAIL' /work/tmp/out.txt) fail"
  grep -n -A12 'table_copy_job.*_test.go:[0-9]*:' /work/tmp/out.txt | cut -c1-900 | head -50
}
run 3 "a first look"
[ "$(grep -c '^--- \(PASS\|FAIL\)' /work/tmp/out.txt)" = 3 ] || { echo "the test did not run"; tail -5 /work/tmp/out.txt; exit 8; }
run 60 alone
loops=()
for _ in $(seq 14); do (while :; do :; done) & loops+=($!); done
run 60 "beside 14 busy loops"
kill "${loops[@]}"; wait "${loops[@]}" 2>/dev/null
for n in $(seq 15); do /work/tmp/store.test -test.run 'Edition|TextLink|TextCop|TableCop|StepOf' -test.v; done >/work/tmp/all.txt 2>&1
echo "RESULT the filter of the failed run, 15 times:"
grep -E '^--- (PASS|FAIL)' /work/tmp/all.txt | sed -E 's/ \(.*//' | sort | uniq -c
grep -n -A12 'table_copy_job.*_test.go:[0-9]*:' /work/tmp/all.txt | cut -c1-900 | head -50
exit 0
