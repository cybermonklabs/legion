#!/usr/bin/env bash
# merge6.sh <folder of these tools' parent> <repository> <main commit>: merge main into the head in m5.commit, and check the result. Pushes nothing.
set -euo pipefail
d=$1 repo=$2 main=$3
head=$(cat "$d/m5.commit") old=$(cat "$d/main5")
p=packages/envoy/internal/dispatch/store
export GIT_CONFIG_COUNT=2 GIT_CONFIG_KEY_0=pack.threads GIT_CONFIG_VALUE_0=1 GIT_CONFIG_KEY_1=pack.windowMemory GIT_CONFIG_VALUE_1=32m
git -C "$repo" merge-tree --write-tree --name-only --no-messages "$head" "$main" > "$d/mt7.out" && rc=0 || rc=$?
echo "merge-tree $rc"
tree=$(sed -n 1p "$d/mt7.out")
sed 1d "$d/mt7.out" | sed '/^$/d' | sort > "$d/mt7.conflicts"
printf '%s\n' "$p"/advisorystore/{keys_test,order,rows}.go | diff - "$d/mt7.conflicts"
rm -rf "$d/m6"; mkdir "$d/m6"
python3 -I "$d/tools/locks6.py" "$repo" "$main" "$head" "$d/m6"
test -z "$(gofmt -l "$d/m6")"
python3 -I "$d/tools/mergecommit.py" "$repo" "$d/m6" "$head" "$d/m6.message" "$d/m6.commit" "$tree" "$main" > "$d/m6.stat"
new=$(cat "$d/m6.commit")
echo "commit $new, parents $(git -C "$repo" log -1 --format=%p "$new")"
echo "numbers used twice: $(git -C "$repo" ls-tree --name-only "$new" "$p/migrations/" | grep 'up.sql$' | sed 's#.*/##' | cut -d_ -f1 | sort | uniq -d | tr '\n' ' ')"
changed() { git -C "$repo" diff -U0 "$1" "$2" | grep -E '^[-+]' | grep -v -E '^(\+\+\+|---) ' | sed -E 's/[[:space:]]+/ /g' | sort; }
changed "$old" "$head" > "$d/change.before"; changed "$main" "$new" > "$d/change.after"
echo "lines of this change: $(wc -l < "$d/change.before") before, $(wc -l < "$d/change.after") after; differences:"
diff "$d/change.before" "$d/change.after" || true
echo "files of this change: $(git -C "$repo" diff --name-only "$old" "$head" | wc -l) before, $(git -C "$repo" diff --name-only "$main" "$new" | wc -l) after"
diff <(git -C "$repo" diff --name-only "$old" "$head") <(git -C "$repo" diff --name-only "$main" "$new") || true
