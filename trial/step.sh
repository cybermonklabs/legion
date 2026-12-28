set -euo pipefail
trap 'rm -f -- "$RUNNER_TEMP/ci-report-disk-reserve"' EXIT
if [[ -f "$GITHUB_WORKSPACE/.github/scripts/ci-build-and-test.sh" ]]; then
  source "$GITHUB_WORKSPACE/.github/scripts/ci-build-and-test.sh"
  PATH="${BAZEL:+${BAZEL%/*}:}$PATH" ci_bazel_prepare 3590
  bazel() { ci_bazel_run "$@"; }
else
  mkdir -p "$BEP_DIR"
  "$GITHUB_WORKSPACE/.github/scripts/ci-oom-kills.sh" > "$RUNNER_TEMP/oom-kills-before"
  bazel() { command "${BAZEL:-bazel}" "$@"; }
fi
# A remote cache lookup holds a job slot without reserving local execution resources.
bazel_flags=(--config=ci --remote_download_minimal
  --nobuild_runfile_links
  --skip_incompatible_explicit_targets
  "--repo_env=LEGION_BASE_SHA=$LEGION_BASE_SHA"
  "--repo_env=LEGION_BASE_KIND=$LEGION_BASE_KIND"
  "--repo_env=REGISTRY_MODE=$REGISTRY_MODE"
  "--repo_env=REGISTRY_BASE_SHA=$REGISTRY_BASE_SHA"
  "--repo_env=REGISTRY_HEAD_SHA=$REGISTRY_HEAD_SHA"
  "--build_metadata=COMMIT_SHA=$TESTED_SHA"
  --build_metadata=REPO_URL=https://github.com/cybermonklabs/legion
  "--repository_cache=$BAZEL_REPOSITORY_CACHE"
  --jobs=64)
selected="$RUNNER_TEMP/affected-targets.txt"
# A selection that the selector step did not complete for this head may miss a test, and
# "no eligible tests" from it would pass. Without a complete one, test every target.
if [[ "${LEGION_SELECTION_COMPLETE:-}" != "$TESTED_SHA" || ! -f "$selected" ]]; then
  echo '::warning::No complete selection of affected targets for this head; test every target.'
  printf '//...\n' > "$selected"
fi
patterns="--target_pattern_file=$selected"
sandbox_line=$(grep -F LEGION_TEST_SANDBOX "$HOME/.bazelrc" || true)
if [[ ! "$sandbox_line" =~ ^test\ --test_env=LEGION_TEST_SANDBOX=linux-sandbox-[0-9a-f]{12}$ ]]; then
  echo "::error::$HOME/.bazelrc needs exactly one test line with --test_env=LEGION_TEST_SANDBOX=linux-sandbox-<12 hex digits>, which setup-bazel writes."
  exit 1
fi
# Affected labels can include native Arm tests not runnable on this x86 runner.
# Unlike //..., Bazel-diff's explicit labels can include manual fixtures.
# Preserve the invocation syntax read by the deadline inventory.
# A pull request's small tests run first, so a run that ends during the rest of the build keeps
# their results, and its build stops at the first failure. A compile beside a test takes the
# processors that the test's time limit counts on, so what the small tests need is built before
# them. The other runs build first, because the merge bot reads the failed targets of a staging
# run from one of the two event files. The merge train runs this step with no event name.
phases=(build test)
keep_going=1
if [[ ${GITHUB_EVENT_NAME:-} == pull_request ]]; then
  phases=(test-build test build)
  keep_going=0
fi
result=0
for phase in "${phases[@]}"; do
  status=0
  last=()
  if [[ $phase == "${phases[-1]}" ]]; then read -ra last <<< "$LAST_FLAGS"; fi
  if [[ $phase == test-build ]]; then
    # This build has no event file, because bazel test builds a failed part again and reports it.
    ci_bazel_phase=test-build bazel build "${bazel_flags[@]}" "$patterns" --build_tests_only --test_tag_filters=-manual \
      --test_size_filters=small --config=test-env "${sandbox_line#test }" --config=ci-test-env || status=$?
    # An older ci-build-and-test.sh records this build as `build`. Its status must not stand for the last build's.
    rm -f -- "$RUNNER_TEMP/ci-build-and-test/build.exit"
  elif [[ $phase == build ]]; then
    bazel build "${bazel_flags[@]}" "$patterns" --build_tag_filters=-manual "--keep_going=$keep_going" "${last[@]}" \
      --config=test-env "${sandbox_line#test }" --config=ci-test-env \
      --build_event_json_file="$BEP_DIR/build.json" \
      --execution_log_compact_file="$BEP_DIR/build-exec.binpb.zst" || status=$?
  else
    # Tests that start together share this runner's four processors, so fewer jobs than a build.
    bazel test "${bazel_flags[@]}" "$patterns" --jobs=8 --build_tests_only "${last[@]}" \
      --test_tag_filters=-manual --test_size_filters=small --test_timeout=60,300,900,4200 \
      --build_event_json_file="$BEP_DIR/bep.json" \
      --execution_log_compact_file="$BEP_DIR/test-exec.binpb.zst" || status=$?
    # Bazel exits 4 if none of the affected targets is an eligible test, which passes only for
    # the complete selection above.
    if [[ $status == 4 ]]; then status=0; fi
    # Saved now, because a build that fills the disk leaves a later step no room to write it.
    recorder="$GITHUB_WORKSPACE/.github/scripts/ci-build-and-test.sh"
    if [[ ${phases[-1]} == build && -f "$recorder" ]]; then
      bash "$recorder" record github-actions "$GITHUB_REPOSITORY/$GITHUB_RUN_ID/$GITHUB_RUN_ATTEMPT/$GITHUB_JOB" ||
        echo '::warning::The record of the tests could not be saved before the build.'
    fi
  fi
  phase_end "$phase"
  if [[ $result == 0 ]]; then result=$status; fi
  # The tests need what the build made. The build does not need the tests.
  if [[ $phase == build && $status != 0 ]]; then break; fi
  # No command starts after an interruption or the deadline. ci-build-and-test.sh reads the same codes.
  case $status in 8 | 12[4-9] | 1[3-9]? | 2??) break ;; esac
done
exit "$result"
