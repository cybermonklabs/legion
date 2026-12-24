#!/usr/bin/env bash
set -uo pipefail

if [ "$#" -ne 4 ]; then
  echo "usage: edited-migrations-step.sh <edited-migrations> <base state> <release-order> <previous release state>" >&2
  exit 2
fi
status=0
"$1" --base-state "$2" || status=$?
release=0
"$3" --previous-release-state "$4" || release=$?
[ "$status" -ne 0 ] || status=$release
exit "$status"
