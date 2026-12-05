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
#   scored-job.sh controller-p0 pair [--case <family>] [--count <n>]
#
# Owner-walk's label groups are each on the commit of the label checkout
# (SKILL_SCENARIOS_LABEL_CHECKOUT, default this checkout). A control group's label tree
# is a worktree of THIS checkout at that commit (rig.sh label-tree), so a label checkout must be
# this checkout or a worktree of it: one whose objects this checkout does not hold runs the `head`
# group and stops `controls` and `strict` with "<commit> not in this checkout".
#   head      the label `head`, the checkout itself: forms A, B and C
#   controls  ctl-d, the tree of controls/owner-walk-D.txt, and ctl-e, of controls/owner-walk-E.txt
#             (rig.sh label-tree): forms D and E. ctl-d's tree must differ from its commit in the
#             lines of D's patch alone (rig.sh unpatch-holds), or the Job stops before any run.
#             ctl-e is the control of form E only at a label whose skills hold the choice texts
#             controls/owner-walk-E.txt drops and no other (its header says why)
#   strict    ctl-d-strict, the tree of controls/owner-walk-D-strict.txt: form D
# A Job builds the trees and profiles of its cases' labels alone: a Job of form E's cases builds no
# ctl-d, so it runs at a label checkout where D's patch does not apply.
# --case <kind>-<form>-<family> runs one case, of a form of the group; without it, every case of
# the group's forms of the family SKILL_SCENARIOS_FAMILY names (claude or gpt). --count is each
# case's scored runs, by default its form's runs (owner-walk.ts cases). Each case runs as rig.sh
# batch-scored's cell: runs until that many score, at most three times as many launches, one at a
# time. A case of form A, B or C ends on its case's cell; one of a control form, D or E, on the
# control's own cell over every owner of the form, which one case's runs cannot fill: the Job
# prints it UNKNOWN until each owner's runs are in.
#
# owner-cases' label groups, each a label tree of the label checkout's commit, which must hold the
# arms' manifests, controls/owner-cases-D.txt and controls/owner-cases-E.txt, and their texts: the
# Job fetches that commit's objects into this checkout first, since every label tree is a worktree
# of THIS checkout. Each arm's label, and whether it takes the guidance, is owner-cases.ts arm's.
#   head      the label `head`, the commit as it is (rig.sh label-tree's `-`): arms h and n
#   controls  ctl-d and ctl-e, the trees of the label checkout's controls/owner-cases-D.txt and
#             controls/owner-cases-E.txt, their files named from its
#             packages/pi-legion/scripts/skill-scenarios: arms d and e
#   all       head, ctl-d and ctl-e: arms h, n, d and e
# A case of set b2 takes arms h, n and e alone (owner-cases.ts cases). --case <case>-<arm>-<family>
# runs one run case, of an arm of the group; --case <case>-<family> runs every arm of the group
# that the case's set takes, on that family; without --case, every run case of the group's arms of
# the family SKILL_SCENARIOS_FAMILY names. --count is each run case's scored runs, by default its
# arm's runs (owner-cases.ts cases), and a --count above a run case's arm's runs is refused before
# anything starts: an arm's cells count no more runs of a case than its arm takes. Each needs
# SKILL_SCENARIOS_OWNER_CASES_BUNDLES, the directory of the cases' staged bundles, and a Job with a
# run case of an arm given the guidance (h, d) needs SKILL_SCENARIOS_OWNER_CASES_GUIDANCE, the plan
# guidance file (rig.sh's header). Its cell lines name each run case's launches and how many of
# them ended on a gateway 429 (rig.sh cell), and the cells (`score.ts cells`) and each arm's line
# (`score.ts arms`) are of the run cases the Job ran, at its counts, and come before them.
#
# Controller-p0 takes the group `pair`: `head` is the label checkout and `base-step3` is a
# tree of that same commit with the previous step 3 (controls/controller-p0-base-step3.txt).
# --case or SKILL_SCENARIOS_FAMILY names one family from controller-p0.ts cases. One batch runs
# both labels at --count, or the case's count from that list. It captures no plans.
#
# In order: with RT_STORE, the runs an earlier pod of the Job stored (rig.sh restore-stored); `bun
# install --frozen-lockfile`; the pod's own Postgres and NATS (LEGION_TEST_PG_DSN,
# LEGION_TEST_NATS_URL) as the rig's SKILL_SCENARIOS_POSTGRES_URL and SKILL_SCENARIOS_NATS_URL, so
# the batch starts no container, and its Oh My Pi (LEGION_TEST_OMP) as SKILL_SCENARIOS_OMP, each
# unless the variable of the rig's own is set; for owner-walk, the capture of a real plans read at
# the label checkout (rig.sh plans-capture), whose answer every run's proxy serves, its keys mapped
# to the run's, and for owner-cases, the label checkout's objects; each label's tree, a tree's `bun
# install --frozen-lockfile`, and its profile; each case's batch; then the rows, the reach lines
# and the cells.
#
# The model: SKILL_SCENARIOS_MODEL=standin runs every turn on the model stand-in (model-standin.ts).
# Without it, the gateway, through Oh My Pi's built-in provider of the family, on a provider file
# the Job writes: `anthropic` (anthropic-messages, at the gateway's root) for claude, `openai`
# (openai-responses, at the root's /v1) for gpt, each reading its key with the key command. Its
# inputs, refused unset: SKILL_SCENARIOS_GATEWAY_URL (the gateway's root) and SKILL_SCENARIOS_MODEL_ID
# (the model the family's runs take, a bare gateway model id with no `<provider>/` before it, such
# as claude-opus-5-5 or gpt-6.1-sol, which is what that provider sends), and
# SKILL_SCENARIOS_MODEL_KEY_COMMAND (default /work/bin/model-token, which the runner's
# --model-gateway writes). Forms A, C and D take SKILL_SCENARIOS_GUIDANCE_MODELS too (rig.sh's
# header).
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
# The scenario's facts (run-names.ts SCORED): the variable that names a run's case, the tool that
# lists its cases, and whether its cells are each arm's. A scenario that is none is refused.
facts=$(bun "$here/run-names.ts" scored "$scenario" 2>&1) || refuse "$scenario is no scenario a Job runs: $facts"
read -r case_var cases_tool _ by_arm <<<"$facts"
cases_tool=$here/$cases_tool
[ -z "$count" ] || [[ $count =~ ^[1-9][0-9]*$ ]] || refuse "--count '$count' is not a whole number above 0"
# forms are owner-walk's forms, or owner-cases' arms: the second field of each case's name.
case $scenario in
controller-p0)
  [ "$group" = pair ] || refuse "controller-p0 runs the label group pair, not '$group'"
  labels=(head base-step3)
  ;;
owner-walk)
  case $group in
  head) labels=(head) forms=(A B C) ;;
  controls) labels=(ctl-d ctl-e) forms=(D E) ;;
  strict) labels=(ctl-d-strict) forms=(D) ;;
  *) refuse "the label group '$group' is none of head, controls and strict" ;;
  esac
  form_word=form
  ;;
owner-cases)
  case $group in
  head) labels=(head) forms=(h n) ;;
  controls) labels=(ctl-d ctl-e) forms=(d e) ;;
  all) labels=(head ctl-d ctl-e) forms=(h n d e) ;;
  *) refuse "the label group '$group' is none of head, controls and all" ;;
  esac
  form_word=arm
  ;;
*) refuse "scored-job.sh has no label group of $scenario" ;;
esac

# label_of FORM is the group's label of FORM (an owner-cases arm's, arm_label); manifest_of LABEL
# the manifest of a control label, an owner-cases one in the label checkout (label_files, set once
# it is read).
label_of() {
  case $scenario:$group:$1 in
  owner-walk:head:*) echo head ;;
  owner-walk:controls:D) echo ctl-d ;;
  owner-walk:controls:E) echo ctl-e ;;
  owner-walk:strict:D) echo ctl-d-strict ;;
  owner-cases:*) echo "${arm_label[$1]}" ;;
  esac
}
manifest_of() {
  case $scenario:$1 in
  owner-walk:ctl-d) echo "$here/controls/owner-walk-D.txt" ;;
  owner-walk:ctl-e) echo "$here/controls/owner-walk-E.txt" ;;
  owner-walk:ctl-d-strict) echo "$here/controls/owner-walk-D-strict.txt" ;;
  owner-cases:ctl-d) echo "$label_files/controls/owner-cases-D.txt" ;;
  owner-cases:ctl-e) echo "$label_files/controls/owner-cases-E.txt" ;;
  controller-p0:base-step3) echo "$here/controls/controller-p0-base-step3.txt" ;;
  esac
}

# The cases of the Job, each with its count.
all_cases=$(bun "$cases_tool" cases) || refuse "${cases_tool##*/} cases failed"
# Each owner-cases arm of the group: its label, and whether it takes the guidance (owner-cases.ts arm).
declare -A arm_label=() arm_guidance=()
if [ "$scenario" = owner-cases ]; then
  for form in "${forms[@]}"; do
    facts=$(bun "$cases_tool" arm "$form") || refuse "owner-cases.ts arm $form failed"
    read -r label guided _ <<<"$facts"
    arm_label[$form]=$label arm_guidance[$form]=$guided
  done
fi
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
elif [ "$scenario" = owner-cases ] && [[ $one_case =~ ^[a-z][a-z0-9]*-(claude|gpt)$ ]]; then
  # --case <case>-<family>: each run case of it on that family whose arm the group runs.
  while read -r name _; do
    IFS=- read -r kase form family <<<"$name"
    [ "$kase-$family" = "$one_case" ] && [[ " ${forms[*]} " == *" $form "* ]] || continue
    selected+=("$name")
  done <<<"$all_cases"
  [ ${#selected[@]} -gt 0 ] ||
    refuse "--case $one_case names no run case of owner-cases of the arms the label group $group runs (${forms[*]}); its run cases are $(cut -d' ' -f1 <<<"$all_cases" | paste -sd' ')"
elif [ -n "$one_case" ]; then
  grep -q "^$one_case " <<<"$all_cases" ||
    refuse "--case '$one_case' is no case of $scenario; its cases are $(cut -d' ' -f1 <<<"$all_cases" | paste -sd' ')"
  IFS=- read -r _ form _ <<<"$one_case"
  [[ " ${forms[*]} " == *" $form "* ]] || refuse "--case $one_case is of $form_word $form, which the label group $group does not run (${forms[*]})"
  selected=("$one_case")
else
  case ${SKILL_SCENARIOS_FAMILY:-} in claude | gpt) ;; *) refuse "a Job of every case of its group runs one family: set SKILL_SCENARIOS_FAMILY to claude or gpt, or name --case" ;; esac
  while read -r name _; do
    IFS=- read -r _ form family <<<"$name"
    [ "$family" = "$SKILL_SCENARIOS_FAMILY" ] && [[ " ${forms[*]} " == *" $form "* ]] || continue
    selected+=("$name")
  done <<<"$all_cases"
fi
[ ${#selected[@]} -gt 0 ] || refuse "${cases_tool##*/} cases names no case of the ${form_word}s ${forms[*]}"
[ "$scenario" = controller-p0 ] || family=${selected[0]##*-}
# case_runs NAME prints the scored runs the cases tool gives the case NAME; case_count NAME the
# count the Job runs it to, --count where it is given.
case_runs() { sed -n "s/^$1 //p" <<<"$all_cases"; }
case_count() { if [ -n "$count" ]; then echo "$count"; else case_runs "$1"; fi; }
# Each arm's cells of a scenario whose cells are each arm's count no more runs of a run case than
# its arm takes, the count its cases tool gives it: a --count above that is refused before
# anything starts, since the cells would drop the runs above it.
if [ "$by_arm" = yes ] && [ -n "$count" ]; then
  for name in "${selected[@]}"; do
    runs=$(case_runs "$name")
    [ "$count" -le "$runs" ] ||
      refuse "--count $count is above the $runs scored runs run case $name takes (${cases_tool##*/} cases): its arm's cells count no more"
  done
fi
# The inputs an owner-cases Job is given: the cases' staged bundles, and the plan guidance for a
# run case of an arm given it (rig.sh checks each run's again).
if [ "$scenario" = owner-cases ]; then
  [ -d "${SKILL_SCENARIOS_OWNER_CASES_BUNDLES:-}" ] ||
    refuse "SKILL_SCENARIOS_OWNER_CASES_BUNDLES '${SKILL_SCENARIOS_OWNER_CASES_BUNDLES:-}' is no directory: name the directory of the cases' staged bundles, <case>.json each"
  for name in "${selected[@]}"; do
    IFS=- read -r _ form _ <<<"$name"
    [ "${arm_guidance[$form]}" != yes ] || [ -f "${SKILL_SCENARIOS_OWNER_CASES_GUIDANCE:-}" ] ||
      refuse "run case $name is of arm $form, which runs with the plan guidance: set SKILL_SCENARIOS_OWNER_CASES_GUIDANCE to its file (got '${SKILL_SCENARIOS_OWNER_CASES_GUIDANCE:-}')"
  done
fi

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
say "bun install --frozen-lockfile"
(cd "$root" && bun install --frozen-lockfile) >"$SKILL_SCENARIOS_WORK/bun-install.log" 2>&1 ||
  refuse "bun install --frozen-lockfile failed; see $SKILL_SCENARIOS_WORK/bun-install.log"
[ "$scenario" = owner-cases ] || [ "$checkout" = "$root" ] || (cd "$checkout" && bun install --frozen-lockfile) >>"$SKILL_SCENARIOS_WORK/bun-install.log" 2>&1 ||
  refuse "bun install --frozen-lockfile in $checkout failed; see $SKILL_SCENARIOS_WORK/bun-install.log"

if [ "$scenario" = owner-walk ]; then
  # The recorded plans read, at the label checkout.
  bash "$rig" plans-capture "$checkout" "$SKILL_SCENARIOS_WORK/plans"
  export SKILL_SCENARIOS_PLANS_ANSWER=$SKILL_SCENARIOS_WORK/plans
elif [ "$scenario" = owner-cases ]; then
  # The label checkout's commit, whose objects every label tree, a worktree of this checkout,
  # needs, and the directory its manifests name their files from.
  label_files=$checkout/packages/pi-legion/scripts/skill-scenarios
  if [ "$checkout" != "$root" ]; then
    say "the label checkout's objects, at $commit"
    git -C "$root" fetch --quiet --no-tags "$checkout" HEAD ||
      refuse "git fetch of the label checkout $checkout's HEAD into $root failed"
  fi
fi

# Each label of the Job's cases, in the group's order: its tree (a control's, or any owner-cases
# label's), and its profile. The profile packs the label's plugins from that tree, and a pack builds
# through the tree's own node_modules (scripts/e2e/lib/pack-plugin.sh), which a new tree has none of.
used=()
if [ "$scenario" = controller-p0 ]; then
  used=("${labels[@]}")
else
  for label in "${labels[@]}"; do
    for name in "${selected[@]}"; do
      IFS=- read -r _ form _ <<<"$name"
      if [ "$(label_of "$form")" = "$label" ]; then
        used+=("$label")
        break
      fi
    done
  done
fi
for label in "${used[@]}"; do
  tree=$checkout
  if [ "$scenario" = owner-cases ]; then
    # Every owner-cases label is a tree of the label checkout's commit; head's applies no manifest.
    if [ "$label" = head ]; then
      bash "$rig" label-tree head "$commit" -
    else
      bash "$rig" label-tree "$label" "$commit" "$(manifest_of "$label")" "$label_files"
    fi
  elif [ "$label" != head ]; then
    bash "$rig" label-tree "$label" "$commit" "$(manifest_of "$label")"
    [ "$label" != ctl-d ] || bash "$rig" unpatch-holds ctl-d "$here/controls/patches/owner-walk-D.patch"
  fi
  if [ "$scenario" = owner-cases ] || [ "$label" != head ]; then
    tree=$SKILL_SCENARIOS_WORK/label-trees/$label/tree
    (cd "$tree" && bun install --frozen-lockfile) >>"$SKILL_SCENARIOS_WORK/bun-install.log" 2>&1 ||
      refuse "bun install --frozen-lockfile in the label tree $label failed; see $SKILL_SCENARIOS_WORK/bun-install.log"
  fi
  bash "$rig" profile "$label" "$tree"
done

# Each case's batch, its case in the scenario's case variable, then the rows and the reach lines,
# then the cells.
if [ "$scenario" = controller-p0 ]; then
  env "$case_var=$family" bash "$rig" batch-scored "$scenario" "$(case_count "$family")" "${used[@]}"
else
  for name in "${selected[@]}"; do
    IFS=- read -r _ form _ <<<"$name"
    env "$case_var=$name" bash "$rig" batch-scored "$scenario" "$(case_count "$name")" "$(label_of "$form")"
  done
fi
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
  if [ "$by_arm" = yes ]; then
    # Each arm's cells and line are of the run cases this Job ran, each at the count it ran it to,
    # keyed by its label and run case as check-stored keys them from the cell lines below.
    counts=$(
      for name in "${selected[@]}"; do
        IFS=- read -r _ form _ <<<"$name"
        printf '%s\t%s\t%s\n' "$(label_of "$form")" "$name" "$(case_count "$name")"
      done | jq -c -R -s 'split("\n") | map(select(length > 0) | split("\t")) |
        map({key: (.[0] + "\t" + .[1]), value: (.[2] | tonumber)}) | from_entries'
    )
    bun "$here/score.ts" cells "$SKILL_SCENARIOS_WORK/maps/runs" "$scenario" "$counts"
    bun "$here/score.ts" arms "$SKILL_SCENARIOS_WORK/maps/runs" "$counts"
  else
    [ -n "$one_case" ] || bun "$here/score.ts" cells "$SKILL_SCENARIOS_WORK/maps/runs" "$scenario"
  fi
  for name in "${selected[@]}"; do
    IFS=- read -r _ form _ <<<"$name"
    cell=$(bash "$rig" cell "$scenario" "$(label_of "$form")" "$name" "$(case_count "$name")")
    printf 'scored-job %s %s %s, label %s: %s\n' "$scenario" "$group" "$name" "$(label_of "$form")" "${cell#*: }"
  done
fi
