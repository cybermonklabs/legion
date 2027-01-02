#!/bin/bash
# usage: remote.sh <full sha> <out log> ; the registry search (run.sh) on the build cluster at that ref
set -euo pipefail
sha=$1; out=$2
prog=$(cat "$(dirname "$0")/main.go")
cmd=$(cat <<OUTER
set -euo pipefail
D=\$(mktemp -d)
cat > "\$D/main.go" <<'GOEOF'
$prog
GOEOF
cd packages/envoy
names=\$(sed -n '/^var SQLFunctions = map/,/^}/p' internal/dispatch/store/advisorystore/*.go | grep -o '^\s*"[a-z_]*"' | tr -d ' \t"' | paste -sd, -)
echo "REGSEARCH SQLFunctions: \$(echo "\$names" | tr ',' '\n' | wc -l) names"
go list -deps -f '{{if .Module}}{{if .Module.Main}}{{\$d := .Dir}}{{range .GoFiles}}{{\$d}}/{{.}}{{"\n"}}{{end}}{{end}}{{end}}' ./cmd/dispatch | grep -v '/internal/dispatch/store/advisorystore/' > "\$D/files.txt"
echo "REGSEARCH server files: \$(wc -l < "\$D/files.txt")"
go run "\$D/main.go" "\$names" < "\$D/files.txt" | sed "s#\$PWD/##; s#^#REGSEARCH #"
echo "REGSEARCH done"
OUTER
)
"$LEGION_REMOTE_TEST" --ref "$sha" --out "$out" --sh "$cmd"
