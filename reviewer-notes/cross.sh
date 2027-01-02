#!/usr/bin/env bash
set -euo pipefail
sha=$1; repo=$LEGION_WORKSPACE; out=$(mktemp -d "$TMPDIR/rev10502/cross.XXXXXX")
S=packages/envoy/internal/dispatch/statements; K=packages/envoy/internal/contracts/keyshape
git -C "$repo" archive "$sha" $S $K | tar -x -C "$out" --strip-components=2
rm -rf "$out/internal/dispatch/statements/kindstest"; rm -f "$out"/internal/dispatch/statements/*_test.go
printf 'module github.com/sjawhar/envoy\n\ngo 1.25\n' > "$out/go.mod"
cp "$TMPDIR/rev10502/cross_test.go.txt" "$out/internal/dispatch/statements/cross_test.go"
cd "$out" && GOFLAGS=-mod=mod GOTOOLCHAIN=local go test -p 1 -count=1 -run TestReviewerCross -v ./internal/dispatch/statements/
echo "dir $out"
