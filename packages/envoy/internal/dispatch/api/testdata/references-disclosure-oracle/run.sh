#!/usr/bin/env bash
set -euo pipefail

: "${DISCLOSURE_ORACLE_BASE_BINARY:?Set the absolute path of the prebuilt base API test executable}"
: "${DISCLOSURE_ORACLE_HEAD_BINARY:?Set the absolute path of the prebuilt head API test executable}"
: "${DISCLOSURE_ORACLE_BASE_REVISION:?Set the revision recorded by the base build action}"
: "${DISCLOSURE_ORACLE_BASE_SHA256:?Set the digest recorded by the base build action}"
: "${DISCLOSURE_ORACLE_SERVER:?Use an isolated test PostgreSQL server whose role may create databases}"

if [[ "$DISCLOSURE_ORACLE_BASE_REVISION" != cd8b69e8f5daf7356720aa54f83f85ff807baef1 ]]; then
  printf '%s\n' 'The base executable must be built from cd8b69e8f5daf7356720aa54f83f85ff807baef1.' >&2
  exit 2
fi
for executable in "$DISCLOSURE_ORACLE_BASE_BINARY" "$DISCLOSURE_ORACLE_HEAD_BINARY"; do
  if [[ "$executable" != /* || ! -x "$executable" ]]; then
    printf 'Not an absolute executable path: %s\n' "$executable" >&2
    exit 2
  fi
done
if cmp -s "$DISCLOSURE_ORACLE_BASE_BINARY" "$DISCLOSURE_ORACLE_HEAD_BINARY"; then
  printf '%s\n' 'The base and head inputs are the same executable, not a historical comparison.' >&2
  exit 2
fi
printf '%s  %s\n' "$DISCLOSURE_ORACLE_BASE_SHA256" "$DISCLOSURE_ORACLE_BASE_BINARY" | sha256sum --check --status

if [[ -n "${DISCLOSURE_ORACLE_OUTPUT_DIR:-}" ]]; then
  if [[ "$DISCLOSURE_ORACLE_OUTPUT_DIR" != /* ]]; then
    printf '%s\n' 'DISCLOSURE_ORACLE_OUTPUT_DIR must be absolute.' >&2
    exit 2
  fi
  mkdir -p "$DISCLOSURE_ORACLE_OUTPUT_DIR"
  shopt -s nullglob dotglob
  entries=("$DISCLOSURE_ORACLE_OUTPUT_DIR"/*)
  shopt -u nullglob dotglob
  if [[ "${#entries[@]}" != 0 ]]; then
    printf '%s\n' 'DISCLOSURE_ORACLE_OUTPUT_DIR must be empty.' >&2
    exit 2
  fi
  work=$DISCLOSURE_ORACLE_OUTPUT_DIR
else
  work=$(mktemp -d)
fi
printf 'Disclosure oracle output: %s\n' "$work"
identity=$(mktemp -d)
suffix=${identity##*/}
suffix=${suffix//[^a-zA-Z0-9]/_}
rmdir "$identity"
created=()

run() {
  local executable=$1 mode=$2 world=$3 output=$4 log
  log="$work/$world.$output.$mode.log"
  if ! DISCLOSURE_ORACLE_MODE="$mode" \
    DISCLOSURE_ORACLE_WORLD="$world" \
    DISCLOSURE_ORACLE_DATABASE="disclosure_${suffix}_${world}" \
    DISCLOSURE_ORACLE_MANIFEST="$work/$world.manifest.json" \
    DISCLOSURE_ORACLE_PLAN="$work/$world.plan.json" \
    DISCLOSURE_ORACLE_OUTPUT="$work/$world.$output.jsonl" \
    DISCLOSURE_ORACLE_BASELINE="$work/$world.base1.jsonl" \
    DISCLOSURE_ORACLE_ERROR_BASELINE="$work/$world.base-broken-${DISCLOSURE_ORACLE_BROKEN_DIRECTION:-none}.jsonl" \
    "$executable" -test.run '^TestEachDisclosureFormAnswersAsTheWholeRead$' -test.timeout=20m -test.v > "$log" 2>&1; then
    cat "$log" >&2
    return 1
  fi
  case $(<"$log") in
    *'--- PASS: TestEachDisclosureFormAnswersAsTheWholeRead '*) ;;
    *) cat "$log" >&2; return 1 ;;
  esac
}

cleanup() {
  local world status=0
  for world in "${created[@]}"; do
    run "$DISCLOSURE_ORACLE_HEAD_BINARY" drop "$world" dropped || status=1
  done
  if [[ "$status" != 0 ]]; then
    printf 'A test database could not be dropped; inspect %s.\n' "$work" >&2
    exit 1
  fi
}
trap cleanup EXIT

for world in access reserved; do
  run "$DISCLOSURE_ORACLE_HEAD_BINARY" create "$world" created
  created+=("$world")
  run "$DISCLOSURE_ORACLE_HEAD_BINARY" seed "$world" seeded
  run "$DISCLOSURE_ORACLE_BASE_BINARY" plan "$world" planned
  run "$DISCLOSURE_ORACLE_BASE_BINARY" capture "$world" base1
  run "$DISCLOSURE_ORACLE_HEAD_BINARY" capture "$world" head
  run "$DISCLOSURE_ORACLE_BASE_BINARY" capture "$world" base2
  if ! cmp "$work/$world.base1.jsonl" "$work/$world.base2.jsonl"; then
    printf '%s: the base changed between captures; historical comparison is invalid.\n' "$world" >&2
    exit 1
  fi
  if ! cmp "$work/$world.base1.jsonl" "$work/$world.head.jsonl"; then
    printf '%s: response status, bytes or ETag differ from the pinned base.\n' "$world" >&2
    exit 1
  fi
  printf '%s: base stability and historical equality passed.\n' "$world"
done

for direction in out in; do
  run "$DISCLOSURE_ORACLE_HEAD_BINARY" "break-$direction" access broken
  DISCLOSURE_ORACLE_BROKEN_DIRECTION="$direction" run "$DISCLOSURE_ORACLE_BASE_BINARY" capture-errors access "base-broken-$direction"
  DISCLOSURE_ORACLE_BROKEN_DIRECTION="$direction" run "$DISCLOSURE_ORACLE_HEAD_BINARY" check-errors access "errors-$direction"
  run "$DISCLOSURE_ORACLE_HEAD_BINARY" "restore-$direction" access "restored-$direction"
  run "$DISCLOSURE_ORACLE_HEAD_BINARY" capture access "restored-$direction"
  cmp "$work/access.base1.jsonl" "$work/access.restored-$direction.jsonl"
done

run "$DISCLOSURE_ORACLE_HEAD_BINARY" mutate access mutated
run "$DISCLOSURE_ORACLE_BASE_BINARY" capture-mutated access base-mutated
if cmp -s "$work/access.base1.jsonl" "$work/access.base-mutated.jsonl"; then
  printf '%s\n' 'Sensitivity control failed: an additional citation changed no captured response.' >&2
  exit 1
fi
printf '%s\n' 'Disclosure oracle passed: exact historical equality, stable base, changed-citation sensitivity and page-local loader errors.'
