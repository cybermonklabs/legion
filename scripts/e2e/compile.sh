#!/usr/bin/env bash
# Compiles every package of packages/envoy with its tests, naming all errors, and leaves the log in $1.
set -uo pipefail
out=$1; mkdir -p "$out"; root=$(git rev-parse --show-toplevel)
cd "$root/packages/envoy" || exit 1
go build -gcflags=-e ./... >"$out/build.log" 2>&1; echo "BUILD EXIT $?"
go test -exec true -count=1 -run '^$' -vet=off -gcflags=-e ./... >"$out/tests.log" 2>&1; echo "TESTS EXIT $?"
grep -hE '^[^ ]+\.go:[0-9]+' "$out/build.log" "$out/tests.log" | sort -u >"$out/errors.log"; wc -l <"$out/errors.log"
cut -d: -f1 "$out/errors.log" | sort | uniq -c | sort -rn | head -60; head -250 "$out/errors.log" | cut -c1-260
