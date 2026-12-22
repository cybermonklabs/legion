#!/usr/bin/env bash
# Run by legion-remote-test.sh --sh at a head: which of INFRA-7125's v16 labels a set of changed
# files reaches (bazel query rdeps), with a positive control file each label is known to hold.
# The caller prepends CHANGED='<space-separated repository paths>' and LABELS='<labels>'.
set -uo pipefail
out=/work/results
mkdir -p "$out"
tools=/work/bazel-tools
mkdir -p "$tools"
curl -fsSL --retry 3 --max-time 120 https://github.com/bazelbuild/bazelisk/releases/download/v1.31.0/bazelisk-linux-amd64 -o "$tools/bazel"
echo "37c6c243a5a0d2cb6a16a74012c108c47ae9eb5c0455251881e66e7f393a4ce1  $tools/bazel" | sha256sum -c
chmod 0755 "$tools/bazel"
export PATH="$tools:$PATH" BAZELISK_HOME=/work/cache/bazelisk BAZELISK_VERIFY_SHA256=bc4b5efbaf8b1d85913fb0e6873e40e4d9b33244d30cbbbbcd1b7835d940f8fa
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
labels=$(printf '%s ' $LABELS)
q() { bazel query --keep_going --noshow_progress "$1" 2>"$out/query.err"; }
: >"$out/reach.txt"
for f in $CHANGED ciphertoken-positive-control; do
  if [ "$f" = ciphertoken-positive-control ]; then
    path=packages/envoy/internal/ciphertoken/brokertoken.go
    tag=positive-control
  else
    path=$f
    tag=changed
  fi
  if [ ! -e "$path" ]; then
    printf '%s %s: deleted at the head\n' "$tag" "$path" | tee -a "$out/reach.txt"
    continue
  fi
  label=$(q "$path" | head -1)
  if [ -z "$label" ]; then
    printf '%s %s: no Bazel target holds it (%s)\n' "$tag" "$path" "$(tail -1 "$out/query.err")" | tee -a "$out/reach.txt"
    continue
  fi
  hits=$(q "set($labels) intersect rdeps(set($labels), $label)" | tr '\n' ' ')
  printf '%s %s (%s): %s\n' "$tag" "$path" "$label" "${hits:-no v16 label}" | tee -a "$out/reach.txt"
done
grep -q '^positive-control .*ciphertoken_test' "$out/reach.txt" || { echo 'positive control did not reach ciphertoken_test' >&2; exit 1; }
