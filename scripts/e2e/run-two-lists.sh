#!/usr/bin/env bash
# Runs .measure/tests.tsv, takes .measure/first-only.diff out, and runs .measure/second.tsv.
set -uo pipefail
root=$(git rev-parse --show-toplevel)
echo "== LIST 1, with the change"
bash "$root/scripts/e2e/run-listed-go-tests.sh"; one=$?
git -C "$root" apply -R "$root/.measure/first-only.diff" || { echo "RESULT the change does not come out"; exit 1; }
echo "== LIST 2, without the change"
LISTED_TESTS=.measure/second.tsv bash "$root/scripts/e2e/run-listed-go-tests.sh"; two=$?
echo "RESULT list 1: exit $one; list 2: exit $two"
exit $((one || two))
