#!/usr/bin/env bash
# The keys that this commit's parent, the merge that #15225's ci tests, gives the steps behind some of its small tests.
main() {
  set -uo pipefail
  cd "$(git rev-parse --show-toplevel)" || exit 1
  local work head base c; work=$(mktemp -d "${RUNNER_TEMP:-/work}/treekeys.XXXXXX"); mkdir -p /work/keys-out
  git checkout -q --detach HEAD^; rm -rf proof; head=$(git rev-parse HEAD) base=$(git rev-parse HEAD^1); echo "FACT commit=$head base=$base clean=$([[ -z $(git status --porcelain) ]] && echo yes || echo no)"
  curl -sSfL --retry 5 -o "$work/bazel" https://github.com/bazelbuild/bazelisk/releases/download/v1.31.0/bazelisk-linux-amd64 && echo "37c6c243a5a0d2cb6a16a74012c108c47ae9eb5c0455251881e66e7f393a4ce1  $work/bazel" | sha256sum -c --quiet && chmod +x "$work/bazel" || { echo "RESULT no bazelisk"; exit 1; }
  export PATH=$work:$PATH BAZELISK_HOME=$work/bazelisk
  bazel --output_user_root="$work/root" build --config=ci --disk_cache="$work/disk" --repository_cache="$work/downloads" --nobuild_runfile_links \
    --repo_env=LEGION_BASE_SHA=$base --repo_env=LEGION_BASE_KIND=pull-request --repo_env=REGISTRY_MODE=head --repo_env=REGISTRY_BASE_SHA=$base --repo_env=REGISTRY_HEAD_SHA=$head \
    --build_tests_only --test_tag_filters=-manual --test_size_filters=small --config=test-env --config=ci-test-env --keep_going \
    --execution_log_compact_file=/work/keys-out/tree.binpb.zst //packages/envoy/internal/bus:all //packages/envoy/internal/dispatch/outbox:all >"$work/log" 2>&1
  c=$?; echo "RESULT exit=$c $(grep -E 'INFO: [0-9]+ process' "$work/log")"; grep -E '^ERROR' "$work/log" | cut -c1-300 | head -5
}
main "$@"
exit
