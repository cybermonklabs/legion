#!/usr/bin/env bash
set -euo pipefail

: "${TEST_SRCDIR:?Start this proof with bazel run}"
: "${TEST_WORKSPACE:?Start this proof with bazel run}"
: "${DISPATCH_TEST_DATABASE_URL:?The proof needs its declared PostgreSQL service}"
root="$TEST_SRCDIR/$TEST_WORKSPACE"
runner="$root/packages/envoy/internal/dispatch/api/testdata/references-disclosure-oracle"
export GO_TEST_RUN_FROM_BAZEL=1
case "${DISCLOSURE_PROOF_MODE:?Set the declared proof mode}" in
oracle)
  base="$root/${DISCLOSURE_BUILD_BASE:?Set the declared historical build}"
  export DISCLOSURE_ORACLE_BASE_BINARY="$base/api.test"
  export DISCLOSURE_ORACLE_HEAD_BINARY="$root/${DISCLOSURE_BUILD_HEAD:?Set the declared current build}"
  while read -r key value; do
    case "$key" in
      revision) export DISCLOSURE_ORACLE_BASE_REVISION="$value" ;;
      executable) export DISCLOSURE_ORACLE_BASE_SHA256="$value" ;;
    esac
  done < "$base/provenance.txt"
  export DISCLOSURE_ORACLE_SERVER="$DISPATCH_TEST_DATABASE_URL"
  export DISCLOSURE_ORACLE_OUTPUT_DIR=${DISCLOSURE_ORACLE_OUTPUT_DIR:-${TEST_UNDECLARED_OUTPUTS_DIR:-$TEST_TMPDIR}/references-disclosure}
  status=0
  bash "$runner/run.sh" || status=$?
  if [[ "$status" != 2 ]]; then
    cp "$base/provenance.txt" "$DISCLOSURE_ORACLE_OUTPUT_DIR/base-provenance.txt"
  fi
  exit "$status"
  ;;
names)
  export DISCLOSURE_NAMES_GREEN_BINARY="$root/${DISCLOSURE_BUILD_GREEN:?Set the declared green build}/api.test"
  export DISCLOSURE_NAMES_PLAIN_MUTANT="$root/${DISCLOSURE_BUILD_PLAIN:?Set the declared plain mutation}/api.test"
  export DISCLOSURE_NAMES_CLASS_MUTANT="$root/${DISCLOSURE_BUILD_CLASS:?Set the declared class mutation}/api.test"
  export DISCLOSURE_NAMES_COUNTS_MUTANT="$root/${DISCLOSURE_BUILD_COUNTS:?Set the declared counts mutation}/api.test"
  export DISCLOSURE_NAMES_OUTPUT_DIR=${DISCLOSURE_NAMES_OUTPUT_DIR:-${TEST_UNDECLARED_OUTPUTS_DIR:-$TEST_TMPDIR}/references-names}
  status=0
  bash "$runner/run-names.sh" || status=$?
  if [[ "$status" != 2 ]]; then
    for variant in GREEN PLAIN CLASS COUNTS; do
      variable="DISCLOSURE_BUILD_$variant"
      cp "$root/${!variable}/provenance.txt" "$DISCLOSURE_NAMES_OUTPUT_DIR/$variant-provenance.txt"
    done
  fi
  exit "$status"
  ;;
*)
  printf 'Unknown disclosure proof mode: %s\n' "$DISCLOSURE_PROOF_MODE" >&2
  exit 2
  ;;
esac
