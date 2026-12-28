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
printf '%s  %s\n' 661993d8ec70286dbaa4ca9a9d82e01f0b4411b784bca83efa58736685685cfb "$report/changed.sha256" | sha256sum --check
wc -l "$report/changed.sha256"
test -s packages/daemon/internal/dispatchtool/delegated_test.go
test -x "$LEGION_TEST_OMP"
"$LEGION_TEST_OMP" --version
psql "$LEGION_TEST_PG_DSN" -At -v ON_ERROR_STOP=1 -c "select current_setting('server_version'),current_setting('scram_iterations'),current_user"
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
cd packages/daemon
build="$TMPDIR/registered-architect"
env GOFLAGS=-p=3 GOMAXPROCS=3 GOMEMLIMIT=3600MiB go test -c -tags=e2e -o "$build" ./internal/answerloop
status=0
env BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" LEGION_E2E_ANSWER_PROOF_BINARY="$build" GOFLAGS=-p=3 GOMAXPROCS=3 GOMEMLIMIT=3600MiB go test -tags=e2e -timeout 15m -count=1 -v -run '^TestStoppedArchitectAtTheBroker$' ./internal/daemon >"$report/registered.log" 2>&1 || status=1
cat "$report/registered.log"
for backend in files postgres; do
  grep -Fq -- "PASS: TestStoppedArchitectAtTheBroker/$backend" "$report/registered.log" || status=1
  grep -Fq -- "$backend: foreign registrar refused, native session" "$report/registered.log" || status=1
done
if [[ $(grep -c 'foreign registrar denied twice; neither delivery acknowledged' "$report/registered.log") != 2 ]]; then echo 'missing unchanged-registrar controls'; status=1; fi
exit "$status"
