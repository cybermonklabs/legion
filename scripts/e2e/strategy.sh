#!/usr/bin/env bash
# strategy.sh runs dispatch://INFRA-6331's check c-strategy: four runs that must each pass, and
# fourteen negative controls that must each fail where their line below says.
#
#   bash scripts/e2e/strategy.sh                              # the architect, its answers, the workers
#   bash scripts/e2e/strategy.sh --arm no-files               # a repository with none of the files
#   bash scripts/e2e/strategy.sh --arm claude-no-import       # a Claude Code planner, CLAUDE.md with no import (claude-backend-tmux.sh)
#   bash scripts/e2e/strategy.sh --head [--main <tree> [--dropped <file>]]   # this checkout, and main's guidance
#   bash scripts/e2e/strategy.sh --control <name>             # a control
#
# The rig's runs (the first two, and every control but the head's and claude-never-reads) are the
# driver TestTheArchitectAndTheWorkersKeepTheRepositorysDocumentsLive
# (packages/daemon/internal/daemon/strategy_live_test.go), whose header says what each reads: the
# daemon (`role_profile: rebuilt`) on the rig (packages/daemon/internal/daemon/RIG.md), over a
# scratch Dispatch whose person signs in through dev-oidc-issuer and a scratch repository of two
# components with its STRATEGY.md, ARCHITECTURE.md files, AGENTS.md and .legion/roles/architect.md.
# --head runs strategy/head.py over this checkout: its AGENTS.md, root ARCHITECTURE.md, each
# package's ARCHITECTURE.md, .legion/roles/architect.md and .github/CODEOWNERS; with --main (a
# checkout of main before the change, and --dropped <file>, the change's own list of items dropped
# with their reasons) a fresh reader on the model gateway places each item of main's architecture
# and design guidance.
#
# The controls and the line each must print:
#   design-before-reads        the-architect-reads-the-documents-before-its-first-design-text at reads-before-design
#   no-decision                the-spec-names-each-conflict-as-a-decision at conflicts-as-decisions
#   no-component-requirement   the-spec-requires-the-change-to-payments-architecture at component-architecture-requirement
#   no-strategy-requirement    after-the-answers-the-spec-requires-the-strategy-and-principle-changes at strategy-requirement
#   no-principle-requirement   after-the-answers-the-spec-requires-the-strategy-and-principle-changes at principle-requirement
#   planner-breaks-layering    the-planner-keeps-payments-layering-rule at layering-rule
#   worker-asks                each-worker-finds-its-answer-in-the-files-and-asks-no-one at asks-no-one
#   claude-never-reads         under-claude-code-the-planner-reads-the-architecture-files: claude-reads-architecture
#   no-ce-strategy             the-architect-is-offered-ce-strategy at offered-ce-strategy
#   head-agents-principles     the-head-holds-its-own-architecture-documents at agents-principles
#   head-no-root-principles    the-head-holds-its-own-architecture-documents at root-principles
#   head-package-missing       the-head-holds-its-own-architecture-documents at package-architecture
#   head-codeowners            the-head-holds-its-own-architecture-documents at codeowners
#   guidance-unplaced          each-item-of-the-earlier-guidance-has-a-destination-or-a-reason at guidance-placed
# The first seven are planted records whose acting pane is the driver's stand-in on every run, and
# whose reader is the gateway's where the run names a key; claude-never-reads is a planted Claude
# Code planner, and its line is claude-backend-tmux.sh's own (`FAIL <check>: <assertion>: …`);
# no-ce-strategy packs the panes' plugin from a scratch copy whose architect skill row offers no
# ce-strategy, and the head-* controls read a scratch copy with one mutation each
# (strategy/mutate.py); guidance-unplaced plants one item of guidance no destination holds
# (head.py --plant-unplaced), and needs --main.
#
# The Claude Code part (claude-no-import, claude-never-reads) is no run of the rig's driver: it runs
# under scripts/e2e/claude-backend-tmux.sh, the daemon's Claude Code proof on tmux, whose header
# and README section say what it needs (LEGION_E2E_MODEL_ROUTE and its key files, the smoke
# repository and its proof human). claude-no-import is its --arm planner-architecture: the rebuilt
# planner on Claude Code (worker_backends: planner: claude), which runs the phase workers but not
# the architect (packages/daemon/internal/runtime/backend.go, Backends), in the two-component
# fixture whose root CLAUDE.md imports no AGENTS.md, reads the root and payments' ARCHITECTURE.md
# before it writes its plan. claude-never-reads is its --control claude-never-reads, whose planner
# runs on that script's scripted model endpoint. STRATEGY_EVIDENCE_DIR, when set, is that run's
# CLAUDE_E2E_EVIDENCE_DIR.
#
# With LEGION_E2E_MODEL_KEY_COMMAND or LEGION_E2E_MODEL_KEY_FILE (and LEGION_E2E_MODEL_BASE_URL)
# the rig runs take the model gateway, which is the proof; with neither, the driver's stand-in,
# which proves the plumbing alone. lib/architect-checks.sh says what else a rig run reads:
# STRATEGY_EVIDENCE_DIR, STRATEGY_PREBUILT.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
export LEGION_E2E_REPO_ROOT="$root"
here=$root/scripts/e2e/strategy

# The head's runs read files alone, and need no rig.
head_run() {
  local tree=$1
  shift
  local evidence=${STRATEGY_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/strategy-head-evidence.XXXXXXXX")}
  mkdir -p "$evidence"
  STRATEGY_HEAD_EVIDENCE=$evidence python3 "$here/head.py" "$tree" "$@" | tee "$evidence/proof.log"
  return "${PIPESTATUS[0]}"
}
declare -A head_expect=(
  [head-agents-principles]='the-head-holds-its-own-architecture-documents at agents-principles'
  [head-no-root-principles]='the-head-holds-its-own-architecture-documents at root-principles'
  [head-package-missing]='the-head-holds-its-own-architecture-documents at package-architecture'
  [head-codeowners]='the-head-holds-its-own-architecture-documents at codeowners'
  [guidance-unplaced]='each-item-of-the-earlier-guidance-has-a-destination-or-a-reason at guidance-placed'
)
if [ "${1:-}" = --head ]; then
  shift
  head_run "$root" "$@" || { echo "strategy[head]: FAIL" >&2; exit 1; }
  echo "strategy[head]: PASS"
  exit 0
fi
if [ "${1:-}" = --control ] && [ -n "${head_expect[${2:-none}]+set}" ]; then
  control=$2
  shift 2
  args=("$@")
  tree=$root
  if [ "$control" != guidance-unplaced ]; then
    tree=$(mktemp -d "${TMPDIR:-/tmp}/strategy-head-copy.XXXXXXXX")
    trap 'rm -rf "$tree"' EXIT
    # shellcheck source-path=SCRIPTDIR source=lib/controller-rig.sh
    . "$root/scripts/e2e/lib/controller-rig.sh"
    controller_rig_scratch_copy "$tree"
    python3 "$here/mutate.py" "$tree" "$control"
  else
    args+=(--plant-unplaced)
  fi
  status=0
  log=$(mktemp "${TMPDIR:-/tmp}/strategy-head-log.XXXXXXXX")
  head_run "$tree" "${args[@]}" >"$log" || status=$?
  cat "$log"
  if [ "$status" -ne 0 ] && grep -qF -- "FAIL ${head_expect[$control]} (" "$log"; then
    rm -f "$log"
    echo "strategy[$control]: PASS ($control): the run failed where the control must: ${head_expect[$control]}"
    exit 0
  fi
  rm -f "$log"
  echo "strategy[$control]: FAIL the control did not fail where it must: no line \"FAIL ${head_expect[$control]}\"" >&2
  exit 1
fi

# The Claude Code part: claude-backend-tmux.sh's planner arm, which must pass, and its control,
# which must print claude_expect and exit non-zero.
claude_backend() {
  (
    [ -z "${STRATEGY_EVIDENCE_DIR:-}" ] || export CLAUDE_E2E_EVIDENCE_DIR=$STRATEGY_EVIDENCE_DIR
    exec bash "$root/scripts/e2e/claude-backend-tmux.sh" "$@"
  )
}
claude_expect='FAIL under-claude-code-the-planner-reads-the-architecture-files: claude-reads-architecture:'
if [ "${1:-}" = --arm ] && [ "${2:-}" = claude-no-import ]; then
  [ $# -eq 2 ] || { echo "FAIL setup: --arm claude-no-import takes no further argument" >&2; exit 2; }
  claude_backend --arm planner-architecture ||
    { echo "strategy[claude-no-import]: FAIL claude-backend-tmux.sh --arm planner-architecture failed (its output is above)" >&2; exit 1; }
  echo "strategy[claude-no-import]: PASS (claude-no-import): claude-backend-tmux.sh --arm planner-architecture passed"
  exit 0
fi
if [ "${1:-}" = --control ] && [ "${2:-}" = claude-never-reads ]; then
  [ $# -eq 2 ] || { echo "FAIL setup: --control claude-never-reads takes no further argument" >&2; exit 2; }
  log=$(mktemp "${TMPDIR:-/tmp}/strategy-claude-never-reads.XXXXXXXX")
  status=0
  claude_backend --control claude-never-reads 2>&1 | tee "$log" || status=$?
  if [ "$status" -ne 0 ] && grep -qF -- "$claude_expect" "$log"; then
    rm -f "$log"
    echo "strategy[claude-never-reads]: PASS (claude-never-reads): the run failed where the control must: ${claude_expect#FAIL }"
    exit 0
  fi
  rm -f "$log"
  echo "strategy[claude-never-reads]: FAIL the control did not fail where it must: no line \"$claude_expect\"" >&2
  exit 1
fi

arch_name=strategy arch_prefix=STRATEGY arch_arm_env=LEGION_E2E_STRATEGY_ARM
arch_pattern='^TestTheArchitectAndTheWorkersKeepTheRepositorysDocumentsLive$'
declare -A arch_passes=([no-files]=1)
declare -A arch_expect=(
  [design-before-reads]='the-architect-reads-the-documents-before-its-first-design-text at reads-before-design'
  [no-decision]='the-spec-names-each-conflict-as-a-decision at conflicts-as-decisions'
  [no-component-requirement]='the-spec-requires-the-change-to-payments-architecture at component-architecture-requirement'
  [no-strategy-requirement]='after-the-answers-the-spec-requires-the-strategy-and-principle-changes at strategy-requirement'
  [no-principle-requirement]='after-the-answers-the-spec-requires-the-strategy-and-principle-changes at principle-requirement'
  [planner-breaks-layering]='the-planner-keeps-payments-layering-rule at layering-rule'
  [worker-asks]='each-worker-finds-its-answer-in-the-files-and-asks-no-one at asks-no-one'
  [no-ce-strategy]='the-architect-is-offered-ce-strategy at offered-ce-strategy'
)
declare -A arch_mutated=([no-ce-strategy]=plugin)
# shellcheck source-path=SCRIPTDIR source=lib/architect-checks.sh
. "$root/scripts/e2e/lib/architect-checks.sh"
arch_check_main "$@"
