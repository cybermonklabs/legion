#!/usr/bin/env bash
# Pins the native clock proof's carried tree (tools/moves/README.md, "Native clock proof"): builds
# //tools/moves/cmd/legion-carry:native_clock_carried, pushes its two trees as commits on the
# fixture's head under the tag it is given, writes their pins into native_clock.bzl, and writes the Go
# targets the move reaches, as the action derived them, into native_clock_targets.bzl.
#
# Usage, from the repository root: tools/moves/cmd/legion-carry/native-clock-pin.sh <tag>
# where <tag> is the next fixtures/native-clock-carried-<n>.
set -euo pipefail
tag=${1:?usage: native-clock-pin.sh fixtures/native-clock-carried-<n>}
here=tools/moves/cmd/legion-carry
fixture=e1d913cca477f8dc94e99aa99fec09691b0d4e78

bazel build "//$here:native_clock_carried"
outputs=$(bazel cquery --output=files "//$here:native_clock_carried" 2>/dev/null)
carried=$(grep '\.tar$' <<<"$outputs")
results=$(grep '\.results\.json$' <<<"$outputs")

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
tar -xf "$carried" -C "$work"
base_tree=$(git --git-dir="$work/carried.git" rev-parse 'refs/heads/base^{tree}')
head_tree=$(git --git-dir="$work/carried.git" rev-parse 'refs/heads/head^{tree}')
git fetch -q --no-tags "$work/carried.git" refs/heads/base refs/heads/head
git cat-file -e "$fixture^{commit}" 2>/dev/null || git fetch -q --depth=1 --no-tags origin "$fixture"

export GIT_AUTHOR_NAME="native clock" GIT_AUTHOR_EMAIL=native-clock@example.invalid GIT_AUTHOR_DATE="@0 +0000"
export GIT_COMMITTER_NAME="native clock" GIT_COMMITTER_EMAIL=native-clock@example.invalid GIT_COMMITTER_DATE="@0 +0000"
base=$(git commit-tree "$base_tree" -p "$fixture" -m "native clock: the root-module map's output with the clock move's map")
head=$(git commit-tree "$head_tree" -p "$base" -m "native clock: the clock move's output")
git tag "$tag" "$head"
git push origin "refs/tags/$tag"

sha256=$(curl -fsSL "https://github.com/cybermonklabs/legion/archive/$head.tar.gz" | sha256sum | cut -d' ' -f1)
sed -i \
  -e "s/^_CARRIED_COMMIT = .*/_CARRIED_COMMIT = \"$head\"/" \
  -e "s/^_CARRIED_TREE = .*/_CARRIED_TREE = \"$head_tree\"/" \
  -e "s/^_CARRIED_BASE_TREE = .*/_CARRIED_BASE_TREE = \"$base_tree\"/" \
  -e "s/^_CARRIED_SHA256 = .*/_CARRIED_SHA256 = \"$sha256\"/" \
  "$here/native_clock.bzl"
python3 - "$results" "$here/native_clock_targets.bzl" <<'PY'
import json, sys
targets = json.load(open(sys.argv[1]))["targets"]
labels = "".join('    "@native_clock_carried%s",\n' % target for target in targets)
open(sys.argv[2], "w").write(
    '"""The Go targets the native clock move reaches in the pinned carried tree, as NativeClockCarry derives them (native-clock-pin.sh writes this file)."""\n\n'
    "NATIVE_CLOCK_TARGETS = [\n" + labels + "]\n"
)
PY
echo "pinned $tag: commit $head, tree $head_tree, base tree $base_tree, archive sha256 $sha256; $(grep -c '@native_clock_carried' "$here/native_clock_targets.bzl") targets"
