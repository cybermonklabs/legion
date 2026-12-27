#!/usr/bin/env bash
# Writes the API documents and the Go build files of the tree, runs the code rules and the architecture check, and
# leaves a patch and their output in $1.
set -uo pipefail
out=$1; mkdir -p "$out"; root=$(git rev-parse --show-toplevel)
cd "$root/packages/envoy" || exit 1
go run ./cmd/dispatch openapi >"$out/openapi.log" 2>&1; echo "OPENAPI EXIT $?"; tail -3 "$out/openapi.log"
go run ./cmd/architecture-check ../../.dispatch/architecture >"$out/architecture.log" 2>&1; echo "ARCHITECTURE EXIT $?"; tail -20 "$out/architecture.log"
cd "$root" || exit 1
go run github.com/bazelbuild/bazelisk@v1.27.0 --output_user_root="$TMPDIR/bazel-root" run //:gazelle >"$out/gazelle.log" 2>&1; echo "GAZELLE EXIT $?"; tail -15 "$out/gazelle.log" | cut -c1-400
git add -A && git diff --cached --binary >"$out/generated.patch"; git diff --cached --stat | tail -60
cd "$root/packages/envoy" || exit 1
go build -o "$out/code-rules" ./cmd/code-rules && "$out/code-rules" ./... >"$out/code-rules.log" 2>&1; echo "CODE RULES EXIT $?"
grep -v '^#' "$out/code-rules.log" | sed "s#$root/packages/envoy/##" | sort -u | cut -c1-330 | head -150
rm -f "$out/code-rules"
