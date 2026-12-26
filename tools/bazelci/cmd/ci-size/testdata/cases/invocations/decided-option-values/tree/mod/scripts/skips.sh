#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")/.."

usage() {
  echo "skips.sh: $1" >&2
  exit 1
}

vars=()
race=()
skip=()
timeout=""
packages=()
while [ $# -gt 0 ]; do
  case "$1" in
    --var)
      [[ "${2:-}" =~ ^[A-Za-z_][A-Za-z0-9_]*$ ]] || usage "--var needs a variable name, not \"${2:-}\""
      vars+=("$2")
      shift 2
      ;;
    --race)
      race=(-race)
      shift
      ;;
    --timeout)
      [ -n "${2:-}" ] || usage "--timeout needs a duration"
      timeout="$2"
      shift 2
      ;;
    --skip)
      [ -n "${2:-}" ] || usage "--skip needs a go test -skip pattern"
      skip=(-skip "$2")
      shift 2
      ;;
    ./*) packages+=("$1"); shift ;;
    *) usage "unknown argument $1" ;;
  esac
done
go test -json -count=1 "${race[@]}" "${skip[@]}" -timeout "${timeout:-${GO_TEST_TIMEOUT:-15m}}" "${packages[@]}"
