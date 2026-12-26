#!/bin/bash
# The installer supplies log, cache, record, flock and timeout. The installed
# command embeds its argument array; the tracked preflight receives it from the installer.
if [[ ${1-} == --preflight && $# -gt 1 ]]; then
  command=("${@:2}")
fi
export -n log cache record flock timeout
margin=300
window=300
deadline_ms=9500
# The fastest mint measured on the devbox (hawk-token's Python start and one refresh grant) took
# 2006 ms, so a call that holds the lock with less than this left starts none: it could not finish,
# and each attempt is another keyring read.
min_mint_ms=2000
case "${1-}" in
"") preflight= ;;
--preflight) preflight=1 ;;
*)
  echo "hawk-token key command: unknown argument $1 (Oh My Pi passes none; the installer passes --preflight)" >&2
  exit 2
  ;;
esac
set -o pipefail
umask 077
# The call's clock starts with its own process: the profile names it `!exec <path>`, so the /bin/sh
# Oh My Pi starts execs this file, and its process start is that of Oh My Pi's call. Its PPID, the
# pid the log names, is the Oh My Pi process that ran the call (measured on 18.2.9: a child of the
# agent's own omp, not the agent's pid). Under load bash can take half a second to reach this line.
# The clock is read without a fork, since each fork there costs tens of milliseconds more.
read -r stat </proc/self/stat
read -r -a fields <<<"${stat##*) }"
read -r uptime _ </proc/uptime
# uptime has two decimals; starttime, the 20th field after the name, is in USER_HZ ticks (100/s).
started_us=$((${EPOCHREALTIME/[.,]/} - (${uptime/./}0 - ${fields[19]}0) * 1000))
left_ms() { left=$((deadline_ms - (${EPOCHREALTIME/[.,]/} - started_us) / 1000)); }
TZ=UTC printf '%(%FT%TZ)T invoked by pid %s\n' -1 "$PPID" >>"$log"
# PWD names the directory Oh My Pi ran the call in, physically.
cd -P . || exit
# The caller as the record's agent field names it (lib/model-gateway-unserved.sh's header).
agent=${LEGION_ROLE:-}${LEGION_ROLE:+${LEGION_GENERATION:+/$LEGION_GENERATION}}
agent=${agent:--}
# record OUTCOME DETAIL appends an agent's call to the record, and to the caller's
# MODEL_GATEWAY_CALLS_FILE when its environment names one. No field is empty: read splits on runs
# of tabs.
record() {
  [ -z "$preflight" ] || return 0
  local at line detail=${2//[$'\t\n']/ }
  TZ=UTC printf -v at '%(%FT%TZ)T' -1
  printf -v line '%s\t%s\t%s\t%s\t%s\t%s' "$at" "$PPID" "${PWD//[$'\t\n']/ }" "${agent//[$'\t\n']/ }" "$1" "${detail:--}"
  printf '%s\n' "$line" >>"$record"
  [ -z "${MODEL_GATEWAY_CALLS_FILE:-}" ] || printf '%s\n' "$line" >>"$MODEL_GATEWAY_CALLS_FILE"
}
# serve_kept ends the call with the kept key while the key is inside its window.
serve_kept() {
  local kept_until key
  [ -s "$cache" ] || return 0
  read -r kept_until key <"$cache"
  [ "$EPOCHSECONDS" -lt "$kept_until" ] || return 0
  record served "the kept key"
  printf '%s\n' "$key"
  exit 0
}
# no_key OUTCOME DETAIL records, logs and says on stderr why this call gets no key, and ends it.
no_key() {
  record "$1" "$2"
  TZ=UTC printf '%(%FT%TZ)T no key for pid %s (%s): %s\n' -1 "$PPID" "$1" "$2" >>"$log"
  printf 'hawk-token key command: no key (%s): %s\n' "$1" "$2" >&2
  exit 1
}
serve_kept
exec {lock}>>"$cache.lock"
if [ -n "$preflight" ]; then
  "$flock" "$lock" || no_key failed "flock exited $?"
else
  left_ms
  [ "$left" -gt 0 ] || no_key timeout "reached the lock after $((deadline_ms - left)) ms, past the call's $deadline_ms ms"
  printf -v wait_s '%d.%03d' $((left / 1000)) $((left % 1000))
  lock_status=0
  "$flock" -w "$wait_s" "$lock" || lock_status=$?
  if [ "$lock_status" = 1 ]; then
    left_ms
    no_key timeout "waited $((deadline_ms - left)) ms for another call's mint, past the call's $deadline_ms ms"
  fi
  [ "$lock_status" = 0 ] || no_key failed "flock exited $lock_status"
fi
# The call that held the lock may have kept a key while this one waited.
serve_kept
# Only the call holding the lock writes err. The lock is this call's alone: hawk-token starts a
# detached refresh that would hold it for minutes.
err=$cache.err
status=0
if [ -n "$preflight" ]; then
  key=$(
    # rigdocker: external hawk-preflight - Preflight runs the operator's selected Hawk token wrapper with no mint deadline.
    /usr/bin/env "${command[@]}" 2>"$err" {lock}>&-
  ) || status=$?
else
  left_ms
  if [ "$left" -le 0 ]; then
    no_key timeout "the call was $((deadline_ms - left)) ms old after it took the lock, at or past its $deadline_ms ms deadline"
  elif [ "$left" -lt "$min_mint_ms" ]; then
    no_key timeout "the call was $((deadline_ms - left)) ms old after it took the lock, with $left ms of its $deadline_ms ms left, under the $min_mint_ms ms a mint needs"
  fi
  printf -v mint_s '%d.%03d' $((left / 1000)) $((left % 1000))
  key=$(
    # rigdocker: external hawk-bounded-mint - A live key request runs the operator's selected Hawk token wrapper under its remaining deadline.
    "$timeout" --kill-after=0.2 "$mint_s" /usr/bin/env "${command[@]}" 2>"$err" {lock}>&-
  ) || status=$?
fi
mapfile -t errlines <"$err"
[ "${#errlines[@]}" = 0 ] || printf '%s\n' "${errlines[@]}" >>"$log"
if [ "$status" != 0 ] || [ -z "$key" ]; then
  left_ms
  if [ -z "$preflight" ] && { [ "$status" = 124 ] || [ "$left" -le 0 ]; }; then
    no_key timeout "the mint ran past the call's $deadline_ms ms and was stopped (exit $status)"
  fi
  [ "$status" -le 128 ] || no_key killed "a signal ended the mint (exit $status) with $left ms of the call's $deadline_ms ms left"
  # The operator's hawk-token wrapper names its budget when it gives up (in <spent> ms of a <budget>
  # ms budget) but exits 1 either way, so only its wording tells a spent budget from a refused login.
  # A hawk-token that words it otherwise has a spent budget recorded as failed, never as a starve.
  why=
  for line in "${errlines[@]}"; do
    if [[ $line =~ in\ ([0-9]+)\ ms\ of\ a\ ([0-9]+)\ ms\ budget ]] && ((BASH_REMATCH[1] >= BASH_REMATCH[2])); then
      no_key timeout "$line"
    fi
    [[ ! $line =~ [^[:space:]] ]] || why=$line
  done
  no_key failed "hawk-token exited $status without a key: ${why:-no output}"
fi
payload=${key#*.}
payload=${payload%%.*}
payload=$(printf '%s' "$payload" | tr '_-' '/+')
while [ $((${#payload} % 4)) != 0 ]; do payload+='='; done
exp=$(printf '%s' "$payload" | base64 -d 2>/dev/null | jq -r '.exp // empty | numbers | floor' 2>/dev/null) || exp=
if [ -n "$exp" ]; then kept_until=$((exp - margin)); else kept_until=$((EPOCHSECONDS + window)); fi
printf '%s %s\n' "$kept_until" "$key" >"$cache.tmp" && mv -f "$cache.tmp" "$cache"
elapsed_ms=$(((${EPOCHREALTIME/[.,]/} - started_us) / 1000))
TZ=UTC printf '%(%FT%TZ)T minted a key for pid %s in %s ms, kept until %(%FT%TZ)T\n' -1 "$PPID" "$elapsed_ms" "$kept_until" >>"$log"
record served "minted in $elapsed_ms ms"
printf '%s\n' "$key"
