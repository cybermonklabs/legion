#!/usr/bin/env bash
# Shared build route of the index upkeep's proofs. Run only in a builds Job.
#   rebuild      cf-rebuild's cases (--case a..q or all) against servers built from the head, after the
#                mutation controls of the cases' judgements, then the wrong builds of those cases.
#   cycle-copy   cf-cycle-copy: the server's own cycle on the production-shaped copy under its writer,
#                then the same run with its wrong build and with main's server (--base-commit), the
#                two controls, and with the wrong build cleanup-first, a measurement.
#   copy-inputs  the copy's inputs alone: the copy built in a migrated database and its writer's rates.
set -euo pipefail

mode=${1:?usage: index-upkeep.sh rebuild|cycle-copy|copy-inputs --output <absolute directory> ...}
shift
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)
output=''
which=all
live_rows=''
pgvector_version=''
cycle_limit=''
# control_cycle_limit is the limit each cycle-copy control's cycle is judged within: main's server
# waits that limit and 30 minutes more for a first statement that must never come, and the wrong
# build that leaves out the smallest graph has that long to rebuild the others and run its cleanup.
# A control needs no head's limit: a limit well past what the per-kind graphs' rebuilds take still
# lets a correct server pass, which is what keeps the control meaningful, while a wrong build fails
# it within the hour instead of within the head's hours.
control_cycle_limit=30m
mix=today
scale=1.0
build_workers=''
build_memory=''
base=''
usage='usage: --output <absolute directory> [--case a..q|all] [--live-rows <count> --pgvector-version <x.y.z> [--cycle-limit <duration> --base-commit <full40hex>] [--mix today|post6816] [--scale <n>] [--build-workers <n>] [--build-memory <size>]]'
while [ "$#" -gt 0 ]; do
  case "$1" in
    --output) output=${2:?--output needs an absolute directory}; shift 2 ;;
    --case) which=${2:?--case needs a..q or all}; shift 2 ;;
    --live-rows) live_rows=${2:?--live-rows needs a count}; shift 2 ;;
    --pgvector-version) pgvector_version=${2:?--pgvector-version needs a version}; shift 2 ;;
    --cycle-limit) cycle_limit=${2:?--cycle-limit needs a duration}; shift 2 ;;
    --control-cycle-limit) control_cycle_limit=${2:?--control-cycle-limit needs a duration}; shift 2 ;;
    --mix) mix=${2:?--mix needs today or post6816}; shift 2 ;;
    --scale) scale=${2:?--scale needs a number}; shift 2 ;;
    --build-workers) build_workers=${2:?--build-workers needs a count}; shift 2 ;;
    --build-memory) build_memory=${2:?--build-memory needs a PostgreSQL size}; shift 2 ;;
    --base-commit) base=${2:?--base-commit needs a full commit}; shift 2 ;;
    *) echo "$usage" >&2; exit 2 ;;
  esac
done
[[ "$output" = /* ]] || { echo '--output must be absolute' >&2; exit 2; }
case "$mode" in
  rebuild)
    [[ "$which" =~ ^([a-q]|all)$ ]] || { echo '--case must be a..q or all' >&2; exit 2; } ;;
  cycle-copy | copy-inputs)
    [[ "$live_rows" =~ ^[1-9][0-9]*$ ]] || { echo '--live-rows must be a positive count' >&2; exit 2; }
    [[ "$pgvector_version" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || { echo '--pgvector-version is required, as x.y.z' >&2; exit 2; }
    [[ "$mix" =~ ^(today|post6816)$ ]] || { echo '--mix must be today or post6816' >&2; exit 2; }
    if [ "$mode" = cycle-copy ] && [ -z "$cycle_limit" ]; then
      echo '--cycle-limit is required for cycle-copy, with no default' >&2
      exit 2
    fi
    if [ "$mode" = cycle-copy ] && ! [[ "$base" =~ ^[0-9a-f]{40}$ ]]; then
      echo '--base-commit must be a recorded full 40-hex main commit for cycle-copy' >&2
      exit 2
    fi
    python3 -c 'import numpy, psycopg2' 2>/dev/null ||
      { echo 'the copy harness needs a python3 that imports numpy and psycopg2 (lib/index-upkeep.md shows the uv route)' >&2; exit 2; } ;;
  *) echo 'mode must be rebuild, cycle-copy or copy-inputs' >&2; exit 2 ;;
esac
: "${TMPDIR:?set TMPDIR to disk-backed builds scratch}"
# shellcheck source-path=SCRIPTDIR source=loopback-dsn.sh
. "$root/scripts/e2e/lib/loopback-dsn.sh"
# shellcheck source-path=SCRIPTDIR source=proof-stages.sh
. "$root/scripts/e2e/lib/proof-stages.sh"
unset PGHOSTADDR PGSERVICE PGSERVICEFILE
db_host=''
if ! require_loopback_env db_host DATABASE_URL "this run creates and drops scratch databases there"; then
  printf '%s\n' "$db_host" >&2
  exit 2
fi
mkdir -p "$output"
if [ -n "$(find "$output" -mindepth 1 -maxdepth 1 -print -quit)" ]; then
  echo '--output must be empty; earlier evidence is not reused' >&2
  exit 2
fi
work=$(mktemp -d "$TMPDIR/index-upkeep.XXXXXXXX")

trap 'cleanup "$?"' EXIT
mkdir -p "$output/bin" "$output/builds" "$output/stages" "$work/go-cache" "$work/go-mod"
export GOCACHE="$work/go-cache" GOMODCACHE="$work/go-mod" GOTMPDIR="$work"
# Never inherit a production Dispatch, NATS or cloud identity into the proof processes. The Go
# driver constructs each child's entire environment and checks the parsed PostgreSQL hosts.
head=$(git -C "$root" rev-parse HEAD)
printf 'head=%s\nmode=%s\ncase=%s\npgvector_version=%s\n' "$head" "$mode" "$which" "$pgvector_version" > "$output/source-identities.txt"
checkpoint "$output/source-identities.txt" source-identities.txt

build upkeep-test "$root" ./cmd/dispatch-upkeep-test
# Every server build has -tags testhooks: upkeep-test starts each with DISPATCH_TEST_HOOKS=1.
if [ "$mode" != copy-inputs ]; then
  build dispatch-head "$root" ./cmd/dispatch -tags testhooks
fi

# control <wrong build> <case> <predicate> [driver] runs one case against a wrong build's server on a
# database of its own; it must fail on its named behavioral predicate. With driver, the case's driver
# is built from the wrong build too, for a change in code both run, where the release the case judges
# is the driver's own (pgmigrate's retry). A build, migration, boot or prerequisite failure is never
# a kill. An expected exit 1 must not hide a failed checkpoint, so the driver gets no RT_STORE here
# and this helper checkpoints its closed JSON evidence itself.
control() {
  local mutant=$1 scenario=$2 predicate=$3 also=${4:-} stored=0 evidence store_rc driver="$output/bin/upkeep-test"
  local dir="$output/controls/$mutant-$scenario"
  [ -f "$output/mutants/$mutant/overlay.json" ] || { echo "no wrong build $mutant" >&2; return 1; }
  if [ ! -x "$output/bin/$mutant" ]; then
    build "$mutant" "$root" ./cmd/dispatch -tags testhooks -overlay "$output/mutants/$mutant/overlay.json" || return $?
  fi
  if [ "$also" = driver ]; then
    driver="$output/bin/upkeep-test-$mutant"
    if [ ! -x "$driver" ]; then
      build "upkeep-test-$mutant" "$root" ./cmd/dispatch-upkeep-test -overlay "$output/mutants/$mutant/overlay.json" || return $?
    fi
  fi
  run_stage "control-$mutant-$scenario" "$output/controls-$mutant-$scenario.log" \
    env -u RT_STORE "$driver" --mode rebuild --case "$scenario" --binary "$output/bin/$mutant" \
    --root "$root" --output "$dir" --timeout 2h || :
  for evidence in "$dir/server.json" "$dir/$scenario/"*.json; do
    if [ -f "$evidence" ]; then
      store_rc=0
      checkpoint "$evidence" "${evidence#"$output/"}" || store_rc=$?
      if [ "$stored" -eq 0 ]; then stored=$store_rc; fi
    fi
  done
  [ "$stage_exit" -eq 1 ] || { echo "$mutant did not fail case $scenario behaviorally (exit $stage_exit)" >&2; return 1; }
  jq -e --arg predicate "$predicate" '.pass == false and .predicate == $predicate' "$dir/$scenario/verdict.json" > /dev/null ||
    { echo "$mutant failed case $scenario on $(jq -r .predicate "$dir/$scenario/verdict.json"), not $predicate" >&2; return 1; }
  controlled+=("$mutant")
  [ "$stage_evidence" -eq 0 ] || return "$stage_evidence"
  return "$stored"
}

case "$mode" in
  rebuild)
    # Each judgement of the cases must be able to fail: its predicate's row fails with it removed.
    run_stage judge-controls "$output/judge-controls.log" \
      bash "$root/scripts/e2e/lib/index-upkeep-judge-controls.sh" "$output/judge-controls"
    checkpoint "$output/judge-controls/controls.txt" judge-controls/controls.txt
    # The head's cases and every control run whatever the others end in, so one run reports each
    # failure; the run fails after the last of them.
    head_rc=0
    run_stage "rebuild-$which" "$output/rebuild.log" \
      "$output/bin/upkeep-test" --mode rebuild --case "$which" --binary "$output/bin/dispatch-head" \
      --root "$root" --output "$output/run" --timeout 6h || head_rc=$?
    run_stage mutant-overlays "$output/mutants.log" \
      "$output/bin/upkeep-test" --mode mutants --root "$root" --output "$output/mutants"
    checkpoint "$output/mutants/identities.json" mutants/identities.json
    # Each wrong build, its case and the predicate that case must fail on (scripts/e2e/docs/
    # index-upkeep-rebuild.md, "The wrong builds"). --case runs the controls of that case alone.
    controls=(
      "option-before-rebuilds a option_after_rebuilds"
      "touches-unnamed a unnamed_untouched"
      "line-omits-produced-oid a rebuild_oids"
      "table-rows-scale b size_by_predicate"
      "counts-inserts c inserts_start_nothing"
      "rebuild-new-graph c first_sight_kept"
      "counts-growable d disk_present_only"
      "busy-from-current-cores d busy_per_sample"
      "cleanup-takes-rebuild-guards d cleanup_pause_only"
      "cleanup-parallel e cleanup_one_worker"
      "line-omits-produced-oid f found_names_oids"
      "drops-during-build f foreign_build_kept"
      "no-maintenance-key f orphan_holds_key"
      "no-leftover-check f leftover_dropped"
      "watch-no-giveway g release_first"
      "retries-lock-timeouts-only g release_after_deadlock driver"
      "no-leftover-check g leftover_dropped"
      "no-leftover-check h leftover_dropped"
      "no-leftover-check i leftover_dropped"
      "no-leftover-check j leftover_dropped"
      "cleanup-after-due-only l all_rebuilt_first"
      "never-restart-stale l stale_restarts"
      "rebuilds-btree l btree_untouched"
      "cleanup-without-index-cleanup l dead_entries_gone"
      "warning-age-from-process-start n ages_survive_restart"
      "forgets-hold-reason n hold_survives_restart"
      "no-leftover-check o leftover_dropped"
      "cancels-past-deadline p runs_past_deadline"
      "resets-named-elsewhere q named_elsewhere_kept"
      "never-settles q settled_reset"
      "settle-too-short q inside_settle_kept"
      "stamps-only-when-passing q named_elsewhere_kept"
    )
    controlled=()
    failed_controls=()
    for row in "${controls[@]}"; do
      read -r mutant scenario predicate also <<< "$row"
      if [ "$which" = all ] || [ "$which" = "$scenario" ]; then
        control "$mutant" "$scenario" "$predicate" "$also" || failed_controls+=("$row")
      fi
    done
    if [ "${#failed_controls[@]}" -gt 0 ]; then
      printf 'control did not fail as named: %s\n' "${failed_controls[@]}" >&2
      exit 1
    fi
    [ "$head_rc" -eq 0 ] || { echo "the head's cases did not pass (exit $head_rc)" >&2; exit "$head_rc"; }
    # Every wrong build of cf-rebuild the driver writes is one a control runs, so none is written and
    # left unjudged.
    if [ "$which" = all ]; then
      diff <(jq -r 'to_entries[] | select(.value.check == "cf-rebuild") | .key' "$output/mutants/identities.json" | sort) \
        <(printf '%s\n' "${controlled[@]}" | sort -u)
    fi
    jq -n --arg case "$which" --argjson rejected "${#controlled[@]}" --slurpfile verdicts <(cat "$output"/run/*/verdict.json) \
      'if ($verdicts | length) > 0 and ($verdicts | all(.pass == true)) then {check: "cf-rebuild", case: $case, pass: true,
       cases: [$verdicts[] | .case], wrong_build_controls_failed_as_named: $rejected} else error("a case did not pass") end' > "$output/verdict.json"
    ;;
  cycle-copy)
    # copy_run <binary> <output> <limit> runs the copy's cycle against one server build, judged
    # within limit.
    copy_run() {
      "$output/bin/upkeep-test" --mode cycle-copy --binary "$1" --root "$root" --output "$2" \
        --live-rows "$live_rows" --mix "$mix" --scale "$scale" --cycle-limit "$3" \
        --pgvector-version "$pgvector_version" --build-workers "$build_workers" --build-memory "$build_memory" --timeout 30h
    }
    # copy_run_unstored is copy_run with RT_STORE empty, so the driver stores nothing itself.
    copy_run_unstored() {
      RT_STORE='' copy_run "$@"
    }
    # copy_control <label> <binary> <expected> runs the same copy against a server that must fail:
    # it must fail cycle_within_limit with an error that holds expected. Where expected is
    # smallest-not-rebuilt, it is "not rebuilt [<graph>]", the graph being the smallest wanted one at
    # the cycle's first statement, which the run's own cycle record names (smallest_wanted). Its JSON
    # evidence is checkpointed here, as control's is.
    copy_control() {
      local label=$1 binary=$2 expected=$3 dir="$output/controls/$1" evidence stored=0 store_rc
      run_stage "control-$label" "$output/controls-$label.log" copy_run_unstored "$binary" "$dir" "$control_cycle_limit" || :
      for evidence in "$dir/server.json" "$dir/cycle-copy/"*.json; do
        if [ -f "$evidence" ]; then
          store_rc=0
          checkpoint "$evidence" "${evidence#"$output/"}" || store_rc=$?
          if [ "$stored" -eq 0 ]; then stored=$store_rc; fi
        fi
      done
      [ "$stage_exit" -eq 1 ] || { echo "the $label server did not fail the copy behaviorally (exit $stage_exit)" >&2; return 1; }
      if [ "$expected" = smallest-not-rebuilt ]; then
        expected=$(jq -er '.smallest_wanted | select(. != "") | "not rebuilt [\(.)]"' "$dir/cycle-copy/cycle.json") ||
          { echo "the $label server's run recorded no smallest wanted graph" >&2; return 1; }
      fi
      jq -e --arg expected "$expected" '.pass == false and .predicate == "cycle_within_limit" and (.error | contains($expected))' \
        "$dir/cycle-copy/verdict.json" > /dev/null ||
        { echo "the $label server failed the copy otherwise, not with \"$expected\": $(jq -c '{predicate, error}' "$dir/cycle-copy/verdict.json")" >&2; return 1; }
      [ "$stage_evidence" -eq 0 ] || return "$stage_evidence"
      return "$stored"
    }
    # copy_measure <label> <binary> runs the same copy against a wrong build whose cycle is a
    # measurement, not a control: it runs within the head's limit, and its verdict, its cycle's
    # duration from its due time to its cleanup's end, and whether that cleanup completed are recorded
    # in measurements/<label>.json whatever they are. A cleanup that did not complete within the wait
    # leaves the duration a lower bound. It fails where the run recorded no cycle (cycle.json), so a
    # run with no measurement never passes, or where evidence was lost.
    copy_measure() {
      local label=$1 binary=$2 dir="$output/measurements/$1" evidence stored=0 store_rc verdict=null cycle=null
      mkdir -p "$output/measurements"
      run_stage "measurement-$label" "$output/measurements-$label.log" copy_run_unstored "$binary" "$dir" "$cycle_limit" || :
      for evidence in "$dir/server.json" "$dir/cycle-copy/"*.json; do
        if [ -f "$evidence" ]; then
          store_rc=0
          checkpoint "$evidence" "${evidence#"$output/"}" || store_rc=$?
          if [ "$stored" -eq 0 ]; then stored=$store_rc; fi
        fi
      done
      if [ -f "$dir/cycle-copy/verdict.json" ]; then
        verdict=$(jq -c '{pass, predicate, error}' "$dir/cycle-copy/verdict.json")
      fi
      if [ -f "$dir/cycle-copy/cycle.json" ]; then
        cycle=$(jq -c '{cycle_seconds, cleanup_completed, due, cleanup_ended, rebuilt, cleanup}' "$dir/cycle-copy/cycle.json")
      fi
      jq -n --argjson exit "$stage_exit" --argjson verdict "$verdict" --argjson cycle "$cycle" \
        '{exit: $exit, verdict: $verdict, cycle: $cycle}' > "$output/measurements/$label.json"
      store_rc=0
      checkpoint "$output/measurements/$label.json" "measurements/$label.json" || store_rc=$?
      if [ "$stored" -eq 0 ]; then stored=$store_rc; fi
      [ "$cycle" != null ] || { echo "the $label run recorded no cycle (exit $stage_exit), so it measured nothing" >&2; return 1; }
      [ "$stage_evidence" -eq 0 ] || return "$stage_evidence"
      return "$stored"
    }
    head_rc=0
    run_stage cycle-copy "$output/cycle-copy.log" copy_run "$output/bin/dispatch-head" "$output/run" "$cycle_limit" || head_rc=$?
    run_stage mutant-overlays "$output/mutants.log" \
      "$output/bin/upkeep-test" --mode mutants --root "$root" --output "$output/mutants"
    checkpoint "$output/mutants/identities.json" mutants/identities.json
    build cycle-skips-smallest "$root" ./cmd/dispatch -tags testhooks -overlay "$output/mutants/cycle-skips-smallest/overlay.json"
    build cleanup-first "$root" ./cmd/dispatch -tags testhooks -overlay "$output/mutants/cleanup-first/overlay.json"
    # main is a real recorded tree, never a switch that disables the feature in the head.
    fetch_baseline() {
      git -C "$root" cat-file -e "$base^{commit}" 2>/dev/null || git -C "$root" fetch --depth 1 origin "$base"
    }
    archive_baseline() {
      git -C "$root" archive --format=tar "$base" | tar -xf - -C "$work/base"
    }
    run_stage baseline-fetch "$output/builds/baseline-fetch.log" fetch_baseline
    mkdir "$work/base"
    run_stage baseline-archive "$output/builds/baseline-archive.log" archive_baseline
    build dispatch-main "$work/base" ./cmd/dispatch -tags testhooks
    failed_controls=()
    copy_control cycle-skips-smallest "$output/bin/cycle-skips-smallest" smallest-not-rebuilt || failed_controls+=(cycle-skips-smallest)
    copy_control main "$output/bin/dispatch-main" "the cycle's first statement" || failed_controls+=(main)
    measured_rc=0
    copy_measure cleanup-first "$output/bin/cleanup-first" || measured_rc=$?
    if [ "${#failed_controls[@]}" -gt 0 ]; then
      printf 'control did not fail as named: %s\n' "${failed_controls[@]}" >&2
      exit 1
    fi
    [ "$measured_rc" -eq 0 ] || { echo "the cleanup-first measurement recorded no cycle or lost evidence (exit $measured_rc)" >&2; exit "$measured_rc"; }
    [ "$head_rc" -eq 0 ] || { echo "the head's cycle did not pass (exit $head_rc)" >&2; exit "$head_rc"; }
    jq -e --arg version "$pgvector_version" '.pass == true and .pgvector_version == $version' \
      "$output/run/cycle-copy/verdict.json" > /dev/null
    skipped=$(jq -er '.smallest_wanted' "$output/controls/cycle-skips-smallest/cycle-copy/cycle.json")
    jq -n --arg version "$pgvector_version" --argjson rows "$live_rows" --arg mix "$mix" --arg scale "$scale" --arg limit "$cycle_limit" \
      --arg base "$base" --arg control_limit "$control_cycle_limit" --arg skipped "$skipped" \
      --slurpfile measured "$output/measurements/cleanup-first.json" \
      '{check: "cf-cycle-copy", pass: true, pgvector_version: $version, live_rows: $rows, mix: $mix, scale: $scale, cycle_limit: $limit,
        control_cycle_limit: $control_limit,
        controls: {"cycle-skips-smallest": {failed: "cycle_within_limit", not_rebuilt: $skipped}, main: {commit: $base, failed: "cycle_within_limit"}},
        measurements: {"cleanup-first": $measured[0]}}' \
      > "$output/verdict.json"
    ;;
  copy-inputs)
    run_stage copy-inputs "$output/copy-inputs.log" \
      "$output/bin/upkeep-test" --mode copy-inputs --root "$root" --output "$output/run" \
      --live-rows "$live_rows" --mix "$mix" --scale "$scale" --window 10m --pgvector-version "$pgvector_version"
    jq -e --arg version "$pgvector_version" '.pass == true and .pgvector_version == $version' \
      "$output/run/copy-inputs/verdict.json" > /dev/null
    jq -n --arg version "$pgvector_version" --argjson rows "$live_rows" --arg mix "$mix" --arg scale "$scale" \
      '{check: "cf-copy-inputs", pass: true, pgvector_version: $version, live_rows: $rows, mix: $mix, scale: $scale, window_minutes: 10}' \
      > "$output/verdict.json"
    ;;
esac
checkpoint "$output/verdict.json" verdict.json
run_end
