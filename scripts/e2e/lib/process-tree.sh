# shellcheck shell=bash

# shellcheck disable=SC2016,SC2034 # expanded by the pane's shell; the sourcing script's panes run it
record_pid_sh='started() { set -- ${1##*) }; printf "%s" "${20}"; }; read -r stat </proc/$$/stat && printf "%s %s\n" "$$" "$(started "$stat")" >"$1.tmp" && mv -f -- "$1.tmp" "$1" && shift && exec "$@"'

proc_stat_field() {
  local stat=
  local -a fields
  if [ -d /proc/self ]; then
    { IFS= read -r -d '' stat <"/proc/$1/stat"; } 2>/dev/null || :
    [ -n "$stat" ] || return 0
    read -r -a fields <<<"${stat##*) }"
    printf '%s\n' "${fields[$2 - 3]}"
  else
    ps -o "$3=" -p "$1" 2>/dev/null | tr -d ' ' || :
  fi
}
proc_parent() { proc_stat_field "$1" 4 ppid; }
proc_group() { proc_stat_field "$1" 5 pgid; }
proc_start() {
  local stat=
  local -a fields
  if [ ! -d /proc/self ]; then
    [ "$(proc_stat_field "$1" 3 state)" != Z ] || return 0
    proc_stat_field "$1" 22 lstart
    return 0
  fi
  { IFS= read -r -d '' stat <"/proc/$1/stat"; } 2>/dev/null || :
  [ -n "$stat" ] || return 0
  read -r -a fields <<<"${stat##*) }"
  case ${fields[0]} in Z | X) return 0 ;; esac
  printf '%s\n' "${fields[19]}"
}

proc_unreadable() {
  [ ! -d /proc/self ] || return 1
  case ${OSTYPE:-} in
    linux*)
      echo "$1: /proc has no self, so $2" >&2
      return 0
      ;;
  esac
  return 1
}

proc_children_by_pgrep() {
  local status=0 children
  children=$(pgrep -P "$1") || status=$?
  if [ -n "$children" ]; then
    printf '%s' "$children" | awk '!seen[$0]++' || return 2
  fi
  [ "$status" -le 1 ] || {
    echo "proc_children: pgrep -P $1 exited $status, so the children of $1 were not read" >&2
    return 2
  }
}

proc_children() {
  local list child
  local -a more
  ! proc_unreadable proc_children "the children of $1 were not read" || return 2
  if [ ! -d /proc/self ] || { [ -d "/proc/$1" ] && [ ! -e "/proc/$1/task/$1/children" ]; }; then
    proc_children_by_pgrep "$1"
    return
  fi
  for list in /proc/"$1"/task/*/children; do
    more=()
    { read -r -a more <"$list"; } 2>/dev/null || :
    for child in ${more[@]+"${more[@]}"}; do
      ! proc_thread_group_leader "$child" || printf '%s\n' "$child"
    done
  done
}

proc_thread_group_leader() {
  local line tgid=
  while IFS= read -r line; do
    case $line in
      Tgid:*)
        tgid=${line#Tgid:}
        tgid=${tgid//[[:space:]]/}
        break
        ;;
    esac
  done 2>/dev/null <"/proc/$1/status" || :
  [ -n "$tgid" ] && [ "$tgid" = "$1" ]
}

signalable() {
  local pid=$1
  case "$pid" in
    '' | *[!0-9]* | 0* | 1) ;;
    *)
      [ "$pid" != "$$" ] && [ "$pid" != "$BASHPID" ] &&
        [ "$pid" != "$(proc_group "$$")" ] && return 0
      ;;
  esac
  echo "refused to signal pid '$pid': it is not one process this run started" >&2
  return 1
}

declare -gA started_at

record_start() {
  local start
  start=$(proc_start "$1")
  [ -n "$start" ] || return 1
  started_at[$1]=$start
}

record_pid_file() {
  local pid start
  { read -r pid start <"$1"; } 2>/dev/null || return 1
  case $pid in '' | *[!0-9]*) return 1 ;; esac
  case $start in '' | *[!0-9]*) return 1 ;; esac
  started_at[$pid]=$start
  printf -v "$2" '%s' "$pid"
}

stop_pid() {
  local pid=${1:-} start i
  [ -n "$pid" ] || return 0
  start=${started_at[$pid]:-}
  [ -n "$start" ] || {
    echo "stop_pid: no start time is recorded for pid $pid (record_start), so it was not signalled" >&2
    return 0
  }
  [ "$start" != gone ] || return 0
  signalable "$pid" || return 0
  freeze_if "$pid" "$start" TERM || return 0
  for i in $(seq 1 50); do
    [ "$(proc_start "$pid")" = "$start" ] || return 0
    sleep 0.2
  done
  freeze_if "$pid" "$start" KILL || true
  return 0
}

signal_group() {
  local pid=${1:-} start
  [ -n "$pid" ] || return 0
  start=${started_at[$pid]:-}
  [ -n "$start" ] && [ "$start" != gone ] || return 0
  signalable "$pid" || return 0
  freeze_if "$pid" "$start" STOP || return 0
  kill "-$2" -- "-$pid" 2>/dev/null || true
  kill -CONT "$pid" 2>/dev/null || true
  return 0
}

process_args() {
  local -n _args=$2
  { mapfile -d '' -t _args <"/proc/$1/cmdline"; } 2>/dev/null && [ "${#_args[@]}" -gt 0 ]
}
process_environ() {
  local -n _environ=$2
  { mapfile -d '' -t _environ <"/proc/$1/environ"; } 2>/dev/null && [ "${#_environ[@]}" -gt 0 ]
}

env_of() {
  local - entry found=1
  local -a entries=()
  set +x
  process_environ "$1" entries || return 2
  for entry in "${entries[@]}"; do
    case $entry in
      "$2="*) printf '%s\n' "${entry#*=}"; found=0 ;;
    esac
  done
  return "$found"
}
env_has() {
  local - entry
  local -a entries=()
  set +x
  process_environ "$1" entries || return 2
  for entry in "${entries[@]}"; do
    case $entry in "$2="*) return 0 ;; esac
  done
  return 1
}

environ_laid_out() {
  local -
  local -a entries=()
  set +x
  process_environ "$1" entries || return 2
}

incarnation_pid() {
  local pid=${1%%:*} ticks=${1#*:}
  case $1 in *:*) ;; *) return 1 ;; esac
  case $pid in '' | 0* | *[!0-9]*) return 1 ;; esac
  case $ticks in '' | *[!0-9]*) return 1 ;; esac
  [ "$(proc_start "$pid")" = "$ticks" ] || return 1
  printf '%s\n' "$pid"
}

freeze_if() {
  local pid=$1 start=$2 signal=$3 was checked=0
  shift 3
  signalable "$pid" || return 1
  [ "$(proc_start "$pid")" = "$start" ] || return 1
  [ "$#" = 0 ] || "$@" "$pid" || checked=$?
  [ "$checked" = 0 ] || return "$((checked == 2 ? 2 : 1))"
  was=$(proc_stat_field "$pid" 3 state)
  kill -STOP "$pid" 2>/dev/null || return 1
  [ "$(proc_start "$pid")" = "$start" ] || checked=1
  [ "$checked" != 0 ] || [ "$#" = 0 ] || "$@" "$pid" || checked=$?
  if [ "$checked" != 0 ]; then
    case $was in T | t) ;; *) kill -CONT "$pid" 2>/dev/null || true ;; esac
    return "$((checked == 2 ? 2 : 1))"
  fi
  kill -"$signal" "$pid" 2>/dev/null || true
  case $signal in KILL | STOP) ;; *) kill -CONT "$pid" 2>/dev/null || true ;; esac
}

names_dir() {
  local - dir=$1 pid=${!#} entry name
  local -a names=("${@:2:$# - 2}") entries=()
  set +x
  [ -n "$dir" ] || {
    echo "names_dir: no run directory given, so no process is the run's" >&2
    return 2
  }
  process_environ "$pid" entries || return 2
  for entry in "${entries[@]}"; do
    for name in "${names[@]}"; do
      case $entry in "$name=$dir" | "$name=$dir"/*) return 0 ;; esac
    done
  done
  return 1
}

naming_bounds() {
  hold_seconds=${procs_naming_hold_seconds:-300}
  exec_seconds=${procs_naming_exec_seconds:-10}
}

held_names_dir() {
  local pid=${!#} before held again found shown hold='' deadline='' hold_seconds exec_seconds
  before=$(proc_start "$pid")
  [ -n "$before" ] || return 1
  bounds_shown shown
  naming_bounds
  while :; do
    { : <"/proc/$pid/environ"; } 2>/dev/null || {
      exec_state "$pid" "$before" held "$shown"
      [ "$held" != gone ] || return 1
      echo "held_names_dir: the environment of process $pid can no longer be read, so whether it carries the run's mark was not checked" >&2
      return 2
    }
    exec_state "$pid" "$before" held "$shown"
    case $held in
      gone | empty*) return 1 ;;
      exec)
        hold=${hold:-$((SECONDS + hold_seconds))}
        [ "$SECONDS" -lt "$hold" ] || {
          echo "held_names_dir: process $pid stayed inside one exec for $hold_seconds s, so whether it carries the run's mark was not checked" >&2
          return 2
        }
        sleep 0.01
        continue
        ;;
    esac
    found=0
    names_dir "$@" || found=$?
    exec_state "$pid" "$before" again "$shown"
    [ "$again" != "$held" ] || [ "$found" = 2 ] || return "$found"
    [ "$again" != gone ] || return 1
    deadline=${deadline:-$((SECONDS + exec_seconds))}
    [ "$SECONDS" -lt "$deadline" ] || {
      echo "held_names_dir: process $pid gave no read of its environment within one exec for $exec_seconds s, so whether it carries the run's mark was not checked" >&2
      return 2
    }
    sleep 0.01
  done
}

proc_descendants() {
  local parent=$1 held=${2:-} child start children
  [ -z "$held" ] || [ "$(proc_start "$parent")" = "$held" ] || return 0
  children=$(proc_children "$parent") || return 2
  for child in $children; do
    start=$(proc_start "$child")
    [ -n "$start" ] || continue
    [ "$(proc_parent "$child")" = "$parent" ] && [ "$(proc_start "$child")" = "$start" ] || continue
    [ -z "$held" ] || [ "$(proc_start "$parent")" = "$held" ] || return 0
    printf '%s %s\n' "$child" "$start"
    proc_descendants "$child" "$start" || return 2
  done
}

kill_frozen() {
  local pid=$1 child children status=0
  children=$(proc_children "$pid") || status=2
  for child in $children; do stop_tree "$child" "$pid" || status=2; done
  kill -KILL "$pid" 2>/dev/null || true
  return "$status"
}

kill_held() {
  local dir=$1 pid start status=0 held
  shift
  while read -r pid start; do
    [ -n "$pid" ] || continue
    held=0
    freeze_if "$pid" "$start" STOP held_names_dir "$dir" "$@" || held=$?
    if [ "$held" = 2 ]; then
      echo "kill_held: process $pid of the run under $dir could not be checked, so it was left running" >&2
      status=2
      continue
    fi
    [ "$held" = 0 ] || continue
    kill_frozen "$pid" || status=2
  done
  return "$status"
}

stop_walked() {
  local who=$1 dir=$2 walk=$3 pairs walked=0 ended=0
  shift 3
  pairs=$("$walk" "$dir") || walked=$?
  [ -z "$pairs" ] || kill_held "$dir" "$@" <<<"$pairs" || ended=$?
  if [ "$walked" != 0 ]; then
    if [ -z "$pairs" ]; then
      echo "$who: stopped no process of the run under $dir, since none could be named" >&2
    else
      echo "$who: not every process under $dir could be read, so the sweep ended only the processes of the run its walk named, and another may still be running" >&2
    fi
    return 2
  fi
  return "$ended"
}

stop_tree() {
  local pid=${1:-} parent=${2:-$$}
  [ -n "$pid" ] || return 0
  ! proc_unreadable stop_tree "the parent of $pid was not read" || return 2
  signalable "$pid" || return 0
  [ "$(proc_parent "$pid")" = "$parent" ] || return 0
  kill -STOP "$pid" 2>/dev/null || return 0
  kill_frozen "$pid"
}

proc_walk_complaint() {
  local line rest
  while IFS= read -r line; do
    rest=${line#*find: \'"$2"/}
    [ "$rest" = "$line" ] || [[ ! $rest =~ ^[0-9]+(/[^\']*)?\':\ (Permission\ denied|No\ such\ file\ or\ directory)$ ]] || continue
    rest=${line#*grep: "$2"/}
    [ "$rest" = "$line" ] || [[ ! $rest =~ ^[0-9]+/environ:\ (Permission\ denied|No\ such\ file\ or\ directory|No\ such\ process)$ ]] || continue
    printf '%s\n' "$line"
    return 0
  done <"$1"
  return 1
}

proc_nspid() {
  local -a nspid_words=()
  local nspid_out='' nspid_word
  { while read -r -a nspid_words; do [ "${nspid_words[0]-}" != NSpid: ] || break; nspid_words=(); done <"/proc/$1/status"; } 2>/dev/null || :
  for nspid_word in "${nspid_words[@]:1}"; do nspid_out+="${nspid_out:+ }$nspid_word"; done
  printf -v "$2" '%s' "$nspid_out"
}

ns_init_adopts() {
  local ns_pids
  proc_nspid "$1" ns_pids
  [ "${ns_pids% *}" != "$ns_pids" ] && [ "${ns_pids##* }" = 1 ] || return 1
  [ -e "/proc/$1/ns/pid" ] && return 0
  [ -e /proc/self/ns/pid ] || return 0
  return 1
}

unread_may_carry() { parents_may_carry "$1" "$2" unread_older_may_adopt "${@:3}"; }

unread_older_may_adopt() {
  local parent=$1 at=$2 ancestor
  shift 2
  for ancestor; do [ "$ancestor" != "$parent:$at" ] || return 0; done
  [ "$parent" != 1 ] || return 0
  ns_init_adopts "$parent"
}

run_descendant() { parents_may_carry "$1" "$2" subreaped_older_may_adopt; }

subreaped_older_may_adopt() { [ "$1" != 1 ] && ns_init_adopts "$1"; }

parents_may_carry() {
  local pid=$1 shell=$2 older=$3 at parent=$1 start='' stat i
  local -a fields
  shift 3
  for ((i = 0; i < 4096; i++)); do
    stat=
    { IFS= read -r -d '' stat <"/proc/$parent/stat"; } 2>/dev/null || :
    [ -n "$stat" ] || break
    read -r -a fields <<<"${stat##*) }"
    case ${fields[0]} in Z | X) break ;; esac
    [ "${fields[20]}" != 0 ] || ! sizes_shown || break
    at=${fields[19]}
    if [ -z "$start" ]; then
      start=$at
      [ "$start" -ge "$shell" ] || return 1
    elif [ "$parent" = "$$" ] && [ "$at" = "$shell" ]; then
      return 0
    elif [ "$at" -lt "$shell" ]; then
      "$older" "$parent" "$at" "$@"
      return "$?"
    fi
    [ "${fields[1]}" != 0 ] || [ "$parent" = 1 ] || return 1
    parent=${fields[1]}
  done
  [ -n "$start" ] && [ "$(proc_start "$pid")" = "$start" ]
}

sizes_shown() {
  local stat=
  local -a fields
  { IFS= read -r -d '' stat <"/proc/$BASHPID/stat"; } 2>/dev/null || :
  read -r -a fields <<<"${stat##*) }"
  [ "${fields[20]:-0}" != 0 ]
}

exec_state() {
  local stat=
  local -a fields
  { IFS= read -r -d '' stat <"/proc/$1/stat"; } 2>/dev/null || :
  if [ -z "$stat" ]; then
    printf -v "$3" '%s' gone
    return 0
  fi
  read -r -a fields <<<"${stat##*) }"
  if [ "${fields[0]}" = Z ] || [ "${fields[0]}" = X ] || [ "${fields[19]}" != "$2" ]; then
    printf -v "$3" '%s' gone
  elif [ "$#" -ge 4 ] && [ -z "$4" ]; then
    printf -v "$3" '%s' 'set -'
  elif [ "${fields[47]:-0}" = 0 ] || [ "${fields[23]:-0}" = 0 ]; then
    printf -v "$3" '%s' exec
  elif [ "${fields[48]:-}" = "${fields[47]}" ]; then
    printf -v "$3" 'empty %s' "${fields[47]}"
  else
    printf -v "$3" 'set %s-%s' "${fields[47]}" "${fields[48]}"
  fi
}

bounds_shown() {
  local stat=
  local -a fields
  { IFS= read -r -d '' stat <"/proc/$BASHPID/stat"; } 2>/dev/null || :
  read -r -a fields <<<"${stat##*) }"
  if [ "${fields[47]:-0}" != 0 ] && [ "${fields[23]:-0}" != 0 ]; then
    printf -v "$1" '%s' 1
  else
    printf -v "$1" '%s' ''
  fi
}

procs_naming() {
  local dir=$1 proc=${proc_root:-/proc} p pid before status=0 name err empties complaint line rest shell comm unread='' naming
  local child child_start at lost='' lineage='' found held again shown walk_snap hold hold_seconds exec_seconds deadline='' incomplete='' last=''
  local batch='awk_failed=
before=$(awk "$NAMING_SNAP" "$@" 2>/dev/null) || awk_failed="the bounds read before grep (awk exited $?)"
said=$(grep -lzF "$@" 2>&1 >&3 3>&- 4>&-)
status=$?
after=$(awk "$NAMING_SNAP" "$@" 2>/dev/null) || awk_failed="${awk_failed:+$awk_failed, }the bounds read after grep (awk exited $?)"
{ printf "%s\n" "$before"; echo --; printf "%s\n" "$after"; } | awk -F "\t" "$NAMING_MOVED" >&4 ||
  awk_failed="${awk_failed:+$awk_failed, }the bounds compared (awk exited $?)"
[ -z "$said" ] || printf "%s\n" "$said" >&2
[ -z "$awk_failed" ] || echo "awk failed at $awk_failed" >&2
case $status in
  0 | 1) [ -n "$awk_failed" ] || exit 0 ;;
  2) [ -n "$said" ] || echo "grep exited 2 and printed nothing" >&2 ;;
  *)
    [ "$status" -le 128 ] || kill "-$((status - 128))" "$$"
    echo "grep exited $status" >&2
    ;;
esac
exit 2'
  local snap='BEGIN {
  for (i = 1; i < ARGC; i++) {
    if (ARGV[i] == "-e") { i++; continue }
    s = ARGV[i]; sub(/environ$/, "stat", s); line = ""
    if ((getline line < s) > 0) { sub(/^.*\) /, "", line); n = split(line, v, " "); print ARGV[i] "\t" (n >= 48 && v[24] != 0 ? v[48] : 0) }
    close(s)
  }
  exit
}'
  local moved='!past { if ($0 == "--") { past = 1; next } start[$1] = $2; next }
($1 in start) && (start[$1] != $2 || start[$1] == 0 || $2 == 0) { print $1 }'
  bounds_shown shown
  walk_snap=$snap
  [ -n "$shown" ] || walk_snap='BEGIN { exit }'
  local -a names=("${@:2}") naming_patterns=() naming_files=() empty_files=() listed=() entries=() unread_pids=() ancestors=()
  local -a other_users=()
  local -A unread_seen=() named_pids=() grepped=()
  [ -n "$dir" ] || {
    echo "procs_naming: no run directory given, so no process was named" >&2
    return 2
  }
  local own_nspid
  proc_nspid self own_nspid
  [ "${own_nspid% *}" = "$own_nspid" ] || {
    echo "procs_naming: this shell is pid $$ in a pid namespace below the one /proc shows (NSpid $own_nspid), so its reads of /proc are of other processes and the processes naming $dir were not read" >&2
    return 2
  }
  listed=("$proc"/[0-9]*/environ)
  [ -e "${listed[0]}" ] || {
    echo "procs_naming: $proc lists no process's environ, so the processes naming $dir were not read" >&2
    return 2
  }
  for p in "${listed[@]}"; do
    [[ $p != "$last" ]] || continue
    last=$p
    if [ ! -O "${p%/environ}" ]; then
      if [ "${procs_naming_report_other_users:-}" = 1 ] && [ -d "${p%/environ}" ]; then
        pid=${p%/environ}
        other_users+=("${pid##*/}")
      fi
    elif [ -r "$p" ]; then
      entries+=("$p")
    else
      pid=${p%/environ}
      pid=${pid##*/}
      unread_seen[$pid]=1
      unread_pids+=("$pid")
    fi
  done
  if [ "${#other_users[@]}" -gt 0 ]; then
    printf "procs_naming: not this run's (other user): %s\n" "${other_users[*]}" >&2
  fi
  [ "${#entries[@]}" -gt 0 ] || {
    echo "procs_naming: $proc lists no environ this user may read, so the processes naming $dir were not read" >&2
    return 2
  }
  for name in "${names[@]}"; do naming_patterns+=(-e "$name=$dir"); done
  err=$(mktemp -d "${TMPDIR:-/tmp}/procs-naming.XXXXXX") || {
    echo "procs_naming: no directory to keep grep's complaints in, so the processes naming $dir were not read" >&2
    return 2
  }
  empties=$err/empty err=$err/said
  naming=$(printf '%s\0' "${entries[@]}" |
    NAMING_SNAP=$walk_snap NAMING_MOVED=$moved LC_ALL=C xargs -0 sh -c "$batch" procs_naming "${naming_patterns[@]}" 3>&1 2>"$err" 4>"$empties" || exit "$?") || status=$?
  [ -z "$naming" ] || mapfile -t naming_files <<<"$naming"
  mapfile -t empty_files <"$empties"
  complaint=
  if [ "$status" != 0 ]; then
    complaint=$(proc_walk_complaint "$err" "$proc") || complaint=
    [ -n "$complaint" ] || [ "$status" != 123 ] || [ -s "$err" ] || complaint="its complaints were lost"
    [ -n "$complaint" ] || [ "$status" = 123 ] || complaint="xargs printed nothing"
    while IFS= read -r line; do
      rest=${line#*grep: "$proc"/}
      [[ $rest =~ ^([0-9]+)/environ:\ Permission\ denied$ ]] || continue
      [ ! -O "$proc/${BASH_REMATCH[1]}" ] || [ -n "${unread_seen[${BASH_REMATCH[1]}]:-}" ] || {
        unread_seen[${BASH_REMATCH[1]}]=1
        unread_pids+=("${BASH_REMATCH[1]}")
      }
    done <"$err"
  fi
  rm -rf -- "${err%/said}"
  if [ -n "$complaint" ]; then
    echo "procs_naming: xargs exited $status reading $proc/<pid>/environ: $complaint, so not every process naming $dir was read" >&2
    incomplete=1
  fi
  naming_bounds
  for p in ${naming_files[@]+"${naming_files[@]}"}; do
    pid=${p%/environ}
    grepped[${pid##*/}]=1
  done
  for p in ${naming_files[@]+"${naming_files[@]}"} ${empty_files[@]+"${empty_files[@]}"}; do
    pid=${p%/environ}
    pid=${pid##*/}
    [ "$pid" != "$$" ] && [ "$pid" != "$BASHPID" ] && [ -z "${named_pids[$pid]:-}" ] || continue
    [ -O "/proc/$pid" ] || continue
    before=$(proc_start "$pid")
    [ -n "$before" ] || continue
    hold=
    while :; do
      { : <"/proc/$pid/environ"; } 2>/dev/null || {
        [ ! -O "/proc/$pid" ] || [ -n "${unread_seen[$pid]:-}" ] || {
          unread_seen[$pid]=1
          unread_pids+=("$pid")
        }
        break
      }
      exec_state "$pid" "$before" held "$shown"
      case $held in
        gone) break ;;
        exec)
          hold=${hold:-$((SECONDS + hold_seconds))}
          [ "$SECONDS" -lt "$hold" ] || {
            echo "procs_naming: process $pid stayed inside one exec for $hold_seconds s, so whether it carries the run's mark was not checked and not every process naming $dir was read" >&2
            incomplete=1
            break
          }
          sleep 0.01
          continue
          ;;
        empty*) break ;;
        *)
          found=0
          names_dir "$dir" "${names[@]}" "$pid" || found=$?
          exec_state "$pid" "$before" again "$shown"
          if [ "$again" = "$held" ] && [ "$found" != 2 ]; then
            [ "$found" != 0 ] || {
              named_pids[$pid]=1
              printf '%s %s\n' "$pid" "$before"
            }
            break
          fi
          [ "$again" != gone ] || break
          ;;
      esac
      deadline=${deadline:-$((SECONDS + exec_seconds))}
      [ "$SECONDS" -lt "$deadline" ] || {
        if [ -z "${grepped[$pid]:-}" ]; then
          naming_lineage || { incomplete=1; break; }
          naming_may_carry "$pid" || break
        fi
        echo "procs_naming: process $pid gave no read of its environment within one exec for $exec_seconds s, so whether it carries the run's mark was not checked and not every process naming $dir was read" >&2
        incomplete=1
        break
      }
      sleep 0.01
    done
  done
  if [ "${#unread_pids[@]}" -gt 0 ]; then
    naming_lineage || return 2
    for pid in "${unread_pids[@]}"; do
      [ -O "/proc/$pid" ] || continue
      naming_may_carry "$pid" || continue
      comm=
      { read -r comm <"/proc/$pid/comm"; } 2>/dev/null || :
      echo "procs_naming: process $pid (${comm//[[:cntrl:]]/ }) is this user's, started after this shell, and its environment cannot be read, so it may carry the run's mark and not every process naming $dir was checked" >&2
      unread=1
    done
    [ -z "$unread" ] || return 2
  fi
  [ -z "$incomplete" ] || return 2
}

naming_lineage() {
  [ -z "$lineage" ] || return "$lineage"
  lineage=0
  shell=$(proc_start "$$")
  [ -n "$shell" ] || lost="this shell $$"
  if [ "${LEGION_E2E_SUBREAPER:-}" != "$$ $shell" ]; then
    child=$$ child_start=$shell
    while [ -z "$lost" ]; do
      p=$(proc_parent "$child")
      [ "$p" != 0 ] || break
      at=
      [ -z "$p" ] || at=$(proc_start "$p")
      if [ -z "$at" ] || [ "$at" -gt "$child_start" ] || [ "${#ancestors[@]}" -ge 4096 ]; then
        lost="the parent ${p:-(none)} of $child"
        break
      fi
      ancestors+=("$p:$at")
      child=$p child_start=$at
    done
  fi
  [ -z "$lost" ] || {
    lineage=2
    echo "procs_naming: this shell's line of parents could not be read to its end, at $lost, which ended or whose pid another process took, so this user's processes whose environment could not be read were not checked and not every process naming $dir was read" >&2
    return 2
  }
}

naming_may_carry() {
  if [ "${LEGION_E2E_SUBREAPER:-}" = "$$ $shell" ]; then
    run_descendant "$1" "$shell"
  else
    unread_may_carry "$1" "$shell" ${ancestors[@]+"${ancestors[@]}"}
  fi
}

run_marks=(LEGION_E2E_RUN)

marked_processes() {
  [ -n "$1" ] || {
    echo "marked_processes: no run directory given, so no process of a run was named" >&2
    return 2
  }
  [ "${LEGION_E2E_RUN:-}" = "$1" ] || {
    echo "marked_processes: the run under $1 has not marked its processes (LEGION_E2E_RUN is '${LEGION_E2E_RUN:-}')" >&2
    return 2
  }
  procs_naming "$1" "${run_marks[@]}"
}

stop_marked_processes() { stop_walked stop_marked_processes "$1" marked_processes "${run_marks[@]}"; }

proc_describe() {
  local pid stat boot ticks IFS=' '
  local -a fields words
  if [ ! -d /proc/self ]; then
    IFS=,
    ps -o pid,ppid,pgid,sid,lstart,args -p "$*" 2>&1 || true
    return 0
  fi
  boot=$(awk '$1 == "btime" { print $2 }' /proc/stat)
  ticks=$(getconf CLK_TCK)
  for pid in "$@"; do
    stat=
    { IFS= read -r -d '' stat <"/proc/$pid/stat"; } 2>/dev/null || :
    [ -n "$stat" ] || continue
    read -r -a fields <<<"${stat##*) }"
    words=()
    { mapfile -d '' -t words <"/proc/$pid/cmdline"; } 2>/dev/null || true
    words=(${words[@]+"${words[@]//[[:cntrl:]]/ }"})
    printf '%s ppid %s pgid %s sid %s started %s: %s\n' "$pid" "${fields[1]}" "${fields[2]}" \
      "${fields[3]}" "$(date -d "@$((boot + fields[19] / ticks))" '+%a %b %e %T %Y')" "${words[*]-}"
  done
}

launched() {
  local top=$1 exe want pid child seen hit next=0
  local -a programs=() pending matches=() walked=()
  shift
  for exe in "$@"; do
    want=$(native_program "$exe") || {
      printf '%s\n' "$want"
      return 1
    }
    programs+=("$want")
  done
  pending=("$top")
  while [ "$next" -lt "${#pending[@]}" ]; do
    pid=${pending[next]}
    next=$((next + 1))
    for child in $(proc_children "$pid"); do
      seen=$(readlink "/proc/$child/exe" 2>/dev/null || :)
      hit=
      for want in "${programs[@]}"; do [ "$seen" != "$want" ] || hit=1; done
      if [ -n "$hit" ]; then
        matches+=("$child")
      else
        pending+=("$child")
        walked+=("$child ${seen:-(unreadable)}")
      fi
    done
  done
  case ${#matches[@]} in
    1) printf '%s\n' "${matches[0]}" ;;
    0)
      printf 'no process below %s runs %s' "$top" "${programs[*]}"
      [ "${#walked[@]}" = 0 ] || printf '; below it: %s' "$(IFS=,; printf '%s' "${walked[*]}")"
      printf '\n'
      return 1
      ;;
    *)
      printf '%s processes below %s run %s: %s\n' "${#matches[@]}" "$top" "${programs[*]}" "${matches[*]}"
      return 1
      ;;
  esac
}

native_program() {
  local path magic=
  path=$(realpath -e -- "$1" 2>/dev/null) || {
    printf '%s is no program on disk\n' "$1"
    return 1
  }
  { IFS= read -r -n 2 magic <"$path"; } 2>/dev/null || :
  if [ "$magic" = '#!' ]; then
    printf '%s is a script, not the program the process that runs it runs: name the binary it ends in\n' "$1"
    return 1
  fi
  if [ "${path##*/}" = mise ] && [ "${1##*/}" != mise ]; then
    printf '%s is a mise shim, which execs the version mise picks: name that binary (mise which %s)\n' "$1" "${1##*/}"
    return 1
  fi
  printf '%s\n' "$path"
}

first_native() {
  local native_candidate native_found
  local -a native_candidates=() native_refusals=()
  mapfile -t native_candidates < <(type -ap -- "$1")
  for native_candidate in ${native_candidates[@]+"${native_candidates[@]}"}; do
    if native_found=$(native_program "$native_candidate"); then
      printf '%s\n' "$native_found"
      return 0
    fi
    native_refusals+=("$native_found")
  done
  printf 'no %s on PATH is the program itself' "$1"
  [ "${#native_refusals[@]}" = 0 ] || printf ': %s' "$(IFS=';'; printf '%s' "${native_refusals[*]}")"
  printf '\n'
  return 1
}

child_of() {
  local -a children
  mapfile -t children < <(proc_children "$1")
  case ${#children[@]} in
    1) printf '%s\n' "${children[0]}" ;;
    0)
      printf 'process %s has no child\n' "$1"
      return 1
      ;;
    *)
      printf 'process %s has %s children: %s\n' "$1" "${#children[@]}" "${children[*]}"
      return 1
      ;;
  esac
}

child_running() {
  local want child seen
  local -a hits=() walked=()
  want=$(native_program "$2") || {
    printf '%s\n' "$want"
    return 1
  }
  for child in $(proc_children "$1"); do
    seen=$(readlink "/proc/$child/exe" 2>/dev/null || :)
    walked+=("$child ${seen:-(unreadable)}")
    [ "$seen" != "$want" ] || hits+=("$child")
  done
  if [ "${#hits[@]}" = 1 ]; then
    printf '%s\n' "${hits[0]}"
    return 0
  fi
  printf '%s children of %s run %s; its children: %s\n' "${#hits[@]}" "$1" "$want" "$(IFS=,; printf '%s' "${walked[*]:-none}")"
  return 1
}

omp_program() {
  if [ -n "${LEGION_OMP_PATH:-}" ]; then
    native_program "$LEGION_OMP_PATH"
  else
    native_program "$(mise where "$1")/bin/omp"
  fi
}
