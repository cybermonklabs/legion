#!/usr/bin/env bash
# W2-E3's mutant: the no-id answer at the held created_at ordered by id. Applies, runs the test, reverts.
set -u
D=$(cd "$(dirname "$0")" && pwd)
cd "$(git rev-parse --show-toplevel)"
git apply "$D/E3-01-no-id-answer-ordered-by-id.patch" || { echo "E3-01 PATCH-FAILED"; exit 1; }
( cd packages/envoy && go test -count=1 -run '^TestAStatusMarkerIsAnIncompleteReadOfItsContext$' -v ./internal/dispatch/cievents/ ) > /tmp/e3-01.out 2>&1; rc=$?
tail -20 /tmp/e3-01.out
if [ $rc -eq 0 ]; then v=SURVIVED; elif grep -q -- '--- FAIL' /tmp/e3-01.out; then v=CAUGHT; else v=BUILD-OR-RUN-FAILED; fi
git apply -R "$D/E3-01-no-id-answer-ordered-by-id.patch"
echo "=== summary"; echo "E3-01-no-id-answer-ordered-by-id $v"
