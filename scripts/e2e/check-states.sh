#!/usr/bin/env bash
# The live proof of Dispatch's check states on the real-process development stack: the real Envoy
# listener this checkout builds, with its GitHub webhook route and its CI record in the broker's
# bucket envoy_ci_state; the real envoy-dispatch, on a database of its own, with its events on the
# run's broker, its delivery intake, its CI record watch, its check states settler and its CI
# reconcile pass running, and a GitHub App of the run's own; and the whole daemon, which consumes
# Dispatch's events off the broker over the fake runtime and launches no agent. A case drives
# GitHub's side alone: each pull_request and check_run delivery is posted to the listener's
# /webhook/github, signed as GitHub signs one, and what GitHub holds of each head is told to the
# run's stand-in of GitHub's REST API, which the listener is given no address of, and which Dispatch
# and the daemon call for every read of GitHub they make. The driver is
# packages/daemon/internal/daemon/check_states_live_test.go and the check_states_live_*_test.go
# files beside it, which this script builds with `-tags e2e`; its header and the group's comment in
# check_states_live_ci_results_test.go say each row and each assertion.
# It expects a Dispatch build that appends check.state_changed (F0 withholds it): an F0 build fails it.
#
# The cases, chosen with CHECK_STATES_E2E_CASES (a comma- or space-separated list of case names;
# every case when it is unset or empty):
#   - ci-results-from-record: a group of five rows, which always runs whole, each on an issue of its
#     own whose Verification document holds k3, a before_merge check whose ci_check names the CI job
#     acme-unit, in this order:
#       before-start: a terminal success the listener recorded while Dispatch was stopped, and whose
#         settlement never reached the bus (the listener was killed before its summary loop
#         settled it), is published yes by Dispatch's first settle after its start;
#       record-only: a terminal success in the record publishes yes;
#       late-terminal: a run in progress publishes a state that is not yes, and no yes comes until
#         the terminal success reaches the listener and its settlement reaches the bus; then yes;
#       former-head: #n moves from H1, where acme-unit runs, to H2, where it passed: H2 is yes, H1 is
#         never yes, and once a CI reconcile pass has taken H2 up, nothing has read H1 from GitHub;
#       recovered-current: a current head no webhook of acme-unit ever reached, and a current head
#         whose record expired with the run in progress, are each read from GitHub by the CI
#         reconcile pass, which writes the run into the record; the listener settles each, and each
#         is published yes after that read.
#     In every row the stand-in's log holds no request attributable to state settlement, and the
#     daemon holds the row's yes in its store, its engine logging that it holds it.
#   - ci-counted-events: a group of nine rows, which always runs whole, in which a CI check counts
#     a GitHub Actions run only where its suite's workflow run was started by push, pull_request,
#     pull_request_review, pull_request_target, deployment or deployment_status, or by an event
#     nobody could learn, and a run of the App .dispatch/ci-checks.yaml names for its name
#     whatever its suite. Each suite's event reaches the CI record from a workflow_run delivery to
#     the listener or from the CI reconcile pass's listing of the head's workflow runs; each state
#     is read on the bus, in Dispatch's check_states and in the daemon, with the run it stands on
#     (ci-run:<check run>), and each run's App, suite and event are read from the record:
#       manual-newer: a higher-id workflow_dispatch success never replaces a counted failure;
#       manual-failure: a higher-id workflow_dispatch failure never replaces a success of each of
#         the six counted events, nor an external App's success, whose suite no event names;
#       lower-id-counted-late: a lower-id counted failure delivered after a dispatched success
#         decides, with the suites classified after both runs and before;
#       rerun-same-suite and rerun-counted-suite: a higher-id run of the same counted suite, and
#         of another counted suite, replaces the counted run;
#       late-classification: a yes from a run whose suite is classified workflow_dispatch later is
#         revoked, and the remaining counted run decides;
#       unknown-event: a run whose suite's event GitHub does not list counts, Dispatch's log names
#         the suite, and a later workflow_dispatch classification removes it;
#       uncounted-running: a running workflow_dispatch suite changes no state, settlement or
#         record field the settlement reads; and, with the listener's verify on, it holds no
#         verify answer while the counted run completes, so the head settles on that answer;
#       old-record-repaired: a record as the release before wrote it, holding a dispatched run, is
#         repaired by the CI reconcile pass's read, and the state with it.
#   - ci-status-fallback: a group of thirteen rows, which always runs whole, in which a CI check
#     with no counted run of its name takes the newest commit status of that context, in any
#     state, from the trusted creator .dispatch/ci-checks.yaml names (status_creator) and from no
#     other; statuses reach the record only from the CI reconcile pass's read of the head's
#     statuses, each with its creator, and the answer names the status as its source
#     (ci-status:<context, created_at, creator, creator_id>):
#       trusted-success; wrong-writer (another login, another id, or a newer untrusted status after
#         a trusted one, which is never searched past); newer-pending (across a restart of
#         Dispatch); newer-failure; newer-error; older-delivery (with the listener's verify on, an
#         older status in a read held open until a newer read wrote the newer status);
#       counted-run-wins (a counted run queued, running, failed, passed, or of an unknown event,
#         decides); excluded-run-ignored (a workflow_dispatch run neither proves nor blocks);
#       no-identity (a file naming only an App id trusts no status); incomplete-record (a status
#         with no creator, or a read GitHub refuses); no-status; other-head (a status at H2 proves
#         nothing at H1); verdict-status (a status never stands in for Legion verification or
#         legion-verdict).
#   Both groups import the stand-in's .dispatch/ci-checks.yaml through Dispatch's architecture
#   source of the repository before their rows, and every row that needs the CI reconcile pass
#   opens its pull request with GitHub's updated_at past the pass's grace, as former-head does.
# Each case prints `== <case>`, what it drove and read, and `ok <case>` or `FAIL <case>: <why>`;
# each row of a group prints `== <row>`, what it drove and read, and `ok <row>` or
# `FAIL <row> at <assertion>: ...`, and every row runs whatever an earlier one did. Any FAIL ends
# the run non-zero.
#
# How a request of the stand-in of GitHub is attributed. The stand-in logs every request with what
# made it, read off the credential it carries: an App JWT is Dispatch's App (an installation
# lookup or a token mint); the daemon's workflow token is the daemon's own read; and each
# installation token the stand-in mints is one of Dispatch's two App clients'. A token is the CI
# reconcile pass's once the stand-in has seen it list the runs of the CI-results workflows, which
# that pass alone lists, in every pass; the driver waits for that listing before any case drives a
# head, and before-start, which restarts Dispatch, runs before any row hands a head to the pass.
# Every other minted token is the client of Dispatch's API, which the delivery intakes and the API
# routes share and which is the one GitHub client the check states settler could reach. A read of a
# commit's CI evidence (its check runs, check suites or statuses, or one check run) made with that
# client's token is attributable to state settlement: the stand-in answers it 500 and logs it so.
# So a settler that called CommitCheckRuns, as the results route's read of a check's runs does,
# would leave its line in the log every row reads; no case reads that route. The listener makes no
# GitHub request: it is given no GitHub address.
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
# Run it from a checkout on a Linux host with go, awk, python3, git and jj 0.38 or later (the
# daemon's boot refuses to start without them), as
#   LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     [LEGION_E2E_NATS_BIN=<nats-server>] [CHECK_STATES_E2E_CASES=<case>[,<case>...]] \
#     bash scripts/e2e/check-states.sh
# LEGION_TEST_PG_DSN is required and names the PostgreSQL the daemon migrates and runs on, and on
# which the driver makes Dispatch's database, so its role may create databases and the server
# carries pgvector; this script starts none. That server must be this machine's: prerequisites
# reads the DSN with lib/loopback-dsn.sh's require_loopback_dsn and refuses a host that is not
# 127.0.0.1, localhost or ::1 with exit 2, before it builds or starts anything. The broker is the
# run's own: a nats-server from LEGION_E2E_NATS_BIN, or the pinned one built into a directory of
# the run's own.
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
# The checkout the driver builds envoy-dispatch and envoy-listener from: the driver runs from the
# directory this script was run in, not the package's.
export LEGION_E2E_REPO_ROOT="$root"
live_daemon_proof 'check states' check-states TestCheckStatesLive \
  "${CHECK_STATES_EVIDENCE_DIR:-}" 30m "${CHECK_STATES_DRIVER:-}"
