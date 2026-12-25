#!/usr/bin/env bash
# Scratch, never merged: bazel-diff between base B and each head H as ci.yaml's selection step runs
# it (partial graph, no dependency-edge file), keeping each head's hash file, log and impacted list.
set -uo pipefail
B=$1
shift
out=/work/x
mkdir -p "$out"
root=$PWD
w=${RUNNER_TEMP:?}
# shellcheck source=.github/scripts/ci-tools.sh
. .github/scripts/ci-tools.sh
bin=$w/sel-bin
mkdir -p "$bin"
ci_tools_fetch bazelisk "$bin/bazel" || exit 3
chmod +x "$bin/bazel"
digest=$(ci_tools_digest bazel)
version=$(ci_tools_field bazel version)
home=$w/sel-bazelisk
mkdir -p "$home/downloads/sha256/$digest/bin" "$home/downloads/metadata/bazelbuild"
ci_tools_fetch bazel "$home/downloads/sha256/$digest/bin/bazel" || exit 3
chmod +x "$home/downloads/sha256/$digest/bin/bazel"
printf '%s' "$digest" > "$home/downloads/metadata/bazelbuild/bazel-$version-linux-x86_64"
ci_tools_fetch bazel-diff "$bin/bazel-diff" || exit 3
chmod +x "$bin/bazel-diff"
export BAZELISK_HOME=$home BAZELISK_VERIFY_SHA256=$digest PATH=$bin:$PATH
TESTED_SHA=$1 bash .github/actions/setup-bazel/home-rc.sh || exit 3
bazel_bin=$(command -v bazel)
git -C "$root" worktree add --quiet --detach "$w/base" "$B" || exit 3
bazel-diff generate-hashes --workspacePath "$w/base" --bazelPath "$bazel_bin" \
  --bazelStartupOptions=--batch --bazelStartupOptions="--output_base=$w/base-output" \
  --bazelCommandOptions=--config=ci --partialGraph "$out/base.json" > "$out/base.log" 2>&1
echo "base exit $? at $(date -u +%T)"
for H in "$@"; do
  short=${H:0:12}
  git -C "$root" worktree add --quiet --detach "$w/head-$short" "$H" || exit 3
  bazel-diff generate-hashes --workspacePath "$w/head-$short" --bazelPath "$bazel_bin" \
    --bazelStartupOptions="--output_base=$w/head-output" \
    --bazelCommandOptions=--config=ci --partialGraph --baseHashes "$out/base.json" \
    --partialGraphRebuildPattern go.mod,go.sum,go.work.sum "$out/head-$short.json" > "$out/head-$short.log" 2>&1
  echo "head $short exit $?"
  bazel-diff get-impacted-targets --startingHashes "$out/base.json" --finalHashes "$out/head-$short.json" \
    --targetType Rule --output "$out/impacted-$short.txt" > "$out/impacted-$short.log" 2>&1
  echo "head $short: $(wc -l < "$out/impacted-$short.txt") impacted rules; //bazel/nats:server $(grep -cxF //bazel/nats:server "$out/impacted-$short.txt")"
  grep -i 'partial graph' "$out/head-$short.log" | cut -c1-400
  (cd "$w/head-$short" && bazel --output_base="$w/head-output" shutdown) > /dev/null 2>&1
done
