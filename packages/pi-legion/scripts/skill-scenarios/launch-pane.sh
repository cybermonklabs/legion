#!/usr/bin/env bash
mode=$1
shift
if [[ $mode == outer ]]; then
  "$BASH" "$(realpath -e -- "$(dirname -- "${BASH_SOURCE[0]}")")"/launch-pane.sh pane "$@" 2>&1 | cat >>"$1/out.txt"
  status=${PIPESTATUS[0]}
  printf 'exit=%s\n' "$status" >>"$1/out.txt"
  exit "$status"
fi
R=$1 view=$2 bwrap=$3 n=$4
shift 4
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
if [[ -f $R/system-args ]]; then
  word=$(<"$R/system-args")
  case $word in
    "--append-system-prompt "*) word=${word#--append-system-prompt } ;;
    *) printf 'launch-pane: system-args does not name a system prompt file\n' >&2; exit 2 ;;
  esac
  # The producer emits a plain safe word or a POSIX single-quoted word.
  if [[ $word == "'"*"'" ]]; then
    escaped="'\\''"
    word=${word:1:${#word}-2}
    if [[ ${word//"$escaped"/} == *"'"* ]]; then
      printf 'launch-pane: system-args has an invalid quoted path\n' >&2; exit 2
    fi
    word=${word//"$escaped"/\'}
  elif [[ $word == *[!a-zA-Z0-9_./:-]* ]]; then
    printf 'launch-pane: system-args has an invalid unquoted path\n' >&2; exit 2
  fi
  system=(--append-system-prompt "$word")
fi
# rigdocker: external pane-bubblewrap - The run selects Bubblewrap on PATH and passes the label's Oh My Pi executable into it.
exec "${cap[@]}" env -i "$bwrap" --args 3 --args 4 -- "${run[@]}" -p "$prompt" "$@" "${system[@]}" \
  --session-dir "$R/home/.omp/sessions" 3<"$view" \
  4< <(for var in "${vars[@]}"; do [ -z "$var" ] || printf '%s\0' --setenv "${var%%=*}" "${var#*=}"; done)
