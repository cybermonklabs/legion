#!/bin/bash
WS=/legion/scratch/tmp/ws-rs
D=$WS/packages/envoy/internal/fanout/controls
cd "$WS" || exit 2
for name in "$@"; do
  p=$D/$name.patch
  tmp=$(mktemp -d)
  files=$(grep -E '^\+\+\+ b/' "$p" | sed 's#^+++ b/##')
  for f in $files; do
    mkdir -p "$tmp/$(dirname "$f")"
    cp "$WS/$f" "$tmp/$f"
  done
  if ! patch -p1 -d "$tmp" --fuzz=3 --no-backup-if-mismatch -s < "$p"; then
    echo "PATCH-FAILS $name"
    rm -rf "$tmp"
    continue
  fi
  header=$(awk '/^--- a\//{exit} {print}' "$p")
  {
    printf '%s\n\n' "$header"
    for f in $files; do
      diff -u --label "a/$f" --label "b/$f" "$WS/$f" "$tmp/$f"
    done
  } > "$p.new"
  mv "$p.new" "$p"
  rm -rf "$tmp"
  git apply --check "$p" && echo "apply-ok $name" || echo "APPLY-FAILS $name"
done
echo "### done"
