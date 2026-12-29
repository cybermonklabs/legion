#!/bin/sh
set -u

interval=5
rounds=0
machine_role=vm
cgroup_root=/sys/fs/cgroup
proc=/proc

die() {
  echo "sample.sh: $1" >&2
  exit 2
}

while [ $# -gt 0 ]; do
  flag=$1
  case $flag in
    -i | -n | -m)
      [ $# -ge 2 ] || die "$flag needs a value"
      case $flag in
        -i) interval=$2 ;;
        -n) rounds=$2 ;;
        -m) machine_role=$2 ;;
      esac
      shift 2
      ;;
    --)
      shift
      break
      ;;
    -*) die "no flag $flag" ;;
    *) break ;;
  esac
done
[ $# -gt 0 ] || die "name at least one ROLE[=CGROUP DIR]"
case $rounds in
  '' | *[!0-9]*) die "-n takes a whole number of rounds, not '$rounds'" ;;
esac

clk_tck=$(getconf CLK_TCK 2>/dev/null || echo 100)
case $clk_tck in
  '' | *[!0-9]*) clk_tck=100 ;;
esac

readable() {
  [ -r "$1" ] && return 0
  echo "error $1 is not readable"
  return 1
}

emit_container() {
  echo "role $1"
  echo "container ${2##*/}"
  for f in cpu.stat cpu.max memory.current memory.stat memory.max; do
    if readable "$2/$f"; then
      case $f in
        cpu.stat)
          while IFS= read -r line || [ -n "$line" ]; do
            case $line in
              usage_usec\ * | throttled_usec\ *) echo "$line" ;;
            esac
          done <"$2/cpu.stat"
          ;;
        cpu.max)
          IFS= read -r line <"$2/cpu.max" || :
          echo "cpu_max $line"
          ;;
        memory.current)
          IFS= read -r line <"$2/memory.current" || :
          echo "memory_current $line"
          ;;
        memory.stat)
          while IFS= read -r line || [ -n "$line" ]; do
            case $line in
              inactive_file\ *) echo "$line" ;;
            esac
          done <"$2/memory.stat"
          ;;
        memory.max)
          IFS= read -r line <"$2/memory.max" || :
          echo "memory_max $line"
          ;;
      esac
    fi
  done
  echo end
}

machine_period() {
  for spec in "$@"; do
    case $spec in
      *=*) dir=${spec#*=} ;;
      *) dir=$cgroup_root/$spec ;;
    esac
    [ -r "$dir/cpu.max" ] || continue
    p=
    read -r _ p <"$dir/cpu.max" || :
    case $p in
      '' | *[!0-9]*) ;;
      *)
        echo "$p"
        return
        ;;
    esac
  done
  echo 100000
}

emit_machine() {
  echo "role $machine_role"
  echo "container vm"
  if readable "$proc/stat"; then
    usage=$(awk -v hz="$clk_tck" '$1 == "cpu" { printf "%.0f\n", ($2 + $3 + $4 + $7 + $8 + $9) * 1000000 / hz; exit }' "$proc/stat")
    if [ -n "$usage" ]; then
      echo "usage_usec $usage"
      echo "throttled_usec 0"
    else
      echo "error $proc/stat has no cpu line"
    fi
  fi
  if readable "$proc/cpuinfo"; then
    processors=0
    while IFS= read -r line || [ -n "$line" ]; do
      case $line in
        processor*) processors=$((processors + 1)) ;;
      esac
    done <"$proc/cpuinfo"
    if [ "$processors" -gt 0 ]; then
      echo "cpu_max $((processors * $1)) $1"
    else
      echo "error $proc/cpuinfo names no processor"
    fi
  fi
  if readable "$proc/meminfo"; then
    awk -v f="$proc/meminfo" '
      /^MemTotal:/ { total = $2 }
      /^MemFree:/ { free = $2 }
      /^Inactive\(file\):/ { inactive = $2 }
      END {
        if (total > 0) {
          printf "memory_current %d\ninactive_file %d\n", (total - free) * 1024, inactive * 1024
        } else {
          print "error " f " has no MemTotal"
        }
      }' "$proc/meminfo"
  fi
  echo end
}

round=0
while :; do
  period=$(machine_period "$@")
  for spec in "$@"; do
    case $spec in
      *=*) emit_container "${spec%%=*}" "${spec#*=}" ;;
      *) emit_container "$spec" "$cgroup_root/$spec" ;;
    esac
  done
  emit_machine "$period"
  round=$((round + 1))
  if [ "$rounds" -gt 0 ] && [ "$round" -ge "$rounds" ]; then
    break
  fi
  sleep "$interval"
done
