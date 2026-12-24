#!/usr/bin/env bash
set -euo pipefail

legion=legion
issue=''
config=''
while [[ $# != 0 ]]; do
  if [[ $# -lt 2 ]]; then printf 'Missing value for %s\n' "$1" >&2; exit 2; fi
  case $1 in
    --source) legion=$2 ;;
    --issue) issue=$2 ;;
    --config) config=$2 ;;
    *) printf 'Unknown argument: %s\n' "$1" >&2; exit 2 ;;
  esac
  shift 2
done
if [[ -d $legion ]]; then legion=$legion/legion; fi
if [[ -z $issue ]]; then
  printf 'UNKNOWN: the mode probe needs an issue key; supply --issue KEY from the rig.\n'
  exit 3
fi
read_state=(state --json)
if [[ -n $config ]]; then read_state+=(--config "$config"); fi
if ! state=$("$legion" "${read_state[@]}"); then
  printf 'UNKNOWN: legion state could not be read.\n'
  exit 3
fi
if ! mode=$(jq -er --arg issue "$issue" '.issues[$issue].mode | select(type == "string" and length > 0)' <<<"$state" 2>/dev/null); then
  printf 'UNKNOWN: legion state did not report the mode of %s.\n' "$issue"
  exit 3
fi
if [[ $mode != a2 ]]; then
  printf 'FAIL: %s has mode %s, expected a2.\n' "$issue" "$mode"
  exit 1
fi
printf 'PASS: %s is in mode a2.\n' "$issue"
