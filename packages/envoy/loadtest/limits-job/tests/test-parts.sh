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
    IN=$dir/in OUT=$dir/out BIN=$dir/bin LOADTEST_ROOT=$dir/lt SRC=$dir/src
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
# where control-load runs; L-C's judge given no head report.
case_phase_sets() {
  local part out want_phases
  part_env
  for part in L-V L-B L-H L-C; do
    out=$(LIMITS_PART=$part LIMITS_PHASES="${LIMITS_PART_PHASES[$part]}" TEMPLATE_SNAPSHOT=$SNAPSHOT run_phases "$WORK/$part")
    want_phases="builds template writes ${LIMITS_PART_PHASES[$part]}"
    [ "$(phases_of "$out")" = "$want_phases" ] || { echo "$part ran '$(phases_of "$out")', want '$want_phases'"; return 1; }
    want "$out" "IR-LIMITS-PART $part copy" && want "$out" "IR-DONE" || { echo "$out" | tail -n 20; return 1; }
    if [ "$part" = L-C ]; then
      want "$out" "CALL build_control_binary" && want "$out" "JUDGE head=-" || { echo "L-C: no control build, or its judge was given a head report"; return 1; }
    elif grep -q '^CALL build_control_binary$' <<< "$out"; then
      echo "$part built the control"
      return 1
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
  for part in L-V L-B L-H L-C; do
    mkdir -p "$WORK/gate-$part"
    printf '{"base": {"commit": "%s", "binary_sha256": "x"}, "inputs": {}, "workload_first_issue": "PRJA-1", "rng_seed": "20261203"}\n' \
      0000000000000000000000000000000000000b1b > "$WORK/gate-$part/meta.json"
    # shellcheck disable=SC2016
    out=$(LIMITS_PART=$part LIMITS_PHASES="${LIMITS_PART_PHASES[$part]}" TEMPLATE_SNAPSHOT=$SNAPSHOT BASE=$BASE RNG_SEED=20261203 \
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
  for part in L-V L-B L-H L-C; do
    out=$(bash "$JOB/make-part.sh" "$part" "$SNAPSHOT" "$BASE" "$HEAD" "$MEASURE" "$WORK/inputs" "run-$part" 2>&1) || { echo "$out"; return 1; }
    [ "$(jq -c --arg phases "${LIMITS_PART_PHASES[$part]}" '.spec.template.spec.containers[0] as $c
      | ($c.env | map({(.name): .value}) | add) as $e
      | [$e.LIMITS_PART, $e.LIMITS_PHASES == $phases, $e.TEMPLATE_SNAPSHOT, $e.RUN_ARGS, $c.resources.requests.cpu, $c.resources.limits.cpu,
         $c.resources.requests.memory, .spec.activeDeadlineSeconds, .spec.template.metadata.labels["infra-7290-freeze"],
         (.spec.template.spec.affinity.podAntiAffinity != null)]' <<< "$out")" = \
      "[\"$part\",true,\"$SNAPSHOT\",\"$BASE\\n$HEAD\\n$MEASURE\",\"16\",\"16\",\"64Gi\",86400,\"timed\",true]" ] ||
      { jq -c '.spec.template.spec.containers[0].env' <<< "$out"; echo "$part's Job is not its part's, or lost today's resources"; return 1; }
  done
  out=$(bash "$JOB/make-part.sh" L-Z "$SNAPSHOT" "$BASE" "$HEAD" "$MEASURE" "$WORK/inputs" r 2>&1)
  [ $? = 2 ] && want "$out" "PART 'L-Z' is none of" || { echo "$out"; return 1; }
  out=$(bash "$JOB/make-part.sh" L-V "x 17 notasha" "$BASE" "$HEAD" "$MEASURE" "$WORK/inputs" r 2>&1)
  [ $? = 2 ] && want "$out" "SNAPSHOT 'x 17 notasha'" || { echo "$out"; return 1; }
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

CASES=(part_refused part_names_copy phase_sets gate_stops maker judge_without_head)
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
