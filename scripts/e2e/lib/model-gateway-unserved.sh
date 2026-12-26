#!/usr/bin/env bash
set -euo pipefail

me=model-gateway-unserved
retry_s=30
refuse() {
  echo "$me: $*" >&2
  exit 2
}
usage="usage: $0 --record <file> | $0 --notes <dest> <since> <check> | $0 --fresh <evidence-dir>"
known() {
  case "$1" in
  served | timeout | killed | failed) ;;
  *)
    echo "$me: $record holds a line whose outcome is '$1', none of served, timeout, killed and failed (or a line of fewer than six fields)" >&2
    exit 1
    ;;
  esac
  [ -n "$2" ] || {
    echo "$me: $record holds a line with no detail, which the key command never writes" >&2
    exit 1
  }
}
render() {
  if [ "$4" = - ]; then
    printf '  %s in %s (pid %s): %s: %s' "$1" "$3" "$2" "$5" "$6"
  else
    printf '  %s %s in %s (pid %s): %s: %s' "$1" "$4" "$3" "$2" "$5" "$6"
  fi
}

case "${1:-}" in
--record)
  [ $# = 2 ] || refuse "$usage"
  [ -d "$(dirname -- "$2")" ] || refuse "--record $2 is in no existing directory"
  record=$2
  [ -e "$record" ] || exit 0
  last=
  while IFS= read -r line; do last=$line; done <"$record"
  [ -n "$last" ] || exit 0
  IFS=$'\t' read -r at pid cwd agent outcome detail <<<"$last"
  known "$outcome" "$detail"
  case "$outcome" in
  served) exit 0 ;;
  failed)
    echo "$me: KEY FAILED, not scored: the model gateway key command left this run's agent without a key for a reason a rerun does not fix:"
    status=77
    ;;
  *)
    echo "$me: STARVED, not scored: the model gateway key command left this run's agent without a key, out of time or with its mint killed; rerun it:"
    status=75
    ;;
  esac
  render "$at" "$pid" "$cwd" "$agent" "$outcome" "$detail"
  echo
  exit "$status"
  ;;
--notes)
  [ $# = 4 ] || refuse "$usage"
  [[ $3 =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$ ]] || refuse "--notes <since> $3 is not a UTC time as %FT%TZ"
  calls=("$2"/*.calls)
  case "${#calls[@]}" in
  1) [ -e "${calls[0]}" ] && record=${calls[0]} || exit 0 ;;
  *) refuse "--notes $2 holds more than one *.calls file (${calls[*]}); it is not one route's own --dest" ;;
  esac
  lookback=$(date -u -d "$3 $retry_s seconds ago" +%FT%TZ)
  declare -A last_outcome=() starve_at=() starve_line=() served_after=()
  while IFS=$'\t' read -r at pid cwd agent outcome detail; do
    known "$outcome" "$detail"
    key="$cwd $agent"
    last_outcome[$key]=$outcome
    if [ "$outcome" = served ]; then
      [ -z "${starve_at[$key]:-}" ] || [ -n "${served_after[$key]:-}" ] || served_after[$key]=$at
    else
      starve_at[$key]=$at
      starve_line[$key]=$(render "$at" "$pid" "$cwd" "$agent" "$outcome" "$detail")
      served_after[$key]=
    fi
  done <"$record"
  lines=()
  without=0
  for key in "${!starve_at[@]}"; do
    before=
    [[ ! ${starve_at[$key]} < $3 ]] || before=" (before check $4 began)"
    if [ "${last_outcome[$key]}" = served ]; then
      [[ ! ${starve_at[$key]} < $lookback ]] || continue
      lines+=("${starve_line[$key]}$before; served again at ${served_after[$key]}")
    else
      lines+=("${starve_line[$key]}$before")
      without=$((without + 1))
    fi
  done
  [ "${#lines[@]}" != 0 ] || exit 0
  echo "$me: ${#lines[@]} agent(s) may have failed check $4 for want of a model key: $without still without one on their last call, and $((${#lines[@]} - without)) served again after a starve from $lookback on ($retry_s s before the check began); if the check waited on one of them, that may be why it failed ($record):"
  printf '%s\n' "${lines[@]}" | sort
  ;;
--fresh)
  [ $# = 2 ] || refuse "$usage"
  [ -e "$2" ] || exit 0
  if [ -d "$2" ]; then
    if ! entries=$(ls -A -- "$2" 2>&1); then
      echo "$2 cannot be listed ($entries), so this run cannot tell whether it holds an earlier run's evidence; give this run an evidence directory of its own"
      exit 1
    fi
    [ -n "$entries" ] || exit 0
  fi
  echo "$2 is not an empty directory: it holds an earlier run's evidence, which this run must neither write into nor read as its own; give this run an evidence directory of its own"
  exit 1
  ;;
*) refuse "$usage" ;;
esac
