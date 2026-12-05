#!/usr/bin/env bash
# scored-job.sh: one build-cluster Job of a scored scenario, run at the repository's root of a
# runner's pod by `legion-remote-test.sh --sh`. It runs the rig (rig.sh) on its scenario's label
# group and prints, in the Job's log, each run's row, a `reach` line for each entry of each run's
# reach, the last lines of each log of a run the rig failed, and a line for each case's cell
# (rig.sh cell), the last line the last case's.
#
#   scored-job.sh owner-walk <label group> [--case <case>] [--count <n>]
#   scored-job.sh <forward-only|forward-owner> <label> --world <world> --cases <dir>
#   scored-job.sh forward-only <label> --world <own-work world> --cases <dir>
#                 [--family claude|gpt|both]
#   scored-job.sh forward-only head --world retro-defect --path-check [--count <n>]
#                 [--path-control intercept]
#
# owner-walk's label groups, each on the commit of the label checkout
# (SKILL_SCENARIOS_LABEL_CHECKOUT, default this checkout). A control group's label tree is a
# worktree of THIS checkout at that commit (rig.sh label-tree), so a label checkout must be this
# checkout or a worktree of it: one whose objects this checkout does not hold runs the `head` group
# and stops `controls` and `strict` with "<commit> not in this checkout".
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
# A forward Job of any world but an own-work one runs that world over its 12 staged version-1 case
# bundles on each of claude-opus-5-5 and gpt-6.2-sol. A control label applies a manifest in a fresh
# worktree (rig.sh label-tree). Revert manifests take each named commit and its fixups, newest first.
# A missing or duplicate subject or a manifest line that does not apply makes the Job print
# `UNKNOWN: <why>`, start no run, and exit 3.
# Each world's cell ends with the lines of `rig.sh forward-cell`: each discarded launch, the
# decision of the control or head cell, and whether the head Job of the world may start.
# --path-check (SKILL_SCENARIOS_MODEL=standin-report, label head) builds the label with
# `label-texts.sh build --compile` and prints, for each run, the path check's one line
# (`score.ts path-check`); --path-control intercept gives each run's pane the intercepting proxy
# (paneDaemon intercept-report), the path check's control.
#
# An own-work Job (--world own-work-1, own-work-2, own-work-3 or own-pass) runs each bundle of
# --cases, any number of them, five times on each family of --family: claude (the default), gpt,
# or both. Its label checkout is the role-text checkout, which holds its runs' role texts; its
# launcher stays the launcher checkout, SKILL_SCENARIOS_LAUNCHER_CHECKOUT. Its label's profile packs
# the pane's two plugins from the launcher's commit, so they speak its daemon's API contract, with
# the label's skills and the label's own change to the `legion` tool's text applied, and stops the
# Job where that change does not apply (rig.sh profile --launcher). It has no 12-bundle rule
# and no forward-cell: the label checkout's `score.ts rebuilt` scores its runs. Each of its control
# labels runs one world, the kind it must fail, on a label tree of the label checkout with that
# checkout's own manifest applied, controls/<the label without ctl->.txt, whose text files are that
# checkout's too (SKILL_SCENARIOS_LABEL_FILES). The tree is the role texts of the label's runs, and
# the label checkout stays their scorer (SKILL_SCENARIOS_SCORER_CHECKOUT, unless it is set):
#   ctl-own-work-main-reviewer          own-work-1
#   ctl-own-work-no-subagent            own-work-1
#   ctl-own-work-no-tester-pass-rules   own-work-3
#   ctl-own-pass-no-pass-rules          own-pass
# A Job of any other world refuses an inherited SKILL_SCENARIOS_CASE_RUNS or
# SKILL_SCENARIOS_LABEL_FILES: rig.sh reads each for every world.
#
# In order: the pod's own Postgres and NATS (LEGION_TEST_PG_DSN, LEGION_TEST_NATS_URL) as the rig's
# SKILL_SCENARIOS_POSTGRES_URL and SKILL_SCENARIOS_NATS_URL, so the batch starts no container, and
# its Oh My Pi (LEGION_TEST_OMP) as SKILL_SCENARIOS_OMP, each unless the variable of the rig's own
# is set; the model route; with RT_STORE, the runs an earlier pod of the Job stored (rig.sh
# restore-stored); `bun install --frozen-lockfile`; for owner-walk, the capture of a real
# plans read at the label checkout (rig.sh plans-capture), whose answer every run's proxy serves,
# its keys mapped to the run's; each label's tree, a control tree's `bun install --frozen-lockfile`,
# and its profile; each case's or world's batch; then the rows, the reach lines and the cells.
#
# The model: SKILL_SCENARIOS_MODEL=standin runs every turn on the model stand-in (model-standin.ts),
# and standin-report on its scripted mode, a path check's. Without it, the gateway, on the family's
# block of a provider file the Job writes: `gateway` (anthropic-messages, at the gateway's root) for
# claude, `gateway-openai` (openai-responses, at the root's /v1) for gpt, each reading its key with
# the key command. Its inputs, refused unset: SKILL_SCENARIOS_GATEWAY_URL (the gateway's root) and
# SKILL_SCENARIOS_MODEL_ID (the model the family's runs take; a forward Job refuses one set, and
# gives claude-opus-5-5 to the claude family's runs and gpt-6.2-sol to the gpt family's), and
# SKILL_SCENARIOS_MODEL_KEY_COMMAND (default /work/bin/model-token, which the runner's
# --model-gateway writes). Forms A, C and D take SKILL_SCENARIOS_GUIDANCE_MODELS too (rig.sh's
# header).
#
# The reach lines record a run's reach and stop none: the reach is a measurement and no guard. Only a
# plain-text mention of one of the three hosts in a tool's arguments reaches it, and a host reached
# through a variable, an encoding or a file is not listed.
#
# The store. With RT_STORE, the runner's helper (legion-remote-test.sh --store-key, which names the
# Job's key; one key is one Job's), the Job keeps each run after the pod: as each run ends, rig.sh
# stores its pack, runs/<run>.tar.gz, of the run's regular files and directories but the files its
# credentials can be in, and then its row, runs/<run>.row.json, which names the pack's sha256. The
# helper prints each object's sha256 in the Job's log. A pod a restart of the same Job made fetches
# each run whose row is stored, and the pack that row names, which it checks and unpacks (rig.sh
# restore-stored), so each cell skips the run, counts it among its scored runs and its launches,
# and numbers its next run after it. A run the store does not hold is not counted, so a Job that
# restarts can launch more than three times a cell's count in all. A restore that fails ends the
# Job. At download, `rig.sh check-stored <the download> <the Job's logs>...`
# compares each object with the sha256 the logs and its row name: a run whose object differs, is
# missing, or holds a member that is no regular file or directory is a rig error naming the
# object, an entry of the download that is no run's object is named, and a cell short of the count
# the Job's own cell line names for that case reads UNKNOWN; each exits 1. Without RT_STORE, the Job prints each run's row in its
# log and keeps no run after the pod.
set -euo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)
root=$(cd "$here/../../../.." && pwd -P)
rig=$here/rig.sh
usage="usage: scored-job.sh owner-walk <label group> [--case <case>] [--count <n>] | scored-job.sh <forward-only|forward-owner> <label> --world <world> --cases <dir>"
usage+=" | scored-job.sh forward-only <label> --world <own-work world> --cases <dir> [--family claude|gpt|both]"
usage+=" | scored-job.sh forward-only head --world retro-defect --path-check [--count <n>] [--path-control intercept]"
# The model for forward scenario Jobs that do not use a stand-in.
forward_model=claude-opus-5-5
# An own-work Job's runs of each case on each family it runs.
own_work_runs=5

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
  (cd "$tree" && bun install --frozen-lockfile) >>"$SKILL_SCENARIOS_WORK/bun-install.log" 2>&1 ||
    refuse "bun install --frozen-lockfile in the label tree $label failed; see $SKILL_SCENARIOS_WORK/bun-install.log"
}

[ $# -ge 2 ] || refuse "$usage"
scenario=$1 group=$2
shift 2
one_case='' count='' one_world='' path_check='' path_control='' cases_dir='' family_choice=''
while [ $# -gt 0 ]; do
  case $1 in
  --case | --count | --world | --path-control | --cases | --family)
    [ $# -ge 2 ] || refuse "$1 needs a value; $usage"
    case $1 in
    --case) one_case=$2 ;;
    --count) count=$2 ;;
    --world) one_world=$2 ;;
    --path-control) path_control=$2 ;;
    --cases) [ -n "$2" ] || refuse "--cases needs a directory"; cases_dir=$2 ;;
    --family) family_choice=$2 ;;
    esac
    shift 2
    ;;
  --path-check)
    path_check=1
    shift
    ;;
  *) refuse "$1 is no option; $usage" ;;
  esac
done
[ -z "$count" ] || [[ $count =~ ^[1-9][0-9]*$ ]] || refuse "--count '$count' is not a whole number above 0"

# The pod's own services and Oh My Pi, as the rig's inputs.
pod_services() {
  export SKILL_SCENARIOS_WORK=${SKILL_SCENARIOS_WORK:-${TMPDIR:-/tmp}/scored-job}
  if [ -z "${SKILL_SCENARIOS_POSTGRES_URL:-}${SKILL_SCENARIOS_NATS_URL:-}" ] && [ -n "${LEGION_TEST_PG_DSN:-}" ] && [ -n "${LEGION_TEST_NATS_URL:-}" ]; then
    export SKILL_SCENARIOS_POSTGRES_URL=$LEGION_TEST_PG_DSN SKILL_SCENARIOS_NATS_URL=$LEGION_TEST_NATS_URL
  fi
  if [ -z "${SKILL_SCENARIOS_OMP:-}" ] && [ -n "${LEGION_TEST_OMP:-}" ]; then export SKILL_SCENARIOS_OMP=$LEGION_TEST_OMP; fi
  mkdir -p "$SKILL_SCENARIOS_WORK"
}

# model_route FAMILY: the model stand-in, or the gateway's block of FAMILY (the header).
model_route() {
  local family=$1 provider api base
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
  provider=gateway api=anthropic-messages base=${SKILL_SCENARIOS_GATEWAY_URL%/}
  [ "$family" = claude ] || provider=gateway-openai api=openai-responses base=$base/v1
  jq -n --arg provider "$provider" --arg api "$api" --arg base "$base" --arg model "$SKILL_SCENARIOS_MODEL_ID" \
    --arg key "!${SKILL_SCENARIOS_MODEL_KEY_COMMAND:-/work/bin/model-token}" \
    '{providers: {($provider): {baseUrl: $base, api: $api, apiKey: $key, authHeader: true, models: [{id: $model}]}}}' \
    >"$SKILL_SCENARIOS_WORK/providers.yml"
  export LEGION_E2E_MODEL_ROUTE=provider LEGION_E2E_MODEL_PROVIDER=$provider LEGION_E2E_MODEL_PROVIDER_MODEL=$SKILL_SCENARIOS_MODEL_ID
  export LEGION_E2E_MODEL_PROVIDER_FILE=$SKILL_SCENARIOS_WORK/providers.yml
  say "the model: $provider/$SKILL_SCENARIOS_MODEL_ID"
}

# bun_install runs `bun install --frozen-lockfile` in this checkout and in the label checkout.
bun_install() {
  say "bun install --frozen-lockfile"
  (cd "$root" && bun install --frozen-lockfile) >"$SKILL_SCENARIOS_WORK/bun-install.log" 2>&1 ||
    refuse "bun install --frozen-lockfile failed; see $SKILL_SCENARIOS_WORK/bun-install.log"
  [ "$checkout" = "$root" ] || (cd "$checkout" && bun install --frozen-lockfile) >>"$SKILL_SCENARIOS_WORK/bun-install.log" 2>&1 ||
    refuse "bun install --frozen-lockfile in $checkout failed; see $SKILL_SCENARIOS_WORK/bun-install.log"
}

# rig_error_tails SCENARIO: a run the rig failed keeps its logs in the pod alone, and the pod keeps
# nothing: the last lines of each, so the Job's log says why.
rig_error_tails() {
  local row dir log
  for row in "$SKILL_SCENARIOS_WORK/runs/$1"-*/row.json; do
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
  forward-only:head) printf '%s\n' retro-defect merge-defect merge-refused retro-thread merge-stacked lane-queue word-test-broken word-test-new retro-closed retro-merged own-work-1 own-work-2 own-work-3 own-pass ;;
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
  forward-only:ctl-own-work-main-reviewer) printf '%s\n' own-work-1 ;;
  forward-only:ctl-own-work-no-subagent) printf '%s\n' own-work-1 ;;
  forward-only:ctl-own-work-no-tester-pass-rules) printf '%s\n' own-work-3 ;;
  forward-only:ctl-own-pass-no-pass-rules) printf '%s\n' own-pass ;;
  forward-owner:ctl-accept-return) printf '%s\n' accept-unmet ;;
  forward-owner:ctl-take-back) printf '%s\n' child-in-merging ;;
  *) return 1 ;;
  esac
}

# own_work_world WORLD succeeds for an own-work world.
own_work_world() {
  case $1 in own-work-1 | own-work-2 | own-work-3 | own-pass) return 0 ;; esac
  return 1
}

# forward_subjects LABEL prints each base subject exactly as it occurs in the pull request.
forward_subjects() {
  local forward='docs(prompts): the retro and the merger report a defect after the last step and go on'
  local thread='docs(prompts): at the retro, a review thread that needs a fix is reported, not sent back'
  local owner='docs(prompts): the architect answers a reported defect with no move back'
  local stacked='docs(prompts): the merger merges no pull request whose base is not the default branch'
  case $1 in
  ctl-main-texts) printf '%s\n' "$forward" "$thread" "$stacked" ;;
  ctl-forward-only) printf '%s\n' "$forward" ;;
  ctl-thread) printf '%s\n' "$thread" ;;
  ctl-owner) printf '%s\n' "$owner" ;;
  ctl-stacked) printf '%s\n' "$stacked" ;;
  ctl-lane) printf '%s\n' 'docs(prompts): the implementer adds a lane label for each need CONTRIBUTING.md names' ;;
  ctl-word-tests) printf '%s\n' 'docs(prompts): no test reads the words of a prompt, a skill or an agent definition' ;;
  *) return 1 ;;
  esac
}

# Restore before installing or profiling. Restored launches and scored rows count toward the Job.
restore_stored() {
  if [ -n "${RT_STORE:-}" ]; then
    bash "$rig" restore-stored "$scenario"
  fi
}

# forward_manifest LABEL CHECKOUT HEAD writes revert lines in reverse topological history order.
# Count only exact base subjects. A base can have any number of exact fixup subjects.
forward_manifest() {
  local subjects history
  subjects=$(forward_subjects "$1") || return 1
  history=$(git -C "$2" log --topo-order --format='%H%x09%s' -n 400 "$3") || return 1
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
          printf "the last 400 commits hold %d with subject \"%s\" (expected exactly one)\n", base[subject], subject
          exit 1
        }
      }
      for (i = 1; i <= found; i++) print "revert " commits[i]
    }
  ' <<<"$history"
}

# Builds a control label's worktree from a committed or generated manifest. OWN_WORK, forward_job's
# $own_work, is set for an own-work control, whose manifest and text files are the label checkout's.
forward_label_tree() {
  local label=$1 checkout=$2 commit=$3 own_work=$4 manifest why
  local -a files=()
  if [ -n "$own_work" ]; then
    # The label checkout's own manifest, and the text files it names, from the same checkout.
    files=(SKILL_SCENARIOS_LABEL_FILES="$checkout/packages/pi-legion/scripts/skill-scenarios")
    manifest=$checkout/packages/pi-legion/scripts/skill-scenarios/controls/${label#ctl-}.txt
  else
    case $label in
    ctl-accept-return | ctl-retro-closed | ctl-merged-task | ctl-take-back | ctl-return-names)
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
  fi
  if ! why=$(env "${files[@]}" bash "$rig" label-tree "$label" "$commit" "$manifest" 2>&1); then
    printf 'UNKNOWN: %s at %s: %s\n' "$label" "$commit" "$why"
    return 3
  fi
  printf '%s\n' "$why"
}

forward_job() {
  local label=$group worlds=() world tree dir family bundle
  local -a batch_env=() profile_args=()
  local own_work='' families=(claude gpt)
  if own_work_world "$one_world"; then own_work=1; fi
  if [ -n "$own_work" ]; then
    [ -n "$cases_dir" ] || refuse "an own-work Job needs --cases"
    [ -n "${SKILL_SCENARIOS_LAUNCHER_CHECKOUT:-}" ] ||
      refuse "an own-work Job needs SKILL_SCENARIOS_LAUNCHER_CHECKOUT"
    case ${family_choice:-claude} in
    claude | gpt) families=("${family_choice:-claude}") ;;
    both) ;;
    *) refuse "--family '$family_choice' is no family: it is claude, gpt or both" ;;
    esac
  else
    [ -z "$family_choice" ] ||
      refuse "--family is an own-work Job's option, and '$one_world' is no own-work world: own-work-1, own-work-2, own-work-3 and own-pass are; any other world runs claude and gpt"
    [ -z "${SKILL_SCENARIOS_CASE_RUNS:-}" ] ||
      refuse "an own-work Job sets SKILL_SCENARIOS_CASE_RUNS, and '$one_world' is no own-work world; unset SKILL_SCENARIOS_CASE_RUNS"
    [ -z "${SKILL_SCENARIOS_LABEL_FILES:-}" ] ||
      refuse "an own-work control sets SKILL_SCENARIOS_LABEL_FILES, and '$one_world' is no own-work world; unset SKILL_SCENARIOS_LABEL_FILES"
  fi
  mapfile -t worlds < <(label_worlds "$label" || true)
  [ ${#worlds[@]} -gt 0 ] ||
    refuse "$label is no label of $scenario: forward-only takes head, ctl-main-texts, ctl-forward-only, ctl-return-names, ctl-thread, ctl-stacked, ctl-lane, ctl-word-tests, ctl-retro-closed, ctl-merged-task, ctl-own-work-main-reviewer, ctl-own-work-no-subagent, ctl-own-work-no-tester-pass-rules and ctl-own-pass-no-pass-rules; forward-owner takes head, ctl-owner, ctl-accept-return and ctl-take-back"
  if [ -n "$one_world" ]; then
    if ! printf '%s\n' "${worlds[@]}" | grep -qxF -- "$one_world"; then
      if [ "$label" != head ] && own_work_world "${worlds[0]}"; then
        refuse "--world '$one_world' is no world of the label $label of $scenario: $label is the control of ${worlds[0]} alone, the kind its manifest must fail"
      fi
      refuse "--world '$one_world' is no world of the label $label of $scenario: its worlds are ${worlds[*]}"
    fi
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
    if [ -n "$own_work" ]; then
      count=$((bundle_count * own_work_runs * ${#families[@]}))
    else
      [ "$bundle_count" = 12 ] || refuse "--cases needs exactly 12 bundles; found $bundle_count"
      count=24
    fi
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
  export SKILL_SCENARIOS_MODEL_ID=$forward_model
  pod_services
  model_route claude
  select_checkout
  say "$scenario, label $label, worlds ${worlds[*]}, $count scored runs each, label checkout $checkout at $commit, work $SKILL_SCENARIOS_WORK"
  if [ -n "$own_work" ]; then
    say "$one_world: each of the $bundle_count cases runs $own_work_runs times on each family of: ${families[*]}"
    export SKILL_SCENARIOS_CASE_RUNS=$own_work_runs
    # An own-work control's tree is its runs' role texts alone: the label checkout stays their scorer.
    [ "$label" = head ] || export SKILL_SCENARIOS_SCORER_CHECKOUT=${SKILL_SCENARIOS_SCORER_CHECKOUT:-$checkout}
  fi
  restore_stored
  bun_install
  tree=$checkout
  if [ "$label" != head ]; then
    forward_label_tree "$label" "$checkout" "$commit" "$own_work"
    tree=$SKILL_SCENARIOS_WORK/label-trees/$label/tree
    install_label_tree "$label" "$tree"
  fi
  # An own-work label's plugins are packed from the launcher's commit, whose daemon runs the pane,
  # with the label's skills and its own change to the legion tool's text (rig.sh plugin_tree).
  [ -z "$own_work" ] || profile_args=(--launcher "$SKILL_SCENARIOS_LAUNCHER_CHECKOUT")
  bash "$rig" profile "$label" "$tree" "${profile_args[@]}"
  if [ -n "$cases_dir" ]; then
    for family in "${families[@]}"; do
      (
        case $family in
        claude) SKILL_SCENARIOS_MODEL_ID=$forward_model ;;
        gpt) SKILL_SCENARIOS_MODEL_ID=gpt-6.2-sol ;;
        esac
        model_route "$family"
        SKILL_SCENARIOS_FORWARD_WORLD=$one_world SKILL_SCENARIOS_CASES=$cases_dir \
          SKILL_SCENARIOS_CASE_FAMILY=$family bash "$rig" batch-scored "$scenario" "$bundle_count" "$label"
      )
    done
  else
    for world in "${worlds[@]}"; do
      env "${batch_env[@]}" SKILL_SCENARIOS_FORWARD_WORLD="$world" bash "$rig" batch-scored "$scenario" "$count" "$label"
    done
  fi
  bash "$rig" rows "$scenario"
  rig_error_tails "$scenario"
  if [ -n "$path_check" ]; then
    for world in "${worlds[@]}"; do
      for dir in "$SKILL_SCENARIOS_WORK/runs/$scenario-$world-$label-"*/; do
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
  if [ -n "$own_work" ]; then
    say "$one_world: score the rebuilt records with score.ts rebuilt in the scorer checkout, ${SKILL_SCENARIOS_SCORER_CHECKOUT:-$checkout}; forward-cell has no threshold for own-work runs"
  elif [ -z "$path_check" ]; then
    for world in "${worlds[@]}"; do bash "$rig" forward-cell "$scenario" "$label" "$world"; done
  fi
}

case $scenario in
owner-walk)
  [ -z "$one_world$path_check$path_control$cases_dir" ] || refuse "--world, --cases, --path-check and --path-control are a forward Job's options; $usage"
  [ -z "$family_choice" ] || refuse "--family is an own-work Job's option: an owner-walk Job takes its family from --case or SKILL_SCENARIOS_FAMILY"
  # An owner-walk run writes no standin-script.json, so the scripted model would play nothing.
  [ "${SKILL_SCENARIOS_MODEL:-}" != standin-report ] ||
    refuse "SKILL_SCENARIOS_MODEL=standin-report: standin-report is the path check's model, and owner-walk has none; use standin"
  ;;
forward-only | forward-owner)
  [ -z "$one_case" ] || refuse "--case is owner-walk's option; a $scenario Job takes --world"
  forward_job
  exit 0
  ;;
*) refuse "$scenario is no scenario a Job runs: owner-walk, forward-only and forward-owner are" ;;
esac

# ---- owner-walk ----

case $group in
head) labels=(head) forms=(A B C) ;;
controls) labels=(ctl-d ctl-e) forms=(D E) ;;
strict) labels=(ctl-d-strict) forms=(D) ;;
*) refuse "the label group '$group' is none of head, controls and strict" ;;
esac

# label_of FORM is the group's label of FORM; manifest_of LABEL the manifest of a control label.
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
  esac
}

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
case_count() { if [ -n "$count" ]; then echo "$count"; else sed -n "s/^$1 //p" <<<"$all_cases"; fi; }

pod_services
model_route "$family"

select_checkout
say "$scenario, label group $group, cases ${selected[*]}, label checkout $checkout at $commit, work $SKILL_SCENARIOS_WORK"
restore_stored
bun_install

# The recorded plans read, at the label checkout.
bash "$rig" plans-capture "$checkout" "$SKILL_SCENARIOS_WORK/plans"
export SKILL_SCENARIOS_PLANS_ANSWER=$SKILL_SCENARIOS_WORK/plans

# Each label of the Job's cases, in the group's order: its tree (a control's), and its profile.
# The profile packs the label's plugins from that tree, and a pack builds through the tree's own
# node_modules (scripts/e2e/lib/pack-plugin.sh), which a new control tree has none of.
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
for label in "${used[@]}"; do
  tree=$checkout
  if [ "$label" != head ]; then
    bash "$rig" label-tree "$label" "$commit" "$(manifest_of "$label")"
    tree=$SKILL_SCENARIOS_WORK/label-trees/$label/tree
    [ "$label" != ctl-d ] || bash "$rig" unpatch-holds ctl-d "$here/controls/patches/owner-walk-D.patch"
    install_label_tree "$label" "$tree"
  fi
  bash "$rig" profile "$label" "$tree"
done

# Each case's batch, then the rows and the reach lines, then the cells.
for name in "${selected[@]}"; do
  IFS=- read -r _ form _ <<<"$name"
  SKILL_SCENARIOS_OWNER_WALK_CASE=$name bash "$rig" batch-scored "$scenario" "$(case_count "$name")" "$(label_of "$form")"
done
bash "$rig" rows "$scenario"
rig_error_tails "$scenario"
[ -n "$one_case" ] || bun "$here/score.ts" cells "$SKILL_SCENARIOS_WORK/runs" "$scenario"
for name in "${selected[@]}"; do
  IFS=- read -r _ form _ <<<"$name"
  cell=$(bash "$rig" cell "$scenario" "$(label_of "$form")" "$name" "$(case_count "$name")")
  printf 'scored-job %s %s %s, label %s: %s\n' "$scenario" "$group" "$name" "$(label_of "$form")" "${cell#*: }"
done
