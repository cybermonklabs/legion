#!/usr/bin/env bash
# overload-run.sh: overload.sh inside one builds Job (overload.md, "The Job"). The runner's --ref is the
# rig's commit, or its image's with the rig as --second-ref.
#
# Environment: OVERLOAD_BASE_COMMIT, OVERLOAD_HEAD_COMMIT (full commit ids), OVERLOAD_PARTS (overload.sh
# parts in order, default "all"; a part and its argument are joined by a colon, as in burst:head), TMPDIR,
# and what overload.sh takes. OVERLOAD_OUT holds the results that the runner keeps.
# For a trial of the scripts: with OVERLOAD_FIX_REF, a branch, a part that fails waits up to
# OVERLOAD_FIX_MINUTES (60) for a newer commit of it, takes the rig from there and runs again.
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
  cp "$ov"/{report.md,state.json,rows.tsv,left-out.txt,plan.json,search-plan.json,copy.json,pods-events.jsonl,samples.jsonl} "$out/" 2>/dev/null || true
  cat "$LOADTEST_ROOT"/pg/log/* 2>/dev/null | gzip >"$out/postgres-log.gz" || true
  cp "$ov"/*.log "$LOADTEST_ROOT"/logs/*.out "$out/" 2>/dev/null || true
  gzip -c "$ov/pools.jsonl" >"$out/pools.jsonl.gz" 2>/dev/null || true
  for dir in "$ov"/runs/*/; do
    mkdir -p "$out/runs/$(basename "$dir")"
    cp "$dir"/{verdict.json,overload-judge.md,overload-steps.json,overload-stalls.json,overload-reconnect.json,worker-work.txt,summary.json,run.log,loadgen.log,judge.log,outage.json,outage.txt,effects*.json,webhooks.json,webhooks.log} "$out/runs/$(basename "$dir")/" 2>/dev/null || true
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

upstream=https://github.com/cybermonklabs/legion.git
fixed() {
  local from to
  [ -n "${OVERLOAD_FIX_REF:-}" ] || return 1
  from=$(git -C "$repo" rev-parse HEAD)
  [ "$(git ls-remote "$upstream" "refs/heads/$OVERLOAD_FIX_REF" | cut -f1)" != "$from" ] || echo "== $1 failed at $from; it waits for the next commit of $OVERLOAD_FIX_REF"
  for _ in $(seq 1 $((${OVERLOAD_FIX_MINUTES:-60} * 3))); do
    to=$(git ls-remote "$upstream" "refs/heads/$OVERLOAD_FIX_REF" | cut -f1)
    if [ -n "$to" ] && [ "$to" != "$from" ]; then
      from=$to
      if git -C "$repo" fetch --quiet --depth 1 "$upstream" "$to" && git -C "$repo" checkout --quiet --detach "$to" &&
        (cd "$repo/packages/envoy" && go build -o "$LOADTEST_ROOT/bin/loadgen.next" ./loadtest) && mv -f "$LOADTEST_ROOT/bin/loadgen.next" "$LOADTEST_ROOT/bin/loadgen"; then
        echo "== $1 runs again at $to"
        return 0
      fi
      echo "== $to does not build; waiting for the next commit"
    fi
    sleep 20
  done
  return 1
}

failed=""
for part in ${OVERLOAD_PARTS:-all}; do
  echo "== $part from $(date -u +%FT%TZ)"
  until "$here/overload.sh" ${part//:/ }; do
    fixed "$part" || { failed+=" $part"; break; }
  done
  [ -z "$failed" ] || [ "$part" != prepare ] || break
done
[ -z "$failed" ] || { echo "== parts that failed:$failed"; exit 1; }
