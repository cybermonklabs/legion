# on the runner: timing-tests.sh ; the tests that rest on real time or luck, many times on a busy machine
set -uo pipefail
cd packages/envoy
go test -tags testhooks -c -o /work/tmp/store.test ./internal/dispatch/store && go test -tags testhooks -c -o /work/tmp/refs.test ./internal/dispatch/refs || exit 9
loops=()
for _ in $(seq 10); do (while :; do :; done) & loops+=($!); done
run() {
  (cd internal/dispatch/$1 && /work/tmp/$1.test -test.run "^($2)\$" -test.count=$3 -test.v -test.timeout 40m) >/work/tmp/out-$1.txt 2>&1
  echo "RESULT $1 beside 10 busy loops, $3 times:"
  grep -E '^--- (PASS|FAIL)' /work/tmp/out-$1.txt | sed -E 's/ \(.*//' | sort | uniq -c
  grep -nE '_test.go:[0-9]+:' /work/tmp/out-$1.txt | cut -c1-500 | head -12
}
run store 'TestAStepOfATableCopyThatHoldsASaveTooLongIsNotStored' 60
run refs 'TestTextEditionsBuildIsNeverSilentForLong|TestTheStatementsThatHoldAMessageShareOneLimit|TestTextEditionsFillBesideSaves|TestTextEditionsFollowSavesBesideChangesOfTheirKeys|TestTheFillGoesOnBehindADocumentThatTakesLongToQueue' 25
kill "${loops[@]}"
exit 0
