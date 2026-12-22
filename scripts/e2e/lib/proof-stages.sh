# shellcheck shell=bash disable=SC2154 # root, mode, output and work are the caller's (see below)
# The stages of a builds-Job proof, shared by lib/hnsw-freeze.sh and lib/index-upkeep.sh: each
# step's begin and end lines, its closed end record and the store of each closed evidence file
# (run_stage, checkpoint, capture), the build of each binary (build), and the EXIT cleanup that
# removes the run's private Go directories and prints its verdict through lib/run-verdict.sh
# (cleanup). Sourced, never run. The caller sets root, the checkout, before it sources this file,
# and mode, output and work before it calls any of these: the proof's mode, which names its store
# prefix and its verdict (cf-<mode>); the absolute evidence directory, holding bin/, builds/ and
# stages/; and the run's private mktemp directory, holding go-mod/. It installs
# `trap 'cleanup "$?"' EXIT` and calls run_end after its final checkpoint.

# shellcheck source-path=SCRIPTDIR source=run-verdict.sh
. "$root/scripts/e2e/lib/run-verdict.sh"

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

# run_stage <label> <log> <command...> runs one step. Its begin line, its output and its end line
# reach both standard output, which the builds Job log keeps, and the log. The end line, with the
# elapsed seconds, the step's exit, the exit of the copy of its output and its status, is also
# written alone to stages/<label>.txt and stored. No argument or environment is printed. The
# step's own failure is returned first, then a failed copy, stage file or store, so lost evidence
# never leaves a run passing. A caller that expects the step to fail reads the two apart in
# stage_exit and stage_evidence.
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
  # including when setup failed before the caller exported it.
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

# A binary is hashed only after its build and the copy of the build's output succeed.
build() {
  local label=$1 tree=$2 target=$3
  shift 3
  run_stage "build-$label" "$output/builds/$label.log" \
    go -C "$tree/packages/envoy" build -p 2 "$@" -o "$output/bin/$label" "$target" || return $?
  sha256sum "$output/bin/$label" >> "$output/binary-sha256.txt" || return $?
  checkpoint "$output/binary-sha256.txt" binary-sha256.txt
}
