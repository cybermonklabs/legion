# shellcheck shell=bash

read_unknown() {
  echo "UNKNOWN: $*"
  exit 2
}

read_require_dispatch() {
  command -v dispatch >/dev/null || read_unknown "no dispatch command is on PATH, so nothing was read"
}

read_dispatch() {
  read_dispatch_quiet "$@"
  printf '%s\n' "$read_out"
}

read_dispatch_quiet() {
  local code=0 errors said
  errors=$(mktemp)
  read_out=$(dispatch "$@" 2>"$errors") || code=$?
  said=$(<"$errors")
  rm -f "$errors"
  if [ "$code" -ne 0 ]; then
    [ -z "$said" ] || [ -z "$read_out" ] || said="$said"$'\n'
    read_unknown "dispatch $* exited $code, so nothing was read: $said$read_out"
  fi
  [ -z "$said" ] || printf '%s\n' "$said" >&2
}
