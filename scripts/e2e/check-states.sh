#!/usr/bin/env bash
# The live proof of Dispatch's check states on the real-process development stack: the real Envoy
# listener this checkout builds, with its GitHub webhook route and its CI record in the broker's
# bucket envoy_ci_state; the real envoy-dispatch, on a database of its own, with its events on the
# run's broker, its delivery intake, its CI record watch, its check states settler and its CI
# reconcile pass running, and a GitHub App of the run's own; and the whole daemon, which consumes
# Dispatch's events off the broker. The CI-record group uses a fake runtime; applicability starts a
# real tester pane and writes results and a handoff under its session with the real Dispatch CLI.
# Each case posts GitHub webhooks to the listener and tells the GitHub stand-in what each head
# holds. The driver is packages/daemon/internal/daemon/check_states_live_test.go and its case and
# stack files, built with
# `-tags e2e`.
# Each row waits for its states on the check.state_changed events Dispatch appends.
#
# Cases and their rows and controls are documented in docs/check-states/.
# CHECK_STATES_E2E_CASES selects a comma- or space-separated list, or every case when unset.
# Each case prints `== <case>`, what it drove and read, and `ok <case>` or `FAIL <case>: <why>`;
# each row of a group prints `== <row>`, what it drove and read, and `ok <row>` or
# `FAIL <row> at <assertion>: ...`, and every row runs whatever an earlier one did. Any FAIL ends
# the run non-zero.
#
# For ci-results-from-record, the stand-in attributes each request by its credential. A token is
# the CI reconcile pass's once it lists the CI-results workflows; the driver waits for that listing
# before the row drives a head. A CI-evidence read using the API client's token is attributed to
# the settler, answered 500 and logged. That group does not call the results route.
# The listener is given no GitHub API address.
#
# Two inputs of the run differ from a deployment's, so a row can see in minutes what a deployment
# sees in days. The CI record's bucket is made before the listener starts, with an age limit of
# three minutes in place of seven days; the listener opens a bucket it finds as it is, and Dispatch
# reads the limit off the bucket. And the pull_request deliveries of former-head and
# recovered-current carry GitHub's updated_at of eleven minutes ago, past the ten minutes the CI
# reconcile pass leaves a head's own webhooks before it takes the head up, as a delivery GitHub
# sends late or again carries the time of the change it reports. Dispatch runs its CI reconcile
# pass at its start and every ten seconds (DISPATCH_TEST_CI_RECONCILE_AT_START,
# DISPATCH_TEST_CI_RECONCILE_INTERVAL), where a deployment runs it every five minutes. No setting
# and no hook touches the settler, the delivery intake or the record watch.
#
# Run it from a checkout on a Linux host with go, awk, python3, git, tmux and jj 0.38 or later (the
# daemon's boot refuses to start without them), with libpq for the DSN's check, as
#   LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     LEGION_OMP_PATH=/path/to/omp [LEGION_E2E_NATS_BIN=<nats-server>] \
#     [CHECK_STATES_E2E_CASES=<case>[,<case>...]] bash scripts/e2e/check-states.sh
# LEGION_TEST_PG_DSN is required and names the PostgreSQL the daemon migrates and runs on, and on
# which the driver makes Dispatch's database, so its role may create databases and the server
# carries pgvector; this script starts none. That server must be this machine's: prerequisites
# reads the DSN with lib/loopback-dsn.sh's require_loopback_dsn and refuses a host that is not
# 127.0.0.1, localhost or ::1 with exit 2, before it builds or starts anything. The broker is the
# run's own: a nats-server from LEGION_E2E_NATS_BIN, or the pinned one built into a directory of
# the run's own.
# Applicability also needs bun, the checkout's node_modules, and LEGION_OMP_PATH naming an absolute
# executable Oh My Pi path. The CI-record case does not need them.
# The driver builds envoy-dispatch and envoy-listener from this checkout, unless
# CHECK_STATES_DISPATCH_BIN and CHECK_STATES_LISTENER_BIN name binaries built from it; and the
# script builds the driver, unless CHECK_STATES_DRIVER names one built with
# `go -C packages/daemon test -c -tags e2e ./internal/daemon`. CHECK_STATES_EVIDENCE_DIR (default a
# fresh directory under TMPDIR, or /tmp when it is unset, kept and printed) keeps the transcript,
# the nats-server's log, the daemon's own, Dispatch's (dispatch.log), the listener's
# (listener.log) and the driver's output. Nothing reaches github.com or a deployed Dispatch. The
# run around the driver is lib/live-daemon-proof.sh's.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
command -v git >/dev/null || {
  echo "FAIL setup: git is not on PATH; the daemon's boot refuses to start without it" >&2
  exit 1
}
check_jj
selected_cases=${CHECK_STATES_E2E_CASES:-}
if [[ -z $selected_cases || $selected_cases =~ (^|[[:space:],])applicability($|[[:space:],]) ]]; then
  require_dispatch_cli
  [[ ${LEGION_OMP_PATH:-} = /* && -x ${LEGION_OMP_PATH:-} ]] ||
    fail "applicability requires LEGION_OMP_PATH to name an absolute executable Oh My Pi path"
fi
# The checkout the driver builds envoy-dispatch and envoy-listener from: the driver runs from the
# directory this script was run in, not the package's.
export LEGION_E2E_REPO_ROOT="$root"
require_test_pg_dsn go awk python3
evidence=${CHECK_STATES_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-check-states-evidence.XXXXXXXX")}
mkdir -p "$evidence"
driver=${CHECK_STATES_DRIVER:-$evidence/check-states.test}
if [ -z "${CHECK_STATES_DRIVER:-}" ]; then
  build_daemon_driver "$driver" || fail "the check-states driver did not build"
fi
bound=$("$driver" -states.bound) || fail "could not determine the selected cases' time bound"
live_daemon_proof 'check states' check-states TestCheckStatesLive "$evidence" "$bound" "$driver"
