#!/usr/bin/env bash
# Compares two OpenAPI documents of one version of the API, the base's and the head's, as
# `envoy-dispatch openapi --version <n> --out <file>` writes them. It prints each breaking change,
# then each difference of an operation or a component schema. It exits 1 on any of them, and 2 where
# it could not compare. `oasdiff breaking` passes an operation that got another id or lost a
# description, an extension or an answer, so `openapi --against` compares each operation whole.
set -euo pipefail

if (($# != 2)); then
  printf 'usage: %s <base document> <head document>\n' "$0" >&2
  exit 2
fi
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
GOBIN=$work go install github.com/oasdiff/oasdiff@v1.46.0 || exit 2
# `go run` exits 1 whatever its program's failure is, so the command is built first.
go build -C "$(dirname "$0")/../../.." -o "$work/envoy-dispatch" ./cmd/dispatch || exit 2

status=0
"$work/oasdiff" breaking --fail-on WARN "$1" "$2" || status=$?
((status <= 1)) || exit 2

against=0
"$work/envoy-dispatch" openapi --against "$1" "$2" || against=$?
((against <= 1)) || exit 2
exit "$((status | against))"
