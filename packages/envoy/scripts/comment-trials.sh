#!/usr/bin/env bash
set -euo pipefail

usage() {
  printf 'usage: RT_SECOND_ROOT=<base-checkout> %s\n' "$0"
  printf 'Lays the edits of a page with the real Yjs over the writes of two commits, 6,000 trials in each of three sets.\n'
  printf 'Both commits run this checkout'"'"'s TestCommentTrialWrites. The files of the trials go to OUT (/work/out).\n'
  printf 'Exit 1 when this checkout misses a limit in one of the sets.\n'
}
if [[ ${1:-} == --help || ${1:-} == -h ]]; then
  usage
  exit 0
fi
if (($# != 0)) || [[ -z ${RT_SECOND_ROOT:-} ]]; then
  usage >&2
  exit 2
fi
readonly base_root=$RT_SECOND_ROOT
head_root="$(cd "$(dirname "$0")/../../.." && pwd)"
readonly head_root
readonly pmdoc=packages/envoy/internal/dispatch/pmdoc
readonly out="${OUT:-/work/out}"
[[ -d "$base_root/$pmdoc" ]] || { printf 'not a legion checkout: %s\n' "$base_root" >&2; exit 2; }
base_commit="$(git -C "$base_root" rev-parse HEAD)"
head_commit="$(git -C "$head_root" rev-parse HEAD)"
readonly base_commit head_commit
[[ "$base_commit" != "$head_commit" ]] || { printf 'both checkouts are at %s\n' "$head_commit" >&2; exit 2; }

workers="$(nproc)"
if read -r quota period 2>/dev/null </sys/fs/cgroup/cpu.max && [[ $quota =~ ^[0-9]+$ ]]; then
  granted=$(((quota + period - 1) / period))
  ((workers <= granted)) || workers=$granted
fi
readonly workers

workdir="$(mktemp -d)"
trap 'rm -rf "$workdir"' EXIT
mkdir -p "$out"

cp "$head_root/$pmdoc/comment_trials_test.go" "$base_root/$pmdoc/comment_trials_test.go"
(cd "$base_root/packages/envoy" && go test -c -tags testhooks -o "$workdir/base.test" ./internal/dispatch/pmdoc)
(cd "$head_root/packages/envoy" && go test -c -tags testhooks -o "$workdir/head.test" ./internal/dispatch/pmdoc)
(cd "$head_root" && bun install --frozen-lockfile --ignore-scripts)

write_trials() {
  local name=$1 root=$2 commit=$3 set=$4 from=${5:-}
  rm -f "$out/$set-$name.json"
  (cd "$root/$pmdoc" &&
    COMMENT_TRIALS_OUT="$out/$set-$name.json" COMMENT_TRIALS_COMMIT="$commit" COMMENT_TRIALS_SET="$set" \
      COMMENT_TRIALS_FROM="$from" "$workdir/$name.test" -test.run '^TestCommentTrialWrites$' -test.count=1 -test.timeout=60m)
}

missed=0
for set in first edges second; do
  write_trials head "$head_root" "$head_commit" "$set"
  write_trials base "$base_root" "$base_commit" "$set" "$out/$set-head.json"
  (cd "$head_root/$pmdoc" &&
    bun run gen/comment-trials.ts --workers "$workers" "$out/$set-base.json" "$out/$set-head.json") || missed=1
done
exit "$missed"
