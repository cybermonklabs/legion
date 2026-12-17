#!/usr/bin/env bash
# The live proof that a labelled root still queued in admission, which a person then makes a child
# of a live tree, T, joins that tree and runs there (INFRA-252), in seven steps:
#   queued-root-leaves-the-line
#       C, queued, then re-parented under T: admission's sweep adopts it once its recorded parent
#       is in T. T keeps its phase and its slot while a child of it is open, so C waits for a slot
#       of its own, and runs in T on the slot a person frees; a person then moves C to backlog.
#   held-under-an-unreleased-child
#       H, a todo root under P, a child of T nobody has set todo and the daemon has not recorded,
#       waits in no line with slots free; once a person sets P todo, the sweep adopts H into T
#       under P.
#   child-of-an-ancestry-held-root-waits-with-it
#       K3, a todo child of such a root, H3, waits with it; once a person sets P3, above H3, todo,
#       the sweep adopts H3 into T under P3, and K3 with it.
#   ancestry-held-past-a-parked-root-on-its-chain
#       R6 is held under T past Q6, a root of its own parked on its chain; once a person sets Q6
#       todo under T, and then P6, between Q6 and R6, the sweep adopts Q6 and then R6 into T.
#   ancestry-held-root-queues-once-its-parent-leaves
#       H2, held under P2, takes a free slot as its own root once a person moves P2, which the
#       daemon has not recorded, out from under T.
#   a-root-that-ran-keeps-queueing
#       R, which ran as a tree of its own, is never held under T, and takes a free slot.
#   ancestry-held-root-queues-once-a-recorded-ancestor-leaves
#       H5, held under T through Q, a recorded member of T, takes a free slot as its own root once
#       a person moves Q out from under T.
# The whole daemon is booted by the function `legion start` calls, over a real PostgreSQL and a
# real nats-server, and driven only through the Dispatch envelopes of the ENVOY_NOTIFICATIONS stream
# and its own HTTP routes; every step of it is read back from GET /legion/v1/state and the
# daemon's own record of each issue's tree, parent and Dispatch chain
# (packages/daemon/internal/daemon/child_adoption_live_test.go, which this script builds with
# `-tags e2e`). Each check prints `== <name>`, what it observed and `ok <name>`; the first that
# fails ends the run non-zero, naming it.
#
# Run it from a checkout on a Linux host with go, git, jj 0.38 or later (the daemon's boot refuses
# to start without them), awk and python3, as
#   LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     bash scripts/e2e/child-adoption.sh
# LEGION_TEST_PG_DSN is required and names the PostgreSQL the daemon migrates and runs on — CI's
# service, a devbox container and a pod's own embedded PostgreSQL all satisfy it on a loopback
# address, and this script starts none, so the tester can re-run it wherever one is. That server
# must be this machine's: prerequisites reads the DSN with lib/loopback-dsn.sh's
# require_loopback_dsn and refuses a host that is not 127.0.0.1, localhost or ::1 with exit 2,
# before it builds or starts anything. The broker is the run's own: a
# nats-server from LEGION_E2E_NATS_BIN, or the pinned one this script installs with `go install`
# into a GOBIN of its own, started with JetStream on a port of the run's own and stopped on any
# exit. CHILD_ADOPTION_EVIDENCE_DIR (default a fresh directory under TMPDIR, or /tmp when it is
# unset, kept and printed) keeps the transcript, the nats-server's log and the daemon's own; the
# run's work directory, the driver binary among it, is under TMPDIR too, since a pod's own disk is
# small and its TMPDIR names the issue's volume. The run around the driver is
# lib/live-daemon-proof.sh's.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
live_daemon_proof 'child adoption' child-adoption TestAQueuedRootUnderALiveTreeJoinsItLive \
  "${CHILD_ADOPTION_EVIDENCE_DIR:-}"
