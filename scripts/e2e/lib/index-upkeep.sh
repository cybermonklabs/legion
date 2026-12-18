#!/usr/bin/env bash
# Shared build route of the index upkeep's proofs. Run only in a builds Job.
#   rebuild      cf-rebuild's cases (--case a..q or all) against servers built from the head, after the
#                mutation controls of the cases' judgements, then the wrong builds of those cases.
#   cycle-copy   cf-cycle-copy: the server's own cycle on the production-shaped copy under its writer,
#                then the same run with its wrong build and with main's server (--base-commit).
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
# control_cycle_limit is the limit each cycle-copy control's cycle is judged within, and so how long
# each waits for a first rebuild that must never come (the driver waits the limit and 30 minutes
# more). A control needs no head's limit: the head's whole cycle at the copy's size takes minutes,
# so a limit well past that still lets a correct server pass, which is what keeps the control
# meaningful, while a wrong build fails it within the hour instead of within the head's hours.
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
# shellcheck source-path=SCRIPTDIR source=run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"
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

# checkpoint <file> <path under --output> stores a closed small evidence file through the builds
# runner's optional RT_STORE as cf-<mode>/<path>; rt-store prints the name and the file's SHA-256.
# It gets only PATH and TMPDIR, never DATABASE_URL. Without RT_STORE nothing is stored.
checkpoint() {
  local name="cf-$mode/$2" rc=0 note_rc=0
  [ -n "${RT_STORE:-}" ] || return 0
  printf 'checkpoint=%s begin\n' "$name" || note_rc=$?
  env -i PATH="$PATH" TMPDIR="$TMPDIR" "$RT_STORE" put "$1" "$name" || rc=$?
  if [ "$rc" -ne 0 ]; then
    printf 'checkpoint %s failed (exit %s)\n' "$name" "$rc" >&2 || :
    return "$rc"
  fi
  return "$note_rc"
}

# capture <log> copies a stage's output to standard output and appends it to the log. It ignores
# INT and TERM, so after a stop sent to the whole process group it still records how the step
# stopped; it ends when the step's output closes.
capture() {
  trap '' INT TERM
  tee -a "$1"
}

# run_stage <label> <log> <command...> runs one step, as lib/hnsw-freeze.sh's run_stage does: its
# begin line, its output and its end line reach standard output and the log, and the end line alone
# is written to stages/<label>.txt and stored. The step's own failure is returned first, then a
# failed copy, stage file or store, so lost evidence never leaves a run passing.
run_stage() {
  local label=$1 log=$2 started=$SECONDS status=success began=0 ended=0 stored=0 rc
  local -a piped=(0 0)
  shift 2
  printf 'stage=%s begin at=%s\n' "$label" "$(date -u +%Y-%m-%dT%H:%M:%SZ)" | tee -a "$log" || began=$?
  "$@" 2>&1 | capture "$log" || piped=("${PIPESTATUS[@]}")
  stage_exit=${piped[0]}
  if [ "$stage_exit" -ne 0 ] || [ "$began" -ne 0 ] || [ "${piped[1]}" -ne 0 ]; then
    status=failure
  fi
  printf 'stage=%s end elapsed_seconds=%s exit=%s copy_exit=%s status=%s\n' \
    "$label" "$((SECONDS - started))" "$stage_exit" "${piped[1]}" "$status" |
    tee -a "$log" "$output/stages/$label.txt" || ended=$?
  checkpoint "$output/stages/$label.txt" "stages/$label.txt" || stored=$?
  stage_evidence=0
  for rc in "$began" "${piped[1]}" "$ended" "$stored"; do
    [ "$stage_evidence" -ne 0 ] || stage_evidence=$rc
  done
  [ "$stage_exit" -eq 0 ] || return "$stage_exit"
  return "$stage_evidence"
}

cleanup() {
  local proof_rc=$1 cleanup_rc=0 cleanup_evidence=0
  trap - EXIT
  # A signal during EXIT cleanup must fail the run without skipping the remaining cleanup.
  trap 'if [ "$proof_rc" -eq 0 ]; then proof_rc=130; fi' INT
  trap 'if [ "$proof_rc" -eq 0 ]; then proof_rc=143; fi' TERM
  # Go removes its read-only module directories. Bind the private cache explicitly,
  # including when setup failed before the exports below.
  run_stage cleanup-modcache "$output/builds/cleanup-modcache.log" \
    env GOMODCACHE="$work/go-mod" go clean -modcache || :
  cleanup_rc=$stage_exit
  cleanup_evidence=$stage_evidence
  run_stage cleanup-work "$output/builds/cleanup-work.log" rm -rf "$work" || :
  if [ "$stage_exit" -ne 0 ]; then cleanup_rc=$stage_exit; fi
  if [ "$cleanup_evidence" -eq 0 ]; then cleanup_evidence=$stage_evidence; fi
  if [ "$proof_rc" -eq 0 ]; then
    proof_rc=$cleanup_rc
    if [ "$proof_rc" -eq 0 ]; then proof_rc=$cleanup_evidence; fi
  fi
  # Cleanup is closed; a signal during verdict reporting must stop it, not resume it.
  trap 'if [ "$proof_rc" -eq 0 ]; then proof_rc=130; fi; exit "$proof_rc"' INT
  trap 'if [ "$proof_rc" -eq 0 ]; then proof_rc=143; fi; exit "$proof_rc"' TERM
  run_verdict "$proof_rc" \
    "PASS cf-$mode; evidence: $output" \
    "FAIL cf-$mode; evidence: $output"
}

trap 'cleanup "$?"' EXIT
mkdir -p "$output/bin" "$output/builds" "$output/stages" "$work/go-cache" "$work/go-mod"
export GOCACHE="$work/go-cache" GOMODCACHE="$work/go-mod" GOTMPDIR="$work"
# Never inherit a production Dispatch, NATS or cloud identity into the proof processes. The Go
# driver constructs each child's entire environment and checks the parsed PostgreSQL hosts.
head=$(git -C "$root" rev-parse HEAD)
printf 'head=%s\nmode=%s\ncase=%s\npgvector_version=%s\n' "$head" "$mode" "$which" "$pgvector_version" > "$output/source-identities.txt"
checkpoint "$output/source-identities.txt" source-identities.txt

# A binary is hashed only after its build and the copy of the build's output succeed.
build() {
  local label=$1 tree=$2 target=$3
  shift 3
  run_stage "build-$label" "$output/builds/$label.log" \
    go -C "$tree/packages/envoy" build -p 2 "$@" -o "$output/bin/$label" "$target" || return $?
  sha256sum "$output/bin/$label" >> "$output/binary-sha256.txt" || return $?
  checkpoint "$output/binary-sha256.txt" binary-sha256.txt
}

build upkeep-test "$root" ./cmd/dispatch-upkeep-test
if [ "$mode" != copy-inputs ]; then
  build dispatch-head "$root" ./cmd/dispatch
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
    build "$mutant" "$root" ./cmd/dispatch -overlay "$output/mutants/$mutant/overlay.json" || return $?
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
    # copy_control <label> <binary> runs the same copy against a server that must not complete the
    # cycle within the limit: it must fail cycle_within_limit with no rebuild started. Its JSON
    # evidence is checkpointed here, as control's is.
    copy_control() {
      local label=$1 binary=$2 dir="$output/controls/$1" evidence stored=0 store_rc
      run_stage "control-$label" "$output/controls-$label.log" copy_run_unstored "$binary" "$dir" "$control_cycle_limit" || :
      for evidence in "$dir/server.json" "$dir/cycle-copy/"*.json; do
        if [ -f "$evidence" ]; then
          store_rc=0
          checkpoint "$evidence" "${evidence#"$output/"}" || store_rc=$?
          if [ "$stored" -eq 0 ]; then stored=$store_rc; fi
        fi
      done
      [ "$stage_exit" -eq 1 ] || { echo "the $label server did not fail the copy behaviorally (exit $stage_exit)" >&2; return 1; }
      jq -e '.pass == false and .predicate == "cycle_within_limit" and (.error | contains("the cycle'"'"'s first rebuild"))' \
        "$dir/cycle-copy/verdict.json" > /dev/null ||
        { echo "the $label server failed the copy otherwise: $(jq -c '{predicate, error}' "$dir/cycle-copy/verdict.json")" >&2; return 1; }
      [ "$stage_evidence" -eq 0 ] || return "$stage_evidence"
      return "$stored"
    }
    head_rc=0
    run_stage cycle-copy "$output/cycle-copy.log" copy_run "$output/bin/dispatch-head" "$output/run" "$cycle_limit" || head_rc=$?
    run_stage mutant-overlays "$output/mutants.log" \
      "$output/bin/upkeep-test" --mode mutants --root "$root" --output "$output/mutants"
    checkpoint "$output/mutants/identities.json" mutants/identities.json
    build cleanup-first "$root" ./cmd/dispatch -overlay "$output/mutants/cleanup-first/overlay.json"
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
    build dispatch-main "$work/base" ./cmd/dispatch
    failed_controls=()
    copy_control cleanup-first "$output/bin/cleanup-first" || failed_controls+=(cleanup-first)
    copy_control main "$output/bin/dispatch-main" || failed_controls+=(main)
    if [ "${#failed_controls[@]}" -gt 0 ]; then
      printf 'control did not fail as named: %s\n' "${failed_controls[@]}" >&2
      exit 1
    fi
    [ "$head_rc" -eq 0 ] || { echo "the head's cycle did not pass (exit $head_rc)" >&2; exit "$head_rc"; }
    jq -e --arg version "$pgvector_version" '.pass == true and .pgvector_version == $version' \
      "$output/run/cycle-copy/verdict.json" > /dev/null
    jq -n --arg version "$pgvector_version" --argjson rows "$live_rows" --arg mix "$mix" --arg scale "$scale" --arg limit "$cycle_limit" \
      --arg base "$base" --arg control_limit "$control_cycle_limit" \
      '{check: "cf-cycle-copy", pass: true, pgvector_version: $version, live_rows: $rows, mix: $mix, scale: $scale, cycle_limit: $limit,
        control_cycle_limit: $control_limit,
        controls: {"cleanup-first": "cycle_within_limit", main: {commit: $base, failed: "cycle_within_limit"}}}' \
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
