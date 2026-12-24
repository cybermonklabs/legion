#!/usr/bin/env bash
set -euo pipefail

cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.."
# go list reports names in the checkout even when vet reads overlay replacements instead.
goflags=$(go env GOFLAGS)
if [[ $goflags == *-overlay=* ]]; then
  printf '%s\n' 'code-rules-vet: remove -overlay from GOFLAGS; this command hashes the files in the checkout.' >&2
  exit 2
fi
wrapper=$PWD/../../.github/scripts/go-vet-tool.sh
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT

go build -o "$work/code-rules" ./cmd/code-rules
# Go's vet key includes the tool's content but not the source files that the build leaves out.
ignored=$(go list -tags testhooks -test -json=Dir,IgnoredGoFiles,IgnoredOtherFiles ./... |
  jq -j '.Dir as $dir | (.IgnoredGoFiles[]?, .IgnoredOtherFiles[]?) | $dir, "/", ., "\u0000"' |
  xargs -0 shasum -a 256 -- | shasum -a 256)
GO_VET_TOOL="$work/code-rules" GO_VET_TOOL_INPUTS="${ignored%% *}" go vet -tags testhooks -vettool="$wrapper" ./...
