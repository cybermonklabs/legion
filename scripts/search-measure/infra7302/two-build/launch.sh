#!/usr/bin/env bash
# Submits the two-build measurement Job of cb-index-swap (2), cb-hidden-rows' release before and
# cb-keyword-upkeep's readings. With --dry-run it renders the Job and submits nothing.
#
#   MEASURE_REF=<commit of legion/INFRA-7302-measure> HEAD_SHA=<search head> [BASE_SHA=<merge base>] launch.sh [--dry-run]
#
# MEASURE_REF is eb7fdeac's tree plus the harness under scripts/search-measure/: the runner reads
# that tree's .github/ci-images.yaml for its PostgreSQL sidecar, which a head after main's #11787
# no longer holds. The head runs from --second-ref. BASE_SHA, the merge base of the head and
# origin's main, is read from the local clone and must match where it is given.
set -uo pipefail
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
[[ $MEASURE_REF =~ ^[0-9a-f]{40}$ && $HEAD_SHA =~ ^[0-9a-f]{40}$ && ${BASE_SHA:-} =~ ^([0-9a-f]{40})?$ ]] ||
  { printf 'malformed pins\n' >&2; exit 64; }

main=$(git -C "$repo" ls-remote origin refs/heads/main | cut -f1) && [[ $main =~ ^[0-9a-f]{40}$ ]] || { printf 'cannot read origin main\n' >&2; exit 2; }
git -C "$repo" fetch -q --no-tags origin "$main" "$HEAD_SHA" "$MEASURE_REF" || { printf 'cannot fetch main, the head and the measurement commit\n' >&2; exit 2; }
base=$(git -C "$repo" merge-base "$HEAD_SHA" "$main") || { printf 'no merge base of %s and main %s\n' "$HEAD_SHA" "$main" >&2; exit 2; }
[[ -z ${BASE_SHA:-} || $BASE_SHA == "$base" ]] || { printf 'BASE_SHA %s is not the merge base %s of the head and main %s\n' "$BASE_SHA" "$base" "$main" >&2; exit 2; }

extra=$(git -C "$repo" diff --name-only "$measure_tree" "$MEASURE_REF" | grep -v '^scripts/search-measure/')
[[ -z $extra ]] || { printf 'the measurement commit changes files outside scripts/search-measure/:\n%s\n' "$extra" >&2; exit 2; }
if [[ $MEASURE_REF == "$measure_tree" && ${#dry[@]} -gt 0 ]]; then
  printf 'a dry run on %s alone, which holds no harness: a Job of it would stop at its first step\n' "$measure_tree" >&2
else
  for path in two-build/measure.sh two-build/infra7302_twobuild_measure_test.go cb-index-swap/infra7302_index_swap_measure_test.go \
    cb-hidden-rows/infra7302_release_before_measure_test.go cb-keyword-upkeep/infra7302_keyword_triggers_measure_test.go \
    cb-keyword-upkeep/infra7302_keyword_readers_measure_test.go cb-keyword-upkeep/code-facts/main.go; do
    committed=$(git -C "$repo" rev-parse --verify --quiet "$MEASURE_REF:scripts/search-measure/infra7302/$path") ||
      { printf 'the measurement commit holds no scripts/search-measure/infra7302/%s\n' "$path" >&2; exit 2; }
    [[ $committed == "$(git hash-object "$package/../$path")" ]] ||
      { printf 'scripts/search-measure/infra7302/%s at the measurement commit differs from %s\n' "$path" "$package/../$path" >&2; exit 2; }
  done
fi
[[ $(sha256sum "$runner" | cut -d' ' -f1) == "${RUNNER_SHA256:-ac4b01491d55d113aeab6ce1462a3ef03e08ba7050f9df89c87a11cf99b780ee}" ]] ||
  { printf 'the deployment runner changed; review it first\n' >&2; exit 2; }
printf 'head %s, merge base %s (main %s), measurement commit %s, runner %s sha256 %s\n' \
  "$HEAD_SHA" "$base" "$main" "$MEASURE_REF" "$runner" "$(sha256sum <"$runner" | cut -d' ' -f1)" >&2

command="HEAD_SHA=$HEAD_SHA BASE_SHA=$base bash scripts/search-measure/infra7302/two-build/measure.sh"
exec bash "$runner" "${dry[@]}" \
  --ref "$MEASURE_REF" --second-ref "$HEAD_SHA" \
  --class build-nosandbox --one-shot \
  --cpus 4 --cpu-request 3 --mem 16Gi --mem-request 12Gi --work-disk 64Gi \
  --postgres-cpus 1 --postgres-mem 3Gi --postgres-data-disk 8Gi \
  --deadline 7200 --expect-secs 2700 \
  --artifacts /work/out \
  --title "INFRA-7302 two-build measurements at ${HEAD_SHA:0:12}" \
  --out "$package/remote-two-build-${HEAD_SHA:0:12}${dry:+-dry-run}.log" \
  --sh "$command"
