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
printf '%s  %s\n' 10e840b3fd763ba555a70651a25bf42f3bcc962abba46151d0bb97da752d1d55 "$report/changed.sha256" | sha256sum --check
wc -l "$report/changed.sha256"
test -s packages/daemon/internal/dispatchtool/delegated_test.go
test -x "$LEGION_TEST_OMP"
"$LEGION_TEST_OMP" --version
psql "$LEGION_TEST_PG_DSN" -At -v ON_ERROR_STOP=1 -c "select current_setting('server_version'),current_setting('scram_iterations'),current_user"
old="$TMPDIR/pre-witness"
mkdir -p "$old"
git show HEAD:packages/daemon/internal/supervise/end.go >"$old/end.go"
printf '%s  %s\n' 7a53ae0c3f753b1ea060033f9c56a92e4198f0e525a62092813c1c4cce3090bc "$old/end.go" | sha256sum --check
git show HEAD:packages/daemon/internal/supervise/pause.go >"$old/pause.go"
printf '%s  %s\n' 7a77c49fbf12a89916d1abbaae1a79ccb793f039f08ca42ce5618bbaf69397a7 "$old/pause.go" | sha256sum --check
git show HEAD:packages/daemon/internal/supervise/sessionrun.go >"$old/sessionrun.go"
printf '%s  %s\n' 336729f22a8a86e00441d1f1b9fdc72982cc083da8c810c3ce38c3eb8c871b39 "$old/sessionrun.go" | sha256sum --check
cat >"$old/overlay.json" <<EOF
{"Replace":{"$PWD/packages/daemon/internal/supervise/end.go":"$old/end.go","$PWD/packages/daemon/internal/supervise/pause.go":"$old/pause.go","$PWD/packages/daemon/internal/supervise/sessionrun.go":"$old/sessionrun.go"}}
EOF
cd packages/daemon
env GOFLAGS=-p=3 GOMAXPROCS=3 GOMEMLIMIT=4200MiB go test -c -overlay "$old/overlay.json" -o "$old/previous" ./internal/daemon
run() {
  env LEGION_TEST_PREVIOUS_SUPERVISOR="$old/previous" GOFLAGS=-p=3 GOMAXPROCS=3 GOMEMLIMIT=4200MiB go test -count=1 -parallel=2 -timeout=9m -v -run "$@"
}
status=0
run "^(TestPauseAcrossSupervisorUpgrade)$" ./internal/daemon >"$report/positive.log" 2>&1 || status=1
grep -E '^(--- (PASS|FAIL|SKIP): |ok[[:space:]]|FAIL|PASS)|legacy stop|legacy consumer|durable legacy|legacy wake|after A to B|pre-marker|pause cause|gated pool|controller decision|after restart:|^# github|^internal/' "$report/positive.log" || status=1
for check in TestPauseAcrossSupervisorUpgrade; do
  grep -q -- "^--- PASS: $check " "$report/positive.log" || { echo "UNKNOWN: no result for $check"; status=1; }
done
if grep -q -- '--- SKIP:' "$report/positive.log"; then status=1; fi
exit "$status"