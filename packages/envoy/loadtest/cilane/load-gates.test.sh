#!/usr/bin/env bash
# load-gates.test.sh, TestLoadGatesEveryLaneClassAt10x: load.sh's verdicts on a phase (common.sh's
# judge_phase, which load.sh calls once a phase after cilanehub verify) gate each lane class of
# rates-w1c.json's 10x phase on every delivery answered 2xx, on CHECK lines whatever the phase's
# report_only names: the schema lets report_only name no-5xx and schedule alone, and the 10x phase
# names both. judge_phase reads crafted verify, replay and stats files: with 99 of 100 deliveries of
# each lane kind answered non-2xx and every send issued, the phase fails <kind>-taken for
# workflow_job and workflow_run; the control, with every lane delivery 2xx and the corpus answered
# 503, fails nothing and reports no-5xx on an INFO line. Runs anywhere bash and jq run, in a
# directory of its own; exits 1 on any wrong answer.
set -u
here=$(dirname "$0")
root=$(mktemp -d "${TMPDIR:-/tmp}/cilane-gates.XXXXXX")
trap 'rm -rf -- "$root"' EXIT
export OUT=$root/out DATA=$root/data BIN=$root/bin TOOLS=$root/tools
# shellcheck source=common.sh
source "$here/common.sh"
own_outputs gates || exit 1
export RATES=$here/rates-w1c.json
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
judge load-sh-judges-each-phase-with-judge_phase \
  "$(grep -c '^  judge_phase "\$p" "\$v" "\$replay" "\$stats" "\$rc"$' "$here/load.sh")" 1
p=$(r '[.phases[].name] | index("10x")')
judge the-rates-file-has-a-10x-phase "$([ "$p" != null ] && echo yes)" yes

# phase ANSWERED CORPUS: crafted cilanehub files of the 10x phase in $DATA/<ANSWERED>-<CORPUS>.*:
# 100 deliveries of each lane kind, ANSWERED of them 2xx, each stored once; every class issued its
# 100 sends; the corpus answered CORPUS.
phase() {
  local base=$DATA/$1-$2
  jq -n --argjson a "$1" '
    {kinds: ({workflow_job: 0, workflow_run: 0} | with_entries(.value = {verdict: "PASS", github_lane: "PASS",
      distinct_ids: 100, answered_2xx: $a, not_2xx: (100 - $a), msgs: $a, flood_msgs: 0, bytes: 1})),
     stream: {read: (2 * $a), stored_id_not_sent: 0, stored_id_not_a_delivery: 0, ids_stored_more_than_once: 0,
      first_seq: 1, last_seq: (2 * $a), msgs: (2 * $a), bytes: 2, max_bytes: 384393281536}}' > "$base.json"
  : > "$base.txt"
  {
    printf 'class\trequested/s\tscheduled\tissued\tmissed\tachieved/s\n'
    for class in corpus workflow_job workflow_run check_run check_suite; do printf '%s\t10\t100\t100\t0\t10\n' "$class"; done
  } > "$base-replay.txt"
  {
    printf 'status: corpus push %s 10\n' "$2"
    printf 'status: workflow_job workflow_job 200 %s\n' "$1"
    [ "$1" = 100 ] || printf 'status: workflow_job workflow_job 503 %s\n' "$((100 - $1))"
    printf 'status: workflow_run workflow_run 200 %s\n' "$1"
    [ "$1" = 100 ] || printf 'status: workflow_run workflow_run 503 %s\n' "$((100 - $1))"
  } > "$base-stats.txt"
}
# verdicts ANSWERED CORPUS RC: judge_phase's lines on the crafted files, then FAILED=<count>.
verdicts() {
  local base=$DATA/$1-$2
  (
    judge_phase "$p" "$base.json" "$base-replay.txt" "$base-stats.txt" "$3"
    echo "FAILED=$FAILED"
  )
}
has() { grep -qxF "$2" <<< "$1" && echo yes; }

phase 1 200
out=$(verdicts 1 200 1)
echo "$out" | awk '/^(CHECK|INFO) /{print $1, $2, $3}' | sed 's/^/  /'
judge 99-of-100-non-2xx-fails-the-phase "$(grep -q '^FAILED=[1-9]' <<< "$out" && echo yes)" yes
judge 99-of-100-non-2xx-fails-workflow_job-taken "$(has "$(awk '{print $1, $2, $3}' <<< "$out")" 'CHECK 10x-workflow_job-taken: FAIL')" yes
judge 99-of-100-non-2xx-fails-workflow_run-taken "$(has "$(awk '{print $1, $2, $3}' <<< "$out")" 'CHECK 10x-workflow_run-taken: FAIL')" yes
judge the-10x-lane-kinds-judged "$(grep -oE '^CHECK 10x-[a-z_]+-taken:' <<< "$out" | sort | tr '\n' ' ')" 'CHECK 10x-workflow_job-taken: CHECK 10x-workflow_run-taken: '
judge the-10x-lane-classes-issued "$(grep -oE '^CHECK 10x-[a-z_]+-issued: PASS' <<< "$out" | sort | tr '\n' ' ')" 'CHECK 10x-workflow_job-issued: PASS CHECK 10x-workflow_run-issued: PASS '

phase 100 503
out=$(verdicts 100 503 1)
echo "$out" | awk '/^(CHECK|INFO) /{print $1, $2, $3}' | sed 's/^/  /'
judge control-every-lane-delivery-2xx-fails-nothing "$(grep -x 'FAILED=[0-9]*' <<< "$out")" FAILED=0
judge control-corpus-503-is-an-info-no-5xx-fail "$(has "$(awk '{print $1, $2, $3}' <<< "$out")" 'INFO 10x-no-5xx: FAIL')" yes
judge control-lane-kinds-taken "$(grep -cE '^CHECK 10x-workflow_(job|run)-taken: PASS' <<< "$out")" 2
exit "$failed"
