#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")/.."

readonly built_in_shapes='table blocks prose'
readonly default_operations='change,change-unguarded,row,paragraph,two,list,list-beside,often'
readonly edit_tests='internal/dispatch/api/tests/documents'
readonly history_test='TestFiftyRewritesThroughTheRoute'
readonly out='/work/out'

usage() {
  cat >&2 <<USAGE
usage: edit-time.sh <processor|any> [shapes] [runs] [operations] [profile]
  processor   a part of the processor's model name, such as 8481C, or any for a trial
  shapes      with commas: table, blocks, prose (these three by default), each with -spec for
              the spec of an issue, and then with -no-statistics for a database that has none,
              history for fifty rewrites through the edits route, which are counted and not timed,
              or the name of an archive of stored states in \$RT_INPUTS
  runs        3 by default. An edit counts when the control writes right before and right after it
              are quiet; the run takes up to four more to have that many that count, and else
              prints the row as NOT-JUDGED
  operations  with commas: $default_operations
              (these by default), fresh
  profile     also writes a CPU profile of each run to $out

It fails when a median is over its limit, and exits with 3 when none is and a row is NOT-JUDGED.
The limits are those of the processor 8481C, so on another one a pass or a failure says nothing
about them.
USAGE
}

refuse() {
  echo "edit-time.sh: $1" >&2
  usage
  exit 2
}

is_one_of() {
  [[ " ${2//,/ } " == *" $1 "* ]]
}

is_built_in() {
  local kind=${1%-no-statistics}
  is_one_of "${kind%-spec}" "$built_in_shapes"
}

arguments=("$@")
profile=''
if ((${#arguments[@]} > 1)) && [[ ${arguments[-1]} == profile ]]; then
  profile=$out
  unset 'arguments[-1]'
fi
((${#arguments[@]} >= 1 && ${#arguments[@]} <= 4)) || refuse "it takes one to five arguments, and got $#"
processor=${arguments[0]}
shapes=${arguments[1]:-table,blocks,prose}
runs=${arguments[2]:-3}
operations=${arguments[3]:-$default_operations}

[[ -n $processor ]] || refuse 'the processor is empty'
[[ $runs =~ ^[1-9][0-9]*$ ]] || refuse "the number of runs is '$runs', and it must be 1 or more"
IFS=, read -r -a named_operations <<<"$operations"
for operation in "${named_operations[@]}"; do
  is_one_of "$operation" "$default_operations,fresh" || refuse "it knows no operation '$operation'"
done
[[ -z $profile || -d $profile ]] || refuse "a profile goes to $out, which is no directory here"

tests=()
timed=()
archives=()
IFS=, read -r -a named_shapes <<<"$shapes"
for shape in "${named_shapes[@]}"; do
  if [[ $shape == history ]]; then
    grep -rqs "^func $history_test(" "$edit_tests" || refuse "the shape history needs $history_test, which this checkout has not"
    tests+=("$history_test")
  elif is_built_in "$shape"; then
    timed+=("$shape")
  elif [[ -n ${RT_INPUTS:-} && $shape =~ ^[A-Za-z0-9][A-Za-z0-9._-]*$ && -f $RT_INPUTS/$shape ]]; then
    { is_built_in "${shape%%.*}" || [[ ${shape%%.*} == history ]]; } && refuse "the archive '$shape' has the name of a shape that is built in"
    archives+=("$shape")
    timed+=("${shape%%.*}")
  else
    refuse "it knows no shape '$shape', and \$RT_INPUTS holds no archive of that name"
  fi
done
((${#timed[@]} == 0)) || tests+=('TestEditTimeHold')

model=$(sed -n '/^model name/{s/^[^:]*: *//p;q}' /proc/cpuinfo)
echo "processor = $model"
echo "processors of the machine = $(grep -c '^processor' /proc/cpuinfo)"
if [[ $processor != any && $model != *"$processor"* ]]; then
  echo "edit-time.sh: this processor is no $processor" >&2
  exit 4
fi

if [[ -z ${DISPATCH_TEST_DATABASE_URL:-} ]]; then
  echo 'edit-time.sh: DISPATCH_TEST_DATABASE_URL names no server, and without one the tests skip' >&2
  exit 1
fi
psql "$DISPATCH_TEST_DATABASE_URL" -X -A -t -v ON_ERROR_STOP=1 -c "select name || ' = ' || current_setting(name) from pg_settings
  where name in ('fsync', 'synchronous_commit') order by name"

states=$(mktemp -d)
trap 'rm -rf -- "$states"' EXIT
for archive in "${archives[@]}"; do
  directory="$states/${archive%%.*}"
  mkdir "$directory"
  tar -xf "$RT_INPUTS/$archive" -C "$directory" --transform='s#^.*/##' --wildcards '*.bin'
done

log="$states/edit-time.log"
[[ ! -d $out ]] || log="$out/edit-time.log"
pattern=$(IFS='|'; echo "${tests[*]}")
set +e
EDIT_TIME_SHAPES=$(IFS=,; echo "${timed[*]}") EDIT_TIME_OPERATIONS=$operations EDIT_TIME_RUNS=$runs \
  EDIT_TIME_PROFILE=$profile EDIT_TIME_STATES=$states \
  go test $(scripts/nats-server-stamp.sh) -v -tags testhooks -count=1 -timeout 100m -run "^($pattern)\$" "./$edit_tests/" 2>&1 | tee "$log"
status=${PIPESTATUS[0]}
set -e
unjudged=$(sed -n 's/^ROWS-NOT-JUDGED //p' "$log")
if ((status == 0 && ${unjudged:-0} > 0)); then
  echo "edit-time.sh: no median is over its limit, and $unjudged rows are not judged" >&2
  exit 3
fi
exit "$status"
