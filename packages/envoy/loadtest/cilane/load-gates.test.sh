#!/usr/bin/env bash
# load-gates.test.sh, TestLoadGatesEveryLaneClassAt10x: load.sh gates each lane class of
# rates-w1c.json's 10x phase, workflow_job and workflow_run, on every delivery answered 2xx
# (<kind>-taken, common.sh's kind_taken) and on its whole schedule sent (<class>-issued,
# class_issued), on CHECK lines whatever the phase's report_only: the schema lets report_only name
# no-5xx and schedule alone, and the 10x phase names both. The controls: a class of which 99 of 100
# deliveries were answered non-2xx fails <kind>-taken, a class one send short of its schedule fails
# <class>-issued, and the phase's own schedule check is an INFO line, so the reading of report_only
# can see a name it holds. Runs anywhere bash and jq run, in a directory of its own; exits 1 on any
# wrong answer.
set -u
here=$(dirname "$0")
root=$(mktemp -d "${TMPDIR:-/tmp}/cilane-gates.XXXXXX")
trap 'rm -rf -- "$root"' EXIT
export OUT=$root/out DATA=$root/data BIN=$root/bin TOOLS=$root/tools
# shellcheck source=common.sh
source "$here/common.sh"
own_outputs gates || exit 1
RATES=$here/rates-w1c.json
failed=0
judge() {
  if [ "$2" = "$3" ]; then
    echo "CHECK $1: PASS"
  else
    echo "CHECK $1: FAIL (got $2, want $3)"
    failed=1
  fi
}

judge report-only-may-name-no-5xx-and-schedule-alone \
  "$(jq -c '."$defs".phase.properties.report_only.items.enum' "$here/rates.schema.json")" '["no-5xx","schedule"]'
p=$(r '[.phases[].name] | index("10x")')
judge the-rates-file-has-a-10x-phase "$([ "$p" != null ]; echo $?)" 0
judge the-10x-lane-classes \
  "$(r -c --argjson p "$p" '[.phases[$p].classes[] | select(.lane != false) | .name]')" '["workflow_job","workflow_run"]'

# verify KIND ANSWERED: a cilanehub verify report of 100 deliveries of KIND, ANSWERED of them 2xx.
verify() { jq -n --arg k "$1" --argjson a "$2" '{kinds: {($k): {distinct_ids: 100, answered_2xx: $a, not_2xx: (100 - $a)}}}' > "$DATA/$1-$2.json"; }
# replay CLASS ISSUED: a cilanehub replay table of CLASS, ISSUED of its 100 scheduled sends issued.
replay() { printf 'class\trequested/s\tscheduled\tissued\tmissed\tachieved/s\n%s\t10\t100\t%s\t%s\t10\n' "$1" "$2" "$((100 - $2))" > "$DATA/$1-$2.txt"; }
# line PHASE NAME RESULT: the kind, the name and the verdict of the line gate writes.
line() { gate "$1" "$2" "$3" detail | awk '{print $1, $2, $3}'; }

name=$(r --argjson p "$p" '.phases[$p].name')
for class in $(r --argjson p "$p" '.phases[$p].classes[] | select(.lane != false) | .name'); do
  event=$(r --argjson p "$p" --arg c "$class" '.phases[$p].classes[] | select(.name == $c) | .event')
  verify "$event" 100
  verify "$event" 1
  replay "$class" 100
  replay "$class" 99
  judge "$class-answered-2xx-passes" "$(line "$p" "$event-taken" "$(kind_taken "$DATA/$event-100.json" "$event"; echo $?)")" "CHECK $name-$event-taken: PASS"
  judge "$class-control-99-of-100-non-2xx-fails-answered-2xx" "$(line "$p" "$event-taken" "$(kind_taken "$DATA/$event-1.json" "$event"; echo $?)")" "CHECK $name-$event-taken: FAIL"
  judge "$class-schedule-sent-passes" "$(line "$p" "$class-issued" "$(class_issued "$DATA/$class-100.txt" "$class" > /dev/null; echo $?)")" "CHECK $name-$class-issued: PASS"
  judge "$class-control-one-send-short-fails-schedule-sent" "$(line "$p" "$class-issued" "$(class_issued "$DATA/$class-99.txt" "$class" > /dev/null; echo $?)")" "CHECK $name-$class-issued: FAIL"
done
judge control-report-only-makes-schedule-an-info-line "$(line "$p" schedule 1)" "INFO $name-schedule: FAIL"
exit "$failed"
