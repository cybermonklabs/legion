#!/usr/bin/env bash
set -euo pipefail

if (($# != 2)); then
  printf 'usage: %s <base document> <head document>\n' "$0" >&2
  exit 2
fi
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
GOBIN=$work go install github.com/oasdiff/oasdiff@v1.46.0 || exit 2
go build -C "$(dirname "$0")/../../.." -o "$work/envoy-dispatch" ./cmd/dispatchd || exit 2

status=0
"$work/oasdiff" breaking --fail-on WARN "$1" "$2" || status=$?
((status <= 1)) || exit 2

against=0
"$work/envoy-dispatch" openapi --against "$1" "$2" || against=$?
((against <= 1)) || exit 2
exit "$((status | against))"
