#!/usr/bin/env bash
# Run by legion-remote-test.sh --sh at a head: which of INFRA-7125's v16 labels any of many changed
# files reaches, in one bazel query, with a positive control file a label is known to hold.
# The caller prepends FILES='<file holding changed repository paths, one a line, relative to the
# checkout>' and LABELS='<labels>'.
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
# Each existing changed path, quoted, in one set(): bazel query reads a path inside a package as
# that source file's label, and --keep_going drops a path no package holds. Quoting keeps a path
# such as route_api_v1_deploys+post.go one word of the query.
files=$(while read -r path; do [ -e "$path" ] && printf '"%s" ' "$path"; done <"$FILES")
echo "existing changed paths: $(echo $files | wc -w)" | tee "$out/reach.txt"
bazel query --keep_going --noshow_progress "set($labels) intersect rdeps(set($labels), set($files))" \
  >"$out/reached.txt" 2>"$out/query.err"
rc=$?
sed 's/^/reached /' "$out/reached.txt" | tee -a "$out/reach.txt"
# --keep_going answers 3 where a path names no target; any other failure answered nothing.
[ "$rc" = 0 ] || [ "$rc" = 3 ] || { echo "the reach query failed with $rc" >&2; exit 1; }
bazel query --keep_going --noshow_progress \
  "set($labels) intersect rdeps(set($labels), //packages/envoy/internal/ciphertoken:brokertoken.go)" \
  2>>"$out/query.err" | sed 's/^/positive-control /' | tee -a "$out/reach.txt"
grep -q '^positive-control //packages/envoy/internal/ciphertoken:ciphertoken_test$' "$out/reach.txt" ||
  { echo 'positive control did not reach ciphertoken_test' >&2; exit 1; }
