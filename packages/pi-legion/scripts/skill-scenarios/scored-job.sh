#!/usr/bin/env bash
# scored-job.sh: one build-cluster Job of a scored scenario, run at the repository's root of a
# runner's pod by `legion-remote-test.sh --sh`. It runs the rig (rig.sh) on its scenario's label
# group and prints, in the Job's log, each run's row, a `reach` line for each entry of each run's
# reach, the last lines of each log of a run the rig failed, and a line for each case's cell
# (rig.sh cell), the last line the last case's. A fix-judge Job prints its score's rows and counts
# in place of the rows, the reach lines and the cells (fix-judge, below).
#
#   scored-job.sh <scenario> <label group> [--case <case>] [--count <n>]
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
# In order: with RT_STORE, the runs an earlier pod of the Job stored (rig.sh restore-stored); `bun
# install --frozen-lockfile`; the pod's own Postgres and NATS (LEGION_TEST_PG_DSN,
# LEGION_TEST_NATS_URL) as the rig's SKILL_SCENARIOS_POSTGRES_URL and SKILL_SCENARIOS_NATS_URL, so
# the batch starts no container, and its Oh My Pi (LEGION_TEST_OMP) as SKILL_SCENARIOS_OMP, each
# unless the variable of the rig's own is set; for owner-walk, the capture of a real plans read at
# the label checkout (rig.sh plans-capture), whose answer every owner-walk proxy serves, its keys
# mapped to the run's; each label's tree (none for separate-pod's or controller-p0's head, the
# checkout itself), its `bun install --frozen-lockfile --ignore-scripts`, and its profile; each
# case's batch; then the rows, the reach lines and the cells, or fix-judge's score and its line.
#
# The model: SKILL_SCENARIOS_MODEL=standin runs every turn on the model stand-in (model-standin.ts).
# Without it, the gateway, through Oh My Pi's built-in provider of the family, on a provider file
# the Job writes: `anthropic` (anthropic-messages, at the gateway's root) for claude, `openai`
# (openai-responses, at the root's /v1) for gpt, each reading its key with the key command. Its
# inputs, refused unset: SKILL_SCENARIOS_GATEWAY_URL (the gateway's root) and SKILL_SCENARIOS_MODEL_ID
# (the model the family's runs take, a bare gateway model id with no `<provider>/` before it, such
# as claude-opus-5-5 or gpt-6.1-sol, which is what that provider sends), and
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
set -euo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)
root=$(cd "$here/../../../.." && pwd -P)
rig=$here/rig.sh
usage="usage: scored-job.sh <scenario> <label group> [--case <case>] [--count <n>]"

say() { printf 'scored-job: %s\n' "$*"; }
refuse() {
  echo "scored-job: $*" >&2
  exit 2
}

[ $# -ge 2 ] || refuse "$usage"
scenario=$1 group=$2
shift 2
one_case='' count=''
while [ $# -gt 0 ]; do
  case $1 in
  --case | --count)
    [ $# -ge 2 ] || refuse "$1 needs a value; $usage"
    if [ "$1" = --case ]; then one_case=$2; else count=$2; fi
    shift 2
    ;;
  *) refuse "$1 is no option; $usage" ;;
  esac
done
case $scenario in
owner-walk) case_var=SKILL_SCENARIOS_OWNER_WALK_CASE ;;
separate-pod) case_var=SKILL_SCENARIOS_SEPARATE_POD_KIND ;;
controller-p0) case_var=SKILL_SCENARIOS_FAMILY ;;
fix-judge) ;;
*) refuse "$scenario is no scenario a Job runs: use owner-walk, separate-pod, controller-p0 or fix-judge" ;;
esac
[ -z "$count" ] || [[ $count =~ ^[1-9][0-9]*$ ]] || refuse "--count '$count' is not a whole number above 0"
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

# The tail of each failed run's logs, read through the map rather than the random directory name.
rig_error_logs() {
  local dir=$1 log
  for log in "$dir"/logs/*.log "$dir"/daemon.log "$dir"/fixture.log "$dir"/texts/label-texts.log "$dir"/omp-stderr.txt \
    "$SKILL_SCENARIOS_WORK/scored-logs/${dir##*/}.err"; do
    [ -s "$log" ] || continue
    say "rig error ${dir##*/}: the last lines of ${log#"$SKILL_SCENARIOS_WORK"/}"
    tail -n 20 "$log" | sed 's/^/  /'
  done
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
    refuse "a fix-judge Job runs on the gateway alone: only the scored scenarios' runs (owner-walk, separate-pod and controller-p0) start the model stand-in and route their profile to it (rig.sh's route_scored_model), so a fix-judge run on SKILL_SCENARIOS_MODEL=standin reaches no model and ends as a rig error; unset SKILL_SCENARIOS_MODEL"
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

# The pod's own services and Oh My Pi, as the rig's inputs.
export SKILL_SCENARIOS_WORK=${SKILL_SCENARIOS_WORK:-${TMPDIR:-/tmp}/scored-job}
if [ -z "${SKILL_SCENARIOS_POSTGRES_URL:-}${SKILL_SCENARIOS_NATS_URL:-}" ] && [ -n "${LEGION_TEST_PG_DSN:-}" ] && [ -n "${LEGION_TEST_NATS_URL:-}" ]; then
  export SKILL_SCENARIOS_POSTGRES_URL=$LEGION_TEST_PG_DSN SKILL_SCENARIOS_NATS_URL=$LEGION_TEST_NATS_URL
fi
# The rig holds SKILL_SCENARIOS_OMP to the build .omp-pin names by its archive's digest (rig.sh's
# rig_omp), so LEGION_TEST_OMP must be that build, the archive .github/actions/install-omp
# installs, and not an image's own omp of an older build of the same release.
if [ -z "${SKILL_SCENARIOS_OMP:-}" ] && [ -n "${LEGION_TEST_OMP:-}" ]; then export SKILL_SCENARIOS_OMP=$LEGION_TEST_OMP; fi
mkdir -p "$SKILL_SCENARIOS_WORK"

# The model route.
if [ "${SKILL_SCENARIOS_MODEL:-}" = standin ]; then
  say "the model: the model stand-in (model-standin.ts)"
else
  [ -z "${SKILL_SCENARIOS_MODEL:-}" ] || refuse "SKILL_SCENARIOS_MODEL is '$SKILL_SCENARIOS_MODEL': it is standin, or unset for the gateway"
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
fi

checkout=$(cd "${SKILL_SCENARIOS_LABEL_CHECKOUT:-$root}" && pwd -P)
commit=$(git -C "$checkout" rev-parse HEAD)
say "$scenario, label group $group, cases ${selected[*]}, label checkout $checkout at $commit, work $SKILL_SCENARIOS_WORK"
if [ -n "${RT_STORE:-}" ]; then
  if [ "$scenario" = fix-judge ]; then
    say "a fix-judge batch stores no run, so this Job reads no RT_STORE: its log is the one record of its runs"
  else
    bash "$rig" restore-stored "$scenario"
  fi
fi
say "bun install --frozen-lockfile --ignore-scripts"
(cd "$root" && bun install --frozen-lockfile --ignore-scripts) >"$SKILL_SCENARIOS_WORK/bun-install.log" 2>&1 ||
  refuse "bun install --frozen-lockfile --ignore-scripts failed; see $SKILL_SCENARIOS_WORK/bun-install.log"
[ "$checkout" = "$root" ] || (cd "$checkout" && bun install --frozen-lockfile --ignore-scripts) >>"$SKILL_SCENARIOS_WORK/bun-install.log" 2>&1 ||
  refuse "bun install --frozen-lockfile --ignore-scripts in $checkout failed; see $SKILL_SCENARIOS_WORK/bun-install.log"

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
    (cd "$tree" && bun install --frozen-lockfile --ignore-scripts) >>"$SKILL_SCENARIOS_WORK/bun-install.log" 2>&1 ||
      refuse "bun install --frozen-lockfile --ignore-scripts in the label tree $label failed; see $SKILL_SCENARIOS_WORK/bun-install.log"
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
# A run the rig failed keeps its logs in the pod alone, and the pod keeps nothing: the last lines of
# each, so the Job's log says why. A run is read through the rig's map, <work>/maps/runs/<name>,
# which links the run's own directory: a run's directory is named by random hex digits, so that no
# path an agent sees names its scenario or its label (rig.sh, launch).
for row in "$SKILL_SCENARIOS_WORK/maps/runs/$scenario"-*/row.json; do
  [ -f "$row" ] && [ "$(jq -r .outcome "$row")" = rig-error ] || continue
  rig_error_logs "$(dirname -- "$row")"
done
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
