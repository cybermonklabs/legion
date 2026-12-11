#!/usr/bin/env bash
# run-cell.sh: one scored cell: the c held bundles of one world's c verified case files, at one
# label, as two Jobs on one store key (job.sh --case for each held bundle with --family claude, then
# the same with --family gpt and the first Job's key in --store-key), read back with
# forward-collect.sh, then decided over the whole key with the rig checkout's
# `score.ts forward-cell`. Each half alone reads UNKNOWN short of 2c runs.
#
#   run-cell.sh <commit> <forward-only|forward-owner> <label> <world id> <kind> [--store-key <key>]
#
# <world id> is the case catalog's world (W1 ... W16) and <kind> scored-job.sh's world name for it
# (worlds.tsv). The cell's c cases are the ids the world's verified source case files declare
# ($SKILL_TOOL_WORK/sources/<world id>/*.json), each once: c is the number of those ids, never the
# number of held bundles. Before any upload, Job or batch file, the held bundles (stage-world.sh
# list) must be exactly those ids, one each (a held URI's basename is its case id), and each must be
# the live copy the held list records for its case, staged from the source file as it stands now (its
# recorded source sha256): a failed list, a missing, extra, duplicate or stale hold, or a source file
# with no valid id refuses with exit 2.
#
# A control label's cell (ctl-<name>) ends with its result under
# $SKILL_TOOL_WORK/cells/<commit>/<world id>/<label>.json: the commit, scenario, world, kind, c, the
# store key, the collection's exit status and the directory of its checked runs. A head cell starts
# only when that directory holds at least one control result of this same commit, scenario, world
# and kind, and every one of them is complete and lets the head start: its collection exited 0, it
# counted the same c, and `score.ts forward-cell` over its checked runs, read again now (so a rescore
# with readings counts), ends `head Job of <kind>: may start`. A missing result, an incomplete or
# pending one, a control that passed or did not bite by its cause, and a result of another commit
# or world each refuse before any write. The counts, thresholds and precedence are score.ts's own.
#
# It refuses to start while $SKILL_TOOL_WORK/STOP exists. It publishes the held list to the Dispatch
# issue SKILL_TOOL_DISPATCH_ISSUE before the cell, and refuses when that fails. It writes
# batch-<label>-<world id>.tsv and collect-<label>-<world id>.out in $SKILL_TOOL_WORK, and prints
# the Jobs, their store key, the collection's exit status and the cell's lines. A key job.sh prints
# that is not one path segment of [A-Za-z0-9_.-] other than . and .. (lib.sh, need_segment) refuses
# with exit 2 before the batch file holds it. With --store-key, both halves resume that earlier key
# of the same cell (job.sh --store-key), and its files take the suffix -resumed-<time>. It exits
# with the collection's status.
#
# Inputs (README.md, "Inputs"): SKILL_TOOL_WORK, SKILL_TOOL_RIG_CHECKOUT (the rig at <commit>, with
# its node_modules), SKILL_TOOL_HELD_PREFIX, SKILL_REBUILD_STAGING_PREFIX,
# SKILL_TOOL_DISPATCH_ISSUE, every input job.sh takes for a scored Job, and every input
# forward-collect.sh takes; each checked before the first call.
set -uo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd -P)
tool=run-cell
# shellcheck source=lib.sh
. "$here/lib.sh"
[ $# = 5 ] || { [ $# = 7 ] && [ "$6" = --store-key ]; } || die "usage: run-cell.sh <commit> <scenario> <label> <world id> <kind> [--store-key <key>]"
commit=$1 scenario=$2 label=$3 wid=$4 kind=$5 store_key=${7:-}
[[ $commit =~ ^[0-9a-f]{40}$ ]] || die "the commit '$commit' is no 40-hex commit"
case $scenario in forward-only | forward-owner) ;; *) die "'$scenario' is no forward scenario" ;; esac
[[ $label =~ ^(head|ctl-[a-z][a-z-]*)$ ]] || die "'$label' is no label name"
[[ $wid =~ ^W[0-9]+$ ]] || die "the world id '$wid' is no world of the case catalog"
[[ $kind =~ ^[a-z][a-z-]*$ ]] || die "the kind '$kind' is no world name"
need_work
[ ! -e "$work/STOP" ] || die "$work/STOP exists: the round is stopped ($(head -1 "$work/STOP"))"
need_dir SKILL_TOOL_RIG_CHECKOUT
rig_dir=$(cd "$SKILL_TOOL_RIG_CHECKOUT" && pwd -P)
score=$rig_dir/packages/pi-legion/scripts/skill-scenarios/score.ts
[ -f "$score" ] && [ -f "$rig_dir/packages/pi-legion/scripts/skill-scenarios/rig.sh" ] ||
  die "SKILL_TOOL_RIG_CHECKOUT ($rig_dir) holds no packages/pi-legion/scripts/skill-scenarios/rig.sh and score.ts"
need_gs SKILL_TOOL_HELD_PREFIX
need_gs SKILL_REBUILD_STAGING_PREFIX
need_match SKILL_TOOL_DISPATCH_ISSUE '^[A-Z][A-Z0-9]*-[0-9]+$' "Dispatch issue key"
command -v dispatch >/dev/null || die "no dispatch command on PATH: the held list's publication needs it"
command -v bun >/dev/null || die "no bun on PATH: held-cases.ts and the rig checkout's score.ts run under it"
need_job_inputs scored
need_collect_inputs
need_file SKILL_TOOL_WORKER_KUBECONFIG

# The denominator: the verified source files' case ids, each once.
cases_dir=$work/sources/$wid
[ -d "$cases_dir" ] || die "no verified case directory $cases_dir"
ids=()
declare -A source_sha=()
for f in "$cases_dir"/*.json; do
  [ -f "$f" ] || die "$cases_dir holds no case file"
  id=$(jq -er '.id | select(type == "string" and test("^[A-Za-z0-9][A-Za-z0-9._-]*$"))' "$f" 2>/dev/null) ||
    die "$f is unreadable or declares no valid case id"
  [ -z "${source_sha[$id]:-}" ] || die "$cases_dir declares case ids more than once: $id"
  sum=$(sha256sum <"$f")
  source_sha[$id]=${sum%% *}
  ids+=("$id")
done
c=${#ids[@]}

# The head's gate, read before anything leaves this process.
cells=$work/cells/$commit/$wid
if [ "$label" = head ]; then
  records=()
  for r in "$cells"/ctl-*.json; do [ -f "$r" ] && records+=("$r"); done
  [ ${#records[@]} -gt 0 ] ||
    die "no control result of $wid ($kind) at $commit in $cells: run its control cells first (run-cell.sh $commit $scenario ctl-<name> $wid $kind)"
  for r in "${records[@]}"; do
    ctl=$(basename -- "$r" .json)
    jq -e --arg c "$commit" --arg s "$scenario" --arg w "$wid" --arg k "$kind" --arg l "$ctl" \
      '.commit == $c and .scenario == $s and .world == $w and .kind == $k and .label == $l' "$r" >/dev/null 2>&1 ||
      die "$r is no control result of $ctl for $scenario $wid ($kind) at $commit: it opens no head cell"
    [ "$(jq -r .cases "$r")" = "$c" ] || die "the control $ctl ran $(jq -r .cases "$r") cases, and $wid declares $c"
    [ "$(jq -r .collect_exit "$r")" = 0 ] ||
      die "the collection of the control $ctl exited $(jq -r .collect_exit "$r"): its result is incomplete, and the head does not start"
    checked=$(jq -r .checked "$r")
    [ -d "$checked" ] || die "the checked runs of the control $ctl ($checked) are gone"
    decision=$(bun "$score" forward-cell "$checked" "$scenario" "$ctl" "$kind" "$c" 2>&1) ||
      die "score.ts forward-cell could not decide the control $ctl: $(tail -n 1 <<<"$decision")"
    sed "s/^/control $ctl: /" <<<"$decision"
    [ "$(tail -n 1 <<<"$decision")" = "head Job of $kind: may start" ] ||
      die "the control $ctl of $wid at $commit does not let the head start: $(grep -E '^(UNKNOWN|PENDING|CONTROL)' <<<"$decision" | tail -n 1)"
  done
fi

# The held bundles: exactly the source ids, each the live copy the held list records.
held_prefix=$SKILL_TOOL_HELD_PREFIX$wid/
hbucket=$(gs_bucket "$held_prefix")
items=$(gcs_items "$hbucket" "$(gs_path "$held_prefix")") || die "the held list of $wid failed"
listed=$(jq -r --arg b "$hbucket" '"gs://\($b)/\(.name)"' <<<"$items" | LC_ALL=C sort) ||
  die "the held list of $wid failed"
held=() held_ids=()
while IFS= read -r h; do
  [ -n "$h" ] || continue
  [[ $h == "$SKILL_TOOL_HELD_PREFIX$wid/"* ]] && [[ ${h#"$SKILL_TOOL_HELD_PREFIX$wid/"} =~ ^([A-Za-z0-9][A-Za-z0-9._-]*)\.json$ ]] ||
    die "$wid's held list names $h, which is no held bundle of $wid"
  held+=("$h")
  held_ids+=("${BASH_REMATCH[1]}")
done <<<"$listed"
want=$(printf '%s\n' "${ids[@]}" | LC_ALL=C sort)
have=$(printf '%s\n' "${held_ids[@]}" | sed '/^$/d' | LC_ALL=C sort)
twice=$(uniq -d <<<"$have" | sed '/^$/d' | paste -sd' ')
[ -z "$twice" ] || die "$wid holds case ids more than once: $twice"
missing=$(LC_ALL=C comm -23 <(printf '%s\n' "$want") <(printf '%s\n' "$have") | sed '/^$/d' | paste -sd' ')
extra=$(LC_ALL=C comm -13 <(printf '%s\n' "$want") <(printf '%s\n' "$have") | sed '/^$/d' | paste -sd' ')
[ -z "$missing$extra" ] ||
  die "$wid's held bundles are not its $c verified cases: missing ${missing:-none}; extra or stale ${extra:-none}"
hold_log=$work/held.jsonl
[ -s "$hold_log" ] || die "no held list $hold_log: the held bundles of $wid are recorded nowhere"
index=$(bun "$here/held-cases.ts" "$hold_log") || die "held-cases.ts refused the held list $hold_log"
for i in "${!held[@]}"; do
  h=${held[$i]} id=${held_ids[$i]}
  row=$(awk -F'\t' -v w="$wid" -v c="$id" -v u="$h" '$1 == w && $2 == c && $3 == u {print $4 "\t" $5}' <<<"$index")
  IFS=$'\t' read -r gen md5 <<<"$row"
  [ -n "$gen" ] || die "the held list records no live hold of $id at $h: it is stale or of unknown origin"
  meta=$(jq -c --arg n "$(gs_path "$h")" 'select(.name == $n)' <<<"$items")
  lgen=$(jq -r '.generation // "none"' <<<"$meta" 2>/dev/null || echo none)
  lmd5=$(jq -r '.md5Hash // "none"' <<<"$meta" 2>/dev/null || echo none)
  [ "$lgen" = "$gen" ] && [ "$lmd5" = "$md5" ] ||
    die "the hold of $id at $h differs from live storage: held $gen $md5 live $lgen $lmd5"
  recorded=$(jq -r --arg u "$h" --arg g "$gen" 'select(.held.uri? == $u and ((.held.generation // "") | tostring) == $g) | .source.sha256 // ""' "$hold_log" | tail -n 1)
  [ -n "$recorded" ] && [ "$recorded" = "${source_sha[$id]}" ] ||
    die "the hold of $id was staged from a source file of sha256 $recorded, and $cases_dir holds one of ${source_sha[$id]}: it is stale"
done

args=()
for h in "${held[@]}"; do args+=(--case "$h"); done
tag=$label-$wid${store_key:+-resumed-$(date -u +%Y%m%dt%H%M%Sz)}
# The list of held copies is on Dispatch before the cell starts.
publish_held "$hold_log" "The held copies of the staged bundles (submit-hold.sh), and each release; read before the cell $label $wid" ||
  die "the publication of the held list to Dispatch failed before the cell $label $wid ($work/held-upload.log)"
batch=$work/batch-$tag.tsv
key=$store_key
for family in claude gpt; do
  out=$("$here/job.sh" "$commit" "$scenario" "$label" "$kind" "${args[@]}" --family "$family" ${key:+--store-key "$key"} 2>&1) || {
    printf '%s\n' "$out" | tail -3
    die "job.sh refused the $family half of the cell $tag${key:+ (key $key)}"
  }
  job=$(sed -n 's/^job //p' <<<"$out")
  # The line `store <prefix><key>/`, matched as a fixed prefix: job.sh's `store key <key> reused` comes before it.
  got=''
  while IFS= read -r line; do
    [[ $line != "store $SKILL_TOOL_STORE_PREFIX"* ]] || {
      got=$line
      break
    }
  done <<<"$out"
  got=${got#store "$SKILL_TOOL_STORE_PREFIX"}
  got=${got%/}
  [ -n "$job" ] && [ -n "$got" ] || die "job.sh printed no job and store for the $family half: $out"
  # The key names store/<key> in forward-collect.sh, which deletes it with rm -rf.
  need_segment "job.sh's store line for the $family half names the key" "$got"
  [ -z "$key" ] || [ "$got" = "$key" ] || die "the $family half got key $got, not $key"
  key=$got
  # The batch file starts with the first key checked.
  [ "$family" != claude ] || printf 'cell\tjob\tkey\n' >"$batch"
  printf '%s:%s:%s\t%s\t%s\n' "$scenario" "$label" "$kind" "$job" "$key" >>"$batch"
  echo "cell $tag: $family half job $job created $(date -u +%FT%TZ), key $key"
done
echo "cell $tag: cases ${held[*]##*/}"
"$here/forward-collect.sh" "$batch" "$rig_dir" >"$work/collect-$tag.out" 2>&1
rc=$?
echo "cell $tag: collect exit $rc at $(date -u +%FT%TZ)"
grep -E '^(UNKNOWN|PENDING|WORLD|CONTROL|head Job of|discarded|FAULT)|omp pinned|failed:' "$work/collect-$tag.out" | cut -c1-400 | head -60
checked=$work/collect/batch-$tag/all/checked
if [ "$rc" = 0 ] && [ -d "$checked" ]; then
  echo "cell $tag: the decision over the whole key $key (score.ts forward-cell):"
  bun "$score" forward-cell "$checked" "$scenario" "$label" "$kind" "$c" 2>&1 | sed "s/^/cell $tag: /"
fi
if [ "$label" != head ]; then
  mkdir -p "$cells"
  jq -n --arg commit "$commit" --arg scenario "$scenario" --arg label "$label" --arg world "$wid" --arg kind "$kind" \
    --argjson cases "$c" --arg key "$key" --argjson exit "$rc" --arg checked "$checked" --arg at "$(date -u +%FT%TZ)" \
    '{commit:$commit, scenario:$scenario, label:$label, world:$world, kind:$kind, cases:$cases, key:$key,
      collect_exit:$exit, checked:$checked, at:$at}' >"$cells/$label.json"
  echo "cell $tag: control result $cells/$label.json"
fi
exit "$rc"
