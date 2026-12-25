#!/usr/bin/env bash
# Usage: row317-zig-cache-race.sh <K> <max rounds> <max seconds> <pinned|wide> <out dir>
#
# Runs K concurrent cold `zig c++` links of bazel/sh/test-path-refuse.c per arm and round.
# shared: the K links share one fresh cache dir. private: each link gets its own fresh dir.
# The arms alternate which goes first in each round. Rounds stop at <max rounds> or once
# <max seconds> have passed.
#
# Each link gets the environment and argv that hermetic_cc_toolchain 4.3.0's zig-wrapper
# builds for tools/<target>/c++ under Bazel's `exec env -` (zig-wrapper.zig parseArgs), with
# the cache dir that the arm chooses in place of /tmp/zig-cache. <target> is the gnu.2.28
# toolchain that MODULE.bazel registers for the machine's architecture.
#
# wide: the links run on every CPU of the machine, as under a pod whose affinity is not
# narrowed to its CPU limit, so Zig sizes its thread pool to the machine.
set -u

K=${1:?K}
max_rounds=${2:?max rounds}
max_secs=${3:?max seconds}
affinity=${4:?pinned or wide}
out=${5:?out dir}

zig_version=0.15.2
case $(uname -m) in
  x86_64) zig_arch=x86_64 zig_sha256=02aa270f183da276e5b5920b1dac44a63f1a49e55050ebde3aecc9eb82f93239 ;;
  aarch64) zig_arch=aarch64 zig_sha256=958ed7d1e00d0ea76590d27666efbf7a932281b3d7ba0c6b01b0ff26498f667f ;;
  *) echo "no Zig $zig_version pin for $(uname -m)" >&2; exit 2 ;;
esac
zig_tarball=zig-$zig_arch-linux-$zig_version.tar.xz
target=$zig_arch-linux-gnu.2.28

mkdir -p "$out"
work=$(mktemp -d "${RUNNER_TEMP:-/tmp}/row317.XXXXXXXX")
src=$(pwd)/bazel/sh/test-path-refuse.c
[[ -f $src ]] || { echo "missing $src" >&2; exit 2; }

echo "== machine"
uname -a
echo "nproc: $(nproc)  _NPROCESSORS_ONLN: $(getconf _NPROCESSORS_ONLN)  _NPROCESSORS_CONF: $(getconf _NPROCESSORS_CONF)"
echo "affinity: $(taskset -pc $$ 2>&1)"
echo "cpu.max: $(cat /sys/fs/cgroup/cpu.max 2>/dev/null || echo n/a)"
echo "memory.max: $(cat /sys/fs/cgroup/memory.max 2>/dev/null || echo n/a)"
echo "cpu.stat at start:"; cat /sys/fs/cgroup/cpu.stat 2>/dev/null

if [[ $affinity == wide ]]; then
  all="0-$(($(getconf _NPROCESSORS_CONF) - 1))"
  taskset -a -pc "$all" $$ >/dev/null 2>&1 || echo "taskset to $all refused: $(taskset -a -pc "$all" $$ 2>&1)"
  echo "affinity after widening: $(taskset -pc $$ 2>&1)  nproc now: $(nproc)"
fi

echo "== zig $zig_version"
for url in \
  "https://ziglang.org/download/$zig_version/$zig_tarball" \
  "https://pkg.hexops.org/zig/$zig_tarball" \
  "https://zig.bcr.ist/$zig_tarball"; do
  if curl -fsSL --retry 3 --max-time 300 -o "$work/$zig_tarball" "$url"; then
    if echo "$zig_sha256  $work/$zig_tarball" | sha256sum -c --status; then
      echo "fetched $url, sha256 $zig_sha256"
      break
    fi
    echo "sha256 mismatch from $url"
  else
    echo "fetch failed: $url"
  fi
  rm -f "$work/$zig_tarball"
done
[[ -f $work/$zig_tarball ]] || { echo "no zig" >&2; exit 2; }
mkdir -p "$work/zig"
tar -xJf "$work/$zig_tarball" -C "$work/zig" --strip-components=1 || {
  python3 -c 'import sys, tarfile; tarfile.open(sys.argv[1]).extractall(sys.argv[2])' "$work/$zig_tarball" "$work/zigx" &&
    mv "$work/zigx/zig-$zig_arch-linux-$zig_version"/* "$work/zig/"
}
zig=$work/zig/zig
"$zig" version || exit 2

warm=$work/warm-cache
env - PATH=/bin:/usr/bin:/usr/local/bin PWD=/proc/self/cwd \
  ZIG_LIB_DIR="$work/zig/lib" ZIG_LOCAL_CACHE_DIR="$warm" ZIG_GLOBAL_CACHE_DIR="$warm" \
  "$zig" cc -fno-sanitize=undefined -c "$src" -o "$work/test-path-refuse.o" -target "$target" || exit 2

link_one() {
  local cache=$1 dir=$2
  mkdir -p "$dir"
  local t0 t1 rc
  t0=$(date +%s.%N)
  (cd "$dir" && env - PATH=/bin:/usr/bin:/usr/local/bin PWD=/proc/self/cwd \
    ZIG_LIB_DIR="$work/zig/lib" ZIG_LOCAL_CACHE_DIR="$cache" ZIG_GLOBAL_CACHE_DIR="$cache" \
    "$zig" c++ -fno-sanitize=undefined -o "$dir/test_path_refuse" "$work/test-path-refuse.o" \
    -Wl,-S -fno-lto '-fsanitize-undefined-strip-path-components=-1' '-fno-sanitize=undefined' \
    -target "$target") >"$dir/stdout" 2>"$dir/stderr"
  rc=$?
  t1=$(date +%s.%N)
  local bin=none
  if [[ $rc == 0 ]]; then
    "$dir/test_path_refuse" 2>"$dir/run.stderr"
    local brc=$?
    if [[ $brc == 127 ]] && grep -q 'declare this tool' "$dir/run.stderr"; then bin=ok; else bin="bad:$brc"; fi
  fi
  printf '%s\t%s\t%s\n' "$rc" "$(awk -v a="$t0" -v b="$t1" 'BEGIN { printf "%.2f", b - a }')" "$bin" >"$dir/result"
}

results=$out/results.tsv
printf 'round\tarm\tk\texit\tsecs\tbinary\tfirst_error\n' >"$results"
start=$(date +%s)

run_arm() {
  local round=$1 arm=$2 base=$work/r$1-$2 k pids=()
  mkdir -p "$base"
  for ((k = 1; k <= K; k++)); do
    local cache=$base/shared-cache
    [[ $arm == private ]] && cache=$base/cache-$k
    link_one "$cache" "$base/link-$k" &
    pids+=($!)
  done
  wait "${pids[@]}"
  local fails=0
  for ((k = 1; k <= K; k++)); do
    local d=$base/link-$k rc secs bin first
    IFS=$'\t' read -r rc secs bin <"$d/result"
    first=$(grep -m1 -E 'error' "$d/stderr" | tr '\t' ' ')
    printf '%s\t%s\t%s\t%s\t%s\t%s\t%s\n' "$round" "$arm" "$k" "$rc" "$secs" "$bin" "$first" >>"$results"
    if [[ $rc != 0 || $bin != ok ]]; then
      fails=$((fails + 1))
      mkdir -p "$out/failures/r$round-$arm-$k"
      cp "$d/stderr" "$d/stdout" "$d/result" "$out/failures/r$round-$arm-$k/" 2>/dev/null
    fi
  done
  echo "round $round $arm: $fails of $K failed, $(($(date +%s) - start))s elapsed"
  rm -rf "$base"
}

echo "== rounds: K=$K max_rounds=$max_rounds max_secs=$max_secs affinity=$affinity"
round=0
while ((round < max_rounds)) && (($(date +%s) - start < max_secs)); do
  round=$((round + 1))
  if ((round % 2)); then
    run_arm "$round" shared
    run_arm "$round" private
  else
    run_arm "$round" private
    run_arm "$round" shared
  fi
done

echo "== cpu.stat at end:"; cat /sys/fs/cgroup/cpu.stat 2>/dev/null
echo "memory.peak: $(cat /sys/fs/cgroup/memory.peak 2>/dev/null || echo n/a)"
echo "== summary ($round rounds)"
for arm in shared private; do
  awk -F'\t' -v arm="$arm" 'NR > 1 && $2 == arm {
      n++; if ($4 != 0) f++; if ($4 == 0 && $6 != "ok") b++; s += $5
    } END { printf "%s: %d links, %d failed to link, %d linked a bad binary, mean %.1fs\n", arm, n, f, b, (n ? s / n : 0) }' "$results"
done
echo "== failure messages (count, line)"
if [[ -d $out/failures ]]; then
  for arm in shared private; do
    echo "-- $arm"
    cat "$out"/failures/r*-"$arm"-*/stderr 2>/dev/null | grep -E 'error|note' | sort | uniq -c | sort -rn
  done
else
  echo "none"
fi
rm -rf "$work"
