#!/usr/bin/env bash
# people-final-lostcases.sh: every case that the lost-project walks visit, as a sorted list, and how long each step of the tour takes; under -race, as Bazel runs them
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}" DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
T=packages/envoy/internal/dispatch/api/tests/access
python3 -I - $T <<'PY' || exit 2
import re, sys
T = sys.argv[1] + "/"
def put(name, pairs):
    s = open(T + name).read()
    for old, new, least in pairs:
        n = s.count(old)
        if n < least: sys.exit(f"{name}: {old!r} is there {n} times")
        s = s.replace(old, new)
    open(T + name, "w").write(s)
put("lost_project_handlers_test.go", [
 ('\t"testing"\n', '\t"testing"\n\t"time"\n', 1),
 ('losses []projectLoss) {\n\tt.Helper()\n', 'losses []projectLoss) {\n\tt.Helper()\n\tdefer func(began time.Time) { t.Logf("STEP %.3f %s", time.Since(began).Seconds(), step.NameMethod()) }(time.Now())\n', 1),
 ('token string, before, after *httptest.ResponseRecorder) {\n\tt.Helper()\n', 'token string, before, after *httptest.ResponseRecorder) {\n\tt.Helper()\n\tt.Logf("CASE tour | %s | %s", step.NameMethod(), token)\n', 1),
 ('\tlostItsOwn := send(', '\tt.Logf("CASE tour | %s | a daemon, twice", step.NameMethod())\n\tlostItsOwn := send(', 1),
 ('\twalk := newLossTour(t)\n', '\tbegan := time.Now()\n\twalk := newLossTour(t)\n\tt.Logf("SETUP tour %.3f", time.Since(began).Seconds())\n', 1),
])
put("lost_project_test.go", [
 ('\t"testing"\n', '\t"testing"\n\t"time"\n', 1),
 ('\t\tbefore, after := send(held), send(lost)\n', '\t\tt.Logf("CASE gate | %s %s | %s | %s", route.Method, route.Pattern, target.name, loss.name)\n\t\tbefore, after := send(held), send(lost)\n', 1),
 ('\t\tanswer := send(never)\n', '\t\tt.Logf("CASE never | %s %s | %s | %s", route.Method, route.Pattern, target.name, map[bool]string{true: "account", false: "person"}[strings.Contains(t.Name(), "Account")])\n\t\tanswer := send(never)\n', 1),
 ('\trig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})\n\twalk :=', '\tbegan := time.Now()\n\tdefer func() { t.Logf("SETUP gate %.3f", time.Since(began).Seconds()) }()\n\trig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})\n\twalk :=', 1),
])
PY
cd packages/envoy || exit 2
timeout 120 go mod download 2>&1 | tail -1
out=$(mktemp)
go test -race -tags testhooks -count=1 -parallel 4 -timeout 40m -v -run '^(TestA(nAccount|PersonsToken)ThatNeverNamedAProject|TestTheHandlersTreatALostProject|TestALostProjectOpensNoV[12]Route)' ./internal/dispatch/api/tests/access > "$out" 2>&1; rc=$?
grep -aE '^(ok|FAIL|#|panic)|^--- |\.go:[0-9]+:[0-9]+:' "$out" | cut -c1-300
grep -aoE '(SETUP|STEP) .*' "$out"
grep -aoE 'CASE .*' "$out" | sort > "$out.cases"
echo "=== cases: $(wc -l < "$out.cases"), distinct $(sort -u "$out.cases" | wc -l), sha256 $(sort -u "$out.cases" | sha256sum | cut -c1-16)"
for k in tour gate never; do echo "=== $k: $(grep -c "^CASE $k " "$out.cases")"; done
echo CASES-BEGIN; sort -u "$out.cases" | gzip -9c | base64 -w 180; echo CASES-END
echo "=== rc=$rc"; exit $rc
