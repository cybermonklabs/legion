#!/usr/bin/env bash
set -euo pipefail
source "$1/common.sh" "$1"
python3 bazel/stage-change-base.py "$base" "$stage/base"
apply_candidate
/work/bin/rt-npm-cache bun install --frozen-lockfile
rc=0
(cd packages/dispatch && bun run lint) 2>&1 | tee "$out/ordinary-lint.log" || rc=1
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$stage/bazel"
chmod +x "$stage/bazel"
env CI=true LANG=C.UTF-8 LC_ALL=C.UTF-8 LEGION_BASE_SHA="$base" LEGION_BASE_SNAPSHOTS="$stage/base" \
  "$stage/bazel" --output_user_root="$stage/bazel-root" test --config=ci --jobs=5 --local_resources=cpu=5 \
  --nocache_test_results --test_output=all //scripts:check_biome_design 2>&1 | tee "$out/design-lint.log" || rc=1
check_candidate_unchanged
exit "$rc"
