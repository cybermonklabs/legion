#!/usr/bin/env bash
# Builds what an edit affects, as ci does: first without the edit, which leaves every result of that
# tree in this job's own bazel-remote (it has no uploader to the bucket), then with it, timed.
set -uo pipefail
out=$RUNNER_TEMP/trial
mkdir -p "$out"
grep -q -- '--num_uploaders=0' "$GITHUB_WORKSPACE/.github/actions/setup-bazel/remote-cache.sh" || exit 1
scratch=$(mktemp -d "$RUNNER_TEMP/bazel-diff.XXXXXXXX")
selected=$RUNNER_TEMP/affected-targets.txt
git worktree add --quiet --detach "$scratch/base" "$LEGION_BASE_SHA" || exit 1
bazel_bin=$(command -v bazel)
bazel-diff generate-hashes --workspacePath "$scratch/base" --bazelPath "$bazel_bin" --bazelStartupOptions=--batch \
  --bazelStartupOptions="--output_base=$scratch/base-output" --bazelCommandOptions=--config=ci --partialGraph "$scratch/base.json" >"$out/bazel-diff.log" 2>&1 || { tail -30 "$out/bazel-diff.log"; exit 1; }
bazel-diff generate-hashes --workspacePath "$PWD" --bazelPath "$bazel_bin" --bazelCommandOptions=--config=ci --partialGraph \
  --baseHashes "$scratch/base.json" --partialGraphRebuildPattern go.mod,go.sum,go.work.sum "$scratch/head.json" >>"$out/bazel-diff.log" 2>&1 || { tail -30 "$out/bazel-diff.log"; exit 1; }
bazel-diff get-impacted-targets --startingHashes "$scratch/base.json" --finalHashes "$scratch/head.json" --targetType Rule --output "$selected" >>"$out/bazel-diff.log" 2>&1 || exit 1
# The whole selection of this edit fills the disk, so both arms build the same three packages of it.
grep -E '^//packages/envoy/(cmd/dispatch|cmd/listener|scripts):' "$selected" >"$selected.kept" && mv "$selected.kept" "$selected"
cp "$selected" "$out/"
echo "RESULT $EDIT $ARM: $(wc -l <"$selected") affected targets"
chmod -R u+w "$scratch/base-output"; rm -rf "$scratch/base-output"
flags=(--config=ci --remote_download_minimal --nobuild_runfile_links --skip_incompatible_explicit_targets
  "--repo_env=LEGION_BASE_SHA=$LEGION_BASE_SHA" --repo_env=LEGION_BASE_KIND=pull-request --repo_env=REGISTRY_MODE=head
  "--repo_env=REGISTRY_BASE_SHA=$LEGION_BASE_SHA" "--repo_env=REGISTRY_HEAD_SHA=$TESTED_SHA" --jobs=64
  "--target_pattern_file=$selected" --build_tag_filters=-manual)
build() { # name, seconds, more options
  local name=$1 seconds=$2 start=$SECONDS status=0
  shift 2
  timeout --signal=INT --kill-after=120s "$seconds" bazel build "${flags[@]}" --execution_log_compact_file="$out/$name-exec.binpb.zst" "$@" >"$out/$name.log" 2>&1 || status=$?
  echo "RESULT $EDIT $ARM $name: exit $status after $((SECONDS - start)) s"
  grep -E 'processes:|Elapsed|^ERROR' "$out/$name.log" | cut -c1-300 | tail -8
}
git checkout -q --detach "$LEGION_BASE_SHA"
build without-edit 5400
rm -f "$out/without-edit-exec.binpb.zst"
bazel clean --expunge >/dev/null 2>&1
git checkout -q --detach "$TESTED_SHA"
df -h /; free -m
sync; echo 3 | sudo tee /proc/sys/vm/drop_caches >/dev/null
python3 "$GITHUB_WORKSPACE/proof/sample.py" "$out/stop" "$out/memory.json" 0.5 & sampler=$!
build with-edit 3590 "--profile=$out/profile.gz" --noslim_profile --experimental_profile_include_target_label --experimental_profile_include_primary_output \
  --experimental_profile_additional_tasks=action_lock --experimental_collect_resource_estimation --experimental_collect_pressure_stall_indicators
: >"$out/stop"; wait "$sampler"
echo "RESULT uploads to the bucket: $(grep -c 'S3 UPLOAD' "$RUNNER_TEMP/bazel-remote.log")"
df -h /
python3 "$GITHUB_WORKSPACE/proof/report.py" "$out/with-edit-exec.binpb.zst" "$out/profile.gz" "$out/memory.json" | tee "$out/report.txt"
exit 0
