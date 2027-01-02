#!/usr/bin/env bash
# faults.sh <ref> <base>: the stored faults that name a Go file changed since <base>, and which of them apply to <base> and not to <ref>, without fuzz
cd /legion/scratch/tmp/impl || exit 2
G="git -C w-lossj"; c=$(mktemp -d)
$G diff --name-only "$2" "$1" -- '*.go' > "$c/names"
GIT_INDEX_FILE=$c/new $G read-tree "$1"; GIT_INDEX_FILE=$c/old $G read-tree "$2"
$G grep -l -F -f "$c/names" "$1" -- '*.patch' | cut -d: -f2- > "$c/patches"
while read -r p; do
  $G show "$1:$p" > "$c/p"
  GIT_INDEX_FILE=$c/new $G apply --cached --check "$c/p" 2> "$c/err" && continue
  if $G show "$2:$p" > "$c/q" 2>/dev/null && GIT_INDEX_FILE=$c/old $G apply --cached --check "$c/q" 2>/dev/null; then echo "NEWLY BROKEN $p: $(sed -n 1p "$c/err")"; else echo "needed fuzz before too: $p"; fi
done < "$c/patches"
echo "$(wc -l < "$c/patches") faults name a changed file"
rm -r "$c"
