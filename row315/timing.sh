#!/usr/bin/env bash
# Times the two halves of //:check_private_names apart: harness.sh's copy of the runfiles tree and
# the scan over that copy, three times on an idle machine and three times under each load below.
set -uo pipefail
set -m

src=$TEST_SRCDIR/_main
export HOME=$TEST_TMPDIR/home PRIVATE_NAME_PUBLIC_ONLY=yes
mkdir -p "$HOME"
old_script=row315/check-private-names-6e77d162.sh
TIMEFORMAT='%R %U %S'
loads=()

ms() { echo $(($(date +%s%N) / 1000000)); }

pressure() {
  local f
  for f in /sys/fs/cgroup/cpu.pressure /sys/fs/cgroup/io.pressure /proc/pressure/cpu /proc/pressure/io; do
    if [ -r "$f" ]; then printf '%s %s; ' "${f##*/}" "$(sed -n 1p "$f")"; fi
  done
}

cpus=$(nproc)
if [ -r /sys/fs/cgroup/cpu.max ]; then
  read -r quota period < /sys/fs/cgroup/cpu.max
  if [ "$quota" != max ]; then cpus=$(((quota + period - 1) / period)); fi
fi

echo "row315: nproc $(nproc), cgroup cpu.max $(cat /sys/fs/cgroup/cpu.max 2>/dev/null || echo none), CPUs for load $cpus"
echo "row315: kernel $(uname -r); TEST_TMPDIR $TEST_TMPDIR on $(df -PT "$TEST_TMPDIR" | sed -n 2p)"
echo "row315: runfiles $src: $(find "$src" -type l | wc -l) links, $(find "$src" -type f | wc -l) regular files," \
  "$(find -L "$src" -type f | wc -l) files when links are followed, $(find -L "$src" -type d | wc -l) directories"
grep -E '^(MemTotal|MemAvailable|Dirty|Writeback):' /proc/meminfo | tr -s ' ' | paste -sd ' ' | sed 's/^/row315: /'

start_cpu() {
  local _
  for _ in $(seq "$cpus"); do
    (while :; do :; done) &
    loads+=($!)
  done
}

start_io() {
  local k
  for k in 1 2; do
    (while :; do
      rm -rf "$TEST_TMPDIR/load.$k"
      mkdir -p "$TEST_TMPDIR/load.$k"
      cp -RL "$src/." "$TEST_TMPDIR/load.$k/"
    done) &
    loads+=($!)
  done
  (while :; do
    dd if=/dev/zero of="$TEST_TMPDIR/load.dd" bs=1M count=1024 conv=fsync status=none
  done) &
  loads+=($!)
}

stop_load() {
  local pid
  for pid in "${loads[@]}"; do kill -TERM -- "-$pid" 2>/dev/null; done
  wait 2>/dev/null
  loads=()
  rm -rf "$TEST_TMPDIR"/load.*
}
trap stop_load EXIT

printf 'row315\tphase\ti\tcopy_ms\tcopy_real_user_sys\tscan_ms\tscan_exit\tscan_real_user_sys\told_scan_ms\told_exit\told_real_user_sys\trm_ms\tfiles\tbytes\tdirty_kB_after_copy\tpressure_after\n'

iteration() {
  local phase=$1 i=$2 root=$TEST_TMPDIR/root.$1.$2 t0 t1 t2 t3 t4 t5 scan_exit old_exit dirty
  mkdir -p "$root"
  t0=$(ms)
  { time cp -RL "$src/." "$root/"; } 2> "$TEST_TMPDIR/time.copy"
  t1=$(ms)
  dirty=$(awk '/^Dirty:/ {print $2}' /proc/meminfo)
  { time (cd "$root" && ./.github/scripts/check-private-names.sh . > "$TEST_TMPDIR/scan.$phase.$i.log" 2>&1); } 2> "$TEST_TMPDIR/time.scan"
  scan_exit=$?
  t2=$(ms)
  { time (cd "$root" && PRIVATE_NAME_SCAN_ROOT=$root "./$old_script" . > "$TEST_TMPDIR/old.$phase.$i.log" 2>&1); } 2> "$TEST_TMPDIR/time.old"
  old_exit=$?
  t3=$(ms)
  files=$(find "$root" -type f | wc -l)
  bytes=$(du -sb "$root" | cut -f1)
  t4=$(ms)
  rm -rf "$root"
  t5=$(ms)
  printf 'row315\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n' "$phase" "$i" \
    $((t1 - t0)) "$(tail -1 "$TEST_TMPDIR/time.copy")" $((t2 - t1)) "$scan_exit" "$(tail -1 "$TEST_TMPDIR/time.scan")" \
    $((t3 - t2)) "$old_exit" "$(tail -1 "$TEST_TMPDIR/time.old")" $((t5 - t4)) "$files" "$bytes" "$dirty" "$(pressure)"
}

phase() {
  local name=$1 i
  shift
  for starter in "$@"; do "$starter"; done
  if [ "$#" -gt 0 ]; then sleep 5; fi
  echo "row315: phase $name starts at $(date -u +%T), load $(cut -d' ' -f1-3 /proc/loadavg); $(pressure)"
  for i in 1 2 3; do iteration "$name" "$i"; done
  stop_load
}

phase idle
phase cpu start_cpu
phase io start_io
phase cpu+io start_cpu start_io

for log in "$TEST_TMPDIR"/scan.idle.1.log "$TEST_TMPDIR"/old.idle.1.log; do
  echo "row315: ${log##*/}:"
  sed 's/^/row315:   /' "$log"
done
