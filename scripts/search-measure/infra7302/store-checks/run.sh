#!/usr/bin/env bash
set -uo pipefail
usage='usage: run.sh <head commit> <Bazel memory MiB>'
[[ $# == 2 && $1 =~ ^[0-9a-f]{40}$ && $2 =~ ^[1-9][0-9]*$ && ${GOMAXPROCS:-} =~ ^[1-9][0-9]*$ ]] || { printf '%s\n' "$usage" >&2; exit 64; }
head=$1 memory=$2 cpus=$GOMAXPROCS
tree=${RT_SECOND_ROOT:?the runner must use --second-ref HEAD_REF}
out=/work/out/store-checks
work=$(mktemp -d /work/tmp/store-checks.XXXXXX) || exit 2
source "$(dirname "${BASH_SOURCE[0]}")/common.sh" || exit 2
mkdir -p "$out/runs" "$out/mutations" "$out/queries" || exit 2
[[ ! -e $out/steps.tsv ]] || { printf 'refusing to replace existing store-checks evidence\n' >&2; exit 2; }
export tree head memory cpus work out
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM
helper=$here/../cb-totals/local-mutation.sh
[[ -f $helper ]] || { printf 'missing shared mutation recorder: %s\n' "$helper" >&2; exit 2; }
audit_step identity identity || exit 2
audit_step bazel setup_bazel || exit 2
audit_step bun bash -c 'cd "$1" && /work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts' _ "$tree" || exit 2
for package in store pgmigrate; do
  pkg=packages/envoy/internal/dispatch/store binary=store_test
  [[ $package == store ]] || { pkg=packages/envoy/internal/pgmigrate; binary=pgmigrate_test; }
  audit_step "query-$package" bz query "attr(name, '^${binary}(_shard_[0-9]+)?\$', //$pkg:all)" || exit 2
  cp "$out/steps/query-$package/raw.log" "$out/queries/$package.raw" || exit 2
  audit_step "targets-$package" python3 "$here/evidence.py" targets "$package" "$out/queries/$package.raw" "$out/queries/$package.targets" || exit 2
  audit_step "sources-$package" python3 "$here/evidence.py" sources "$tree" "$package" || exit 2
  if [[ $(wc -l <"$out/queries/$package.targets") -gt 1 ]]; then
    printf '%s\n' "//$pkg:${binary}_shards_test" >"$out/queries/$package.deal.targets"
    audit_step "deal-$package" bazel_case "$out/runs/deal-$package" "$package" '^.*$' "$out/queries/$package.deal.targets"
  fi
  pattern=$(python3 "$here/evidence.py" names "$package") || exit 2
  audit_step "positive-$package" bazel_case "$out/runs/positive-$package" "$package" "$pattern" "$out/queries/$package.targets"
done
while IFS=$'\t' read -r id package patch test; do
  run_out=$out/runs/$id
  audit_step "$id" bash "$helper" "$tree" "$head" "$here/$patch" "$out/mutations/$id" -- \
    bash "$here/run-case.sh" "$run_out" "$package" "^($test)\$" "$out/queries/$package.targets"
  [[ -f $out/mutations/$id/restore.exit && $(<"$out/mutations/$id/restore.exit") == 0 ]] || {
    printf 'restoration failed or unrecorded for %s; no later mutation runs\n' "$id" >&2
    break
  }
done < <(python3 "$here/evidence.py" controls)
audit_step final-identity identity
python3 "$here/evidence.py" summarize "$out" "$head"
