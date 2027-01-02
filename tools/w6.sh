#!/usr/bin/env bash
# w6.sh <folder> <repository> <head>: put the deletion 6c3cc161 onto a head of #20257 that has no journal lock.
set -euo pipefail
d=$1 r=$2 c=$3
was=6c3cc16191bf7b09e783cb91676062963d72c0cd
cd "$r"
git merge-tree --write-tree --merge-base=$was^ "$c" $was > "$d/w6.merge" || true
t=$(head -1 "$d/w6.merge")
rm -rf "$d/w6"; mkdir "$d/w6"
w=packages/envoy/internal/dispatch/mergewindow
{ git diff --name-only "$c" "$t"; printf '%s\n' $w/{publisher,check_write_budget,evaluator,evaluator_state,post_verdicts}.go $w/mergewindowtest/harness.go $w/{publication_adoption,title_patch}_test.go; } | sort -u | while read -r f; do
  git cat-file -e "$t:$f" 2>/dev/null || { echo "gone: $f"; continue; }
  mkdir -p "$d/w6/$(dirname "$f")"; git show "$t:$f" > "$d/w6/$f"
done
python3 -I "$d/tools/w6.py" "$d/w6"
gofmt -l "$d/w6/packages"
python3 -I "$d/tools/imports.py" "$d/w6"
grep -rn -E 'merge_window_(verdicts|post_attempts)|check_run_attempts_in_turn' "$d/w6" --include='*.go' --include='*.ts' --include='*.md' | cut -c1-200 || true
python3 -I "$d/tools/commit.py" "$r" "$d/w6" "$c" "$d/w2.message" "$d/w6.commit" | tail -30
