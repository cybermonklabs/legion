#!/usr/bin/env bash
# The live proof that every role composition runs a process launched with the prompt composed for
# it. The whole daemon is booted by the function `legion start` calls, over a real PostgreSQL and a
# real nats-server, with the current roles.
# Real `omp --mode rpc` panes run under it — the real `legion worker-shim`, this
# checkout's `legion`, and this checkout's @sjawhar/pi-envoy and @sjawhar/pi-legion in an Oh My Pi
# profile of the run's own — each answered by an HTTP model stand-in of the driver's own. The daemon
# launches seven roles of one tree (its root architect and planner, a child's architect, and the
# implementer, tester, reviewer and merger of four more children) and the project's controller
# (`controller: daemon`). The daemon then boots again under `controller: operator`, and the
# checkout's `legion controller start` starts the operator's controller at a pseudo-terminal of the
# driver's own. The five sub-owner compositions have no launch path at this head, so the driver
# starts an Oh My Pi process for each itself and the run names that departure.
#
# For each process the driver reads its Oh My Pi's own command line from /proc/<pid>/cmdline, takes
# the word after `--append-system-prompt`, the path of the prompt file, and reads that file: it must
# hold the composition (from the driver's own snapshot of the rebuilt catalog) and the launch's own
# parts after it, and the composed size is the file's bytes before those parts. A daemon-launched
# pane's pid is the `legion worker-shim`'s, which starts Oh My Pi as a child, so the driver walks
# /proc for that shim's child whose argv[0] is LEGION_OMP_PATH. The driver sends each workflow role
# a task and reads the address the model receives; the child architect's names the root architect.
# The last step prints each composition's process, prompt file bytes, composed bytes and what
# started it. The driver is packages/daemon/internal/daemon/role_prompt_rule_live_test.go, which
# this script builds with `-tags e2e`, over
# packages/daemon/internal/daemon/localruntime_live_test.go, the runtime that
# starts a pane with no tmux. Each step prints `== <name>`, what it observed and `ok <name>`, or
# `FAIL <name> at <assertion>`; the first that fails ends the run non-zero, naming it.
#
# The negative control of step 9 runs from a scratch copy of the checkout whose composer gives one
# composition more than any process of the proof runs: the sub-owner of a merger's task, added to
# packages/daemon/internal/prompts/prompts.go's subOwnerRoles. It builds the driver from that copy:
#   bash scripts/e2e/role-prompt-rule.sh --control unran-composition
# It exits 0 only when the driver fails at `FAIL step9-every-composition-prints-its-composed-size
# at composition-ran` and names that sub-owner composition as one no process ran.
#
# Run it from a checkout on a Linux host with go, git, jj 0.38 or later (the daemon's boot refuses
# to start without them), awk, bash, tar, bun and python3, as
#   LEGION_OMP_PATH=/opt/omp/bin/omp.real \
#     LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     bash scripts/e2e/role-prompt-rule.sh
# LEGION_OMP_PATH is required and names the Oh My Pi every pane runs, an absolute executable: this
# proof launches real agents, and no pin is guessed for it. It must name the native executable; an
# executable shell wrapper does not satisfy the driver's native-cache probe. In CI it is the build
# .omp-pin names (.github/actions/install-omp); in a Legion worker pod it is the fleet's build. The
# driver prints which build it ran.
# LEGION_TEST_PG_DSN is required and names the PostgreSQL the daemon migrates and runs on — CI's
# service, a devbox container and a pod's own embedded PostgreSQL all satisfy it on a loopback
# address, and this script starts none. That server must be this machine's: prerequisites reads
# the DSN with lib/loopback-dsn.sh's require_loopback_dsn and refuses a host that is not
# 127.0.0.1, localhost or ::1 with exit 2, before it builds or starts anything.
# The broker is the run's own: a nats-server from LEGION_E2E_NATS_BIN, or the pinned one this
# script installs with `go install` into a GOBIN of its own, started with JetStream on a port of
# the run's own and stopped on any exit. ROLE_PROMPT_RULE_EVIDENCE_DIR (default a fresh directory
# under TMPDIR, or /tmp when it is unset, kept and printed) keeps the transcript, the nats-server's
# log, the daemon's own and the driver's output; the run's work directory, the driver binary among
# it, is under TMPDIR too, since a pod's own disk is small and its TMPDIR names the issue's volume.
# The driver builds `legion` and packs the two plugins from this checkout itself, so it needs bun
# and the repository's node_modules. It needs no kube context, no Claude Code, no tmux and no model
# route — the panes are child process groups of the driver, each answered by its stand-in, and the
# operator's controller runs at a pseudo-terminal the driver opens (/dev/ptmx) — so it runs in a
# Legion pod, on a devbox and on a GitHub-hosted runner (.github/workflows/e2e.yaml).
# The run around the driver is lib/live-daemon-proof.sh's, which provider-error-retry.sh and
# claim-compaction.sh make too.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
arm=check
while [ $# -gt 0 ]; do
  case $1 in
    --control)
      case "${2:-}" in
        unran-composition) arm=$2 ;;
        *)
          echo "FAIL setup: --control takes unran-composition, not '${2:-}'" >&2
          exit 2
          ;;
      esac
      shift 2
      ;;
    *)
      echo "FAIL setup: unknown argument '$1': this script takes --control <name>" >&2
      exit 2
      ;;
  esac
done
if [ -z "${LEGION_OMP_PATH:-}" ]; then
  echo "FAIL setup: LEGION_OMP_PATH is required: it names the Oh My Pi every pane of this proof runs (an absolute executable path). This proof launches real agents and guesses no build." >&2
  exit 1
fi
if [ ! -x "$LEGION_OMP_PATH" ]; then
  echo "FAIL setup: LEGION_OMP_PATH ($LEGION_OMP_PATH) is not an executable file" >&2
  exit 1
fi
if [ "$arm" = check ]; then
  # shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
  . "$root/scripts/e2e/lib/live-daemon-proof.sh"
  live_daemon_proof 'role prompt rule' role-prompt-rule \
    TestEveryRoleIsLaunchedWithTheRulesItsOwnPromptCarriesLive \
    "${ROLE_PROMPT_RULE_EVIDENCE_DIR:-}"
  exit 0
fi

# The control: a scratch copy of the checkout, its working tree as it stands with no
# node_modules, the copy's own installed again, and the sub-owner of a merger's task added to the
# roles the copy's composer gives a sub-owner composition; the driver built from the copy. The
# driver's own list of the compositions it starts (subOwnerCompositions) is the checkout's, so no
# process runs the added one, and step 9 must name it.
# control_evidence is the control's evidence directory; the run's own library keeps its own in
# `evidence`. No other script names it: lib/start-settings.test.ts reads every script as one
# namespace, so a name another script binds to a nameref, as plan-pointer-drive.sh does `kept`,
# would taint every word this directory reaches.
control_evidence=${ROLE_PROMPT_RULE_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/role-prompt-rule-$arm-evidence.XXXXXXXX")}
mkdir -p "$control_evidence"
kit=$(mktemp -d "${TMPDIR:-/tmp}/role-prompt-rule-$arm.XXXXXXXX")
trap 'rm -rf "$kit"' EXIT
say() { echo "role-prompt-rule[$arm]: $*" | tee -a "$control_evidence/control.log"; }
copy=$kit/copy
# shellcheck source-path=SCRIPTDIR source=lib/controller-rig.sh
. "$root/scripts/e2e/lib/controller-rig.sh"
controller_rig_scratch_copy "$copy"
(cd "$copy" && bun install --frozen-lockfile) >>"$control_evidence/control.log" 2>&1
composer=$copy/packages/daemon/internal/prompts/prompts.go
mark='// the negative control: a sub-owner composition no process runs'
sed -i "s#^\(var subOwnerRoles = \[\]claim\.Role{.*claim\.RoleReviewer\)}\$#\1, claim.RoleMerger} $mark#" "$composer"
if [ "$(grep -cF "$mark" "$composer")" != 1 ]; then
  say "FAIL: the mutation did not apply: $composer holds no one subOwnerRoles line ending in claim.RoleReviewer to extend"
  exit 1
fi
say "the scratch copy's composer gives the sub-owner of a merger's task: $(grep -F "$mark" "$composer")"
driver=pass
(
  # The control changes only the composer, not these libraries.
  # shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
  . "$root/scripts/e2e/lib/live-daemon-proof.sh"
  root=$copy
  live_daemon_proof "role prompt rule $arm" "role-prompt-rule-$arm" \
    TestEveryRoleIsLaunchedWithTheRulesItsOwnPromptCarriesLive "$control_evidence"
) || driver=fail
grep -E '^(ok|FAIL) step[0-9]' "$control_evidence/proof.log" | tee -a "$control_evidence/control.log" || true
if [ "$driver" = pass ]; then
  say "FAIL: the driver passed over a composer that gives a composition no process ran"
  exit 1
fi
if ! grep -qF 'FAIL step9-every-composition-prints-its-composed-size at composition-ran (' "$control_evidence/proof.log"; then
  say "FAIL: the driver failed somewhere other than step 9's composition-ran; see $control_evidence/proof.log"
  exit 1
fi
if ! grep -qF "the composer composes the sub-owner of a merger's task, and no process of this proof ran that composition" "$control_evidence/proof.log"; then
  say "FAIL: step 9 failed at composition-ran without naming the sub-owner of a merger's task; see $control_evidence/proof.log"
  exit 1
fi
say "PASS ($arm); evidence $control_evidence"
