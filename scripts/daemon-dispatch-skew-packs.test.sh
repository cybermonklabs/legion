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
printf 'extra\n' >"$work/src/second"
git -C "$work/src" add second
git -C "$work/src" commit -qm second
second=$(git -C "$work/src" rev-parse HEAD)
second_tree=$(git -C "$work/src" rev-parse 'HEAD^{tree}')
extra=$(git -C "$work/src" rev-parse HEAD:second)

make_pack=$root/scripts/e2e/make-daemon-dispatch-skew-pack.sh
import_pack=$root/scripts/e2e/import-daemon-dispatch-skew-pack.sh
bash "$make_pack" "$work/src" "$commit" "$work/good.pack"
printf '%s\n' "$commit" "$tree" | git -C "$work/src" pack-objects --stdout >"$work/missing-blob.pack"
printf '%s\n' "$commit" "$tree" "$blob" "$parent" | git -C "$work/src" pack-objects --stdout >"$work/extra-history.pack"
printf '%s\n' "$second" "$second_tree" "$extra" | git -C "$work/src" pack-objects --stdout >"$work/second-missing-blob.pack"

reject() {
  local reason=$1 output
  shift
  output=$(bash "$import_pack" "$@" 2>&1) && { echo "accepted a pack that should fail: $reason" >&2; exit 1; }
  if [[ $output != *"$reason"* ]]; then printf 'expected %s, got\n%s\n' "$reason" "$output" >&2; exit 1; fi
  printf '%s\n' "$output"
}
state() { cat "$1/.git/shallow" 2>/dev/null; ls "$1/.git/objects/pack"; }

git init -q --template= --object-format=sha1 "$work/target"
git init -q --template= --object-format=sha1 "$work/decoy"
reject "missing commit $parent" "$work/target" "$work/good.pack" "$parent" "$tree"
reject "wrong root tree for $commit" "$work/target" "$work/good.pack" "$commit" "$blob"
reject "missing object ?$blob" "$work/target" "$work/missing-blob.pack" "$commit" "$tree"
GIT_ALTERNATE_OBJECT_DIRECTORIES=$work/src/.git/objects reject "missing object ?$blob" "$work/target" "$work/missing-blob.pack" "$commit" "$tree"
reject 'pack includes objects outside the pinned shallow tree' "$work/target" "$work/extra-history.pack" "$commit" "$tree"
GIT_DIR=$work/decoy/.git GIT_OBJECT_DIRECTORY=$work/decoy/.git/objects bash "$import_pack" "$work/target" "$work/good.pack" "$commit" "$tree"
[[ $(git -C "$work/target" rev-parse --is-shallow-repository) = true ]]
[[ $(git -C "$work/target" show "$commit:file") = new ]]
if git -C "$work/target" cat-file -e "$parent" 2>/dev/null; then
  echo 'the pack unexpectedly contains parent history' >&2
  exit 1
fi
if git -C "$work/decoy" cat-file -e "$commit" 2>/dev/null; then
  echo 'an inherited GIT_DIR sent the import to another repository' >&2
  exit 1
fi
before=$(state "$work/target")
reject "missing object ?$blob" "$work/target" "$work/second-missing-blob.pack" "$second" "$second_tree"
[[ $(state "$work/target") == "$before" ]] || { echo 'a rejected second pack changed the scratch repository' >&2; exit 1; }

mkdir "$work/out-dir"
if bash "$make_pack" "$work/src" "$commit" "$work/out-dir" 2>"$work/out-dir.err"; then
  echo 'pack creation accepted an existing directory as its output' >&2
  exit 1
fi
[[ -z $(ls -A "$work/out-dir") ]] || { echo 'pack creation wrote into the existing output directory' >&2; exit 1; }
[[ -z $(compgen -G "$work/out-dir.????????") ]] || { echo 'pack creation left its temporary file beside the output' >&2; exit 1; }
cat "$work/out-dir.err"
printf 'skew pack fixture: verified good pack and rejected wrong commit, wrong tree, missing blob, missing blob behind an inherited alternate, extra history, a second pack that relies on the first import, and a directory as output; an inherited GIT_DIR left the import in place\n'
