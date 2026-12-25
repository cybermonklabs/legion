#!/usr/bin/env bash
# test-parts.sh [CASE...]: script tests of the four Jobs of the split (parts.sh, run.sh's phases,
# make-part.sh, judge_control's head report of another Job), in the issue pod with no database.
# run.sh's phase section itself runs in a sandbox: every command it calls that the test does not name
# is a stub that answers 0 (command_not_found_handle), each phase_begin prints a PHASE line, and the
# restore is the test's. JOB_DIR (default the parent) points it at a copy of the scripts, which
# controls.sh breaks.
set -uo pipefail
export PYTHONDONTWRITEBYTECODE=1
JOB=${JOB_DIR:-$(cd "$(dirname "$0")/.." && pwd)}
WORK=$(mktemp -d "${TMPDIR:-/tmp}/parts-tests.XXXXXX")
trap 'rm -rf "$WORK"' EXIT
SHA=$(printf copy | sha256sum | cut -d' ' -f1)
SNAPSHOT="results/INFRA-7290/copies/base-b/run/pod/copy.tar.zst 17 $SHA"
BASE=ccd91893fa34555c182f7d76a900ce083359971d HEAD=f98ad18bfd4b4450651e43e4d316429197eb8cc0
MEASURE=15f1e19d5698a2c012ebb1d3461ba1a8e654def3
# Each part's phases after the restore, as the split and the architect's #6916 part give them.
declare -A WANT_PHASES=(
  [L-V]="readback v1same-base v1same-head boot-read"
  [L-B]="readback forms base-load"
  [L-H]="head-boot forms-head head-load"
  [L-C]="forms-head control-load"
  [L-6916]="readback v1same-base v1same-head"
)

want() { [[ $1 == *"$2"* ]] || { echo "missing: $2"; return 1; }; }

# part_env: the functions parts.sh needs from lib.sh.
part_env() {
  P=IR BUCKET=theorem-build-io
  say() { echo "$P-$*"; }
  fail() { echo "$P-FAILED $*"; exit 1; }
  # shellcheck source=../parts.sh
  source "$JOB/parts.sh"
}

# run_phases DIR: run.sh's phase section in a sandbox under DIR, with the environment's LIMITS_PART,
# LIMITS_PHASES and TEMPLATE_SNAPSHOT; RESTORE (a function body) is the template phase's restore.
# Prints the section's output; each stub call is a CALL line.
run_phases() {
  local dir=$1
  mkdir -p "$dir/in" "$dir/out" "$dir/bin" "$dir/lt" "$dir/src"
  for f in shapes.json writes.json skeletons.json; do echo '{}' > "$dir/in/$f"; done
  echo '{"cohort": ["PRJA-1"], "variants": []}' > "$dir/in/workload.json"
  printf '#!/bin/sh\nexit 0\n' > "$dir/bin/dispatch-base" && chmod +x "$dir/bin/dispatch-base"
  (
    # The stubs set none of the variables the real functions set, so nounset would stop the section.
    set +u
    IN=$dir/in OUT=$dir/out BIN=$dir/bin LOADTEST_ROOT=$dir/lt SRC=$dir/src here=$JOB
    SHAPES=$IN/shapes.json WRITES=$IN/writes.json SKELETONS=$IN/skeletons.json
    FORMS=$IN/forms.json FORMS_HEAD=$IN/forms-head.json DISPATCH_ENV_BASE=$dir/lt/dispatch-base.env
    FAILED_CHECKS=()
    part_env
    phase_begin() { echo "PHASE $1"; PHASE=$1 PHASE_DIR=$OUT/$1; mkdir -p "$PHASE_DIR"; }
    phase_end() { :; }
    verdict() { echo "VERDICT $*"; }
    git() { :; }
    q() { [ "$2" != 'show pg_stat_statements.max' ] || echo 10000; }
    judge_control() { echo "JUDGE head=$1"; }
    copy_restore_template() { eval "${RESTORE:-:}"; }
    v1same_plan() { echo "PLAN $V1SAME_LIST"; }
    v1same_settle() { echo "CALL v1same_settle $1"; V1SAME_SETTLED+="${V1SAME_SETTLED:+; }$1 settled"; }
    command_not_found_handle() { echo "CALL $1"; return 0; }
    # shellcheck disable=SC1090
    source <(sed -n '/^# ---- the phases/,$p' "$JOB/run.sh")
  ) 2> "$dir/stderr"
}

phases_of() { grep '^PHASE ' <<< "$1" | cut -d' ' -f2 | tr '\n' ' ' | sed 's/ $//'; }

case_part_refused() {
  local out
  part_env
  out=$( (LIMITS_PART=L-V LIMITS_PHASES="${LIMITS_PART_PHASES[L-B]}" TEMPLATE_SNAPSHOT=$SNAPSHOT limits_part_check) 2>&1)
  [ $? = 1 ] && want "$out" "LIMITS_PHASES='readback forms base-load' are not L-V's phases 'readback v1same-base v1same-head boot-read'" ||
    { echo "$out"; echo "a Job given another Job's phases ran"; return 1; }
  out=$( (LIMITS_PART=L-V LIMITS_PHASES="${LIMITS_PART_PHASES[L-V]} forms" TEMPLATE_SNAPSHOT=$SNAPSHOT limits_part_check) 2>&1)
  [ $? = 1 ] || { echo "$out"; echo "a Job given one more phase than its part's ran"; return 1; }
  out=$( (LIMITS_PART=L-X LIMITS_PHASES=readback TEMPLATE_SNAPSHOT=$SNAPSHOT limits_part_check) 2>&1)
  [ $? = 1 ] && want "$out" "LIMITS_PART='L-X' is none of" || { echo "$out"; return 1; }
  out=$( (LIMITS_PART=L-H LIMITS_PHASES="${LIMITS_PART_PHASES[L-H]}" TEMPLATE_SNAPSHOT='' limits_part_check) 2>&1)
  [ $? = 1 ] && want "$out" "LIMITS_PART L-H restores the base's copy" || { echo "$out"; return 1; }
  for mode in SNAPSHOT_TEMPLATE STATEMENT_CAPTURE COVERAGE_ONLY HEAD_LOAD_ONLY STOP_AFTER SKIP_V1SAME; do
    out=$( (export "$mode=1"; LIMITS_PART=L-C LIMITS_PHASES="${LIMITS_PART_PHASES[L-C]}" TEMPLATE_SNAPSHOT=$SNAPSHOT limits_part_check) 2>&1)
    [ $? = 1 ] && want "$out" "$mode is set beside it" || { echo "$out"; echo "$mode ran beside a part"; return 1; }
  done
  out=$( (LIMITS_PART=L-6916 LIMITS_PHASES="${LIMITS_PART_PHASES[L-6916]}" TEMPLATE_SNAPSHOT=$SNAPSHOT V1SAME_ROUTES_COMMIT='' limits_part_check) 2>&1)
  [ $? = 1 ] && want "$out" "LIMITS_PART L-6916 reads the frozen head's route list" || { echo "$out"; echo "L-6916 ran with no route list"; return 1; }
}

case_part_names_copy() {
  local out
  part_env
  out=$(LIMITS_PART=L-B LIMITS_PHASES="${LIMITS_PART_PHASES[L-B]}" TEMPLATE_SNAPSHOT=$SNAPSHOT limits_part_check 2>&1) || { echo "$out"; return 1; }
  [ "$out" = "IR-LIMITS-PART L-B copy gs://theorem-build-io/results/INFRA-7290/copies/base-b/run/pod/copy.tar.zst#17 sha256=$SHA; phases builds template writes readback forms base-load" ] ||
    { echo "$out"; return 1; }
  out=$(limits_part_check 2>&1) && [ -z "$out" ] || { echo "$out"; echo "a run of no part printed a part"; return 1; }
}

# The phases each part runs, in order, and today's one Job's beside them; the control build only
# where control-load runs; L-C's judge given no head report; L-6916's route list read from its
# commit and its reads compared by v1same_pair.py, never by issue-reads-v1same compare.
case_phase_sets() {
  local part out want_phases
  part_env
  for part in L-V L-B L-H L-C L-6916; do
    out=$(LIMITS_PART=$part LIMITS_PHASES="${LIMITS_PART_PHASES[$part]}" TEMPLATE_SNAPSHOT=$SNAPSHOT \
      V1SAME_ROUTES_COMMIT="$([ "$part" != L-6916 ] || echo "$MEASURE")" run_phases "$WORK/$part")
    want_phases="builds template writes ${WANT_PHASES[$part]}"
    [ "$(phases_of "$out")" = "$want_phases" ] || { echo "$part ran '$(phases_of "$out")', want '$want_phases'"; return 1; }
    want "$out" "IR-LIMITS-PART $part copy" || { echo "$out" | tail -n 20; return 1; }
    if [ "$part" = L-C ]; then
      want "$out" "CALL build_control_binary" && want "$out" "JUDGE head=-" || { echo "L-C: no control build, or its judge was given a head report"; return 1; }
    elif grep -q '^CALL build_control_binary$' <<< "$out"; then
      echo "$part built the control"
      return 1
    fi
    if [ "$part" = L-6916 ]; then
      want "$out" "IR-V1SAME-ROUTES from $MEASURE" && want "$out" "PLAN $WORK/L-6916/in/v1-same-routes.txt" && want "$out" "VERDICT c-v1-same-6916 FAIL v1same_pair.py exit=1" &&
        ! grep -q '^VERDICT c-v1-same ' <<< "$out" || { echo "$out" | tail -n 20; echo "L-6916 did not read its route list or compared by issue-reads-v1same"; return 1; }
    else
      want "$out" "IR-DONE" && ! grep -q 'IR-V1SAME-ROUTES' <<< "$out" || { echo "$out" | tail -n 20; return 1; }
    fi
  done
  out=$(SKIP_COVERAGE=1 TEMPLATE_SNAPSHOT=$SNAPSHOT run_phases "$WORK/whole")
  [ "$(phases_of "$out")" = "builds template writes head-boot readback forms v1same-base base-load coverage v1same-head boot-read forms-head head-load control-load" ] ||
    { echo "today's one Job ran '$(phases_of "$out")'"; return 1; }
  want "$out" "CALL build_control_binary" && want "$out" "JUDGE head=$WORK/whole/out/head-load/step/issue-reads-report.json" ||
    { echo "today's one Job lost its control build or the head report its judge reads"; return 1; }
}

# A restore whose gate fails stops the Job in its template phase, before any of its part's phases:
# here the real key gate (copy.sh, copy_key_check) on a copy seeded for another base.
case_gate_stops() {
  local part out
  part_env
  for part in L-V L-B L-H L-C L-6916; do
    mkdir -p "$WORK/gate-$part"
    printf '{"base": {"commit": "%s", "binary_sha256": "x"}, "inputs": {}, "workload_first_issue": "PRJA-1", "rng_seed": "20261203"}\n' \
      0000000000000000000000000000000000000b1b > "$WORK/gate-$part/meta.json"
    # shellcheck disable=SC2016
    out=$(LIMITS_PART=$part LIMITS_PHASES="${LIMITS_PART_PHASES[$part]}" TEMPLATE_SNAPSHOT=$SNAPSHOT BASE=$BASE RNG_SEED=20261203 V1SAME_ROUTES_COMMIT=$MEASURE \
      RESTORE='source "$JOB/copy.sh"; copy_key_check '"$WORK/gate-$part/meta.json" run_phases "$WORK/gate-$part")
    [ $? = 1 ] && want "$out" "IR-FAILED the copy's key is not this run's" ||
      { echo "$out" | tail -n 20; echo "$part went on past a failed gate"; return 1; }
    [ "$(phases_of "$out")" = "builds template" ] || { echo "$part began '$(phases_of "$out")' after a failed gate"; return 1; }
  done
}

case_maker() {
  local out part
  part_env
  printf 'shapes.json in/x 1 %s\n' "$SHA" > "$WORK/inputs"
  for part in L-V L-B L-H L-C L-6916; do
    out=$(V1SAME_ROUTES_COMMIT=$MEASURE bash "$JOB/make-part.sh" "$part" "$SNAPSHOT" "$BASE" "$HEAD" "$MEASURE" "$WORK/inputs" "run-$part" 2>&1) || { echo "$out"; return 1; }
    timed='"timed",true'
    [ "$part" != L-6916 ] || timed='null,false'
    [ "$(jq -c --arg phases "${LIMITS_PART_PHASES[$part]}" '.spec.template.spec.containers[0] as $c
      | ($c.env | map({(.name): .value}) | add) as $e
      | [$e.LIMITS_PART, $e.LIMITS_PHASES == $phases, $e.TEMPLATE_SNAPSHOT, $e.RUN_ARGS, $c.resources.requests.cpu, $c.resources.limits.cpu,
         $c.resources.requests.memory, .spec.activeDeadlineSeconds, .spec.template.metadata.labels["infra-7290-freeze"],
         (.spec.template.spec.affinity.podAntiAffinity != null)]' <<< "$out")" = \
      "[\"$part\",true,\"$SNAPSHOT\",\"$BASE\\n$HEAD\\n$MEASURE\",\"16\",\"16\",\"64Gi\",86400,$timed]" ] ||
      { jq -c '.spec.template.spec.containers[0].env' <<< "$out"; echo "$part's Job is not its part's, or lost today's resources"; return 1; }
    [ "$(jq -r '.spec.template.spec.containers[0].env[] | select(.name == "V1SAME_ROUTES_COMMIT") | .value' <<< "$out")" = "$([ "$part" != L-6916 ] || echo "$MEASURE")" ] ||
      { echo "$part: V1SAME_ROUTES_COMMIT is not L-6916's alone"; return 1; }
  done
  out=$(bash "$JOB/make-part.sh" L-6916 "$SNAPSHOT" "$BASE" "$HEAD" "$MEASURE" "$WORK/inputs" r 2>&1)
  [ $? = 2 ] && want "$out" "L-6916 needs V1SAME_ROUTES_COMMIT" || { echo "$out"; return 1; }
  out=$(bash "$JOB/make-part.sh" L-Z "$SNAPSHOT" "$BASE" "$HEAD" "$MEASURE" "$WORK/inputs" r 2>&1)
  [ $? = 2 ] && want "$out" "PART 'L-Z' is none of" || { echo "$out"; return 1; }
  out=$(bash "$JOB/make-part.sh" L-V "x 17 notasha" "$BASE" "$HEAD" "$MEASURE" "$WORK/inputs" r 2>&1)
  [ $? = 2 ] && want "$out" "SNAPSHOT 'x 17 notasha'" || { echo "$out"; return 1; }
}

# bundle_length DIR PAD: make-job.py of the job files' copy DIR with zz-pad, the first PAD bytes of
# $WORK/noise, as its script, so the tar's last member: LENGTH, the bundle's bytes of base64, and
# MADE, whether it made the Job (else its refusal, in REFUSAL).
bundle_length() {
  local out
  head -c "$2" "$WORK/noise" > "$1/zz-pad"
  if out=$(python3 "$1/make-job.py" ceiling "$1/zz-pad" 2>&1); then
    MADE=true LENGTH=$(jq -r '.spec.template.spec.containers[0].env[] | select(.name == "JOB_FILES_BUNDLE") | .value | length' <<< "$out")
  else
    MADE=false REFUSAL=$out LENGTH=$(grep -oE 'make [0-9]+ bytes' <<< "$out" | grep -oE '[0-9]+')
  fi
}

# make-job.py's ceiling, 127 KiB of base64 (JOB_FILES_BUNDLE= and it stay under the kernel's 128 KiB
# for one environment string): a bundle of exactly that length is made, and one of the next length a
# bundle can have is refused with its length. xz pads its stream to 4 bytes, so that length is 8
# bytes of base64 more, not 1. Seeded random bytes as the tar's last member reach both: first near
# the ceiling, then one byte at a time, since a byte more can move the length either way.
case_bundle_ceiling() {
  local dir=$WORK/ceiling target=$((127 * 1024)) pad=0 steps=0 at='' next='' refusal='' REFUSAL=''
  cp -a "$JOB" "$dir" || return 1
  python3 -c 'import random, sys; random.seed(7290); sys.stdout.buffer.write(random.randbytes(65536))' > "$WORK/noise"
  bundle_length "$dir" 0
  [ "$LENGTH" -lt "$target" ] || { echo "the job files alone make $LENGTH bytes of base64"; return 1; }
  while [ "$steps" -lt 8 ] && { [ "$LENGTH" -lt $((target - 32)) ] || [ "$LENGTH" -gt "$target" ]; }; do
    pad=$((pad + (target - LENGTH) * 3 / 4)) steps=$((steps + 1))
    bundle_length "$dir" "$pad"
  done
  while :; do
    [ "$LENGTH" != "$target" ] || at=$MADE
    [ "$LENGTH" != $((target + 8)) ] || next=$MADE refusal=$REFUSAL
    { [ -z "$at" ] || [ -z "$next" ]; } && [ "$steps" -lt 60 ] || break
    pad=$((pad + 1)) steps=$((steps + 1))
    bundle_length "$dir" "$pad"
  done
  [ "$at" = true ] && [ "$next" = false ] && want "$refusal" "the job files make $((target + 8)) bytes of base64, over the 127 KiB one variable takes" ||
    { echo "after $steps bundles: one of $target bytes made: ${at:-never reached}; one of $((target + 8)) made: ${next:-never reached}; $refusal"; return 1; }
}

# judge_control with the head report '-' (L-C) names condition c SKIP and judges the rest.
case_judge_without_head() {
  local out
  # shellcheck disable=SC2016
  eval "$(sed -n '/^judge_control() {/,/^}/p' "$JOB/lib.sh")"
  echo '{"verdicts": [{"check": "p95", "subject": "r", "pass": false, "detail": ""}], "missed": 1, "unreadable_log_lines": 0, "rates": {}}' > "$WORK/control.json"
  echo '{"variants": []}' > "$WORK/workload.json"
  : > "$WORK/dispatch.log"
  out=$(judge_control - "$WORK/control.json" "$WORK/dispatch.log" 1 "$WORK/workload.json" 2>&1)
  want "$out" "SKIP c latency coverage matches head: the head's window is another Job's (L-H)" && want "$out" "PASS b every latency verdict fails" ||
    { echo "$out"; return 1; }
  ! grep -q '^FAIL c ' <<< "$out" || { echo "$out"; return 1; }
  out=$(judge_control "$WORK/no-such-head.json" "$WORK/control.json" "$WORK/dispatch.log" 1 "$WORK/workload.json" 2>&1)
  want "$out" "FAIL c latency coverage matches head: head report unavailable" || { echo "$out"; echo "a missing head report passed"; return 1; }
}

# The control judge counts a split variant's lines under its variant, whichever part each names.
case_judge_counts_parts() {
  local out part
  # shellcheck disable=SC2016
  eval "$(sed -n '/^judge_control() {/,/^}/p' "$JOB/lib.sh")"
  echo '{"verdicts": [{"check": "p95", "subject": "r", "pass": false, "detail": ""}], "missed": 1, "unreadable_log_lines": 0,
    "rates": [{"variant": "v1-issue-read", "lines": 2}], "window_start": "2026-12-03T12:00:00Z", "lines_until": "2026-12-03T12:30:00Z"}' > "$WORK/control.json"
  echo '{"variants": [{"name": "v1-issue-read"}]}' > "$WORK/workload.json"
  for part in present cut; do
    echo "time=2026-12-03T12:01:00.000Z level=INFO msg=\"dispatch: request\" user_agent=loadgen-issue-reads/v1-issue-read.$part status=200 elapsed_ms=1101"
  done > "$WORK/dispatch.log"
  out=$(judge_control - "$WORK/control.json" "$WORK/dispatch.log" 1 "$WORK/workload.json" 2>&1)
  want "$out" "PASS d every selected line delayed and counted: 2 lines across 1 variants" || { echo "$out"; return 1; }
}

# Each side's c-v1-same capture starts after its settle (v1same_settle, given the side), which
# follows the side's reset and comes before the block index wait, the readings and the capture, in
# L-V and L-6916 alike; the c-v1-same verdict names both sides' settles.
case_v1same_settles() {
  local part out side calls verdict
  part_env
  for part in L-V L-6916; do
    out=$(LIMITS_PART=$part LIMITS_PHASES="${LIMITS_PART_PHASES[$part]}" TEMPLATE_SNAPSHOT=$SNAPSHOT \
      V1SAME_ROUTES_COMMIT="$([ "$part" != L-6916 ] || echo "$MEASURE")" run_phases "$WORK/settle-$part")
    for side in base head; do
      calls=$(awk -v p="PHASE v1same-$side" '$0 == p { on = 1; next } /^PHASE / { on = 0 }
        on && /^CALL (reset_on|v1same_settle|wait_store_block_index|v1same_readings_begin|v1same_capture)( |$)/' <<< "$out" | tr '\n' ' ')
      [ "$calls" = "CALL reset_on CALL v1same_settle $side CALL wait_store_block_index CALL v1same_readings_begin CALL v1same_capture " ] ||
        { echo "$part v1same-$side called '$calls'"; return 1; }
    done
    verdict=$(grep '^VERDICT c-v1-same' <<< "$out")
    [[ $verdict == *"; settled before each capture: base settled; head settled" ]] || { echo "$part: $verdict"; return 1; }
  done
}

# The fill window starts with the server: head-load stops the Dispatch of the phase before, starts the
# driver, which waits for a healthy answer, and only then resets, with no kept count settle; the
# settle comes after the fill ends and before the 30-minute window. The stub driver sends its first
# request at once unless it is told to wait, and the stub reset serves once a driver waits.
case_fill_starts_with_server() {
  local out want_order
  export ORDER=$WORK/fill-order
  : > "$ORDER"
  # shellcheck disable=SC2016
  out=$(LIMITS_PART=L-H LIMITS_PHASES="${WANT_PHASES[L-H]}" TEMPLATE_SNAPSHOT=$SNAPSHOT FILL_SECONDS=60 LOADTEST_DISPATCH_HEALTHZ_SECONDS=60 RESTORE='
    order() { [ "$PHASE" != head-load ] || echo "$*" >> "$ORDER"; }
    ordered() { local n=0; until grep -qx "$1" "$ORDER"; do [ "$n" -lt 50 ] || return 1; n=$((n + 1)); sleep 0.1; done; }
    eval "$(sed -n "/^fill_window() {/,/^}/p" "$JOB/run.sh")"
    backlink_count_table() { BACKLINK_COUNT=t; }
    backlink_fill_read() { FILL_ENDED=now; order "fill ended"; }
    stack() {
      case "$1 ${2:-}" in
        "stop dispatch") order "stop dispatch" ;;
        "loadgen issue-reads")
          [[ " $* " != *" -wait-healthy "* ]] || { order "driver waits"; ordered healthy; }
          order "first request"
          until [ -e "$PHASE_DIR/fill/fill-ended" ]; do sleep 0.1; done
          order "driver ends" ;;
      esac
    }
    reset_on() {
      [ "$PHASE" = head-load ] || return 0
      ordered "driver waits" || order "no driver waits"
      order "reset settle=${KEPT_SETTLE_AT_RESET:-1}"
      : > "$3"
      order healthy
      ordered "first request"
    }
    kept_settle_dispatch() { order "settle $1"; }
    load_window() { order "load window"; }
    TARGETS=$IN/targets.json
    echo "{}" > "$BIN/envoy-dispatch.json"; echo "{}" > "$TARGETS"; echo "{}" > "$FORMS_HEAD"' run_phases "$WORK/fill")
  want_order='stop dispatch,driver waits,reset settle=0,healthy,first request,fill ended,driver ends,settle head-after-fill,load window'
  [ "$(paste -sd, "$ORDER")" = "$want_order" ] ||
    { echo "$out" | tail -n 20; tail -n 5 "$WORK/fill/stderr"; echo "the order was '$(paste -sd, "$ORDER")', want '$want_order'"; return 1; }
}

CASES=(part_refused part_names_copy phase_sets gate_stops maker bundle_ceiling judge_without_head judge_counts_parts v1same_settles fill_starts_with_server)
[ "$#" = 0 ] || CASES=("$@")
failed=0
for c in "${CASES[@]}"; do
  if ("case_$c") > "$WORK/$c.log" 2>&1; then
    echo "PASS $c"
  else
    echo "FAIL $c"
    tail -n 25 "$WORK/$c.log" | sed 's/^/  | /'
    failed=1
  fi
done
exit "$failed"
