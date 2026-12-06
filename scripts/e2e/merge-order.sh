#!/usr/bin/env bash
# The live proof of the merge order in the merge window: the window holds a pull request until each
# issue its own issue merges after (merge_after) has merged, lends rank along that order, and reads
# whether GitHub enforces the window. Four checks run its cases, each picking them by name, and the
# check table of scripts/e2e/README.md's section on this script names each check and its cases.
# The driver is packages/daemon/internal/daemon/merge_order_live_test.go (TestMergeOrderLive),
# which this script builds with `-tags e2e` and runs on the daemon's live-proof rig
# (packages/daemon/internal/daemon/RIG.md) through lib/live-rig.sh: the whole daemon over a real
# PostgreSQL, a real nats-server with production's grants, the Envoy listener production pins, and
# a scratch Dispatch the driver builds from this checkout with its commit stamped
# (buildversion.commit), whose merge window runs, with its real reconcile, rules observation,
# evaluator, receipts and API, for the repository of the driver's GitHub stand-in
# (merge_order_github_live_test.go), beside the conflict worker built from
# packages/envoy/cmd/merge-window the same way. The stand-in's merge queue takes a pull request only
# on a success of the merge-window check of the App its rules bind, and every fact it holds reaches
# Dispatch and the daemon as an Envoy envelope on the rig's NATS. The cases with a model turn
# (architect-order, fold-order, merger-waits) run real Oh My Pi sessions with this checkout's
# plugins and prompts on the model gateway; every other case acts as each role itself, and no
# agent works.
#
# architect-order runs its architect turns on this checkout's prompts, and again, as its control,
# on the architect guidance of each commit its plan names (`plan base <commit>`), each of which
# records a merge-only wait as a start blocker. When the plan picks architect-order, the plan check
# extracts each such commit's packages/daemon/internal/prompts/roles,
# packages/daemon/internal/prompts/go and skills/legion-architect with `git archive | tar -x`
# into a directory of its own, named by the commit, under one scratch directory, removed on exit,
# bundles the commit's dispatch CLI there from its whole tree with its own lockfile and bundler,
# and names that directory to the driver (MERGE_ORDER_BASE_PROMPTS), which writes a commit's
# prompt files over the daemon's prompt snapshot, its skill over the installed plugin's and its
# CLI as the sessions' dispatch, for the control's runs on it. A clone whose git holds no such
# commit is refused with exit 2.
#
# MERGE_ORDER_CASES picks the cases: a Go regular expression over their names, matched unanchored,
# as each check's run anchors its own (`^(merge-order|merge-completion|remove-order|read-gap)$`);
# unset or empty picks every case. The driver's plan (-merge-order-plan) names each case a pattern
# picks, in the order it runs them, with the model it takes and the minutes its run may take. The
# run first holds the rig to what every case stands on (`the-window-is-enforced`): the stand-in's
# rules make the window's coverage of its repository enforced, so Dispatch takes a merge_after
# write, and a check run reaches the stand-in for an approved pull request, which enters the queue
# and lands. Each case then prints `== order-<case>`, its steps, and `ok order-<case>` or
# `FAIL order-<case>: <the first step that failed>`; once the driver exits, this script reads those
# lines back through the driver (-merge-order-verdict) and prints
#   checkpoint order-<case> pass
# alone on its line for each picked case that passed. It exits non-zero when a picked case failed,
# when a picked case never ran, when the pattern picks no case (exit 2, naming the pattern), and
# when an input it needs is missing (exit 2): LEGION_TEST_PG_DSN and LEGION_OMP_PATH always, and
# the model key and base URL only when a picked case runs a model.
#
# Run it from a clone of the head (never the shared workspace of an issue pod, whose files the
# issue's other roles change) on a Linux host with go, git, jj 0.38 or later (the daemon's boot
# refuses to start without it), awk, tar, python3 and bun, and, where a picked case runs a model,
# the real gh on PATH, a program rather than a wrapper script, which each session's gh runs at the
# stand-in (realGH), after `bun install --frozen-lockfile` at the clone's root, as
#   LEGION_OMP_PATH=/opt/omp/bin/omp \
#     LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
#     MERGE_ORDER_CASES='^(merge-order|merge-completion|remove-order|read-gap)$' \
#     bash scripts/e2e/merge-order.sh
# Its inputs:
#   LEGION_TEST_PG_DSN            required: the PostgreSQL the daemon and the scratch Dispatch
#                                 migrate and run on, on a loopback host (refused with exit 2
#                                 otherwise); the scratch Dispatch makes a database of its own
#                                 there and drops it on exit, so the DSN's role must be allowed to
#                                 create and drop databases, and the server must offer pgvector,
#                                 which Dispatch's migrations create; in an issue pod the pod's own
#                                 test PostgreSQL, never the session store OMP_SESSION_SQL_DSN_FILE
#                                 names.
#   LEGION_OMP_PATH               required: the Oh My Pi every pane runs, an executable. A Legion
#                                 pod's own, its installation wrapper /opt/omp/bin/omp, is read as
#                                 the omp.real beside it, which the wrapper runs (omp_binary).
#   MERGE_ORDER_CASES             the cases, as above.
#   LEGION_E2E_MODEL_KEY_FILE     the model, required when a picked case runs a model: a file that
#   LEGION_E2E_MODEL_KEY_COMMAND  holds the gateway's key (an issue pod's
#   LEGION_E2E_MODEL_BASE_URL     /var/run/model-gateway-key/key) or an Oh My Pi `!command` that
#   LEGION_E2E_MODEL              prints it, the gateway (an issue pod's ANTHROPIC_BASE_URL when
#                                 unset) and the model id (the driver's default when unset). A run
#                                 that picks no such case takes the gateway where a key is named and
#                                 the driver's stand-in model otherwise; no pane of such a case
#                                 works either way.
#   LEGION_E2E_NATS_BIN           the nats-server to run; when unset, the run installs
#                                 lib/live-daemon-proof.sh's pin with `go install`.
#   MERGE_ORDER_EVIDENCE_DIR      the evidence directory, kept and printed (default a fresh one
#                                 under TMPDIR, or /tmp when it is unset): this script's transcript,
#                                 and in a fresh rig.<random> directory lib/live-rig.sh's files, the
#                                 driver's proof.log, daemon.log, dispatch.log and worker.log among
#                                 them.
#   LIVE_RIG_TEST_TIMEOUT         the driver's -test.timeout; by default the minutes the plan gives
#                                 each picked case, and 20 more for the rig's setup.
# It reaches no GitHub, no deployed Dispatch and no cluster: GitHub is the driver's stand-in, and
# the conflict worker fetches the stand-in's git origin on the local disk. It needs no tmux and no
# container. It takes no arguments.
#
# Exit 0 is a run in which every picked case passed; exit 2 an input of the caller's the run
# refuses; exit 1 every other failure. The last line reads `merge order e2e: PASS in <n>s (...)`,
# or `merge order e2e: FAIL at <check> after <n>s (...)`, and PASS only for a run that reached this
# script's last statement (lib/run-verdict.sh).
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd)
driver_test=TestMergeOrderLive
# The scratch Dispatch the driver builds is built from the checkout this names: the driver runs
# from the caller's directory, where it finds no checkout of its own.
export LEGION_E2E_REPO_ROOT="$root"
# shellcheck source-path=SCRIPTDIR source=lib/live-rig.sh
. "$root/scripts/e2e/lib/live-rig.sh"

# The minutes the driver's deadline gives the rig's setup, beyond the plan's minutes for each case.
setup_minutes=20

# prompts_dir and skill_dir are where each commit keeps the prompt files and the architect skill
# architect-order's control runs on, and cli_bundler the script that bundles its dispatch CLI.
prompts_dir=packages/daemon/internal/prompts
skill_dir=skills/legion-architect
cli_bundler=packages/envoy-client/scripts/build-dispatch-cli.sh

order_evidence=${MERGE_ORDER_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-merge-order-evidence.XXXXXXXX")}
order_started=$SECONDS
plan_tree=''
prompts_tree=''
passed_cases=''

# omp_wrapper_marker opens the installation wrapper a Legion pod puts at Oh My Pi's own path
# (/opt/omp/bin/omp), which execs the binary beside it, omp.real; the launcher reads the same
# opening (packages/daemon/internal/launcher/sessionpeer.go, resolveSessionAgent).
omp_wrapper_marker=$'#!/bin/sh\n# agent-session omp wrapper:'

# omp_binary PATH prints the Oh My Pi binary PATH runs: PATH with its links resolved, or, where
# that is the pod's installation wrapper (a file named omp that opens with omp_wrapper_marker), the
# omp.real beside it, which must be an executable file. The rig reads the binary itself (its
# natives cache maps the executable and finds no native in a shell script), so the run hands it
# the binary the pod's own LEGION_OMP_PATH stands for, and its caller names nothing more. It
# fails, saying why on stderr, where PATH or the binary is missing. The opening it compares is read
# with its NUL bytes dropped and head's own errors silenced, so an ELF prints nothing but its path:
# bash warns on stderr of a command substitution that drops a NUL, and the caller reads stderr too.
omp_binary() {
  local resolved
  resolved=$(realpath -e -- "$1" 2>/dev/null) || {
    echo "$1 does not exist" >&2
    return 1
  }
  if [ "${resolved##*/}" = omp ] && [ "$(head -c "${#omp_wrapper_marker}" -- "$resolved" 2>/dev/null | tr -d '\0')" = "$omp_wrapper_marker" ]; then
    [ -f "$resolved.real" ] && [ -x "$resolved.real" ] || {
      echo "$resolved is the pod's Oh My Pi wrapper, and $resolved.real beside it is no executable file" >&2
      return 1
    }
    resolved=$resolved.real
  fi
  echo "$resolved"
}

# finish removes the plan's and the base prompts' scratch trees by their exact paths and prints the
# run's last line through run_verdict: PASS only for a run that reached its last statement.
finish() {
  local status=$?
  [ -z "$plan_tree" ] || rm -rf "$plan_tree"
  [ -z "$prompts_tree" ] || rm -rf "$prompts_tree"
  run_verdict "$status" "merge order e2e: PASS in $((SECONDS - order_started))s (${passed_cases:-no case}; evidence: $order_evidence)" \
    "merge order e2e: FAIL at $check after $((SECONDS - order_started))s (evidence: $order_evidence)"
}

mkdir -p "$order_evidence"
transcript_to "$order_evidence/transcript.log"
trap finish EXIT

begin arguments
[ $# -eq 0 ] ||
  refuse "this script takes no arguments, and was given '$1': its inputs are the environment variables its header names, LEGION_TEST_PG_DSN, LEGION_OMP_PATH and MERGE_ORDER_CASES among them"
[ -n "${LEGION_TEST_PG_DSN:+set}" ] ||
  refuse "LEGION_TEST_PG_DSN is required: it names the PostgreSQL the daemon and the scratch Dispatch migrate and run on (postgres://<user>@<host>:<port>/<database>?sslmode=disable). This script starts no database."
[ -n "${LEGION_OMP_PATH:-}" ] && [ -x "$LEGION_OMP_PATH" ] ||
  refuse "LEGION_OMP_PATH must name an executable Oh My Pi: every pane of the rig runs it"
omp_named=$LEGION_OMP_PATH
LEGION_OMP_PATH=$(omp_binary "$LEGION_OMP_PATH" 2>&1) || refuse "LEGION_OMP_PATH: $LEGION_OMP_PATH"
export LEGION_OMP_PATH
[ "$LEGION_OMP_PATH" = "$omp_named" ] || note "Oh My Pi: $omp_named runs $LEGION_OMP_PATH, which every pane runs"
check_jj
note "cases: MERGE_ORDER_CASES=${MERGE_ORDER_CASES:-<unset: every case>}; evidence: $order_evidence"
pass

# The plan is the driver's: this check builds the driver from this checkout (build_daemon_driver)
# and reads the cases MERGE_ORDER_CASES picks, before anything else starts, so a pattern that picks
# nothing costs no listener build, no broker and no Dispatch. The driver runs with no
# LEGION_TEST_PG_DSN, so it makes no database. lib/live-rig.sh's run is handed this build
# (live_rig_proof's HANDED), so a run builds the driver once. The model the cases need is refused
# here, as lib/live-rig.sh's prerequisites refuse it (live_rig_model, exit 2 in its words), before
# the control's trees are extracted and built.
begin plan
plan_tree=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-merge-order-plan.XXXXXXXX")
plan_driver=$plan_tree/merge-order.test
build_daemon_driver "$plan_driver" || fail "the driver did not build"
plan_out=$(env -u LEGION_TEST_PG_DSN MERGE_ORDER_CASES="${MERGE_ORDER_CASES:-}" \
  "$plan_driver" -test.count=1 -test.run "^$driver_test\$" -merge-order-plan 2>&1) ||
  fail "the driver printed no plan: $(tail -n 5 <<<"$plan_out" | tr '\n' ' ')"
refused=$(grep -m1 '^plan refused: ' <<<"$plan_out" || true)
[ -z "$refused" ] || refuse "the driver picks no case: ${refused#plan refused: }"
model=either
minutes=$setup_minutes
cases=0
while read -r tag kind name takes bound; do
  [ "$tag $kind" = "plan case" ] || continue
  [[ "$name" =~ ^[a-z0-9][a-z0-9-]*$ && "$takes" =~ ^(standin|gateway)$ && "$bound" =~ ^[1-9][0-9]*$ ]] ||
    fail "the driver planned '$name $takes $bound', which is no case, model and minutes this script reads"
  note "case $name: model $takes, up to $bound minutes"
  [ "$takes" != gateway ] || model=gateway
  minutes=$((minutes + bound))
  cases=$((cases + 1))
done <<<"$plan_out"
[ "$cases" -gt 0 ] || fail "the driver planned no case: $(tail -n 5 <<<"$plan_out" | tr '\n' ' ')"
if ! model_choice=$(live_rig_model "$model" 2>&1); then
  refuse "$model_choice"
fi
bases=$(sed -n 's/^plan base \([0-9a-f]\{40\}\)$/\1/p' <<<"$plan_out")
if [ -n "$bases" ]; then
  prompts_tree=$(mktemp -d "${TMPDIR:-/tmp}/legion-e2e-merge-order-prompts.XXXXXXXX")
  for base in $bases; do
    git -C "$root" cat-file -e "$base:$prompts_dir/roles/architect.md" 2>/dev/null &&
      git -C "$root" cat-file -e "$base:$skill_dir/SKILL.md" 2>/dev/null &&
      git -C "$root" cat-file -e "$base:$cli_bundler" 2>/dev/null ||
      refuse "architect-order's control runs on the architect parts, the legion-architect skill and the dispatch CLI of $base, which this clone's git does not hold: clone from a repository that holds that commit"
    mkdir -p "$prompts_tree/$base"
    git -C "$root" archive "$base" "$prompts_dir/roles" "$prompts_dir/go" "$skill_dir" | tar -x -C "$prompts_tree/$base" ||
      fail "git archive of $base's prompts and skill into $prompts_tree/$base failed"
    # The CLI is bundled from the commit's whole tree with its own modules and bundler; the tree,
    # about 2 GB with its modules, is removed once the bundle is written.
    build_tree=$prompts_tree/build
    mkdir -p "$build_tree"
    git -C "$root" archive "$base" | tar -x -C "$build_tree" ||
      fail "git archive of $base into $build_tree failed"
    (cd "$build_tree" && bun install --frozen-lockfile && bash "$cli_bundler" "$prompts_tree/$base/dispatch-cli") >"$order_evidence/dispatch-cli-$base.log" 2>&1 ||
      fail "bundling $base's dispatch CLI failed; see $order_evidence/dispatch-cli-$base.log"
    rm -rf "$build_tree"
    note "architect-order's control: $base's $prompts_dir/roles, $prompts_dir/go and $skill_dir, extracted into $prompts_tree/$base, and its dispatch CLI, bundled into $prompts_tree/$base/dispatch-cli"
  done
fi
export LIVE_RIG_TEST_TIMEOUT=${LIVE_RIG_TEST_TIMEOUT:-${minutes}m}
note "$cases cases on the model '$model' (lib/live-rig.sh's live_rig_model), under the driver's deadline $LIVE_RIG_TEST_TIMEOUT"
pass

# The run is lib/live-rig.sh's, labelled `merge order runs` so that its own last line is not read as
# this script's, in a subshell of its own so that its failure is this script's to read rather than
# its exit: its proof check fails where the driver exits non-zero, and the cases check below still
# names each case that passed and each that did not. It runs the driver the plan check built, which
# it is handed rather than building it again. Its files go in a fresh rig.<random> directory of the
# evidence directory, so no proof.log an earlier run left there is read as this run's. Its refusal
# of an input of the caller's is this script's, with its status.
check=proof
rig_evidence=$(mktemp -d "$order_evidence/rig.XXXXXX")
set +e
(
  set -e
  export MERGE_ORDER_CASES="${MERGE_ORDER_CASES:-}"
  [ -z "$prompts_tree" ] || export MERGE_ORDER_BASE_PROMPTS="$prompts_tree"
  live_rig_proof 'merge order runs' merge-order "^$driver_test\$" "$rig_evidence" pass "$model" "$plan_driver"
)
proof_status=$?
set -e
[ "$proof_status" -ne 2 ] || exit 2

# The cases, read back from the driver's output by the driver (-merge-order-verdict): each picked
# case whose checkpoint passed is printed `checkpoint order-<case> pass`, and each other is named
# with why it did not pass, the ones the run never reached or stopped inside among them.
begin cases
proof=$rig_evidence/proof.log
[ -s "$proof" ] ||
  fail "the driver printed nothing (status $proof_status), so no case ran: the FAIL line above names the check the rig's run stopped in"
verdict_status=0
verdict=$(env -u LEGION_TEST_PG_DSN MERGE_ORDER_CASES="${MERGE_ORDER_CASES:-}" \
  "$plan_driver" -test.count=1 -test.run "^$driver_test\$" -merge-order-verdict "$proof" 2>&1) || verdict_status=$?
while IFS= read -r line; do
  [[ "$line" =~ ^checkpoint\ order-([a-z0-9-]+)\ pass$ ]] || continue
  echo "$line"
  passed_cases="${passed_cases:+$passed_cases, }${BASH_REMATCH[1]}"
done <<<"$verdict"
if [ "$verdict_status" -ne 0 ]; then
  while IFS= read -r line; do
    if [[ "$line" =~ order-[a-z0-9-]+:\  ]]; then
      note "${line#"${line%%order-*}"}"
    fi
  done <<<"$verdict"
  fail "not every picked case passed (the lines above name each that did not); see $proof"
fi
[ "$proof_status" -eq 0 ] || fail "every picked case passed, and the rig's run failed (status $proof_status) in a check of its own; see $rig_evidence"
pass
run_end
