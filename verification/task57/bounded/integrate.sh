#!/usr/bin/env bash
set -euo pipefail

integrate_source() {
  test "$(git rev-parse HEAD)" = 5cedd85fc028e6b9c8171f6eb8d744b2fef1b5a6
  git bundle verify "$RT_INPUTS/candidate-bundle"
  git -c protocol.file.allow=always fetch "$RT_INPUTS/candidate-bundle" '+refs/reminder-proof/5cedd85fc028e6b9c8171f6eb8d744b2fef1b5a6-startup:refs/reminder-proof/candidate'
  git -c advice.detachedHead=false checkout --detach 02124c98b76c53ffd72631b5a4e312a68494e17f
  test "$(git rev-parse 'HEAD^{tree}')" = e118fa636d92dfefc23882a471cda21455062752
  test -z "$(git status --porcelain --untracked-files=no)"
  export LEGION_BASE_SHA=5cedd85fc028e6b9c8171f6eb8d744b2fef1b5a6
  export LEGION_BASE_KIND=pull-request REGISTRY_MODE=head
  export REGISTRY_BASE_SHA="$LEGION_BASE_SHA" REGISTRY_HEAD_SHA=02124c98b76c53ffd72631b5a4e312a68494e17f
  export TESTED_SHA=02124c98b76c53ffd72631b5a4e312a68494e17f
  printf 'Task 57 exact candidate %s tree %s base %s\n' "$TESTED_SHA" "$(git rev-parse 'HEAD^{tree}')" "$LEGION_BASE_SHA"
}

run_timed_group() {
  local original=("$@") status=0 build_status=0 started finished
  local BEP_DIR=/work/out/ordinary
  sha256sum .github/scripts/ci-build-and-test.sh
  source .github/scripts/ci-build-and-test.sh
  PATH="${BAZEL:+${BAZEL%/*}:}$PATH" ci_bazel_prepare 3590
  started=$(date -u +%FT%TZ)
  printf 'TASK57_SHARED_DEADLINE_START %s limit_seconds=3590\n' "$started"
  local flags=(--config=ci --nocache_test_results --remote_download_minimal --nobuild_event_json_file_path_conversion
    --nobuild_runfile_links --skip_incompatible_explicit_targets --jobs=64
    "--repo_env=LEGION_BASE_SHA=$LEGION_BASE_SHA" "--repo_env=LEGION_BASE_KIND=$LEGION_BASE_KIND"
    "--repo_env=REGISTRY_MODE=$REGISTRY_MODE" "--repo_env=REGISTRY_BASE_SHA=$REGISTRY_BASE_SHA"
    "--repo_env=REGISTRY_HEAD_SHA=$REGISTRY_HEAD_SHA" "--build_metadata=COMMIT_SHA=$TESTED_SHA"
    --build_metadata=REPO_URL=https://github.com/cybermonklabs/legion)
  ci_bazel_run build "${flags[@]}" "${original[@]}" --build_tag_filters=-manual \
    --build_event_json_file=/work/out/ordinary/build.json \
    --execution_log_compact_file=/work/out/ordinary/build-exec.binpb.zst || build_status=$?
  if ((build_status == 0)); then
    local test_flags=("${flags[@]}" --discard_analysis_cache --local_test_jobs=1 --build_tests_only --test_tag_filters=-manual
      --test_size_filters=small --test_timeout=60,300,900,4200
      --build_event_json_file=/work/out/ordinary/bep.json
      --execution_log_compact_file=/work/out/ordinary/test-exec.binpb.zst)
    printf 'TASK57_TEST_FLAG %s\n' "${test_flags[@]}"
    ci_bazel_run test "${test_flags[@]}" "${original[@]}" || status=$?
  else
    status=$build_status
  fi
  finished=$(date -u +%FT%TZ)
  printf 'TASK57_SHARED_DEADLINE_END %s start=%s build_exit=%s test_exit=%s remaining=%s\n' \
    "$finished" "$started" "$build_status" "$status" "$((ci_bazel_deadline - SECONDS))"
  printf '%s\n' "$status" > /work/rt-bazel/test.rc
  record task57-private "$PROOF_JOB_NAME"
  bazel shutdown
  return "$status"
}
