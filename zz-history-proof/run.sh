#!/usr/bin/env bash
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
root=$(git rev-parse --show-toplevel)
out=/work/out/$(basename "$here")
mkdir -p "$out"
bad=0
cd "$root"
while IFS=$'	' read -r name patch want pkg run extra; do
  [[ -n $name && $name != \#* ]] || continue
  if [[ $patch != - ]] && ! git apply "$here/$patch"; then echo "CONTROL $name: patch does not apply"; bad=1; continue; fi
  (cd packages/envoy && go test -tags testhooks -count=1 -v $extra -run "$run" "$pkg") >"$out/$name.log" 2>&1
  rc=$?
  got=pass
  ((rc == 0)) || got=fail
  if grep -qE 'build failed|setup failed' "$out/$name.log"; then got=build-error; fi
  if grep -q 'panic: test timed out' "$out/$name.log"; then got=timeout; fi
  ran=$(grep -c '^=== RUN' "$out/$name.log")
  skipped=$(grep -c -- '--- SKIP' "$out/$name.log")
  echo "CONTROL $name: want $want, got $got (ran $ran, skipped $skipped)"
  [[ $got == "$want" && $ran != 0 && $skipped == 0 ]] || bad=1
  cat "$out/$name.log"
  if [[ $patch != - ]]; then git apply -R "$here/$patch" || exit 90; fi
done <"$here/plan.txt"
echo "CONTROLS done, bad=$bad"
exit "$bad"
