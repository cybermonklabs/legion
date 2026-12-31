# shellcheck shell=bash
# shellcheck disable=SC2154

part_run_state() {

local got other=77777777-8888-9999-aaaa-bbbbbbbbbbbb log=$fake/runner/work/steps/shape/run.log
reset_fake
FAKE_WORDS=''
# shellcheck disable=SC2016
got=$(swap_unit state '
  jq ".cloudsql.instance = \"example-scratch-own7-ab12c\"" "$STATE" >"$STATE.new" && mv -- "$STATE.new" "$STATE"
  said=()
  took() { said+=("$1:$(run_word resume yield || echo none)"); }
  begin_step shape && begin_step shape && took unasked
  fake-word own7 yield "'"$other"'" 1; took other-job
  fake-word own7 yield "$own_uid" 1 ", {\"apiVersion\": \"v1\", \"kind\": \"Pod\", \"name\": \"own7\", \"uid\": \"$own_uid\"}"; took two-owners
  fake-word own7 yield "$own_uid" 1; took sent
  fake-word own7 resume "$own_uid" 1; took both
  begin_step prewarm-restart && took next-question
  fake-word own7 yield "$own_uid" 2; took answered
  printf "%s\n" "${said[*]}"')
[ "$got" = "unasked:none other-job:none two-owners:none sent:yield both:resume next-question:none answered:yield" ] ||
  fail "a run did not take exactly the words that its own Job was sent for its open question: $got"
jq -se '. == [{question: 1, step: "shape", instance: "example-scratch-own7-ab12c"}, {question: 2, step: "prewarm-restart", instance: "example-scratch-own7-ab12c"}]' "$fake/run-states" >/dev/null ||
  fail "each new step does not raise the question of the run's state once: $(cat "$fake/run-states")"

reset_fake
# shellcheck disable=SC2016
got=$(swap_unit forged '
  begin_step shape
  printf "%s\n" "{\"question\": 900, \"step\": \"prewarm-stop\", \"paused_since\": \"2026-12-22T10:00:00Z\"}" >"$FAKE_DIR/run-state.json"
  fake-word own7 yield "$own_uid" 900
  echo "$(run_word yield || echo none)"
  begin_step prewarm-restart')
[[ $got == none* ]] && jq -e '. == {question: 2, step: "prewarm-restart"}' "$fake/run-state.json" >/dev/null ||
  fail "a state that another hand wrote on the Job reached the run, or stands after its next step: $got, $(cat "$fake/run-state.json")"

# shellcheck disable=SC2016
got=$(swap_unit refused '
  FAKE_ANNOTATE_FAIL=1 begin_step shape 2>/dev/null; printf "%s," "$?"
  (unset JOB_UID; begin_step shape 2>/dev/null); printf "%s," "$?"
  RUN_NAME=""; begin_step shape; printf "%s," "$?"
  ls "$RUN_DIR" | grep -c "^run-state.json$" || :' | tr -d '\n')
[[ $got == 1,1,0,* ]] || fail "a step whose state did not reach the Job, or a run with no JOB_UID, went on, or a run with no name of its own stopped: $got"

reset_fake
# shellcheck disable=SC2016
got=$(swap_unit warmup '
  log=$FAKE_DIR/runner/work/steps/shape/run.log end=$FAKE_DIR/runner/work/steps/shape/warmup-done
  REPLAY_WARMUP_END_FILE=/work/steps/shape/warmup-done
  said=()
  look() { run_warmup; said+=("$1:$(jq -r "[.question, .warmup_started_at, .warmup_ended_at, .warmup_ended_by] | map(. // \"-\") | join(\",\")" "$RUN_DIR/run-state.json"),$(stat -c %Y "$end" 2>/dev/null || echo none)"); }
  begin_step shape
  look no-log
  echo "2026/12/22 10:00:00.125000 loadgen run: warm-up: 30m0s to 2h0m0s, ending at the first look for /work/steps/shape/warmup-done, every 10s from its minimum on, that finds it" >"$log"
  look started
  fake-word own7 warmup-end "$own_uid" 1; look old-word
  fake-word own7 warmup-end "$own_uid" 2; run_warmup
  touch -d @1000 "$end"; look word
  echo "2026/12/22 11:40:00.000000 loadgen run: window 2026-12-22T10:40:00Z to 2026-12-22T11:40:00Z: the warm-up ended after 40m0s, by its file" >>"$log"
  look ended
  look again
  printf "%s\n" "${said[*]}"')
[ "$got" = "no-log:1,-,-,-,none started:2,2026-12-22T10:00:00.125000Z,-,-,none old-word:2,2026-12-22T10:00:00.125000Z,-,-,none word:2,2026-12-22T10:00:00.125000Z,-,-,1000 ended:2,2026-12-22T10:00:00.125000Z,2026-12-22T10:40:00Z,file,1000 again:2,2026-12-22T10:00:00.125000Z,2026-12-22T10:40:00Z,file,1000" ] ||
  fail "the measured step's warm-up is not in the run's state, or its end file was not made once at the campaign's word: $got"
[ "$(wc -l <"$fake/run-states")" = 3 ] || fail "the warm-up wrote the run's state more than at its start and at its end: $(cat "$fake/run-states")"
pass "a run keeps its state on its own Job, a new question for each step, takes the campaign's words for its open question alone and from its own Job's owner alone, and writes over a state that another hand wrote; its measured warm-up's start and end are there, and the word warmup-end makes the end file once"
}
