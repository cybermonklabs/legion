#!/usr/bin/env bash
set -uo pipefail
mode=${MEASURE_MODE-complete}
case "$mode" in
  complete|counts-only) ;;
  *) printf 'malformed measurement mode: %s (expected complete or counts-only)\n' "$mode" >&2; exit 64 ;;
esac
dry=()
case "${1:-}" in
  --dry-run) dry=(--dry-run) ;;
  "") ;;
  *) printf 'usage: %s [--dry-run]\n' "$0" >&2; exit 64 ;;
esac
package=$(realpath "$(dirname "${BASH_SOURCE[0]}")") || exit 2
repo=${LEGION_REPO:-/legion/repos/github.com/cybermonklabs/legion}
runner=${LEGION_REMOTE_TEST:?the deployment names its runner}
measure_tree=eb7fdeac8157439aba0825586d178b18c4ef5c58
: "${MEASURE_REF:?Set the pushed measurement commit: the tree of eb7fdeac plus scripts/search-measure/infra7302/}"
: "${HEAD_SHA:?Set the pushed search head}"
: "${RUNNER_SHA256:?Set the reviewed deployment runner SHA256}"
[[ $RUNNER_SHA256 =~ ^[0-9a-f]{64}$ ]] || { printf 'malformed runner digest\n' >&2; exit 64; }
[[ $MEASURE_REF =~ ^[0-9a-f]{40}$ && $HEAD_SHA =~ ^[0-9a-f]{40}$ && ${BASE_SHA:-} =~ ^([0-9a-f]{40})?$ ]] ||
  { printf 'malformed pins\n' >&2; exit 64; }

[[ $HEAD_SHA == c868f4e02a7504849347211669b8cc5434f95c91 && ${BASE_SHA:-fa18db0911a5b7fe10cacd4da171d102683ea60b} == fa18db0911a5b7fe10cacd4da171d102683ea60b ]] ||
  { printf 'head/base differ from the reviewed binding\n' >&2; exit 2; }
main=$(git -C "$repo" ls-remote origin refs/heads/main | cut -f1) && [[ $main =~ ^[0-9a-f]{40}$ ]] || { printf 'cannot read origin main\n' >&2; exit 2; }
git -C "$repo" fetch -q --no-tags origin "$main" "$HEAD_SHA" "$MEASURE_REF" || { printf 'cannot fetch main, the head and the measurement commit\n' >&2; exit 2; }
base=$(git -C "$repo" merge-base "$HEAD_SHA" "$main") || { printf 'no merge base of %s and main %s\n' "$HEAD_SHA" "$main" >&2; exit 2; }
[[ $base == fa18db0911a5b7fe10cacd4da171d102683ea60b ]] || { printf 'merge base %s of head and main %s differs from required base fa18db0911a5b7fe10cacd4da171d102683ea60b\n' "$base" "$main" >&2; exit 2; }
[[ $(git -C "$repo" rev-parse "$HEAD_SHA^{tree}") == 957bce817b417962e3c5df6bae7a6f6d2e226d19 ]] ||
  { printf 'candidate tree differs from the reviewed binding\n' >&2; exit 2; }

extra=$(git -C "$repo" diff --name-only "$measure_tree" "$MEASURE_REF" | grep -v '^scripts/search-measure/')
[[ -z $extra ]] || { printf 'the measurement commit changes files outside scripts/search-measure/:\n%s\n' "$extra" >&2; exit 2; }
paths=(two-build/launch.sh two-build/measure.sh two-build/placements.tsv two-build/release-before-k.sh two-build/release-before-verdict.py
  two-build/testdata/infra7302_twobuild_measure_test.go cb-hidden-rows/testdata/infra7302_release_before_measure_test.go
  cb-hidden-rows/k-counts-in-head-code.patch operator/testdata/operator_lines_measurement_test.go two-build/operator-verdict.py
  controls/controls.py controls/batch-locks-late.patch controls/recount-locks-late.patch controls/update-ignores-project.patch)
if [[ $mode == complete ]]; then
  paths+=(cb-index-swap/testdata/infra7302_index_swap_measure_test.go cb-keyword-upkeep/testdata/infra7302_keyword_triggers_measure_test.go
    cb-keyword-upkeep/testdata/infra7302_keyword_readers_measure_test.go cb-keyword-upkeep/code-facts/main.go)
fi
for path in "${paths[@]}"; do
  committed=$(git -C "$repo" rev-parse --verify --quiet "$MEASURE_REF:scripts/search-measure/infra7302/$path") ||
    { printf 'the measurement commit holds no scripts/search-measure/infra7302/%s\n' "$path" >&2; exit 2; }
  [[ $committed == "$(git hash-object "$package/../$path")" ]] ||
    { printf 'scripts/search-measure/infra7302/%s at the measurement commit differs from %s\n' "$path" "$package/../$path" >&2; exit 2; }
done
[[ $(sha256sum "$runner" | cut -d' ' -f1) == "$RUNNER_SHA256" ]] ||
  { printf 'the deployment runner changed; review it first\n' >&2; exit 2; }
printf 'mode %s, head %s, merge base %s (main %s), measurement commit %s, runner %s sha256 %s\n' \
  "$mode" "$HEAD_SHA" "$base" "$main" "$MEASURE_REF" "$runner" "$(sha256sum <"$runner" | cut -d' ' -f1)" >&2

suffix=
[[ $mode != counts-only ]] || suffix=-counts-only
command="MEASURE_MODE=$mode HEAD_SHA=$HEAD_SHA BASE_SHA=$base bash scripts/search-measure/infra7302/two-build/measure.sh"
exec bash "$runner" "${dry[@]}" \
  --ref "$MEASURE_REF" --second-ref "$HEAD_SHA" \
  --class build-nosandbox --one-shot \
  --owner engineering --project infra \
  --cpus 4 --cpu-request 3 --mem 16Gi --mem-request 12Gi --work-disk 64Gi \
  --postgres-cpus 1 --postgres-mem 6Gi --postgres-data-disk 8Gi \
  --deadline 7200 --expect-secs 3300 \
  --artifacts /work/out \
  --title "INFRA-7302 two-build${suffix} measurements at ${HEAD_SHA:0:12}" \
  --out "$package/remote-two-build${suffix}-${HEAD_SHA:0:12}${dry:+-dry-run}.log" \
  --sh "$command"
