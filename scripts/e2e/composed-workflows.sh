#!/usr/bin/env bash
# Real-process reader proof and pinned-writer capture. Run in CI or a build Job, never an issue
# pod. Reuses lib/live-daemon-proof.sh: loopback LEGION_TEST_PG_DSN (pgvector and CREATEDB),
# Go, Bun after bun install, git, jj, jq, tar, awk, python3 and libpq are required. No model key,
# live session database, Docker or OMP process is used. The library starts the real NATS server.
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd -P)
pinned=4803fa099a4d9cf439f8814daa4d8f76bdf4ff65
cases=readers
cases_given=
writer=
forms=
control=
upgrade_input=
producer_archive=
evidence=${COMPOSED_WORKFLOWS_EVIDENCE_DIR:-}
usage() {
  echo "usage: $0 [--cases NAME[,NAME...]] [--control NAME] [--upgrade-input DIR] [--producer-archive TAR] [--evidence-dir DIR]" >&2
  echo "       $0 --capture-writer HASH --forms ordinary-child,held-parent --evidence-dir DIR" >&2
  exit 2
}
refuse_input() { echo "composed-workflows: $*" >&2; exit 2; }
while (($#)); do
  case "$1" in
    --cases) (($# >= 2)) || usage; cases=$2; cases_given=1; shift 2 ;;
    --capture-writer) (($# >= 2)) || usage; writer=$2; shift 2 ;;
    --forms) (($# >= 2)) || usage; forms=$2; shift 2 ;;
    --control) (($# >= 2)) || usage; control=$2; shift 2 ;;
    --upgrade-input) (($# >= 2)) || usage; upgrade_input=$2; shift 2 ;;
    --producer-archive) (($# >= 2)) || usage; producer_archive=$2; shift 2 ;;
    --evidence-dir) (($# >= 2)) || usage; evidence=$2; shift 2 ;;
    --help|-h) usage ;;
    *) usage ;;
  esac
done
declared_cases=,
if [[ -n "$writer" ]]; then
  [[ -z "$cases_given$control" && -n "$forms" ]] || usage
  [[ "$writer" == "$pinned" ]] || refuse_input "no capture implementation for producer $writer"
  [[ "$forms" != ,* && "$forms" != *, && "$forms" != *,,* ]] || usage
  IFS=, read -r -a selected_forms <<<"$forms"
  declared_forms=,
  for form in "${selected_forms[@]}"; do
    case "$form" in ordinary-child|held-parent) ;; *) refuse_input "producer $writer cannot capture form $form" ;; esac
    [[ "$declared_forms" != *",$form,"* ]] || refuse_input "duplicate form $form"
    declared_forms+="$form,"
  done
else
  [[ -z "$forms" ]] || usage
  [[ -n "$cases" && "$cases" != ,* && "$cases" != *, && "$cases" != *,,* ]] || usage
  IFS=, read -r -a selected_cases <<<"$cases"
  for item in "${selected_cases[@]}"; do
    case "$item" in
      readers|unplanned-takeover|handover|identity|mixed|nested|scoped-view|upgrade|views) ;;
      index|needs|subset|child-wait-defaults|disposition)
        refuse_input "case $item is not available" ;;
      *) refuse_input "unknown case $item" ;;
    esac
    [[ "$declared_cases" != *",$item,"* ]] || refuse_input "duplicate case $item"
    declared_cases+="$item,"
  done
fi
for tool in go bun git jj jq tar awk python3; do command -v "$tool" >/dev/null || refuse_input "$tool is required"; done
if [[ -n "$writer" ]]; then command -v pg_dump >/dev/null || refuse_input 'pg_dump is required for writer captures'; fi
if [[ "$declared_cases" == *,upgrade,* || "$control" == upgrade-* ]]; then
  [[ -n "$upgrade_input" && -d "$upgrade_input" ]] ||
    refuse_input 'UNKNOWN upgrade input: --upgrade-input must name the two-release harness capture directory'
  upgrade_input=$(cd "$upgrade_input" && pwd -P)
  for file in planned-child-operations.json planned-child-daemon.dump planned-child-dispatch.dump; do
    [[ -s "$upgrade_input/$file" ]] || refuse_input "UNKNOWN upgrade input: missing $file"
  done
  command -v pg_restore >/dev/null || refuse_input 'pg_restore is required for upgrade'
elif [[ -n "$upgrade_input" ]]; then
  refuse_input '--upgrade-input is only for upgrade'
fi
if [[ -n "$producer_archive" ]]; then
  [[ -s "$producer_archive" ]] || refuse_input '--producer-archive must name a nonempty git archive'
  producer_archive=$(realpath -- "$producer_archive")
  [[ "$(git get-tar-commit-id <"$producer_archive")" == "$pinned" ]] ||
    refuse_input "--producer-archive must record the pinned producer commit $pinned"
fi
[[ -d "$root/node_modules" ]] || refuse_input 'run bun install at the checkout root first'
[[ -n "${LEGION_TEST_PG_DSN:-}" ]] || refuse_input 'LEGION_TEST_PG_DSN must name an isolated loopback test server'
# These are never read, copied or handed to a child, even if the caller is a live agent pane.
unset OMP_SESSION_SQL_DSN_FILE OMP_SESSION_SQL_DSN OMP_SESSION_STORAGE
# shellcheck source-path=SCRIPTDIR source=lib/loopback-dsn.sh
. "$root/scripts/e2e/lib/loopback-dsn.sh"
unset PGHOSTADDR PGSERVICE PGSERVICEFILE
db_host=''
require_loopback_env db_host LEGION_TEST_PG_DSN 'this run creates and drops its own databases' ||
  refuse_input "$db_host"
scratch=$(mktemp -d "${TMPDIR:-/tmp}/composed-workflows-builds.XXXXXXXX")
trap 'rm -rf -- "$scratch"' EXIT
if [[ -z "$evidence" ]]; then evidence=$(mktemp -d "${TMPDIR:-/tmp}/composed-workflows-evidence.XXXXXXXX"); fi
mkdir -p "$evidence"
evidence=$(cd "$evidence" && pwd -P)
[[ -z "$(find "$evidence" -mindepth 1 -maxdepth 1 ! -name output.log -print -quit)" ]] ||
  refuse_input "evidence directory already holds a run: $evidence"
export LEGION_E2E_COMPOSED_EVIDENCE="$evidence"

if [[ -n "$control" ]]; then
  patch_names=("$control")
  case "$control" in
    remove-issue)
      control_case=readers; assertion='want since 17 and creatable_since'
      sources=(packages/envoy/internal/dispatch/pmdoc/schema/blocks.json) ;;
    drop-client-issue)
      control_case=readers; assertion='client dropped qualified workflow binding'
      sources=(packages/daemon/internal/dispatch/client.go) ;;
    exclusive-ownership)
      control_case=unplanned-takeover; assertion='queued admission gave an independent reservation while take-in held it'
      sources=(packages/daemon/internal/record/project.go) ;;
    plan-before-start)
      control_case=unplanned-takeover; assertion='started an independent default pipeline before its owner selected a plan'
      sources=(packages/daemon/internal/record/take_in.go) ;;
    silent-holder|live-manager)
      control_case=unplanned-takeover; assertion="$control ownership: take_in gave"
      sources=(packages/daemon/internal/core/workflow/acquire.go) ;;
    fresh-adoption)
      control_case=handover; assertion='handover preservation: saved position, branch, attempt or verdict changed'
      sources=(packages/daemon/internal/admit/take_in.go) ;;
    management-fence)
      control_case=handover; assertion="handover management fence: the old manager's late register_plan was not refused"
      patch_names+=(management-fence-claim)
      sources=(packages/daemon/internal/record/managers.go packages/daemon/internal/workflow/take_over.go) ;;
    skip-acknowledgement)
      control_case=handover; assertion='handover acknowledgement: a live manager without acknowledgement did not prevent reservation'
      sources=(packages/daemon/internal/core/workflow/acquire.go) ;;
    forget-skipped)
      control_case=handover; assertion="handover fresh architect: the taken issue's next architect start resumed the old session"
      sources=(packages/daemon/internal/workflow/take_over.go) ;;
    identity-proxy-start)
      control_case=identity; assertion='the reference started parent executions of the child: duplicate runtime launch'
      sources=(packages/daemon/internal/workflow/tasks.go) ;;
    identity-ready-is-close)
      control_case=identity; assertion='workflow closed before its production check passed'
      sources=(packages/daemon/internal/daemon/sub_workflow_test.go) ;;
    identity-stale-parent-read)
      control_case=identity; assertion="parent composition still reports verification pending after the child's pass"
      sources=(packages/envoy/internal/dispatch/api/sub_workflow_steps.go) ;;
    mixed-wrong-identity)
      control_case=mixed; assertion='the independent inline task ran under the wrong issue identity'; patch_names=() ;;
    mixed-unneeded-wait)
      control_case=mixed; assertion='the independent inline task waited on a child without a declared prerequisite'; patch_names=() ;;
    mixed-missing-wait)
      control_case=mixed; assertion='the dependent inline task ran before the child reported readiness'; patch_names=() ;;
    nested-top-level)
      control_case=nested; assertion='h started before f2 was done'; patch_names=() ;;
    nested-no-acceptance)
      control_case=nested; assertion='no sub-owner acceptance at'; patch_names=() ;;
    nested-ignore-part-cycle)
      control_case=nested; assertion='the plan took the four-part wait cycle'
      sources=(packages/daemon/internal/plan/validate_waits.go) ;;
    apply-caller-create-scope)
      control_case=scoped-view; assertion='selecting an inline workflow made no child view'
      sources=(packages/envoy/internal/dispatch/api/sub_workflow.go) ;;
    upgrade-independent-view)
      control_case=upgrade; assertion='upgraded parent and child view disagree on the canonical run'
      sources=(packages/envoy/internal/dispatch/api/issue_create.go) ;;
    upgrade-regenerate-step)
      control_case=upgrade; assertion='migration lost the retained step identity or completion'
      sources=(packages/daemon/internal/daemon/composed_workflows_upgrade_test.go) ;;
    upgrade-unsupported-write)
      control_case=upgrade; assertion='unsupported write changed ownership or selected plan'
      sources=(packages/daemon/internal/api/plan.go) ;;
    views-independent-progress)
      control_case=views; assertion='child page disagrees with canonical workflow at pending'
      sources=(packages/dispatch/e2e/canonical-workflow.e2e.ts packages/envoy/internal/dispatch/api/steps.go) ;;
    *) refuse_input "unknown control $control" ;;
  esac
  [[ -z "$cases_given" || "$cases" == "$control_case" ]] ||
    refuse_input "control $control requires --cases $control_case"
  mkdir "$scratch/control"
  LEGION_E2E_COMPOSED_HARNESS_REVISION=$(git -C "$root" rev-parse --verify HEAD)
  git -C "$root" archive "$LEGION_E2E_COMPOSED_HARNESS_REVISION" | tar -x -C "$scratch/control"
  (cd "$scratch/control" && bun install --frozen-lockfile) >"$evidence/control-bun-install.log" 2>&1 ||
    refuse_input "bun install in the control's copy failed; see $evidence/control-bun-install.log"
  control_args=(--cases "$control_case" --evidence-dir "$evidence/run")
  if [[ -n "$producer_archive" ]]; then control_args+=(--producer-archive "$producer_archive"); fi
  if [[ "$control_case" == upgrade ]]; then control_args+=(--upgrade-input "$upgrade_input"); fi
  if ((${#patch_names[@]})); then
    patches=()
    for name in "${patch_names[@]}"; do
      patches+=("$scratch/control/scripts/e2e/controls/composed-workflows/$name.patch")
    done
    cat "${patches[@]}" >"$evidence/control.patch"
    git -C "$scratch/control" apply "${patches[@]}"
    sha256sum "${patches[@]}" >"$evidence/control-source.sha256"
    for source in "${sources[@]}"; do
      sha256sum "$scratch/control/$source" >>"$evidence/control-source.sha256"
    done
  else
    export COMPOSED_WORKFLOWS_CONTROL="$control"
  fi
  export LEGION_E2E_COMPOSED_HARNESS_REVISION
  status=0
  bash "$scratch/control/scripts/e2e/composed-workflows.sh" "${control_args[@]}" >"$evidence/control.log" 2>&1 || status=$?
  [[ "$status" -ne 0 ]] || refuse_input "control $control passed; its behavioral assertion did not fail"
  awk -v expected="$assertion" 'index($0, expected) { found=1 } END { exit !found }' "$evidence/control.log" ||
    refuse_input "control failed before its required behavioral assertion; see $evidence/control.log"
  jq -n --arg control "$control" --arg assertion "$assertion" --argjson status "$status" \
    '{control:$control, assertion:$assertion, failing_status:$status, complete:true}' >"$evidence/control.json"
  echo "CONTROL $control: observed required behavioral failure (exit $status); evidence: $evidence"
  exit 0
fi

if [[ "$declared_cases" == *,views,* ]]; then
  chromium=$(cd "$root/packages/dispatch" && bun -e 'const { chromium } = await import("@playwright/test"); console.log(chromium.executablePath())')
  if [[ ! -x "$chromium" ]]; then
    (cd "$root/packages/dispatch" && bunx playwright install chromium)
  fi
  [[ -x "$chromium" ]] || refuse_input "pinned Chromium not executable: $chromium"
  (cd "$root/packages/dispatch" && bun run build:contracts && bun run build:web) >"$evidence/browser-web-build.log" 2>&1
  export LEGION_E2E_COMPOSED_CHROMIUM="$chromium"
fi
if [[ -n "$upgrade_input" ]]; then
  export LEGION_E2E_COMPOSED_UPGRADE_INPUT="$upgrade_input"
  (cd "$upgrade_input" && sha256sum planned-child-operations.json planned-child-daemon.dump planned-child-dispatch.dump) >"$evidence/upgrade-input.sha256"
fi
if [[ "$declared_cases" == *,nested,* ]]; then
  gate_source="$scratch/composition-gate.go"
  cat >"$gate_source" <<'GO'
package main

import (
	"context"
	"encoding/json"
	"log"
	"os"
	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func main() {
	ctx := context.Background()
	db, err := store.Open(ctx, os.Getenv("COMPOSED_GATE_DSN"))
	if err != nil {
		log.Fatal(err)
	}
	defer db.Pool.Close()
	number, err := strconv.Atoi(os.Args[4])
	if err != nil {
		log.Fatal(err)
	}
	gate := api.NewGateReader(api.Deps{Store: db}, nil)
	result, err := gate.ResultsAt(ctx, os.Args[1], os.Args[2], os.Args[3], "", number, mergebot.SnapshotChecks{})
	if err != nil {
		log.Fatal(err)
	}
	if err := json.NewEncoder(os.Stdout).Encode(result); err != nil {
		log.Fatal(err)
	}
}
GO
  jq -n --arg path "$root/packages/envoy/cmd/composition-gate/main.go" --arg file "$gate_source" \
    '{Replace:{($path):$file}}' >"$scratch/gate-overlay.json"
  go -C "$root/packages/envoy" build -overlay "$scratch/gate-overlay.json" -o "$scratch/composition-gate" ./cmd/composition-gate
  export LEGION_E2E_COMPOSED_GATE="$scratch/composition-gate"
fi

# Use an earlier producer from its exact pinned commit, without changing the caller's checkout.
# The archive is kept in evidence by checksum. A build Job without Git transport uses the
# exact producer archive staged by its caller.
if [[ -n "$producer_archive" ]]; then
  archive=$producer_archive
else
  source_repo=$root
  if ! git -C "$root" cat-file -e "$pinned^{commit}" 2>/dev/null; then
    git init --bare "$scratch/source.git"
    git -C "$scratch/source.git" fetch --depth=1 https://github.com/cybermonklabs/legion.git "$pinned"
    source_repo=$scratch/source.git
  fi
  archive="$scratch/producer.tar"
  git -C "$source_repo" archive "$pinned" >"$archive"
fi
mkdir "$scratch/previous"
sha256sum "$archive" | awk '{print $1}' >"$evidence/producer-archive.sha256"
tar -xf "$archive" -C "$scratch/previous"
(cd "$scratch/previous" && bun install --frozen-lockfile --ignore-scripts)
reader_overlay=packages/daemon/internal/dispatch/composed_previous_reader_test.go
reader_overlay_sha=
previous_migrator=
if [[ -z "$writer" ]]; then
  go -C "$scratch/previous/packages/envoy" build -tags testhooks -o "$scratch/previous-dispatch" ./cmd/dispatch
fi
if [[ "$declared_cases" == *,readers,* ]]; then
  cp "$root/$reader_overlay" "$scratch/previous/$reader_overlay"
  reader_overlay_sha=$(sha256sum "$scratch/previous/$reader_overlay" | awk '{print $1}')
  go -C "$scratch/previous/packages/daemon" test -c -tags e2e -o "$scratch/previous-plan-reader.test" ./internal/dispatch
fi
takeover_sha=
handover_sha=
previous_migrator_sha=
if [[ "$declared_cases" == *,unplanned-takeover,* || "$declared_cases" == *,handover,* ]]; then
  migrator=packages/daemon/cmd/composed-previous-migrator
  mkdir "$scratch/previous/$migrator"
  cat >"$scratch/previous/$migrator/main.go" <<'GO'
package main

import (
	"context"
	"fmt"
	"log"
	"os"

	"github.com/sjawhar/legion/daemon/internal/store"
)

func main() {
	ctx := context.Background()
	db, err := store.Open(ctx, os.Getenv("LEGION_POSTGRES_DSN"))
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()
	n, err := db.Migrate(ctx)
	if err != nil {
		log.Fatal(err)
	}
	if n == 0 {
		log.Fatal("previous daemon applied no migrations to the empty database")
	}
	fmt.Printf("previous daemon applied %d migrations\n", n)
}
GO
  previous_migrator="$scratch/previous-daemon-migrate"
  go -C "$scratch/previous/packages/daemon" build -o "$previous_migrator" ./cmd/composed-previous-migrator
  previous_migrator_sha=$(sha256sum "$scratch/previous/$migrator/main.go" | awk '{print $1}')
  takeover_sha=$(sha256sum "$root/packages/daemon/internal/daemon/composed_workflows_takeover_test.go" | awk '{print $1}')
fi
if [[ "$declared_cases" == *,handover,* ]]; then
  handover_sha=$(sha256sum "$root/packages/daemon/internal/daemon/composed_workflows_handover_test.go" | awk '{print $1}')
fi
harness_revision=${LEGION_E2E_COMPOSED_HARNESS_REVISION:-}
if [[ -z "$harness_revision" ]]; then harness_revision=$(git -C "$root" rev-parse HEAD); fi
harness_file=packages/daemon/internal/daemon/composed_workflows_capture_test.go
harness_sha=$(sha256sum "$root/$harness_file" | awk '{print $1}')
jq -n --arg producer "$pinned" --arg harness "$harness_revision" \
  --arg harness_file "$harness_file" --arg harness_sha "$harness_sha" \
  --arg reader_overlay "$reader_overlay" --arg reader_overlay_sha "$reader_overlay_sha" \
  --arg takeover_sha "$takeover_sha" --arg previous_migrator_sha "$previous_migrator_sha" \
  --arg handover_sha "$handover_sha" \
  --arg cases "$cases" --arg forms "$forms" --arg writer "$writer" \
  '{production_source:(if $writer == "" then $harness else $producer end), previous_source:$producer,
    harness_revision:$harness, harness_file:$harness_file, harness_file_sha256:$harness_sha,
    previous_readers_on_current_server:(if ($cases | split(",") | index("readers")) != null and $writer == "" then {
      cli:"packages/envoy-client/bin/dispatch.ts of previous_source, unchanged, under bun",
      daemon_client:"PlanDocument of previous_source packages/daemon/internal/dispatch, unchanged",
      daemon_client_overlay:$reader_overlay, daemon_client_overlay_sha256:$reader_overlay_sha,
      daemon_client_build:"go -C PREVIOUS/packages/daemon test -c -tags e2e ./internal/dispatch",
      server:"production_source Dispatch; previous_source Dispatch also creates and migrates the database before production_source migrates it forward, and gives the DOC_NEWER_CONTENT refusal"}
      else null end),
    takeover_upgrade:(if $takeover_sha == "" then null else {
      harness_sha256:$takeover_sha, previous_daemon_migrator_sha256:$previous_migrator_sha,
      previous_daemon_store:"store.Migrate of previous_source packages/daemon/internal/store"
    } end),
    handover_harness_sha256:(if $handover_sha == "" then null else $handover_sha end),
    cases:(if $writer == "" then $cases else "" end), forms:$forms, capture_writer:$writer,
    command:(if $writer == "" then "bash scripts/e2e/composed-workflows.sh --cases " + $cases + " --evidence-dir DIR"
      else "bash scripts/e2e/composed-workflows.sh --capture-writer " + $writer + " --forms " + $forms + " --evidence-dir DIR" end),
    credentials:"isolated fixture credentials only; redacted from captures"}' >"$evidence/producer-manifest.json"
proof_evidence=$evidence

# The shared run (lib/live-daemon-proof.sh) is made in a subshell, whose last command it is, since
# the script then reads each named case's or form's own line and completion record. That cases
# check is this script's, and the script's last statement calls run_end (lib/run-verdict.sh), so
# finish prints PASS only for a run that reached it.
# shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
. "$root/scripts/e2e/lib/live-daemon-proof.sh"
evidence=$proof_evidence
composed_label='composed workflows'
if [[ -n "$writer" ]]; then composed_label='composed workflow writer capture'; fi
composed_started=$SECONDS
finish() {
  local status=$?
  rm -rf -- "$scratch"
  run_verdict "$status" \
    "$composed_label cases: PASS in $((SECONDS - composed_started))s (evidence: $evidence)" \
    "$composed_label cases: FAIL at $check after $((SECONDS - composed_started))s (evidence: $evidence)"
}
trap finish EXIT

check=run
set +e
(
  set -e
  if [[ -n "$writer" ]]; then
    cp "$root/$harness_file" "$scratch/previous/$harness_file"
    # Only a _test.go overlay is added. No production source or generated file is rewritten.
    root=$scratch/previous
    export LEGION_E2E_REPO_ROOT="$root" LEGION_E2E_COMPOSED_WRITER="$writer" LEGION_E2E_COMPOSED_FORMS="$forms"
    live_daemon_proof "$composed_label" composed-workflows-capture TestComposedWorkflowsCaptureWriter "$evidence"
  else
    export LEGION_E2E_REPO_ROOT="$root" LEGION_E2E_COMPOSED_CASES="$cases"
    export LEGION_E2E_COMPOSED_PREVIOUS_ROOT="$scratch/previous" LEGION_E2E_COMPOSED_PREVIOUS_DISPATCH="$scratch/previous-dispatch"
    export LEGION_E2E_COMPOSED_PREVIOUS_PLAN_READER="$scratch/previous-plan-reader.test"
    export LEGION_E2E_COMPOSED_PREVIOUS_MIGRATOR="$previous_migrator"
    if [[ "$declared_cases" == *,readers,* ]]; then
      go -C "$root/packages/envoy" test -count=1 -v -run '^TestTheTaskIssueIsReadAtNAndCreatedFromALaterVersion$' ./internal/dispatch/pmdoc 2>&1 | tee "$evidence/manifest.log"
      missing=$(go_tests_passed "$evidence/manifest.log" TestTheTaskIssueIsReadAtNAndCreatedFromALaterVersion) || fail "manifest case did not run: $missing"
    fi
    require_dispatch_cli
    if ((${#selected_cases[@]} == 1)); then
      live_daemon_proof "$composed_label" composed-workflows TestComposedWorkflowsLive "$evidence"
    else
      driver="$scratch/composed-workflows.test"
      build_daemon_driver "$driver"
      for item in "${selected_cases[@]}"; do
        (
          export LEGION_E2E_COMPOSED_CASES="$item" LEGION_E2E_COMPOSED_EVIDENCE="$evidence/$item"
          live_daemon_proof "$composed_label $item" composed-workflows TestComposedWorkflowsLive "$evidence/$item" "" "$driver"
        )
      done
    fi
  fi
)
run_status=$?
set -e
# The lib's refusal of an input of the caller's is this script's, with its status.
[[ "$run_status" -ne 2 ]] || exit 2
[[ "$run_status" -eq 0 ]] || fail "the run failed (status $run_status); its FAIL line is above"

begin cases
: >"$evidence/case-results.log"
if [[ -n "$writer" ]]; then
  awk '{sub(/^ +/, ""); print}' "$evidence/proof.log" >"$evidence/case-results.log"
  for form in "${selected_forms[@]}"; do
    missing=$(go_tests_passed "$evidence/case-results.log" "TestComposedWorkflowsCaptureWriter/$form") || fail "capture form did not run: $missing"
    jq -e '.complete == true' "$evidence/$form-operations.json" >/dev/null || fail "incomplete capture form $form"
    sha256sum "$evidence/$form-daemon.dump" "$evidence/$form-dispatch.dump" >"$evidence/$form-dumps.sha256"
  done
else
  for item in "${selected_cases[@]}"; do
    case_dir=$evidence
    if ((${#selected_cases[@]} > 1)); then case_dir="$evidence/$item"; fi
    awk '{sub(/^ +/, ""); print}' "$case_dir/proof.log" >>"$evidence/case-results.log"
    missing=$(go_tests_passed "$evidence/case-results.log" "TestComposedWorkflowsLive/$item") || fail "case did not run: $missing"
    jq -e --arg name "$item" '.complete == true and .case == $name' "$case_dir/$item-complete.json" >/dev/null || fail "incomplete case $item"
  done
fi
pass
run_end
