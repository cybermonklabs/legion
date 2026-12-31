#!/usr/bin/env bash
set -euo pipefail
root=$(pwd -P)
work=$(mktemp -d)
versions=(
  packages/contracts/schemas/dispatch-openapi/components/schemas/PersonAnswer.json
  packages/contracts/schemas/dispatch-openapi-v2/components/schemas/PersonAnswer.json
)
(
  cd "$root/packages/envoy"
  go build -o "$work/dispatch" ./cmd/dispatch
)
if "$work/dispatch" openapi --check >"$work/before.log" 2>&1; then
  echo 'The old PersonAnswer schemas unexpectedly match the timestamp-only producer' >&2
  exit 1
fi
for file in "${versions[@]}"; do
  grep -F "${file#packages/contracts/} is stale" "$work/before.log" >/dev/null || {
    echo "The pre-generation check did not reject $file" >&2
    cat "$work/before.log" >&2
    exit 1
  }
done
cat "$work/before.log"
"$work/dispatch" openapi
"$work/dispatch" openapi --check
git diff --check -- packages/contracts/schemas
diff -u \
  <(printf '%s\n' "${versions[@]}" | LC_ALL=C sort) \
  <(git diff --name-only -- packages/contracts/schemas | LC_ALL=C sort)
for file in "${versions[@]}"; do
  sha256sum "$file"
  printf 'PERSON_ANSWER_SCHEMA %s ' "$file"
  base64 -w0 "$file"
  printf '\n'
done
