#!/usr/bin/env bash
# Compiles every package of packages/envoy with its tests, naming all errors.
set -uo pipefail
out=$(mktemp -d "$TMPDIR/compile.XXXXXX"); root=$(git rev-parse --show-toplevel)
cd "$root/packages/envoy" || exit 1
go build -gcflags=-e ./... >"$out/build.log" 2>&1; echo "BUILD EXIT $?"
go test -exec true -count=1 -run '^$' -vet=off -gcflags=-e ./... >"$out/tests.log" 2>&1; echo "TESTS EXIT $?"
for tag in multiprocess twobuild; do
  packages=$(grep -rlE "^//go:build .*\b$tag\b" --include='*_test.go' . | xargs -r -n1 dirname | sort -u)
  go test -tags "$tag" -exec true -count=1 -run '^$' -vet=off -gcflags=-e $packages >>"$out/tests.log" 2>&1; echo "TESTS WITH $tag EXIT $?"
done
grep -hE '^[^ ]+\.go:[0-9]+' "$out/build.log" "$out/tests.log" | sort -u >"$out/errors.log"; wc -l <"$out/errors.log"
cut -d: -f1 "$out/errors.log" | sort | uniq -c | sort -rn | head -60; head -250 "$out/errors.log" | cut -c1-260
go run ./cmd/code-rules ./... >"$out/code-rules.log" 2>&1; echo "CODE RULES EXIT $?"
grep -v '^#' "$out/code-rules.log" | sed "s#$root/packages/envoy/##" | sort -u | cut -c1-330 | head -200
status=0; [ ! -s "$out/errors.log" ] || status=1
echo ran >>"$LEGION_E2E_CASE_RECEIPTS"
exit $status
