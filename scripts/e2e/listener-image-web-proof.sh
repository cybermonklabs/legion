#!/usr/bin/env bash
# Build the listener image's web stage on the unmodified base and the fix.
set -euo pipefail

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
fix=35453f8b28cb41cce82538df7569f372992c055e
base=19b8b24d8406cd015eec9dcdcb704413f36a697a
git fetch --no-tags --depth=3 origin "$fix"
test "$(git rev-parse "$fix^1")" = "$base"
recipe=packages/envoy/docker/Dockerfile
for arm in red green; do
  if [[ $arm == red ]]; then rev=$base; else rev=$fix; fi
  mkdir "$work/$arm"
  git archive "$rev" | tar -x -C "$work/$arm"
  test -s "$work/$arm/$recipe"
  printf '%s %s: docker buildx build --target web -f %s .\n' "$arm" "$rev" "$recipe"
  code=0
  (cd "$work/$arm" && docker buildx build --progress=plain --target web -f "$recipe" .) \
    >"$work/$arm.log" 2>&1 || code=$?
  cat "$work/$arm.log"
  printf '%s docker buildx exit %s\n' "$arm" "$code"
  if [[ $arm == red ]]; then
    test "$code" -eq 1
    grep -F 'Rollup failed to resolve import "@legion/design/ui"' "$work/$arm.log"
  else
    test "$code" -eq 0
    grep -F 'modules transformed.' "$work/$arm.log"
  fi
done
