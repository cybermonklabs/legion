#!/usr/bin/env bash
set -euo pipefail

fail() { printf 'skew pack: %s\n' "$*" >&2; exit 1; }
[[ $# == 4 ]] || fail "usage: $0 <scratch-repo> <pack> <commit-id> <tree-id>"
repo=$1 pack=$2 commit=$3 tree=$4
[[ $commit =~ ^[0-9a-f]{40}$ && $tree =~ ^[0-9a-f]{40}$ ]] || fail 'expected full SHA-1 object IDs'
mapfile -t inherited < <(git rev-parse --local-env-vars)
((${#inherited[@]} > 0)) || fail 'cannot list the Git repository variables'
unset "${inherited[@]}"
export GIT_NO_LAZY_FETCH=1 GIT_NO_REPLACE_OBJECTS=1 GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null
git_dir=$(git -C "$repo" rev-parse --absolute-git-dir)
[[ ! -e $git_dir/objects/info/alternates ]] || fail "the scratch repository $repo borrows objects through $git_dir/objects/info/alternates"
verify=$(mktemp -d "$git_dir/verify.XXXXXXXX")
trap 'rm -rf -- "$verify"' EXIT
git init -q --bare --template= --object-format=sha1 "$verify"
git -C "$verify" index-pack --stdin <"$pack" >/dev/null || fail "cannot index $pack"
[[ $(git -C "$verify" cat-file -t "$commit" 2>/dev/null) == commit ]] || fail "missing commit $commit in $pack"
actual=$(git -C "$verify" rev-parse --verify "$commit^{tree}") || fail "cannot read root tree for $commit"
[[ $actual == "$tree" ]] || fail "wrong root tree for $commit: $actual, expected $tree"
printf '%s\n' "$commit" >"$verify/shallow"
objects=$(git -C "$verify" rev-list --objects --missing=print "$commit") || fail "cannot list reachable objects for $commit"
[[ -n $objects ]] || fail "no reachable objects for $commit"
missing=$(awk '/^\?/ {print; exit}' <<<"$objects")
[[ -z $missing ]] || fail "missing object $missing for $commit"
reachable=$(cut -d ' ' -f1 <<<"$objects" | LC_ALL=C sort -u)
packed=$(git -C "$verify" cat-file --batch-all-objects --batch-check='%(objectname)' | LC_ALL=C sort -u)
[[ $packed == "$reachable" ]] || fail "pack includes objects outside the pinned shallow tree for $commit"
git -C "$repo" fetch --no-tags --no-write-fetch-head --no-auto-maintenance --update-shallow -- "$verify" "$commit" ||
  fail "cannot import $commit from $pack"
imported=$(git -C "$repo" rev-list --objects --missing=print "$commit") || fail "cannot list the objects of $commit after the import"
[[ $(cut -d ' ' -f1 <<<"$imported" | LC_ALL=C sort -u) == "$reachable" ]] || fail "after the import, $repo does not hold every object of $commit"
printf 'skew pack: verified commit %s tree %s\n' "$commit" "$tree"
