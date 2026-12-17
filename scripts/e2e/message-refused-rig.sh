#!/usr/bin/env bash
# The live proof that the daemon ends, at once and with one ERROR line, an outbox row of each of the
# ten kinds that publish to a role when the Envoy listener refuses the message for the message
# itself, on the rig the daemon's live proofs run on (packages/daemon/internal/daemon/RIG.md). The
# rig is the whole daemon, booted by the function `legion start` calls over a real PostgreSQL; the
# Envoy listener release production pins, built from its own commit; a real nats-server with the
# grants production renders; and one root in merging with three real `legion worker-shim` panes
# around real Oh My Pi sessions with this checkout's two plugins: its merger, its architect and
# the project's controller. The driver puts on the outbox one row of each kind (notice,
# controller_notice, merge_queue_removal, merge_forward, hook_prompt, phase_ended, cap_prompt,
# role_message, update_ask and agent_message), each larger than the max payload of the rig's NATS
# and each set up to reach its publish, and then one small role message. The driver is
# packages/daemon/internal/daemon/message_refused_live_test.go, which this script builds with
# `-tags e2e` and runs on lib/live-rig.sh's run; each of its steps prints `== <step>`, what it read
# and `ok <step> (<s>s)`, or `FAIL <step> at <assertion> (<s>s)`, and the next step runs:
#
#   1. the-merger-the-architect-and-the-controller-hold-their-roles
#   2. each-kind-is-set-up-to-reach-its-publish-past-the-max-payload
#   3. the-listener-answers-each-large-publish-413-once
#   4. each-large-row-leaves-the-outbox
#   5. the-daemon-logs-each-refusal-once-at-error-and-no-failure
#   6. a-small-role-message-reaches-the-mergers-session
#
# Around them, lib/live-rig.sh's checks: prerequisites, pinned-listener (the listener's build and
# the grants), driver, proof (the steps above) and, after the driver exits, teardown, which reads
# that no process of the run is left. A run that passes ends with the line
#   message refused rig e2e: PASS in <n>s (evidence: <dir>)
# and every other run with `message refused rig e2e: FAIL at <check> after <n>s (evidence: <dir>)`.
#
# Run it from a checkout on a Linux host with go, git, jj 0.38 or later (the daemon's boot refuses
# to start without them), awk, tar, python3 and bun, after `bun install --frozen-lockfile` at the
# checkout's root, as
#   LEGION_OMP_PATH=/opt/omp/bin/omp \
#     LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     bash scripts/e2e/message-refused-rig.sh
# Its inputs:
#   LEGION_TEST_PG_DSN               required: the PostgreSQL the daemon migrates and runs on, on
#                                    a loopback host (refused with exit 2 otherwise); this script
#                                    starts none and prints none of it.
#   LEGION_OMP_PATH                  required: the Oh My Pi every pane runs, an executable.
#   LEGION_E2E_NATS_BIN              the nats-server to run; when unset, the run installs
#                                    lib/live-daemon-proof.sh's pin with `go install`.
#   MESSAGE_REFUSED_RIG_EVIDENCE_DIR the evidence directory, kept and printed (default a fresh one
#                                    under TMPDIR, or /tmp when it is unset); lib/live-rig.sh
#                                    names its files, and the driver adds
#                                    refused-publishes.json.
#   LIVE_RIG_TEST_TIMEOUT            the driver's -test.timeout (default 90m).
# Every pane's turns go to the driver's own scripted stand-in, which needs no key and no base URL:
# a run that names a model key (LEGION_E2E_MODEL_KEY_FILE or LEGION_E2E_MODEL_KEY_COMMAND) is
# refused with exit 2, since nothing would read it. The run fetches the two pinned commits from the
# checkout's git when it holds them, else from the public repository, into a git repository of its
# own, and writes nothing to the checkout's git. It needs no kube context, no tmux and no
# container: the panes are child process groups of the driver.
#
# The negative control is a run on a copy of the head in which permanentRefusal
# (packages/daemon/internal/daemon/outbox.go) does not call messageRefused: each large row is then
# retried on its backoff, and the run fails at step 3, printing `FAIL
# the-listener-answers-each-large-publish-413-once at 413-once`, at step 4, printing `FAIL
# each-large-row-leaves-the-outbox at row-left`, and at step 5, printing `FAIL
# the-daemon-logs-each-refusal-once-at-error-and-no-failure at refusal-line`, and ends `message
# refused rig e2e: FAIL at proof after <n>s (evidence: <dir>)`.
# This script takes no argument, and refuses one with exit 2.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
# shellcheck source-path=SCRIPTDIR source=lib/live-rig.sh
. "$root/scripts/e2e/lib/live-rig.sh"

if [ $# -gt 0 ]; then
  echo "FAIL setup: unknown argument '$1': this script takes no argument" >&2
  exit 2
fi

live_rig_proof 'message refused rig' message-refused-rig '^TestTheListenersRefusalEndsEveryKindThatPublishesToARoleLive$' "${MESSAGE_REFUSED_RIG_EVIDENCE_DIR:-}" pass standin
