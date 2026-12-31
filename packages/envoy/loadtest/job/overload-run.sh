#!/usr/bin/env bash
# overload-run.sh: overload.sh inside one builds Job (overload.md, "The Job"). The runner's --ref is the
# rig's commit, or its image's with the rig as --second-ref.
#
# Environment: OVERLOAD_BASE_COMMIT, OVERLOAD_HEAD_COMMIT (full commit ids), OVERLOAD_PARTS (overload.sh
# parts in order, default "all"; a part and its argument are joined by a colon, as in burst:head), TMPDIR,
# and what overload.sh takes. OVERLOAD_OUT holds the results that the runner keeps.
set -euo pipefail
here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd -P)
repo=$(git -C "$here" rev-parse --show-toplevel)
out=${OVERLOAD_OUT:?}
export LOADTEST_SRC=$repo LOADTEST_ROOT=${TMPDIR:?}/overload LOADTEST_PG_BINDIR=${LOADTEST_PG_BINDIR:-/usr/lib/postgresql/18/bin}
export GOFLAGS=-buildvcs=false GIT_CONFIG_NOSYSTEM=1
mkdir -p "$out" "$LOADTEST_ROOT"

keep() {
  local rc=$? ov=$LOADTEST_ROOT/overload dir
  trap - EXIT
  "$here/overload.sh" report || true
  "$here/overload.sh" stop >/dev/null 2>&1 || true
  cp "$ov"/{report.md,state.json,rows.tsv,left-out.txt,plan.json,copy.json,pods-events.jsonl,samples.jsonl} "$out/" 2>/dev/null || true
  cp "$ov"/*.log "$LOADTEST_ROOT"/logs/*.out "$out/" 2>/dev/null || true
  for dir in "$ov"/runs/*/; do
    mkdir -p "$out/runs/$(basename "$dir")"
    cp "$dir"/{verdict.json,overload-judge.md,overload-steps.json,overload-stalls.json,overload-reconnect.json,pool-waits.txt,summary.json,run.log,loadgen.log,judge.log,outage.json,outage.txt,webhooks.json,webhooks.log} "$out/runs/$(basename "$dir")/" 2>/dev/null || true
    [ "${OVERLOAD_KEEP_ATTEMPTS:-0}" != 1 ] || gzip -c "$dir/attempts.tsv" >"$out/runs/$(basename "$dir")/attempts.tsv.gz" 2>/dev/null || true
  done
  for dir in "$ov"/servers-*/; do
    tail -qn 4000 "$dir"/*.log 2>/dev/null | gzip >"$out/$(basename "$dir")-tail.log.gz" || true
  done
  { df -h "$TMPDIR" /dev/shm; cat /sys/fs/cgroup/memory.peak 2>/dev/null; } >"$out/machine-end.txt" 2>&1 || true
  exit "$rc"
}
trap keep EXIT

{
  uname -a
  grep -m1 'model name' /proc/cpuinfo
  echo "cpus $(cat /sys/fs/cgroup/cpuset.cpus.effective 2>/dev/null) of $(nproc), memory $(cat /sys/fs/cgroup/memory.max 2>/dev/null)"
  df -h "$TMPDIR" /dev/shm
} | tee "$out/machine.txt"

tree() {
  local dir=$LOADTEST_ROOT/src-$1
  git -C "$repo" cat-file -e "$2^{commit}" 2>/dev/null || git -C "$repo" fetch --quiet --depth 1 https://github.com/cybermonklabs/legion.git "$2"
  git -C "$repo" worktree add --quiet --detach "$dir" "$2" >&2
  printf '%s\n' "$dir"
}
OVERLOAD_BASE_SRC=$(tree base "${OVERLOAD_BASE_COMMIT:?}")
OVERLOAD_HEAD_SRC=$OVERLOAD_BASE_SRC
[ "${OVERLOAD_HEAD_COMMIT:?}" = "$OVERLOAD_BASE_COMMIT" ] || OVERLOAD_HEAD_SRC=$(tree head "$OVERLOAD_HEAD_COMMIT")
export OVERLOAD_BASE_SRC OVERLOAD_HEAD_SRC

failed=""
for part in ${OVERLOAD_PARTS:-all}; do
  echo "== $part from $(date -u +%FT%TZ)"
  "$here/overload.sh" ${part//:/ } || failed+=" $part"
  [ -z "$failed" ] || [ "$part" != prepare ] || break
done
[ -z "$failed" ] || { echo "== parts that failed:$failed"; exit 1; }
