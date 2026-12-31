#!/usr/bin/env bash
set -euo pipefail

mode=$1
shift
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)
base=''
output=''
while [ "$#" -gt 0 ]; do
  case "$1" in
    --base-commit) base=${2:?--base-commit needs a full commit}; shift 2 ;;
    --output) output=${2:?--output needs an absolute directory}; shift 2 ;;
    *) echo "usage: --base-commit <full40hex> --output <absolute directory>" >&2; exit 2 ;;
  esac
done
[[ "$base" =~ ^[0-9a-f]{40}$ ]] || { echo '--base-commit must be a recorded full 40-hex main commit' >&2; exit 2; }
[[ "$output" = /* ]] || { echo '--output must be absolute' >&2; exit 2; }
: "${TMPDIR:?set TMPDIR to disk-backed builds scratch}"
# shellcheck source-path=SCRIPTDIR source=loopback-dsn.sh
. "$root/scripts/e2e/lib/loopback-dsn.sh"
# shellcheck source-path=SCRIPTDIR source=run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"
# shellcheck source-path=SCRIPTDIR source=merge-base.sh
. "$root/scripts/e2e/lib/merge-base.sh"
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
work=$(mktemp -d "$TMPDIR/hnsw-freeze.XXXXXXXX")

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

capture() {
  trap '' INT TERM
  tee -a "$1"
}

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
  trap 'if [ "$proof_rc" -eq 0 ]; then proof_rc=130; fi' INT
  trap 'if [ "$proof_rc" -eq 0 ]; then proof_rc=143; fi' TERM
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
  trap 'if [ "$proof_rc" -eq 0 ]; then proof_rc=130; fi; exit "$proof_rc"' INT
  trap 'if [ "$proof_rc" -eq 0 ]; then proof_rc=143; fi; exit "$proof_rc"' TERM
  run_verdict "$proof_rc" \
    "PASS cf-$mode; evidence: $output" \
    "FAIL cf-$mode; evidence: $output"
}

trap 'cleanup "$?"' EXIT
mkdir -p "$output/bin" "$output/builds" "$output/stages" "$work/go-cache" "$work/go-mod"
export GOCACHE="$work/go-cache" GOMODCACHE="$work/go-mod" GOTMPDIR="$work"
head=$(git -C "$root" rev-parse HEAD)
printf 'head=%s\nbase=%s\nmode=%s\n' "$head" "$base" "$mode" > "$output/source-identities.txt"
checkpoint "$output/source-identities.txt" source-identities.txt

build() {
  local label=$1 tree=$2 target=$3
  shift 3
  run_stage "build-$label" "$output/builds/$label.log" \
    go -C "$tree/packages/envoy" build -p 2 "$@" -o "$output/bin/$label" "$target" || return $?
  sha256sum "$output/bin/$label" >> "$output/binary-sha256.txt" || return $?
  checkpoint "$output/binary-sha256.txt" binary-sha256.txt
}

if [ "$mode" = seed ]; then
  build dispatch-head "$root" ./cmd/dispatchd -tags testhooks -ldflags "-X main.buildCommit=$head"
else
  build dispatch-head "$root" ./cmd/dispatchd -tags testhooks
fi
build freeze-test "$root" ./cmd/dispatch-freeze-test

case "$mode" in
  scenarios)
    run_stage scenarios-head "$output/head.log" \
      "$output/bin/freeze-test" --mode scenarios --binary "$output/bin/dispatch-head" \
      --root "$root" --output "$output/head"
    run_stage mutant-overlays "$output/mutants.log" \
      "$output/bin/freeze-test" --mode mutants --root "$root" --output "$output/mutants"
    checkpoint "$output/mutants/identities.json" mutants/identities.json
    control() {
      local mutant=$1 scenario=$2 predicate=$3 stored=0 evidence store_rc
      local verdict="$output/controls/$mutant/$scenario/verdict.json"
      build "$mutant" "$root" ./cmd/dispatchd -tags testhooks -overlay "$output/mutants/$mutant/overlay.json"
      run_stage "control-$mutant" "$output/controls-$mutant.log" \
        env -u RT_STORE "$output/bin/freeze-test" --mode scenarios --case "$scenario" --binary "$output/bin/$mutant" \
        --root "$root" --output "$output/controls/$mutant" || :
      for evidence in "$output/controls/$mutant/server.json" "$output/controls/$mutant/$scenario/"*.json; do
        if [ -f "$evidence" ]; then
          store_rc=0
          checkpoint "$evidence" "${evidence#"$output/"}" || store_rc=$?
          if [ "$stored" -eq 0 ]; then stored=$store_rc; fi
        fi
      done
      [ "$stage_exit" -eq 1 ] || { echo "$mutant did not fail behaviorally (exit $stage_exit)" >&2; return 1; }
      jq -e --arg predicate "$predicate" '.pass == false and .predicate == $predicate' "$verdict" > /dev/null
      [ "$stage_evidence" -eq 0 ] || return "$stage_evidence"
      return "$stored"
    }
    control index-cleanup-on a index_scans
    control no-freeze a frozen_to_cutoff
    control no-lock-timeout d lock_timeout
    control cached-catalog b stale_inventory
    control known-tables-only b rediscovery
    control server-limit a threshold
    control omitted-cutoff e cutoff
    jq -e '.relfrozenxid_reaches_aged_xid == false' "$output/head/e/e.json" > /dev/null
    for scenario in a b c d e f g; do
      jq -e '.pass == true' "$output/head/$scenario/verdict.json" > /dev/null
    done
    printf '{"check":"cf-scenarios","pass":true,"cases":7,"wrong_builds_rejected":7}\n' > "$output/verdict.json"
    ;;
  seed)
    fetch_baseline() {
      fetch_base_commit "$root" "$base"
    }
    archive_baseline() {
      git -C "$root" archive --format=tar "$base" | tar -xf - -C "$work/base"
    }
    run_stage baseline-fetch "$output/builds/baseline-fetch.log" fetch_baseline
    mkdir "$work/base"
    run_stage baseline-archive "$output/builds/baseline-archive.log" archive_baseline
    pkg=./cmd/dispatchd
    [ -d "$work/base/packages/envoy/cmd/dispatchd" ] || pkg=./cmd/dispatch
    build dispatch-main "$work/base" "$pkg" -tags testhooks -ldflags "-X main.buildCommit=$base"
    build dispatch-seed "$root" ./cmd/dispatch-seed
    run_stage seed-proof "$output/seed.log" \
      "$output/bin/freeze-test" --mode seed --binary "$output/bin/dispatch-head" \
      --main-binary "$output/bin/dispatch-main" --seed-binary "$output/bin/dispatch-seed" \
      --root "$root" --output "$output/seed" --timeout 7h
    jq -e '.pass == true' "$output/seed/seed/verdict.json" > /dev/null
    printf '{"check":"cf-seed","pass":true,"scale":1,"main_control":true,"high_threshold_control":true}\n' > "$output/verdict.json"
    ;;
  *) echo 'mode must be scenarios or seed' >&2; exit 2 ;;
esac
checkpoint "$output/verdict.json" verdict.json
run_end
