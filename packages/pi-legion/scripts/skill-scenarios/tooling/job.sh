#!/usr/bin/env bash
# job.sh: one Job of the skill-scenario rig's forward scenarios (scored-job.sh), for one exact
# commit, rendered from forward-job.yaml beside this script, checked with the server dry run of the
# MultiKueue manager, and created on that manager.
#
#   job.sh <commit> forward-only head retro-defect --path-check [--count <n>] [--path-control intercept]
#          [--apply <patch>] [--no-retry] [--dry-run]
#   job.sh <commit> <scenario> <label> <world> --case <held uri>... [--apply <patch> | --apply-object <uri>]
#          [--store-key <key>] [--family claude|gpt] [--standin [--smoke]] [--no-retry] [--dry-run]
#   job.sh <commit> script head <name> --script <file> [--apply <patch>] [--no-retry] [--dry-run]
#
# <commit>    the 40-hex commit the Job clones from https://github.com/cybermonklabs/legion.git and
#             runs; the Job refuses a checkout that is not at it
# <scenario>  forward-only or forward-owner (or script, below)
# <label>     scored-job.sh's label: head or ctl-<name>; scored-job.sh refuses one it does not take
# <world>     one world of the label (scored-job.sh's label_worlds): one Job per world
# --count     a path check's scripted runs, passed to scored-job.sh (its default 1). A case Job
#             takes no count: scored-job.sh --cases runs 2c runs of its c bundles (c with --family,
#             1 with --smoke).
# --path-check  SKILL_SCENARIOS_MODEL=standin-report and scored-job.sh --path-check (label head);
#             --path-control intercept adds the path check's control
# --case      a held case bundle (stage-world.sh, submit-hold.sh), an object under
#             SKILL_REBUILD_STAGING_PREFIX; repeat it for each case of the cell. The Job downloads
#             each into its cases directory and runs scored-job.sh --cases, which runs each case
#             once on each model family. A repeated object or file name refuses.
# --apply     a control's change of the head, at most 48 KiB: the Job applies it with `git apply`
#             to its clone and commits it there before anything builds, so a control needs no
#             pushed branch. --apply-object names such a patch staged under
#             SKILL_REBUILD_STAGING_PREFIX, for one too large for --apply.
# --script    a check that is no scored run (count-control-baseline.sh, say), run with bash from the
#             clone's root after the Job's services are up, in place of scored-job.sh
# --family    claude or gpt, on a case Job alone: that family's half of the cell
#             (SKILL_SCENARIOS_CASE_FAMILY_ONLY), so a cell runs as two Jobs on one store key. The
#             rig numbers each family's runs in slots of its own, so the halves never write one
#             object. With --family, --store-key takes a key that holds nothing yet.
# --store-key the key of an earlier Job of the same cell, in place of a new one: the Job restores
#             each run the key holds (scored-job.sh with RT_STORE, rig.sh restore-stored) and
#             launches only the runs the cell lacks. It refuses a key whose commit, scenario, label,
#             world and options are not this Job's, and, without --family, a key holding nothing.
# --standin   on a case Job alone: every turn runs on the plain model stand-in
#             (SKILL_SCENARIOS_MODEL=standin). Its manifest names no gateway URL, audience, model and
#             no gateway pod label, the Job writes no key command, and its runs end at a 600 s bound.
# --smoke     one held case and --standin, with no --family or --store-key: scored-job.sh --smoke,
#             one unscored stand-in run whose smoke.json the store keeps under smoke/, never a row
#             or a cell decision. backoffLimit 0: a failed stage is that smoke's failure, kept once.
# --no-retry  backoffLimit 0, for a Job that must exit non-zero (a fault control).
# --class, --memory  this one Job's compute class and memory, in place of SKILL_TOOL_CLASS and
#             SKILL_TOOL_MEMORY (a path check's native class and its larger memory, say); each is
#             checked as the input it replaces.
# --dry-run   render and run the server dry run alone; create nothing.
#
# Every deployment value is an input (README.md, "Inputs"), checked before any network call or
# write: SKILL_TOOL_MANAGER_KUBECONFIG, SKILL_TOOL_NAMESPACE, SKILL_TOOL_IMAGE, SKILL_TOOL_CLASS,
# SKILL_TOOL_RUNTIME_CLASS, SKILL_TOOL_MEMORY, SKILL_TOOL_CPU_LIMIT, SKILL_TOOL_EPHEMERAL_STORAGE,
# SKILL_TOOL_SCRATCH_CLASS, SKILL_TOOL_SCRATCH_SIZE, SKILL_TOOL_DEADLINE_MAX, SKILL_TOOL_PG_BOUND,
# SKILL_TOOL_SESSION_LABEL, SKILL_TOOL_JOB_LABELS, SKILL_TOOL_JOB_ANNOTATIONS,
# SKILL_TOOL_POD_LABELS, SKILL_TOOL_POD_ANNOTATIONS, SKILL_TOOL_STORE_PREFIX, SKILL_TOOL_WORK and the
# submitting session's OMP_SESSION_ID; SKILL_REBUILD_STAGING_PREFIX for --case and --apply-object;
# and, for a case Job without --standin, SKILL_TOOL_GATEWAY_URL, SKILL_TOOL_GATEWAY_AUDIENCE and
# SKILL_TOOL_GATEWAY_POD_LABELS.
#
# It prints `manifest <file>`, the dry run's answer, then `job <name>` and `store <prefix><key>/`,
# one key per Job unless --store-key. The manifest and the dry run's JSON stay under
# $SKILL_TOOL_WORK/jobs (jobs/dry-runs for --dry-run). The manifest holds no credential: the Job
# reads each token from its pod's metadata server when it needs it.
set -euo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)
tool=job.sh
# shellcheck source=lib.sh
. "$here/lib.sh"
template=$here/forward-job.yaml
usage="usage: job.sh <commit> forward-only head retro-defect --path-check [--count <n>] [--path-control intercept] [--apply <patch>] [--class <class>] [--memory <size>] [--no-retry] [--dry-run]
       job.sh <commit> <scenario> <label> <world> --case <held uri>... [--apply <patch> | --apply-object <uri>] [--store-key <key>] [--family claude|gpt] [--standin [--smoke]] [--class <class>] [--memory <size>] [--no-retry] [--dry-run]
       job.sh <commit> script head <name> --script <file> [--apply <patch>] [--class <class>] [--memory <size>] [--no-retry] [--dry-run]"

[ $# -ge 4 ] || die "$usage"
commit=$1 scenario=$2 label=$3 world=$4
shift 4
count='' path_check='' path_control='' dry_only='' apply='' script='' apply_object='' store_key='' family='' backoff=6 standin='' smoke='' class_opt='' memory_opt=''
cases=()
while [ $# -gt 0 ]; do
  case $1 in
  --count | --path-control | --apply | --script | --case | --apply-object | --store-key | --family | --class | --memory)
    [ $# -ge 2 ] || die "$1 needs a value; $usage"
    case $1 in
    --count) count=$2 ;;
    --path-control) path_control=$2 ;;
    --apply) apply=$2 ;;
    --script) script=$2 ;;
    --case) cases+=("$2") ;;
    --apply-object) apply_object=$2 ;;
    --store-key) store_key=$2 ;;
    --family) family=$2 ;;
    --class) class_opt=$2 ;;
    --memory) memory_opt=$2 ;;
    esac
    shift 2
    ;;
  --path-check) path_check=1 && shift ;;
  --dry-run) dry_only=1 && shift ;;
  --no-retry) backoff=0 && shift ;;
  --standin) standin=1 && shift ;;
  --smoke) smoke=1 && shift ;;
  *) die "$1 is no option; $usage" ;;
  esac
done
# Explicit per-Job resource overrides retain the submitter's positional command interface.
[ -z "$class_opt" ] || export SKILL_TOOL_CLASS=$class_opt
[ -z "$memory_opt" ] || export SKILL_TOOL_MEMORY=$memory_opt

# The arguments first: none of these checks reads anything outside this process.
[[ $commit =~ ^[0-9a-f]{40}$ ]] || die "the commit '$commit' is no 40-hex commit"
case $scenario in
forward-only | forward-owner) [[ $label =~ ^(head|ctl-[a-z][a-z-]*)$ ]] || die "'$label' is no label name" ;;
script) [ "$label" = head ] || die "the scenario script takes the label head" ;;
*) die "'$scenario' is no scenario of this runner" ;;
esac
[[ $world =~ ^[a-z][a-z-]*$ ]] || die "the world '$world' is no world name"
if [ -n "$smoke" ]; then
  [ -n "$standin" ] || die "--smoke refuses a real model; give --standin"
  [ -z "${SKILL_SCENARIOS_MODEL_ID:-}" ] ||
    die "--smoke refuses selected model $SKILL_SCENARIOS_MODEL_ID; unset SKILL_SCENARIOS_MODEL_ID"
  [ ${#cases[@]} = 1 ] || die "--smoke needs exactly one held --case; found ${#cases[@]}"
  [ -z "$family$store_key" ] || die "--smoke takes no --family or --store-key"
  backoff=0
fi
[ -z "$count" ] || [[ $count =~ ^[1-9][0-9]{0,2}$ ]] || die "--count '$count' is no whole number from 1 to 999"
case $path_control in '' | intercept) ;; *) die "--path-control '$path_control' is no control: it is intercept" ;; esac
[ -z "$path_control" ] || [ -n "$path_check" ] || die "--path-control is a control of the path check: give --path-check too"
[ -z "$path_check" ] || [ "$label" = head ] || die "--path-check runs at the label head"
[ -z "$script" ] || [ "$scenario" = script ] || die "--script goes with the scenario script; $usage"
[ "$scenario" != script ] || [ -n "$script" ] || die "the scenario script needs --script; $usage"
[ "$scenario" = script ] || [ ${#cases[@]} -gt 0 ] || [ -n "$path_check" ] || die "a forward Job needs --case or --path-check; $usage"
[ ${#cases[@]} = 0 ] || [ -z "$count$path_check$path_control$script" ] || die "--case takes no --count, path check or script"
case $family in '' | claude | gpt) ;; *) die "--family '$family' is no family: it is claude or gpt" ;; esac
[ -z "$family" ] || [ ${#cases[@]} -gt 0 ] || die "--family selects a half of a --case Job: give --case"
[ -z "$standin" ] || [ ${#cases[@]} -gt 0 ] || die "--standin runs a --case Job on the model stand-in: give --case"
[ -z "$apply" ] || [ -z "$apply_object" ] || die "--apply and --apply-object are one patch: give one"
[ -z "$store_key" ] || [[ $store_key =~ ^[0-9]{8}t[0-9]{6}z-(.+)-[0-9a-f]{6}$ ]] || die "--store-key '$store_key' is no store key"
[ -f "$template" ] || die "no template $template"

# The mode: a case Job without --standin runs on the gateway; every other Job reads no gateway.
mode=standin
[ ${#cases[@]} = 0 ] || [ -n "$standin" ] || mode=scored
need_job_inputs "$mode"
need_work
[ ${#cases[@]} = 0 ] && [ -z "$apply_object" ] || need_gs SKILL_REBUILD_STAGING_PREFIX

# --apply <patch>: decoded, applied and committed in the Job's clone; it prints the patch's sha256
# and numstat before it runs anything.
apply_b64=''
if [ -n "$apply" ]; then
  [ -s "$apply" ] || die "--apply '$apply' is no patch file"
  apply_b64=$(base64 -w0 <"$apply")
  [ ${#apply_b64} -le 65536 ] || die "--apply '$apply' is over 48 KiB; stage it and give --apply-object"
fi
script_b64=''
if [ -n "$script" ]; then
  [ -s "$script" ] || die "--script '$script' is no file"
  script_b64=$(base64 -w0 <"$script")
  [ ${#script_b64} -le 65536 ] || die "--script '$script' is over 48 KiB"
fi
# --case and --apply-object name objects under SKILL_REBUILD_STAGING_PREFIX, the prefix each Job's
# account reads; the Job reads them from that one bucket.
in_object() {
  [[ $1 == "$SKILL_REBUILD_STAGING_PREFIX"?* ]] && [[ $1 =~ ^gs://[a-z0-9._-]+/[A-Za-z0-9._/-]+$ ]] && [[ $1 != *..* ]] ||
    die "'$1' is no object under SKILL_REBUILD_STAGING_PREFIX ($SKILL_REBUILD_STAGING_PREFIX)"
  gs_path "$1"
}
input_bucket=''
[ -z "${SKILL_REBUILD_STAGING_PREFIX:-}" ] || input_bucket=$(gs_bucket "$SKILL_REBUILD_STAGING_PREFIX")
apply_name=''
[ -z "$apply_object" ] || apply_name=$(in_object "$apply_object")
case_names=''
declare -A case_objects=() case_files=()
for c in "${cases[@]}"; do
  n=$(in_object "$c")
  [[ $n == *.json ]] || die "--case '$c' is no .json bundle"
  [ -z "${case_objects[$n]:-}" ] || die "--case repeats $c"
  [ -z "${case_files[${n##*/}]:-}" ] || die "--case repeats filename ${n##*/}"
  case_objects[$n]=1 case_files[${n##*/}]=1
  case_names+=${case_names:+ }$n
done

# One Job is bounded: at most three launches a run (rig.sh batch_scored_cell), each at most
# SKILL_SCENARIOS_TIMEOUT (rig.sh's 1500 s, or 600 s on the plain stand-in), and an hour of clone,
# installs and builds, never above SKILL_TOOL_DEADLINE_MAX. A path check plays --count scripted
# runs (1 by default); a case cell runs 2c (c with --family, 1 with --smoke); a script runs once.
runs=1
[ ${#cases[@]} = 0 ] || runs=$((2 * ${#cases[@]}))
[ -z "$family" ] || runs=${#cases[@]}
[ -z "$smoke" ] || runs=1
if [ -n "$path_check" ]; then
  count=${count:-1}
  runs=$count
fi
run_bound=1500
[ -z "$standin" ] || run_bound=600
deadline=$((3600 + 3 * runs * run_bound))
if [ "$deadline" -gt "$SKILL_TOOL_DEADLINE_MAX" ]; then
  echo "deadline $deadline s is over SKILL_TOOL_DEADLINE_MAX; the Job takes $SKILL_TOOL_DEADLINE_MAX s"
  deadline=$SKILL_TOOL_DEADLINE_MAX
fi

# The test database's bound, in bytes (forward-job.yaml's sampler).
case $SKILL_TOOL_PG_BOUND in
*Gi) pg_bound=$((${SKILL_TOOL_PG_BOUND%Gi} * 1073741824)) ;;
*Mi) pg_bound=$((${SKILL_TOOL_PG_BOUND%Mi} * 1048576)) ;;
esac

# yaml_map JSON INDENT EMPTY: the object's entries as YAML lines, each line after the first at
# INDENT (the placeholder's own line sets the first), or EMPTY for an empty object. Each name is a
# checked label or annotation name and each value a JSON string, so no input reaches YAML syntax.
yaml_map() {
  local lines
  lines=$(jq -r --arg pad "$2" 'to_entries | map("\(.key): \(.value | tojson)") | join("\n" + $pad)' <<<"$1")
  printf '%s' "${lines:-$3}"
}
quoted() { jq -rn --arg v "$1" '$v|tojson'; }

model=''
# A path check and a script play the stand-in's scripted mode and read no gateway.
[ -z "$path_check$script" ] || model=standin-report
gateway_labels='# no gateway pod labels: this Job reads no gateway'
gateway_env='# no SKILL_SCENARIOS_GATEWAY_URL, FW_GATEWAY_AUDIENCE or FW_GATEWAY_MODELS: this Job reads no gateway'
timeout_env='# no SKILL_SCENARIOS_TIMEOUT: rig.sh takes its default of 1500 s for a run'
if [ "$mode" = scored ]; then
  # The models of the families scored-job.sh runs a case Job on: it gives the claude family
  # claude-opus-5-5 and the gpt family gpt-6.2-sol. The Job checks that the gateway lists each.
  gateway_models='claude-opus-5-5 gpt-6.2-sol'
  case $family in claude) gateway_models=claude-opus-5-5 ;; gpt) gateway_models=gpt-6.2-sol ;; esac
  gateway_labels=$(yaml_map "$SKILL_TOOL_GATEWAY_POD_LABELS" '        ' '# no gateway pod labels')
  gateway_env="- {name: SKILL_SCENARIOS_GATEWAY_URL, value: $(quoted "${SKILL_TOOL_GATEWAY_URL%/}")}
        - {name: FW_GATEWAY_AUDIENCE, value: $(quoted "$SKILL_TOOL_GATEWAY_AUDIENCE")}
        - {name: FW_GATEWAY_MODELS, value: $(quoted "$gateway_models")}"
elif [ -n "$standin" ]; then
  model=standin
  timeout_env="- {name: SKILL_SCENARIOS_TIMEOUT, value: \"$run_bound\"}"
fi
runtime_line="runtimeClassName: $SKILL_TOOL_RUNTIME_CLASS"
[ "$SKILL_TOOL_RUNTIME_CLASS" != none ] || runtime_line='# no runtimeClassName: SKILL_TOOL_RUNTIME_CLASS is none'

store_bucket=$(gs_bucket "$SKILL_TOOL_STORE_PREFIX")
store_path=$(gs_path "$SKILL_TOOL_STORE_PREFIX")
middle=${commit:0:12}-$scenario-$label-$world${count:+-n$count}${path_check:+-path}${path_control:+-$path_control}${apply:+-apply}${apply_object:+-apply}${case_names:+-cases${#cases[@]}}${standin:+-standin}${smoke:+-smoke}
stamp=$(date -u +%Y%m%dt%H%M%Sz)
if [ -n "$store_key" ]; then
  # --store-key: the key of an earlier Job of this same cell. Its middle must be this Job's, and,
  # unless this is one family's half, it must hold an object to resume.
  [[ $store_key =~ ^[0-9]{8}t[0-9]{6}z-(.+)-[0-9a-f]{6}$ ]]
  [ "${BASH_REMATCH[1]}" = "$middle" ] || die "--store-key '$store_key' is the key of '${BASH_REMATCH[1]}', not of this Job's '$middle'"
  held=$(gcs -f "$storage_api/storage/v1/b/$store_bucket/o?prefix=$(uri "$store_path$store_key/")&maxResults=1&fields=items(name)" |
    jq -r '.items // [] | length') || die "the list of $SKILL_TOOL_STORE_PREFIX$store_key/ failed"
  [ "$held" -gt 0 ] || [ -n "$family" ] || die "--store-key '$store_key' holds no object: there is nothing to resume"
  key=$store_key
  echo "store key $key reused: it holds objects, which the Job restores${family:+ (the $family half)}"
else
  key=$stamp-$middle-$(od -An -N3 -tx1 /dev/urandom | tr -d ' \n')
fi

dir=$work/jobs
[ -z "$dry_only" ] || dir=$work/jobs/dry-runs
mkdir -p "$dir"
# A resumed key keeps each Job's manifest apart: the first Job's file is never overwritten.
out=$dir/$key${family:+.$family}${store_key:+.resumed-$stamp}.yaml
manifest=$(<"$template")
for pair in "NAMESPACE=$SKILL_TOOL_NAMESPACE" "SESSION_LABEL=$SKILL_TOOL_SESSION_LABEL" "SESSION=$session" \
  "JOB_LABELS=$(yaml_map "$SKILL_TOOL_JOB_LABELS" '    ' '# no deployment Job labels')" \
  "JOB_ANNOTATIONS=$(yaml_map "$SKILL_TOOL_JOB_ANNOTATIONS" '    ' '{}  # no deployment Job annotations')" \
  "POD_LABELS=$(yaml_map "$SKILL_TOOL_POD_LABELS" '        ' '# no deployment pod labels')" \
  "POD_ANNOTATIONS=$(yaml_map "$SKILL_TOOL_POD_ANNOTATIONS" '        ' '{}  # no deployment pod annotations')" \
  "GATEWAY_LABELS=$gateway_labels" "GATEWAY_ENV=$gateway_env" "TIMEOUT_ENV=$timeout_env" \
  "DEADLINE=$deadline" "BACKOFF=$backoff" "RUNTIME=$runtime_line" "CLASS=$SKILL_TOOL_CLASS" \
  "SCRATCH_CLASS=$SKILL_TOOL_SCRATCH_CLASS" "SCRATCH_SIZE=$SKILL_TOOL_SCRATCH_SIZE" "IMAGE=$SKILL_TOOL_IMAGE" \
  "MEMORY=$SKILL_TOOL_MEMORY" "CPU=$SKILL_TOOL_CPU_LIMIT" "EPHEMERAL=$SKILL_TOOL_EPHEMERAL_STORAGE" \
  "COMMIT=$commit" "SCENARIO=$scenario" "LABEL=$label" "WORLD=$world" "COUNT=$count" \
  "PATH_CHECK=$path_check" "PATH_CONTROL=$path_control" "MODEL=$model" "SMOKE=$smoke" "FAMILY=$family" \
  "APPLY=$apply_b64" "APPLY_OBJECT=$apply_name" "CASES=$case_names" "SCRIPT=$script_b64" \
  "STORE_KEY=$key" "STORE_BUCKET=$store_bucket" "STORE_PREFIX=$store_path" "INPUT_BUCKET=$input_bucket" \
  "PG_BOUND=$pg_bound"; do
  manifest=${manifest//"@@${pair%%=*}@@"/"${pair#*=}"}
done
[[ $manifest != *@@* ]] || die "the template holds a placeholder job.sh does not fill: $(grep -o '@@[A-Z_]*@@' <<<"$manifest" | sort -u | paste -sd' ')"
printf '%s\n' "$manifest" >"$out"
echo "manifest $out"

# The manager's server dry run applies the manager's admission policies and creates nothing.
mgr() { KUBECONFIG=$SKILL_TOOL_MANAGER_KUBECONFIG kubectl -n "$SKILL_TOOL_NAMESPACE" "$@"; }
dry=${out%.yaml}.dry-run.json
mgr create --dry-run=server -f "$out" -o json >"$dry" || die "the server dry run refused $out (the error above names the policy)"
jq -r '"dry run: admitted as \(.metadata.name); ttlSecondsAfterFinished \(.spec.ttlSecondsAfterFinished), activeDeadlineSeconds \(.spec.activeDeadlineSeconds), queue \(.metadata.labels["kueue.x-k8s.io/queue-name"] // "none"), suspend \(.spec.suspend), pod labels \(.spec.template.metadata.labels | tojson), resources \(.spec.template.spec.containers[0].resources | tojson)"' "$dry"
[ -z "$dry_only" ] || exit 0
created=$(mgr create -f "$out" -o json) || die "the create of $out failed"
name=$(jq -r '.metadata.name // empty' <<<"$created")
[ -n "$name" ] || die "the create of $out answered no Job name"
echo "job $name"
echo "store $SKILL_TOOL_STORE_PREFIX$key/"
[ -z "$family" ] || echo "family $family"
