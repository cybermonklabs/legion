#!/usr/bin/env bash
# analyze/cshaped.sh: c-shaped's analyzer, which the submitter runs once a Job of one of its parts
# has its end file (RUN, JOB, KEEP, END and REQUESTS set). It asks for a re-run only as the pass
# text's rules give one, each counted for the part's kind's Job (part_id):
#   - the Job's own judgement (its LIVE-SUMMARY line) names kinds too noisy (rerun_kinds): a new Job
#     of those kinds, the same role, seed and plan, unless the part has had three too-noisy Jobs,
#     when the sets go to INFRA-7172's architect;
#   - the Job ended before its schedule ended (no LIVE-SUMMARY line) and its run script stopped on
#     no failure of its own (no FAILED line: an eviction, a lost node, its deadline): a new Job of the
#     part, unless the part has had three such ends, when the Jobs go to the architect. An end where
#     the script failed may be the head's, which fails the check: no re-run, to the implementer.
# Every judged part's evidence is unpacked to KEEP/ev; once each part of the Job's role has a judged
# Job, LOADGEN (a loadgen built at the harness commit) runs cshaped-judge-split over them into
# RUN/keep/cshaped-<role>-split.txt. Its verdicts are the first Jobs'; a re-run Job's verdict on its
# sets stands over them, which the record takes from that Job's own LIVE-SET lines.
set -uo pipefail
: "${RUN:?}" "${JOB:?}" "${KEEP:?}" "${END:?}" "${REQUESTS:?}"
part=$(jq -r '.part_id // .id' "$END")
role=$(jq -r '.role // empty' "$END")
log=$KEEP/pod.log
note() { echo "$*" | tee -a "$RUN/keep/cshaped-notes.txt"; }
# jobs_of_part: the part's Jobs that ran (re-placements left out), oldest first.
jobs_of_part() {
  jq -r --arg p "$part" 'select((.part_id // .id) == $p) | .job' "$RUN/submitted.jsonl" | awk '!seen[$0]++' | while read -r j; do
    [ "$(jq -r .conditions "$RUN/ends/$j.json" 2> /dev/null)" = misplaced ] || echo "$j"
  done
}
count() { jobs_of_part | while read -r j; do grep -q -- "$1" "$RUN/keep/$j/pod.log" 2> /dev/null && echo "$j"; done | wc -l; }
ask() { # ask <id suffix> <reason> <render line>
  local id=$part-$1
  [ -f "$REQUESTS/$id.json" ] && { note "$JOB: $id asked already"; return; }
  jq --arg id "$id" --arg part "$part" --arg why "$2" --arg r "$3" '.id = $id | .part_id = $part | .of = $part | .reason = $why | .render = $r
    | del(.job, .run, .log, .submitted_at, .spec, .request, .adopted, .conditions, .ended_at, .started_at, .manager_record, .evidence, .kept_at, .not_before)
    | .log = "cloudlog"' "$END" > "$REQUESTS/$id.json"
  note "$JOB ($part): asked for $id: $2"
}
summary=$(grep -m1 -- '-LIVE-SUMMARY ' "$log" 2> /dev/null)
if [ -z "$summary" ]; then
  if grep -q -- '-FAILED ' "$log" 2> /dev/null; then
    note "$JOB ($part): ended early on the script's own failure ($(grep -m1 -- '-FAILED ' "$log" | cut -c1-200)); the head may have caused it, so no re-run: to the implementer"
    exit 0
  fi
  n=$(jobs_of_part | while read -r j; do grep -q -- '-LIVE-SUMMARY ' "$RUN/keep/$j/pod.log" 2> /dev/null || grep -q -- '-FAILED ' "$RUN/keep/$j/pod.log" 2> /dev/null || echo "$j"; done | wc -l)
  if [ "$n" -ge 3 ]; then
    note "$JOB ($part): the part's third end the head did not cause; its Jobs go to INFRA-7172's architect"
    exit 0
  fi
  ask "end$n" "an end the head did not cause ($n of 3 for this kind's Job)" "$(jq -r .render "$END")"
  exit 0
fi
kinds=$(sed -n 's/.* rerun_kinds=\[\([^]]*\)\].*/\1/p' <<< "$summary")
if [ -n "$kinds" ]; then
  n=$(count '-LIVE-SUMMARY .* rerun_kinds=\[[a-z]')
  if [ "$n" -ge 3 ]; then
    note "$JOB ($part): three Jobs too noisy for kinds of this part; the sets go to INFRA-7172's architect"
  else
    ask "noisy$n" "too noisy for kinds $kinds ($n of 3 for this kind's Job)" "bash $FROZEN/render/cshaped.sh $role $(jq -r .split_part "$END") rerun '$kinds'"
  fi
fi
mkdir -p "$KEEP/ev"
tar -xzf "$KEEP/evidence/evidence.tar.gz" -C "$KEEP/ev" plan.json live-starts.jsonl live-reads.jsonl 2> /dev/null ||
  note "$JOB ($part): its evidence holds no plan.json, live-starts.jsonl and live-reads.jsonl"
# The split judge, once every part of the role has a judged Job with its records.
dirs=()
while read -r p; do
  first=$(jq -r --arg p "$p" 'select((.part_id // .id) == $p) | .job' "$RUN/submitted.jsonl" | while read -r j; do
    [ -s "$RUN/keep/$j/ev/plan.json" ] && grep -q -- '-LIVE-SUMMARY ' "$RUN/keep/$j/pod.log" && { echo "$j"; break; }; done)
  [ -n "$first" ] || { note "$JOB ($part): part $p of $role has no judged Job yet; no split judgement"; exit 0; }
  dirs+=(-job "$RUN/keep/$first/ev")
done < <(jq -r --arg r "$role" 'select(.check == "c-shaped" and .role == $r) | .id' "$RUN/manifest.jsonl")
[ -n "${LOADGEN:-}" ] || { note "$role: every part judged; LOADGEN is not set, so the split judgement waits for it"; exit 0; }
"$LOADGEN" cshaped-judge-split "${dirs[@]}" -out "$RUN/keep/cshaped-$role-split.json" > "$RUN/keep/cshaped-$role-split.txt" 2>&1
note "$role: cshaped-judge-split exit=$? $(grep -m1 -E 'LIVE-SUMMARY|LIVE-SPLIT-NO-RESULT' "$RUN/keep/cshaped-$role-split.txt")"
