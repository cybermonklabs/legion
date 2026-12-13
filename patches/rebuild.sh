#!/usr/bin/env bash
# Rebuild a micromark 4.0.2 patch from the npm tarball, as bun's patch of the package must apply:
# extract the tarball, apply <patch> to it, and diff the result against the tarball with
# `git diff --full-index`. With <change>, apply that diff (pull request 273's change to the
# patched initialize/document.js of lib/ and dev/lib/) on top and diff again.
#
# Usage: rebuild.sh <patch> <out.patch> [change.diff]
# Prints the tarball's SHA-256, whether the rebuild of <patch> is byte for byte <patch>, and the
# SHA-256 of what it writes to <out.patch>. Needs curl, tar, patch, git and sha256sum.
set -euo pipefail

[ $# -ge 2 ] && [ $# -le 3 ] || { sed -n '7,9p' "$0" >&2; exit 2; }
patch_in=$(realpath "$1") out=$(realpath -m "$2") change=${3:+$(realpath "$3")}
tarball_sha256=ddbea34c618d8b869600f2fdde7398526c40f6caf511fc6393877796459a7e66
work=$(mktemp -d "${TMPDIR:-/tmp}/micromark-rebuild.XXXXXX")
trap 'rm -rf -- "$work"' EXIT

curl -sSfL -o "$work/micromark-4.0.2.tgz" https://registry.npmjs.org/micromark/-/micromark-4.0.2.tgz
echo "$tarball_sha256  $work/micromark-4.0.2.tgz" | sha256sum -c --quiet
echo "tarball micromark-4.0.2.tgz $tarball_sha256"
mkdir "$work/tree" && tar -xzf "$work/micromark-4.0.2.tgz" -C "$work/tree" --strip-components=1
git -C "$work/tree" init -q && git -C "$work/tree" add -A &&
  git -C "$work/tree" -c user.email=rebuild@example.invalid -c user.name=rebuild commit -qm tarball
(cd "$work/tree" && patch -s -p1 < "$patch_in")
git -C "$work/tree" diff --no-color --full-index > "$work/rebuilt.patch"
if cmp -s "$work/rebuilt.patch" "$patch_in"; then
  echo "rebuild of $(basename "$patch_in") is byte for byte the patch"
else
  echo "rebuild of $(basename "$patch_in") differs from the patch (its files are what the patch writes)"
fi
if [ -n "$change" ]; then
  (cd "$work/tree" && patch -s -p1 < "$change")
  git -C "$work/tree" diff --no-color --full-index > "$work/rebuilt.patch"
fi
cp -- "$work/rebuilt.patch" "$out"
for file in lib/initialize/document.js dev/lib/initialize/document.js; do
  echo "$file $(sha256sum < "$work/tree/$file" | cut -d' ' -f1)"
done
echo "output $(sha256sum < "$out" | cut -d' ' -f1) $(basename "$out")"
