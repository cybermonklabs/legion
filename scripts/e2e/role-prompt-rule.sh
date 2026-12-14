#!/usr/bin/env bash
# The live proof that every role whose composition packages/daemon/internal/prompts/size_test.go's
# ceilings names runs a process launched with the prompt composed for it, and that each composed
# size, read from that process, is within its ceiling. The whole daemon is booted by the function
# `legion start` calls, over a real PostgreSQL and a real nats-server, with the current roles.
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
# The last step prints each composition's process, prompt file bytes, composed bytes, ceiling (read
# from size_test.go) and what started it, and fails at `within-ceiling` where one is over. The
# driver is packages/daemon/internal/daemon/role_prompt_rule_live_test.go, which this script builds
# with `-tags e2e`, over packages/daemon/internal/daemon/localruntime_live_test.go, the runtime that
# starts a pane with no tmux. Each step prints `== <name>`, what it observed and `ok <name>`, or
# `FAIL <name> at <assertion>`; the first that fails ends the run non-zero, naming it.
#
# The two negative controls of c-ceiling run from a scratch copy of the checkout whose merger's
# prompt part (packages/daemon/internal/prompts/roles/merger.md) has one more line, which adds
# exactly that many bytes, and build the driver and the size test from that copy:
#   bash scripts/e2e/role-prompt-rule.sh --control over-ceiling     # 501 bytes more
#   bash scripts/e2e/role-prompt-rule.sh --control within-ceiling   # 499 bytes more
# over-ceiling exits 0 only when the driver fails at `FAIL step9-every-composed-prompt-is-within-its-ceiling
# at within-ceiling` and the size test (TestEachComposedRoleTextHoldsItsCeiling) fails; within-ceiling
# only when the driver passes and the size test passes. Each holds only where the merger's ceiling is
# its composed size plus 500 bytes, as size_test.go records a ceiling.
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
        over-ceiling | within-ceiling) arm=$2 ;;
        *)
          echo "FAIL setup: --control takes over-ceiling or within-ceiling, not '${2:-}'" >&2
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

# A ceiling control: a scratch copy of the checkout, its working tree as it stands with no
# node_modules, the copy's own installed again, and one line of exactly `bytes` bytes added to the
# merger's own prompt part; the driver and the size test both built from the copy.
bytes=501 want_driver=fail want_size=fail
if [ "$arm" = within-ceiling ]; then
  bytes=499 want_driver=pass want_size=pass
fi
evidence=${ROLE_PROMPT_RULE_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/role-prompt-rule-$arm-evidence.XXXXXXXX")}
mkdir -p "$evidence"
kit=$(mktemp -d "${TMPDIR:-/tmp}/role-prompt-rule-$arm.XXXXXXXX")
trap 'rm -rf "$kit"' EXIT
say() { echo "role-prompt-rule[$arm]: $*" | tee -a "$evidence/control.log"; }
copy=$kit/copy
# shellcheck source-path=SCRIPTDIR source=lib/controller-rig.sh
. "$root/scripts/e2e/lib/controller-rig.sh"
controller_rig_scratch_copy "$copy"
(cd "$copy" && bun install --frozen-lockfile) >>"$evidence/control.log" 2>&1
part=$copy/packages/daemon/internal/prompts/roles/merger.md
before=$(wc -c <"$part")
python3 - "$part" "$bytes" <<'EOF'
import sys
path, n = sys.argv[1], int(sys.argv[2])
with open(path, "a", encoding="utf-8") as f:
    f.write("x" * (n - 1) + "\n")
EOF
say "the scratch copy's merger part grew from $before to $(wc -c <"$part") bytes"
driver=pass
(
  control_evidence=$evidence
  # The control changes only the merger prompt, not these libraries.
  # shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
  . "$root/scripts/e2e/lib/live-daemon-proof.sh"
  root=$copy
  live_daemon_proof "role prompt rule $arm" "role-prompt-rule-$arm" \
    TestEveryRoleIsLaunchedWithTheRulesItsOwnPromptCarriesLive "$control_evidence"
) || driver=fail
grep -E '^(FAIL step[0-9]|   composed size: "merger")' "$evidence/proof.log" | tee -a "$evidence/control.log" || true
size=pass
go -C "$copy/packages/daemon" test -count=1 -run '^TestEachComposedRoleTextHoldsItsCeiling$' -v ./internal/prompts/ >"$evidence/size-test.log" 2>&1 || size=fail
grep -E 'merger|^(--- |ok|FAIL)' "$evidence/size-test.log" | tee -a "$evidence/control.log" || true
say "the driver's run: $driver (wanted $want_driver); the size test: $size (wanted $want_size)"
if [ "$driver" = fail ] && ! grep -qF 'FAIL step9-every-composed-prompt-is-within-its-ceiling at within-ceiling (' "$evidence/proof.log"; then
  say "FAIL: the driver failed somewhere other than within-ceiling; see $evidence/proof.log"
  exit 1
fi
if [ "$driver" != "$want_driver" ] || [ "$size" != "$want_size" ]; then
  say "FAIL: the control $arm did not end where it must"
  exit 1
fi
say "PASS ($arm); evidence $evidence"
