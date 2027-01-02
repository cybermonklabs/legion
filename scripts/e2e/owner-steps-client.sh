#!/usr/bin/env bash
set -euo pipefail

# Each part boots its own daemon and Dispatch and makes one group of TestOwnerStepsClientLive's
# checks (OWNER_STEPS_CLIENT_PART), so each fits the small test's deadline. Each host (omp, claude)
# has a part of its own, so a part fits the deadline on a loaded machine too.
parts=(planned cancelled hosts-omp hosts-claude older)
part=${1:-}
if [[ $# -eq 1 && $part == --list-parts ]]; then
  printf '%s\n' "${parts[@]}"
  exit 0
fi
if (($#)); then
  valid=false
  for known in "${parts[@]}"; do
    if [[ $part == "$known" ]]; then valid=true; break; fi
  done
  if [[ $# -ne 1 || $valid == false ]]; then
    printf 'usage: %s [--list-parts | part]; parts: %s\n' "$0" "${parts[*]}" >&2
    exit 2
  fi
fi
if [[ -n ${OWNER_STEPS_CLIENT_DECLARED_PARTS+set} && $OWNER_STEPS_CLIENT_DECLARED_PARTS != "${parts[*]}" ]]; then
  printf 'owner-steps-client.sh: Bazel declares the parts "%s" (OWNER_STEPS_CLIENT_PARTS in scripts/e2e/lib/proofs.bzl) and this script runs "%s": make the two lists the same\n' "$OWNER_STEPS_CLIENT_DECLARED_PARTS" "${parts[*]}" >&2
  exit 2
fi

root=$(cd "$(dirname "$0")/../.." && pwd)
if [ -z "${TEST_SRCDIR:-}" ]; then
  cd "$root"
  targets=()
  for known in "${parts[@]}"; do
    if [[ -z $part || $part == "$known" ]]; then targets+=("//scripts:owner_steps_client_${known//-/_}_test"); fi
  done
  exec bazel test "${targets[@]}"
fi
export LEGION_E2E_REPO_ROOT="$root"
export OWNER_STEPS_CLIENT_PART=$part
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
if [[ -z $part || $part == older ]]; then
  previous=$(mktemp -d "${TEST_TMPDIR:?}/previous.XXXXXXXX")
  archive=$(runfile "${LEGION_E2E_PREVIOUS_ARCHIVE:?}")
  install=$(runfile "${LEGION_E2E_PREVIOUS_INSTALL:?}")
  tar -xf "$archive" -C "$previous"
  tar -xf "$install" -C "$previous"
  export LEGION_E2E_PREVIOUS_CLIENT=$previous
fi
live_daemon_proof "owner steps client${part:+ ($part)}" "owner-steps-client${part:+-$part}" TestOwnerStepsClientLive "${OWNER_STEPS_CLIENT_EVIDENCE_DIR:-}"
