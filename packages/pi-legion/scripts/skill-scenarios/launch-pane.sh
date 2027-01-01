#!/usr/bin/env bash
mode=$1
shift
if [[ $mode == outer ]]; then
  "$BASH" "${BASH_SOURCE[0]}" pane "$@" 2>&1 | cat >>"$1/out.txt"
  status=${PIPESTATUS[0]}
  printf 'exit=%s\n' "$status" >>"$1/out.txt"
  exit "$status"
fi
R=$1 view=$2 docker_guard=$3 n=$4
shift 4
launcher=("${@:1:n}")
shift "$n"
n=$1
shift
cap=("${@:1:n}")
shift "$n"
n=$1
shift
run=("${@:1:n}")
shift "$n"
cd -- "$R/cwd" || exit
mapfile -t vars <"$R/pane.env" || exit
prompt=$(cat "$R/prompt.txt") || exit
system=()
if [[ -f $R/system-prompt-path ]]; then
  system_prompt_path=$(<"$R/system-prompt-path") || exit
  system=(--append-system-prompt "$system_prompt_path")
fi
exec "${cap[@]}" env -i "${launcher[@]}" --args 3 --args 4 -- "${run[@]}" -p "$prompt" "$@" "${system[@]}" \
  --session-dir "$R/home/.omp/sessions" 3<"$view" \
  4< <(
    for var in "${vars[@]}"; do
      if [[ -n $docker_guard && $var == PATH=* ]]; then
        case ${var#*=} in
          "$docker_guard" | "$docker_guard":*) ;;
          *) var="PATH=$docker_guard:${var#*=}" ;;
        esac
      fi
      [ -z "$var" ] || printf '%s\0' --setenv "${var%%=*}" "${var#*=}"
    done
  )
