#!/usr/bin/env bash
set -euo pipefail
base=334f73b0b9efbf783ff11f7d0b5726c4be944326
out=/work/out/pmdoc29
mkdir -p "$out/bin"
printf 'source=%s comparison_base=%s\n' "$(git rev-parse HEAD)" "$base"
git cat-file -e "$base^{commit}" || git fetch --no-tags origin "$base"
. .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$out/bin/bazel"
chmod +x "$out/bin/bazel"
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
export LEGION_BASE_SHA=$base
unset CI_COMPARISON_KIND
export LEGION_BASE_SNAPSHOTS="$out/snapshots"
python3 bazel/stage-change-base.py --fetch-missing-blobs "$base" "$LEGION_BASE_SNAPSHOTS"
status=0
"$out/bin/bazel" --output_user_root=/work/pmdoc29-bazel --host_jvm_args=-Xmx1536m test --config=ci --jobs=2 --local_test_jobs=1 --local_resources=cpu=2 --local_resources=memory=8192 --nocache_test_results --build_metadata="COMMIT_SHA=$(git rev-parse HEAD)" --build_event_json_file="$out/bep.json" --nobuild_event_json_file_path_conversion //packages/envoy/internal/dispatch/pmdoc/gen:differential || status=$?
if ((status == 0)); then
  "$out/bin/bazel" --output_user_root=/work/pmdoc29-bazel aquery --output=text 'mnemonic("PmdocDifferential(Base|Head)", deps(//packages/envoy/internal/dispatch/pmdoc/gen:differential))' > "$out/closure-actions.txt"
fi
logs=$("$out/bin/bazel" --output_user_root=/work/pmdoc29-bazel info bazel-testlogs)
if [[ -d "$logs/packages/envoy/internal/dispatch/pmdoc/gen/differential" ]]; then
  cp -R "$logs/packages/envoy/internal/dispatch/pmdoc/gen/differential" "$out/testlogs"
fi
"$out/bin/bazel" --output_user_root=/work/pmdoc29-bazel shutdown
printf 'differential_status=%s base=%s\n' "$status" "$base" | tee "$out/status.txt"
exit "$status"
