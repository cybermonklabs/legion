#!/usr/bin/env bash
# Runs in the comparison Job, after it clones the public repository at HEAD_COMMIT.
run_slot() {
  local name=$1 commit=$2 sample_signal=${3:-0} rc summary
  local burst_retried=false burst_args=() reports=
  # Calibration measures ordinary replay traffic, without the burst used to measure drain time,
  # and the database's count of open transactions, to which the window statement's collector would
  # add its reads of pg_locks: so only a comparison step runs it and writes the two reports, the
  # window statement's and the superseded marks' (run-step.sh, LOADTEST_COMPARISON_REPORTS).
  if ! $calibrate; then
    burst_args=(--window-end-burst "$REPLAY_WINDOW_END_BURST")
    reports=1
  fi
  while :; do
    rc=0
    LOADTEST_SAMPLE_LOAD_SIGNAL=$sample_signal LOADTEST_COMPARISON_REPORTS=$reports bash "$loadtest/run-step.sh" "$name" --replay --dispatch-commit "$commit" --from-dir "$parts" \
      --rate "$REPLAY_RATE" --rng-seed "$REPLAY_RNG_SEED" --gomaxprocs "$REPLAY_GOMAXPROCS" \
      --stub-latency "$stub_latency" "${burst_args[@]}" || rc=$?
    archive_step "$name"
    if ((rc != 0)) && jq -e '.window_end_burst | . and (.failed > 0 or .late > 0 or .ok != .issues)' "$LOADTEST_ROOT/runs/$name/meta.json" >/dev/null 2>&1; then
      if $burst_retried; then
        echo "$name: window-end burst failed again; see the archived run.log and meta.json" >&2
        return "$rc"
      fi
      burst_retried=true
      printf '%s: window-end burst failed; repeating it as %s-burst-retry before the next slot\n' "$name" "$name"
      name=$name-burst-retry
      continue
    fi
    summary=$LOADTEST_ROOT/runs/$name/summary.json
    if [ -f "$summary" ] && jq -e '.replay.saturated == true' "$summary" >/dev/null; then
      saturations=$((saturations + 1))
      if ((saturations > 1)); then
        echo "$name saturated: repeat the comparison at a lower common rate" >&2
        return 64 # The Job must not retry this rate in a replacement pod.
      fi
      printf '%s saturated; repeating it as %sb before the next slot\n' "$name" "$name"
      name=${name}b
      continue
    fi
    ((rc == 0)) || return "$rc"
    jq -e '.replay.saturated == false and (.replay.succeeded.ids | length > 0)' "$summary" >/dev/null
    jq -e '.reason == "drained"' "$LOADTEST_ROOT/runs/$name/drain.json" >/dev/null
    completed_step=$LOADTEST_ROOT/runs/$name
    return 0
  done
}

check_backlog() {
  local result
  local burst=0
  if ! $calibrate; then burst=$REPLAY_WINDOW_END_BURST; fi
  result=$("$LOADTEST_ROOT/bin/loadgen" replay-check-backlog -step "$completed_step" "$@")
  read -r pending enough <<<"$result"
  printf '%s: pending_at_window_end=%s (burst %s, stub latency %s, meets minimum: %s)\n' \
    "${completed_step##*/}" "$pending" "$burst" "$stub_latency" "$enough"
}

run_comparison() {
  local name_suffix= next_burst adequate enough i
  while :; do
    printf 'Comparing both builds at REPLAY_WINDOW_END_BURST=%s and --stub-latency %s\n' "$REPLAY_WINDOW_END_BURST" "$stub_latency"
    adequate=true
    for i in 1 2 3; do
      run_slot "base-$i$name_suffix" "$BASE_COMMIT"
      check_backlog -base
      if [[ $enough != true ]]; then adequate=false; fi
      run_slot "head-$i$name_suffix" "$HEAD_COMMIT"
      check_backlog
      if [[ $enough != true ]]; then adequate=false; fi
    done
    if $adequate; then return 0; fi
    next_burst=$((REPLAY_WINDOW_END_BURST * 2))
    if ((next_burst <= REPLAY_WINDOW_END_BURST)); then
      echo "cannot double REPLAY_WINDOW_END_BURST=$REPLAY_WINDOW_END_BURST" >&2
      return 64
    fi
    REPLAY_WINDOW_END_BURST=$next_burst
    name_suffix=-burst-$REPLAY_WINDOW_END_BURST
    printf 'Backlog below the minimum; repeating all six steps at REPLAY_WINDOW_END_BURST=%s\n' "$REPLAY_WINDOW_END_BURST"
  done
}

# The shell test sources the slot runner without preparing a stack or contacting storage.
[[ ${BASH_SOURCE[0]} == "$0" ]] || return 0

set -euo pipefail

calibrate=false
prepare_only=false
stub_latency=
while (($#)); do
  case $1 in
    --calibrate) calibrate=true; shift ;;
    --prepare-only) prepare_only=true; shift ;;
    --stub-latency) stub_latency=${2:?--stub-latency needs a duration}; shift 2 ;;
    *) echo "unknown argument: $1" >&2; exit 2 ;;
  esac
done
if $prepare_only && $calibrate; then
  echo '--prepare-only and --calibrate cannot be used together' >&2
  exit 2
fi
# Preparation uses only the zero-latency stub, not the measured step's latency.
if ! $prepare_only; then
  # Dispatch's Azure request deadline is 60 s. Whole seconds let the pilot double the delay.
  [[ $stub_latency =~ ^([1-9]|[1-5][0-9])s$ ]] ||
    { echo '--stub-latency must be a whole number of seconds from 1s through 59s' >&2; exit 2; }
fi

: "${LABEL_DOMAIN:?}" "${BUILD_BUCKET:?}" "${COMPARE_RUN:?}" "${COMPARE_POD_UID:?}" "${COMPARE_SCRATCH:?}"
: "${BASE_COMMIT:?}" "${HEAD_COMMIT:?}" "${REPLAY_RATE:?}" "${REPLAY_RNG_SEED:?}" "${REPLAY_GOMAXPROCS:?}"
if ! $prepare_only && ! $calibrate && [[ ! ${REPLAY_WINDOW_END_BURST:-} =~ ^[1-9][0-9]*$ ]]; then
  echo 'REPLAY_WINDOW_END_BURST is required in compare mode and must be a positive whole number' >&2
  exit 2
fi
if $prepare_only; then
  : "${REPLAY_STAGED_INDEX_GENERATION:?}" "${REPLAY_STAGED_INDEX_SHA256:?}"
  [[ $REPLAY_STAGED_INDEX_GENERATION =~ ^[0-9]+$ && $REPLAY_STAGED_INDEX_SHA256 =~ ^[a-f0-9]{64}$ ]] ||
    { echo 'Preparation requires a numeric staged index generation and its SHA256' >&2; exit 2; }
fi
[[ $COMPARE_RUN =~ ^[A-Za-z0-9][A-Za-z0-9._-]*$ ]] || { echo 'COMPARE_RUN must be a path component' >&2; exit 2; }
[[ $COMPARE_POD_UID =~ ^[0-9a-f-]+$ ]] || { echo 'COMPARE_POD_UID is not a pod UID' >&2; exit 2; }
for tool in go jq curl flock taskset git tar timeout sha256sum stat; do
  command -v "$tool" >/dev/null || { echo "toolchain image is missing $tool" >&2; exit 2; }
done
((EUID != 0)) || { echo 'Postgres will not initialize as root' >&2; exit 2; }

if $prepare_only; then
  printf 'Embedding stub latency: prepare 0s (prepare-only diagnostic; no measured replay steps)\n'
else
  printf 'Embedding stub latency: prepare 0s, initial replay steps %s\n' "$stub_latency"
fi

export LOADTEST_SRC=$COMPARE_SCRATCH/src LOADTEST_ROOT=$COMPARE_SCRATCH/stack
export TMPDIR=$COMPARE_SCRATCH/tmp GOCACHE=$COMPARE_SCRATCH/go-build GOMODCACHE=$COMPARE_SCRATCH/go-mod
export GOFLAGS=-p=4 GOWORK=off LOADTEST_REPLAY_ISSUE=INFRA-639
export LOADTEST_GOMAXPROCS=$REPLAY_GOMAXPROCS
export LOADTEST_DISPATCH_ENV=$COMPARE_SCRATCH/stub.env
export LOADTEST_PREPARE_DISPATCH_ENV=$COMPARE_SCRATCH/stub-prepare.env
mkdir -p -- "$TMPDIR"
loadtest=$LOADTEST_SRC/packages/envoy/loadtest
stack=$loadtest/stack.sh
parts=$COMPARE_SCRATCH/parts
mkdir -- "$parts"
in_prefix=in/INFRA-7301/replay-2026-10-26
# Kueue can restart a failed pod on another box. Never mix its timings into the first attempt.
out_prefix=out/INFRA-7301/$COMPARE_RUN/$COMPARE_POD_UID
metadata=http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token
storage=https://storage.googleapis.com

gcs() {
  local token
  token=$(curl -q -fsS --max-time 15 -H 'Metadata-Flavor: Google' "$metadata" | jq -er '.access_token | select(length > 0)') || return "$?"
  curl -q -fsS --connect-timeout 15 -H @/dev/fd/3 "$@" 3<<<"Authorization: Bearer $token"
}

object_url() {
  local encoded
  encoded=$(jq -rn --arg name "$1" '$name | @uri')
  printf '%s/storage/v1/b/%s/o/%s' "$storage" "$BUILD_BUCKET" "$encoded"
}

upload() {
  local name=$1 file=$2 content_type=${3:-application/gzip} encoded
  encoded=$(jq -rn --arg name "$out_prefix/$name" '$name | @uri')
  gcs --max-time 900 --request POST --upload-file "$file" --output /dev/null \
    --header "Content-Type: $content_type" \
    "$storage/upload/storage/v1/b/$BUILD_BUCKET/o?uploadType=media&ifGenerationMatch=0&name=$encoded" || return "$?"
  printf 'Uploaded %s/%s\n' "$out_prefix" "$name"
}

index_generation=
if $prepare_only; then index_generation="&generation=$REPLAY_STAGED_INDEX_GENERATION"; fi
gcs --max-time 120 --output "$parts/staged.jsonl" "$(object_url "$in_prefix/staged.jsonl")?alt=media$index_generation"
if $prepare_only; then
  actual=$(sha256sum -- "$parts/staged.jsonl")
  [[ ${actual%% *} == "$REPLAY_STAGED_INDEX_SHA256" ]] ||
    { echo 'Staged index SHA256 differs from the pinned preparation input' >&2; exit 1; }
fi
# Compare all names and hashes with the checkout's replay manifest before downloading any part.
# Each fetch then names the staged generation, and checks the bytes before replay-get sees them.
jq -ers --arg prefix "$in_prefix/" --slurpfile manifest "$loadtest/replay-2026-10-26.json" '
  ($manifest[0] | [.bundle.parts[], .seed.parts[]] | map([.file, .sha256]) | sort) as $expected
  | if length == 0 or (map([.file, .sha256]) | sort) != $expected then error("staged parts differ from the replay manifest") else . end
  | .[] | if .name == ($prefix + .file) and (.file | test("^[A-Za-z0-9][A-Za-z0-9._-]*$"))
                 and (.generation | type == "string" and test("^[0-9]+$"))
                 and (.sha256 | test("^[a-f0-9]{64}$"))
           then [.name, .generation, .file, .sha256] | @tsv
           else error("invalid staged part") end
' "$parts/staged.jsonl" >"$parts/verified-list.tsv"
while IFS=$'\t' read -r object generation file hash; do
  dest=$parts/$file
  gcs --max-time 900 --output "$dest" "$(object_url "$object")?alt=media&generation=$generation"
  actual=$(sha256sum -- "$dest")
  [[ ${actual%% *} == "$hash" ]] || { echo "$file: sha256 differs from staged generation $generation" >&2; exit 1; }
done <"$parts/verified-list.tsv"

stub_pid=
stub_addr=127.0.0.1:8443
stop_stub() {
  if [ -n "$stub_pid" ]; then
    kill "$stub_pid" 2>/dev/null || true
    wait "$stub_pid" || true
    stub_pid=
  fi
}
prepare_active=false
prepare_commit=
prepare_outcome=preparation-failed
write_prepare_stages() {
  local file=$1 original=$2 collection=$3 sanitization=$4 archive=$5 upload_rc=$6
  jq -n --argjson original "$original" --argjson collection "$collection" \
    --argjson sanitization "$sanitization" --argjson archive "$archive" --argjson upload "$upload_rc" \
    --arg at "$(date -u +%FT%TZ)" '
    def stage($rc;$bound):
      {status:(if $rc == -2 then "not-attempted" elif $rc == -1 then "in-progress"
               elif $rc == 0 then "complete" elif $rc == 124 or $rc == 137 then "timed-out"
               elif $rc == 153 then "truncated-size-limit" else "failed" end),
       exit_status:(if $rc < 0 then null else $rc end),bound_seconds:$bound,kill_grace_seconds:2};
    {record:"preparation-diagnostic-stages",recorded_at:$at,preparation_exit_status:$original,
     collector_output:"withheld-by-policy",collection:stage($collection;120),
     sanitization:(stage($sanitization;120)+{per_log_bound_seconds:45}),
     archive:(stage($archive;45)+{max_bytes:268435456}),
     upload:stage($upload;90)}' >"$file"
}
capture_prepare() {
  local original_status=$1 capture_status=0 archive_status=0 upload_status=0 sanitization_status=-2
  local name=prepare-${prepare_commit:0:16} out archive file
  local paths=()
  out=$COMPARE_SCRATCH/$name
  archive=$COMPARE_SCRATCH/$name.tar.gz
  mkdir -p -- "$out" || { echo 'Cannot create preparation diagnostic directory' >&2; return 1; }
  write_prepare_stages "$out/stage-status.json" "$original_status" -1 -2 -2 -2
  timeout -k 2 120 bash "$loadtest/jobs/prepare-diagnostics.sh" \
    "$out" "$prepare_commit" "$original_status" "$prepare_outcome" >/dev/null 2>&1 || capture_status=$?
  local missing=()
  for file in metadata.json capture.json counts.json rows.json sanitization-status.json; do
    [[ -s $out/$file ]] || missing+=("$file")
  done
  jq -n --argjson rc "$capture_status" --args \
    '{collection_exit_status:$rc,partial_output_possible:($rc!=0),
      collector_output:"withheld-by-policy",missing_items:$ARGS.positional}' \
    "${missing[@]}" >"$out/collection-status.json"
  if [[ -f $out/sanitization-status.json ]]; then
    sanitization_status=$(jq -r '.exit_status // -2' "$out/sanitization-status.json") || sanitization_status=1
    if [[ $sanitization_status == -2 ]] && jq -e '.status=="in-progress"' "$out/sanitization-status.json" >/dev/null; then
      sanitization_status=$capture_status
      ((sanitization_status != 0)) || sanitization_status=1
    fi
  fi
  write_prepare_stages "$out/stage-status.json" "$original_status" "$capture_status" "$sanitization_status" -1 -2
  # Explicit allowlist: even interrupted collectors cannot add raw temporary files to the archive.
  for file in metadata.json capture.json capture.jsonl counts.json rows.json build.json seed.json \
    input-generations.json prepared.json database.json harness.sha256 collection-status.json \
    sanitization-status.json stage-status.json; do
    [[ ! -f $out/$file ]] || paths+=("$file")
  done
  for file in "$out"/logs/dispatch-replay-prepare-*; do
    [[ -f $file && ! -L $file ]] || continue
    [[ ${file##*/} =~ ^dispatch-replay-prepare-[a-f0-9]{16}\.log\.(jsonl|coverage\.json)$ ]] || continue
    paths+=("logs/${file##*/}")
  done
  (ulimit -f 262144; exec timeout -k 2 45 tar -czf "$archive" -C "$out" -- "${paths[@]}") \
    2>/dev/null || archive_status=$?
  if [[ -f $archive ]] && (( $(stat -c %s -- "$archive") >= 268435456 )); then archive_status=153; fi
  write_prepare_stages "$out/stage-status.json" "$original_status" "$capture_status" "$sanitization_status" "$archive_status" -1
  # One process group and one 90 s budget cover the archive upload and the stage-status sidecar.
  timeout -k 2 90 bash -c "$(declare -f gcs upload write_prepare_stages)
    set -u
    name=\$1 archive=\$2 out=\$3 original=\$4 collection=\$5 sanitization=\$6 archive_rc=\$7
    upload_rc=0
    if ((archive_rc == 0)); then upload \"\$name.tar.gz\" \"\$archive\" || upload_rc=\$?; fi
    printf '%d\\n' \"\$upload_rc\" >\"\$out/upload-exit-status\"
    write_prepare_stages \"\$out/stage-status.json\" \"\$original\" \"\$collection\" \"\$sanitization\" \"\$archive_rc\" \"\$upload_rc\"
    sidecar_rc=0
    upload \"\$name-stage-status.json\" \"\$out/stage-status.json\" application/json || sidecar_rc=\$?
    ((sidecar_rc == 0)) || exit \"\$sidecar_rc\"
    exit \"\$upload_rc\"" prepare-upload "$name" "$archive" "$out" "$original_status" \
      "$capture_status" "$sanitization_status" "$archive_status" || upload_status=$?
  if ((upload_status == 0)) && [[ -s $out/upload-exit-status ]]; then
    read -r upload_status <"$out/upload-exit-status"
  fi
  write_prepare_stages "$out/stage-status.json" "$original_status" "$capture_status" "$sanitization_status" "$archive_status" "$upload_status"
  # The Job log preserves this final record even when storage refuses the status sidecar.
  cat -- "$out/stage-status.json"
  printf 'Preparation diagnostic: outcome=%s original_status=%d collection_status=%d archive_status=%d upload_status=%d\n' \
    "$prepare_outcome" "$original_status" "$capture_status" "$archive_status" "$upload_status"
  ((capture_status == 0 && archive_status == 0 && upload_status == 0))
}
cleanup() {
  local original_status=$?
  trap - EXIT
  set +e
  if ((original_status != 0)) && $prepare_active; then
    capture_prepare "$original_status" || echo 'Preparation diagnostics also failed' >&2
  fi
  prepare_command bash "$stack" stop || echo 'Stack cleanup also failed' >&2
  stop_stub
  rm -f -- "$COMPARE_SCRATCH/stub-private.log"
  exit "$original_status"
}
start_stub() {
  local cert=$1 latency=$2 i
  "$LOADTEST_ROOT/bin/loadgen" stub-embed -listen "$stub_addr" -key-file "$COMPARE_SCRATCH/stub.key" \
    -cert-out "$cert" -latency "$latency" &
  stub_pid=$!
  for ((i = 0; i < 50; i++)); do
    [ ! -s "$cert" ] || break
    kill -0 "$stub_pid" || exit 1
    sleep 0.1
  done
  [ -s "$cert" ] || { echo "stub did not write its TLS certificate: $cert" >&2; exit 1; }
}
write_stub_env() {
  local env_file=$1 cert=$2 quota=$3
  cat >"$env_file" <<EOF
DISPATCH_EMBEDDER=azure
DISPATCH_AZURE_EMBED_ENDPOINT=https://$stub_addr
DISPATCH_AZURE_EMBED_KEY=$stub_key
DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE=$quota
SSL_CERT_FILE=$cert
EOF
}
# prepare_command [--gate] COMMAND...: run one preparation command. Under --prepare-only its output
# goes to a private file and only prepare-log.jq's sanitized records of it are printed. In every
# other mode it prints as it runs, as it always has; with --gate (stack.sh replay-prepare) a copy
# also goes to the private file. Where a --gate command fails, its block-index gate record is
# derived from that file into prepare-gate.json for the failure capture (prepare-diagnostics.sh).
prepare_command() {
  local gate=false
  if [[ ${1:-} == --gate ]]; then gate=true; shift; fi
  if ! $prepare_only && ! $gate; then "$@"; return; fi
  local rc=0 sanitizer_status=0 private_log=$COMPARE_SCRATCH/prepare-command-private.log
  local safe_log=$COMPARE_SCRATCH/prepare-command-safe.jsonl
  if $prepare_only; then
    "$@" >"$private_log" 2>&1 || rc=$?
  else
    # The status file holds the command's status, which a pipeline through tee would not give.
    { s=0; "$@" 2>&1 || s=$?; printf '%d\n' "$s" >"$private_log.status"; } | tee -- "$private_log"
    read -r rc <"$private_log.status"
    rm -f -- "$private_log.status"
  fi
  if $prepare_only || ((rc != 0)); then
    timeout -k 2 20 jq -Rc -f "$loadtest/jobs/prepare-log.jq" "$private_log" \
      >"$safe_log" 2>/dev/null || sanitizer_status=$?
    if $prepare_only; then cat -- "$safe_log"; fi
    if $gate && ((rc != 0)); then
      jq -s 'map(select(.message_class=="stack.sh: block-index backfill timeout" or
                       .message_class=="stack.sh: dispatch exited during block-index backfill")) | last // null' \
        "$safe_log" >"$COMPARE_SCRATCH/prepare-gate.json"
    fi
    rm -f -- "$safe_log"
  fi
  rm -f -- "$private_log"
  # A sanitizer that fails withholds the rest of the command's output and says so; the command's
  # own status alone decides whether the preparation failed and its failure capture runs.
  if ((sanitizer_status != 0)); then
    printf 'Preparation command output sanitization failed (status %d); the rest of its output is withheld\n' "$sanitizer_status" >&2
  fi
  return "$rc"
}
prepare_template() {
  prepare_command bash "$stack" start
  prepare_command bash "$stack" replay-get --from-dir "$parts"
  prepare_command --gate bash "$stack" replay-prepare
}
trap cleanup EXIT
export metadata storage out_prefix BUILD_BUCKET
prepare_active=true
prepare_commit=$BASE_COMMIT
LOADTEST_DISPATCH_COMMIT=$BASE_COMMIT prepare_command bash "$stack" setup
# A local test key, not a credential for a remote service.
stub_key=replay-local-stub
printf '%s\n' "$stub_key" >"$COMPARE_SCRATCH/stub.key"
write_stub_env "$LOADTEST_DISPATCH_ENV" "$COMPARE_SCRATCH/stub.pem" 1000000
# The prepare drains the seed's embedding backlog, which it does not measure. At 1,000,000 tokens a
# minute the base build had embedded 52,416 texts in 37 minutes and still owed more at the drain's
# 1,800 s bound, so the prepare runs Dispatch with a quota that does not pace it and a stub that
# answers at once; the measured steps keep the quota above.
write_stub_env "$LOADTEST_PREPARE_DISPATCH_ENV" "$COMPARE_SCRATCH/stub-prepare.pem" 100000000
if $prepare_only; then
  start_stub "$COMPARE_SCRATCH/stub-prepare.pem" 0s >"$COMPARE_SCRATCH/stub-private.log" 2>&1
else
  start_stub "$COMPARE_SCRATCH/stub-prepare.pem" 0s
fi
LOADTEST_DISPATCH_COMMIT=$BASE_COMMIT LOADTEST_PG_DIRECT=${LOADTEST_PG_DIRECT-1} prepare_template
if $prepare_only; then
  # This is not a failed-state capture. Success preserves metadata only, without SQL or an archive.
  prepare_active=false
  result_dir=$COMPARE_SCRATCH/prepare-result
  metadata_status=0
  timeout -k 2 120 bash "$loadtest/jobs/prepare-diagnostics.sh" --metadata-only \
    "$result_dir" "$BASE_COMMIT" 0 diagnostic-not-reproduced || metadata_status=$?
  if ((metadata_status != 0)); then
    printf 'Preparation succeeded, but diagnostic metadata failed (status %d). No failed-state capture ran.\n' "$metadata_status" >&2
    exit "$metadata_status"
  fi
  metadata_upload_status=0
  timeout -k 2 90 bash -c "set -euo pipefail; $(declare -f gcs upload); upload \"\$@\"" prepare-result-upload \
    prepare-result.json "$result_dir/result.json" application/json || metadata_upload_status=$?
  if ((metadata_upload_status != 0)); then
    printf 'Preparation succeeded, but diagnostic metadata upload failed (status %d). No failed-state capture ran.\n' "$metadata_upload_status" >&2
    exit "$metadata_upload_status"
  fi
  printf 'Preparation-only diagnostic: preparation succeeded (diagnostic-not-reproduced). No measured slots ran.\n'
  exit 0
fi
prepare_active=false
if ! $calibrate; then
  prepare_active=true
  prepare_commit=$HEAD_COMMIT
  LOADTEST_DISPATCH_COMMIT=$HEAD_COMMIT bash "$stack" setup
  LOADTEST_DISPATCH_COMMIT=$HEAD_COMMIT LOADTEST_PG_DIRECT=${LOADTEST_PG_DIRECT-1} prepare_template
  prepare_active=false
fi

# The steps reuse the prepared templates. If one is missing, refuse to start its prepare
# instead of draining the seed against the delayed stub.
rm -- "$LOADTEST_PREPARE_DISPATCH_ENV"
# Dispatch includes the endpoint's host and port in the model identity. Keep them so the
# measured steps use the seed vectors rather than discarding and re-embedding them.
start_step_stub() {
  stop_stub
  rm -f -- "$COMPARE_SCRATCH/stub.pem"
  start_stub "$COMPARE_SCRATCH/stub.pem" "$stub_latency"
}
start_step_stub

archive_step() {
  local name=$1 out=$LOADTEST_ROOT/runs archive=$COMPARE_SCRATCH/$1.tar.gz
  local paths=()
  [ ! -d "$out/$name" ] || paths+=("$name")
  [ ! -f "$out/$name.not-run.json" ] || paths+=("$name.not-run.json")
  ((${#paths[@]})) || { echo "$name left no step directory or refusal" >&2; return 1; }
  tar -czf "$archive" -C "$out" -- "${paths[@]}"
  upload "$name.tar.gz" "$archive"
  rm -- "$archive"
  df -h "$COMPARE_SCRATCH"
}

saturations=0
if $calibrate; then
  for ((i = 1; ; i++)); do
    run_slot "pilot-$i" "$BASE_COMMIT"
    check_backlog
    if [[ $enough == true ]]; then break; fi
    seconds=$(( ${stub_latency%s} * 2 ))
    if ((seconds >= 60)); then
      echo "no backlog at $stub_latency; doubling would reach Dispatch's 60s Azure deadline" >&2
      exit 64
    fi
    stub_latency=${seconds}s
    printf 'Pilot had no backlog at window end; repeating at %s\n' "$stub_latency"
    start_step_stub
  done
  signal_paths=()
  for i in 1 2 3; do
    run_slot "cal-$i" "$BASE_COMMIT" 1
    check_backlog
    if [[ $enough != true ]]; then
      echo "cal-$i: no measured embedding backlog at $stub_latency; repeat at a longer common latency" >&2
      exit 64
    fi
    signal_paths+=("$completed_step/load-signal.json")
  done
  bound=$("$LOADTEST_ROOT/bin/loadgen" load-signal-bound "${signal_paths[@]}")
  # The percentile is the observed count at rank ceil(p * n), starting at one.
  jq -es --arg latency "$stub_latency" --arg rate "$REPLAY_RATE" --arg rng_seed "$REPLAY_RNG_SEED" \
    --arg gomaxprocs "$REPLAY_GOMAXPROCS" --argjson bound "$bound" '
      def rank($p): .[((length * $p | ceil) - 1)];
      if length != 3 or any(.[]; length == 0) then error("a calibration step has no in-window load-signal readings")
      else [ .[][] | .count ] | sort
      | {stub_latency: $latency, rate: $rate, rng_seed: $rng_seed, gomaxprocs: $gomaxprocs,
         samples: length, p50: rank(0.5), p95: rank(0.95), p99: rank(0.99), max: .[-1], bound: $bound}
      end
    ' "${signal_paths[@]}" >"$COMPARE_SCRATCH/calibration.json"
  upload calibration.json "$COMPARE_SCRATCH/calibration.json" application/json
else
  run_comparison
fi
