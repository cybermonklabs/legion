#!/usr/bin/env bash
set -euo pipefail
base=fa855bddcfaa3d2868b0f6045f0bfb3006a4cb44
stage=$(mktemp -d "${TMPDIR:?}/w19-heading-metadata.XXXXXXXX")
out=/work/heading-metadata-results
mkdir -p "$out"
tar -xf /work/in/w19 -C "$stage"
[[ $(git rev-parse HEAD) == "$base" ]]
git update-index --refresh
git diff --exit-code HEAD --
env GIT_INDEX_FILE="$stage/candidate.index" git read-tree "$base"
env GIT_INDEX_FILE="$stage/candidate.index" git apply --cached "$stage/heading-visible.patch"
tree=$(env GIT_INDEX_FILE="$stage/candidate.index" git write-tree)
[[ $tree == "$(<"$stage/heading-visible.tree")" ]]
git read-tree -m -u "$base" "$tree"
[[ $(git write-tree) == "$tree" ]]
printf 'W19_HEADING_GAZELLE_TREE %s\n' "$tree" | tee "$out/verdict"

. .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$stage/bazel"
chmod +x "$stage/bazel"
version=$(ci_tools_field bazel version)
[[ $version == "$(<.bazelversion)" ]]
[[ $("$stage/bazel" --version) == "bazel $version" ]]
printf 'W19_HEADING_BAZEL %s\n' "$version" | tee -a "$out/verdict"
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
LEGION_BASE_SHA="$base" "$stage/bazel" --output_user_root="$stage/bazel-output" test --config=ci \
  --nocache_test_results --build_event_json_file="$out/bep.json" //:gazelle_test 2>&1 | tee "$out/gazelle.log"
git diff --exit-code --stat
printf '%s\n' 'W19_HEADING_GAZELLE pass' | tee -a "$out/verdict"
