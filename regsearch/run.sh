#!/bin/bash
# usage: run.sh <worktree> ; prints CALL/NAME hits in the dispatch server's non-test Go string literals outside store/advisorystore
set -euo pipefail
W=$1
cd "$W/packages/envoy"
names=$(sed -n '/^var SQLFunctions = map/,/^}/p' internal/dispatch/store/advisorystore/*.go | grep -o '^\s*"[a-z_]*"' | tr -d ' \t"' | paste -sd, -)
echo "SQLFunctions: $(echo "$names" | tr ',' '\n' | wc -l) names" >&2
go list -deps -f '{{if .Module}}{{if .Module.Main}}{{$d := .Dir}}{{range .GoFiles}}{{$d}}/{{.}}{{"\n"}}{{end}}{{end}}{{end}}' ./cmd/dispatch \
  | grep -v '/internal/dispatch/store/advisorystore/' > "$TMPDIR/regsearch/files.txt"
echo "server files: $(wc -l < "$TMPDIR/regsearch/files.txt")" >&2
go run "$TMPDIR/regsearch/main.go" "$names" < "$TMPDIR/regsearch/files.txt" | sed "s#$W/##"
