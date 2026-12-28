#!/usr/bin/env bash
# Runs the listed tests, then again with each change of .measure/controls/ on its own. Each of those runs has to fail in
# a test, not in the build.
set -uo pipefail
root=$(git rev-parse --show-toplevel)
bash "$root/scripts/e2e/run-listed-go-tests.sh"
with=$?
echo "RESULT as it is: exit $with"
bad=$with
for control in "$root"/.measure/controls/*.diff; do
  name=$(basename "$control" .diff)
  git -C "$root" apply "$control" || { echo "RESULT $name does not apply"; bad=1; continue; }
  out=$(bash "$root/scripts/e2e/run-listed-go-tests.sh")
  without=$?
  printf '%s\n' "== CONTROL $name" "$out" "RESULT $name: exit $without"
  [ "$without" != 0 ] && grep -q $'^TEST\tfail' <<<"$out" && ! grep -q '^== NOTHING RAN' <<<"$out" || bad=1
  git -C "$root" apply -R "$control" || exit 1
done
exit "$bad"
