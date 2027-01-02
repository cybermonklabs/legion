#!/usr/bin/env bash
set -euo pipefail
program=${1:?usage: onemachine-build.test.sh <the test program with the tag onemachine>}
want=TestTheOneMachineSetup

listed=$(GO_TEST_WRAP=0 "./$program" -test.list "^$want\$")
if [[ $listed != "$want" ]]; then
  printf 'The test program with the tag onemachine lists %s, want %s\n' "${listed:-no test}" "$want" >&2
  exit 1
fi
