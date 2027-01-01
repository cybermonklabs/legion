#!/usr/bin/env bash
# profile.sh <processor|any> <runs> [the issue whose spec it is, or -]: a CPU profile of edits of the document in $RT_INPUTS/given.md, split by phase
set -euo pipefail
cd "$(dirname "$0")/../packages/envoy"
processor=$1 spec=${3:--}
[[ $spec != - ]] || spec=
model=$(sed -n '/^model name/{s/^[^:]*: *//p;q}' /proc/cpuinfo)
echo "processor = $model"
echo "processors of the machine = $(grep -c '^processor' /proc/cpuinfo)"
[[ $processor == any || $model == *"$processor"* ]] || { echo "profile.sh: this processor is no $processor" >&2; exit 4; }
[[ -f ${RT_INPUTS:?}/given.md ]] || { echo 'profile.sh: no given.md' >&2; exit 2; }
mkdir -p /work/out
EDIT_TIME_GIVEN=$RT_INPUTS/given.md EDIT_TIME_GIVEN_SPEC=$spec EDIT_TIME_PROFILE=/work/out \
  go test $(scripts/nats-server-stamp.sh) -v -tags testhooks -count=1 -timeout 100m -run '^TestTheProfileOfAnEdit$' ./internal/dispatch/api/tests/documents/ 2>&1 | tee /work/out/profile.log
for name in without-words with-words; do
  f=/work/out/$name.pb.gz
  echo "PROFILE-TAGS $name"
  go tool pprof -tags "$f" 2>/dev/null | head -n 20
  for phase in before under after; do
    echo "PROFILE-TOP $name $phase cumulative"
    go tool pprof -top -cum -nodecount=90 -tagfocus="phase=$phase" "$f" 2>/dev/null | cut -c1-230
  done
  echo "PROFILE-TOP $name no-phase cumulative"
  go tool pprof -top -cum -nodecount=40 -tagignore='phase=.*' "$f" 2>/dev/null | cut -c1-230
done
