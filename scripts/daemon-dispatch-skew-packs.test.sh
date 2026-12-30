#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")"/.. && pwd)
work=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/skew-packs.XXXXXXXX")
trap 'rm -rf -- "$work"' EXIT
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null
export GIT_AUTHOR_NAME=fixture GIT_AUTHOR_EMAIL=fixture@example.invalid
export GIT_COMMITTER_NAME=fixture GIT_COMMITTER_EMAIL=fixture@example.invalid

git init -q --template= --object-format=sha1 "$work/src"
printf 'old\n' >"$work/src/file"
git -C "$work/src" add file
git -C "$work/src" commit -qm parent
parent=$(git -C "$work/src" rev-parse HEAD)
printf 'new\n' >"$work/src/file"
git -C "$work/src" add file
git -C "$work/src" commit -qm tip
commit=$(git -C "$work/src" rev-parse HEAD)
tree=$(git -C "$work/src" rev-parse 'HEAD^{tree}')
blob=$(git -C "$work/src" rev-parse HEAD:file)

make_pack=$root/scripts/e2e/make-daemon-dispatch-skew-pack.sh
import_pack=$root/scripts/e2e/import-daemon-dispatch-skew-pack.sh
if [[ ! -f $make_pack || ! -f $import_pack ]]; then
  echo 'skew pack fixture: pack creation and import are not implemented' >&2
  exit 1
fi
bash "$make_pack" "$work/src" "$commit" "$work/good.pack"
printf '%s\n' "$commit" "$tree" | git -C "$work/src" pack-objects --stdout >"$work/missing-blob.pack"
printf '%s\n' "$commit" "$tree" "$blob" "$parent" | git -C "$work/src" pack-objects --stdout >"$work/extra-history.pack"

reject() {
  local reason=$1 output
  shift
  output=$(bash "$import_pack" "$@" 2>&1) && { echo "accepted a pack that should fail: $reason" >&2; exit 1; }
  if [[ $output != *"$reason"* ]]; then printf 'expected %s, got\n%s\n' "$reason" "$output" >&2; exit 1; fi
  printf '%s\n' "$output"
}

git init -q --template= --object-format=sha1 "$work/target"
reject "missing commit $parent" "$work/target" "$work/good.pack" "$parent" "$tree"
reject "wrong root tree for $commit" "$work/target" "$work/good.pack" "$commit" "$blob"
reject "missing object ?$blob" "$work/target" "$work/missing-blob.pack" "$commit" "$tree"
reject 'pack includes objects outside the pinned shallow tree' "$work/target" "$work/extra-history.pack" "$commit" "$tree"
bash "$import_pack" "$work/target" "$work/good.pack" "$commit" "$tree"
[[ $(git -C "$work/target" rev-parse --is-shallow-repository) = true ]]
[[ $(git -C "$work/target" show "$commit:file") = new ]]
if git -C "$work/target" cat-file -e "$parent" 2>/dev/null; then
  echo 'the pack unexpectedly contains parent history' >&2
  exit 1
fi
printf 'skew pack fixture: verified good pack and rejected wrong commit, wrong tree, missing blob, and extra history\n'
