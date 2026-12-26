#!/usr/bin/env bash
if [[ $1 != clean ]]; then
  exec env -i "$BASH" "$(realpath -e -- "$(dirname -- "${BASH_SOURCE[0]}")")"/launch-rpc.sh clean "$@"
fi
shift
rpc_fd=$1 rpc_wake=$2 R=$3 cwd=$4 sessions=$5 omp=$6
shift 6
exec {rpc_fd}>&- {rpc_wake}>&-
cd -- "$cwd" || exit
export -n PWD OLDPWD
mapfile -t vars <"$R/pane.env"
for var in "${vars[@]}"; do export "$var"; done
{
  # rigdocker: external rpc-oh-my-pi - The run uses the label's pinned or explicitly supplied Oh My Pi executable.
  exec env -u SHLVL "$omp" --model @default --mode rpc --append-system-prompt "$R/system-prompt.md" \
    --session-dir "$sessions" "$@"
} <"$R/rpc.in" 2>>"$R/omp-stderr.txt" |
  {
    export TZ=UTC
    while IFS= read -r frame || [ -n "$frame" ]; do
      [ -n "$frame" ] || continue
      t=$EPOCHREALTIME s=${t%.*} u=${t#*.}
      case $frame in '{'*) ;; *) frame=$(jq -Rn --arg f "$frame" '$f') ;; esac
      printf '{"at":"%(%Y-%m-%dT%H:%M:%S)T.%sZ","ms":%s,"got":%s}\n' "$s" "$u" "$s${u:0:3}" "$frame"
      # Once the turn's end is in the file, wake rpc_rest.
      case $frame in *'"type":"agent_end"'*) printf . >&3 ;; esac
    done
  } >>"$R/rpc-events.jsonl" 3>"$R/rpc.wake"
