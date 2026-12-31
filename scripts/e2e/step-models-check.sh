#!/usr/bin/env bash


set -euo pipefail

usage="usage: scripts/e2e/step-models-check.sh --issue <KEY> [--issue <KEY> …] --daemon-log <file> --agents <file> [--observations <file> --receipts <file> --workflow <KEY> <file> … --events <KEY> <file> … --verdicts <file>] [--lower-one]"
case ${BASH_SOURCE[0]} in */*) here=${BASH_SOURCE[0]%/*} ;; *) here=. ;; esac
# shellcheck source-path=SCRIPTDIR source=lib/dispatch-read.sh
. "$here/lib/dispatch-read.sh"

read_unknown() {
  echo "UNKNOWN: $*"
  echo "c-real: UNKNOWN"
  echo "live-at-both-reads: UNKNOWN"
  exit 2
}
refuse_usage() {
  echo "$usage" >&2
  read_unknown "$1"
}

issues=()
daemon_log=
agents=
native=()
lower_one=()
while [ "$#" -gt 0 ]; do
  case $1 in
    --issue)
      [ "$#" -ge 2 ] && [[ $2 =~ ^[A-Z][A-Z0-9]*-[0-9]+$ ]] || refuse_usage "--issue takes the key of one issue, such as LEGION-1"
      for seen in ${issues[@]+"${issues[@]}"}; do
        [ "$seen" != "$2" ] || refuse_usage "--issue $2 is given twice"
      done
      issues+=("$2")
      shift 2
      ;;
    --daemon-log | --agents)
      [ "$#" -ge 2 ] && [ -n "$2" ] || refuse_usage "$1 takes the path of a file"
      if [ "$1" = --daemon-log ]; then daemon_log=$2; else agents=$2; fi
      shift 2
      ;;
    --observations | --receipts | --verdicts)
      [ "$#" -ge 2 ] && [ -n "$2" ] || refuse_usage "$1 takes the path of a file"
      native+=("$1" "$2")
      shift 2
      ;;
    --workflow | --events)
      [ "$#" -ge 3 ] && [ -n "$2" ] && [ -n "$3" ] || refuse_usage "$1 takes an issue key and the path of a file"
      native+=("$1" "$2" "$3")
      shift 3
      ;;
    --lower-one)
      lower_one=(--lower-one)
      shift
      ;;
    *) refuse_usage "it takes no argument $1" ;;
  esac
done
[ "${#issues[@]}" -gt 0 ] && [ -n "$daemon_log" ] && [ -n "$agents" ] ||
  refuse_usage "it needs at least one --issue, a --daemon-log and an --agents"

read_require_dispatch
command -v bun >/dev/null || read_unknown "no bun command is on PATH, which runs lib/step-models-check.ts"
answers=$(mktemp -d)
trap 'rm -rf "$answers"' EXIT
steps=()
for issue in "${issues[@]}"; do
  read_dispatch steps --issue "$issue"
  printf '%s\n' "$read_out" >"$answers/$issue.txt"
  steps+=(--steps "$issue" "$answers/$issue.txt")
done

code=0
judged=$(bun "$here/lib/step-models-check.ts" "${steps[@]}" --daemon-log "$daemon_log" --agents "$agents" ${native[@]+"${native[@]}"} ${lower_one[@]+"${lower_one[@]}"}) || code=$?
printf '%s\n' "$judged"
case $code:${judged##*$'\n'} in
  [012]:"live-at-both-reads: "*) exit "$code" ;;
esac
read_unknown "lib/step-models-check.ts exited $code and printed no verdict"
