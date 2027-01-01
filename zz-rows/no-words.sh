#!/usr/bin/env bash
# parts.sh <processor|any> <runs> [the issue whose spec it is, or -] [short|many|shortest]: times edits of the document in $RT_INPUTS/given.md
set -euo pipefail
cd "$(dirname "$0")/../packages/envoy"
processor=$1 runs=$2 spec=${3:--} short=${4:-}
[[ $spec != - ]] || spec=
model=$(sed -n '/^model name/{s/^[^:]*: *//p;q}' /proc/cpuinfo)
echo "processor = $model"
echo "processors of the machine = $(grep -c '^processor' /proc/cpuinfo)"
[[ $processor == any || $model == *"$processor"* ]] || { echo "parts.sh: this processor is no $processor" >&2; exit 4; }
[[ -f ${RT_INPUTS:?}/given.md ]] || { echo 'parts.sh: no given.md' >&2; exit 2; }
mkdir -p /work/out
export EDIT_TIME_ONLY=spec-920KB
EDIT_TIME_NO_WORDS=1 EDIT_TIME_GIVEN=$RT_INPUTS/given.md EDIT_TIME_GIVEN_SPEC=$spec EDIT_TIME_GIVEN_SHORT=$short EDIT_TIME_RUNS=$runs EDIT_TIME_PROFILE=/work/out \
  go test $(scripts/nats-server-stamp.sh) -v -tags testhooks -count=1 -timeout 150m -run '^TestThePartsOfStoringAVersion$' ./internal/dispatch/api/tests/documents/ 2>&1 | tee /work/out/given.log
echo WITH-WORDS
EDIT_TIME_GIVEN=$RT_INPUTS/given.md EDIT_TIME_GIVEN_SPEC=$spec EDIT_TIME_GIVEN_SHORT=$short EDIT_TIME_RUNS=$runs EDIT_TIME_PROFILE=/work/out \
  go test $(scripts/nats-server-stamp.sh) -v -tags testhooks -count=1 -timeout 150m -run '^TestThePartsOfStoringAVersion$' ./internal/dispatch/api/tests/documents/ 2>&1 | tee /work/out/given-words.log
