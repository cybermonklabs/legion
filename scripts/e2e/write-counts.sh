#!/usr/bin/env bash
# write-counts.sh: cf-write-counts, the check of the write counts of embeddings, against real
# envoy-dispatch processes built from this checkout and against its compiled wrong builds. Run it
# only in a builds Job: scripts/e2e/docs/write-counts.md says what it needs and how it runs.
#
# Usage: DATABASE_URL=<loopback PostgreSQL 18> TMPDIR=<disk> scripts/e2e/write-counts.sh --output <empty absolute directory>
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
output=''
while [ "$#" -gt 0 ]; do
  case "$1" in
    --output) output=${2:?--output needs an absolute directory}; shift 2 ;;
    *) echo "usage: write-counts.sh --output <absolute directory>" >&2; exit 2 ;;
  esac
done
[[ "$output" = /* ]] || { echo '--output must be absolute' >&2; exit 2; }
: "${TMPDIR:?set TMPDIR to disk-backed scratch}"
# shellcheck source-path=SCRIPTDIR source=lib/loopback-dsn.sh
. "$root/scripts/e2e/lib/loopback-dsn.sh"
# shellcheck source-path=SCRIPTDIR source=lib/run-verdict.sh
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
mkdir -p "$output/bin" "$output/builds" "$output/arms"

# arm_pid maps each running arm's label to its driver's process id: every driver is this shell's
# own child, so the teardown stops each by its id.
declare -A arm_pid=()

# teardown stops each driver still running, SIGTERM first, which cancels its context and so stops
# its server, then SIGKILL after 60 s, and waits for it.
teardown() {
  local label pid tries
  for label in "${!arm_pid[@]}"; do
    pid=${arm_pid[$label]}
    kill -TERM "$pid" 2> /dev/null || continue
    for ((tries = 0; tries < 60; tries++)); do
      kill -0 "$pid" 2> /dev/null || break
      sleep 1
    done
    kill -KILL "$pid" 2> /dev/null || :
    wait "$pid" 2> /dev/null || :
    echo "stopped the driver of $label" >&2
  done
}

cleanup() {
  local status=$1
  trap - EXIT
  teardown
  run_verdict "$status" "PASS cf-write-counts; evidence: $output" "FAIL cf-write-counts; evidence: $output"
}
trap 'cleanup "$?"' EXIT

head=$(git -C "$root" rev-parse HEAD)
printf 'head=%s\n' "$head" | tee "$output/source.txt"

# build <label> <target> [go build flags...] builds one binary into $output/bin and records its
# SHA-256 once the build succeeded.
build() {
  local label=$1 target=$2
  shift 2
  echo "stage=build-$label begin at=$(date -u +%Y-%m-%dT%H:%M:%SZ)"
  go -C "$root/packages/envoy" build "$@" -o "$output/bin/$label" "$target" > "$output/builds/$label.log" 2>&1 ||
    { cat "$output/builds/$label.log" >&2; echo "stage=build-$label end status=failure" >&2; return 1; }
  sha256sum "$output/bin/$label" | tee -a "$output/binary-sha256.txt"
  echo "stage=build-$label end status=success"
}

build dispatch-head ./cmd/dispatchd
build write-counts-test ./cmd/dispatch-write-counts-test
"$output/bin/write-counts-test" --mode mutants --root "$root" --output "$output/wrong-builds"
cat "$output/wrong-builds/wrong-builds.tsv"
# Each wrong build's driver is built from the same overlay as its server, so case i races the
# build's own install code, the function its server runs.
while IFS=$'\t' read -r name _ _ _ overlay _; do
  build "dispatch-$name" ./cmd/dispatchd -overlay "$overlay"
  build "write-counts-test-$name" ./cmd/dispatch-write-counts-test -overlay "$overlay"
done < "$output/wrong-builds/wrong-builds.tsv"

# arm <label> <binary> <driver> <case> starts the driver on one binary in the background, its
# lines in arms/<label>.log.
arm() {
  local label=$1 binary=$2 driver=$3 which=$4
  "$output/bin/$driver" --mode cases --case "$which" --binary "$output/bin/$binary" \
    --root "$root" --output "$output/arms/$label" < /dev/null > "$output/arms/$label.log" 2>&1 &
  arm_pid[$label]=$!
}

# finish <label> waits for one arm, writes its driver's exit status to arms/<label>.exit, whatever
# it is, and prints its lines.
finish() {
  local label=$1 status=0
  wait "${arm_pid[$label]}" || status=$?
  unset "arm_pid[$label]"
  printf '%s\n' "$status" > "$output/arms/$label.exit"
  echo "arm=$label exit=$status"
  cat "$output/arms/$label.log"
}

# The head runs every case, its case c waiting for an hour boundary of the database's clock; the
# wrong builds that fail case c wait for it beside it. The other wrong builds run one after
# another meanwhile, so at most fourteen servers share the scratch server.
arm head dispatch-head write-counts-test all
waiting=()
while IFS=$'\t' read -r name which _ _ _ _; do
  if [ "$which" = c ]; then
    arm "$name" "dispatch-$name" "write-counts-test-$name" c
    waiting+=("$name")
  fi
done < "$output/wrong-builds/wrong-builds.tsv"
while IFS=$'\t' read -r name which _ _ _ _; do
  if [ "$which" != c ]; then
    arm "$name" "dispatch-$name" "write-counts-test-$name" "$which"
    finish "$name"
  fi
done < "$output/wrong-builds/wrong-builds.tsv"
finish head
for name in "${waiting[@]}"; do finish "$name"; done

# The head must pass every case. Each wrong build must exit 1 with its case failed on every
# predicate it must fail, on no predicate outside those and the ones it may also fail, and on no
# other cause: a build, boot or SQL failure records an error, which is never a rejection.
failed=0
[ "$(cat "$output/arms/head.exit")" = 0 ] || { echo "the head failed (exit $(cat "$output/arms/head.exit"))" >&2; failed=1; }
for which in i triggers a b c e f g; do
  jq -e '.pass == true' "$output/arms/head/$which/verdict.json" > /dev/null ||
    { echo "the head failed case $which" >&2; failed=1; }
done
rejected=()
while IFS=$'\t' read -r name which fails may _ _; do
  verdict="$output/arms/$name/$which/verdict.json"
  if [ "$(cat "$output/arms/$name.exit")" = 1 ] &&
    jq -e --arg fails "$fails" --arg may "$may" '
      ($fails | split(",")) as $must | ($may | split(",") | map(select(. != "-"))) as $also
      | [.failures[]?.predicate] as $got
      | .pass == false and (.error // "") == ""
        and all($must[]; . as $p | $got | index($p))
        and all($got[]; . as $p | ($must + $also) | index($p))' "$verdict" > /dev/null; then
    echo "rejected $name: case $which failed on $(jq -c '[.failures[].predicate]' "$verdict")"
    rejected+=("$name")
  else
    echo "$name was not rejected as wanted in case $which: must fail $fails, may also fail $may (exit $(cat "$output/arms/$name.exit")): $(jq -c '{pass, error, failed: [.failures[]?.predicate]}' "$verdict" 2> /dev/null || echo 'no verdict')" >&2
    failed=1
  fi
done < "$output/wrong-builds/wrong-builds.tsv"
# Every wrong build the table names must be rejected, and the table must name some: an empty table
# rejects nothing and proves nothing.
builds=$(grep -c . "$output/wrong-builds/wrong-builds.tsv" || :)
if [ "${builds:-0}" -eq 0 ] || [ "${#rejected[@]}" -ne "$builds" ]; then
  echo "rejected ${#rejected[@]} of ${builds:-0} wrong builds; want every one of at least one" >&2
  failed=1
fi
[ "$failed" = 0 ]
names=$(printf '%s\n' "${rejected[@]}" | jq -R . | jq -sc .)
printf '{"check":"cf-write-counts","head":"%s","pass":true,"cases":["i","triggers","a","b","c","e","f","g"],"wrong_builds_rejected":%s}\n' "$head" "$names" | tee "$output/verdict.json"
run_end
