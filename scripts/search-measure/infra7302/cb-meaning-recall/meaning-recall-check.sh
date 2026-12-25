#!/usr/bin/env bash
# cb-meaning-recall (INFRA-7302), v2, on a marked copy, as one command. Every session it opens
# runs Part II v3's guard block G1 first. One session reads the inputs (meaning-recall-check.sql,
# phase setup), exports the check's snapshot and holds it open; the owners phase, the walk sessions
# (meaning-recall-worker.sql: the counted walks, the raised-cap controls, the control rounds) and
# the exact passes import it. It prints the check's lines and the wall time.
#
#   COPY_DSN=<the copy's dispatch DSN, as the login that restored the dump> \
#   COPY_HOST=<the copy's server IP address> PROD_ADDRESS=<production's Cloud SQL IP address> \
#   HEAD_SHA=<the head's commit> MAIN_SHA=<the main commit the head merged> COPY_MULTIPLE=<the copy's multiple> \
#   ./meaning-recall-check.sh -v neighbour_prefix=<p> -v instance_prefix=<p> -v frozen_at=<time> \
#     -v <kind>_l=.. -v <kind>_d=.. -v <kind>_one=.. -v <kind>_x=.. (each kind) \
#     -v document_t=.. -v document_cap=.. -v document_r=.. -v comment_t=.. -v comment_cap=.. -v comment_r=.. \
#     [-v name=value ...]
#
# Every -v argument goes to every session's psql. Required: the six environment variables above,
# the two prefixes (G1), frozen_at, and the depths and the documents' and comments' T, cap and R of
# the head's commit, which meaning-recall-check.sql names. Optional: -v sessions=N (walk sessions,
# 16), -v workers=N (parallel workers for the passes over the heap, 8), -v filter_share, and
# -v raise_guard=S (the raised-cap round's wall-clock guard in seconds, 900). The first
# input, in this order, that is missing, empty or malformed is refused before any connection: the
# wrapper prints the one line REFUSED|input|<name> and exits 3. Where the copy is not ready (the
# search_items fill not done, or a pass index missing), it prints the one line
# STOPPED|not_ready|<what> and its E line, and exits 4. A run that ends with a V line exits 0.
here=$(cd "$(dirname "$0")" && pwd) || exit 2
extra=("$@")

refuse() {
  echo "REFUSED|input|$1"
  exit 3
}

env_check() {
  local name=$1 pattern=$2
  [ -n "${!name:-}" ] && [[ ${!name} =~ $pattern ]] || refuse "$name"
}
# G1 compares the server's address with these two as inet values, so each must be an address that
# Postgres's inet reads: IPv4 with each part at most 255, or IPv6 written as groups of 1 to 4 hex
# digits, 8 of them, or fewer with one "::", where the last 32 bits may be an IPv4 address.
ipv4_ok() {
  local part
  [[ $1 =~ ^([0-9]{1,3})\.([0-9]{1,3})\.([0-9]{1,3})\.([0-9]{1,3})$ ]] || return 1
  for part in "${BASH_REMATCH[@]:1}"; do
    [ "$((10#$part))" -le 255 ] || return 1
  done
}
# Prints how many groups $1 holds, where it is groups of 1 to 4 hex digits joined by single colons.
hex_groups() {
  local colons=${1//[^:]/}
  [[ $1 =~ ^[0-9A-Fa-f]{1,4}(:[0-9A-Fa-f]{1,4})*$ ]] && echo $(( ${#colons} + 1 ))
}
ipv6_ok() {
  local v=$1 body tail=0 left right n=0 g
  [[ $v == *:::* ]] && return 1
  if [[ $v =~ ^(.*:)([0-9]+\.[0-9]+\.[0-9]+\.[0-9]+)$ ]]; then
    body=${BASH_REMATCH[1]}
    ipv4_ok "${BASH_REMATCH[2]}" || return 1
    [[ $body == *:: ]] || body=${body%:}
    tail=2
  else
    body=$v
  fi
  if [[ $body == *::* ]]; then
    left=${body%%::*}
    right=${body#*::}
    [[ $right == *::* ]] && return 1
    for g in "$left" "$right"; do
      [ -z "$g" ] && continue
      g=$(hex_groups "$g") || return 1
      n=$((n + g))
    done
    [ $((n + tail)) -le 7 ]
  else
    n=$(hex_groups "$body") || return 1
    [ $((n + tail)) -eq 8 ]
  fi
}
ip_check() {
  local v=${!1:-}
  ipv4_ok "$v" || ipv6_ok "$v" || refuse "$1"
}
env_check COPY_DSN '.'
ip_check COPY_HOST
ip_check PROD_ADDRESS
env_check HEAD_SHA '^[0-9a-f]{7,40}$'
env_check MAIN_SHA '^[0-9a-f]{7,40}$'
env_check COPY_MULTIPLE '^[0-9]+(\.[0-9]+)?$'

# The psql variables given, in each form psql takes: -v name=value, -vname=value, --set=name=value
# and --variable=name=value.
declare -A input=()
expect=
for a in "$@"; do
  kv=
  if [ -n "$expect" ]; then
    kv=$a
    expect=
  else
    case $a in
      -v | --set | --variable) expect=1 ;;
      --set=* | --variable=*) kv=${a#*=} ;;
      -v?*) kv=${a#-v} ;;
    esac
  fi
  case $kv in ?*=*) input[${kv%%=*}]=${kv#*=} ;; esac
done

# The required inputs (dispatch://INFRA-7302/comment/8c7f36ec-2a9d-4c82-b275-bae7602146ff, item 3).
check() {
  local name=$1 pattern=$2
  [ -n "${input[$name]:-}" ] && [[ ${input[$name]} =~ $pattern ]] || refuse "$name"
}
check neighbour_prefix '.'
check instance_prefix '.'
check frozen_at '^[0-9]{4}-[0-9]{2}-[0-9]{2}([ T][0-9]{2}:[0-9]{2}(:[0-9]{2}(\.[0-9]{1,6})?)?)?(Z|[+-][0-9]{2}(:?[0-9]{2})?)?$'
date -u -d "${input[frozen_at]}" >/dev/null 2>&1 || refuse frozen_at
for kind in issue ask message document comment; do
  for part in l d one x; do
    check "${kind}_$part" '^[1-9][0-9]{0,8}$'
  done
done
for kind in document comment; do
  check "${kind}_t" '^[0-9]{1,9}$'
  check "${kind}_cap" '^[1-9][0-9]{0,8}$'
  check "${kind}_r" '^[1-9][0-9]{0,8}$'
done
# The options, where given.
[ -z "${input[sessions]+set}" ] || check sessions '^[1-9][0-9]?$'
[ -z "${input[workers]+set}" ] || check workers '^[0-9]{1,2}$'
[ -z "${input[filter_share]+set}" ] || check filter_share '^0?\.[0-9]+$'
[ -z "${input[raise_guard]+set}" ] || check raise_guard '^([1-9][0-9]{0,4}(\.[0-9]+)?|0\.[0-9]*[1-9][0-9]*)$'
sessions=${input[sessions]:-16}

# The check's version: the sha256 of its four files' bytes, read in this order. A fix is a new
# version; the M and E lines name it.
files=(meaning-recall-check.md meaning-recall-check.sh meaning-recall-check.sql meaning-recall-worker.sql)
for f in "${files[@]}"; do
  [ -f "$here/$f" ] || { echo "meaning-recall-check: $f must sit beside the wrapper" >&2; exit 2; }
done
version=$(cd "$here" && cat "${files[@]}" | sha256sum | cut -d' ' -f1)

# Part II v3, S.2, block G1, verbatim after the two output settings.
read -r -d '' g1 <<'SQL'
\set VERBOSITY terse
\set SHOW_CONTEXT never
\set ON_ERROR_STOP on
select :{?neighbour_prefix} and :{?instance_prefix} as prefixes_set,
       to_regclass('copy_scratch.marker') is not null as marked \gset
\if :prefixes_set
\else
  do $$ begin raise exception 'refusing: -v neighbour_prefix and -v instance_prefix are required'; end $$;
\endif
\if :marked
\else
  do $$ begin raise exception 'refusing: not the marked copy'; end $$;
\endif
select :'neighbour_prefix' <> '' and :'instance_prefix' <> ''
       and inet_server_addr() = :'copy_host'::inet
       and inet_server_addr() <> :'prod_address'::inet
       and current_database() = 'dispatch'
       and not exists (select 1 from pg_database d
                        where d.datname not in ('dispatch', 'dispatch_rank', 'postgres', 'template0', 'template1', 'cloudsqladmin')
                          and not (left(d.datname, length(:'neighbour_prefix')) = :'neighbour_prefix'
                                   and exists (select 1 from copy_scratch.marker m
                                                where left(m.instance, length(:'instance_prefix')) = :'instance_prefix'))) as on_copy \gset
\if :on_copy
\else
  do $$ begin raise exception 'refusing: not the marked copy, or an empty prefix'; end $$;
\endif
SQL

# One psql session: G1, then the files and options given.
session() {
  psql "$COPY_DSN" -X -q -v ON_ERROR_STOP=1 -v copy_host="$COPY_HOST" -v prod_address="$PROD_ADDRESS" \
    -v head="$HEAD_SHA" -v main="$MAIN_SHA" -v multiple="$COPY_MULTIPLE" -v version="$version" "${extra[@]}" \
    -f <(printf '%s\n' "$g1") "$@"
}

# A walk session, started in the background: the subshell that bash forks for it becomes psql, so
# the PID kept in walkers is psql's own, and the SIGINT that finish sends reaches psql, which
# cancels its running statement. A plain background function would leave psql as the child of a
# subshell that ignores SIGINT.
walker() {
  exec psql "$COPY_DSN" -X -q -v ON_ERROR_STOP=1 -v copy_host="$COPY_HOST" -v prod_address="$PROD_ADDRESS" \
    -v head="$HEAD_SHA" -v main="$MAIN_SHA" -v multiple="$COPY_MULTIPLE" -v version="$version" "${extra[@]}" \
    -f <(printf '%s\n' "$g1") "$@"
}

start=$(date +%s)
dir=$(mktemp -d) || exit 2
hold=
walkers=()

finish() {
  if [ "${#walkers[@]}" -gt 0 ]; then
    kill -INT "${walkers[@]}" 2>/dev/null
    wait "${walkers[@]}" 2>/dev/null
  fi
  if [ -n "$hold" ] && kill -0 "$hold" 2>/dev/null; then
    printf 'rollback;\n\\q\n' >&4
    wait "$hold"
  fi
  exec 4>&-
  [ -s "$dir/hold.err" ] && cat "$dir/hold.err" >&2
  rm -f "$dir/hold.in" "$dir/hold.out" "$dir/hold.err" "$dir/snapshot" "$dir/snapshot.part" "$dir/owners.sql"
  rmdir "$dir"
  echo "E|wall_seconds|$(( $(date +%s) - start ))|exit|$1|version|$version"
  exit "$1"
}
trap 'finish 130' INT TERM

# The snapshot holder: G1, the setup phase, then a repeatable-read transaction that exports its
# snapshot to a file and stays open until finish closes it. Its input is a FIFO this shell keeps
# open for reading and writing, so psql never sees its end and a write never blocks. Where the copy
# is not ready, the setup's first line is STOPPED|not_ready|<what>: this prints that line alone and
# exits 4.
mkfifo "$dir/hold.in" || finish 2
exec 4<>"$dir/hold.in"
session -v phase=setup -f "$here/meaning-recall-check.sql" -f - <"$dir/hold.in" >"$dir/hold.out" 2>"$dir/hold.err" &
hold=$!
printf '%s\n' 'begin isolation level repeatable read;' "\\o $dir/snapshot.part" 'select pg_export_snapshot();' '\o' \
  "\\! mv $dir/snapshot.part $dir/snapshot" >&4
while [ ! -s "$dir/snapshot" ]; do
  if ! kill -0 "$hold" 2>/dev/null; then
    wait "$hold"
    status=$?
    hold=
    stopped=$(head -n 1 "$dir/hold.out")
    if [[ $stopped =~ ^STOPPED\|not_ready\|(search_items_fill|pass_index:.+)$ ]]; then
      echo "$stopped"
      : >"$dir/hold.err"
      finish 4
    fi
    finish "$(( status == 0 ? 3 : status ))"
  fi
  sleep 1
done
snap=$(cat "$dir/snapshot")

# One walk round: $1 is the round, $2 its kind:case:form list. The sessions share its items; the
# first that fails stops the others, whose psql cancels its running statement.
walk_round() {
  local w p s left
  walkers=()
  for ((w = 0; w < sessions; w++)); do
    walker -v snap="$snap" -v owners_file="$dir/owners.sql" -v round="$1" -v pending="$2" -v worker="$w" \
      -f "$here/meaning-recall-worker.sql" &
    walkers+=("$!")
  done
  left=$sessions
  while [ "$left" -gt 0 ]; do
    sleep 1
    for w in "${!walkers[@]}"; do
      p=${walkers[$w]}
      [ -z "$p" ] && continue
      kill -0 "$p" 2>/dev/null && continue
      wait "$p"
      s=$?
      walkers[w]=
      left=$((left - 1))
      if [ "$s" -ne 0 ]; then
        walkers=($(printf '%s\n' "${walkers[@]}" | grep .))
        return "$s"
      fi
    done
    if ! kill -0 "$hold" 2>/dev/null; then
      walkers=($(printf '%s\n' "${walkers[@]}" | grep .))
      return 3
    fi
  done
  walkers=()
}

session -v snap="$snap" -v owners_file="$dir/owners.sql" -v phase=owners -f "$here/meaning-recall-check.sql" || finish $?
walk_round 0 '' || finish $?
raise=$(session -v phase=raise -f "$here/meaning-recall-check.sql") || finish $?
[ -z "$raise" ] || walk_round raise "$raise" || finish $?
round=1
pending=$(session -v snap="$snap" -v phase=exact -v round=1 -f "$here/meaning-recall-check.sql") || finish $?
while :; do
  echo "$pending"
  labels=${pending#P|*|}
  [ -z "$labels" ] && break
  walk_round "$round" "$labels" || finish $?
  round=$((round + 1))
  pending=$(session -v phase=next -v round="$round" -f "$here/meaning-recall-check.sql") || finish $?
done

printf 'rollback;\n\\q\n' >&4
wait "$hold"
hold=
session -v phase=report -f "$here/meaning-recall-check.sql"
finish $?
