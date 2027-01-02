#!/usr/bin/env bash
if [[ $1 != clean ]]; then
  exec env -i "$BASH" "${BASH_SOURCE[0]}" clean "$@"
fi
shift
rpc_fd=$1 rpc_wake=$2 rpc_answered=$3 rpc_ended=$4 R=$5 cwd=$6 sessions=$7 n=$8
shift 8
launcher=("${@:1:n}")
shift "$n"
omp=$1
shift
exec {rpc_fd}>&- {rpc_wake}>&- {rpc_answered}>&-
cd -- "$cwd" || exit
export -n PWD OLDPWD
mapfile -t vars <"$R/pane.env"
for var in "${vars[@]}"; do export "$var"; done
set -o pipefail
{
  exec env -u SHLVL "${launcher[@]}" "$omp" --model @default --mode rpc --append-system-prompt "$R/system-prompt.md" \
    --session-dir "$sessions" "$@"
} <"$R/rpc.in" 2>>"$R/omp-stderr.txt" 3<"$R/rpc-view" \
  4< <(for var in "${vars[@]}"; do [ -z "$var" ] || [ "${var%%=*}" = SHLVL ] || printf '%s\0' --setenv "${var%%=*}" "${var#*=}"; done) {rpc_ended}>&- |
  {
    export TZ=UTC
    while IFS= read -r frame || [ -n "$frame" ]; do
      [ -n "$frame" ] || continue
      t=$EPOCHREALTIME s=${t%.*} u=${t#*.}
      case $frame in '{'*) ;; *) frame=$(jq -Rn --arg f "$frame" '$f') ;; esac
      printf '{"at":"%(%Y-%m-%dT%H:%M:%S)T.%sZ","ms":%s,"got":%s}\n' "$s" "$u" "$s${u:0:3}" "$frame"
      case $frame in
      *'"type":"agent_end"'* | *'"type":"session_settled"'*) printf . >&3 ;;
      *'"type":"message_end"'*'"handOver":"startup"'*) printf . >&3 ;;
      *'"type":"response"'*) printf . >&4 ;;
      esac
    done
    printf . >&3
    printf . >&4
  } >>"$R/rpc-events.jsonl" 3>"$R/rpc.wake" 4>"$R/rpc.answer" {rpc_ended}>&-
