#!/usr/bin/env bash
# Live daemon cases need the single-node rig's operator session, services and test repository.
# The Dispatch tier needs scratch PostgreSQL and the pinned listener, NATS and test driver.
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
cases=$here/engine-cases

usage() {
  printf '%s\n' 'Usage: engine-cases.sh --list | CASE [ARGS…] | dispatch/CASE | --tier dispatch CASE'
}

if [[ ${1:-} == --help ]]; then
  usage
  exit 0
fi
if [[ $# == 1 && $1 == --list ]]; then
  shopt -s nullglob
  for path in "$cases"/*.sh; do
    name=${path##*/}
    printf '%s\n' "${name%.sh}"
  done
  exit 0
fi

case ${1:-} in
  --tier)
    if [[ $# != 3 || $2 != dispatch ]]; then usage >&2; exit 2; fi
    name=$3
    tier=dispatch
    shift 3
    ;;
  dispatch/*)
    name=${1#dispatch/}
    tier=dispatch
    shift
    ;;
  *)
    if [[ $# == 0 ]]; then usage >&2; exit 2; fi
    name=$1
    tier=daemon
    shift
    ;;
esac
if [[ ! $name =~ ^[a-z0-9]+(-[a-z0-9]+)*$ ]]; then
  usage >&2
  exit 2
fi
if [[ $tier == dispatch ]]; then
  if [[ $# != 0 ]]; then usage >&2; exit 2; fi
  exec bash "$cases/dispatch/engine-contract.sh" "$name"
fi
if [[ ! -f $cases/$name.sh ]]; then
  printf 'Unknown engine case: %s\n' "$name" >&2
  exit 2
fi
exec bash "$cases/$name.sh" "$@"
