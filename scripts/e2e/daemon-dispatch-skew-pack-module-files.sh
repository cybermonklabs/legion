#!/usr/bin/env bash
set -euo pipefail

fail() { printf 'skew pack modules: %s\n' "$*" >&2; exit 1; }
[[ $# == 3 ]] || fail "usage: $0 <pack> <output-directory> <go>"
pack=$1 out=$2 go=$3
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
mapfile -t commits < <(git -C "$git_dir" cat-file --batch-all-objects --batch-check='%(objecttype) %(objectname)' |
  awk '$1 == "commit" {print $2}')
((${#commits[@]} == 1)) || fail "$pack holds ${#commits[@]} commits, not 1"
commit=${commits[0]}
tree=$(git -C "$git_dir" rev-parse --verify "$commit^{tree}") || fail "cannot read the root tree of $commit"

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
uses=$(cd "$out" && HOME=$scratch GOPATH=$scratch/go GOENV=off GOFLAGS='' GOTOOLCHAIN=local GOWORK='' \
  "$go" work edit -json go.work | sed -n 's/^[[:space:]]*"DiskPath": "\(.*\)",\{0,1\}$/\1/p') ||
  fail "go work edit -json cannot read go.work at $commit"
[[ -n $uses ]] || fail "go.work at $commit uses no module"
while IFS= read -r dir; do
  [[ $dir != /* && /$dir/ != */../* ]] || fail "go.work at $commit uses $dir, outside the commit's tree"
  dir=${dir#./}
  dir=${dir%/}
  [[ $dir != . ]] || dir=''
  take "${dir:+$dir/}go.mod" required
  take "${dir:+$dir/}go.sum" optional
done <<<"$uses"
printf '%s %s\n' "$commit" "$tree"
