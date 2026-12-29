#!/usr/bin/env bash
set -euo pipefail

if [[ $# -lt 3 || $2 != -test.run || -z $3 ]]; then
  printf 'notice-delivery replay: missing the tagged test selector\n' >&2
  exit 2
fi

exec "${TEST_SRCDIR:?}/_main/tests/models/notice_delivery_required_cases.sh" "$1" "${@:4}"
