#!/usr/bin/env bash
set -euo pipefail

: "${DISCLOSURE_NAMES_GREEN_BINARY:?Set the absolute path of the prebuilt temporary-probe API test executable}"
: "${DISCLOSURE_NAMES_PLAIN_MUTANT:?Set the prebuilt probe executable with name-all-plain-candidates.patch}"
: "${DISCLOSURE_NAMES_CLASS_MUTANT:?Set the prebuilt probe executable with name-all-class-candidates.patch}"
: "${DISCLOSURE_NAMES_COUNTS_MUTANT:?Set the prebuilt probe executable with name-count-candidates.patch}"
: "${DISPATCH_TEST_DATABASE_URL:?Use the isolated test PostgreSQL service}"

if [[ -n "${DISCLOSURE_NAMES_OUTPUT_DIR:-}" ]]; then
  if [[ "$DISCLOSURE_NAMES_OUTPUT_DIR" != /* ]]; then
    printf '%s\n' 'DISCLOSURE_NAMES_OUTPUT_DIR must be absolute.' >&2
    exit 2
  fi
  mkdir -p "$DISCLOSURE_NAMES_OUTPUT_DIR"
  shopt -s nullglob dotglob
  entries=("$DISCLOSURE_NAMES_OUTPUT_DIR"/*)
  shopt -u nullglob dotglob
  if [[ "${#entries[@]}" != 0 ]]; then
    printf '%s\n' 'DISCLOSURE_NAMES_OUTPUT_DIR must be empty.' >&2
    exit 2
  fi
  work=$DISCLOSURE_NAMES_OUTPUT_DIR
else
  work=$(mktemp -d)
fi
printf 'Disclosure naming output: %s\n' "$work"
for executable in "$DISCLOSURE_NAMES_GREEN_BINARY" "$DISCLOSURE_NAMES_PLAIN_MUTANT" "$DISCLOSURE_NAMES_CLASS_MUTANT" "$DISCLOSURE_NAMES_COUNTS_MUTANT"; do
  if [[ "$executable" != /* || ! -x "$executable" ]]; then
    printf 'Not an absolute executable path: %s\n' "$executable" >&2
    exit 2
  fi
done
"$DISCLOSURE_NAMES_GREEN_BINARY" -test.run '^(TestTheSummaryNamesOnlyTheRowsItAnswers|TestAPlainReferencePageNamesOnlyItsWindow|TestDisclosureHTTPNamesOnlyAnsweredRows)$' -test.timeout=10m -test.v > "$work/green.log" 2>&1 || {
  cat "$work/green.log"
  exit 1
}
green=$(<"$work/green.log")
case "$green" in
  *'--- SKIP:'*) cat "$work/green.log"; exit 1 ;;
esac
for test in TestTheSummaryNamesOnlyTheRowsItAnswers TestAPlainReferencePageNamesOnlyItsWindow TestDisclosureHTTPNamesOnlyAnsweredRows; do
  case "$green" in
    *"--- PASS: $test "*) ;;
    *) cat "$work/green.log"; exit 1 ;;
  esac
done

for mutation in PLAIN CLASS COUNTS; do
  variable="DISCLOSURE_NAMES_${mutation}_MUTANT"
  executable=${!variable}
  if cmp -s "$DISCLOSURE_NAMES_GREEN_BINARY" "$executable"; then
    printf '%s uses the green executable, not its mutation.\n' "$mutation" >&2
    exit 2
  fi
  if "$executable" -test.run '^TestDisclosureHTTPNamesOnlyAnsweredRows$' -test.timeout=10m -test.v > "$work/$mutation.log" 2>&1; then
    printf '%s mutation unexpectedly passed.\n' "$mutation" >&2
    exit 1
  fi
  output=$(<"$work/$mutation.log")
  case "$output" in
    *'--- FAIL: TestDisclosureHTTPNamesOnlyAnsweredRows'*'FAIL'*) ;;
    *) cat "$work/$mutation.log"; exit 1 ;;
  esac
  case "$output" in
    *'want only the answered rows'*|*'want no names'*) ;;
    *) cat "$work/$mutation.log"; exit 1 ;;
  esac
  printf '%s: named naming-work failure observed.\n' "$mutation"
done
printf '%s\n' 'Disclosure naming passed, with all three named mutations rejected.'
