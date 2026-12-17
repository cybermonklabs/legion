#!/usr/bin/env bash
# The live proof of Dispatch's check states on the real-process development stack: the real Envoy
# listener this checkout builds, with its GitHub webhook route and its CI record in the broker's
# bucket envoy_ci_state; the real envoy-dispatch, on a database of its own, with its events on the
# run's broker, its delivery intake, its CI record watch, its check states settler and its CI
# reconcile pass running, and a GitHub App of the run's own; and the whole daemon, which consumes
# Dispatch's events off the broker. The driver boots that daemon once, over one runtime for the
# whole run, chosen from every case the run chose: the fake runtime, which launches no agent, only
# when no chosen case drives a tester, as in a run of ci-results-from-record alone; and, once any
# case of the testing move is chosen, as in a run of every case, the local runtime, with the real
# tester panes those cases describe (below) and a placeholder process for every other claim,
# ci-results-from-record's claims too. The driver supplies GitHub's side: each pull_request and
# check_run delivery is posted to the listener's /webhook/github, signed as GitHub signs one, and
# what GitHub holds of each head is told to the run's stand-in of GitHub's REST API, which the
# listener is given no address of, and which Dispatch and the daemon call for every read of GitHub
# they make. The driver is packages/daemon/internal/daemon/check_states_live_test.go and the
# check_states_live_*_test.go files beside it, which this script builds with `-tags e2e`; its
# header and the group's comment in check_states_live_ci_results_test.go say each row and each
# assertion.
# It expects what this release's Dispatch does: it stores each check's state naming no event,
# appends no check.state_changed event and stores no check states serial with a test record, so the
# daemon holds no state and a tester's verdict moves its issue out of testing. A Dispatch that
# appends the event or stores a serial fails it.
#
# The cases, chosen with CHECK_STATES_E2E_CASES (a comma- or space-separated list of case names;
# every case when it is unset or empty):
#   - ci-results-from-record: a group of five rows, which always runs whole, each on an issue of its
#     own whose Verification document holds k3, a before_merge check whose ci_check names the CI job
#     acme-unit, in this order:
#       before-start: a terminal success the listener recorded while Dispatch was stopped, and whose
#         settlement never reached the bus (the listener was killed before its summary loop
#         settled it), is stored yes by Dispatch's first settle after its start;
#       record-only: a terminal success in the record is stored yes;
#       late-terminal: a run in progress is stored not yes, and no yes is stored until the terminal
#         success reaches the listener and its settlement reaches the bus; then yes;
#       former-head: #n moves from H1, where acme-unit runs, to H2, where it passed: H2 is stored
#         yes, H1 is never stored yes, and once a CI reconcile pass has taken H2 up, nothing has
#         read H1 from GitHub;
#       recovered-current: a current head no webhook of acme-unit ever reached, and a current head
#         whose record expired with the run in progress, are each read from GitHub by the CI
#         reconcile pass, which writes the run into the record; the listener settles each, and each
#         is stored yes after that read and never before it.
#     In every row the stand-in's log holds no request attributable to state settlement, Dispatch
#     stores the row's states naming no event and holds no serial of its issue, the broker carries
#     no check.state_changed of the issue, and the daemon holds no state of it.
#   - the cases of the testing move, each on issues of its own, whose tester is a real Oh My Pi pane
#     under `legion worker-shim`, its model the driver's stand-in, which calls the real `legion`
#     tool: the tester records its results with the real `dispatch result` and writes its test
#     record with the real `dispatch handoff-write`, which carries no check states serial, and its
#     tool completes testing with its verdict; the daemon, which reaches Dispatch through a proxy
#     the driver runs, moves the issue by that verdict, and each move holds that Dispatch stored the
#     issue's states and sent them to nobody (check_states_live_move_test.go's header says each
#     assertion):
#       one-record: a pass of k1, a fail of k2 and the verdict fail send the issue back to
#         implementing, whatever the summary says; a second run's passes and the verdict pass send
#         its issue to reviewing;
#       daemon-records-nothing: the two runs of one-record, then no request of the daemon's through
#         its proxy records or retracts a result, and every result Dispatch served and stores names
#         a tester's or an implementer's session;
#       dispatch-tells: a fail of k1, which Dispatch stores, puts no check.state_changed on the
#         broker and no `workflow: a check state is held` line in the daemon's log for 10 seconds,
#         the issue staying in testing; then the tester's verdict pass sends it to reviewing within
#         10 seconds;
#       pass-goes-to-review, no-check: every check passing, and no before_merge check, with the
#         verdict pass, send the issue to reviewing within 10 seconds of the completion, and the
#         reviewer starts;
#       fail-sends-back: the verdict fail sends the issue back, the implementer's task naming the
#         test record at the version the daemon took and the head it tested, and giving no reason;
#       serial-less-completion: a group of five rows (check_states_live_serial_test.go): refusal, a
#         completion with no verdict refused TESTER_VERDICT_REQUIRED by the daemon, to the driver's
#         own tester and through a real pane's tool, recording nothing, and the same completion with
#         the verdict pass taken, that verdict moving the issue to reviewing; resend,
#         resend-after-pass and resend-after-fail, a completion the release before recorded, sent
#         again from a real pane naming its record unchanged, answered HANDOFF_ALREADY_RECORDED
#         while the issue is in testing, after the pass moved it to reviewing and after the fail
#         moved it back a pass on; rollback, the way back of this release's migrations keeping the
#         completion of a tester whose verdict moved its issue. Its last row stops the daemon, so it
#         runs last.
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
# daemon's boot refuses to start without them), and, for a case of the testing move, bun and the
# checkout's node_modules (the `dispatch` CLI and the plugins), as
#   LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     [LEGION_OMP_PATH=<omp>] [LEGION_E2E_NATS_BIN=<nats-server>] \
#     [CHECK_STATES_E2E_CASES=<case>[,<case>...]] bash scripts/e2e/check-states.sh
# LEGION_OMP_PATH names the Oh My Pi each tester's pane runs, an absolute executable, and is
# required by every case but ci-results-from-record: no pin is guessed for it.
# LEGION_TEST_PG_DSN is required and names the PostgreSQL the daemon migrates and runs on, and on
# which the driver makes Dispatch's database, so its role may create databases and the server
# carries pgvector; this script starts none. That server must be this machine's: prerequisites
# reads the DSN with lib/loopback-dsn.sh's require_loopback_dsn and refuses a host that is not
# 127.0.0.1, localhost or ::1 with exit 2, before it builds or starts anything. The broker is the
# run's own: a nats-server from LEGION_E2E_NATS_BIN, or the pinned one installed with `go install`.
# The driver builds envoy-dispatch and envoy-listener from this checkout, unless
# CHECK_STATES_DISPATCH_BIN and CHECK_STATES_LISTENER_BIN name binaries built from it; and the
# script builds the driver, unless CHECK_STATES_DRIVER names one built with
# `go -C packages/daemon test -c -tags e2e ./internal/daemon`; the driver builds the panes' `legion`
# from this checkout, unless CHECK_STATES_LEGION_BIN names one built from it.
# CHECK_STATES_EVIDENCE_DIR (default a fresh directory under TMPDIR, or /tmp when it is unset, kept
# and printed) keeps the transcript, the nats-server's log, the daemon's own, Dispatch's
# (dispatch.log), the listener's (listener.log), the log of the daemon's proxy to Dispatch
# (dispatch-proxy.log), each pane's (panes/) and the driver's output. Nothing reaches github.com
# or a deployed Dispatch. The run around the driver is lib/live-daemon-proof.sh's.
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
# Every case but ci-results-from-record drives a tester through the `dispatch` CLI, which runs
# under bun out of the checkout's node_modules, and a real Oh My Pi pane.
selected=${CHECK_STATES_E2E_CASES:-}
others=$(tr ', ' '\n\n' <<<"$selected" | grep -vx -e '' -e ci-results-from-record || true)
if [ -z "${selected//[, ]/}" ] || [ -n "$others" ]; then
  require_dispatch_cli
  if [ -z "${LEGION_OMP_PATH:-}" ] || [ ! -x "$LEGION_OMP_PATH" ]; then
    echo "FAIL setup: LEGION_OMP_PATH (${LEGION_OMP_PATH:-unset}) names no executable; a case of the testing move runs a real Oh My Pi pane of the tester, and no build is guessed" >&2
    exit 1
  fi
fi
live_daemon_proof 'check states' check-states TestCheckStatesLive \
  "${CHECK_STATES_EVIDENCE_DIR:-}" 90m "${CHECK_STATES_DRIVER:-}"
