#!/usr/bin/env bash
# Compares two OpenAPI documents of one version of the API, the base's and the head's, as
# `envoy-dispatch openapi --version <n> --out <file>` writes them. It prints each breaking change and
# each operation that was added, removed or given another id. It exits 1 on any of them, and 2 where
# it could not compare. `oasdiff breaking` passes a document whose operation got another id, so the
# operations come from `oasdiff diff`.
set -euo pipefail

if (($# != 2)); then
  printf 'usage: %s <base document> <head document>\n' "$0" >&2
  exit 2
fi
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
GOBIN=$work go install github.com/oasdiff/oasdiff@v1.46.0 || exit 2

status=0
"$work/oasdiff" breaking --fail-on WARN "$1" "$2" || status=$?
((status <= 1)) || exit 2

"$work/oasdiff" diff --format json "$1" "$2" >"$work/diff.json" || exit 2
operations=$(jq -r '
  .paths // {}
  | ((.added // [])[] | "added: every operation of \(.)"),
    ((.deleted // [])[] | "removed: every operation of \(.)"),
    ((.modified // {}) | to_entries[] | .key as $path | .value.operations // {}
      | ((.added // [])[] | "added: \(.) \($path)"),
        ((.deleted // [])[] | "removed: \(.) \($path)"),
        ((.modified // {}) | to_entries[] | select(.value.operationID)
          | "renamed: \(.key) \($path), from \(.value.operationID.from) to \(.value.operationID.to)"))
' "$work/diff.json") || exit 2
if [[ -n "$operations" ]]; then
  printf 'The operations differ:\n%s\n' "$operations"
  status=1
fi
((status)) || printf 'No breaking change, and the same operations.\n'
exit "$status"
