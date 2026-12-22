#!/usr/bin/env bash
# The live proof of Dispatch's check states on the real-process development stack: the real Envoy
# listener this checkout builds, with its GitHub webhook route, its CI record in the broker's
# bucket envoy_ci_state, and the GitHub lane's CI copies on (ENVOY_GITHUB_CI_COPIES); the real
# envoy-dispatch, on a database of its own, with its events on the run's broker, its delivery
# intake, its CI intake (which reads those copies through its durable dispatch-ci into Dispatch's
# CI record), its check states settler and its delivery reconcile, whose CI repair step reads from
# GitHub what that record is owed, running, and a GitHub App of the run's own; and the whole
# daemon, which consumes Dispatch's events off the broker over the fake runtime and launches no
# agent. A case drives GitHub's side alone: each pull_request, check_run, check_suite and
# workflow_run delivery is posted to the listener's /webhook/github, signed as GitHub signs one, and
# what GitHub holds of each head is told to the run's stand-in of GitHub's REST API, which the
# listener is given no address of, and which Dispatch, its backfill and the daemon call for every
# read of GitHub they make. The driver is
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
#       before-start: a terminal success, its workflow run and its suite, which the listener
#         recorded and copied onto the lane while Dispatch was stopped, and whose settlement never
#         reached the bus (the listener was killed before its summary loop settled it), are
#         published yes once Dispatch, started again, applies the copies;
#       record-only: a terminal success delivered with its workflow run and its suite publishes
#         yes;
#       late-terminal: while a run is in progress no yes comes; once its terminal success, its
#         workflow run and its suite are delivered, yes;
#       former-head: #n moves from H1, where acme-unit runs, to H2, where it passed: H2 is yes, H1 is
#         never yes, and once a CI repair pass has run past the quiet-head read's wait, nothing has
#         read H1 from GitHub;
#       recovered-current: a current head whose run's end, suite and workflow run no delivery
#         brought is read by the CI repair, once for each of the three objects, and published yes;
#         a current head no webhook of acme-unit ever reached is read by nothing until the driver
#         runs `envoy-dispatch ci-backfill --steady-hour acme=0` once, and is published yes after
#         the backfill's read; and Dispatch keeps the first yes once the listener's record of that
#         head has left its bucket.
#     In every row the stand-in's log holds no request attributable to state settlement, and the
#     daemon holds the row's yes in its store, its engine logging that it holds it.
#   - ci-from-events: a group of six rows, which always runs whole, each on an issue of its own
#     whose Verification document holds k3, in this order:
#       failure-from-lane: a terminal failure delivered whole reaches the lane and is published no,
#         and both results routes read it failed, with no read of the head from GitHub;
#       late-suite: a run whose suite and workflow run arrive later reads unread until they do, and
#         the suite's fact, as the delivery's copy or the CI repair's answer on the lane, marks the
#         head's states owed, so the pass follows;
#       no-evidence: a head no CI event reached is published unknown for read_failed, never yes,
#         and the routes say the record holds no row of the head;
#       status-from-app-hook: a commit status reaches Dispatch's record only from the merge window
#         App's webhook, never from a repository's;
#       repaired-through-lane: a run's end that only the CI repair reads reaches every reader
#         through the lane;
#       two-workflows: one check name in two workflow files reads ambiguous, never the newer pass.
#     check_states_live_ci_from_events_test.go says each row and each assertion.
# Each case prints `== <case>`, what it drove and read, and `ok <case>` or `FAIL <case>: <why>`;
# each row of a group prints `== <row>`, what it drove and read, and `ok <row>` or
# `FAIL <row> at <assertion>: ...`, and every row runs whatever an earlier one did. Any FAIL ends
# the run non-zero.
#
# How a request of the stand-in of GitHub is attributed. The stand-in logs every request with what
# made it, read off its User-Agent and the credential it carries: the User-Agent
# envoy-dispatch-ci-repair is Dispatch's CI repair step, and envoy-dispatch-ci-backfill the
# backfill, each of which marks every request so, its token mints included; otherwise an App JWT is
# Dispatch's App (an installation lookup or a token mint), the daemon's workflow token is the
# daemon's own read, and an installation token the stand-in minted is the client of Dispatch's API,
# which the delivery intakes, the delivery reconcile and the API routes share and which is the one
# GitHub client the check states settler could reach. A read of a commit's CI evidence (its check
# runs, check suites or statuses, or one check run or check suite) made with that client's token is
# attributable to state settlement: the stand-in answers it 500 and logs it so. So a settler that
# read GitHub would leave its line in the log every row reads. Every answer carries
# X-RateLimit-Limit, X-RateLimit-Remaining and X-RateLimit-Reset, and GET /rate_limit, which the
# backfill reads its allowance from, is left out of every count. The listener makes no GitHub
# request: it is given no GitHub address.
#
# Some inputs of the run differ from a deployment's, so a row can see in minutes what a deployment
# sees in days. The CI record's bucket is made before the listener starts, with an age limit of
# three minutes in place of seven days; the listener opens a bucket it finds as it is. Dispatch is
# the test server (-tags testhooks) with DISPATCH_TEST_HOOKS=1 and five settings, each of which
# only shortens a deployment's interval or wait or runs a first pass at the start: it runs its
# delivery reconcile, and so its CI repair step, at its start and every five seconds
# (DISPATCH_TEST_RECONCILE_AT_START, DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL=5s), and its CI
# reconcile pass at its start and every five seconds (DISPATCH_TEST_CI_RECONCILE_AT_START,
# DISPATCH_TEST_CI_RECONCILE_INTERVAL=5s), where a deployment runs each every five minutes; and the
# repair's quiet and graces are two seconds (DISPATCH_TEST_CI_OVERDUE_AFTER=2s) where a
# deployment's are ten minutes and two. The CI reconcile pass runs at the start because the stand-in
# tells that pass's token from the API client's only once it has seen the pass list the CI-results
# runs, and the driver waits for that listing before any case drives a head. No setting and no hook
# touches the settler or the intakes.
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
