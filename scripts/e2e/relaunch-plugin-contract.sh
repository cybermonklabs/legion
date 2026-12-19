#!/usr/bin/env bash
# The real-process proof that a relaunch of a claim registers on this daemon's plugin contract, and
# that a relaunch into a pod whose plugins already speak that contract installs nothing. The
# backend is the daemon package's idle rig: its Kubernetes API stand-in under the real Sandbox
# runtime, the real daemon `run` over an isolated PostgreSQL and NATS, one real single-role
# `launcher.Run` per role of each pod, the launch adapter (which puts a directory of the run's own
# in front of each pod path of the start command and execs the real `legion worker-shim` built
# from this checkout), the real start wrapper with its install block and plugin check, the run's
# own bun and node, and a real `omp` (LEGION_TEST_OMP) that loads the plugins its --extension roots
# name and registers through the daemon's API
# (packages/daemon/internal/daemon/relaunch_plugin_contract_live_test.go, which this script builds
# with `-tags e2e`). Container isolation, uid 1000, gVisor and the worker image's own file layout
# are not proven here: the kind proofs and the Sandbox runtime's live lifecycle test cover them.
# Eight rows, each on a claim of its own issue, each printing `== <row>`, what it read and
# `ok <row>`, or `FAIL <row> at <assertion>`; each runs on its own, so one that fails does not keep
# the next from running, and the run fails when any row failed:
#
#   older-contract                the template records the contract before the daemon's, at or
#                                 above the task-branch adoption contract, and the pod runs the
#                                 older image: the Resume after a silent prompt failure installs
#                                 the pinned pair, which registers the daemon's
#   no-record/other-image         no recorded contract, the older image: the runtime refuses the
#                                 Resume, since that pod's Oh My Pi may not take --resume-in-cwd,
#                                 and the claim's fresh agent in its place, in the same pod and a
#                                 new session, installs the configured pair, which registers the
#                                 daemon's
#   daemons-contract/other-image  the daemon's contract recorded on another image: the Resume
#                                 installs nothing and loads that image's pair
#   no-record/configured-image    no recorded contract, the configured image: nothing installed
#   stale-claim/explicit-pair     a claim made stale by its own refused registration on the older
#                                 contract: its launch spec carries the configured pair, which is
#                                 installed into the kept pod and loaded
#   replaced-pod                  such a stale claim whose pod ended: the pod is replaced onto the
#                                 configured image, and nothing is installed into the new pod
#   Spawn                         a new claim with no session in a kept pod whose template records
#                                 the older contract: a new session, nothing installed
#   operator-resume               older-contract relaunched by the operator's suspend and resume
#
# The whole job took 7 min 57 s measured on a GitHub-hosted runner, the proof 163 s of it; its row
# in .github/e2e-scripts.json gives it 50 minutes.
#
# Run it from a checkout on a Linux host with go, git, jj 0.38 or later, awk, bash, tar, bun (after
# `bun install --frozen-lockfile` at the checkout's root), node, /usr/bin/flock and python3; a
# role's PATH is the adapter's directory and then the image's, so where node or jj is in none of
# the image's directories (/opt/legion/bin, /opt/omp/bin, /opt/codegraph/bin, /usr/local/bin,
# /usr/bin and /bin) the driver links the run's own into the adapter's directory, as
#   LEGION_OMP_PATH=/opt/omp/bin/omp \
#     LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     bash scripts/e2e/relaunch-plugin-contract.sh
# LEGION_OMP_PATH is required and names the Oh My Pi every role runs, an absolute executable: this
# proof launches real agents, and no pin is guessed for it. The script exports it as
# LEGION_TEST_OMP, the name the driver reads, since the daemon package's TestMain keeps no other
# LEGION_* variable (internal/fixtureenv). LEGION_TEST_PG_DSN is required and names the PostgreSQL
# the daemon migrates and runs on, on a loopback host (lib/live-daemon-proof.sh refuses any other
# with exit 2). lib/live-daemon-proof.sh starts the run's nats-server with JetStream and HTTP
# monitoring, by default nats-server v2.15.4. It gives the driver that server's client and
# monitoring endpoints in LEGION_TEST_NATS_URL and LEGION_TEST_NATS_MONITOR_URL, so
# internal/testnats lends the rig the same server (2.15.3 or later), with no Docker or separate
# broker. The helper stops the server when the run ends.
# The run's work directory, TMPDIR for the driver, must be outside /legion, /opt/legion and
# /var/run/legion: the launch adapter moves every path under those, and the driver refuses to start
# where its own files would be one (newLaunchAdapterRig). RELAUNCH_PLUGIN_CONTRACT_EVIDENCE_DIR
# (default a fresh directory under TMPDIR, or /tmp when it is unset, kept and printed) keeps the
# transcript, the driver's output, the daemon's log, the launch adapter's redacted diff of every
# launch (launch-adapter/), every registration with its boot token and secret redacted
# (registrations.json) and each row's install-directory listing (install-<row>.txt). The run
# around the driver is lib/live-daemon-proof.sh's.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
if [ -z "${LEGION_OMP_PATH:-}" ]; then
  echo "FAIL setup: LEGION_OMP_PATH is required: it names the Oh My Pi every role of this proof runs (an absolute executable path). This proof launches real agents and guesses no build." >&2
  exit 1
fi
if [ ! -x "$LEGION_OMP_PATH" ]; then
  echo "FAIL setup: LEGION_OMP_PATH ($LEGION_OMP_PATH) is not an executable file" >&2
  exit 1
fi
export LEGION_TEST_OMP="$LEGION_OMP_PATH"
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
live_daemon_proof 'relaunch plugin contract' relaunch-plugin-contract \
  TestARelaunchSpeaksTheDaemonsContractAndAPodThatSpeaksItInstallsNothingLive \
  "${RELAUNCH_PLUGIN_CONTRACT_EVIDENCE_DIR:-}" 40m
