#!/usr/bin/env bash
# Reproduce the product's two recaptures of testdata/attribute-encodings.json (LINUX-3830):
#   step A, the 14 rows the correction moves, at the confined reference 380300521e7f, with the
#           class corrected-reference;
#   step B, the 4 of them whose markdown LINUX-3425's writers change, at ed41df93275b, the
#           correction alone on main, as an ordinary recapture.
# Each runs in a git-archive copy of its commit with harness.b47d8ee7.attribute_encodings_test.go
# (the product's harness) copied in, and, for step A, main's testdata/browser-attributes.json,
# which the reference's baseline lacks. Step A starts from main 9e78cb99's committed capture.
# Usage: run-recapture.sh <repo> <out-dir>   (needs git, go; writes step-a.json and step-b.json)
set -euo pipefail
[ $# -eq 2 ] || { sed -n '2,10p' "$0" >&2; exit 2; }
repo=$1 out=$2
here=$(cd "$(dirname "$0")" && pwd)
pmdoc=packages/envoy/internal/dispatch/pmdoc
main=9e78cb990a2efe948a5a6f99921e11fcb0d1f243
reference=380300521e7f24762564cf188773949d70c06fd7
correction=ed41df93275b82dca49b2755e54a4b6016fba3d3
rows=""
for name in empty-items-in-a-quote-after-indented-code generated-indented-code-g21-g7991-round6 \
  generated-indented-code-g22-g1471-round6 lists-after-code-after-a-list lists-after-code-after-a-quote \
  lists-opening-in-a-container-after-code tab-indented-list-markers; do
  rows="$rows,testdata/corpus/$name.md,$name"
done
mkdir -p "$out"
out=$(cd "$out" && pwd)
copy() { # $1 commit, $2 directory
  mkdir -p "$2"
  git -C "$repo" archive "$1" go.work go.work.sum packages/envoy packages/daemon/go.mod packages/daemon/go.sum | tar -x -C "$2"
  cp -- "$here/harness.b47d8ee7.attribute_encodings_test.go" "$2/$pmdoc/attribute_encodings_test.go"
}
work=$(mktemp -d "${TMPDIR:-/tmp}/run-recapture.XXXXXX")
trap 'rm -rf -- "$work"' EXIT
copy "$reference" "$work/a"
git -C "$repo" show "$main:$pmdoc/testdata/browser-attributes.json" > "$work/a/$pmdoc/testdata/browser-attributes.json"
git -C "$repo" show "$main:$pmdoc/testdata/attribute-encodings.json" > "$out/step-a.json"
(cd "$work/a/packages/envoy" && GOWORK=off PMDOC_CAPTURE_BASE=$reference PMDOC_CAPTURE_CLASS=corrected-reference \
  PMDOC_CAPTURE_ROWS="${rows#,}" PMDOC_CAPTURE_REASON='dispatch://LINUX-3830/comment/fcb603a0-7dc1-4f95-90e8-9d2f08591c69' \
  PMDOC_CAPTURE_ENCODINGS="$out/step-a.json" go test -count=1 -run '^TestEveryAttributeEncodingIsTheBases$' ./internal/dispatch/pmdoc/)
copy "$correction" "$work/b"
cp -- "$out/step-a.json" "$out/step-b.json"
(cd "$work/b/packages/envoy" && GOWORK=off PMDOC_CAPTURE_BASE=$correction \
  PMDOC_CAPTURE_ROWS='testdata/corpus/generated-indented-code-g22-g1471-round6.md,generated-indented-code-g22-g1471-round6,testdata/corpus/lists-opening-in-a-container-after-code.md,lists-opening-in-a-container-after-code' \
  PMDOC_CAPTURE_REASON="LINUX-3425's requirement on the Markdown writers, changed by #8655: dispatch://LINUX-3830/comment/fcb603a0-7dc1-4f95-90e8-9d2f08591c69" \
  PMDOC_CAPTURE_ENCODINGS="$out/step-b.json" go test -count=1 -run '^TestEveryAttributeEncodingIsTheBases$' ./internal/dispatch/pmdoc/)
sha256sum "$out/step-a.json" "$out/step-b.json"
