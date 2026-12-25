#!/bin/bash
WS=/legion/scratch/tmp/ws-rs
D=$WS/packages/envoy/internal/fanout/controls
cd "$WS" || exit 2

redo() {
  local name=$1 file=$2 copy=$3
  local header
  header=$(awk '/^--- a\//{exit} {print}' "$D/$name.patch")
  {
    printf '%s\n\n' "$header"
    diff -u --label "a/$file" --label "b/$file" "$WS/$file" "$copy"
  } > "$D/$name.patch.new"
  mv "$D/$name.patch.new" "$D/$name.patch"
  git apply --check "$D/$name.patch" && echo "apply-ok $name" || echo "APPLY-FAILS $name"
}

for spec in "$@"; do
  IFS=: read -r name file copy <<< "$spec"
  redo "$name" "$file" "$copy"
done
echo "### done"
