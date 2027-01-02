#!/usr/bin/env bash
# join_g5b.sh <folder> <repository> <head> <group or main>: the joined commit, its id in <folder>/j5b.commit
set -euo pipefail
d=$1 r=$2 c=$3 g=$4
w=packages/envoy/internal/dispatch/mergewindow
cd "$r"
git merge-tree --write-tree --name-only "$c" "$g" > "$d/j5b.merge" || true
t=$(head -1 "$d/j5b.merge")
awk 'NR>1 && !NF{exit} NR>1' "$d/j5b.merge" | sort > "$d/j5b.conflicts"
gone=()
if grep -q '/running_holder_test.go$' "$d/j5b.conflicts"; then
  ! git cat-file -e "$g:$w/running_holder_test.go" 2>/dev/null || { echo "the group keeps running_holder_test.go and changes it"; exit 1; }
  gone=($w/running_holder_test.go)
fi
printf '%s\n' $w/check_writes_test.go $w/post_plan.go "${gone[@]}" | diff - "$d/j5b.conflicts" || { echo "other conflicts than expected"; exit 1; }
rm -rf "$d/j5b"; mkdir -p "$d/j5b/$w"
for f in post_plan.go check_writes_test.go; do git show "$t:$w/$f" > "$d/j5b/$w/$f"; done
python3 -I "$d/tools/join_g5b.py" "$d/j5b"
gofmt -l "$d/j5b/packages"
python3 -I "$d/tools/imports.py" "$d/j5b"
python3 -I "$d/tools/mergecommit.py" "$r" "$d/j5b" "$c" "$d/j5b.message" "$d/j5b.commit" "$t" "$g" "${gone[@]}" | tail -5
git diff "$t" "$(cat "$d/j5b.commit")" -- $w
