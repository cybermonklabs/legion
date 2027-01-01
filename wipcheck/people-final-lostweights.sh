#!/usr/bin/env bash
# people-final-lostweights.sh: how long each step of the lost-project tour takes, with its place in the list, three times under -race
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}" DISPATCH_TEST_DATABASE_URL="${DISPATCH_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
python3 -I - packages/envoy/internal/dispatch/api/tests/access/lost_project_handlers_test.go <<'PY' || exit 2
import sys
p = sys.argv[1]; s = open(p).read()
for a, b in [('\t"testing"\n', '\t"testing"\n\t"time"\n'),
             ('\t\twalk.visit(t, step, losses)\n', '\t\tbegan := time.Now()\n\t\twalk.visit(t, step, losses)\n\t\tt.Logf("WEIGHT %d %.3f %s", index, time.Since(began).Seconds(), step.NameMethod())\n'),
             ('\tvisited := 0\n', '\tvisited := 0\n\tt.Logf("STEPS %d", len(testserver.TourSteps()))\n')]:
    if s.count(a) != 1: sys.exit(f"{a!r} is there {s.count(a)} times")
    s = s.replace(a, b)
open(p, "w").write(s)
PY
cd packages/envoy || exit 2
timeout 120 go mod download 2>&1 | tail -1
go test -race -tags testhooks -count=3 -parallel 4 -timeout 40m -v -run '^TestTheHandlersTreatALostProject' ./internal/dispatch/api/tests/access 2>&1 | grep -aoE '(WEIGHT|STEPS) .*|^(ok|FAIL|#|panic).*|^--- .*|\.go:[0-9]+:[0-9]+: .*' | cut -c1-200
rc=${PIPESTATUS[0]}; echo "=== rc=$rc"; exit $rc
