#!/usr/bin/env bash
set -uo pipefail
root=$(git rev-parse --show-toplevel); cd "$root/packages/envoy"
out=/work/out/mainform; mkdir -p "$out"
go vet -tags testhooks ./internal/dispatch/refs || { echo "BAD: vet"; exit 1; }
go test -tags testhooks -count=1 -timeout 1500s -v ./internal/dispatch/refs -run '^TestTheWorkOfAWriteGrowsWithItsListsAlone$' </dev/null >"$out/main.log" 2>&1; echo "MAINFORM exit=$?"
cut -c1-260 "$out/main.log" | sed 's/\t/  /g'
echo "MAINFORM done"
