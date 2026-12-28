set -euo pipefail
report=/work/receipt-evidence
mkdir -p "$report"
test "$(git rev-parse HEAD)" = 9d3ea86770b742b1b3668387187841616107e638
printf 'Receipt base %s / patch %s
' "$(git rev-parse HEAD)" "$(sha256sum /work/in/task62.patch)"
test -n "${DISPATCH_TEST_DATABASE_URL:?}"
test -n "${LEGION_TEST_PG_DSN:?}"
git apply /work/in/task62.patch
git apply --numstat /work/in/task62.patch | cut -f3 | LC_ALL=C sort | xargs sha256sum >"$report/changed.sha256"
printf '%s  %s\n' f325f20cbeac2e08ac1f3e2d3447c5af34df581c5052962565c3160bff03beac "$report/changed.sha256" | sha256sum --check
wc -l "$report/changed.sha256"
test -s packages/daemon/internal/dispatchtool/delegated_test.go
test -x "$LEGION_TEST_OMP"
"$LEGION_TEST_OMP" --version
psql "$LEGION_TEST_PG_DSN" -At -v ON_ERROR_STOP=1 -c "select current_setting('server_version'),current_setting('scram_iterations'),current_user"
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
cd packages/daemon
build="$TMPDIR/registered-architect"
rig="$TMPDIR/broker-rig"
go_test() {
  env GOFLAGS=-p=3 GOMAXPROCS=3 GOMEMLIMIT=3600MiB go test "$@"
}
go_test -c -tags=e2e -o "$build" ./internal/answerloop
go_test -c -tags=e2e -o "$rig" ./internal/daemon
status=0
env LEGION_TEST_ANSWER_DAEMON="$rig" LEGION_E2E_ANSWER_PROOF_BINARY="$build" TEST_UNDECLARED_OUTPUTS_DIR="$report" GOFLAGS=-p=3 GOMAXPROCS=3 GOMEMLIMIT=3600MiB go test -timeout 9m -count=1 -v -run '^TestAnswerProofPostgres$' ./internal/daemon >"$report/positive.log" 2>&1 || status=1
grep -E '^(--- (PASS|FAIL|SKIP): |ok[[:space:]]|FAIL|PASS)|actual|expected|UNKNOWN|\.go:[0-9]+: (proof |the |no |missing |failed|not |wrong )|A03 comments' "$report/positive.log" || status=1
if grep -q -- '--- SKIP:' "$report/positive.log"; then status=1; fi
grep -q -- '^--- PASS: TestAnswerProofPostgres (' "$report/positive.log" || status=1
test -s "$report/answer-proof-summary.json" || status=1
exit "$status"