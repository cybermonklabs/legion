#!/usr/bin/env bash
# w6.sh <folder> <repository> <head>: put the deletion 6c3cc161 onto a head of #20257 that has no journal lock.
set -euo pipefail
d=$1 r=$2 c=$3
was=6c3cc16191bf7b09e783cb91676062963d72c0cd
cd "$r"
[ -s "$d/w7.merge" ] || git merge-tree --write-tree --merge-base=$was^ "$c" $was > "$d/w7.merge" || true
t=$(head -1 "$d/w7.merge")
rm -rf "$d/w7"; mkdir "$d/w7"
w=packages/envoy/internal/dispatch/mergewindow
{ git diff --name-only "$c" "$t"; printf '%s\n' $w/{publisher,check_write_budget,evaluator,evaluator_state,post_verdicts}.go $w/mergewindowtest/harness.go $w/{publication_adoption,title_patch}_test.go; } | sort -u | while read -r f; do
  git cat-file -e "$t:$f" 2>/dev/null || { echo "gone: $f"; continue; }
  mkdir -p "$d/w7/$(dirname "$f")"; git show "$t:$f" > "$d/w7/$f"
done
python3 -I "$d/tools/w7.py" "$d/w7"
python3 -I "$d/tools/renumber.py" "$d/w7" 20270102030000=20270102120000 20270102030001=20270102120001
gofmt -l "$d/w7/packages"
python3 -I "$d/tools/imports.py" "$d/w7"
grep -rn -E 'merge_window_(verdicts|post_attempts)|check_run_attempts_in_turn' "$d/w7" --include='*.go' --include='*.ts' --include='*.md' | cut -c1-200 || true
python3 -I "$d/tools/commit.py" "$r" "$d/w7" "$c" "$d/w2.message" "$d/w7.commit" | tail -30
