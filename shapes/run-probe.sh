#!/usr/bin/env bash
# Run zz_shapes_probe_test.go's two probes, Go's Parse of each shape and Go's QuestionBlocks of
# each ask case, in a git-archive copy of a revision, optionally with a patch applied to the copy.
#
# Usage: run-probe.sh <repo> <code-rev> <out-prefix> [patch]
# Writes <out-prefix>.parse.txt and <out-prefix>.asks.txt, each opening with the commit, the
# patch's SHA-256, the inputs' SHA-256 and the command. Needs git, go, patch and sha256sum.
set -euo pipefail

[ $# -ge 3 ] && [ $# -le 4 ] || { sed -n '6,8p' "$0" >&2; exit 2; }
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo=$1 prefix=$3 patch_file=${4:+$(realpath "$4")}
code=$(git -C "$repo" rev-parse --verify "$2^{commit}")
pmdoc=packages/envoy/internal/dispatch/pmdoc
copy=$(mktemp -d "${TMPDIR:-/tmp}/run-probe.XXXXXX")
trap 'rm -rf -- "$copy"' EXIT

git -C "$repo" archive "$code" go.work go.work.sum packages/envoy packages/daemon/go.mod packages/daemon/go.sum |
  tar -x -C "$copy"
[ -z "$patch_file" ] || (cd "$copy" && patch -s -p1 < "$patch_file")
cp -- "$here/zz_shapes_probe_test.go" "$copy/$pmdoc/"
for probe in parse asks; do
  case $probe in
    parse) test='^TestZZShapesProbe$' input=$here/shapes.json variable=PMDOC_SHAPES ;;
    asks) test='^TestZZAskProbe$' input=$here/asks.json variable=PMDOC_ASKS ;;
  esac
  {
    echo "code $code"
    echo "patch ${patch_file:+$(basename "$patch_file") $(sha256sum < "$patch_file" | cut -d' ' -f1)}"
    echo "probe zz_shapes_probe_test.go $(sha256sum < "$here/zz_shapes_probe_test.go" | cut -d' ' -f1)"
    echo "input $(basename "$input") $(sha256sum < "$input" | cut -d' ' -f1)"
    echo "command cd packages/envoy && GOWORK=off $variable=<input> go test -count=1 -run '$test' -v ./internal/dispatch/pmdoc/"
    echo "--- output"
    (cd "$copy/packages/envoy" && env GOWORK=off "$variable=$input" go test -count=1 -run "$test" -v ./internal/dispatch/pmdoc/) 2>&1 |
      grep -v -E '^(=== RUN|--- PASS|PASS$|ok )'
  } > "$prefix.$probe.txt"
done
