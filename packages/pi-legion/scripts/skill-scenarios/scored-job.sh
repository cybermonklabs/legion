#!/usr/bin/env bash
# scored-job.sh: one build-cluster Job of a scored scenario, run at the repository's root of a
# runner's pod by `legion-remote-test.sh --sh`. It runs the rig (rig.sh) on its scenario's label
# group and prints, in the Job's log, each run's row, a `reach` line for each entry of each run's
# reach, the last lines of each log of a run the rig failed, and a line for each case's cell
# (rig.sh cell), the last line the last case's.
#
#   scored-job.sh owner-walk <label group> [--case <case>] [--count <n>]
#   scored-job.sh owner-cases <label group> [--case <case>-<arm>-<family> | --case <case>-<family>]
#                 [--count <n>]
#   scored-job.sh separate-pod <label group> [--case <kind>] [--count <n>]
#   scored-job.sh controller-p0 pair [--case <family>] [--count <n>]
#
# Its scenarios are owner-walk, owner-cases, separate-pod and controller-p0. The label groups of
# owner-walk and separate-pod use the commit of the label checkout (SKILL_SCENARIOS_LABEL_CHECKOUT,
# default this checkout). A label tree is a worktree of THIS checkout at that commit (rig.sh
# label-tree). Groups that build label trees need that commit in this checkout, or they stop with
# "<commit> not in this checkout".
#   owner-walk
#     head      head, the tree of controls/owner-walk-head.txt: forms A, B and C
#     controls  ctl-d, the tree of controls/owner-walk-D.txt, and ctl-e, of controls/owner-walk-E.txt:
#               forms D and E. ctl-d's tree must differ from head's tree, which the Job builds for
#               that check alone, in the lines of D's patch alone (rig.sh unpatch-holds), or the Job
#               stops before any run. ctl-e is the control of form E only at a label whose skills
#               hold the choice texts controls/owner-walk-E.txt drops and no other (its header says
#               why)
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
# owner-cases' label groups, each a label tree of the label checkout's commit, which must hold the
# arms' manifests, controls/owner-cases-D.txt and controls/owner-cases-E.txt, and their texts: the
# Job fetches that commit's objects into this checkout first, since every label tree is a worktree
# of THIS checkout. Each arm's label, and whether it takes the guidance, is owner-cases.ts arm's.
#   head      the label `head`, the commit as it is (rig.sh label-tree's `-`): arms h and n
#   controls  ctl-d and ctl-e, the trees of the label checkout's controls/owner-cases-D.txt and
#             controls/owner-cases-E.txt, their files named from its
#             packages/pi-legion/scripts/skill-scenarios; ctl-r, the commit with the one line
#             of its daemon's non-test Go that calls DeploymentRolesFragment( taken out, read in
#             head's tree (roles-line-tree.sh, which refuses arm r by name where the label
#             holds no such line or more than one); and ctl-a, the commit with each sentence of
#             the owner's prompt parts that the original source head's record lists under
#             attestation.sentences taken out, found in head's tree (attestation-tree.sh, which
#             refuses arm a by name where the record lists none or the parts do not hold one of
#             them exactly once): arms d, e, r and a
#   all       head, ctl-d, ctl-e, ctl-r and ctl-a: arms h, n, d, e, r and a
# A case of set b2 takes arms h, n and e alone, a case of b3 h and r alone, and a case of split h
# and a alone (owner-cases.ts cases). --case <case>-<arm>-<family> runs one run case, of an arm of
# the group; --case <case>-<family> runs every arm of the group that the case's set takes, on that
# family; without --case, every run case of the group's arms of the family SKILL_SCENARIOS_FAMILY
# names. Once head's features are read, the Job leaves out each run case whose set the original
# source head does not run (`owner-cases.ts unrun`), saying why, and stops where it leaves out
# every one, as it does at a head that holds sub-owners and its label launches none, after it prints
# the cells of those run cases, each set the head requires UNKNOWN with the reason (`score.ts cells`):
# so a Job at a head whose launch takes no roles makes no ctl-r tree, runs its other arms, and its
# cells record B3 as not run, and a Job whose split cases do not run makes no ctl-a tree. --count is
# each run case's scored runs, by default its arm's runs (owner-cases.ts cases), and a --count above
# a run case's arm's runs is refused before anything starts: an arm's cells count no more runs of a
# case than its arm takes. Each needs SKILL_SCENARIOS_OWNER_CASES_BUNDLES, the directory of the
# cases' staged bundles, and a Job with a run case of an arm given the guidance (h, d, r, a) needs
# SKILL_SCENARIOS_OWNER_CASES_GUIDANCE, the plan guidance file (rig.sh's header). Its cell lines
# name each run case's launches and how many of them ended on a gateway 429 (rig.sh cell), and the
# cells (`score.ts cells`) and each arm's line (`score.ts arms`) are of the run cases the Job ran,
# at its counts, and come before them.
#
# Controller-p0 takes the group `pair`: `head` is the label checkout and `base-step3` is a
# tree of that same commit with the previous step 3 (controls/controller-p0-base-step3.txt).
# --case or SKILL_SCENARIOS_FAMILY names one family from controller-p0.ts cases. One batch runs
# both labels at --count, or the case's count from that list. It captures no plans.
#
# In order: with RT_STORE, the runs an earlier pod of the Job stored (rig.sh restore-stored); `bun
# install --frozen-lockfile --ignore-scripts`; the pod's own Postgres and NATS (LEGION_TEST_PG_DSN,
# LEGION_TEST_NATS_URL) as the rig's SKILL_SCENARIOS_POSTGRES_URL and SKILL_SCENARIOS_NATS_URL,
# both, only where the pod names both and neither of the rig's own is set, so the batch starts no
# container, and its Oh My Pi (LEGION_TEST_OMP) as SKILL_SCENARIOS_OMP unless that is set; for
# owner-walk, the capture of a real plans read at the label checkout (rig.sh plans-capture), whose
# answer every owner-walk proxy serves, its keys mapped to the run's, and for owner-cases, the
# label checkout's objects, then head's tree and its
# feature record (rig.sh source-features), read before any control's tree exists and given to every
# arm as SKILL_SCENARIOS_SOURCE_FEATURES, in a Job of controls alone too; each label's tree (none
# for separate-pod's or controller-p0's head, the checkout itself), its `bun install
# --frozen-lockfile --ignore-scripts`, and its profile; each case's batch; then the rows, the reach
# lines and the cells.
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
usage="usage: scored-job.sh <scored scenario> <label group> [--case <case>] [--count <n>]"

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
# The scenario's facts (scored-scenarios.ts SCORED): the variable that names a run's case, the tool
# that lists its cases, what a case's second field names (its group field: owner-walk's form,
# owner-cases' arm, `-` for a case of one field) and the prefix of its steps below (its job). A
# scenario that is none is refused, and so is one whose steps this Job does not hold.
facts=$(bun "$here/scored-scenarios.ts" "$scenario" caseVariable casesTool group job 2>&1) ||
  refuse "$scenario is no scenario a Job runs: $facts"
read -r case_var cases_tool form_word job <<<"$facts"
cases_tool=$here/$cases_tool
[ -z "$count" ] || [[ $count =~ ^[1-9][0-9]*$ ]] || refuse "--count '$count' is not a whole number above 0"

# The steps every scenario's steps share.
# case_runs NAME prints the scored runs the cases tool gives the case NAME; case_count NAME the
# count the Job runs it to, --count where it is given.
case_runs() { sed -n "s/^$1 //p" <<<"$all_cases"; }
case_count() { if [ -n "$count" ]; then echo "$count"; else case_runs "$1"; fi; }
# case_counts prints, as `score.ts cells` and `score.ts arms` take them, the count the Job runs each
# of its cases to under each label that runs it, keyed `<label>\t<case>`, as check-stored keys them
# from the cell lines below.
case_counts() {
  local name label of_case
  for name in "${selected[@]}"; do
    mapfile -t of_case < <("${job}_label" "$name")
    for label in "${of_case[@]}"; do printf '%s\t%s\t%s\n' "$label" "$name" "$(case_count "$name")"; done
  done | jq -c -R -s 'split("\n") | map(select(length > 0) | split("\t")) |
    map({key: (.[0] + "\t" + .[1]), value: (.[2] | tonumber)}) | from_entries'
}
# install_checkout installs the label checkout's packages, when it is not this checkout.
install_checkout() {
  [ "$checkout" = "$root" ] || (cd "$checkout" && bun install --frozen-lockfile --ignore-scripts) >>"$SKILL_SCENARIOS_WORK/bun-install.log" 2>&1 ||
    refuse "bun install --frozen-lockfile --ignore-scripts in $checkout failed; see $SKILL_SCENARIOS_WORK/bun-install.log"
}
# select_cases sets selected to the case --case names, which must be of a group field the label
# group runs, or without --case to each case of the group's group fields on the family
# SKILL_SCENARIOS_FAMILY names, and family to their family.
select_cases() {
  local name form of_family
  if [ -n "$one_case" ]; then
    grep -q "^$one_case " <<<"$all_cases" ||
      refuse "--case '$one_case' is no case of $scenario; its cases are $(cut -d' ' -f1 <<<"$all_cases" | paste -sd' ')"
    IFS=- read -r _ form _ <<<"$one_case"
    [[ " ${forms[*]} " == *" $form "* ]] || refuse "--case $one_case is of $form_word $form, which the label group $group does not run (${forms[*]})"
    selected=("$one_case")
  else
    case ${SKILL_SCENARIOS_FAMILY:-} in claude | gpt) ;; *) refuse "a Job of every case of its group runs one family: set SKILL_SCENARIOS_FAMILY to claude or gpt, or name --case" ;; esac
    while read -r name _; do
      IFS=- read -r _ form of_family <<<"$name"
      [ "$of_family" = "$SKILL_SCENARIOS_FAMILY" ] && [[ " ${forms[*]} " == *" $form "* ]] || continue
      selected+=("$name")
    done <<<"$all_cases"
  fi
  [ ${#selected[@]} -gt 0 ] || refuse "${cases_tool##*/} cases names no case of the ${form_word}s ${forms[*]}"
  family=${selected[0]##*-}
}

# Each scored scenario's steps, named <job>_<step> by its row's job, which the Job runs in this
# order:
#   <job>_groups       sets labels, the label group's labels in its order, and forms, the group
#                      fields of the cases it runs, or refuses a group the scenario has none of
#   <job>_label CASE   prints each label of the group that runs CASE, one a line
#   <job>_select       sets selected, the Job's cases, and family, their model family
#   <job>_inputs       refuses a Job that lacks what it takes, before anything starts
#   <job>_prepare      readies what the labels' trees and the runs need, after the pod's own bun
#                      install
#   <job>_tree LABEL   builds LABEL's tree where it has one, and sets tree to the directory its
#                      profile packs from
#   <job>_cells        prints the cells (`score.ts cells`), and each arm's line where its cells are
#                      each arm's (`score.ts arms`)
job_steps=(groups label select inputs prepare tree cells)

# owner-walk: each label a tree of this checkout's controls, head's included, which applies its
# manifest (the header's owner-walk groups).
owner_walk_groups() {
  case $group in
  head) labels=(head) forms=(A B C) ;;
  controls) labels=(ctl-d ctl-e) forms=(D E) ;;
  *) refuse "the label group '$group' is none of head and controls" ;;
  esac
}
owner_walk_label() {
  local form
  IFS=- read -r _ form _ <<<"$1"
  case $group:$form in
  head:*) echo head ;;
  controls:D) echo ctl-d ;;
  controls:E) echo ctl-e ;;
  esac
}
owner_walk_select() { select_cases; }
owner_walk_inputs() { :; }
owner_walk_prepare() {
  install_checkout
  # The recorded plans read, at the label checkout: owner-walk's owners read earlier plans.
  bash "$rig" plans-capture "$checkout" "$SKILL_SCENARIOS_WORK/plans"
  export SKILL_SCENARIOS_PLANS_ANSWER=$SKILL_SCENARIOS_WORK/plans
}
owner_walk_tree() {
  local manifest
  case $1 in
  head) manifest=owner-walk-head.txt ;;
  ctl-d) manifest=owner-walk-D.txt ;;
  ctl-e) manifest=owner-walk-E.txt ;;
  esac
  bash "$rig" label-tree "$1" "$commit" "$here/controls/$manifest"
  if [ "$1" = ctl-d ]; then
    # D's tree against form A's, both with the plan reference's plans-read lines taken out: never
    # against the commit, from which every form's tree differs in those lines too.
    bash "$rig" label-tree head "$commit" "$here/controls/owner-walk-head.txt"
    bash "$rig" unpatch-holds ctl-d head "$here/controls/patches/owner-walk-D.patch"
  fi
  tree=$SKILL_SCENARIOS_WORK/label-trees/$1/tree
}
# A Job of one case prints its case's cell alone: a control's cell needs every owner's runs.
owner_walk_cells() {
  [ -n "$one_case" ] || bun "$here/score.ts" cells "$SKILL_SCENARIOS_WORK/maps/runs" "$scenario"
}

# owner-cases: every label a tree of the label checkout's commit, each arm's label and guidance
# owner-cases.ts arm's (the header's "owner-cases' label groups").
owner_cases_groups() {
  local form facts label guided
  case $group in
  head) labels=(head) forms=(h n) ;;
  controls) labels=(ctl-d ctl-e ctl-r ctl-a) forms=(d e r a) ;;
  all) labels=(head ctl-d ctl-e ctl-r ctl-a) forms=(h n d e r a) ;;
  *) refuse "the label group '$group' is none of head, controls and all" ;;
  esac
  # Each arm of the group: its label, and whether it takes the guidance.
  declare -gA arm_label=() arm_guidance=()
  for form in "${forms[@]}"; do
    facts=$(bun "$cases_tool" arm "$form") || refuse "owner-cases.ts arm $form failed"
    read -r label guided _ <<<"$facts"
    arm_label[$form]=$label arm_guidance[$form]=$guided
  done
}
owner_cases_label() {
  local form
  IFS=- read -r _ form _ <<<"$1"
  echo "${arm_label[$form]}"
}
# --case <case>-<family> selects each run case of it on that family whose arm the group runs.
owner_cases_select() {
  local name kase form of_family
  if [[ ! $one_case =~ ^[a-z][a-z0-9]*-(claude|gpt)$ ]]; then
    select_cases
    return
  fi
  while read -r name _; do
    IFS=- read -r kase form of_family <<<"$name"
    [ "$kase-$of_family" = "$one_case" ] && [[ " ${forms[*]} " == *" $form "* ]] || continue
    selected+=("$name")
  done <<<"$all_cases"
  [ ${#selected[@]} -gt 0 ] ||
    refuse "--case $one_case names no run case of owner-cases of the arms the label group $group runs (${forms[*]}); its run cases are $(cut -d' ' -f1 <<<"$all_cases" | paste -sd' ')"
  family=${selected[0]##*-}
}
owner_cases_inputs() {
  local name form runs
  # An arm's cells count no more runs of a run case than its arm takes, the count its cases tool
  # gives it: a --count above that is refused, since the cells would drop the runs above it.
  if [ -n "$count" ]; then
    for name in "${selected[@]}"; do
      runs=$(case_runs "$name")
      [ "$count" -le "$runs" ] ||
        refuse "--count $count is above the $runs scored runs run case $name takes (${cases_tool##*/} cases): its arm's cells count no more"
    done
  fi
  # The cases' staged bundles, and the plan guidance for a run case of an arm given it (rig.sh
  # checks each run's again).
  [ -d "${SKILL_SCENARIOS_OWNER_CASES_BUNDLES:-}" ] ||
    refuse "SKILL_SCENARIOS_OWNER_CASES_BUNDLES '${SKILL_SCENARIOS_OWNER_CASES_BUNDLES:-}' is no directory: name the directory of the cases' staged bundles, <case>.json each"
  for name in "${selected[@]}"; do
    IFS=- read -r _ form _ <<<"$name"
    [ "${arm_guidance[$form]}" != yes ] || [ -f "${SKILL_SCENARIOS_OWNER_CASES_GUIDANCE:-}" ] ||
      refuse "run case $name is of arm $form, which runs with the plan guidance: set SKILL_SCENARIOS_OWNER_CASES_GUIDANCE to its file (got '${SKILL_SCENARIOS_OWNER_CASES_GUIDANCE:-}')"
  done
}
# The label checkout's commit, whose objects every label tree, a worktree of this checkout, needs,
# and the directory its manifests name their files from; then head's tree, the commit as it is, and
# its features, read before any control's tree is made, so that a control's removed text never
# decides which sets the source head requires (rig.sh source-features). Every label's binaries
# then share one directory, SKILL_SCENARIOS_TEXTS_BIN, so head's tree is built once. Last, the Job
# leaves out each run case whose set those features do not run (`owner-cases.ts unrun`), saying
# why, before any other label's tree is made, and stops where that leaves no run case, once it has
# printed their cells: each set the head requires and does not run is UNKNOWN there, with why.
owner_cases_prepare() {
  label_files=$checkout/packages/pi-legion/scripts/skill-scenarios
  if [ "$checkout" != "$root" ]; then
    say "the label checkout's objects, at $commit"
    git -C "$root" fetch --quiet --no-tags "$checkout" HEAD ||
      refuse "git fetch of the label checkout $checkout's HEAD into $root failed"
  fi
  # Read the original source head's features before any control is applied, a control that
  # removes an enabling sentence among them.
  bash "$rig" label-tree head "$commit" -
  local source_checkout=$SKILL_SCENARIOS_WORK/label-trees/head/tree unrun name kept=() left
  export SKILL_SCENARIOS_TEXTS_BIN=$SKILL_SCENARIOS_WORK/label-texts
  bash "$rig" source-features "$source_checkout"
  export SKILL_SCENARIOS_SOURCE_FEATURES=$SKILL_SCENARIOS_WORK/source-features.json
  unrun=$(bun "$cases_tool" unrun "$SKILL_SCENARIOS_SOURCE_FEATURES") ||
    refuse "${cases_tool##*/} unrun $SKILL_SCENARIOS_SOURCE_FEATURES failed"
  for name in "${selected[@]}"; do
    left=$(sed -n "s/^$name //p" <<<"$unrun")
    if [ -z "$left" ]; then
      kept+=("$name")
    else
      say "run case $name is left out: set $left"
    fi
  done
  if [ ${#kept[@]} = 0 ]; then
    mkdir -p "$SKILL_SCENARIOS_WORK/maps/runs"
    owner_cases_cells
    refuse "the original source head runs the set of none of the Job's run cases (${selected[*]}), so the Job runs nothing"
  fi
  selected=("${kept[@]}")
}
# head's tree, which applies no manifest, was made in owner_cases_prepare; ctl-r's is its commit
# with the line read in head's tree that gives the owner's launch the deployment's roles taken out,
# and ctl-a's its commit with the sentences that name attestation, which the original source head's
# record lists, taken out of the owner's prompt parts found in head's tree.
owner_cases_tree() {
  case $1 in
  head) : ;;
  ctl-d) bash "$rig" label-tree ctl-d "$commit" "$label_files/controls/owner-cases-D.txt" "$label_files" ;;
  ctl-e) bash "$rig" label-tree ctl-e "$commit" "$label_files/controls/owner-cases-E.txt" "$label_files" ;;
  ctl-r) bash "$here/roles-line-tree.sh" ctl-r "$commit" "$SKILL_SCENARIOS_WORK/label-trees/head/tree" ;;
  ctl-a) bash "$here/attestation-tree.sh" ctl-a "$commit" "$SKILL_SCENARIOS_WORK/label-trees/head/tree" "$SKILL_SCENARIOS_SOURCE_FEATURES" ;;
  esac
  tree=$SKILL_SCENARIOS_WORK/label-trees/$1/tree
}
# Each arm's cells and line are of the run cases this Job ran, each at the count it ran it to.
owner_cases_cells() {
  local counts
  counts=$(case_counts)
  bun "$here/score.ts" cells "$SKILL_SCENARIOS_WORK/maps/runs" "$scenario" "$counts"
  bun "$here/score.ts" arms "$SKILL_SCENARIOS_WORK/maps/runs" "$counts"
}

# separate-pod: every kind at the group's one label, on the Claude family; head is the label
# checkout itself, and ctl-4611's tree applies controls/separate-pod.txt of this checkout's controls,
# held to its patch (the header's separate-pod groups).
separate_pod_groups() {
  case $group in
  head) labels=(head) ;;
  controls) labels=(ctl-4611) ;;
  *) refuse "the label group '$group' is none of head and controls" ;;
  esac
}
separate_pod_label() { echo "${labels[0]}"; }
# --case names one kind; without it, every kind separate-pod.ts cases gives.
separate_pod_select() {
  local name
  if [ -n "$one_case" ]; then
    grep -q "^$one_case " <<<"$all_cases" ||
      refuse "--case '$one_case' is no case of $scenario; its cases are $(cut -d' ' -f1 <<<"$all_cases" | paste -sd' ')"
    selected=("$one_case")
  else
    while read -r name _; do selected+=("$name"); done <<<"$all_cases"
  fi
  family=claude
}
separate_pod_inputs() { :; }
separate_pod_prepare() { install_checkout; }
separate_pod_tree() {
  tree=$checkout
  [ "$1" != head ] || return 0
  bash "$rig" label-tree "$1" "$commit" "$here/controls/separate-pod.txt"
  bash "$rig" unpatch-holds "$1" "$here/controls/patches/separate-pod.patch"
  tree=$SKILL_SCENARIOS_WORK/label-trees/$1/tree
}
separate_pod_cells() {
  [ -n "$one_case" ] || bun "$here/score.ts" cells "$SKILL_SCENARIOS_WORK/maps/runs" "$scenario"
}

# controller-p0: one family, which both labels of the group pair run, in one batch; base-step3's
# tree applies controls/controller-p0-base-step3.txt (the header's "Controller-p0").
controller_p0_groups() {
  [ "$group" = pair ] || refuse "controller-p0 runs the label group pair, not '$group'"
  labels=(head base-step3)
}
controller_p0_label() { printf '%s\n' "${labels[@]}"; }
controller_p0_select() {
  local name families=''
  family=${one_case:-${SKILL_SCENARIOS_FAMILY:-}}
  while read -r name _; do
    [ -n "$name" ] || continue
    if [ "$family" = "$name" ]; then
      selected=("$family")
      return
    fi
    families=${families:+$families or }$name
  done <<<"$all_cases"
  refuse "controller-p0 takes one family: set SKILL_SCENARIOS_FAMILY to $families, or name --case $families"
}
controller_p0_inputs() { :; }
controller_p0_prepare() { install_checkout; }
controller_p0_tree() {
  tree=$checkout
  [ "$1" != head ] || return 0
  bash "$rig" label-tree "$1" "$commit" "$here/controls/controller-p0-base-step3.txt"
  tree=$SKILL_SCENARIOS_WORK/label-trees/$1/tree
}
# The cells at the count this Job ran, not the default, in its label and family keys.
controller_p0_cells() {
  bun "$here/score.ts" cells "$SKILL_SCENARIOS_WORK/maps/runs" "$scenario" "$(case_counts)"
}

for step in "${job_steps[@]}"; do
  declare -F "${job}_$step" >/dev/null || refuse "scored-job.sh has no step $step of $scenario (${job}_$step)"
done
labels=() forms=() selected=()
"${job}_groups"
# The cases of the Job, each with its count.
all_cases=$(bun "$cases_tool" cases) || refuse "${cases_tool##*/} cases failed"
"${job}_select"
"${job}_inputs"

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
  bash "$rig" restore-stored "$scenario"
fi
say "bun install --frozen-lockfile --ignore-scripts"
(cd "$root" && bun install --frozen-lockfile --ignore-scripts) >"$SKILL_SCENARIOS_WORK/bun-install.log" 2>&1 ||
  refuse "bun install --frozen-lockfile --ignore-scripts failed; see $SKILL_SCENARIOS_WORK/bun-install.log"
"${job}_prepare"

# Each label that runs a case of the Job, in the group's order: its tree, and its profile. The
# profile packs the label's plugins from that tree, and a pack builds through the tree's own
# node_modules (scripts/e2e/lib/pack-plugin.sh), which a new tree has none of.
used=()
for label in "${labels[@]}"; do
  for name in "${selected[@]}"; do
    if [[ $'\n'$("${job}_label" "$name")$'\n' == *$'\n'"$label"$'\n'* ]]; then
      used+=("$label")
      break
    fi
  done
done
for label in "${used[@]}"; do
  "${job}_tree" "$label"
  if [ "$tree" != "$checkout" ]; then
    (cd "$tree" && bun install --frozen-lockfile --ignore-scripts) >>"$SKILL_SCENARIOS_WORK/bun-install.log" 2>&1 ||
      refuse "bun install --frozen-lockfile --ignore-scripts in the label tree $label failed; see $SKILL_SCENARIOS_WORK/bun-install.log"
  fi
  bash "$rig" profile "$label" "$tree"
done

# Each case's batch, its case in the scenario's case variable, on each label that runs it; then
# the rows and the reach lines, then the cells and each case's lines.
for name in "${selected[@]}"; do
  mapfile -t of_case < <("${job}_label" "$name")
  env "$case_var=$name" bash "$rig" batch-scored "$scenario" "$(case_count "$name")" "${of_case[@]}"
done
bash "$rig" rows "$scenario"
# A run the rig failed keeps its logs in the pod alone, and the pod keeps nothing: the last lines of
# each, so the Job's log says why. A run is read through the rig's map, <work>/maps/runs/<name>,
# which links the run's own directory: a run's directory is named by random hex digits, so that no
# path an agent sees names its scenario or its label (rig.sh, launch).
for row in "$SKILL_SCENARIOS_WORK/maps/runs/$scenario"-*/row.json; do
  [ -f "$row" ] && [ "$(jq -r .outcome "$row")" = rig-error ] || continue
  dir=$(dirname -- "$row")
  for log in "$dir"/logs/*.log "$dir"/daemon.log "$dir"/fixture.log "$dir"/texts/label-texts.log "$dir"/omp-stderr.txt \
    "$SKILL_SCENARIOS_WORK/scored-logs/${dir##*/}.err"; do
    [ -s "$log" ] || continue
    say "rig error ${dir##*/}: the last lines of ${log#"$SKILL_SCENARIOS_WORK"/}"
    tail -n 20 "$log" | sed 's/^/  /'
  done
done
"${job}_cells"
for name in "${selected[@]}"; do
  mapfile -t of_case < <("${job}_label" "$name")
  for label in "${of_case[@]}"; do
    cell=$(bash "$rig" cell "$scenario" "$label" "$name" "$(case_count "$name")")
    printf 'scored-job %s %s %s, label %s: %s\n' "$scenario" "$group" "$name" "$label" "${cell#*: }"
  done
done
