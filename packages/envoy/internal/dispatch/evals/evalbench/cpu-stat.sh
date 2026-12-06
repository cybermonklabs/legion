# shellcheck shell=bash
# The driver's CPU readings that job.sh and run.sh share: both source this file from beside them.
# It defines functions alone.

# cpu_stat prints the driver container's CPU so far as its cgroup v2 cpu.stat states it, and when
# it read it: `<usage_usec> <nr_throttled> <throttled_usec> <ms since the epoch>`, `-` for a field
# the file does not state or where it cannot be read.
cpu_stat() {
  local usage=- throttled=- throttled_us=- key value
  if [ -r /sys/fs/cgroup/cpu.stat ]; then
    while read -r key value; do
      case "$key" in
      usage_usec) usage=$value ;;
      nr_throttled) throttled=$value ;;
      throttled_usec) throttled_us=$value ;;
      esac
    done </sys/fs/cgroup/cpu.stat
  fi
  echo "$usage $throttled $throttled_us $(($(date +%s%N) / 1000000))"
}

# driver_cpu STEP BEFORE prints the step's `RESULT tab driver cpu` line (tab/lib.ts's
# driverCpuLine) from the reading BEFORE (cpu_stat) to now: the driver's CPU time over the step,
# its wall time, the cores it kept busy on average, and the periods the kernel throttled it in and
# how long, each `unread` where cpu.stat states none.
driver_cpu() {
  local usage0 throttled0 us0 wall0 usage1 throttled1 us1 wall1
  read -r usage0 throttled0 us0 wall0 <<<"$2"
  read -r usage1 throttled1 us1 wall1 <<<"$(cpu_stat)"
  local wall=$((wall1 - wall0)) cpu=unread cores=unread periods=unread throttled_ms=unread
  if [ "$usage0" != - ] && [ "$usage1" != - ]; then
    cpu=$(((usage1 - usage0) / 1000))
    if [ "$wall" -gt 0 ]; then
      local hundredths=$((cpu * 100 / wall))
      cores=$((hundredths / 100)).$(printf '%02d' $((hundredths % 100)))
    fi
  fi
  if [ "$throttled0" != - ] && [ "$throttled1" != - ]; then periods=$((throttled1 - throttled0)); fi
  if [ "$us0" != - ] && [ "$us1" != - ]; then throttled_ms=$(((us1 - us0) / 1000)); fi
  echo "RESULT tab driver cpu step=$1 cpu_ms=$cpu wall_ms=$wall cores=$cores throttled_periods=$periods throttled_ms=$throttled_ms"
}
