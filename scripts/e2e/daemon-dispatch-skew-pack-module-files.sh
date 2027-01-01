#!/usr/bin/env bash
set -euo pipefail

fail() { printf 'skew pack modules: %s\n' "$*" >&2; exit 1; }
[[ $# == 6 ]] || fail "usage: $0 <pack> <commit> <tree> <output-directory> <go> <import-daemon-dispatch-skew-pack.sh>"
pack=$1 commit=$2 tree=$3 out=$4 go=$5 import=$6
[[ $commit =~ ^[0-9a-f]{40}$ && $tree =~ ^[0-9a-f]{40}$ ]] || fail "the pinned commit '$commit' and tree '$tree' are not both 40 hex digits"
# The go command is the host-compatible SDK's bin/go, which bazel/skew_packs.bzl passes. Only an absolute
# path to an executable file named go is run, so env below runs that go and never one that PATH finds.
[[ $go == /* && ${go##*/} == go && -f $go && -x $go ]] || fail "the go command '$go' is not an absolute path to an executable file named go"
[[ -f $pack ]] || fail "no pack at $pack"
[[ ! -e $out && ! -L $out ]] || fail "$out exists"
mapfile -t inherited < <(git rev-parse --local-env-vars)
((${#inherited[@]} > 0)) || fail 'cannot list the Git repository variables'
unset "${inherited[@]}"
export GIT_NO_LAZY_FETCH=1 GIT_NO_REPLACE_OBJECTS=1 GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null
scratch=$(mktemp -d "${TMPDIR:-/tmp}/skew-pack-modules.XXXXXXXX")
trap 'rm -rf -- "$scratch"' EXIT
git_dir=$scratch/git
git init -q --bare --template= --object-format=sha1 "$git_dir"
git -C "$git_dir" index-pack --stdin <"$pack" >/dev/null || fail "cannot index $pack"
objects=$(git -C "$git_dir" cat-file --batch-all-objects --batch-check='%(objecttype) %(objectname)') ||
  fail "cannot list the objects of $pack"
mapfile -t commits < <(awk '$1 == "commit" {print $2}' <<<"$objects")
((${#commits[@]} == 1)) || fail "$pack holds ${#commits[@]} commits, not 1"
[[ ${commits[0]} == "$commit" ]] || fail "$pack holds commit ${commits[0]}, not the pinned commit $commit"
# The launcher's import checks, before any download: the commit's root tree is the pinned tree, and
# every object of the commit is in the pack, and no other.
git init -q --template= --object-format=sha1 "$scratch/check" || fail 'cannot make a scratch repository'
bash "$import" "$scratch/check" "$pack" "$commit" "$tree" >&2 || fail "$pack is not a complete pack of commit $commit tree $tree"

take() {
  local path=$1 need=$2 type
  if ! type=$(git -C "$git_dir" cat-file -t "$commit:$path" 2>/dev/null); then
    [[ $need == optional ]] || fail "$commit has no $path"
    return 0
  fi
  [[ $type == blob ]] || fail "$path at $commit is a $type, not a file"
  mkdir -p -- "$(dirname -- "$out/$path")"
  git -C "$git_dir" cat-file blob "$commit:$path" >"$out/$path" || fail "cannot read $path at $commit"
}

mkdir -p -- "$out"
take go.work required
take go.work.sum optional
uses=$(cd "$out" && env HOME="$scratch" GOPATH="$scratch/go" GOENV=off GOFLAGS='' GOTOOLCHAIN=local GOWORK='' \
  "$go" work edit -json go.work | sed -n 's/^[[:space:]]*"DiskPath": "\(.*\)",\{0,1\}$/\1/p') ||
  fail "go work edit -json cannot read go.work at $commit"
[[ -n $uses ]] || fail "go.work at $commit uses no module"
while IFS= read -r dir; do
  [[ $dir != /* && /$dir/ != */../* && $dir != *[\\\"]* ]] || fail "go.work at $commit uses $dir, outside the commit's tree or with an escaped character"
  dir=${dir#./}
  dir=${dir%/}
  [[ $dir != . ]] || dir=''
  take "${dir:+$dir/}go.mod" required
  take "${dir:+$dir/}go.sum" optional
done <<<"$uses"
printf '%s %s\n' "$commit" "$tree"
