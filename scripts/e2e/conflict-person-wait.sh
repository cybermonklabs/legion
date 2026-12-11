#!/usr/bin/env bash
# The live proof that a tree waiting on a person is sent no push. While the tree's root holds an
# open question on the person's turn, a push onto the base leaves the issue's head conflicting, the
# daemon's two reads a minute apart confirm the conflict on a base that requires ci, and a red
# settlement of ci follows: the implementer is sent nothing on its role topic or its connection,
# the record holds the implementer's ask, told to no launch, and no conflict notice, the architect
# is still told the red settlement, and the daemon logs each send it held, naming the question.
# When the person answers the question, the daemon logs the wait's end, asks the implementer once
# to merge the base forward - the ask the record held, sent to its live launch - and tells it the
# red settlement it held, once. The approval's arm runs the same sequence while the spec step stands
# closed and its approval request is with the person, and ends the wait with the person's approval
# of the spec. The control, the same sequence with no question and no request, asks the implementer
# at the second read and holds nothing. A question's wait that ends without the person's answer is
# proven by unit tests alone (internal/workflow's
# TestThePersonsWaitEndsOnlyWhenNothingIsWithThePerson). The whole daemon is booted
# by the function `legion start` calls, over a real PostgreSQL and a real nats-server, and driven
# only through Dispatch's and GitHub's envelopes on the ENVOY_NOTIFICATIONS stream, the daemon's
# own HTTP routes and its worker stream
# (packages/daemon/internal/daemon/conflict_person_wait_live_test.go, which this script builds
# with `-tags e2e`). Each check prints `== <name>`, what it observed and `ok <name>`; the first
# that fails ends the run non-zero, naming it. The proof waits out the minute between a conflict's
# two reads three times, so a run takes more than three minutes.
#
# Run it from a checkout on a Linux host with go, git, jj 0.38 or later (the daemon's boot refuses
# to start without them), awk and python3, as
#   LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     bash scripts/e2e/conflict-person-wait.sh
# LEGION_TEST_PG_DSN is required and names the PostgreSQL the daemon migrates and runs on, which
# must be this machine's: prerequisites refuses a host that is not 127.0.0.1, localhost or ::1 with
# exit 2, before it builds or starts anything. The broker is the run's own, as for
# conflict-no-takeover.sh. CONFLICT_PERSON_WAIT_EVIDENCE_DIR (default a fresh directory under
# TMPDIR, or /tmp when it is unset, kept and printed) keeps the transcript, the nats-server's log
# and the daemon's own. It needs no kube context, no tmux and no agent. The run around the driver
# is lib/live-daemon-proof.sh's.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
live_daemon_proof 'conflict person wait' conflict-person-wait TestAPersonsWaitHoldsEveryPushLive \
  "${CONFLICT_PERSON_WAIT_EVIDENCE_DIR:-}"
