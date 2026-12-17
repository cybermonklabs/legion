#!/usr/bin/env bash
# Shared build route of the index upkeep's proofs. Run only in a builds Job. Mode copy-inputs builds
# the production-shaped copy with the ported copy harness and runs its writer (the copy's inputs,
# checked alone).
set -euo pipefail

mode=$1
shift
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../../.." && pwd)
output=''
live_rows=''
pgvector_version=''
while [ "$#" -gt 0 ]; do
  case "$1" in
    --output) output=${2:?--output needs an absolute directory}; shift 2 ;;
    --live-rows) live_rows=${2:?--live-rows needs a count}; shift 2 ;;
    --pgvector-version) pgvector_version=${2:?--pgvector-version needs a version}; shift 2 ;;
    *) echo "usage: --output <absolute directory> --live-rows <count> --pgvector-version <version>" >&2; exit 2 ;;
  esac
done
[[ "$output" = /* ]] || { echo '--output must be absolute' >&2; exit 2; }
[[ "$live_rows" =~ ^[1-9][0-9]*$ ]] || { echo '--live-rows must be a positive count' >&2; exit 2; }
[[ "$pgvector_version" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || { echo '--pgvector-version is required, as x.y.z' >&2; exit 2; }
: "${TMPDIR:?set TMPDIR to disk-backed builds scratch}"
python3 -c 'import numpy, psycopg2' 2>/dev/null ||
  { echo 'the copy harness needs python3 with numpy and psycopg2 (python3-numpy, python3-psycopg2)' >&2; exit 2; }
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
printf 'head=%s\nmode=%s\npgvector_version=%s\n' "$head" "$mode" "$pgvector_version" > "$output/source-identities.txt"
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

case "$mode" in
  copy-inputs)
    run_stage copy-inputs "$output/copy-inputs.log" \
      "$output/bin/upkeep-test" --mode copy-inputs --root "$root" --output "$output/run" \
      --live-rows "$live_rows" --mix today --scale 1.0 --window 10m --pgvector-version "$pgvector_version"
    jq -e --arg version "$pgvector_version" '.pass == true and .pgvector_version == $version' \
      "$output/run/copy-inputs/verdict.json" > /dev/null
    jq -n --arg version "$pgvector_version" --argjson rows "$live_rows" \
      '{check: "cf-copy-inputs", pass: true, pgvector_version: $version, live_rows: $rows, mix: "today", scale: 1.0, window_minutes: 10}' \
      > "$output/verdict.json"
    ;;
  *) echo 'mode must be copy-inputs' >&2; exit 2 ;;
esac
checkpoint "$output/verdict.json" verdict.json
run_end
