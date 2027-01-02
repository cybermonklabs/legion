#!/usr/bin/env bash
set -euo pipefail

# Each part boots its own daemon and Dispatch and makes one group of TestOwnerStepsClientLive's
# checks (OWNER_STEPS_CLIENT_PART), so each fits the small test's deadline.
parts=(planned cancelled hosts older)
part=${1:-}
if [[ $# -eq 1 && $part == --list-parts ]]; then
  printf '%s\n' "${parts[@]}"
  exit 0
fi
if [[ $part == -* ]]; then
  part=
elif [[ -n $part ]]; then
  valid=false
  for known in "${parts[@]}"; do
    if [[ $part == "$known" ]]; then valid=true; break; fi
  done
  if [[ $valid == false ]]; then
    printf 'usage: %s [--list-parts | part] [-test.run=PATTERN] [-test.v]; parts: %s\n' "$0" "${parts[*]}" >&2
    exit 2
  fi
  shift
fi
if [[ -n ${OWNER_STEPS_CLIENT_DECLARED_PARTS+set} && $OWNER_STEPS_CLIENT_DECLARED_PARTS != "${parts[*]}" ]]; then
  printf 'owner-steps-client.sh: Bazel declares the parts "%s" (OWNER_STEPS_CLIENT_PARTS in scripts/e2e/lib/proofs.bzl) and this script runs "%s": make the two lists the same\n' "$OWNER_STEPS_CLIENT_DECLARED_PARTS" "${parts[*]}" >&2
  exit 2
fi

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
live_daemon_select "$@"
if [ -z "${TEST_SRCDIR:-}" ]; then
  cd "$root"
  targets=() flags=()
  for known in "${parts[@]}"; do
    if [[ -z $part || $part == "$known" ]]; then targets+=("//scripts:owner_steps_client_${known}_test"); fi
  done
  for flag in "$@"; do flags+=("--test_arg=$flag"); done
  if [[ -n ${LEGION_GO_SHARD_FILTER:-} ]]; then flags+=(--test_env=LEGION_GO_SHARD_FILTER); fi
  exec bazel test "${targets[@]}" "${flags[@]}"
fi
export LEGION_E2E_REPO_ROOT="$root"
export OWNER_STEPS_CLIENT_PART=$part
if [[ -z $part || $part == older ]]; then
  export LEGION_E2E_PREVIOUS_CLIENT
  LEGION_E2E_PREVIOUS_CLIENT=$(runfile "${LEGION_E2E_PREVIOUS_CLIENT:?}")
fi
live_daemon_proof "owner steps client${part:+ ($part)}" "owner-steps-client${part:+-$part}" TestOwnerStepsClientLive "${OWNER_STEPS_CLIENT_EVIDENCE_DIR:-}"
