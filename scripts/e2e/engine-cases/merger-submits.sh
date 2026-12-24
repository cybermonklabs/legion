#!/usr/bin/env bash
set -Eeuo pipefail

root=$(cd "$(dirname "$0")/../../.." && pwd)
if [[ ${1:-} == --judge ]]; then
  [[ $# == 2 ]] || { echo 'usage: merger-submits.sh --judge OBSERVATION.json' >&2; exit 2; }
  if ! answer=$(jq -ec --arg view judge -f "$root/scripts/e2e/engine-cases/merger-submits.jq" -- "$2"); then
    printf 'UNKNOWN: cannot judge merger observations in %s\n' "$2"
    exit 3
  fi
  jq -r .verdict <<<"$answer"
  exit "$(jq -r .code <<<"$answer")"
fi
exec bash "$root/scripts/e2e/single-node-acceptance.sh" --scenario merger-submits "$@"
