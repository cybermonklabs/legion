#!/usr/bin/env bash
# Runs each case of .measure/cases.tsv: a name, a list of tests under .measure/lists/, a change under .measure/controls/ or -,
# and optionally the word passes. A case with a change has to fail in a test, not in the build, unless its fourth column is
# passes; every other case has to pass.
# A list whose name ends in .sh is a script, which runs in place of the listed tests.
set -uo pipefail
root=$(git rev-parse --show-toplevel)
bad=0
while IFS=$'\t' read -r name list control expects; do
  [ -n "$name" ] || continue
  echo "== CASE $name"
  if [ "$control" = - ] || [ "$expects" = passes ]; then expects=passes; elif [ -z "$expects" ]; then expects=fails; else
    echo "RESULT $name: its fourth column is $expects, and only passes has a meaning there"; bad=1; continue
  fi
  if [ "$control" != - ]; then
    git -C "$root" apply "$root/.measure/controls/$control" || { echo "RESULT $name: its change does not apply"; bad=1; continue; }
  fi
  case $list in
    *.sh) out=$(bash "$root/.measure/lists/$list" </dev/null) ;;
    *) out=$(LISTED_TESTS=.measure/lists/$list bash "$root/scripts/e2e/run-listed-go-tests.sh" </dev/null) ;;
  esac
  status=$?
  printf '%s\n' "$out"
  if [ "$control" != - ]; then git -C "$root" apply -R "$root/.measure/controls/$control" || exit 1; fi
  if [ "$expects" = passes ]; then
    [ "$status" = 0 ] && verdict=pass || { verdict=FAIL; bad=1; }
  elif [ "$status" != 0 ] && grep -q $'^TEST\tfail' <<<"$out" && ! grep -q '^== NOTHING RAN' <<<"$out"; then
    verdict='fails, as it has to'
  else
    verdict='DOES NOT FAIL'
    bad=1
  fi
  echo "RESULT $name: $verdict (exit $status)"
done <"$root/.measure/cases.tsv"
echo "CASES $(grep -c . "$root/.measure/cases.tsv") listed, bad=$bad"
exit "$bad"
