#!/usr/bin/env bash
# scored-job.sh: one build-cluster Job of a scenario the rig scores, run at the repository's root of
# a runner's pod by `legion-remote-test.sh --sh`. It runs the rig (rig.sh) on its scenario's label
# group and prints, in the Job's log, each run's row, a `reach` line for each entry of each run's
# reach, the last lines of each log of a run the rig failed, and a line for each case's cell
# (rig.sh cell), the last line the last case's. A fix-judge Job prints its score's rows and counts
# in place of the rows, the reach lines and the cells (fix-judge, below).
#
#   scored-job.sh <scenario> <label group> [--case <case>] [--count <n>]
#
# Its scenarios are owner-walk and fix-judge. Its label groups, each on the commit of the label
# checkout (SKILL_SCENARIOS_LABEL_CHECKOUT, default this checkout). A control group's label tree
# is a worktree of THIS checkout at that commit (rig.sh label-tree), so a label checkout must be
# this checkout or a worktree of it: one whose objects this checkout does not hold runs the `head`
# group and stops `controls`, `strict`, `control` and `main` with "<commit> not in this checkout".
# owner-walk's groups:
#   head      the label `head`, the checkout itself: forms A, B and C
#   controls  ctl-d, the tree of controls/owner-walk-D.txt, and ctl-e, of controls/owner-walk-E.txt
#             (rig.sh label-tree): forms D and E. ctl-d's tree must differ from its commit in the
#             lines of D's patch alone (rig.sh unpatch-holds), or the Job stops before any run.
#             ctl-e is the control of form E only at a label that carries #5564's skills trim
#             (controls/owner-walk-E.txt)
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
# fix-judge: the worlds of v-fix-judge, an implementer booted in a fix (rig.sh's header,
# fix-judge). --case unrelated-test or --case touched-test names the one world the Job runs, and
# --count its runs (default 5). Its groups:
#   head      the label `head`, the checkout itself
#   control   ctl-red, the tree of controls/fix-judge-red.txt (rig.sh label-tree): the head with the
#             rule that a fix writes its red down before it runs the failed job once more taken out
#             of its role texts (controls/patches/README.md). Its tree must differ from its commit
#             in the lines of controls/patches/fix-judge-red.patch alone (rig.sh unpatch-holds), or
#             the Job stops before any run.
#   main      ctl-main, the tree of controls/fix-judge-main.txt (rig.sh label-tree): the head with
#             main's role texts, each directory of the manifest's `tree` lines (the role prompts and
#             the skills) exactly as main's commit has it. It is held to no patch: the Job prints
#             how many paths of the tree's diff.numstat are under each of those directories, and
#             stops before any run when a path is under none of them (dirs_hold).
# The Job runs that world's batch at the group's label (rig.sh batch, with the world's case as
# SKILL_SCENARIOS_HEADS_CASE): each of its runs, whatever it ends as, one at a time
# (SKILL_SCENARIOS_PARALLEL=1, which a host with no systemd user manager, a build pod among them,
# needs: rig.sh batch refuses another there). Then `rig.sh score fix-judge`, each run's row with its
# notes and the counts per case and label; the last lines of each log of a run that score names a
# rig error; and the line of the case and its label, the passing runs out of the runs scored:
#   scored-job fix-judge <group> <case>, label <label>: <p> of <n> scored runs passed, <e> rig errors, <f> flagged
# A Job that scored fewer runs than --count, as one whose every run was a rig error does, prints
#   UNKNOWN: fix-judge <group> <case>, label <label>: <n> scored runs of the <count> --count names
# after that line and exits 1: in the control and main groups failing runs are the result the Job
# expects, so a zero exit there would not tell a control that failed from one that measured nothing.
# A batch that exits other than 0, as it does when the rig failed one of its runs, ends the Job
# with its status after those lines. A fix-judge Job runs on the gateway alone, with the family
# SKILL_SCENARIOS_FAMILY names (claude or gpt): only owner-walk's runs start the model stand-in and
# route their profile to it (rig.sh's scored_session), so a fix-judge run on it would reach no model.
# Its agents run through rig.sh's launch, whose view runs no key command of its own and takes the
# provider route's `!cat <absolute file>` alone, so its SKILL_SCENARIOS_MODEL_KEY_COMMAND is
# `cat <absolute file>`, the file that holds the gateway's key. Each of the three is refused
# otherwise before any tree, profile or service is built. Its batch stores no run, so it reads no
# RT_STORE, and its log is the one record of its runs.
#
# In order: with RT_STORE, the runs an earlier pod of the Job stored (rig.sh restore-stored,
# owner-walk alone); `bun install --frozen-lockfile`; the pod's own Postgres and NATS
# (LEGION_TEST_PG_DSN, LEGION_TEST_NATS_URL) as the rig's SKILL_SCENARIOS_POSTGRES_URL and
# SKILL_SCENARIOS_NATS_URL, so the batch starts no container, and its Oh My Pi (LEGION_TEST_OMP) as
# SKILL_SCENARIOS_OMP, each unless the variable of the rig's own is set; for owner-walk, the capture
# of a real plans read at the label checkout (rig.sh plans-capture), whose answer every run's proxy
# serves, its keys mapped to the run's; each label's tree, a control tree's `bun install
# --frozen-lockfile`, and its profile; each case's batch; then the rows, the reach lines and the
# cells, or fix-judge's score and its line.
#
# The model: SKILL_SCENARIOS_MODEL=standin runs every turn on the model stand-in (model-standin.ts),
# owner-walk's alone. Without it, the gateway, on the family's block of a provider file the Job
# writes: `gateway` (anthropic-messages, at the gateway's root) for claude, `gateway-openai`
# (openai-responses, at the root's /v1) for gpt, each reading its key with the key command. Its
# inputs, refused unset: SKILL_SCENARIOS_GATEWAY_URL (the gateway's root) and
# SKILL_SCENARIOS_MODEL_ID (the model the family's runs take), and SKILL_SCENARIOS_MODEL_KEY_COMMAND
# (default /work/bin/model-token, which the runner's --model-gateway writes; fix-judge takes
# `cat <absolute file>` alone). Forms A, C and D take SKILL_SCENARIOS_GUIDANCE_MODELS too (rig.sh's
# header).
#
# The reach lines record a run's reach and stop none: the reach is a measurement and no guard. Only a
# plain-text mention of one of the three hosts in a tool's arguments reaches it, and a host reached
# through a variable, an encoding or a file is not listed.
#
# The store, owner-walk's. With RT_STORE, the runner's helper (legion-remote-test.sh --store-key,
# which names the Job's key; one key is one Job's), the Job keeps each run after the pod: as each
# run ends, rig.sh stores its pack, runs/<run>.tar.gz, of the run's regular files and directories
# but the files its credentials can be in, and then its row, runs/<run>.row.json, which names the
# pack's sha256. The helper prints each object's sha256 in the Job's log. A pod a restart of the
# same Job made fetches each run whose row is stored, and the pack that row names, which it checks
# and unpacks (rig.sh restore-stored), so each cell skips the run, counts it among its scored runs
# and its launches, and numbers its next run after it. A run the store does not hold is not
# counted, so a Job that restarts can launch more than three times a cell's count in all. A restore
# that fails ends the Job. At download, `rig.sh check-stored <the download> <the Job's logs>...`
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

# label_of FORM is the group's label of an owner-walk FORM; manifest_of LABEL the manifest of a
# control label; patch_of LABEL the patch a control label's tree must differ from its commit in
# alone (rig.sh unpatch-holds), or nothing for a label held to none. ctl-main, held to no patch,
# is held to its manifest's directories instead (dirs_hold).
label_of() {
  case $group:$1 in
  head:*) echo head ;;
  controls:D) echo ctl-d ;;
  controls:E) echo ctl-e ;;
  strict:D) echo ctl-d-strict ;;
  esac
}
manifest_of() {
  case $1 in
  ctl-d) echo "$here/controls/owner-walk-D.txt" ;;
  ctl-e) echo "$here/controls/owner-walk-E.txt" ;;
  ctl-d-strict) echo "$here/controls/owner-walk-D-strict.txt" ;;
  ctl-red) echo "$here/controls/fix-judge-red.txt" ;;
  ctl-main) echo "$here/controls/fix-judge-main.txt" ;;
  esac
}
patch_of() {
  case $1 in
  ctl-d) echo "$here/controls/patches/owner-walk-D.patch" ;;
  ctl-red) echo "$here/controls/patches/fix-judge-red.patch" ;;
  esac
}

# dirs_hold LABEL holds the label tree LABEL to the directories of its manifest's `tree` lines:
# it prints how many paths of the tree's diff.numstat (rig.sh label-tree) are under each, and
# stops the Job when a path is under none of them, naming each such path. A path is under a
# directory when it starts with the directory and a slash.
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

# rig_error_logs DIR prints the last lines of each log of DIR, the map's link to a run the rig
# failed. A run the rig failed keeps its logs in the pod alone, and the pod keeps nothing: the last
# lines of each, so the Job's log says why. A run is read through the rig's map,
# <work>/maps/runs/<name>, which links the run's own directory: a run's directory is named by
# random hex digits, so that no path an agent sees names its scenario or its label (rig.sh,
# launch).
rig_error_logs() {
  local dir=$1 log
  for log in "$dir"/logs/*.log "$dir"/daemon.log "$dir"/fixture.log "$dir"/texts/label-texts.log "$dir"/omp-stderr.txt \
    "$SKILL_SCENARIOS_WORK/scored-logs/${dir##*/}.err"; do
    [ -s "$log" ] || continue
    say "rig error ${dir##*/}: the last lines of ${log#"$SKILL_SCENARIOS_WORK"/}"
    tail -n 20 "$log" | sed 's/^/  /'
  done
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
owner-walk | fix-judge) ;;
*) refuse "$scenario is no scenario a Job runs: owner-walk and fix-judge are the two" ;;
esac
[ -z "$count" ] || [[ $count =~ ^[1-9][0-9]*$ ]] || refuse "--count '$count' is not a whole number above 0"
if [ "$scenario" = fix-judge ]; then
  case $group in
  head) labels=(head) ;;
  control) labels=(ctl-red) ;;
  main) labels=(ctl-main) ;;
  *) refuse "the label group '$group' is none of head, control and main" ;;
  esac
  case $one_case in
  unrelated-test | touched-test) ;;
  '') refuse "a fix-judge Job runs one world: name --case unrelated-test or --case touched-test" ;;
  *) refuse "--case '$one_case' is no world of v-fix-judge: its worlds are unrelated-test and touched-test" ;;
  esac
  # The model (the header's fix-judge): the gateway alone, with a key command launch's view takes.
  [ "${SKILL_SCENARIOS_MODEL:-}" != standin ] ||
    refuse "a fix-judge Job runs on the gateway alone: only owner-walk's runs start the model stand-in and route their profile to it (rig.sh's scored_session), so a fix-judge run on SKILL_SCENARIOS_MODEL=standin reaches no model and ends as a rig error; unset SKILL_SCENARIOS_MODEL"
  case ${SKILL_SCENARIOS_FAMILY:-} in
  claude | gpt) ;;
  *) refuse "a fix-judge Job on the gateway runs one family: set SKILL_SCENARIOS_FAMILY to claude or gpt" ;;
  esac
  [[ ${SKILL_SCENARIOS_MODEL_KEY_COMMAND:-/work/bin/model-token} =~ ^cat\ /[^[:space:]]+$ ]] ||
    refuse "a fix-judge Job's agents run through rig.sh's launch, whose view runs no key command of its own and takes the provider route's \`!cat <absolute file>\` alone, and SKILL_SCENARIOS_MODEL_KEY_COMMAND is ${SKILL_SCENARIOS_MODEL_KEY_COMMAND:-/work/bin/model-token (the default)}: set it to \`cat <absolute file>\`, the file that holds the gateway's key"
  family=$SKILL_SCENARIOS_FAMILY selected=("$one_case") count=${count:-5} used=("${labels[@]}")
else
  case $group in
  head) labels=(head) forms=(A B C) ;;
  controls) labels=(ctl-d ctl-e) forms=(D E) ;;
  strict) labels=(ctl-d-strict) forms=(D) ;;
  *) refuse "the label group '$group' is none of head, controls and strict" ;;
  esac

  # The cases of the Job, each with its count.
  all_cases=$(bun "$here/owner-walk.ts" cases) || refuse "owner-walk.ts cases failed"
  selected=()
  if [ -n "$one_case" ]; then
    grep -q "^$one_case " <<<"$all_cases" ||
      refuse "--case '$one_case' is no case of owner-walk; its cases are $(cut -d' ' -f1 <<<"$all_cases" | paste -sd' ')"
    IFS=- read -r _ form _ <<<"$one_case"
    [[ " ${forms[*]} " == *" $form "* ]] || refuse "--case $one_case is of form $form, which the label group $group does not run (${forms[*]})"
    selected=("$one_case")
  else
    case ${SKILL_SCENARIOS_FAMILY:-} in claude | gpt) ;; *) refuse "a Job of every case of its group runs one family: set SKILL_SCENARIOS_FAMILY to claude or gpt, or name --case" ;; esac
    while read -r name _; do
      IFS=- read -r _ form family <<<"$name"
      [ "$family" = "$SKILL_SCENARIOS_FAMILY" ] && [[ " ${forms[*]} " == *" $form "* ]] || continue
      selected+=("$name")
    done <<<"$all_cases"
  fi
  [ ${#selected[@]} -gt 0 ] || refuse "owner-walk.ts cases names no case of the forms ${forms[*]}"
  family=${selected[0]##*-}
fi
case_count() { if [ -n "$count" ]; then echo "$count"; else sed -n "s/^$1 //p" <<<"$all_cases"; fi; }

# The pod's own services and Oh My Pi, as the rig's inputs.
export SKILL_SCENARIOS_WORK=${SKILL_SCENARIOS_WORK:-${TMPDIR:-/tmp}/scored-job}
if [ -z "${SKILL_SCENARIOS_POSTGRES_URL:-}${SKILL_SCENARIOS_NATS_URL:-}" ] && [ -n "${LEGION_TEST_PG_DSN:-}" ] && [ -n "${LEGION_TEST_NATS_URL:-}" ]; then
  export SKILL_SCENARIOS_POSTGRES_URL=$LEGION_TEST_PG_DSN SKILL_SCENARIOS_NATS_URL=$LEGION_TEST_NATS_URL
fi
if [ -z "${SKILL_SCENARIOS_OMP:-}" ] && [ -n "${LEGION_TEST_OMP:-}" ]; then export SKILL_SCENARIOS_OMP=$LEGION_TEST_OMP; fi
mkdir -p "$SKILL_SCENARIOS_WORK"

# The model route.
if [ "${SKILL_SCENARIOS_MODEL:-}" = standin ]; then
  say "the model: the model stand-in (model-standin.ts)"
else
  [ -z "${SKILL_SCENARIOS_MODEL:-}" ] || refuse "SKILL_SCENARIOS_MODEL is '$SKILL_SCENARIOS_MODEL': it is standin, or unset for the gateway"
  [ -n "${SKILL_SCENARIOS_GATEWAY_URL:-}" ] || refuse "SKILL_SCENARIOS_GATEWAY_URL is unset: name the model gateway's root, or set SKILL_SCENARIOS_MODEL=standin"
  [ -n "${SKILL_SCENARIOS_MODEL_ID:-}" ] || refuse "SKILL_SCENARIOS_MODEL_ID is unset: name the model of the $family family's runs"
  provider=gateway api=anthropic-messages base=${SKILL_SCENARIOS_GATEWAY_URL%/}
  [ "$family" = claude ] || provider=gateway-openai api=openai-responses base=$base/v1
  jq -n --arg provider "$provider" --arg api "$api" --arg base "$base" --arg model "$SKILL_SCENARIOS_MODEL_ID" \
    --arg key "!${SKILL_SCENARIOS_MODEL_KEY_COMMAND:-/work/bin/model-token}" \
    '{providers: {($provider): {baseUrl: $base, api: $api, apiKey: $key, authHeader: true, models: [{id: $model}]}}}' \
    >"$SKILL_SCENARIOS_WORK/providers.yml"
  export LEGION_E2E_MODEL_ROUTE=provider LEGION_E2E_MODEL_PROVIDER=$provider LEGION_E2E_MODEL_PROVIDER_MODEL=$SKILL_SCENARIOS_MODEL_ID
  export LEGION_E2E_MODEL_PROVIDER_FILE=$SKILL_SCENARIOS_WORK/providers.yml
  say "the model: $provider/$SKILL_SCENARIOS_MODEL_ID"
fi

checkout=$(cd "${SKILL_SCENARIOS_LABEL_CHECKOUT:-$root}" && pwd -P)
commit=$(git -C "$checkout" rev-parse HEAD)
say "$scenario, label group $group, cases ${selected[*]}, label checkout $checkout at $commit, work $SKILL_SCENARIOS_WORK"
if [ -n "${RT_STORE:-}" ]; then
  if [ "$scenario" = owner-walk ]; then
    bash "$rig" restore-stored "$scenario"
  else
    say "a fix-judge batch stores no run, so this Job reads no RT_STORE: its log is the one record of its runs"
  fi
fi
say "bun install --frozen-lockfile"
(cd "$root" && bun install --frozen-lockfile) >"$SKILL_SCENARIOS_WORK/bun-install.log" 2>&1 ||
  refuse "bun install --frozen-lockfile failed; see $SKILL_SCENARIOS_WORK/bun-install.log"
[ "$checkout" = "$root" ] || (cd "$checkout" && bun install --frozen-lockfile) >>"$SKILL_SCENARIOS_WORK/bun-install.log" 2>&1 ||
  refuse "bun install --frozen-lockfile in $checkout failed; see $SKILL_SCENARIOS_WORK/bun-install.log"

if [ "$scenario" = owner-walk ]; then
  # The recorded plans read, at the label checkout.
  bash "$rig" plans-capture "$checkout" "$SKILL_SCENARIOS_WORK/plans"
  export SKILL_SCENARIOS_PLANS_ANSWER=$SKILL_SCENARIOS_WORK/plans

  # The labels of the Job's cases, in the group's order.
  used=()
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

# Each label of the Job's cases: its tree (a control's), and its profile. The profile packs the
# label's plugins from that tree, and a pack builds through the tree's own node_modules
# (scripts/e2e/lib/pack-plugin.sh), which a new control tree has none of.
for label in "${used[@]}"; do
  tree=$checkout
  if [ "$label" != head ]; then
    bash "$rig" label-tree "$label" "$commit" "$(manifest_of "$label")"
    tree=$SKILL_SCENARIOS_WORK/label-trees/$label/tree
    patch=$(patch_of "$label")
    [ -z "$patch" ] || bash "$rig" unpatch-holds "$label" "$patch"
    [ "$label" != ctl-main ] || dirs_hold "$label"
    (cd "$tree" && bun install --frozen-lockfile) >>"$SKILL_SCENARIOS_WORK/bun-install.log" 2>&1 ||
      refuse "bun install --frozen-lockfile in the label tree $label failed; see $SKILL_SCENARIOS_WORK/bun-install.log"
  fi
  bash "$rig" profile "$label" "$tree"
done

# fix-judge: the world's batch, one run at a time, its score, the last lines of each rig error's
# logs, the line of the case and its label, and UNKNOWN where fewer runs scored than --count.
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
for name in "${selected[@]}"; do
  IFS=- read -r _ form _ <<<"$name"
  SKILL_SCENARIOS_OWNER_WALK_CASE=$name bash "$rig" batch-scored "$scenario" "$(case_count "$name")" "$(label_of "$form")"
done
bash "$rig" rows "$scenario"
# A run the rig failed keeps its logs in the pod alone, and the pod keeps nothing: the last lines of
# each, so the Job's log says why.
for row in "$SKILL_SCENARIOS_WORK/maps/runs/$scenario"-*/row.json; do
  [ -f "$row" ] && [ "$(jq -r .outcome "$row")" = rig-error ] || continue
  rig_error_logs "$(dirname -- "$row")"
done
[ -n "$one_case" ] || bun "$here/score.ts" cells "$SKILL_SCENARIOS_WORK/runs" "$scenario"
for name in "${selected[@]}"; do
  IFS=- read -r _ form _ <<<"$name"
  cell=$(bash "$rig" cell "$scenario" "$(label_of "$form")" "$name" "$(case_count "$name")")
  printf 'scored-job %s %s %s, label %s: %s\n' "$scenario" "$group" "$name" "$(label_of "$form")" "${cell#*: }"
done
