#!/usr/bin/env bash
set -euo pipefail
root=$(pwd -P)
work=$(mktemp -d)
schema_dir=packages/contracts/schemas/dispatch-openapi-v2/paths
prefix=$schema_dir/%2Fapi%2Fv2%2F
paths=(
  "${prefix}credential-grants.json"
  "${prefix}credential-grants%2F%7Bid%7D.json"
  "${prefix}credential-requests.json"
  "${prefix}credential-requests%2F%7Bid%7D%2Fstate.json"
  "${prefix}machine-logins.json"
  "${prefix}machine-logins%2F%7Bid%7D.json"
)
(cd "$root/packages/envoy" && go build -o "$work/dispatch" ./cmd/dispatch)
if "$work/dispatch" openapi --check >"$work/before.log" 2>&1; then
  echo 'The old route descriptions unexpectedly match the generator' >&2
  exit 1
fi
cat "$work/before.log"
"$work/dispatch" openapi
"$work/dispatch" openapi --check
git diff --check -- packages/contracts/schemas
diff -u \
  <(printf '%s\n' "${paths[@]}" | LC_ALL=C sort) \
  <(git diff --name-only -- packages/contracts/schemas | LC_ALL=C sort)
for path in "${paths[@]}"; do
  cp "$path" "$work/generated.json"
  git show "HEAD:$path" >"$path"
  if "$work/dispatch" openapi --check >"$work/stale.log" 2>&1; then
    echo "OpenAPI check accepted the old $path" >&2
    exit 1
  fi
  grep -F "${path#packages/contracts/} is stale" "$work/stale.log"
  mv "$work/generated.json" "$path"
done
"$work/dispatch" openapi --check
printf 'OpenAPI check passed after regeneration\n'
for path in "${paths[@]}"; do
  sha256sum "$path"
  printf 'OUTAGE_ROUTE_SCHEMA %s ' "$path"
  base64 -w0 "$path"
  printf '\n'
done
