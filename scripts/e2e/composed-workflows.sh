#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd -P)
arguments=("$@")
# shellcheck source=lib/docker-call.sh
. "$root/scripts/e2e/lib/docker-call.sh"
pinned=4803fa099a4d9cf439f8814daa4d8f76bdf4ff65
preplan_writer=0031d91331fc7f175b75e08c1b4aee00248d3620
holds_writer=b1ddce75e431fa459907f78c64122907951dd86b
unattested_writer=7a5969af083f634b7d189a758c6760cabd0dbead
planner_writer=a1d9a8204b6e00dbafd5e29ffbadbadb6c6b7de9
upgrade_case=
capture_early=
cases=readers
cases_given=
readers_case=
writer=
forms=
control=
production_control=
control_case=
history_input=
archives=${LEGION_E2E_COMPOSED_ARCHIVES:-}
evidence=${COMPOSED_WORKFLOWS_EVIDENCE_DIR:-}
seed=writers
seed_given=
usage() {
  echo "usage: $0 [--cases CASE[,CASE...]] [--control NAME] [--evidence-dir DIR]" >&2
  echo "       $0 --cases upgrade --seed writers --evidence-dir DIR" >&2
  echo "       $0 --capture-early [--history-repo DIR] --evidence-dir DIR" >&2
  echo "       $0 --capture-writer HASH --forms ordinary-child,held-parent --evidence-dir DIR" >&2
  exit 2
}
refuse_input() { echo "composed-workflows: $*" >&2; exit 2; }
while (($#)); do
  case "$1" in
    --cases) (($# >= 2)) || usage; cases=$2; cases_given=1; shift 2 ;;
    --capture-writer) (($# >= 2)) || usage; writer=$2; shift 2 ;;
    --capture-early) capture_early=1; shift ;;
    --forms) (($# >= 2)) || usage; forms=$2; shift 2 ;;
    --control) (($# >= 2)) || usage; control=$2; shift 2 ;;
    --seed) (($# >= 2)) || usage; seed=$2; seed_given=1; shift 2 ;;
    --history-repo) (($# >= 2)) || usage; history_input=$2; shift 2 ;;
    --evidence-dir) (($# >= 2)) || usage; evidence=$2; shift 2 ;;
    --help|-h) usage ;;
    *) usage ;;
  esac
done
case "$control" in
  accept-dependency-cycle|drop-removal-notice) control_case=needs ;;
  parent-approval|access-bypass) control_case=subset ;;
  live-manager) control_case=unplanned-takeover ;;
  management-fence) control_case=handover ;;
  omit-shutdown|accept-late-report) control_case=outside-backlog ;;
  launch-identity) control_case=launch-identity; production_control=$control ;;
  omit-current-take|ignore-cross-project-wait) control_case=subset; production_control=$control ;;
  replace-retained-attempt) control_case=handover; production_control=$control ;;
  unrelated-check-pass) control_case=outside-verified-close; production_control=$control ;;
  stop-source-only) control_case=outside-backlog-source; production_control=$control ;;
esac
if [[ -n "$control_case" ]]; then
  [[ -z "$cases_given" || "$cases" == "$control_case" ]] ||
    refuse_input "$control runs only $control_case"
  cases=$control_case
fi
if [[ -n "$capture_early" ]]; then
  [[ -z "$cases_given$writer$forms$control$seed_given" ]] || usage
elif [[ -n "$writer" ]]; then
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
  declared_cases=,
  for item in "${selected_cases[@]}"; do
    case "$item" in
      readers) readers_case=1 ;;
      child-wait-defaults|needs|unplanned-takeover|handover|subset|outside-verified-close|outside-backlog|outside-backlog-immediate|outside-backlog-source|launch-identity|review-pass-first|review-pass-merge-only|review-pass-ci-ok|review-pass-ci-ok-after-merge|nested-join|pod-plan-to-close|cancel-last-task) ;;
      upgrade) upgrade_case=1 ;;
      index|identity|views|disposition)
        refuse_input "case $item is not available in this driver" ;;
      *) refuse_input "unknown case $item" ;;
    esac
    [[ "$declared_cases" != *",$item,"* ]] || refuse_input "duplicate case $item"
    declared_cases+="$item,"
  done
  if [[ -n "$upgrade_case" ]]; then
    [[ ("$cases" == upgrade || "$cases" == readers,upgrade) && -z "$control$history_input$archives" && "$seed" == writers ]] ||
      refuse_input 'upgrade runs alone or after readers, with its two pinned writers'
  fi
fi
if [[ -n "$history_input" && -z "$capture_early" ]]; then
  refuse_input '--history-repo is only for --capture-early'
fi
[[ "$seed" == writers ]] || refuse_input "unknown seed $seed"
if [[ -n "$archives" ]]; then
  [[ -n "$capture_early" ]] || refuse_input 'LEGION_E2E_COMPOSED_ARCHIVES is only for --capture-early'
  [[ -z "$history_input" ]] || refuse_input 'a capture reads LEGION_E2E_COMPOSED_ARCHIVES without --history-repo'
  archives=$(cd "$archives" && pwd -P) || refuse_input 'LEGION_E2E_COMPOSED_ARCHIVES must name the staged archive directory'
  [[ -s "$archives/SHA256SUMS" ]] || refuse_input 'the staged archive directory requires a nonempty SHA256SUMS'
  command -v gzip >/dev/null || refuse_input 'gzip is required for staged archives'
fi
tools=(bun git jj jq tar awk python3)
prebuilt=${LEGION_E2E_COMPOSED_BUILD:-}
[[ -z "$upgrade_case" ]] || prebuilt=${LEGION_E2E_UPGRADE_CLIENT:-}
[[ -n "$prebuilt" && -z "$writer" ]] || tools+=(go)
for tool in "${tools[@]}"; do command -v "$tool" >/dev/null || refuse_input "$tool is required"; done
if [[ -n "$writer" ]]; then command -v pg_dump >/dev/null || refuse_input 'pg_dump is required for writer captures'; fi
[[ -d "$root/node_modules" ]] || refuse_input 'run bun install at the checkout root first'
[[ -n "${LEGION_TEST_PG_DSN:-}" ]] || refuse_input 'LEGION_TEST_PG_DSN must name an isolated loopback test server'
unset OMP_SESSION_SQL_DSN_FILE OMP_SESSION_SQL_DSN OMP_SESSION_STORAGE
# shellcheck source-path=SCRIPTDIR source=lib/loopback-dsn.sh
. "$root/scripts/e2e/lib/loopback-dsn.sh"
# shellcheck source-path=SCRIPTDIR source=lib/nats-server.sh
. "$root/scripts/e2e/lib/nats-server.sh"
# shellcheck source-path=SCRIPTDIR source=lib/target-go.sh
. "$root/scripts/e2e/lib/target-go.sh"
unset PGHOSTADDR PGSERVICE PGSERVICEFILE
db_host=''
require_loopback_env db_host LEGION_TEST_PG_DSN 'this run creates and drops its own databases' ||
  refuse_input "$db_host"
if [[ -n ${XML_OUTPUT_FILE:-} && -n ${LEGION_E2E_DRIVER:-} && -z ${COMPOSED_WORKFLOWS_REPORTS:-} && -z "$control$capture_early" ]]; then
  case ${GO_TEST_WRAP-} in
    0|f|F|false|False|FALSE) ;;
    *)
      report_parent=$(cd "${TMPDIR:-/tmp}" && pwd -P)
      reports=$(mktemp -d "$report_parent/composed-workflows-reports.XXXXXXXX")
      trap 'rm -rf -- "$reports" || :' EXIT
      run_status=0
      XML_OUTPUT_FILE="$reports/unnamed-run.xml" COMPOSED_WORKFLOWS_REPORTS="$reports" bash "$0" "${arguments[@]}" || run_status=$?
      report_status=0
      python3 "$root/scripts/e2e/lib/driver-junit.py" "$reports" "$XML_OUTPUT_FILE" "$run_status" || report_status=$?
      ((run_status)) || run_status=$report_status
      exit "$run_status"
      ;;
  esac
fi
composed_report() {
  [[ -n ${COMPOSED_WORKFLOWS_REPORTS:-} ]] || return 0
  printf '%s\n' "$1" >>"$COMPOSED_WORKFLOWS_REPORTS/cases.txt"
  export XML_OUTPUT_FILE=$COMPOSED_WORKFLOWS_REPORTS/$1.xml
}
scratch=$(mktemp -d "${TMPDIR:-/tmp}/composed-workflows-builds.XXXXXXXX")
target_go_dir=$scratch/target-go
trap 'rm -rf -- "$scratch"' EXIT
if [[ -z "$evidence" ]]; then
  evidence=$(mktemp -d "${TEST_UNDECLARED_OUTPUTS_DIR:-${TMPDIR:-/tmp}}/composed-workflows-evidence.XXXXXXXX")
fi
mkdir -p "$evidence"
evidence=$(cd "$evidence" && pwd -P)
[[ -z "$(find "$evidence" -mindepth 1 -maxdepth 1 ! -name output.log -print -quit)" ]] ||
  refuse_input "evidence directory already holds a run: $evidence"
export LEGION_E2E_COMPOSED_EVIDENCE="$evidence"

if [[ -n "$readers_case" && -n "$upgrade_case" ]]; then
  combined_status=0
  for combined in readers upgrade; do
    bash "$0" --cases "$combined" --seed writers --evidence-dir "$evidence/$combined" || combined_status=$?
  done
  exit "$combined_status"
fi

upgrade_runfile() {
  case $1 in
    /*) printf '%s\n' "$1" ;;
    *) printf '%s\n' "$TEST_SRCDIR/$1" ;;
  esac
}

if [[ -n "$readers_case$upgrade_case" && -n "${LEGION_E2E_COVERED_MIGRATIONS_DISPATCH:-}" ]]; then
  LEGION_E2E_COVERED_MIGRATIONS_DISPATCH=$(upgrade_runfile "$LEGION_E2E_COVERED_MIGRATIONS_DISPATCH")
  export LEGION_E2E_COVERED_MIGRATIONS_DISPATCH
elif [[ -n "$readers_case$upgrade_case" ]]; then
  # shellcheck source-path=SCRIPTDIR source=lib/merge-base.sh
  . "$root/scripts/e2e/lib/merge-base.sh"
  covered_commit=9e0815693078eba7e6fe1b0866ff832db26866f0
  fetch_base_commit "$root" "$covered_commit"
  mkdir "$scratch/covered"
  git -C "$root" archive "$covered_commit" | tar -xf - -C "$scratch/covered"
  go -C "$scratch/covered/packages/envoy" build -tags testhooks -o "$scratch/covered-dispatch" ./cmd/dispatch
  export LEGION_E2E_COVERED_MIGRATIONS_DISPATCH=$scratch/covered-dispatch
fi

upgrade_built_client() {
  local proof_evidence=$1 release=$2 built identity client_root files commit tree
  built=$(dirname "$(upgrade_runfile "$LEGION_E2E_UPGRADE_CLIENT")")
  identity=$built/identity.json
  client_root=$scratch/$release-client
  git clone -q "$built/client.bundle" "$client_root"
  commit=$(jq -er .commit "$identity")
  tree=$(jq -er .tree "$identity")
  export TWO_TREE_EXPECT_CLIENT_COMMIT=$commit TWO_TREE_EXPECT_CLIENT_TREE=$tree
  two_tree_expect "$client_root" client "$(git -C "$client_root" rev-parse HEAD)" "$commit" "$tree"
  files=$scratch/$release-client-files
  mkdir -p "$files"
  git -C "$client_root" ls-tree -r --name-only HEAD packages/daemon/internal/api >"$files/source-api-paths.txt"
  printf 'null\n' >"$files/seed-sources.json"
  client_stamp=$(jq -er .stamp "$identity")
  two_tree_identity HEAD "$commit" "$tree" "$client_stamp" "$(jq -er .mainBasis "$identity")" \
    "$(bash "$client_root/scripts/daemon-contract.sh")" "$built/legion" "$files" >&2
  export LEGION_TEST_CHAIN_PLUGINS=$LEGION_E2E_UPGRADE_PLUGINS
  two_tree_record HEAD "$commit" "$tree" "$client_stamp" "$client_root" "$built/legion" '' '' "$files" \
    "$proof_evidence/build-identities/client" "$(upgrade_runfile "$LEGION_TEST_CHAIN_PLUGINS")"
  client_json=$proof_evidence/build-identities/client/build.json
  printf 'null\n' >"$scratch/$release-old.json"
}

upgrade_built_writer() {
  local release=$1 proof_evidence=$2 path writer='' built
  for path in $LEGION_E2E_UPGRADE_WRITERS; do
    path=$(upgrade_runfile "$path")
    [[ "$(jq -er .ref "$path/writer.json")" != "$release" ]] || writer=$path
  done
  [[ -n "$writer" ]] || refuse_input "LEGION_E2E_UPGRADE_WRITERS names no build of $release"
  built=$writer/writer.json
  [[ "$(jq -er .commit "$built")" == "$TWO_TREE_EXPECT_SERVER_COMMIT" && "$(jq -er .tree "$built")" == "$TWO_TREE_EXPECT_SERVER_TREE" ]] ||
    refuse_input "the build of $release is $(jq -c '{commit,tree}' "$built"), not the pinned writer"
  two_tree_record "$release" "$TWO_TREE_EXPECT_SERVER_COMMIT" "$TWO_TREE_EXPECT_SERVER_TREE" "$(jq -er .stamp "$built")" \
    "$writer/root" "$writer/legion" "$writer/seed" "$(jq -er .seedSource "$built")" "$writer" \
    "$proof_evidence/build-identities/server" "$writer/plugins"
  two_tree_input "$proof_evidence/build-identities/server/build.json" "$client_json" "$scratch/$release-old.json" \
    "server-ref:$release:omp" omp false "$proof_evidence"
  export LEGION_E2E_TWO_TREE_INPUT=$proof_evidence/two-tree-input.json
  export LEGION_E2E_PREBUILT_ENVOY=$writer
  LEGION_E2E_TASK_UPGRADE_DISPATCH=$(upgrade_runfile "$LEGION_TEST_BUILD_DISPATCH")
  export LEGION_E2E_TASK_UPGRADE_DISPATCH LEGION_OMP_PATH=${LEGION_OMP_PATH:-${LEGION_TEST_OMP:-}}
  unset LEGION_TEST_BUILD_BAZEL LEGION_TEST_BUILD_DISPATCH
  sha256sum "$writer/dispatch" "$LEGION_E2E_TASK_UPGRADE_DISPATCH" >"$proof_evidence/dispatch-binaries.sha256"
}

if [[ -n "$upgrade_case" ]]; then
  # shellcheck source-path=SCRIPTDIR source=lib/two-tree-completion.sh
  . "$root/scripts/e2e/lib/two-tree-completion.sh"
  upgrade_status=0
  set +e
  releases=(legion-v34.1.0 legion-v35.2.2)
  for release in "${releases[@]}"; do
    (
      set -e
      proof_evidence=$evidence/$release
      case "$release" in
        legion-v34.1.0)
          export TWO_TREE_EXPECT_SERVER_COMMIT=6ca8f1c4c98f4547a9dddac43fe78d7b6ea19865
          export TWO_TREE_EXPECT_SERVER_TREE=60d69bceeb87b719c7974917acf60bf62518b3a8
          import_tests=(TestTaskWorkflowImportContinuesAReleasedWriterLive)
          import_dirs=("$proof_evidence") ;;
        legion-v35.2.2)
          export TWO_TREE_EXPECT_SERVER_COMMIT=a1e28d8b4f2ccc2dbd8b499c16e89eaff108e5e7
          export TWO_TREE_EXPECT_SERVER_TREE=e63783ddd43d83223ac2a7487d637cf1d54175dd
          import_tests=(TestTaskWorkflowImportContinuesAnOpenTurnLive TestTaskWorkflowImportContinuesAnIdleImplementerLive)
          import_dirs=("$proof_evidence" "$proof_evidence/idle_between_turns") ;;
      esac
      mkdir -p "$proof_evidence"
      export LEGION_E2E_REPO_ROOT="$root" LEGION_E2E_TASK_UPGRADE=1
      if [[ -n "${LEGION_E2E_UPGRADE_CLIENT:-}" ]]; then
        upgrade_built_client "$proof_evidence" "$release"
        upgrade_built_writer "$release" "$proof_evidence"
        stamp=$client_stamp
      else
        LEGION_E2E_TWO_TREE_INPUT=$(two_tree_prepare "$root" "$release" '' omp "$proof_evidence")
        export LEGION_E2E_TWO_TREE_INPUT
        stamp=$(jq -er '.client.stamp' "$LEGION_E2E_TWO_TREE_INPUT")
        writer_root=$(jq -er '.server.root' "$LEGION_E2E_TWO_TREE_INPUT")
        writer_bin=$scratch/$release-writer
        candidate_bin=$scratch/$release-candidate
        mkdir -p "$writer_bin" "$candidate_bin"
        go -C "$writer_root/packages/envoy" build -tags testhooks -o "$writer_bin/dispatch" ./cmd/dispatch
        go -C "$root/packages/envoy" build -tags testhooks -o "$candidate_bin/dispatch" ./cmd/dispatch
        sha256sum "$writer_bin/dispatch" "$candidate_bin/dispatch" >"$proof_evidence/dispatch-binaries.sha256"
        export LEGION_E2E_PREBUILT_ENVOY="$writer_bin" LEGION_E2E_TASK_UPGRADE_DISPATCH="$candidate_bin/dispatch"
      fi
      # shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
      . "$root/scripts/e2e/lib/live-daemon-proof.sh"
      release_status=0
      set +e
      for i in "${!import_tests[@]}"; do
        test_name=${import_tests[$i]} import_evidence=${import_dirs[$i]}
        (
          set -e
          (
            composed_report "$test_name"
            live_daemon_proof "$release task workflow upgrade" upgrade "$test_name" "$import_evidence" 30m '' "$stamp"
          )
          grep -Fq "release-owned seed ref=$release commit=$TWO_TREE_EXPECT_SERVER_COMMIT" "$import_evidence/proof.log" ||
            refuse_input "$test_name did not take its fixture from the released $release writer"
          jq -e '.complete == true' "$import_evidence/task-import-complete.json" >/dev/null
        )
        import_status=$?
        if ((release_status == 0)); then
          release_status=$import_status
        fi
      done
      exit "$release_status"
    )
    release_status=$?
    printf '%s\t%d\n' "$release" "$release_status" >>"$evidence/upgrade-exit.tsv" || release_status=1
    if (( release_status != 0 )); then
      upgrade_status=1
    fi
  done
  exit "$upgrade_status"
fi

install_holds_overlay() {
  local checkout=$1
  shift
  local -a sources=()
  target_go_pairs sources "$root" "$checkout" "$@"
  target_go_materialize "$checkout" "${sources[@]}"
}

build_holds_driver() {
  local checkout=$1 revision=$2 output=$3 tags=${4:-e2e} race=() stamp=() daemon_package
  [[ "${LEGION_E2E_RACE:-}" != 1 ]] || race=(-race)
  daemon_package=$(go -C "$checkout/packages/daemon" list -f '{{.ImportPath}}' ./internal/daemon) || return 1
  mapfile -t stamp < <(nats_server_stamp "$checkout/packages/envoy" \
    "-X $daemon_package.obsoleteHoldsLoadedRevision=$revision")
  go -C "$checkout/packages/daemon" test -c -tags "$tags" "${race[@]}" "${stamp[@]}" \
    -o "$output" ./internal/daemon
}

archive_holds_revision() {
  local revision=$1 output=$2 file expected actual embedded
  if [[ -z "$archives" ]]; then
    git --no-replace-objects -C "$history" archive "$revision" >"$output"
    return
  fi
  file="$revision.tar.gz"
  [[ -f "$archives/$file" && -s "$archives/$file" ]] || refuse_input "missing staged archive $file"
  expected=$(awk -v file="$file" '
    ($2 == file || $2 == "*" file) && length($1) == 64 && $1 !~ /[^a-f0-9]/ { digest=$1; count++ }
    END { if (count != 1) exit 1; print digest }
  ' "$archives/SHA256SUMS") || refuse_input "SHA256SUMS must bind $file exactly once"
  actual=$(cd "$archives" && sha256sum -- "$file")
  [[ "${actual%% *}" == "$expected" ]] || refuse_input "staged archive digest mismatch for $file"
  gzip -dc -- "$archives/$file" >"$output" || refuse_input "cannot decompress staged archive $file"
  embedded=$(git get-tar-commit-id <"$output") || refuse_input "$file must be a git archive with a commit ID"
  [[ "$embedded" == "$revision" ]] || refuse_input "$file embeds commit $embedded rather than $revision"
  printf '%s  %s\n' "$expected" "$file" >>"$evidence/verified-input-archives.sha256"
}

if [[ -n "$capture_early" ]]; then
  revisions=("$holds_writer" "$preplan_writer" "$unattested_writer" "$planner_writer")
  history=
  if [[ -n "$archives" ]]; then
    for revision in "${revisions[@]}"; do
      archive_holds_revision "$revision" "$scratch/input-$revision.tar"
    done
  fi
  if [[ -n "$history_input" ]]; then
    history=$(cd "$history_input" && pwd -P) || refuse_input '--history-repo must name a readable Git repository'
    [[ "$(git -C "$history" rev-parse --is-shallow-repository)" == false ]] ||
      refuse_input '--history-repo must contain full history'
    for revision in "${revisions[@]}"; do
      git --no-replace-objects -C "$history" cat-file -e "$revision^{commit}" 2>/dev/null ||
        refuse_input "--history-repo lacks the pinned commit $revision"
    done
  elif [[ -z "$archives" ]]; then
    history=$root
    for revision in "${revisions[@]}"; do
      if ! git -C "$root" cat-file -e "$revision^{commit}" 2>/dev/null || [[ "$(git -C "$root" rev-parse --is-shallow-repository)" == true ]]; then
        history=$scratch/history
        git init -q "$history"
        git -C "$history" remote add origin https://github.com/cybermonklabs/legion.git
        git -C "$history" fetch --no-tags --filter=blob:none origin "${revisions[@]}"
        break
      fi
    done
  fi
  plan_harness=packages/daemon/internal/daemon/composed_workflows_v87_plan_writer_live_test.go
  preplan_harness=packages/daemon/internal/daemon/composed_workflows_v87_preplan_writer_live_test.go
  seal_harness=packages/daemon/internal/daemon/composed_workflows_v87_seal_writer_live_test.go
  chain_harness=packages/daemon/internal/daemon/composed_workflows_v87_chain_live_test.go
  roles=(preplan unattested planner)
  overlays=("$preplan_harness" "$plan_harness" "$seal_harness" "$chain_harness")
  for overlay in "${overlays[@]}"; do
    [[ -r "$root/$overlay" && -s "$root/$overlay" ]] || refuse_input "the selected proof requires the nonempty overlay $overlay"
  done
  (cd "$root" && sha256sum -- "${overlays[@]}") >"$evidence/obsolete-holds-overlays.sha256"
  for role in "${roles[@]}"; do
    case "$role" in
      preplan) revision=$preplan_writer ;;
      unattested) revision=$unattested_writer ;;
      planner) revision=$planner_writer ;;
    esac
    archive=$scratch/$role/source
    mkdir -p "$archive" "$scratch/$role/bin"
    tarball=$scratch/$role.tar
    if [[ -n "$archives" ]]; then
      tarball=$scratch/input-$revision.tar
    else
      archive_holds_revision "$revision" "$tarball"
    fi
    sha256sum "$tarball" >"$evidence/$role-archive.sha256"
    tar -xf "$tarball" -C "$archive"
    role_overlays=()
    if [[ "$role" == preplan ]]; then
      role_overlays=("$preplan_harness")
      install_holds_overlay "$archive" "${role_overlays[@]}"
      build_holds_driver "$archive" "$revision" "$scratch/$role/daemon.test" e2e,composed_v87_preplan_writer
    else
      role_overlays=("$plan_harness")
      install_holds_overlay "$archive" "${role_overlays[@]}"
      tags=e2e,composed_v87_plan_writer
      if [[ "$role" == unattested ]]; then
        install_holds_overlay "$archive" "$seal_harness"
        role_overlays+=("$seal_harness")
        tags+=,composed_v87_seal_writer
        (cd "$archive" && bun install --frozen-lockfile --ignore-scripts)
      fi
      build_holds_driver "$archive" "$revision" "$scratch/$role/daemon.test" "$tags"
    fi
    (cd "$archive" && sha256sum -- "${role_overlays[@]}") >"$evidence/$role-materialized-overlays.sha256"
    go -C "$archive/packages/envoy" build -o "$scratch/$role/bin/dispatch" ./cmd/dispatch
    sha256sum "$scratch/$role/daemon.test" "$scratch/$role/bin/dispatch" >"$evidence/$role-executables.sha256"
  done
  candidate=$scratch/candidate
  mkdir "$candidate"
  tarball=$scratch/candidate.tar
  if [[ -n "$archives" ]]; then
    tarball=$scratch/input-$holds_writer.tar
  else
    archive_holds_revision "$holds_writer" "$tarball"
  fi
  sha256sum "$tarball" >"$evidence/candidate-archive.sha256"
  tar -xf "$tarball" -C "$candidate"
  (cd "$candidate" && bun install --frozen-lockfile --ignore-scripts) >"$evidence/candidate-bun-install.log" 2>&1 ||
    refuse_input "bun install in the candidate tree failed; see $evidence/candidate-bun-install.log"
  install_holds_overlay "$candidate" "$chain_harness"
  sha256sum "$candidate/$chain_harness" >"$evidence/candidate-materialized-overlay.sha256"
  build_holds_driver "$candidate" "$holds_writer" "$scratch/obsolete-holds.test"
  sha256sum "$scratch/obsolete-holds.test" >"$evidence/obsolete-holds-driver.sha256"
  proof_evidence=$evidence
  # shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
  . "$root/scripts/e2e/lib/live-daemon-proof.sh"
  evidence=$proof_evidence
  (
    root=$candidate
    unset LEGION_E2E_PREBUILT_ENVOY
    export LEGION_E2E_COMPOSED_CAPTURE_EARLY="$capture_early"
    export LEGION_E2E_COMPOSED_PREPLAN_ROOT="$scratch/preplan/source" LEGION_E2E_COMPOSED_PREPLAN_DRIVER="$scratch/preplan/daemon.test"
    export LEGION_E2E_REPO_ROOT="$root"
    export LEGION_E2E_COMPOSED_UNATTESTED_ROOT="$scratch/unattested/source" LEGION_E2E_COMPOSED_UNATTESTED_DRIVER="$scratch/unattested/daemon.test"
    export LEGION_E2E_COMPOSED_PLANNER_ROOT="$scratch/planner/source" LEGION_E2E_COMPOSED_PLANNER_DRIVER="$scratch/planner/daemon.test"
    require_dispatch_cli
    live_daemon_proof 'obsolete holds' obsolete-holds TestComposedWorkflowsCaptureEarlyInFlight "$evidence" 60m "$scratch/obsolete-holds.test"
  )
  jq -e '.complete == true and (.issues | length == 4) and (.claims | length >= 11)' "$evidence/v87-early-capture.json" >/dev/null ||
    fail 'no complete early writer receipt'
  exit 0
fi

if [[ -n "$control" ]]; then
  case "$control" in
    remove-issue) assertion='want since 17 and creatable_since' ;;
    drop-client-issue) assertion='client dropped qualified workflow binding' ;;
    accept-dependency-cycle) assertion='direct-cycle'; operation=direct-cycle ;;
    drop-removal-notice) assertion='wanted one removal notice' ;;
    parent-approval|access-bypass) assertion="$control"; operation=$control ;;
    live-manager) assertion='live-manager'; operation=live-manager ;;
    management-fence) assertion='management-fence'; operation=management-management-fence ;;
    omit-shutdown) assertion='omit-shutdown: the original process stayed alive without a recorded execution end' ;;
    accept-late-report) assertion='accept-late-report: the late report changed the current result' ;;
    launch-identity) assertion='launch-identity: the stored launch does not have the recorded pull request identity'; mutation_file=composed_workflows_launch_identity_live_test.go ;;
    omit-current-take) assertion='omit-current-take: subset-grant has no observation of a committed Take'; mutation_file=composed_workflows_scope_live_test.go ;;
    replace-retained-attempt) assertion='replace-retained-attempt: handover changed the original attempt'; mutation_file=composed_workflows_take_live_test.go ;;
    unrelated-check-pass) assertion='unrelated-check-pass: the enclosing issue has no verified close at the delivered revision'; mutation_file=composed_workflows_outside_close_live_test.go ;;
    stop-source-only) assertion='stop-source-only: the original outside launch cannot submit its fresh current report'; mutation_file=composed_workflows_backlog_live_test.go ;;
    ignore-cross-project-wait) assertion='ignore-cross-project-wait: the consumer started before the original result'; mutation_file=composed_workflows_take_live_test.go ;;
    *) refuse_input "unknown control $control" ;;
  esac
  control_root=$root
  if [[ -z "$production_control" ]]; then
    control_root=$scratch/control
    mkdir "$control_root"
    git -C "$root" archive HEAD | tar -x -C "$control_root"
    if [[ -n "$control_case" ]]; then
      git -C "$root" diff --binary HEAD -- | git -C "$control_root" apply --allow-empty
    fi
    (cd "$control_root" && bun install --frozen-lockfile) >"$evidence/control-bun-install.log" 2>&1 ||
      refuse_input "bun install in the control's copy failed; see $evidence/control-bun-install.log"
    patch="$root/scripts/e2e/controls/composed-workflows/$control.patch"
    cp "$patch" "$evidence/control.patch"
    git -C "$control_root" apply "$patch"
  fi
  export LEGION_E2E_COMPOSED_HARNESS_REVISION
  LEGION_E2E_COMPOSED_HARNESS_REVISION=$(git -C "$root" rev-parse HEAD)
  status=0
  if [[ -n "$production_control" ]]; then
    LEGION_E2E_COMPOSED_PRODUCTION_CONTROL="$production_control" \
      bash "$control_root/scripts/e2e/composed-workflows.sh" \
      --cases "$cases" --evidence-dir "$evidence/run" >"$evidence/control.log" 2>&1 || status=$?
  else
    env -u LEGION_E2E_PREBUILT_ENVOY -u LEGION_E2E_DRIVER -u LEGION_E2E_CHECKOUT_ROOT \
      bash "$control_root/scripts/e2e/composed-workflows.sh" \
      --cases "$cases" --evidence-dir "$evidence/run" >"$evidence/control.log" 2>&1 || status=$?
  fi
  [[ "$status" -ne 0 ]] || refuse_input "control $control passed; its behavioral assertion did not fail"
  awk -v expected="$assertion" 'index($0, expected) { found=1 } END { exit !found }' "$evidence/control.log" ||
    refuse_input "control failed before its required behavioral assertion; see $evidence/control.log"
  if [[ -n "$control_case" ]]; then
    [[ "$status" == 1 && ! -e "$evidence/run/$control_case-complete.json" ]] ||
      refuse_input "control $control must fail the named case without a completion record"
    if [[ -n "${operation:-}" ]]; then
      jq -e '.status == 200' "$evidence/run/$control_case-$operation.json" >/dev/null ||
        refuse_input "control $control did not make the guarded operation succeed"
    fi
  fi
  if [[ -n "$production_control" ]]; then
    sha256sum "$root/packages/daemon/internal/daemon/$mutation_file" >"$evidence/control-source.sha256"
  else
    sha256sum "$patch" >"$evidence/control-source.sha256"
    if [[ -n "$control_case" ]]; then
      mutated=$(git -C "$control_root" apply --numstat "$patch" | cut -f3)
      sha256sum "$control_root/$mutated" >>"$evidence/control-source.sha256"
    elif [[ "$control" == remove-issue ]]; then
      sha256sum "$control_root/packages/envoy/internal/dispatch/pmdoc/schema/blocks.json" >>"$evidence/control-source.sha256"
    else
      sha256sum "$control_root/packages/daemon/internal/dispatch/client.go" >>"$evidence/control-source.sha256"
    fi
  fi
  jq -n --arg control "$control" --arg assertion "$assertion" --argjson status "$status" \
    '{control:$control, assertion:$assertion, failing_status:$status, complete:true}' >"$evidence/control.json"
  echo "CONTROL $control: observed required behavioral failure (exit $status); evidence: $evidence"
  exit 0
fi

harness_file=packages/daemon/internal/daemon/composed_workflows_capture_test.go
if [[ -z "$readers_case$writer" ]]; then
  revision=${LEGION_E2E_COMPOSED_HARNESS_REVISION:-$(git -C "$root" rev-parse HEAD)}
  jq -n --arg revision "$revision" --arg cases "$cases" \
    '{production_source:$revision, cases:($cases | split(",")), command:("bash scripts/e2e/composed-workflows.sh --cases " + $cases + " --evidence-dir DIR")}' \
    >"$evidence/producer-manifest.json"
elif [[ -n "${LEGION_E2E_COMPOSED_BUILD:-}" && -z "$writer" ]]; then
  build=$TEST_SRCDIR/$LEGION_E2E_COMPOSED_BUILD
  mkdir -p "$scratch/previous/packages/daemon/internal/dispatch" "$scratch/previous/packages/envoy"
  tar -xf "$build/cli.tar" -C "$scratch/previous"
  ln -s "$build/previous-dispatch" "$scratch/previous-dispatch"
  ln -s "$build/previous-plan-reader.test" "$scratch/previous-plan-reader.test"
else
  # shellcheck source-path=SCRIPTDIR source=lib/composed-archive.sh
  GIT_NO_REPLACE_OBJECTS=1 . "$root/scripts/e2e/lib/composed-archive.sh"
fi
run_composed() {
  capture_test=TestComposedWorkflowsCaptureWriter
  proof_evidence=$evidence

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
      install_holds_overlay "$scratch/previous" "$harness_file"
      root=$scratch/previous
      export LEGION_E2E_REPO_ROOT="$root" LEGION_E2E_COMPOSED_WRITER="$writer" LEGION_E2E_COMPOSED_FORMS="$forms"
      composed_report "$capture_test"
      live_daemon_proof "$composed_label" composed-workflows-capture "$capture_test" "$evidence"
    else
      export LEGION_E2E_REPO_ROOT="$root" LEGION_E2E_COMPOSED_CASES="$cases"
      export LEGION_E2E_COMPOSED_PREVIOUS_ROOT="$scratch/previous" LEGION_E2E_COMPOSED_PREVIOUS_DISPATCH="$scratch/previous-dispatch"
      export LEGION_E2E_COMPOSED_PREVIOUS_PLAN_READER="$scratch/previous-plan-reader.test"
      if [[ -n "$readers_case" && -z "${LEGION_E2E_COMPOSED_BUILD:-}" ]]; then
        go -C "$root/packages/envoy" test -tags testhooks -count=1 -v -run '^TestTheTaskIssueIsReadAtNAndCreatedFromALaterVersion$' ./internal/dispatch/pmdoc 2>&1 | tee "$evidence/manifest.log"
        missing=$(go_tests_passed "$evidence/manifest.log" TestTheTaskIssueIsReadAtNAndCreatedFromALaterVersion) || fail "manifest case did not run: $missing"
      fi
      require_dispatch_cli
      composed_report TestComposedWorkflowsLive
      live_daemon_proof "$composed_label" composed-workflows TestComposedWorkflowsLive "$evidence"
    fi
  )
}
run_composed
run_status=$?
set -e
[[ "$run_status" -ne 2 ]] || exit 2
[[ "$run_status" -eq 0 ]] || fail "the run failed (status $run_status); its FAIL line is above"

begin cases
awk '{sub(/^ +/, ""); print}' "$evidence/proof.log" >"$evidence/case-results.log"
if [[ -n "$writer" ]]; then
  for form in "${selected_forms[@]}"; do
    missing=$(go_tests_passed "$evidence/case-results.log" "$capture_test/$form") || fail "capture form did not run: $missing"
    jq -e '.complete == true' "$evidence/$form-operations.json" >/dev/null || fail "incomplete capture form $form"
    sha256sum "$evidence/$form-daemon.dump" "$evidence/$form-dispatch.dump" >"$evidence/$form-dumps.sha256"
  done
else
  for item in "${selected_cases[@]}"; do
    missing=$(go_tests_passed "$evidence/case-results.log" "TestComposedWorkflowsLive/$item") || fail "case did not run: $missing"
    jq -e --arg item "$item" '.case == $item and .complete == true' "$evidence/$item-complete.json" >/dev/null ||
      fail "incomplete case $item"
    case "$item" in
      child-wait-defaults|needs|unplanned-takeover|handover|subset|outside-verified-close|outside-backlog|outside-backlog-immediate|outside-backlog-source|launch-identity|review-pass-first|review-pass-merge-only|review-pass-ci-ok|review-pass-ci-ok-after-merge|nested-join|pod-plan-to-close|cancel-last-task)
        jq -e '. as $case |
          ($case.starts | length > 0) and ($case.reports | length > 0) and
          all($case.reports[]; . as $report |
            any($case.starts[]; .pid > 0 and .start_ticks > 0 and .issue == $report.issue and
              .attempt == $report.run and .launch == $report.launch and .session == $report.session))' \
          "$evidence/$item-complete.json" >/dev/null ||
          fail "UNKNOWN: no matching process receipts and authored Dispatch reports for $item"
        ;;
    esac
    if [[ "$item" == needs ]]; then
      jq -e '.case == "needs-whole-issue" and .complete == true' "$evidence/needs-whole-issue-complete.json" >/dev/null ||
        fail 'UNKNOWN: no complete whole-issue protected-delivery proof'
    fi
  done
fi
pass
run_end
