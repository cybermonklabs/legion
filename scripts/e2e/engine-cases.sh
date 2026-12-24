#!/usr/bin/env bash
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
cases=$here/engine-cases

usage() {
  printf '%s\n' 'Usage: engine-cases.sh --list | CASE [ARGS…] | dispatch/CASE [ARGS…]'
}

case ${1:-} in
  --help)
    usage
    exit 0
    ;;
  --list)
    if [[ $# != 1 ]]; then usage >&2; exit 2; fi
    shopt -s nullglob
    for path in "$cases"/*.sh "$cases"/dispatch/*.sh; do
      name=${path#"$cases"/}
      printf '%s\n' "${name%.sh}"
    done
    exit 0
    ;;
esac
if [[ $# == 0 ]]; then usage >&2; exit 2; fi
name=$1
shift
if [[ ! $name =~ ^(dispatch/)?[a-z0-9]+(-[a-z0-9]+)*$ ]]; then
  usage >&2
  exit 2
fi
if [[ ! -f $cases/$name.sh ]]; then
  printf 'Unknown engine case: %s\n' "$name" >&2
  exit 2
fi
exec bash "$cases/$name.sh" "$@"
