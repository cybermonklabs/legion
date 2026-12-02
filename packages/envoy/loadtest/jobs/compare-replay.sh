#!/usr/bin/env bash
# Runs in the comparison Job, after it clones the public repository at HEAD_COMMIT.
set -euo pipefail

: "${LABEL_DOMAIN:?}" "${BUILD_BUCKET:?}" "${COMPARE_RUN:?}" "${COMPARE_POD_UID:?}" "${COMPARE_SCRATCH:?}"
: "${BASE_COMMIT:?}" "${HEAD_COMMIT:?}" "${REPLAY_RATE:?}" "${REPLAY_RNG_SEED:?}" "${REPLAY_GOMAXPROCS:?}"
[[ $COMPARE_RUN =~ ^[A-Za-z0-9][A-Za-z0-9._-]*$ ]] || { echo 'COMPARE_RUN must be a path component' >&2; exit 2; }
[[ $COMPARE_POD_UID =~ ^[0-9a-f-]+$ ]] || { echo 'COMPARE_POD_UID is not a pod UID' >&2; exit 2; }
for tool in go uv gcc jq curl flock taskset git tar; do
  command -v "$tool" >/dev/null || { echo "toolchain image is missing $tool" >&2; exit 2; }
done
((EUID != 0)) || { echo 'Postgres will not initialize as root' >&2; exit 2; }

export LOADTEST_SRC=$COMPARE_SCRATCH/src LOADTEST_ROOT=$COMPARE_SCRATCH/stack
export TMPDIR=$COMPARE_SCRATCH/tmp GOCACHE=$COMPARE_SCRATCH/go-build GOMODCACHE=$COMPARE_SCRATCH/go-mod
export GOFLAGS=-p=4 GOWORK=off LOADTEST_REPLAY_ISSUE=INFRA-639
export LOADTEST_GOMAXPROCS=$REPLAY_GOMAXPROCS
export LOADTEST_DISPATCH_ENV=$COMPARE_SCRATCH/stub.env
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
  local name=$1 file=$2 encoded
  encoded=$(jq -rn --arg name "$out_prefix/$name" '$name | @uri')
  gcs --max-time 900 --request POST --upload-file "$file" --output /dev/null \
    --header 'Content-Type: application/gzip' \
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
cleanup() {
  bash "$stack" stop || true
  if [ -n "$stub_pid" ]; then
    kill "$stub_pid" 2>/dev/null || true
    wait "$stub_pid" || true
  fi
}
trap cleanup EXIT
LOADTEST_DISPATCH_COMMIT=$BASE_COMMIT bash "$stack" setup
# A local test key, not a credential for a remote service. Both builds share this stub and budget.
printf '%s\n' 'replay-local-stub' >"$COMPARE_SCRATCH/stub.key"
"$LOADTEST_ROOT/bin/loadgen" stub-embed -listen 127.0.0.1:8443 -key-file "$COMPARE_SCRATCH/stub.key" \
  -cert-out "$COMPARE_SCRATCH/stub.pem" &
stub_pid=$!
for ((i = 0; i < 50; i++)); do
  [ ! -s "$COMPARE_SCRATCH/stub.pem" ] || break
  kill -0 "$stub_pid" || exit 1
  sleep 0.1
done
[ -s "$COMPARE_SCRATCH/stub.pem" ] || { echo 'stub did not write its TLS certificate' >&2; exit 1; }
cat >"$LOADTEST_DISPATCH_ENV" <<EOF
DISPATCH_EMBEDDER=azure
DISPATCH_AZURE_EMBED_ENDPOINT=https://127.0.0.1:8443
DISPATCH_AZURE_EMBED_KEY=replay-local-stub
DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE=1000000
SSL_CERT_FILE=$COMPARE_SCRATCH/stub.pem
EOF
# The prepare drains the seed's embedding backlog, which it does not measure. At 1,000,000 tokens a
# minute the base build had embedded 52,416 texts in 37 minutes and still owed more at the drain's
# 1,800 s bound (run infra7301-d726ee3e, 2026-12-02), so the prepare runs Dispatch with a quota
# that does not pace it; the six steps keep the quota above.
export LOADTEST_PREPARE_DISPATCH_ENV=$COMPARE_SCRATCH/stub-prepare.env
sed 's/^DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE=.*/DISPATCH_AZURE_EMBED_TOKENS_PER_MINUTE=100000000/' \
  "$LOADTEST_DISPATCH_ENV" >"$LOADTEST_PREPARE_DISPATCH_ENV"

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
run_slot() {
  local name=$1 commit=$2 rc summary
  while :; do
    rc=0
    bash "$loadtest/run-step.sh" "$name" --replay --dispatch-commit "$commit" --from-dir "$parts" \
      --rate "$REPLAY_RATE" --rng-seed "$REPLAY_RNG_SEED" --gomaxprocs "$REPLAY_GOMAXPROCS" || rc=$?
    archive_step "$name"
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
    return 0
  done
}

for i in 1 2 3; do
  run_slot "base-$i" "$BASE_COMMIT"
  run_slot "head-$i" "$HEAD_COMMIT"
done
