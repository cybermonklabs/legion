#!/usr/bin/env bash
# launch-final.sh <commit> <held-bundles.jsonl> --label <label> [--worlds W1,W2,...] [--dry-run]:
# the unscored smoke Jobs at <commit>, one per world of worlds.tsv (or of --worlds, a subset of it),
# one held case per world, each `job.sh <commit> <scenario> head <kind> --case <uri> --smoke
# --standin` on the MultiKueue manager. Each runs one plain stand-in run through all seven stages
# (scored-job.sh --smoke); no Job runs a real model or a scored cell. --label (a-z, 0-9) names the
# batch, so a second batch at the same commit lives beside the first.
#
# 1. $SKILL_TOOL_WORK/cases/<W>.txt takes the first held case by URI of the world's newest rows
#    (held-cases.ts), one line `<held uri>#<held generation>`. No case is padded or renamed. It
#    refuses an empty world, a held world worlds.tsv lacks and an unknown --worlds entry, and writes
#    no cases file of a world outside --worlds. held-<commit12>-<label>.tsv keeps the rows the cases
#    came from. Run live-check.sh on the same held list first: job.sh takes each URI without its
#    generation, so the Job reads the object's live generation.
# 2. Each Job, one job.sh at a time, then a check of its rendered manifest as the manager's server
#    dry run answered it: FW_COMMIT, FW_SCENARIO, FW_WORLD, FW_MODEL=standin, FW_SMOKE=1,
#    SKILL_SCENARIOS_TIMEOUT=600, no family selector, no gateway URL, audience, model or model id,
#    none of the gateway pod labels, backoffLimit 0, memory SKILL_TOOL_MEMORY, FW_CASES equal to
#    cases/<W>.txt, and `bash -n` of the container script. --dry-run: job.sh --dry-run (the
#    manager's server dry run; nothing is created), log dry-run-<commit12>-<label>.log. Without it:
#    the Jobs are created, each written to the batch file smoke-<commit12>-<label>.tsv (cell, job,
#    key) for collect-final.sh, which it refuses to overwrite; log create-<commit12>-<label>.log.
# Every file it writes is under $SKILL_TOOL_WORK. Exits 1 when a world's job.sh or manifest check
# failed, 2 on a usage, input or held-list error.
#
# Inputs (README.md, "Inputs"): SKILL_TOOL_WORK, SKILL_REBUILD_STAGING_PREFIX and every input job.sh
# takes for a stand-in Job, each checked before the first call.
set -uo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)
tool=launch-final.sh
# shellcheck source=lib.sh
. "$here/lib.sh"
usage="usage: launch-final.sh <commit> <held-bundles.jsonl> --label <label> [--worlds W1,W2,...] [--dry-run]"
[ $# -ge 4 ] || die "$usage"
C=$1 held_file=$2 dry='' label='' only=''
shift 2
while [ $# -gt 0 ]; do
  case $1 in
  --label)
    [ $# -ge 2 ] || die "$usage"
    label=$2 && shift 2
    ;;
  --worlds)
    [ $# -ge 2 ] || die "$usage"
    only=$2 && shift 2
    ;;
  --dry-run) dry=--dry-run && shift ;;
  *) die "$1 is no option; $usage" ;;
  esac
done
[[ $C =~ ^[0-9a-f]{40}$ ]] || die "the commit '$C' is no 40-hex commit"
[ -f "$held_file" ] || die "no held list $held_file"
[[ $label =~ ^[a-z0-9]+$ ]] || die "--label '$label' is no label of a-z and 0-9; $usage"
need_work
need_gs SKILL_REBUILD_STAGING_PREFIX
need_job_inputs standin
[ -z "${SKILL_SCENARIOS_MODEL_ID:-}" ] || die "a smoke takes no model; unset SKILL_SCENARIOS_MODEL_ID"
command -v bun >/dev/null || die "no bun on PATH: held-cases.ts runs under it"
c12=${C:0:12}
batch=$work/smoke-$c12-$label.tsv
log=$work/create-$c12-$label.log
[ -z "$dry" ] || log=$work/dry-run-$c12-$label.log
[ -n "$dry" ] || [ ! -e "$batch" ] || die "$batch exists: these Jobs were created already"

held_rows=$work/held-$c12-$label.tsv
bun "$here/held-cases.ts" "$held_file" >"$held_rows" || die "held-cases.ts refused $held_file"
mapfile -t all_worlds < <(cut -f1 "$here/worlds.tsv")
while IFS=$'\t' read -r w _; do
  printf '%s\n' "${all_worlds[@]}" | grep -qxF -- "$w" || die "the held list names world $w, which worlds.tsv lacks"
done <"$held_rows"
worlds=("${all_worlds[@]}")
if [ -n "$only" ]; then
  IFS=, read -r -a worlds <<<"$only"
  for w in "${worlds[@]}"; do
    printf '%s\n' "${all_worlds[@]}" | grep -qxF -- "$w" || die "--worlds names $w, which worlds.tsv lacks"
  done
fi
# The gateway pod labels a scored Job would carry, where the caller holds them: no smoke carries one.
gateway_names='[]'
[ -z "${SKILL_TOOL_GATEWAY_POD_LABELS:-}" ] || gateway_names=$(jq -c 'keys' <<<"$SKILL_TOOL_GATEWAY_POD_LABELS" 2>/dev/null) ||
  die "SKILL_TOOL_GATEWAY_POD_LABELS is no JSON object: ${SKILL_TOOL_GATEWAY_POD_LABELS}"
mkdir -p "$work/cases"
echo "batch $batch: worlds ${worlds[*]} at $C from $held_file" | tee -a "$log"
for w in "${worlds[@]}"; do
  mapfile -t lines < <(awk -F'\t' -v w="$w" '$1==w {print $3 "#" $4}' "$held_rows")
  n=${#lines[@]}
  [ "$n" -ge 1 ] || die "the held list holds no case of $w"
  printf '%s\n' "${lines[0]}" >"$work/cases/$w.txt"
  echo "cases/$w.txt: one held case selected from $n, ${lines[0]##*/}" | tee -a "$log"
done

[ -n "$dry" ] || printf 'cell\tjob\tkey\n' >"$batch"
failed=0
while read -r w scenario kind; do
  printf '%s\n' "${worlds[@]}" | grep -qxF -- "$w" || continue
  args=()
  while IFS= read -r line; do args+=(--case "${line%%#*}"); done <"$work/cases/$w.txt"
  echo "== $w $scenario $kind $(date -u +%FT%TZ)" | tee -a "$log"
  out=$("$here/job.sh" "$C" "$scenario" head "$kind" "${args[@]}" --smoke --standin $dry </dev/null 2>&1)
  rc=$?
  printf '%s\n' "$out" | grep -vE '^Warning: ' | cut -c1-400 | tee -a "$log"
  echo "$w job.sh rc=$rc" | tee -a "$log"
  [ "$rc" = 0 ] || {
    failed=$((failed + 1))
    continue
  }
  if [ -z "$dry" ]; then
    job=$(sed -n 's/^job //p' <<<"$out")
    key=$(grep -m1 '^store ' <<<"$out")
    key=${key#store "$SKILL_TOOL_STORE_PREFIX"}
    key=${key%/}
    printf '%s:head:%s\t%s\t%s\n' "$scenario" "$kind" "$job" "$key" >>"$batch"
  fi
  manifest=$(sed -n 's/^manifest //p' <<<"$out")
  f=${manifest%.yaml}.dry-run.json
  [ -n "$manifest" ] && [ -f "$f" ] || {
    echo "$w: no dry-run JSON found" | tee -a "$log"
    failed=$((failed + 1))
    continue
  }
  want=$(sed "s/#.*//; s#^$SKILL_REBUILD_STAGING_PREFIX#$(gs_path "$SKILL_REBUILD_STAGING_PREFIX")#" "$work/cases/$w.txt" | paste -sd' ')
  why=$(jq -r --arg c "$C" --arg s "$scenario" --arg k "$kind" --arg want "$want" --arg memory "$SKILL_TOOL_MEMORY" --argjson gw "$gateway_names" '
    .spec.template.spec.containers[0] as $x | ($x.env | map({(.name): (.value // "")}) | add) as $e | [
      (if $e.FW_COMMIT != $c then "FW_COMMIT" else empty end),
      (if $e.FW_SCENARIO != $s or $e.FW_WORLD != $k then "FW_SCENARIO/FW_WORLD" else empty end),
      (if $e.FW_MODEL != "standin" then "FW_MODEL" else empty end),
      (if $e.FW_SMOKE != "1" then "FW_SMOKE" else empty end),
      (if $e.SKILL_SCENARIOS_TIMEOUT != "600" then "SKILL_SCENARIOS_TIMEOUT" else empty end),
      (if $e.SKILL_SCENARIOS_CASE_FAMILY_ONLY != "" then "family" else empty end),
      (if ($e | has("SKILL_SCENARIOS_GATEWAY_URL") or has("SKILL_SCENARIOS_MODEL_ID") or has("FW_GATEWAY_AUDIENCE") or has("FW_GATEWAY_MODELS")) then "gateway or model env" else empty end),
      (if ([$gw[] as $n | .spec.template.metadata.labels | has($n)] | any) then "gateway pod label" else empty end),
      (if .spec.backoffLimit != 0 then "backoffLimit" else empty end),
      (if $x.resources.limits.memory != $memory then "memory" else empty end),
      (if $e.FW_CASES != $want then "FW_CASES" else empty end)] | join(", ")' "$f") || why="manifest JSON validation failed"
  jq -r '.spec.template.spec.containers[0].args[-1] // .spec.template.spec.containers[0].command[-1]' "$f" | bash -n 2>/dev/null || why="${why:+$why, }bash -n"
  if [ -n "$why" ]; then
    echo "$w manifest check FAILED ($f): $why" | tee -a "$log"
    failed=$((failed + 1))
  else
    echo "$w manifest check ok: unscored smoke, one held case, plain stand-in, timeout 600, no gateway, backoffLimit 0, $SKILL_TOOL_MEMORY, FW_CASES = cases/$w.txt, bash -n clean" | tee -a "$log"
  fi
done <"$here/worlds.tsv"
if [ -n "$dry" ]; then where="dry run: nothing created; log $log"; else where="log $log; batch $batch"; fi
echo "launch-final.sh: ${#worlds[@]} worlds, $failed failed; $where" | tee -a "$log"
[ "$failed" = 0 ]
