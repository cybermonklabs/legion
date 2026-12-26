#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/../.." && pwd -P)
pinned=4803fa099a4d9cf439f8814daa4d8f76bdf4ff65
preplan_writer=0031d91331fc7f175b75e08c1b4aee00248d3620
holds_writer=b1ddce75e431fa459907f78c64122907951dd86b
unattested_writer=7a5969af083f634b7d189a758c6760cabd0dbead
planner_writer=a1d9a8204b6e00dbafd5e29ffbadbadb6c6b7de9
holds_writer_forms=failed,escalated,paused-failed,children-retro,children-merge,agent-wait,textless-behind,textless-level
review_hold_forms=review-handoff-undecided,review-handoff-approved,review-handoff-stale-approval
holds_pins=
holds_case=
capture_early=
cases=readers
cases_given=
writer=
forms=
control=
control_patch=
history_input=
archives=${LEGION_E2E_COMPOSED_ARCHIVES:-}
evidence=${COMPOSED_WORKFLOWS_EVIDENCE_DIR:-}
seed=writers
seed_given=
v28_release_url=https://github.com/cybermonklabs/legion/releases/download/legion-v28.13.1/legion-linux-amd64.tar.gz
v28_release_sha256=ddaa889a34225f2c9c62b54cf4f701b24a378af1ad348ed67980730fdb1af059
v28_release=
usage() {
  echo "usage: $0 [--cases readers] [--control remove-issue|drop-client-issue] [--evidence-dir DIR]" >&2
  echo "       $0 --cases obsolete-holds --holds-pins FILE [--seed writers|real-copy] [--control NAME] --evidence-dir DIR" >&2
  echo "       $0 --capture-early [--history-repo DIR] --evidence-dir DIR" >&2
  echo "       $0 --capture-writer $holds_writer --forms $holds_writer_forms --evidence-dir DIR" >&2
  exit 2
}
refuse_input() { echo "composed-workflows: $*" >&2; exit 2; }
while (($#)); do
  case "$1" in
    --cases) (($# >= 2)) || usage; cases=$2; cases_given=1; shift 2 ;;
    --capture-writer) (($# >= 2)) || usage; writer=$2; shift 2 ;;
    --capture-early) capture_early=1; cases=obsolete-holds; shift ;;
    --forms) (($# >= 2)) || usage; forms=$2; shift 2 ;;
    --holds-pins) (($# >= 2)) || usage; holds_pins=$2; shift 2 ;;
    --control) (($# >= 2)) || usage; control=$2; shift 2 ;;
    --control-patch) (($# >= 2)) || usage; control_patch=$2; shift 2 ;;
    --seed) (($# >= 2)) || usage; seed=$2; seed_given=1; shift 2 ;;
    --history-repo) (($# >= 2)) || usage; history_input=$2; shift 2 ;;
    --evidence-dir) (($# >= 2)) || usage; evidence=$2; shift 2 ;;
    --help|-h) usage ;;
    *) usage ;;
  esac
done
case "$control" in
  v87-reject-stored-plan|v87-accept-later-plan|v87-drop-owner-hint)
    [[ -f "$control_patch" && -s "$control_patch" ]] ||
      refuse_input "$control requires --control-patch FILE for the exact candidate source"
    ;;
  *) [[ -z "$control_patch" ]] || refuse_input '--control-patch is only for the three source-level v87 controls' ;;
esac
if [[ -n "$capture_early" ]]; then
  [[ -z "$cases_given$writer$forms$control$holds_pins$seed_given" ]] || usage
fi
if [[ -n "$writer" ]]; then
  [[ -z "$cases_given$control$holds_pins" && -n "$forms" ]] || usage
  [[ "$writer" == "$holds_writer" ]] || refuse_input "no capture implementation for producer $writer"
  pinned=$holds_writer
  [[ "$forms" != ,* && "$forms" != *, && "$forms" != *,,* ]] || usage
  IFS=, read -r -a selected_forms <<<"$forms"
  declared_forms=,
  for form in "${selected_forms[@]}"; do
    [[ ",$holds_writer_forms," == *",$form,"* ]] || refuse_input "producer $writer cannot capture form $form"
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
      readers) ;;
      obsolete-holds) holds_case=1 ;;
      index|identity|needs|unplanned-takeover|handover|subset|upgrade|views|child-wait-defaults|disposition)
        refuse_input "case $item is not available in this driver" ;;
      *) refuse_input "unknown case $item" ;;
    esac
    [[ "$declared_cases" != *",$item,"* ]] || refuse_input "duplicate case $item"
    declared_cases+="$item,"
  done
  if [[ -n "$holds_case" ]]; then
    [[ "$cases" == obsolete-holds ]] && [[ -n "$capture_early" || -f "$holds_pins" ]] ||
      refuse_input 'obsolete-holds runs alone and requires --holds-pins FILE'
    if [[ -z "$capture_early" ]]; then
      command -v psql >/dev/null || refuse_input 'psql is required for the obsolete-holds way back'
      command -v tmux >/dev/null || refuse_input 'tmux is required for the boot of the released legion-v28.13.1'
      [[ "${LEGION_OMP_PATH:-}" == /* && -x "${LEGION_OMP_PATH:-}" ]] ||
        refuse_input 'LEGION_OMP_PATH must name the Oh My Pi that the released legion-v28.13.1 checks at its boot'
    fi
  elif [[ -n "$holds_pins" ]]; then
    refuse_input '--holds-pins is only for obsolete-holds'
  fi
fi
if [[ -n "$history_input" && -z "$holds_case" ]]; then
  refuse_input '--history-repo is only for obsolete-holds or --capture-early'
fi
case "$seed" in
  writers) ;;
  real-copy)
    [[ -n "$holds_case" && -z "$capture_early" ]] || refuse_input '--seed real-copy is only for the obsolete-holds candidate case'
    [[ "${GITHUB_ACTIONS:-}" != true ]] || refuse_input '--seed real-copy runs only in a private Job, never a hosted run'
    copy=${LEGION_E2E_COMPOSED_V87_COPY:-}
    copy=${copy#file://}
    [[ "$copy" == /* && -f "$copy" && -r "$copy" && -s "$copy" ]] ||
      refuse_input 'LEGION_E2E_COMPOSED_V87_COPY must name the private copy by an absolute path or a file URI'
    command -v pg_restore >/dev/null || refuse_input 'pg_restore is required for --seed real-copy'
    ;;
  *) refuse_input "unknown seed $seed (writers or real-copy)" ;;
esac
if [[ -n "$archives" ]]; then
  if [[ -n "$capture_early$writer" ]]; then
    [[ -z "$history_input" ]] || refuse_input 'a capture reads LEGION_E2E_COMPOSED_ARCHIVES without --history-repo'
  else
    [[ -n "$holds_case" && -n "$history_input" ]] ||
      refuse_input 'LEGION_E2E_COMPOSED_ARCHIVES is for --capture-early, the obsolete-holds writer, or obsolete-holds with --history-repo'
  fi
  archives=$(cd "$archives" && pwd -P) || refuse_input 'LEGION_E2E_COMPOSED_ARCHIVES must name the staged archive directory'
  [[ -s "$archives/SHA256SUMS" ]] || refuse_input 'the staged archive directory requires a nonempty SHA256SUMS'
  command -v gzip >/dev/null || refuse_input 'gzip is required for staged archives'
fi
tools=(bun git jj jq tar awk python3)
[[ -n "${LEGION_E2E_COMPOSED_BUILD:-}" && -z "$writer" ]] || tools+=(go)
for tool in "${tools[@]}"; do command -v "$tool" >/dev/null || refuse_input "$tool is required"; done
if [[ -n "$writer" ]]; then command -v pg_dump >/dev/null || refuse_input 'pg_dump is required for writer captures'; fi
[[ -d "$root/node_modules" ]] || refuse_input 'run bun install at the checkout root first'
[[ -n "${LEGION_TEST_PG_DSN:-}" ]] || refuse_input 'LEGION_TEST_PG_DSN must name an isolated loopback test server'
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

build_holds_driver() {
  local checkout=$1 revision=$2 output=$3 tags=${4:-e2e} race=()
  [[ "${LEGION_E2E_RACE:-}" != 1 ]] || race=(-race)
  go -C "$checkout/packages/daemon" test -c -tags "$tags" "${race[@]}" \
    -ldflags "-X github.com/sjawhar/legion/daemon/internal/daemon.obsoleteHoldsLoadedRevision=$revision" \
    -o "$output" ./internal/daemon
}

overlay_shared_harness() {
  local checkout=$1 file=$2 record=$3 label=$4 sha
  cp "$root/$file" "$checkout/$file"
  if [[ ! -d "$checkout/packages/envoy/githubtest" ]]; then
    sed -i -E -e '/^[[:space:]]*publicgithubtest "github\.com\/sjawhar\/envoy\/githubtest"$/d' \
      -e 's/\bpublicgithubtest\./githubtest./g' "$checkout/$file"
    if grep -q 'publicgithubtest' "$checkout/$file" ||
      ! grep -q '^[[:space:]]*"github\.com/sjawhar/legion/daemon/internal/githubtest"$' "$checkout/$file"; then
      echo "composed-workflows: $file for $label still names publicgithubtest or lacks the daemon's internal/githubtest import, so its fake GitHub cannot come from that tree" >&2
      exit 1
    fi
    echo "composed-workflows: adapted $file for $label to the daemon's internal/githubtest: that tree has no packages/envoy/githubtest" >&2
  fi
  sha=$(sha256sum "$checkout/$file" | awk '{print $1}')
  printf '%s  %s:%s\n' "$sha" "$label" "$file" >>"$record"
}

overlay_holds_harness() {
  local checkout=$1 file=$2 record=$3 label=$4
  local claims="$checkout/packages/daemon/internal/store/claims.go"
  local declaration matches sha
  cp "$root/$file" "$checkout/$file"
  declaration=$(awk '
    /^func \(s \*Store\) PutClaim\(/ { print; count++ }
    END { if (count != 1) exit 1 }
  ' "$claims") || {
    echo "composed-workflows: $claims for $label must contain exactly one Store.PutClaim declaration" >&2
    exit 1
  }
  case "$declaration" in
    'func (s *Store) PutClaim(ctx context.Context, c supervise.Claim) error {')
      matches=$(awk -v call='if _, err := p.st.PutClaim(ctx, c); err != nil {' '
        {
          rest = $0
          while ((at = index(rest, call)) != 0) {
            count++
            rest = substr(rest, at + length(call))
          }
        }
        END { print count + 0 }
      ' "$checkout/$file")
      if [[ "$matches" != 1 ]]; then
        echo "composed-workflows: $file for $label requires exactly one ignored-bool PutClaim call for its error-only Store.PutClaim; found $matches" >&2
        exit 1
      fi
      sed -i 's/if _, err := p\.st\.PutClaim(ctx, c); err != nil {/if err := p.st.PutClaim(ctx, c); err != nil {/' "$checkout/$file"
      ;;
    'func (s *Store) PutClaim(ctx context.Context, c supervise.Claim) (bool, error) {') ;;
    *)
      echo "composed-workflows: $claims for $label has an unsupported Store.PutClaim declaration: $declaration" >&2
      exit 1
      ;;
  esac
  sha=$(sha256sum "$checkout/$file" | awk '{print $1}')
  printf '%s  %s:%s\n' "$sha" "$label" "$file" >>"$record"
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

revision_migrations() {
  local dir=packages/daemon/internal/store/migrations
  if [[ -n "$archives" ]]; then
    tar -tf "$scratch/input-$1.tar" | awk -v dir="$dir/" 'index($0, dir) == 1 && length($0) > length(dir)'
  else
    git -C "$history" ls-tree -r --name-only "$1" -- "$dir"
  fi
}

if [[ -n "$holds_case" ]]; then
  case "$control" in
    '') assertion= ;;
    omit-holds-sql) assertion='obsolete-holds SQL left' ;;
    omit-holds-start) assertion='ordinary starts before the daemon boots, want one' ;;
    drop-holds-wait) assertion='legitimate wait started or changed while its agent remained occupied' ;;
    duplicate-holds-start) assertion='has 2 ordinary starts before the daemon boots, want one' ;;
    fresh-holds-entry) assertion='durable start does not name the original claim, task, place, role and entry' ;;
    missing-holds-fixture) assertion='obsolete-holds read required input' ;;
    lose-holds-claim) assertion="obsolete-holds lost the writer's claim" ;;
    end-holds-pause) assertion='paused compatible claim launched or lost its pause before resume' ;;
    repeat-holds-launch) assertion='obsolete-holds duplicate launch:' ;;
    v87-overlap) assertion='v87 overlap refused: earlier daemon still served' ;;
    v87-ended-pause) assertion='v87 stored pause ended before candidate boot' ;;
    v87-lost-review-claim) assertion='v87 lost or changed the earlier claim' ;;
    v87-lose-issue-record) assertion='v87 migration deleted the issues record' ;;
    v87-missing-review-entry) assertion="v87 missing review entry refused the earlier session's actual report" ;;
    v87-repeat-launch) assertion='v87 repeated launch of the same entered claim' ;;
    v87-omit-default-migration) assertion='v87 default-plan migration did not give legacy-' ;;
    v87-widen-no-way-back) assertion='v87 way back left 1 unexpected and 0 missing schema definitions' ;;
    v87-reject-stored-plan) assertion='v87 stored unattested plan stopped at boot before continuing its stored entry' ;;
    v87-accept-later-plan) assertion='v87 did not refuse the text-only later plan version of its unattested task' ;;
    v87-drop-owner-hint) assertion='obsolete-holds architect launch lacked the planner-block parent instruction' ;;
    *) refuse_input "unknown obsolete-holds control $control" ;;
  esac
  holds_head=$holds_writer
  predecessor=
  holds_provisional=false
  holds_revisions=("$holds_writer" "$preplan_writer" "$unattested_writer" "$planner_writer")
  if [[ -z "$capture_early" ]]; then
  holds_head=$(git -C "$root" rev-parse --verify HEAD)
  jq -e 'type == "object" and keys == ["migration","predecessor"]
    and (.predecessor | type == "string" and test("^[a-f0-9]{40}$"))
    and (.migration | type == "number" and (tostring | test("^[0-9]{14}$")))' "$holds_pins" >/dev/null ||
    refuse_input 'obsolete-holds pins require the full commit ID of the predecessor and a 14-digit migration version'
    git -C "$root" diff --quiet HEAD || refuse_input 'obsolete-holds requires a committed candidate tree'
    predecessor=$(jq -r .predecessor "$holds_pins")
    holds_revisions=("$predecessor")
    provisional_reasons=
    if [[ -z "${LEGION_E2E_COMPOSED_REAL_AGENT_GATEWAY_URL:-}${LEGION_E2E_COMPOSED_REAL_AGENT_KEY_FILE:-}${LEGION_E2E_COMPOSED_REAL_AGENT_DISPATCH_URL:-}" ]]; then
      holds_provisional=true
      provisional_reasons+="${provisional_reasons:+; }the real-agent step did not run"
    fi
    holds_revisions+=("$holds_head" "$holds_writer" "$preplan_writer" "$unattested_writer" "$planner_writer")
  fi
  built_revisions=("$holds_writer" "$preplan_writer" "$unattested_writer" "$planner_writer")
  if [[ -z "$capture_early" ]]; then built_revisions+=("$predecessor" "$holds_head"); fi
  history=
  if [[ -n "$archives" ]]; then
    for revision in "${built_revisions[@]}"; do
      archive_holds_revision "$revision" "$scratch/input-$revision.tar"
    done
  fi
  if [[ -n "$history_input" ]]; then
    history=$(cd "$history_input" && pwd -P) || refuse_input '--history-repo must name a readable Git repository'
    [[ "$(git -C "$history" rev-parse --is-shallow-repository)" == false ]] ||
      refuse_input '--history-repo must contain full history'
    for revision in "${holds_revisions[@]}"; do
      git --no-replace-objects -C "$history" cat-file -e "$revision^{commit}" 2>/dev/null ||
        refuse_input "--history-repo lacks the pinned commit $revision"
    done
  elif [[ -z "$archives" ]]; then
    history=$root
    for revision in "${holds_revisions[@]}"; do
      if ! git -C "$root" cat-file -e "$revision^{commit}" 2>/dev/null || [[ "$(git -C "$root" rev-parse --is-shallow-repository)" == true ]]; then
        history=$scratch/history
        git init -q "$history"
        git -C "$history" remote add origin https://github.com/cybermonklabs/legion.git
        git -C "$history" fetch --no-tags --filter=blob:none origin "${holds_revisions[@]}"
        break
      fi
    done
  fi
  if [[ -z "$capture_early" ]]; then
  [[ "$predecessor" != "$holds_head" ]] &&
    git -C "$history" merge-base --is-ancestor "$predecessor" "$holds_head" ||
    refuse_input 'rollback predecessor must be an earlier commit of the candidate'
  migration=$(jq -r .migration "$holds_pins")
  mapfile -t migration_paths < <(revision_migrations "$holds_head" |
    awk -v migration="$migration" '$0 ~ ("/" migration "_[^/]+[.]up[.]sql$")')
  [[ ${#migration_paths[@]} == 1 ]] || refuse_input "candidate does not carry exactly one migration with version $migration"
  if revision_migrations "$predecessor" | awk -v path="${migration_paths[0]}" '$0 == path { found=1 } END { exit !found }'; then
    refuse_input 'the rollback predecessor already carries the obsolete-holds migration'
  fi

  cp -- "$holds_pins" "$evidence/obsolete-holds-pins.json"
  jq -n --arg head "$holds_head" --arg writer "$holds_writer" --arg control "$control" \
    --arg attest "$unattested_writer" --arg planner "$planner_writer" --argjson provisional "$holds_provisional" \
    --slurpfile pins "$evidence/obsolete-holds-pins.json" \
    '{candidate:$head, writer:$writer, unattested_writer:$attest, planner_writer:$planner,
      pins:$pins[0], control:$control, provisional:$provisional}' >"$evidence/obsolete-holds-builds.json"
  v28_release=$scratch/legion-v28.13.1-legion-linux-amd64.tar.gz
  if [[ -n "$archives" && -f "$archives/legion-v28.13.1-legion-linux-amd64.tar.gz" ]]; then
    cp -- "$archives/legion-v28.13.1-legion-linux-amd64.tar.gz" "$v28_release"
  else
    command -v curl >/dev/null || refuse_input 'curl is required to fetch the released legion-v28.13.1'
    curl -fsSL --retry 3 -o "$v28_release" "$v28_release_url" ||
      refuse_input "cannot fetch legion-v28.13.1's legion-linux-amd64.tar.gz; stage it in LEGION_E2E_COMPOSED_ARCHIVES"
  fi
  [[ "$(sha256sum <"$v28_release" | awk '{print $1}')" == "$v28_release_sha256" ]] ||
    refuse_input "the legion-linux-amd64.tar.gz staged for legion-v28.13.1 is not the one that release published"
  printf '%s  %s\n' "$v28_release_sha256" legion-v28.13.1-legion-linux-amd64.tar.gz >"$evidence/v28-release-archive.sha256"
  if [[ "$seed" == real-copy ]]; then
    printf '%s\n' 'Private: this evidence holds records of a real project. Never upload it, attach it, commit it or quote it.' \
      >"$evidence/PRIVATE-DO-NOT-UPLOAD"
  fi
  fi
  holds_harness=packages/daemon/internal/daemon/composed_workflows_obsolete_holds_writer_live_test.go
  review_harness=packages/daemon/internal/daemon/composed_review_hold_b1_writer_live_test.go
  shared_harness=packages/daemon/internal/daemon/composed_workflows_capture_test.go
  plan_harness=packages/daemon/internal/daemon/composed_workflows_v87_plan_writer_live_test.go
  preplan_harness=packages/daemon/internal/daemon/composed_workflows_v87_preplan_writer_live_test.go
  seal_harness=packages/daemon/internal/daemon/composed_workflows_v87_seal_writer_live_test.go
  chain_harness=packages/daemon/internal/daemon/composed_workflows_v87_chain_live_test.go
  roles=(preplan unattested planner)
  overlays=("$preplan_harness" "$plan_harness" "$seal_harness" "$chain_harness")
  if [[ -z "$capture_early" ]]; then
    roles+=(historical predecessor)
    overlays+=("$holds_harness" "$shared_harness" "$review_harness")
  fi
  for overlay in "${overlays[@]}"; do
    [[ -r "$root/$overlay" && -s "$root/$overlay" ]] || refuse_input "the selected proof requires the nonempty overlay $overlay"
  done
  (cd "$root" && sha256sum -- "${overlays[@]}") >"$evidence/obsolete-holds-overlays.sha256"
  for role in "${roles[@]}"; do
    case "$role" in
      preplan) revision=$preplan_writer ;;
      historical) revision=$holds_writer ;;
      predecessor) revision=$predecessor ;;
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
    if [[ "$role" == preplan ]]; then
      cp "$root/$preplan_harness" "$archive/$preplan_harness"
      build_holds_driver "$archive" "$revision" "$scratch/$role/daemon.test" e2e,composed_v87_preplan_writer
    elif [[ "$role" == historical || "$role" == predecessor ]]; then
      overlay_holds_harness "$archive" "$holds_harness" "$evidence/obsolete-holds-overlays.sha256" "$role"
      overlay_shared_harness "$archive" "$shared_harness" "$evidence/obsolete-holds-overlays.sha256" "$role"
      if [[ "$role" == historical ]]; then
        cp "$root/$review_harness" "$archive/$review_harness"
        (cd "$archive" && bun install --frozen-lockfile --ignore-scripts)
        build_holds_driver "$archive" "$revision" "$scratch/$role/daemon.test" e2e,composed_review_hold_writer
      else
        build_holds_driver "$archive" "$revision" "$scratch/$role/daemon.test"
      fi
    else
      cp "$root/$plan_harness" "$archive/$plan_harness"
      tags=e2e,composed_v87_plan_writer
      if [[ "$role" == unattested ]]; then
        cp "$root/$seal_harness" "$archive/$seal_harness"
        tags+=,composed_v87_seal_writer
        (cd "$archive" && bun install --frozen-lockfile --ignore-scripts)
      fi
      build_holds_driver "$archive" "$revision" "$scratch/$role/daemon.test" "$tags"
    fi
    go -C "$archive/packages/envoy" build -o "$scratch/$role/bin/dispatch" ./cmd/dispatch
    sha256sum "$scratch/$role/daemon.test" "$scratch/$role/bin/dispatch" >"$evidence/$role-executables.sha256"
  done
  candidate=$scratch/candidate
  mkdir "$candidate"
  proof_test=TestComposedWorkflowsLive
  candidate_revision=$holds_head
  if [[ -n "$capture_early" ]]; then
    candidate_revision=$holds_writer
    proof_test=TestComposedWorkflowsCaptureEarlyInFlight
  fi
  tarball=$scratch/candidate.tar
  if [[ -n "$archives" ]]; then
    tarball=$scratch/input-$candidate_revision.tar
  else
    archive_holds_revision "$candidate_revision" "$tarball"
  fi
  sha256sum "$tarball" >"$evidence/candidate-archive.sha256"
  tar -xf "$tarball" -C "$candidate"
  (cd "$candidate" && bun install --frozen-lockfile --ignore-scripts) >"$evidence/candidate-bun-install.log" 2>&1 ||
    refuse_input "bun install in the candidate tree failed; see $evidence/candidate-bun-install.log"
  if [[ -n "$capture_early" ]]; then cp "$root/$chain_harness" "$candidate/$chain_harness"; fi
  if [[ -z "$capture_early" ]]; then
  revision_migrations "$predecessor" |
    awk -F/ '$NF ~ /^[0-9]+_.+[.]up[.]sql$/ { split($NF, item, "_"); sub(/^0+/, "", item[1]); print item[1] }' \
    >"$evidence/predecessor-migrations.txt"
  [[ -s "$evidence/predecessor-migrations.txt" ]] || refuse_input 'the rollback predecessor has no migration inventory'
  if [[ "$control" == omit-holds-sql ]]; then
    printf 'select 1;\n' >"$candidate/${migration_paths[0]}"
    sha256sum "$candidate/${migration_paths[0]}" >"$evidence/obsolete-holds-control-sql.sha256"
  elif [[ "$control" == v87-omit-default-migration ]]; then
    step_runs="$candidate/packages/daemon/internal/store/migrations/20261207052831_step_runs.up.sql"
    [[ -s "$step_runs" ]] || refuse_input 'the candidate does not embed the default-plan migration to omit'
    sha256sum "$step_runs" >"$evidence/v87-omitted-migration.sha256"
    mv "$step_runs" "$scratch/omitted-step-runs.up.sql"
  elif [[ "$control" == v87-widen-no-way-back ]]; then
    widened="$candidate/packages/daemon/internal/store/migrations/20261202073007_answer_questions_holds_decision.up.sql"
    [[ -s "$widened" ]] || refuse_input 'the candidate does not embed the no-way-back migration to widen'
    printf '\nalter table answer_questions add column v87_widen_control text;\n' >>"$widened"
    sha256sum "$widened" >"$evidence/v87-widened-migration.sha256"
  elif [[ -n "$control_patch" ]]; then
    cp "$control_patch" "$evidence/v87-source-control.patch"
    git -C "$candidate" apply --numstat "$evidence/v87-source-control.patch" |
      awk -F '\t' '$3 !~ /^packages\/daemon\/internal\/(workflow|corerun\/workflowcore|daemon|prompts)\// ||
        $3 ~ /_test[.]go$/ { bad=1 } END { exit (NR != 1 || bad) }' ||
      refuse_input 'a v87 source control must change exactly one production file, not a proof'
    git -C "$candidate" apply "$evidence/v87-source-control.patch"
    sha256sum "$evidence/v87-source-control.patch" >"$evidence/v87-source-control.sha256"
  fi
  fi
  build_holds_driver "$candidate" "$candidate_revision" "$scratch/obsolete-holds.test"
  sha256sum "$scratch/obsolete-holds.test" >"$evidence/obsolete-holds-driver.sha256"
  read -r holds_driver_sha _ <"$evidence/obsolete-holds-driver.sha256"
  proof_evidence=$evidence
  # shellcheck source-path=SCRIPTDIR source=lib/live-daemon-proof.sh
  . "$root/scripts/e2e/lib/live-daemon-proof.sh"
  evidence=$proof_evidence
  set +e
  (
    set -e
    root=$candidate
    unset LEGION_E2E_PREBUILT_ENVOY
    export LEGION_E2E_COMPOSED_CAPTURE_EARLY="$capture_early"
    export LEGION_E2E_COMPOSED_PREPLAN_ROOT="$scratch/preplan/source" LEGION_E2E_COMPOSED_PREPLAN_DRIVER="$scratch/preplan/daemon.test"
    export LEGION_E2E_REPO_ROOT="$root" LEGION_E2E_COMPOSED_CASES=obsolete-holds
    export LEGION_E2E_COMPOSED_HOLDS_HEAD="$holds_head" LEGION_E2E_COMPOSED_HOLDS_PINS="$evidence/obsolete-holds-pins.json"
    export LEGION_E2E_COMPOSED_HOLDS_CONTROL="$control"
    export LEGION_E2E_COMPOSED_V87_SEED="$seed" LEGION_E2E_COMPOSED_V28_RELEASE_ARCHIVE="$v28_release"
    if [[ "$seed" == real-copy ]]; then export LEGION_E2E_COMPOSED_V87_PRIVATE=1; fi
    export LEGION_E2E_COMPOSED_HISTORICAL_ROOT="$scratch/historical/source" LEGION_E2E_COMPOSED_HISTORICAL_DRIVER="$scratch/historical/daemon.test"
    export LEGION_E2E_COMPOSED_PREDECESSOR_ROOT="$scratch/predecessor/source" LEGION_E2E_COMPOSED_PREDECESSOR_DRIVER="$scratch/predecessor/daemon.test"
    export LEGION_E2E_COMPOSED_UNATTESTED_ROOT="$scratch/unattested/source" LEGION_E2E_COMPOSED_UNATTESTED_DRIVER="$scratch/unattested/daemon.test"
    export LEGION_E2E_COMPOSED_PLANNER_ROOT="$scratch/planner/source" LEGION_E2E_COMPOSED_PLANNER_DRIVER="$scratch/planner/daemon.test"
    export LEGION_E2E_COMPOSED_WAY_BACK_MIGRATIONS="$evidence/predecessor-migrations.txt"
    require_dispatch_cli
    live_daemon_proof 'obsolete holds' obsolete-holds "$proof_test" "$evidence" 60m "$scratch/obsolete-holds.test"
  )
  status=$?
  set -e
  if [[ -n "$assertion" ]]; then
    [[ "$status" == 1 && ! -e "$evidence/obsolete-holds-complete.json" ]] ||
      fail "obsolete-holds control $control must fail the proof without a pass receipt"
    awk -v expected="$assertion" 'index($0, expected) { found=1 } END { exit !found }' "$evidence/proof.log" ||
      fail "obsolete-holds control $control failed before its required assertion"
    jq -n --arg control "$control" --arg assertion "$assertion" \
      '{control:$control, assertion:$assertion, complete:true}' >"$evidence/obsolete-holds-control.json"
    exit 0
  fi
  [[ "$status" == 0 ]] || exit "$status"
  if [[ -n "$capture_early" ]]; then
    jq -e '.complete == true and (.issues | length == 4) and (.claims | length >= 11)' "$evidence/v87-early-capture.json" >/dev/null ||
      fail 'no complete early writer receipt'
    exit 0
  fi
  awk '{sub(/^ +/, ""); print}' "$evidence/proof.log" >"$evidence/case-results.log"
  missing=$(go_tests_passed "$evidence/case-results.log" TestComposedWorkflowsLive/obsolete-holds) ||
    fail "case did not run: $missing"
  missing=$(go_tests_passed "$evidence/case-results.log" TestComposedWorkflowsLive/obsolete-holds/early-in-flight) ||
    fail "required early cohort did not run: $missing"
  jq -e --arg revision "$holds_head" --arg seed "$seed" '.complete == true and .loaded_revision == $revision and
    (.issues | length == 4) and .retained_claims >= 11 and .pause > 0 and .seed == $seed and
    (.real_agent == "real-agent step not run") == .provisional' "$evidence/v87-early-complete.json" >/dev/null ||
    fail 'no complete early cohort receipt for the loaded candidate'
  jq -e '.target_sha256 | test("^[a-f0-9]{64}$")' "$evidence/v87-way-back.json" >/dev/null ||
    fail 'the way back did not boot the released legion-v28.13.1'
  jq -e '.launches == []' "$evidence/v87-earlier-boot-launches.json" >/dev/null ||
    fail 'the released legion-v28.13.1 launched on the paused copy'
  IFS=, read -r -a expected_forms <<<"$holds_writer_forms,$review_hold_forms"
  for form in "${expected_forms[@]}"; do
    missing=$(go_tests_passed "$evidence/case-results.log" "TestComposedWorkflowsLive/obsolete-holds/$form") ||
      fail "required historical hold form did not run: $missing"
    jq -e --arg revision "$holds_head" '.complete == true and .loaded_revision == $revision and (.issue | length > 0)' \
      "$evidence/$form-live.json" >/dev/null || fail "no complete live receipt for $form"
  done
  IFS=, read -r -a expected_reviews <<<"$review_hold_forms"
  for form in "${expected_reviews[@]}"; do
    expected_phase=reviewing
    if [[ "$form" == review-handoff-approved ]]; then
      expected_phase=accepting
    fi
    jq -e --arg phase "$expected_phase" \
      '.complete == true and .phase == $phase and .reviewer_launches == 0 and (.saved_review.handoff | length > 0)' \
      "$evidence/$form-review-outcome.json" >/dev/null || fail "no exact reviewer outcome for $form"
  done
  jq -e --arg revision "$holds_head" --arg sha "$holds_driver_sha" --arg forms "$holds_writer_forms,$review_hold_forms" \
    --argjson provisional "$holds_provisional" \
    '.complete == true and .early_in_flight == true and .loaded_revision == $revision and .loaded_sha256 == $sha and
    .provisional == $provisional and
    (.forms == ($forms | split(","))) and ((.issues | length) == (.forms | length))' "$evidence/obsolete-holds-complete.json" >/dev/null ||
    fail 'no complete obsolete-holds receipt for the loaded candidate'
  if [[ "$holds_provisional" == true ]]; then
    echo "obsolete-holds: PROVISIONAL pass at $holds_head: $provisional_reasons, so this run is not the counted v-in-flight result"
  elif [[ "$seed" == real-copy ]]; then
    echo "obsolete-holds: PASS at $holds_head on the private real copy (evidence, private: $evidence)"
  else
    echo "obsolete-holds: PASS at $holds_head (evidence: $evidence)"
  fi
  exit 0
fi

if [[ -n "$control" ]]; then
  case "$control" in
    remove-issue) assertion='want since 17 and creatable_since' ;;
    drop-client-issue) assertion='client dropped qualified workflow binding' ;;
    *) refuse_input "unknown control $control" ;;
  esac
  mkdir "$scratch/control"
  git -C "$root" archive HEAD | tar -x -C "$scratch/control"
  (cd "$scratch/control" && bun install --frozen-lockfile) >"$evidence/control-bun-install.log" 2>&1 ||
    refuse_input "bun install in the control's copy failed; see $evidence/control-bun-install.log"
  patch="$root/scripts/e2e/controls/composed-workflows/$control.patch"
  cp "$patch" "$evidence/control.patch"
  git -C "$scratch/control" apply "$patch"
  export LEGION_E2E_COMPOSED_HARNESS_REVISION
  LEGION_E2E_COMPOSED_HARNESS_REVISION=$(git -C "$root" rev-parse HEAD)
  status=0
  bash "$scratch/control/scripts/e2e/composed-workflows.sh" --cases "$cases" --evidence-dir "$evidence/run" >"$evidence/control.log" 2>&1 || status=$?
  [[ "$status" -ne 0 ]] || refuse_input "control $control passed; its behavioral assertion did not fail"
  awk -v expected="$assertion" 'index($0, expected) { found=1 } END { exit !found }' "$evidence/control.log" ||
    refuse_input "control failed before its required behavioral assertion; see $evidence/control.log"
  sha256sum "$patch" >"$evidence/control-source.sha256"
  if [[ "$control" == remove-issue ]]; then
    sha256sum "$scratch/control/packages/envoy/internal/dispatch/pmdoc/schema/blocks.json" >>"$evidence/control-source.sha256"
  else
    sha256sum "$scratch/control/packages/daemon/internal/dispatch/client.go" >>"$evidence/control-source.sha256"
  fi
  jq -n --arg control "$control" --arg assertion "$assertion" --argjson status "$status" \
    '{control:$control, assertion:$assertion, failing_status:$status, complete:true}' >"$evidence/control.json"
  echo "CONTROL $control: observed required behavioral failure (exit $status); evidence: $evidence"
  exit 0
fi

harness_file=packages/daemon/internal/daemon/composed_workflows_capture_test.go
if [[ -n "$archives" ]]; then
  archive_holds_revision "$pinned" "$scratch/producer.tar"
  mkdir "$scratch/previous"
  sha256sum "$scratch/producer.tar" | awk '{print $1}' >"$evidence/producer-archive.sha256"
  tar -xf "$scratch/producer.tar" -C "$scratch/previous"
  (cd "$scratch/previous" && bun install --frozen-lockfile --ignore-scripts)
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
if [[ -n "$writer" ]]; then
  holds_harness=packages/daemon/internal/daemon/composed_workflows_obsolete_holds_writer_live_test.go
  sha256sum "$root/$holds_harness" >"$evidence/writer-overlay.sha256"
  overlay_holds_harness "$scratch/previous" "$holds_harness" "$evidence/writer-overlay.sha256" "$pinned"
  overlay_shared_harness "$scratch/previous" "$harness_file" "$evidence/writer-overlay.sha256" "$pinned"
  overlay_sha=$(sha256sum "$scratch/previous/$harness_file" | awk '{print $1}')
  capture_test=TestComposedWorkflowsCaptureObsoleteHolds
  build_holds_driver "$scratch/previous" "$pinned" "$scratch/old-holds.test"
  sha256sum "$scratch/old-holds.test" >"$evidence/writer-driver.sha256"
  if [[ -n "$archives" ]]; then
    harness_revision=${LEGION_E2E_COMPOSED_HARNESS_REVISION:-}
    if [[ -z "$harness_revision" ]]; then harness_revision=$(git -C "$root" rev-parse HEAD); fi
    harness_sha=$(sha256sum "$root/$harness_file" | awk '{print $1}')
    jq -n --arg producer "$pinned" --arg harness "$harness_revision" \
      --arg harness_file "$harness_file" --arg harness_sha "$harness_sha" --arg overlay_sha "$overlay_sha" \
      --arg forms "$forms" --arg writer "$writer" \
      '{production_source:$producer, previous_source:$producer,
        harness_revision:$harness, harness_file:$harness_file, harness_file_sha256:$harness_sha,
        harness_file_overlay_sha256:$overlay_sha,
        previous_readers_on_current_server:null, cases:"", forms:$forms, capture_writer:$writer,
        command:("bash scripts/e2e/composed-workflows.sh --capture-writer " + $writer + " --forms " + $forms + " --evidence-dir DIR"),
        credentials:"isolated fixture credentials only; redacted from captures"}' >"$evidence/producer-manifest.json"
  else
    jq --arg overlay_sha "$overlay_sha" '. + {harness_file_overlay_sha256:$overlay_sha}' "$evidence/producer-manifest.json" \
      >"$scratch/producer-manifest.json"
    mv -- "$scratch/producer-manifest.json" "$evidence/producer-manifest.json"
  fi
fi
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
    root=$scratch/previous
    export LEGION_E2E_REPO_ROOT="$root" LEGION_E2E_COMPOSED_FORMS="$forms"
    unset LEGION_E2E_PREBUILT_ENVOY LEGION_E2E_COMPOSED_TRANSFER_DAEMON LEGION_E2E_COMPOSED_TRANSFER_DISPATCH
    export LEGION_E2E_COMPOSED_HOLDS_WRITER="$writer"
    live_daemon_proof "$composed_label" composed-workflows-capture "$capture_test" "$evidence" 20m "$scratch/old-holds.test"
  else
    export LEGION_E2E_REPO_ROOT="$root" LEGION_E2E_COMPOSED_CASES="$cases"
    export LEGION_E2E_COMPOSED_PREVIOUS_ROOT="$scratch/previous" LEGION_E2E_COMPOSED_PREVIOUS_DISPATCH="$scratch/previous-dispatch"
    export LEGION_E2E_COMPOSED_PREVIOUS_PLAN_READER="$scratch/previous-plan-reader.test"
    if [[ -z "${LEGION_E2E_COMPOSED_BUILD:-}" ]]; then
      go -C "$root/packages/envoy" test -count=1 -v -run '^TestTheTaskIssueIsReadAtNAndCreatedFromALaterVersion$' ./internal/dispatch/pmdoc 2>&1 | tee "$evidence/manifest.log"
      missing=$(go_tests_passed "$evidence/manifest.log" TestTheTaskIssueIsReadAtNAndCreatedFromALaterVersion) || fail "manifest case did not run: $missing"
    fi
    require_dispatch_cli
    live_daemon_proof "$composed_label" composed-workflows TestComposedWorkflowsLive "$evidence"
  fi
)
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
    jq -e '.complete == true' "$evidence/$item-complete.json" >/dev/null || fail "incomplete case $item"
  done
fi
pass
run_end
