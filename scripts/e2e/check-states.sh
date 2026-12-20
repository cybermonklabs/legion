#!/usr/bin/env bash
# The live proof of Dispatch's check states on the real-process development stack: the real Envoy
# listener this checkout builds, with its GitHub webhook route, its CI record in the broker's
# bucket envoy_ci_state, and the GitHub lane's CI copies on (ENVOY_GITHUB_CI_COPIES); the real
# envoy-dispatch, on a database of its own, with its events on the run's broker, its delivery
# intake, its CI intake (which reads those copies through its durable dispatch-ci), its CI record
# watch, its check states settler and its CI
# reconcile pass running, and a GitHub App of the run's own; and the whole daemon, which consumes
# Dispatch's events off the broker over the fake runtime and launches no agent. A case drives
# GitHub's side alone: each pull_request, workflow_run and check_run delivery is posted to the
# listener's /webhook/github, signed as GitHub signs one, and what GitHub holds of each head is told
# to the run's stand-in of GitHub's REST API, which the listener is given no address of, and which
# Dispatch and the daemon call for every read of GitHub they make. The driver is
# packages/daemon/internal/daemon/check_states_live_test.go and the check_states_live_*_test.go
# files beside it, which this script builds with `-tags e2e`; its header and the group's comment in
# check_states_live_ci_results_test.go say each row and each assertion.
# Each row waits for its states on the check.state_changed events Dispatch appends.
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
#   - missed-delivery: one row (check_states_live_settlement_test.go): #n opens at H; two of a
#     GitHub Actions suite's three check runs are posted completed with the suite's completion,
#     which counts three (latest_check_runs_count), and the third is withheld. No settlement of #n
#     comes in two minutes; then the third run's repair answer is published on the repository's
#     notifications.github.<owner>.<repo>.ci.repair subject, as Dispatch's read of the suite's
#     newest-attempt runs publishes it, the record holds all three runs, and one settlement of #n
#     follows.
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
# Run it from a checkout on a Linux host with go, awk, python3, git, tmux and jj 0.38 or later (the
# daemon's boot refuses to start without them), with libpq for the DSN's check, as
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
