#!/usr/bin/env bash
# Harness for moves.sh over scratch repositories: no map since the base writes []; maps in the order
# the first-parent history adds them, not the order of their ids, each manifest as the tree holds
# it; the maps a merge brings in the order of its second parent's history; a base that holds a map
# leaves it out; and a map no commit adds, two maps one commit that is no merge adds, and bad
# arguments refused. It reads the base's maps through a reader of bazel/change-base.sh's interface
# that copies them from the scratch repository's own objects: //bazel:change_base_test tests
# change-base.sh itself, which bazel/BUILD.bazel does not export to this package.
#
# Run from anywhere: bash packages/envoy/internal/lint/testsleep/moves.test.sh
set -euo pipefail

tool=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/moves.sh

passed=0 failed=0
# check <description> <true|false>: counts and prints one assertion.
check() {
  if [ "$2" = true ]; then
    echo "  PASS: $1"
    passed=$((passed + 1))
  else
    echo "  FAIL: $1"
    failed=$((failed + 1))
  fi
}
is() { [ "$1" = "$2" ] && echo true || echo false; }
# A here-string, not a pipe: grep -q stops at its first match, and a writer into a pipe would then
# take SIGPIPE, which pipefail reports as a failure.
contains() { grep -q -- "$2" <<< "$1" && echo true || echo false; }

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
unset "${!GIT_@}"
export GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1
repo=$work/repo
registry=tools/moves/registry

# The reader: change-base.sh's arguments and output, <out>/files/<path> for each file the commit
# holds below each directory's path, from the checkout's own objects.
reader=$work/reader.sh
cat > "$reader" << 'EOF'
set -euo pipefail
checkout=$1 commit=$2 out=$3
shift 3
for path in "$@"; do
  git -C "$checkout" ls-tree -r -z --name-only "$commit" -- "$path" > "$out.list"
  while IFS= read -r -d '' file; do
    mkdir -p "$(dirname "$out/files/$file")"
    git -C "$checkout" cat-file blob "$commit:$file" > "$out/files/$file"
  done < "$out.list"
done
EOF

# commit <git argument>...: commits the tree as it stands with the arguments, and prints the id.
commit() {
  git -C "$repo" add -A
  git -C "$repo" -c user.name=fixture -c user.email=fixture@example.invalid commit -q "$@"
  git -C "$repo" rev-parse HEAD
}

# map <id>: writes the manifest of a rename whose id is <id>.
map() {
  mkdir -p "$repo/$registry/$1"
  printf '{"id": "%s", "kind": "file_rename", "sources": ["from/%s"], "destinations": ["to/%s"]}\n' "$1" "$1" "$1" > "$repo/$registry/$1/manifest.json"
}

# run <base>: moves.sh over the repository and <base>, its status in $status, its stderr in $err.
run() {
  status=0
  rm -f "$work/moves.json"
  bash "$tool" "$repo" "$1" "$reader" "$work/moves.json" 2> "$work/stderr" || status=$?
  err=$(cat "$work/stderr")
}

# ids: the ids of the manifests moves.json holds, in its order.
ids() {
  grep -o '"id": "[^"]*"' "$work/moves.json" | cut -d'"' -f4 | paste -sd ' ' -
}

git init -q -b main "$repo"
mkdir -p "$repo/$registry"
printf 'registry\n' > "$repo/$registry/BUILD.bazel"
base=$(commit -m base)

echo "case: no map since the base"
run "$base"
check "it exits 0" "$(is "$status" 0)"
check "it writes []" "$(is "$(cat "$work/moves.json")" "[]")"

echo "case: maps in the order the first-parent history adds them"
map 20261230000000-b
after_b=$(commit -m b)
map 20261201000000-a
commit -m a > /dev/null
run "$base"
check "it exits 0" "$(is "$status" 0)"
check "it orders b, added first, before a, whose id is earlier" "$(is "$(ids)" "20261230000000-b 20261201000000-a")"
{ printf '['; cat "$repo/$registry/20261230000000-b/manifest.json"; printf ','; cat "$repo/$registry/20261201000000-a/manifest.json"; printf ']\n'; } > "$work/expected"
check "it writes each manifest as the tree holds it, in a JSON array" \
  "$(cmp -s "$work/expected" "$work/moves.json" && echo true || echo false)"

echo "case: the maps a merge brings"
git -C "$repo" checkout -q -b side
map 20261215000000-d
commit -m d > /dev/null
map 20261210000000-c
commit -m c > /dev/null
git -C "$repo" checkout -q main
git -C "$repo" -c user.name=fixture -c user.email=fixture@example.invalid merge -q --no-ff -m merge side
run "$base"
check "it exits 0" "$(is "$status" 0)"
check "it orders the merge's maps by its second parent's history" \
  "$(is "$(ids)" "20261230000000-b 20261201000000-a 20261215000000-d 20261210000000-c")"

echo "case: a base that holds a map"
run "$after_b"
check "it exits 0" "$(is "$status" 0)"
check "it leaves out the map the base holds" "$(is "$(ids)" "20261201000000-a 20261215000000-d 20261210000000-c")"

echo "case: a map no commit adds"
map 20261231000000-e
run "$base"
check "it exits 1" "$(is "$status" 1)"
check "it names the map and asks to commit it" "$(contains "$err" "adds the maps 20261231000000-e, .*commit them")"
check "it writes no moves.json" "$(is "$(test -e "$work/moves.json" && echo yes || echo no)" no)"
rm -r "${repo:?}/$registry/20261231000000-e"

echo "case: two maps one commit that is no merge adds"
map 20261231000000-f
map 20261231000001-g
commit -m fg > /dev/null
run "$base"
check "it exits 1" "$(is "$status" 1)"
check "it names the commit's maps" "$(contains "$err" "adds the maps 20261231000000-f 20261231000001-g together and is no merge")"

echo "case: bad arguments"
status=0
bash "$tool" "$repo" "$base" 2> "$work/stderr" || status=$?
check "it exits 2" "$(is "$status" 2)"
check "it prints its usage" "$(contains "$(cat "$work/stderr")" "^usage: moves.sh")"

echo
echo "Results: $passed passed, $failed failed"
[ "$failed" -eq 0 ]
