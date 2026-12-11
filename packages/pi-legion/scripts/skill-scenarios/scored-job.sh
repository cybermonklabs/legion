#!/usr/bin/env bash
# scored-job.sh: one build-cluster Job of a scored scenario, run at the repository's root of a
# runner's pod by `legion-remote-test.sh --sh`. It runs the rig (rig.sh) on its scenario's label
# group and prints, in the Job's log, each run's row, a `reach` line for each entry of each run's
# reach, the last lines of each log of a run the rig failed, and a line for each case's cell
# (rig.sh cell), the last line the last case's. A fix-judge Job prints its score's rows and counts
# in place of the rows, the reach lines and the cells (fix-judge, below).
#
#   scored-job.sh <owner-walk|separate-pod|controller-p0|fix-judge> <label group> [--case <case>] [--count <n>]
#   scored-job.sh <forward-only|forward-owner> <label> --world <world> --cases <dir> [--smoke]
#   scored-job.sh forward-only head --world retro-defect --path-check [--count <n>]
#                 [--path-control intercept]
#
# Its scenarios are owner-walk, separate-pod, controller-p0 and fix-judge. Their label groups use
# the commit of the label checkout (SKILL_SCENARIOS_LABEL_CHECKOUT, default this checkout).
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
# fix-judge: the worlds of v-fix-judge, an implementer booted in a fix, which score.ts scores
# (fixJudge). --case unrelated-test or --case touched-test names the one world the Job runs, and
# --count its runs (default 5). Its groups:
#   head      the label `head`, the checkout itself
#   control   ctl-red, the tree of controls/fix-judge-red.txt (rig.sh label-tree): the head with the
#             rule that a fix writes its red down before it runs the failed job once more taken out
#             of its role texts. Its tree must differ from its commit in the lines of
#             controls/patches/fix-judge-red.patch alone (rig.sh unpatch-holds), or the Job stops
#             before any run.
#   main      ctl-main, the tree of controls/fix-judge-main.txt (rig.sh label-tree): the head with
#             main's role texts, each directory of the manifest's `tree` lines (the role prompts and
#             the skills) exactly as main's commit has it. It is held to no patch: the Job prints
#             how many paths of the tree's diff.numstat are under each of those directories, and
#             stops before any run when a path is under none of them (dirs_hold).
# The two controls are archival inputs: they apply only to the role texts they were cut from, so
# re-cut them when those paths change.
# The Job runs that world's batch at the group's label (rig.sh batch), with the world's case in
# SKILL_SCENARIOS_HEADS_CASE and each of its runs, whatever it ends as, one at a time
# (SKILL_SCENARIOS_PARALLEL=1). Then `rig.sh score fix-judge`, each run's row with its
# notes and the counts per case and label; the last lines of each log of a run that score names a
# rig error; and the line of the case and its label, the passing runs out of the runs scored:
#   scored-job fix-judge <group> <case>, label <label>: <p> of <n> scored runs passed, <e> rig errors, <f> flagged
# A Job that scored fewer runs than --count, as one whose every run was a rig error does, prints
#   UNKNOWN: fix-judge <group> <case>, label <label>: <n> scored runs of the <count> --count names
# after that line and exits 1: in the control and main groups failing runs are the result the Job
# expects, so a zero exit there would not tell a control that failed from one that measured nothing.
# A batch that exits other than 0, as it does when the rig failed one of its runs, ends the Job
# with its status after those lines. A fix-judge Job runs on the gateway alone, with the family
# SKILL_SCENARIOS_FAMILY names (claude or gpt): only the scored scenarios' runs start the model
# stand-in and route their profile to it (rig.sh's route_scored_model), so a fix-judge run on it
# would reach no model. Its agents run through rig.sh's launch, whose view runs no key command of
# its own and takes the provider route's `!cat <absolute file>` alone, so its
# SKILL_SCENARIOS_MODEL_KEY_COMMAND is `cat <absolute file>`, the file that holds the gateway's key.
# Each of the three is refused otherwise before any tree, profile or service is built. Its batch
# stores no run, so it reads no RT_STORE, and its log is the one record of its runs.
#
# A forward Job runs one world over its c staged version-1 case bundles on each of
# claude-opus-5-5 and gpt-6.2-sol, for 2c runs. A control label applies a manifest in a fresh worktree
# (rig.sh label-tree). Revert manifests take each named commit and its fixups, newest first.
# A missing or duplicate subject or a manifest line that does not apply makes the Job print
# `UNKNOWN: <why>`, start no run, and exit 3.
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
# the reach lines and the cells, or fix-judge's score and its line.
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
usage="usage: scored-job.sh <owner-walk|separate-pod|controller-p0|fix-judge> <label group> [--case <case>] [--count <n>] | scored-job.sh <forward-only|forward-owner> <label> --world <world> --cases <dir> [--smoke]"
usage+=" | scored-job.sh forward-only head --world retro-defect --path-check [--count <n>] [--path-control intercept]"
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
one_case='' count='' one_world='' path_check='' path_control='' cases_dir='' smoke=''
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

# rig_error_logs DIR: the tail of each log of the failed run in DIR, read through the map rather
# than the random directory name.
rig_error_logs() {
  local dir=$1 log
  for log in "$dir"/logs/*.log "$dir"/daemon.log "$dir"/fixture.log "$dir"/texts/label-texts.log "$dir"/omp-stderr.txt \
    "$SKILL_SCENARIOS_WORK/scored-logs/${dir##*/}.err"; do
    [ -s "$log" ] || continue
    say "rig error ${dir##*/}: the last lines of ${log#"$SKILL_SCENARIOS_WORK"/}"
    tail -n 20 "$log" | sed 's/^/  /'
  done
}

# rig_error_tails SCENARIO: a run the rig failed keeps its logs in the pod alone, and the pod keeps
# nothing: the last lines of each (rig_error_logs), so the Job's log says why. A run is read through
# the rig's map, <work>/maps/runs/<name>, which links the run's own directory: a run's directory is
# named by random hex digits, so that no path an agent sees names its scenario or its label (rig.sh,
# launch).
rig_error_tails() {
  local row
  for row in "$SKILL_SCENARIOS_WORK/maps/runs/$1"-*/row.json; do
    [ -f "$row" ] && [ "$(jq -r .outcome "$row")" = rig-error ] || continue
    rig_error_logs "$(dirname -- "$row")"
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

# forward_subjects LABEL prints each base subject exactly as it occurs in the pull request. Only
# ctl-thread reverts its commits.
forward_subjects() {
  case $1 in
  ctl-thread) printf '%s\n' 'docs(prompts): at the retro, a review thread that needs a fix is reported, not sent back' ;;
  *) return 1 ;;
  esac
}

# Restore before installing or profiling. Restored launches and scored rows count toward the Job.
restore_stored() {
  if [ -n "${RT_STORE:-}" ]; then
    bash "$rig" restore-stored "$scenario"
  fi
}

# forward_manifest LABEL CHECKOUT HEAD writes revert lines, newest first, from the head's last 400
# first-parent commits: a head that merges `main` lists main's line first in topological order.
# Count only exact base subjects. A base can have any number of exact fixup subjects.
forward_manifest() {
  local subjects history
  subjects=$(forward_subjects "$1") || return 1
  history=$(git -C "$2" log --first-parent --format='%H%x09%s' -n 400 "$3") || return 1
  awk -v subjects="$subjects" '
    BEGIN {
      n = split(subjects, wanted, "\n")
      for (i = 1; i <= n; i++) base[wanted[i]] = 0
    }
    {
      tab = index($0, "\t")
      subject = substr($0, tab + 1)
      if (subject in base) {
        base[subject]++
      } else if (!(substr(subject, 1, 7) == "fixup! " && substr(subject, 8) in base)) {
        next
      }
      commits[++found] = substr($0, 1, tab - 1)
    }
    END {
      for (i = 1; i <= n; i++) {
        subject = wanted[i]
        if (base[subject] != 1) {
          printf "the last 400 first-parent commits hold %d with subject \"%s\" (expected exactly one)\n", base[subject], subject
          exit 1
        }
      }
      for (i = 1; i <= found; i++) print "revert " commits[i]
    }
  ' <<<"$history"
}

# Builds a control label's worktree from a committed or generated manifest.
forward_label_tree() {
  local label=$1 checkout=$2 commit=$3 manifest why
  case $label in
  ctl-accept-return | ctl-retro-closed | ctl-merged-task | ctl-take-back | ctl-return-names | ctl-main-texts | ctl-forward-only | ctl-owner | ctl-stacked | ctl-lane | ctl-word-tests)
    manifest=$here/controls/forward-${label#ctl-}.txt
    ;;
  *)
    manifest=$SKILL_SCENARIOS_WORK/$label-manifest.txt
    if ! why=$(forward_manifest "$label" "$checkout" "$commit" 2>&1); then
      printf 'UNKNOWN: %s at %s: %s\n' "$label" "$commit" "$why"
      return 3
    fi
    printf '%s\n' "$why" >"$manifest" || return 1
    ;;
  esac
  if ! why=$(bash "$rig" label-tree "$label" "$commit" "$manifest" 2>&1); then
    printf 'UNKNOWN: %s at %s: %s\n' "$label" "$commit" "$why"
    return 3
  fi
  printf '%s\n' "$why"
}

forward_job() {
  local label=$group worlds=() world tree dir family bundle
  local -a batch_env=() families=()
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
    forward_label_tree "$label" "$checkout" "$commit"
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
owner-walk | separate-pod | controller-p0 | fix-judge)
  [ -z "$one_world$path_check$path_control$cases_dir$smoke" ] || refuse "--world, --cases, --smoke, --path-check and --path-control are a forward Job's options; $usage"
  # An owner-walk, separate-pod, controller-p0 or fix-judge run writes no standin-script.json, so the
  # scripted model would play nothing.
  advice="use standin"
  [ "$scenario" != fix-judge ] || advice="unset SKILL_SCENARIOS_MODEL"
  [ "${SKILL_SCENARIOS_MODEL:-}" != standin-report ] ||
    refuse "SKILL_SCENARIOS_MODEL=standin-report: standin-report is the path check's model, and $scenario has none; $advice"
  case $scenario in
  owner-walk) case_var=SKILL_SCENARIOS_OWNER_WALK_CASE ;;
  separate-pod) case_var=SKILL_SCENARIOS_SEPARATE_POD_KIND ;;
  controller-p0) case_var=SKILL_SCENARIOS_FAMILY ;;
  esac
  ;;
forward-only | forward-owner)
  [ -z "$one_case" ] || refuse "--case is owner-walk's, separate-pod's, controller-p0's and fix-judge's option; a $scenario Job takes --world"
  forward_job
  exit 0
  ;;
*) refuse "$scenario is no scenario a Job runs: use owner-walk, separate-pod, controller-p0, fix-judge, forward-only or forward-owner" ;;
esac

# ---- owner-walk, separate-pod, controller-p0 and fix-judge ----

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
fix-judge:head) labels=(head) ;;
fix-judge:control) labels=(ctl-red) ;;
fix-judge:main) labels=(ctl-main) ;;
fix-judge:*) refuse "the label group '$group' is none of head, control and main" ;;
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
  ctl-red) echo "$here/controls/fix-judge-red.txt" ;;
  ctl-main) echo "$here/controls/fix-judge-main.txt" ;;
  esac
}
patch_of() {
  case $1 in
  ctl-d) echo "$here/controls/patches/owner-walk-D.patch" ;;
  ctl-4611) echo "$here/controls/patches/separate-pod.patch" ;;
  ctl-red) echo "$here/controls/patches/fix-judge-red.patch" ;;
  esac
}

# dirs_hold LABEL checks every changed path of the tree against its manifest's tree directories.
# diff.numstat has no rename pairs (rig.sh label-tree), so each added or removed path is counted.
dirs_hold() {
  local manifest numstat dirs outside dir
  manifest=$(manifest_of "$1")
  numstat=$SKILL_SCENARIOS_WORK/label-trees/$1/diff.numstat
  dirs=$(awk '$1 == "tree" { print $3 }' "$manifest")
  [ -n "$dirs" ] || refuse "the manifest $manifest of the label $1 has no tree line to hold its tree to"
  [ -f "$numstat" ] || refuse "the label tree $1 has no diff.numstat at $numstat"
  outside=$(awk -F'\t' 'NR == FNR { dirs[$0 "/"]; next } { for (dir in dirs) if (index($3, dir) == 1) next; print $3 }' - "$numstat" <<<"$dirs")
  [ -z "$outside" ] ||
    refuse "the label tree $1 changes paths under none of its manifest's directories ($(paste -sd' ' <<<"$dirs")): $(paste -sd' ' <<<"$outside")"
  while IFS= read -r dir; do
    say "the label tree $1, changed paths under $dir: $(awk -F'\t' -v dir="$dir/" 'index($3, dir) == 1 { n++ } END { print n + 0 }' "$numstat")"
  done <<<"$dirs"
}

# The cases of the Job, each with its count.
all_cases=''
[ "$scenario" = fix-judge ] || all_cases=$(bun "$here/$scenario.ts" cases) || refuse "$scenario.ts cases failed"
selected=()
if [ "$scenario" = fix-judge ]; then
  case $one_case in
  unrelated-test | touched-test) ;;
  '') refuse "a fix-judge Job runs one world: name --case unrelated-test or --case touched-test" ;;
  *) refuse "--case '$one_case' is no world of v-fix-judge: its worlds are unrelated-test and touched-test" ;;
  esac
  # The model (the header's fix-judge): the gateway alone, with a key command launch's view takes.
  [ "${SKILL_SCENARIOS_MODEL:-}" != standin ] ||
    refuse "a fix-judge Job runs on the gateway alone: only the scored scenarios' runs start the model stand-in and route their profile to it (rig.sh's route_scored_model), so a fix-judge run on SKILL_SCENARIOS_MODEL=standin reaches no model and ends as a rig error; unset SKILL_SCENARIOS_MODEL"
  case ${SKILL_SCENARIOS_FAMILY:-} in
  claude | gpt) ;;
  *) refuse "a fix-judge Job on the gateway runs one family: set SKILL_SCENARIOS_FAMILY to claude or gpt" ;;
  esac
  [[ ${SKILL_SCENARIOS_MODEL_KEY_COMMAND:-/work/bin/model-token} =~ ^cat\ /[^[:space:]]+$ ]] ||
    refuse "a fix-judge Job's agents run through rig.sh's launch, whose view runs no key command of its own and takes the provider route's \`!cat <absolute file>\` alone, and SKILL_SCENARIOS_MODEL_KEY_COMMAND is ${SKILL_SCENARIOS_MODEL_KEY_COMMAND:-/work/bin/model-token (the default)}: set it to \`cat <absolute file>\`, the file that holds the gateway's key"
  family=$SKILL_SCENARIOS_FAMILY selected=("$one_case") count=${count:-5}
elif [ "$scenario" = controller-p0 ]; then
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
if [ "$scenario" = fix-judge ] && [ -n "${RT_STORE:-}" ]; then
  say "a fix-judge batch stores no run, so this Job reads no RT_STORE: its log is the one record of its runs"
else
  restore_stored
fi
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
if [ "$scenario" = controller-p0 ] || [ "$scenario" = fix-judge ]; then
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
    [ "$label" != ctl-main ] || dirs_hold "$label"
    install_label_tree "$label" "$tree"
  fi
  bash "$rig" profile "$label" "$tree"
done

# The fix world's ordinary batch, one agent at a time; its score is not a scored-runs cell.
if [ "$scenario" = fix-judge ]; then
  label=${labels[0]} status=0
  SKILL_SCENARIOS_HEADS_CASE=$one_case SKILL_SCENARIOS_PARALLEL=1 bash "$rig" batch "$scenario" "$count" "$label" || status=$?
  bash "$rig" score "$scenario" | tee "$SKILL_SCENARIOS_WORK/score.txt"
  while IFS=$'\t' read -r name what; do
    case $what in "rig error: "*) rig_error_logs "$SKILL_SCENARIOS_WORK/maps/runs/$name" ;; esac
  done <"$SKILL_SCENARIOS_WORK/score.txt"
  # score.ts's counts: `<scenario>:<case>`, the label, passed/scored, passed with ref/scored, rig
  # errors and flagged runs.
  counts=$(awk -F'\t' -v key="$scenario:$one_case" -v label="$label" '
    $1 == key && $2 == label { print $3, $5, $6; found = 1 }
    END { if (!found) print "0/0 0 0" }' "$SKILL_SCENARIOS_WORK/score.txt")
  read -r passed errors flagged <<<"$counts"
  printf 'scored-job %s %s %s, label %s: %s of %s scored runs passed, %s rig errors, %s flagged\n' \
    "$scenario" "$group" "$one_case" "$label" "${passed%/*}" "${passed#*/}" "$errors" "$flagged"
  # A Job that scored fewer runs than its count measured too little to be read: in the control and
  # main groups failing runs are what the Job expects, so only its exit tells a control that failed
  # from one that measured nothing.
  short=false
  if [ "${passed#*/}" -lt "$count" ]; then
    short=true
    printf 'UNKNOWN: %s %s %s, label %s: %s scored runs of the %s --count names\n' \
      "$scenario" "$group" "$one_case" "$label" "${passed#*/}" "$count"
  fi
  [ "$status" = 0 ] || {
    say "the batch exited $status: the rig failed one of its runs, whose rig error is above, or the batch itself"
    exit "$status"
  }
  [ "$short" = false ] || exit 1
  exit 0
fi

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
