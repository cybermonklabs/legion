#!/usr/bin/env bash
set -uo pipefail
usage='usage: launch.sh <behavior|index-two-build> [--dry-run]'
[[ $# -ge 1 && $# -le 2 && $1 =~ ^(behavior|index-two-build)$ && ( $# == 1 || $2 == --dry-run ) ]] || { printf '%s\n' "$usage" >&2; exit 64; }
mode=$1
dry=()
[[ ${2:-} != --dry-run ]] || dry=(--dry-run)
here=$(realpath "$(dirname "${BASH_SOURCE[0]}")") || exit 2
repo=$(realpath "$here/../../../..") || exit 2
runner=${LEGION_REMOTE_TEST:?Set the deployment runner path}
: "${RUNNER_SHA256:?Set the explicitly reviewed deployment runner digest}"
: "${MEASURE_REF:?Set the pushed measurement commit}" "${HEAD_REF:?Set the exact search head}"
: "${TEST_CPUS:?Set the measured test-container CPU limit}" "${TEST_CPU_REQUEST:?Set the measured CPU request}"
: "${TEST_MEMORY:?Set the measured test-container memory limit}" "${TEST_MEMORY_REQUEST:?Set the measured memory request}"
: "${WORK_DISK:?Set the measured work disk size}" "${DEADLINE:?Set the approved Job deadline}" "${EXPECT_SECS:?Set the forecast seconds}"
: "${POSTGRES_CPUS:?Set the measured PostgreSQL CPU limit}" "${POSTGRES_MEMORY:?Set the measured PostgreSQL memory limit}" "${POSTGRES_DISK:?Set the measured PostgreSQL data disk size}"
[[ $RUNNER_SHA256 =~ ^[0-9a-f]{64}$ && $MEASURE_REF =~ ^[0-9a-f]{40}$ && $HEAD_REF =~ ^[0-9a-f]{40}$ ]] || exit 64
for value in "$TEST_CPUS" "$TEST_CPU_REQUEST" "$POSTGRES_CPUS" "$DEADLINE" "$EXPECT_SECS"; do
  [[ $value =~ ^[1-9][0-9]*$ ]] || { printf 'invalid positive integer: %s\n' "$value" >&2; exit 64; }
done
for value in "$TEST_MEMORY" "$TEST_MEMORY_REQUEST" "$WORK_DISK" "$POSTGRES_MEMORY" "$POSTGRES_DISK"; do
  [[ $value =~ ^[1-9][0-9]*(Mi|Gi)$ ]] || { printf 'invalid memory or disk quantity: %s\n' "$value" >&2; exit 64; }
done
[[ $(sha256sum "$runner" | cut -d' ' -f1) == "$RUNNER_SHA256" ]] || { printf 'deployment runner differs from the reviewed digest\n' >&2; exit 2; }
for path in "$here"/* "$here/../cb-totals/local-mutation.sh"; do
  path=$(realpath "$path") || exit 2
  relative=${path#"$repo/"}
  committed=$(git -C "$repo" rev-parse --verify "$MEASURE_REF:$relative") || exit 2
  [[ $committed == "$(git -C "$repo" hash-object "$path")" ]] || { printf 'measurement source differs at %s\n' "$relative" >&2; exit 2; }
done
script=scripts/search-measure/infra7302/store-checks/run.sh
out=/work/out/store-checks
arguments=("$HEAD_REF" "${BAZEL_MEMORY_MIB:-}")
if [[ $mode == behavior ]]; then
  [[ ${BAZEL_MEMORY_MIB:-} =~ ^[1-9][0-9]*$ ]] || { printf 'set BAZEL_MEMORY_MIB from the approved test-container envelope\n' >&2; exit 64; }
else
  : "${MAIN_REF:?Set the main commit used to resolve this pull request merge base}" "${BASE_REF:?Set that exact merge base}"
  [[ $MAIN_REF =~ ^[0-9a-f]{40}$ && $BASE_REF =~ ^[0-9a-f]{40}$ ]] || exit 64
  found=$(git -C "$repo" merge-base "$HEAD_REF" "$MAIN_REF") || exit 2
  [[ $found == "$BASE_REF" ]] || { printf 'BASE_REF is not the selected head/main merge base\n' >&2; exit 2; }
  path=scripts/search-measure/infra7302/two-build/testdata/infra7302_twobuild_measure_test.go
  [[ $(git -C "$repo" rev-parse "$MEASURE_REF:$path") == "$(git -C "$repo" hash-object "$repo/$path")" ]] || exit 2
  script=scripts/search-measure/infra7302/store-checks/index-two-build.sh
  out=/work/out/store-checks-index-two-build
  arguments=("$HEAD_REF" "$BASE_REF" "$MAIN_REF")
fi
printf 'measurement %s; selected head %s; runner sha256 %s; mode %s\n' "$MEASURE_REF" "$HEAD_REF" "$RUNNER_SHA256" "$mode"
exec bash "$runner" "${dry[@]}" --ref "$MEASURE_REF" --second-ref "$HEAD_REF" \
  --class build-nosandbox --one-shot \
  --owner engineering --project infra \
  --cpus "$TEST_CPUS" --cpu-request "$TEST_CPU_REQUEST" --mem "$TEST_MEMORY" --mem-request "$TEST_MEMORY_REQUEST" --work-disk "$WORK_DISK" \
  --postgres-cpus "$POSTGRES_CPUS" --postgres-mem "$POSTGRES_MEMORY" --postgres-data-disk "$POSTGRES_DISK" \
  --deadline "$DEADLINE" --expect-secs "$EXPECT_SECS" --artifacts "$out" \
  --title "store checks $mode at ${HEAD_REF:0:12}" \
  --out "${TMPDIR:-/tmp}/store-checks-$mode-${HEAD_REF:0:12}${dry:+-dry-run}.log" \
  --script "$script" "${arguments[@]}"
