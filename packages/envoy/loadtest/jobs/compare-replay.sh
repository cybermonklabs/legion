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
stub_latency=
while (($#)); do
  case $1 in
    --calibrate) calibrate=true; shift ;;
    --stub-latency) stub_latency=${2:?--stub-latency needs a duration}; shift 2 ;;
    *) echo "unknown argument: $1" >&2; exit 2 ;;
  esac
done
# Dispatch's Azure request deadline is 60 s. Whole seconds also let the pilot double the delay.
[[ $stub_latency =~ ^([1-9]|[1-5][0-9])s$ ]] ||
  { echo '--stub-latency must be a whole number of seconds from 1s through 59s' >&2; exit 2; }

: "${LABEL_DOMAIN:?}" "${BUILD_BUCKET:?}" "${COMPARE_RUN:?}" "${COMPARE_POD_UID:?}" "${COMPARE_SCRATCH:?}"
: "${BASE_COMMIT:?}" "${HEAD_COMMIT:?}" "${REPLAY_RATE:?}" "${REPLAY_RNG_SEED:?}" "${REPLAY_GOMAXPROCS:?}"
if ! $calibrate && [[ ! ${REPLAY_WINDOW_END_BURST:-} =~ ^[1-9][0-9]*$ ]]; then
  echo 'REPLAY_WINDOW_END_BURST is required in compare mode and must be a positive whole number' >&2
  exit 2
fi
[[ $COMPARE_RUN =~ ^[A-Za-z0-9][A-Za-z0-9._-]*$ ]] || { echo 'COMPARE_RUN must be a path component' >&2; exit 2; }
[[ $COMPARE_POD_UID =~ ^[0-9a-f-]+$ ]] || { echo 'COMPARE_POD_UID is not a pod UID' >&2; exit 2; }
for tool in go uv gcc jq curl flock taskset git tar; do
  command -v "$tool" >/dev/null || { echo "toolchain image is missing $tool" >&2; exit 2; }
done
((EUID != 0)) || { echo 'Postgres will not initialize as root' >&2; exit 2; }

printf 'Embedding stub latency: prepare 0s, initial replay steps %s\n' "$stub_latency"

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
  token=$(curl -q -fsS --max-time 15 -H 'Metadata-Flavor: Google' "$metadata" | jq -er '.access_token | select(length > 0)')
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
    "$storage/upload/storage/v1/b/$BUILD_BUCKET/o?uploadType=media&ifGenerationMatch=0&name=$encoded"
  printf 'Uploaded %s/%s\n' "$out_prefix" "$name"
}

gcs --max-time 120 --output "$parts/staged.jsonl" "$(object_url "$in_prefix/staged.jsonl")?alt=media"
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
cleanup() {
  bash "$stack" stop || true
  stop_stub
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
prepare_template() {
  bash "$stack" start
  bash "$stack" replay-get --from-dir "$parts"
  bash "$stack" replay-prepare
}
trap cleanup EXIT
LOADTEST_DISPATCH_COMMIT=$BASE_COMMIT bash "$stack" setup
# A local test key, not a credential for a remote service.
stub_key=replay-local-stub
printf '%s\n' "$stub_key" >"$COMPARE_SCRATCH/stub.key"
write_stub_env "$LOADTEST_DISPATCH_ENV" "$COMPARE_SCRATCH/stub.pem" 1000000
# The prepare drains the seed's embedding backlog, which it does not measure. At 1,000,000 tokens a
# minute the base build had embedded 52,416 texts in 37 minutes and still owed more at the drain's
# 1,800 s bound (run infra7301-d726ee3e, 2026-12-02), so the prepare runs Dispatch with a quota
# that does not pace it and a stub that answers at once; the measured steps keep the quota above.
write_stub_env "$LOADTEST_PREPARE_DISPATCH_ENV" "$COMPARE_SCRATCH/stub-prepare.pem" 100000000
start_stub "$COMPARE_SCRATCH/stub-prepare.pem" 0s
LOADTEST_DISPATCH_COMMIT=$BASE_COMMIT LOADTEST_PG_DIRECT=${LOADTEST_PG_DIRECT-1} prepare_template
if ! $calibrate; then
  LOADTEST_DISPATCH_COMMIT=$HEAD_COMMIT bash "$stack" setup
  LOADTEST_DISPATCH_COMMIT=$HEAD_COMMIT LOADTEST_PG_DIRECT=${LOADTEST_PG_DIRECT-1} prepare_template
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
