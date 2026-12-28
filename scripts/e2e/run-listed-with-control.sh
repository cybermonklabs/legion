#!/usr/bin/env bash
# Runs the listed tests, takes the product change of .measure/control.patch out, and runs them again. The second run
# has to fail in a test, not in the build.
set -uo pipefail
root=$(git rev-parse --show-toplevel)
bash "$root/scripts/e2e/run-listed-go-tests.sh"
with=$?
git -C "$root" apply -R "$root/.measure/control.patch" || { echo "CONTROL the change does not come out"; exit 1; }
echo "CONTROL the product change is out"
out=$(bash "$root/scripts/e2e/run-listed-go-tests.sh")
without=$?
printf '%s\n' "$out"
echo "RESULT with the change: exit $with; without it: exit $without"
[ "$with" = 0 ] && [ "$without" != 0 ] && grep -q $'^TEST\tfail' <<<"$out" && ! grep -q '^== NOTHING RAN' <<<"$out"
