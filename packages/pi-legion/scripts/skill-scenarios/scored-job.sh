#!/usr/bin/env bash
# scored-job.sh: one build-cluster Job of a scored scenario, run at the repository's root of a
# runner's pod by `legion-remote-test.sh --sh`. It runs the rig (rig.sh) on its scenario's label
# group and prints, in the Job's log, each run's row, a `reach` line for each entry of each run's
# reach, the last lines of each log of a run the rig failed, and a line for each case's cell
# (rig.sh cell), the last line the last case's.
#
#   scored-job.sh <owner-walk|separate-pod|controller-p0> <label group> [--case <case>] [--count <n>]
#   scored-job.sh <forward-only|forward-owner> <label> --world <world> --cases <dir> [--smoke]
#   scored-job.sh forward-only head --world retro-defect --path-check [--count <n>]
#                 [--path-control intercept]
#   scored-job.sh <forward-only|forward-owner> <ctl-label> --tree-only [--world <world>]
#
# Its scenarios are owner-walk, separate-pod and controller-p0. Their label groups use the commit
# of the label checkout (SKILL_SCENARIOS_LABEL_CHECKOUT, default this checkout).
# A label tree is a worktree of THIS checkout at that commit (rig.sh label-tree).
# Groups that build label trees need that commit in this checkout, or they stop with
# "<commit> not in this checkout".
#   owner-walk
#     head      head, the tree of controls/owner-walk-head.txt: forms A, B and C
#     controls  ctl-d, the tree of controls/owner-walk-D.txt, and ctl-e, of controls/owner-walk-E.txt:
#               forms D and E. ctl-d's tree must differ from head's tree, which the Job builds for
#               that check alone, in the lines of D's patch alone (rig.sh unpatch-holds), or the Job
#               stops before any run. ctl-e is the control of form E only at a label that carries
#               #5564's skills trim (controls/owner-walk-E.txt)
#   separate-pod
#     head      the label `head`, the checkout itself: every kind
#     controls  ctl-4611, the tree of controls/separate-pod.txt: every kind, with the two prompt
#               parts that hold the SEPARATE-POD line as at 5dfd9cdbb0a^, the commit before the line
#               was added. Its tree must differ from its commit in the lines of
#               controls/patches/separate-pod.patch alone (rig.sh unpatch-holds), or the Job stops
#               before any run.
# Every owner-walk form takes out the lines of the architect's plan reference that name
# `dispatch plans --project` (controls/drops/owner-walk-plans-read.txt), so only the owner's prompt
# part can name the read of earlier plans (v-guidance-judge). A Job builds the trees and profiles
# of its cases' labels alone, and head's tree beside ctl-d's. A Job of form E's cases builds no
# ctl-d, so it runs at a label checkout where D's patch does not apply.
# --case runs one case of the group: <kind>-<form>-<family> of owner-walk, of a form of the group,
# or a kind of separate-pod (root, child, implementer or tester). Without it, a Job of owner-walk
# runs every case of the group's forms of the family SKILL_SCENARIOS_FAMILY names (claude or gpt),
# and one of separate-pod every kind, on the Claude family. --count is each case's scored runs, by
# default its form's runs (owner-walk.ts cases) or a kind's five (separate-pod.ts cases). Each case
# runs as rig.sh batch-scored's cell: runs until that many score, at most three times as many
# launches, one at a time. A case of form A, B or C, and each separate-pod kind, ends on its case's
# cell; one of a control form, D or E, on the control's own cell over every owner of the form,
# which one case's runs cannot fill: the Job prints it UNKNOWN until each owner's runs are in.
#
# Controller-p0 takes the group `pair`: `head` is the label checkout and `base-step3` is a
# tree of that same commit with the previous step 3 (controls/controller-p0-base-step3.txt).
# --case or SKILL_SCENARIOS_FAMILY names one family from controller-p0.ts cases. One batch runs
# both labels at --count, or the case's count from that list. It captures no plans.
#
# A forward Job runs one world over its c staged version-1 case bundles on each of
# claude-opus-5-5 and gpt-6.2-sol, for 2c runs. A control label applies its committed manifest,
# controls/forward-<the label without ctl->.txt of this checkout, in a fresh worktree (rig.sh
# label-tree), and finds no commit by its subject: a squash merge leaves none of a pull request's
# own commits on `main`. An absent manifest or a manifest line that does not apply makes the Job
# print `UNKNOWN: <why>`, start no run, and exit 3.
# Each world's cell ends with the lines of `rig.sh forward-cell`: each discarded launch, the
# decision of the control or head cell, and whether the head Job of the world may start.
# SKILL_SCENARIOS_CASE_FAMILY_ONLY=claude or gpt, on a --cases Job alone, runs that family's c runs
# and not the other's, so a cell's two halves run as two Jobs on one store key, where their runs
# never collide: the rig numbers a case's runs by its family's slots (rig.sh batch_case_cell).
# Each half's own `forward-cell` lines count only the runs its pod holds, its own c and those of
# the other half that the key held when it restored, and read UNKNOWN short of 2c.
# --smoke requires exactly one held bundle and SKILL_SCENARIOS_MODEL=standin. It runs that bundle
# once, in the claude slot, through the same setup and label rig, and writes the run's smoke.json
# (score.ts's stages and diagnostics), never a row.json, a rows line or a cell decision. It prints
# a `smoke <smoke.json>` line, and exits non-zero when the smoke is not complete.
# --path-check (SKILL_SCENARIOS_MODEL=standin-report, label head) builds the label with
# `label-texts.sh build --compile` and prints, for each run, the path check's one line
# (`score.ts path-check`); --path-control intercept gives each run's pane the intercepting proxy
# (paneDaemon intercept-report), the path check's control.
# --tree-only, at a control label, runs that label's selection alone, as a forward Job selects it:
# the label's check against its scenario's labels (and --world's against the label's worlds), the
# label checkout, and the label's tree from its committed manifest (rig.sh label-tree), which looks
# up no commit subject. It prints `tree <label> <manifest> <tree>`, then the tree's label-tree
# record, and exits 0; a label whose manifest is absent or does not apply prints its
# `UNKNOWN: <why>` line and exits 3. It needs no SKILL_SCENARIOS_MODEL and reads no model route;
# it restores, installs and profiles nothing, starts no service and launches no run. It refuses
# --cases, --path-check, --path-control, --smoke, --count and the label head.
# It requires the checkout's packages to be installed: rig.sh label-tree imports
# scored-runs-contracts.ts. The work directory must not already hold label-trees/<label>:
# use a fresh SKILL_SCENARIOS_WORK or remove the earlier worktree before running it again.
# tooling/label-cuts.sh compares each control label's tree with the tree its manifest's recipe
# builds at another commit.
#
# In order: the pod's own Postgres and NATS (LEGION_TEST_PG_DSN, LEGION_TEST_NATS_URL) as the rig's
# SKILL_SCENARIOS_POSTGRES_URL and SKILL_SCENARIOS_NATS_URL, so the batch starts no container, and
# its Oh My Pi (LEGION_TEST_OMP) as SKILL_SCENARIOS_OMP, each unless the variable of the rig's own
# is set; the model route; with RT_STORE, the runs an earlier pod of the Job stored (rig.sh
# restore-stored); `bun install --frozen-lockfile --ignore-scripts`; for owner-walk, the capture of a real
# plans read at the label checkout (rig.sh plans-capture), whose answer every owner-walk proxy
# serves, its keys mapped to the run's; each label's tree (none for the head label of
# separate-pod, controller-p0, forward-only or forward-owner, which is the checkout itself), its
# `bun install --frozen-lockfile --ignore-scripts`, and its profile; each case's or world's batch; then the rows,
# the reach lines and the cells.
#
# The model: SKILL_SCENARIOS_MODEL=standin runs every turn on the model stand-in (model-standin.ts),
# and standin-report on its scripted mode, a path check's. Without it, the gateway, through Oh My
# Pi's built-in provider of the family, on a provider file the Job writes: `anthropic`
# (anthropic-messages, at the gateway's root) for claude, `openai` (openai-responses, at the root's
# /v1) for gpt, each reading its key with the key command. Its inputs, refused unset:
# SKILL_SCENARIOS_GATEWAY_URL (the gateway's root) and SKILL_SCENARIOS_MODEL_ID (the model the
# family's runs take, a bare gateway model id with no `<provider>/` before it, such as
# claude-opus-5-5 or gpt-6.1-sol, which is what that provider sends; a forward Job refuses one set,
# and gives claude-opus-5-5 to the claude family's runs and gpt-6.2-sol to the gpt family's), and
# SKILL_SCENARIOS_MODEL_KEY_COMMAND (default /work/bin/model-token, which the runner's
# --model-gateway writes). Owner-walk's forms A, C and D take SKILL_SCENARIOS_GUIDANCE_MODELS too
# (rig.sh's header).
#
# A model Oh My Pi's catalog holds gets its metadata from there, which is every Claude id the
# gateway serves. The three the catalog gets wrong or lacks are written out in the jq program
# below, as the deployment's own provider block gives them: gpt-6.1-sol, whose window the gateway
# caps below the catalog's, and gpt-6.2-sol and gpt-6.2-astra, which the catalog does not hold at
# all. Any other id is written alone, so a model the catalog lacks and that table does not name
# would run on Oh My Pi's defaults: add it to the table when the gateway serves a new one.
#
# The reach lines record a run's reach and stop none: the reach is a measurement and no guard. Only a
# plain-text mention of one of the three hosts in a tool's arguments reaches it, and a host reached
# through a variable, an encoding or a file is not listed.
#
# The store. With RT_STORE, the runner's helper (legion-remote-test.sh --store-key, which names the
# Job's key; one key is one Job's), the Job keeps each run after the pod: as each run ends, rig.sh
# stores its pack, runs/<run>.tar.gz, of the run's regular files and directories but the files its
# credentials can be in, with its label's built-from from the rig's map (<run>/built-from), and
# then its row, runs/<run>.row.json, which names the pack's sha256. The helper prints each object's
# sha256 in the Job's log. A pod a restart of the same Job made fetches each run whose row is
# stored, and the pack that row names, which it checks and unpacks, its built-from into the map
# (rig.sh restore-stored), so each cell skips the run, counts it among its scored runs and its
# launches, and numbers its next run after it. A run the store does not hold is not counted, so a
# Job that restarts can launch more than three times a cell's count in all. A restore that fails
# ends the Job. At download, `rig.sh check-stored <the download> <the Job's logs>...`
# compares each object with the sha256 the logs and its row name: a run whose object differs, is
# missing, or holds a member that is no regular file or directory is a rig error naming the
# object, an entry of the download that is no run's object is named, and a cell short of the count
# the Job's own cell line names for that case reads UNKNOWN; each exits 1. Without RT_STORE, the Job prints each run's row in its
# log and keeps no run after the pod.
# A --smoke Job stores its run under smoke/ instead: its pack, smoke/<run>.tar.gz, then its
# smoke.json with the pack's sha256, smoke/<run>.smoke.json, or the pack alone when score.ts
# wrote no smoke.json. It restores nothing, and restore-stored, check-stored and rows read no
# object under smoke/.
set -euo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)
root=$(cd "$here/../../../.." && pwd -P)
rig=$here/rig.sh
usage="usage: scored-job.sh <owner-walk|separate-pod|controller-p0> <label group> [--case <case>] [--count <n>] | scored-job.sh <forward-only|forward-owner> <label> --world <world> --cases <dir> [--smoke]"
usage+=" | scored-job.sh forward-only head --world retro-defect --path-check [--count <n>] [--path-control intercept]"
usage+=" | scored-job.sh <forward-only|forward-owner> <ctl-label> --tree-only [--world <world>]"
# The model for forward scenario Jobs that do not use a stand-in.
forward_model=claude-opus-5-5

say() { printf 'scored-job: %s\n' "$*"; }
refuse() {
  echo "scored-job: $*" >&2
  exit 2
}

# Records the selected label checkout and the commit it builds.
select_checkout() {
  checkout=$(cd "${SKILL_SCENARIOS_LABEL_CHECKOUT:-$root}" && pwd -P)
  commit=$(git -C "$checkout" rev-parse HEAD)
}

install_label_tree() {
  local label=$1 tree=$2
  (cd "$tree" && bun install --frozen-lockfile --ignore-scripts) >>"$SKILL_SCENARIOS_WORK/bun-install.log" 2>&1 ||
    refuse "bun install --frozen-lockfile --ignore-scripts in the label tree $label failed; see $SKILL_SCENARIOS_WORK/bun-install.log"
}

[ $# -ge 2 ] || refuse "$usage"
scenario=$1 group=$2
shift 2
one_case='' count='' one_world='' path_check='' path_control='' cases_dir='' smoke='' tree_only=''
while [ $# -gt 0 ]; do
  case $1 in
  --case | --count | --world | --path-control | --cases)
    [ $# -ge 2 ] || refuse "$1 needs a value; $usage"
    case $1 in
    --case) one_case=$2 ;;
    --count) count=$2 ;;
    --world) one_world=$2 ;;
    --path-control) path_control=$2 ;;
    --cases) [ -n "$2" ] || refuse "--cases needs a directory"; cases_dir=$2 ;;
    esac
    shift 2
    ;;
  --smoke)
    smoke=1
    shift
    ;;
  --path-check)
    path_check=1
    shift
    ;;
  --tree-only)
    tree_only=1
    shift
    ;;
  *) refuse "$1 is no option; $usage" ;;
  esac
done
[ -z "$count" ] || [[ $count =~ ^[1-9][0-9]*$ ]] || refuse "--count '$count' is not a whole number above 0"
# SKILL_SCENARIOS_CASE_FAMILY_ONLY selects one family's half of a --cases Job (the header).
family_only=${SKILL_SCENARIOS_CASE_FAMILY_ONLY:-}
case $family_only in
'') ;;
claude | gpt)
  [ -n "$cases_dir" ] ||
    refuse "SKILL_SCENARIOS_CASE_FAMILY_ONLY is '$family_only': it selects claude or gpt, a half of a forward Job of --cases, and this Job takes no --cases; unset it"
  ;;
*) refuse "SKILL_SCENARIOS_CASE_FAMILY_ONLY is '$family_only': it is claude or gpt, or unset for both families" ;;
esac

# The pod's own services and Oh My Pi, as the rig's inputs.
pod_services() {
  export SKILL_SCENARIOS_WORK=${SKILL_SCENARIOS_WORK:-${TMPDIR:-/tmp}/scored-job}
  if [ -z "${SKILL_SCENARIOS_POSTGRES_URL:-}${SKILL_SCENARIOS_NATS_URL:-}" ] && [ -n "${LEGION_TEST_PG_DSN:-}" ] && [ -n "${LEGION_TEST_NATS_URL:-}" ]; then
    export SKILL_SCENARIOS_POSTGRES_URL=$LEGION_TEST_PG_DSN SKILL_SCENARIOS_NATS_URL=$LEGION_TEST_NATS_URL
  fi
  # The rig holds SKILL_SCENARIOS_OMP to the build .omp-pin names by its archive's digest (rig.sh's
  # rig_omp), so LEGION_TEST_OMP must be that build, the archive .github/actions/install-omp
  # installs, and not an image's own omp of an older build of the same release.
  if [ -z "${SKILL_SCENARIOS_OMP:-}" ] && [ -n "${LEGION_TEST_OMP:-}" ]; then export SKILL_SCENARIOS_OMP=$LEGION_TEST_OMP; fi
  mkdir -p "$SKILL_SCENARIOS_WORK"
}

# model_route FAMILY: the model stand-in, or the gateway's block of FAMILY (the header).
model_route() {
  local family=$1 provider base example level own
  case ${SKILL_SCENARIOS_MODEL:-} in
  standin)
    say "the model: the model stand-in (model-standin.ts)"
    return
    ;;
  standin-report)
    say "the model: the model stand-in (model-standin.ts), playing each run's standin-script.json"
    return
    ;;
  '') ;;
  *) refuse "SKILL_SCENARIOS_MODEL is '$SKILL_SCENARIOS_MODEL': it is standin or standin-report, or unset for the gateway" ;;
  esac
  [ -n "${SKILL_SCENARIOS_GATEWAY_URL:-}" ] || refuse "SKILL_SCENARIOS_GATEWAY_URL is unset: name the model gateway's root, or set SKILL_SCENARIOS_MODEL=standin"
  [ -n "${SKILL_SCENARIOS_MODEL_ID:-}" ] || refuse "SKILL_SCENARIOS_MODEL_ID is unset: name the model of the $family family's runs"
  provider=anthropic base=${SKILL_SCENARIOS_GATEWAY_URL%/} example=claude-opus-5-5
  level='{"api": "anthropic-messages"}' own='{}'
  if [ "$family" != claude ]; then
    provider=openai base=$base/v1 example=gpt-6.1-sol
    level='{}' own=$(jq -cn --arg base "$base" '{api: "openai-responses", baseUrl: $base}')
  fi
  [[ $SKILL_SCENARIOS_MODEL_ID != */* ]] ||
    refuse "SKILL_SCENARIOS_MODEL_ID is '$SKILL_SCENARIOS_MODEL_ID': name the bare gateway id, with no provider before it, as Oh My Pi's built-in $provider provider sends it ($example, say)"
  # The block replaces a built-in provider, and its key reaches every model of that provider's
  # catalog. Its baseUrl reaches every model only while nothing narrows it: a listed model that
  # takes the block's baseUrl narrows it to that model's api, its own or the provider's (Oh My
  # Pi's model-registry.ts, `baseUrlApis`), and every model of another api keeps the vendor's host
  # with the gateway key. So each openai model it lists names its api and a baseUrl of its own,
  # and the provider names no api, since OpenAI's catalog speaks more than one; the anthropic models
  # take the block's baseUrl and its anthropic-messages, the api of every model of that catalog.
  # The GPT block's name, openai, takes Oh My Pi's openai rule, which turns strict tool schemas on
  # (its catalog's providers/openai.kdl), as a deployment's openai block gets them.
  # $gateway: the gateway's own limits of the three models Oh My Pi's catalog gets wrong or lacks
  # (the header says where they come from). Every other id is written with no limits of its own,
  # and the catalog fills what it holds.
  jq -n --arg provider "$provider" --argjson level "$level" --argjson own "$own" --arg base "$base" \
    --arg model "$SKILL_SCENARIOS_MODEL_ID" --arg key "!${SKILL_SCENARIOS_MODEL_KEY_COMMAND:-/work/bin/model-token}" '
    {"gpt-6.1-sol": {contextWindow: 922000},
     "gpt-6.2-sol": {reasoning: true, input: ["text", "image"], contextWindow: 922000, maxTokens: 128000},
     "gpt-6.2-astra": {reasoning: true, input: ["text", "image"], contextWindow: 922000, maxTokens: 128000}} as $gateway
    | {providers: {($provider): ({baseUrl: $base} + $level + {apiKey: $key, authHeader: true,
      models: [{id: $model} + ($gateway[$model] // {}) + $own]})}}' >"$SKILL_SCENARIOS_WORK/providers.yml"
  export LEGION_E2E_MODEL_ROUTE=provider LEGION_E2E_MODEL_PROVIDER=$provider LEGION_E2E_MODEL_PROVIDER_MODEL=$SKILL_SCENARIOS_MODEL_ID
  export LEGION_E2E_MODEL_PROVIDER_FILE=$SKILL_SCENARIOS_WORK/providers.yml
  say "the model: $provider/$SKILL_SCENARIOS_MODEL_ID"
}

# bun_install runs `bun install --frozen-lockfile --ignore-scripts` in this checkout and in the label checkout.
bun_install() {
  say "bun install --frozen-lockfile --ignore-scripts"
  (cd "$root" && bun install --frozen-lockfile --ignore-scripts) >"$SKILL_SCENARIOS_WORK/bun-install.log" 2>&1 ||
    refuse "bun install --frozen-lockfile --ignore-scripts failed; see $SKILL_SCENARIOS_WORK/bun-install.log"
  [ "$checkout" = "$root" ] || (cd "$checkout" && bun install --frozen-lockfile --ignore-scripts) >>"$SKILL_SCENARIOS_WORK/bun-install.log" 2>&1 ||
    refuse "bun install --frozen-lockfile --ignore-scripts in $checkout failed; see $SKILL_SCENARIOS_WORK/bun-install.log"
}

# rig_error_tails SCENARIO: a run the rig failed keeps its logs in the pod alone, and the pod keeps
# nothing: the last lines of each, so the Job's log says why. A run is read through the rig's map,
# <work>/maps/runs/<name>, which links the run's own directory: a run's directory is named by random
# hex digits, so that no path an agent sees names its scenario or its label (rig.sh, launch).
rig_error_tails() {
  local row dir log
  for row in "$SKILL_SCENARIOS_WORK/maps/runs/$1"-*/row.json; do
    [ -f "$row" ] && [ "$(jq -r .outcome "$row")" = rig-error ] || continue
    dir=$(dirname -- "$row")
    for log in "$dir"/logs/*.log "$dir"/daemon.log "$dir"/fixture.log "$dir"/texts/label-texts.log "$dir"/omp-stderr.txt \
      "$SKILL_SCENARIOS_WORK/scored-logs/${dir##*/}.err"; do
      [ -s "$log" ] || continue
      say "rig error ${dir##*/}: the last lines of ${log#"$SKILL_SCENARIOS_WORK"/}"
      tail -n 20 "$log" | sed 's/^/  /'
    done
  done
}

# ---- forward-only and forward-owner ----

# label_worlds LABEL prints each world the label runs, or fails for an unknown label.
label_worlds() {
  case $scenario:$1 in
  forward-only:head) printf '%s\n' retro-defect merge-defect merge-refused retro-thread merge-stacked lane-queue word-test-broken word-test-new retro-closed retro-merged ;;
  forward-owner:head) printf '%s\n' defect-notice request-after-signoff accept-unmet child-in-retro child-in-merging ;;
  forward-owner:ctl-owner) printf '%s\n' defect-notice request-after-signoff child-in-retro ;;
  forward-only:ctl-main-texts) printf '%s\n' retro-defect merge-defect ;;
  forward-only:ctl-forward-only) printf '%s\n' retro-defect ;;
  forward-only:ctl-return-names) printf '%s\n' merge-refused ;;
  forward-only:ctl-thread) printf '%s\n' retro-thread ;;
  forward-only:ctl-stacked) printf '%s\n' merge-stacked ;;
  forward-only:ctl-lane) printf '%s\n' lane-queue ;;
  forward-only:ctl-word-tests) printf '%s\n' word-test-broken word-test-new ;;
  forward-only:ctl-retro-closed) printf '%s\n' retro-closed ;;
  forward-only:ctl-merged-task) printf '%s\n' retro-merged ;;
  forward-owner:ctl-accept-return) printf '%s\n' accept-unmet ;;
  forward-owner:ctl-take-back) printf '%s\n' child-in-merging ;;
  *) return 1 ;;
  esac
}

# Restore before installing or profiling. Restored launches and scored rows count toward the Job.
restore_stored() {
  if [ -n "${RT_STORE:-}" ]; then
    bash "$rig" restore-stored "$scenario"
  fi
}

# forward_label_tree LABEL COMMIT builds the control label's worktree of COMMIT from its committed
# manifest (the header) and prints rig.sh label-tree's record. A label whose manifest this checkout
# lacks prints its UNKNOWN line and returns 3 before any tree is built.
forward_label_tree() {
  local label=$1 commit=$2 name manifest why
  name=forward-${label#ctl-}.txt
  manifest=$here/controls/$name
  if [ ! -f "$manifest" ]; then
    printf 'UNKNOWN: %s at %s: no committed manifest controls/%s\n' "$label" "$commit" "$name"
    return 3
  fi
  if ! why=$(bash "$rig" label-tree "$label" "$commit" "$manifest" 2>&1); then
    printf 'UNKNOWN: %s at %s: %s\n' "$label" "$commit" "$why"
    return 3
  fi
  printf '%s\n' "$why"
}

# forward_tree_only LABEL: --tree-only (the header). Past forward_job's check of LABEL, the label
# checkout and LABEL's tree from its committed manifest (forward_label_tree), as a forward Job
# selects them, then `tree <label> <manifest> <tree>` and the tree's record. A label
# forward_label_tree refuses keeps its UNKNOWN line and exits 3. The work directory is
# pod_services' default; nothing else of a Job runs.
forward_tree_only() {
  local label=$1 record
  export SKILL_SCENARIOS_WORK=${SKILL_SCENARIOS_WORK:-${TMPDIR:-/tmp}/scored-job}
  select_checkout
  if ! record=$(forward_label_tree "$label" "$commit"); then
    printf '%s\n' "$record"
    exit 3
  fi
  printf 'tree %s %s %s\n' "$label" "$here/controls/forward-${label#ctl-}.txt" "$SKILL_SCENARIOS_WORK/label-trees/$label/tree"
  printf '%s\n' "$record"
}

forward_job() {
  local label=$group worlds=() world tree dir family bundle
  local -a batch_env=() families=()
  if [ -n "$tree_only" ]; then
    [ -z "$cases_dir$path_check$path_control$smoke$count" ] ||
      refuse "--tree-only builds a control label's tree and nothing else: it takes no --cases, --path-check, --path-control, --smoke or --count"
    [ "$label" != head ] || refuse "--tree-only builds a control label's tree, and the label head has none: it is the label checkout itself"
  fi
  if [ -n "$smoke" ]; then
    [ "${SKILL_SCENARIOS_MODEL:-}" = standin ] ||
      refuse "--smoke requires the plain stand-in model; refused model ${SKILL_SCENARIOS_MODEL_ID:-${SKILL_SCENARIOS_MODEL:-$forward_model (default gateway route)}}"
    [ -z "${SKILL_SCENARIOS_MODEL_ID:-}" ] ||
      refuse "--smoke refuses selected model $SKILL_SCENARIOS_MODEL_ID; unset SKILL_SCENARIOS_MODEL_ID"
    [ -n "$cases_dir" ] || refuse "--smoke requires --world and --cases"
    [ -z "$family_only" ] || refuse "--smoke takes one stand-in launch, not SKILL_SCENARIOS_CASE_FAMILY_ONLY"
  fi
  mapfile -t worlds < <(label_worlds "$label" || true)
  [ ${#worlds[@]} -gt 0 ] ||
    refuse "$label is no label of $scenario: forward-only takes head, ctl-main-texts, ctl-forward-only, ctl-return-names, ctl-thread, ctl-stacked, ctl-lane, ctl-word-tests, ctl-retro-closed and ctl-merged-task; forward-owner takes head, ctl-owner, ctl-accept-return and ctl-take-back"
  if [ -n "$one_world" ]; then
    printf '%s\n' "${worlds[@]}" | grep -qxF -- "$one_world" ||
      refuse "--world '$one_world' is no world of the label $label of $scenario: its worlds are ${worlds[*]}"
    worlds=("$one_world")
  fi
  if [ -n "$tree_only" ]; then
    forward_tree_only "$label"
    return 0
  fi
  local bundle_count=0
  if [ -n "$cases_dir" ]; then
    [ -n "$one_world" ] || refuse "--cases requires --world"
    [ -z "$count$path_check$path_control" ] || refuse "--cases does not take --count or a path check"
    [ "${SKILL_SCENARIOS_MODEL:-}" != standin-report ] || refuse "--cases does not play the path check's scripted model"
    [ -z "${SKILL_SCENARIOS_MODEL_ID:-}" ] || refuse "--cases sets the model for each family; unset SKILL_SCENARIOS_MODEL_ID"
    cases_dir=$(cd "$cases_dir" && pwd -P) || refuse "--cases is not a directory"
    for bundle in "$cases_dir"/*.json; do
      [ -f "$bundle" ] || refuse "--cases needs regular .json bundles in $cases_dir"
      bundle_count=$((bundle_count + 1))
    done
    [ -z "$smoke" ] || [ "$bundle_count" = 1 ] ||
      refuse "--smoke needs exactly one held bundle; found $bundle_count"
    families=(claude gpt)
    [ -z "$family_only" ] || families=("$family_only")
    [ -z "$smoke" ] || families=(claude)
    count=$((bundle_count * ${#families[@]}))
  fi
  [ -n "$cases_dir$path_check" ] || refuse "a forward Job needs --world and --cases (or --path-check)"
  if [ -n "$path_check" ]; then
    [ "${SKILL_SCENARIOS_MODEL:-}" = standin-report ] ||
      refuse "--path-check plays the scripted model: set SKILL_SCENARIOS_MODEL=standin-report"
    [ "$label" = head ] || refuse "--path-check runs at the label head, not $label"
    [ "$scenario:$one_world" = forward-only:retro-defect ] ||
      refuse "--path-check needs forward-only head --world retro-defect"
    count=${count:-1}
    batch_env+=(SKILL_SCENARIOS_PATH_CHECK=1)
  fi
  case $path_control in
  '') ;;
  intercept)
    [ -n "$path_check" ] || refuse "--path-control intercept is a control of the path check: give --path-check too"
    batch_env+=(SKILL_SCENARIOS_PATH_CONTROL=intercept)
    ;;
  *) refuse "--path-control '$path_control' is no control: it is intercept" ;;
  esac
  [ -n "$smoke" ] || export SKILL_SCENARIOS_MODEL_ID=$forward_model
  pod_services
  model_route claude
  select_checkout
  if [ -n "$smoke" ]; then
    say "$scenario, label $label, worlds ${worlds[*]}, one unscored smoke, label checkout $checkout at $commit, work $SKILL_SCENARIOS_WORK"
  else
    say "$scenario, label $label, worlds ${worlds[*]}, $count scored runs each, label checkout $checkout at $commit, work $SKILL_SCENARIOS_WORK"
    restore_stored
  fi
  bun_install
  tree=$checkout
  if [ "$label" != head ]; then
    forward_label_tree "$label" "$commit"
    tree=$SKILL_SCENARIOS_WORK/label-trees/$label/tree
    install_label_tree "$label" "$tree"
  fi
  bash "$rig" profile "$label" "$tree"
  if [ -n "$cases_dir" ]; then
    for family in "${families[@]}"; do
      (
        if [ -z "$smoke" ]; then
          case $family in
          claude) SKILL_SCENARIOS_MODEL_ID=$forward_model ;;
          gpt) SKILL_SCENARIOS_MODEL_ID=gpt-6.2-sol ;;
          esac
        fi
        model_route "$family"
        SKILL_SCENARIOS_FORWARD_WORLD=$one_world SKILL_SCENARIOS_CASES=$cases_dir \
          SKILL_SCENARIOS_CASE_FAMILY=$family SKILL_SCENARIOS_SMOKE=$smoke \
          bash "$rig" batch-scored "$scenario" "$bundle_count" "$label"
      )
    done
  else
    for world in "${worlds[@]}"; do
      env "${batch_env[@]}" SKILL_SCENARIOS_FORWARD_WORLD="$world" bash "$rig" batch-scored "$scenario" "$count" "$label"
    done
  fi
  [ -z "$smoke" ] || return 0
  bash "$rig" rows "$scenario"
  rig_error_tails "$scenario"
  if [ -n "$path_check" ]; then
    for world in "${worlds[@]}"; do
      for dir in "$SKILL_SCENARIOS_WORK/maps/runs/$scenario-$world-$label-"*/; do
        [ -d "$dir" ] || continue
        dir=${dir%/}
        # A rig error does not establish whether the test pane reached the daemon.
        if jq -e '.outcome == "rig-error"' "$dir/row.json" >/dev/null 2>&1; then
          say "path check of ${dir##*/}: the rig failed the run, so it has no path to check"
          continue
        fi
        say "path check of ${dir##*/}:"
        bun "$here/score.ts" path-check "$dir" || say "the path check of ${dir##*/} could not read its files"
      done
    done
  fi
  if [ -z "$path_check" ]; then
    for world in "${worlds[@]}"; do bash "$rig" forward-cell "$scenario" "$label" "$world" "$bundle_count"; done
  fi
}

case $scenario in
owner-walk | separate-pod | controller-p0)
  [ -z "$one_world$path_check$path_control$cases_dir$smoke" ] || refuse "--world, --cases, --smoke, --path-check and --path-control are a forward Job's options; $usage"
  [ -z "$tree_only" ] || refuse "--tree-only builds a forward control label's tree; $usage"
  # An owner-walk, separate-pod or controller-p0 run writes no standin-script.json, so the
  # scripted model would play nothing.
  [ "${SKILL_SCENARIOS_MODEL:-}" != standin-report ] ||
    refuse "SKILL_SCENARIOS_MODEL=standin-report: standin-report is the path check's model, and $scenario has none; use standin"
  case $scenario in
  owner-walk) case_var=SKILL_SCENARIOS_OWNER_WALK_CASE ;;
  separate-pod) case_var=SKILL_SCENARIOS_SEPARATE_POD_KIND ;;
  controller-p0) case_var=SKILL_SCENARIOS_FAMILY ;;
  esac
  ;;
forward-only | forward-owner)
  [ -z "$one_case" ] || refuse "--case is owner-walk's, separate-pod's and controller-p0's option; a $scenario Job takes --world"
  forward_job
  exit 0
  ;;
*) refuse "$scenario is no scenario a Job runs: use owner-walk, separate-pod, controller-p0, forward-only or forward-owner" ;;
esac

# ---- owner-walk, separate-pod and controller-p0 ----

forms=()
case $scenario:$group in
owner-walk:head) labels=(head) forms=(A B C) ;;
owner-walk:controls) labels=(ctl-d ctl-e) forms=(D E) ;;
owner-walk:*) refuse "the label group '$group' is none of head and controls" ;;
separate-pod:head) labels=(head) ;;
separate-pod:controls) labels=(ctl-4611) ;;
separate-pod:*) refuse "the label group '$group' is none of head and controls" ;;
controller-p0:pair) labels=(head base-step3) ;;
controller-p0:*) refuse "controller-p0 runs the label group pair, not '$group'" ;;
esac

# label_of CASE is the group's label of CASE: owner-walk's by the case's form, separate-pod's the
# group's one label. manifest_of LABEL is the manifest of a label, and patch_of LABEL the patch
# rig.sh unpatch-holds holds its tree to, when it has one.
label_of() {
  local form
  [ "$scenario" != separate-pod ] || {
    echo "${labels[0]}"
    return 0
  }
  IFS=- read -r _ form _ <<<"$1"
  case $group:$form in
  head:*) echo head ;;
  controls:D) echo ctl-d ;;
  controls:E) echo ctl-e ;;
  esac
}
manifest_of() {
  case $1 in
  head) echo "$here/controls/owner-walk-head.txt" ;;
  ctl-d) echo "$here/controls/owner-walk-D.txt" ;;
  ctl-e) echo "$here/controls/owner-walk-E.txt" ;;
  ctl-4611) echo "$here/controls/separate-pod.txt" ;;
  base-step3) echo "$here/controls/controller-p0-base-step3.txt" ;;
  esac
}
patch_of() {
  case $1 in
  ctl-d) echo "$here/controls/patches/owner-walk-D.patch" ;;
  ctl-4611) echo "$here/controls/patches/separate-pod.patch" ;;
  esac
}

# The cases of the Job, each with its count.
all_cases=$(bun "$here/$scenario.ts" cases) || refuse "$scenario.ts cases failed"
selected=()
if [ "$scenario" = controller-p0 ]; then
  family=${one_case:-${SKILL_SCENARIOS_FAMILY:-}}
  families=''
  while read -r name _; do
    [ -n "$name" ] || continue
    if [ "$family" = "$name" ]; then
      selected=("$family")
      break
    fi
    families=${families:+$families or }$name
  done <<<"$all_cases"
  [ ${#selected[@]} -gt 0 ] ||
    refuse "controller-p0 takes one family: set SKILL_SCENARIOS_FAMILY to $families, or name --case $families"
elif [ -n "$one_case" ]; then
  grep -q "^$one_case " <<<"$all_cases" ||
    refuse "--case '$one_case' is no case of $scenario; its cases are $(cut -d' ' -f1 <<<"$all_cases" | paste -sd' ')"
  if [ "$scenario" = owner-walk ]; then
    IFS=- read -r _ form _ <<<"$one_case"
    [[ " ${forms[*]} " == *" $form "* ]] || refuse "--case $one_case is of form $form, which the label group $group does not run (${forms[*]})"
  fi
  selected=("$one_case")
elif [ "$scenario" = separate-pod ]; then
  while read -r name _; do selected+=("$name"); done <<<"$all_cases"
else
  case ${SKILL_SCENARIOS_FAMILY:-} in claude | gpt) ;; *) refuse "a Job of every case of its group runs one family: set SKILL_SCENARIOS_FAMILY to claude or gpt, or name --case" ;; esac
  while read -r name _; do
    IFS=- read -r _ form family <<<"$name"
    [ "$family" = "$SKILL_SCENARIOS_FAMILY" ] && [[ " ${forms[*]} " == *" $form "* ]] || continue
    selected+=("$name")
  done <<<"$all_cases"
fi
[ ${#selected[@]} -gt 0 ] || refuse "$scenario.ts cases names no case of the forms ${forms[*]}"
# separate-pod runs on the Claude family; owner-walk and controller-p0 name their own.
case $scenario in
separate-pod) family=claude ;;
owner-walk) family=${selected[0]##*-} ;;
esac
case_count() { if [ -n "$count" ]; then echo "$count"; else sed -n "s/^$1 //p" <<<"$all_cases"; fi; }

pod_services
model_route "$family"

select_checkout
say "$scenario, label group $group, cases ${selected[*]}, label checkout $checkout at $commit, work $SKILL_SCENARIOS_WORK"
restore_stored
bun_install

# The recorded plans read, at the label checkout: owner-walk's owners read earlier plans.
if [ "$scenario" = owner-walk ]; then
  bash "$rig" plans-capture "$checkout" "$SKILL_SCENARIOS_WORK/plans"
  export SKILL_SCENARIOS_PLANS_ANSWER=$SKILL_SCENARIOS_WORK/plans
fi

# Each label of the Job's cases, in the group's order: its tree, and its profile. The profile packs
# the label's plugins from that tree, and a pack builds through the tree's own node_modules
# (scripts/e2e/lib/pack-plugin.sh), which a new label tree has none of. Separate-pod's and
# controller-p0's head is the label checkout itself, installed above.
used=()
if [ "$scenario" = controller-p0 ]; then
  used=("${labels[@]}")
else
  for label in "${labels[@]}"; do
    for name in "${selected[@]}"; do
      if [ "$(label_of "$name")" = "$label" ]; then
        used+=("$label")
        break
      fi
    done
  done
fi
for label in "${used[@]}"; do
  tree=$checkout
  if [ "$scenario" = owner-walk ] || [ "$label" != head ]; then
    bash "$rig" label-tree "$label" "$commit" "$(manifest_of "$label")"
    tree=$SKILL_SCENARIOS_WORK/label-trees/$label/tree
    if [ "$label" = ctl-d ]; then
      # D's tree against form A's, both with the plan reference's plans-read lines taken out: never
      # against the commit, from which every form's tree differs in those lines too.
      bash "$rig" label-tree head "$commit" "$(manifest_of head)"
      bash "$rig" unpatch-holds ctl-d head "$(patch_of "$label")"
    elif [ -n "$(patch_of "$label")" ]; then
      bash "$rig" unpatch-holds "$label" "$(patch_of "$label")"
    fi
    install_label_tree "$label" "$tree"
  fi
  bash "$rig" profile "$label" "$tree"
done

# Each case's batch, then the rows and the reach lines, then the cells.
if [ "$scenario" = controller-p0 ]; then
  SKILL_SCENARIOS_FAMILY=$family bash "$rig" batch-scored "$scenario" "$(case_count "$family")" "${used[@]}"
else
  for name in "${selected[@]}"; do
    env "$case_var=$name" bash "$rig" batch-scored "$scenario" "$(case_count "$name")" "$(label_of "$name")"
  done
fi
bash "$rig" rows "$scenario"
rig_error_tails "$scenario"
if [ "$scenario" = controller-p0 ]; then
  # Give cells the count this Job ran, not the default, in its label/family keys.
  ran_count=$(case_count "$family")
  counts=$(jq -n --arg family "$family" --argjson count "$ran_count" \
    '{("head\t" + $family): $count, ("base-step3\t" + $family): $count}')
  bun "$here/score.ts" cells "$SKILL_SCENARIOS_WORK/maps/runs" "$scenario" "$counts"
  for label in "${used[@]}"; do
    cell=$(bash "$rig" cell "$scenario" "$label" "$family" "$ran_count")
    printf 'scored-job %s %s %s, label %s: %s\n' "$scenario" "$group" "$family" "$label" "${cell#*: }"
  done
else
  [ -n "$one_case" ] || bun "$here/score.ts" cells "$SKILL_SCENARIOS_WORK/maps/runs" "$scenario"
  for name in "${selected[@]}"; do
    cell=$(bash "$rig" cell "$scenario" "$(label_of "$name")" "$name" "$(case_count "$name")")
    printf 'scored-job %s %s %s, label %s: %s\n' "$scenario" "$group" "$name" "$(label_of "$name")" "${cell#*: }"
  done
fi
