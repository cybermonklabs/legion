#!/usr/bin/env bash
# rebase-ctl.sh NAMES NEWHEAD OUT: for each control NAME of the file NAMES, take its commit from ctl-index.txt
# ("NAME sha ref tN"), fetch it if absent, and make it again on NEWHEAD with git merge-tree (its own parent as
# the merge base), with no working tree. Writes "NAME newsha" to OUT for each clean one and prints
# "CONFLICT NAME files..." for each other; a conflicting control gets no line.
set -u
R=/legion/workspaces/cybermonklabs/legion/infra-9444
d=$TMPDIR/tester9444
names=$1 H=$2 out=$3
: > "$out"
missing=()
while read -r n _; do
  ref=$(awk -v n="$n" '$1==n{print $3}' "$d/ctl-index.txt")
  sha=$(awk -v n="$n" '$1==n{print $2}' "$d/ctl-index.txt")
  git -C "$R" cat-file -e "$sha^{commit}" 2>/dev/null || missing+=("+$ref:refs/tester/$n")
done < "$names"
[ ${#missing[@]} -eq 0 ] || timeout 900 git -C "$R" fetch -q origin "${missing[@]}"
while read -r n _; do
  sha=$(awk -v n="$n" '$1==n{print $2}' "$d/ctl-index.txt")
  [ -n "$sha" ] || { echo "UNKNOWN $n"; continue; }
  base=$(git -C "$R" rev-parse "$sha^")
  if tree=$(git -C "$R" merge-tree --write-tree --name-only --merge-base="$base" "$H" "$sha" 2>/dev/null); then
    msg=$(git -C "$R" log -1 --format=%B "$sha")
    c=$(git -C "$R" -c user.name=tester -c user.email=tester@invalid commit-tree "$tree" -p "$H" -m "$msg")
    echo "$n $c" >> "$out"
  else
    echo "CONFLICT $n $(echo "$tree" | sed -n '2,/^$/p' | tr '\n' ' ')"
  fi
done < "$names"
wc -l < "$out"
