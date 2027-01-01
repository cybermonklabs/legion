# shellcheck shell=bash

result() {
  printf 'approve-check: %s: %s %s\n' "$1" "$2" "$3"
  printf '%s\t%s\t%s\n' "$1" "$2" "$3" >>"$WORK/results.tsv"
  case "$2" in
    FAIL) FAILED=1 ;;
    UNKNOWN) UNKNOWN=1 ;;
  esac
}

stop_unknown() {
  result "$1" UNKNOWN "$2"
  finish
}

finish() {
  if [ "$FAILED" = 1 ]; then exit 1; fi
  if [ "$UNKNOWN" = 1 ]; then exit 3; fi
  echo "approve-check: every step passed; results in $WORK/results.tsv" >&2
  exit 0
}
