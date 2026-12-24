#!/usr/bin/env bash

# shellcheck source-path=SCRIPTDIR source=process-tree.sh
declare -F proc_walk_complaint >/dev/null || . "${BASH_SOURCE[0]%/*}/process-tree.sh"

leftover_started() {
  local stat=
  local -a stat_fields
  { IFS= read -r -d '' stat <"/proc/$1/stat"; } 2>/dev/null || :
  [ -n "$stat" ] || return 1
  read -r -a stat_fields <<<"${stat##*) }"
  [ "${stat_fields[0]}" != Z ] || return 1
  printf '%s\n' "${stat_fields[19]}"
}

leftover_owner() {
  local start
  start=$(leftover_started "$1") || return 1
  [ "$start" -le "$2" ]
}

refuse_leftovers() {
  local prefix=$1 proc=${proc_root:-/proc} name owner created p path target since boot ticks i
  local err listing complaint status=0 _unused containers inspect_err=
  local -a leftover_list=() entries=() args=() environ=() undecided=() cwd_links=()
  local -A owner_of=()
  boot=$(awk '$1 == "btime" { print $2 }' /proc/stat)
  ticks=$(getconf CLK_TCK)
  case ${rig_backend:-} in
    docker)
      # shellcheck disable=SC2154 # rig-services.sh, which every caller sources, assigns it
      containers=$(rig_docker ps -a --filter "name=^$prefix-" --format '{{.Names}}' || exit "$?") || {
        fail "refuse_leftovers: docker ps did not list the containers within $rig_docker_wait s, so whether an earlier $prefix run left containers was not read"
        return 2
      }
      # A client may warn on stderr and still answer (docker 29 does for a config file it cannot
      # parse), so only a failed inspect's stderr is read.
      [ -z "$containers" ] || inspect_err=$(mktemp "${TMPDIR:-/tmp}/refuse-leftovers-inspect.XXXXXX") || {
        fail "refuse_leftovers: no file to keep docker inspect's complaints in, so whether an earlier $prefix run left containers was not read"
        return 2
      }
      while read -r name; do
        owner=${name##*-}
        case $owner in '' | *[!0-9]*) continue ;; esac
        if ! created=$(rig_docker inspect -f '{{.Created}}' "$name" 2>"$inspect_err"); then
          complaint=$(<"$inspect_err")
          # Gone between the listing and its inspect: nothing left to refuse.
          [[ ${complaint,,} == *"no such object"* || ${complaint,,} == *"no such container"* ]] && continue
          rm -f -- "$inspect_err"
          fail "refuse_leftovers: docker inspect of $name failed (${complaint:-no output}), so whether an earlier $prefix run left it is unread"
          return 2
        fi
        since=$((($(date -d "$created" +%s) - boot) * ticks))
        leftover_owner "$owner" "$since" || leftover_list+=("container $name (docker rm -f -v $name)")
      done <<<"$containers"
      [ -z "$inspect_err" ] || rm -f -- "$inspect_err"
      ;;
    host) ;;
    *)
      fail "refuse_leftovers: the run chose no backend (choose_rig_backend), so whether an earlier $prefix run left containers was not read"
      return 2
      ;;
  esac
  entries=("$proc"/[0-9]*)
  [ -e "${entries[0]}" ] || {
    fail "refuse_leftovers: $proc lists no process, so whether an earlier $prefix run left processes running was not read"
    return 2
  }
  for p in "${entries[@]}"; do
    [ "$p/ns/pid" -ef /proc/self/ns/pid ] || continue
    args=() environ=()
    { mapfile -d '' -t args <"$p/cmdline"; } 2>/dev/null || :
    { mapfile -d '' -t environ <"$p/environ"; } 2>/dev/null || :
    if [[ "${args[*]-} ${environ[*]-}" =~ /$prefix\.([0-9]+)\. ]]; then
      owner_of[$p]=${BASH_REMATCH[1]}
    else
      undecided+=("$p/cwd")
    fi
  done
  if [ "${#undecided[@]}" -gt 0 ]; then
    err=$(mktemp "${TMPDIR:-/tmp}/refuse-leftovers.XXXXXX") || {
      fail "refuse_leftovers: no file to keep find's complaints in, so the working directories under $proc were not read"
      return 2
    }
    listing=$(mktemp "${TMPDIR:-/tmp}/refuse-leftovers-cwd.XXXXXX") || {
      rm -f -- "$err"
      fail "refuse_leftovers: no file to keep find's answer in, so the working directories under $proc were not read"
      return 2
    }
    # shellcheck disable=SC2185 # find reads its paths from stdin (-files0-from -), not from argv
    _unused=$(
      printf '%s\0' "${undecided[@]}" |
        LC_ALL=C find -files0-from - -maxdepth 0 -printf '%p\0%l/\0' >"$listing" 2>"$err" || exit "$?"
    ) || status=$?
    mapfile -d '' -t cwd_links <"$listing"
    rm -f -- "$listing"
    complaint=
    [ "$status" = 0 ] || complaint=$(proc_walk_complaint "$err" "$proc") || complaint=
    [ "$status" -le 1 ] || complaint=${complaint:-"find ended with status $status and printed nothing"}
    rm -f -- "$err"
    if [ -n "$complaint" ]; then
      fail "refuse_leftovers: find exited $status reading the working directories under $proc: $complaint"
      return 2
    fi
    for ((i = 0; i + 1 < ${#cwd_links[@]}; i += 2)); do
      path=${cwd_links[i]} target=${cwd_links[i + 1]}
      [[ $target =~ /$prefix\.([0-9]+)\. ]] || continue
      owner_of[${path%/cwd}]=${BASH_REMATCH[1]}
    done
  fi
  for p in "${!owner_of[@]}"; do
    owner=${owner_of[$p]}
    since=$(leftover_started "${p##*/}") || continue
    leftover_owner "$owner" "$since" && continue
    args=()
    { mapfile -d '' -t args <"$p/cmdline"; } 2>/dev/null || :
    target="${args[*]-}"
    leftover_list+=("process ${p##*/}, ${target:0:100} (kill ${p##*/})")
  done
  [ "${#leftover_list[@]}" -eq 0 ] && return 0
  fail "an earlier $prefix run whose driver is gone left these running: $(printf '%s; ' "${leftover_list[@]}")remove them and run again"
}
