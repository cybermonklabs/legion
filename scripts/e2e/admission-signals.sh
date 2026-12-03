#!/usr/bin/env bash
# Live proof for admission by signals (dispatch://INFRA-5899, check c-live): builds and runs
# TestAdmissionSignalsLive (packages/daemon/internal/daemon/admission_signals_live_test.go, -tags
# e2e) through lib/live-daemon-proof.sh.
# scripts/e2e/README.md ("admission-signals.sh") states the invocation, prerequisites, nine proof
# steps, stand-ins and ADMISSION_SIGNALS_EVIDENCE_DIR;
# docs/site/src/content/docs/legion/admission-signals.md states the admission-by-signals rules.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
live_daemon_proof 'admission signals' admission-signals TestAdmissionSignalsLive \
  "${ADMISSION_SIGNALS_EVIDENCE_DIR:-}"
