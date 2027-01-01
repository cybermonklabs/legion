#!/usr/bin/env bash
# Scratch runner for the joined core: the typecheck, the orders of the gap rule, and the scripts and planted faults of
# the shared part. Never merged. Each row names the colour that it has to have, and each step counts the wrong rows.
# Usage: run-scratch.sh [PART=k/n] [OLD_AT=POSITION] [LIMIT=SECONDS] [STEP...]. The settings stand before the steps,
# since a job hands over arguments and no environment. Without them they are 1/1, young-start and 1500. LIMIT is for
# one call of the tool.
# Steps: types moves orders oldlog shared own rowtime start both named recovered lossvalue known lists sims tinyloss
# tinylost. Without a step it runs "types". The model has eight positions of `PROGRESS`, and "by-start" is the rule.
# Each search runs the rule.
# The tables of "orders", "oldlog", "rowtime" and the older part of "lossvalue" were worked out by hand for "young-start", and run
# there. OLD_AT=by-start runs them under the rule: then a wrong row is a question, and no verdict.
# "trace:START:STEP:SEED:STEPS[:PROPERTY,...[:MODULE]]" is a step too: it prints one counterexample whole.
# PART=k/n lets "orders" judge each n-th tag of its table, from the k-th on. The n parts together judge each row once.
# "start" shares its table out in the same way, and its searches by the start that they begin from. The other steps take
# no part, and run whole. Nothing here sees that a part never ran, so each one prints its number of rows and of searches,
# and those of the whole step.
# A step gives its output out at its end. "start" also prints a line "NOW ..." for each call and each search that ends,
# so a run that the job's deadline cuts off shows how far it came.
set -uo pipefail
while [[ ${1:-} == *=* ]]; do
  [[ $1 =~ ^(PART=.+|OLD_AT=.+|LIMIT=[1-9][0-9]*)$ ]] || { echo "no setting $1"; exit 2; }
  export "${1?}"; shift; done
exec 3>&1
work=$(mktemp -d "${RUNNER_TEMP:-/tmp}/quint.XXXXXX")
get() { curl -fsSL --retry 3 --max-time 180 -o "$2" "$1" && echo "$3  $2" | sha256sum -c - || exit 70; }
get https://github.com/quint-co/quint/releases/download/v0.35.0/quint-linux-amd64 "$work/quint" 97168714b661bda7383383f1104e1482d2fc5bda245ac8f49d292c17464c0b39
get https://github.com/quint-co/quint/releases/download/evaluator%2Fv0.8.0/quint_evaluator-x86_64-unknown-linux-gnu.tar.gz "$work/ev.tgz" 774020b648a887f511d040fd564a8223c62a996b80f8dc50ea24d8630235be51
chmod +x "$work/quint"
export QUINT_HOME="$work/home" DENO_V8_FLAGS=--max-old-space-size=${HEAP:-8000}
mkdir -p "$QUINT_HOME/rust-evaluator-v0.8.0" && tar -xzf "$work/ev.tgz" -C "$QUINT_HOME/rust-evaluator-v0.8.0" || exit 70
export q="$work/quint" work d=tests/models/way-a
m=$d/way_a.qnt; rc=0
near=$d/way_a_loss_near.qnt; sha256sum "$m" "$near"
"$q" --version

# step NAME COMMAND...: the whole log stays in $work/NAME.log, and its head goes out.
step() { local name=$1; shift; local t=$SECONDS; echo "=== $name"; "$@" > "$work/$name.log" 2>&1; local e=$?; cut -c1-600 "$work/$name.log" | head -${HEAD:-6000}; echo "=== $name exit=$e seconds=$((SECONDS-t)) lines=$(wc -l < "$work/$name.log")"; return $e; }
# one FILE MODULE NAMES-REGEX: passed and failed runs by name, in one line each.
# The runner gives the output out only at the end, so each command has a limit below the job's own.
export LIMIT=${LIMIT:-1500}
one() { timeout -k 10 "$LIMIT" "$q" test "$1" --main "$2" --match "$3" --seed 0x91 --max-samples "${N:-1}" 2>&1 || { local e=$?; [ $e -lt 124 ] || echo "STOPPED after $LIMIT seconds"; return $e; }; }
export -f one

# colour RUN EXIT: what the output of a call, on standard input, says of one of its runs. Red is the model's own
# judgement alone: an "expect" that does not hold (QNT508), or a run that is false (QNT511). "stuck": a step cannot be
# taken (QNT513), so the run stops half-way. A run that failed with anything else is "tool", and so is a run without a
# result where the call was stopped, broke down or read no model. "none": the call ended well and does not name the run.
colour() { awk -v run="$1" -v e="$2" '
  $1 == "ok" && $2 == run && $3 == "passed" {ok = 1}
  $1 ~ /^[0-9]+\)$/ && $2 == run && $3 == "failed" {bad = 1}
  $1 ~ /^[0-9]+\)$/ && NF == 2 && $2 ~ /:$/ {block = 1; on = $2 == run ":"}
  {own = /Error \[QNT5(08|11|13)\]:/; broke = !own && /\[QNT|recursion limit|panicked|^STOPPED after|breakpoint trap/}
  on && own {judged = 1; if (/QNT513|Cannot continue/) halted = 1}
  broke && on {tool = 1}
  broke && !block {down = 1}
  /to repeat\.$/ {block = on = 0}
  END {if (bad) c = judged && !tool ? (halted ? "stuck" : "red") : "tool"
    else if (ok) c = "green"
    else c = (down || e + 0 >= 124) ? "tool" : "none"
    print c}'; }
export -f colour

# Work items are lines "FILE<tab>MODULE<tab>TAG<tab>name|name|...". Many runs in one call exhaust the checker's
# memory, and each call reads and checks the whole file again, so a call takes a few names.
item() {
  IFS=$'\t' read -r file mod tag names <<< "$1"
  local out got t=$SECONDS; out=$(one "$file" "$mod" "^($names)\$" 3>&-); local e=$?
  printf '%s\n' "$out" > "$(mktemp "$work/out/$tag.$mod.XXXXXX")"
  got=$(tr '|' '\n' <<< "$names" | while read -r run; do echo "$tag $mod $run $(colour "$run" "$e" <<< "$out")"; done)
  printf '%s\n' "$got" "# $tag $mod exit=$e seconds=$((SECONDS-t))"
  # LIVE is the table of a step that judges "strict": there a row is right only in the colour that it wants.
  [ -z "${LIVE:-}" ] || awk -v tag="$tag" -v mod="$mod" -v last="exit=$e seconds=$((SECONDS-t))" '
    NR == FNR {if ($1 == tag && $2 == mod) want[$3] = $4; next}
    {n++; if ($4 != want[$3]) {bad++; names = names " " $3 ":want=" want[$3] ",got=" $4}}
    END {print "NOW ROWS", tag, mod, "rows=" n + 0, "wrong=" bad + 0, last names}' "$LIVE" - <<< "$got" >&3
}
export -f item
mkdir -p "$work/out"
work_off() { xargs -d '\n' -P "${P:-6}" -I{} bash -c 'item "$1"' _ {}; }
# The errors of the failed runs of a tag.
why() { cat "$work"/out/"$1".* 2>/dev/null | awk '/^ +[0-9]+ (passing|failed)/{next} /^ +[0-9]+\) .*:$/{on = 1} on' | head -"${WHY:-160}"; }

# copy FAULT LEAD_LOOK ASSUMPTION MODE SESSIONS TAG [PROGRESS]: the core with these values, and the near file beside it.
# The core has "none", "off", false, "single-own", two sessions and "by-start". "as-is" leaves the position alone, for
# a version of the model that has none.
export OLD_AT=${OLD_AT:-young-start}
case $OLD_AT in free|young-start|stored-start|stored-sum|own-place|served-start|own-copy|by-start) ;; *) echo "no position $OLD_AT"; exit 2 ;; esac
PART=${PART:-1/1}
[[ $PART =~ ^([1-9][0-9]?)/([1-9][0-9]?)$ ]] && [ "${BASH_REMATCH[1]}" -le "${BASH_REMATCH[2]}" ] || { echo "no part $PART, it is k/n"; exit 2; }
copy() { local dir="$work/v/$6" s='Set("s1", "s2")' at=${7:-by-start} x; [ "$5" = one ] && s='Set("s1")'
  mkdir -p "$dir" && cp "$near" "$dir/" && sed "s/^  pure val FAULT = \"none\"\$/  pure val FAULT = \"$1\"/
    s/^  pure val LEAD_LOOK = \"off\"\$/  pure val LEAD_LOOK = \"$2\"/
    s/^  pure val LOSS_ONLY_WITH_LEAD_CHANGE = false\$/  pure val LOSS_ONLY_WITH_LEAD_CHANGE = $3/
    s/^  pure val MODE = \"single-own\"\$/  pure val MODE = \"$4\"/
    s/^  pure val SESSIONS = Set(\"s1\", \"s2\")\$/  pure val SESSIONS = $s/" "$m" > "$dir/way_a.qnt" || return 1
  [ "$at" = as-is ] || sed -i "s/^  pure val PROGRESS = \"by-start\"\$/  pure val PROGRESS = \"$at\"/" "$dir/way_a.qnt" || return 1
  for x in "FAULT = \"$1\"" "LEAD_LOOK = \"$2\"" "LOSS_ONLY_WITH_LEAD_CHANGE = $3" "MODE = \"$4\"" "SESSIONS = $s" "PROGRESS = \"$at\""; do
    [ "$x" = 'PROGRESS = "as-is"' ] && continue
    [ "$(grep -cxF "  pure val $x" "$dir/way_a.qnt")" = 1 ] || { echo "BAD copy $6: not one line with $x"; return 1; }; done; }
# runs FILE MODULE REGEX: the names of a module's runs.
runs() { awk -v m="$2" -v re="$3" '/^module /{on = ($2 == m)} on && /^ +run /{sub(/=.*/, "", $2); sub(/\(.*/, "", $2); if ($2 ~ re) print $2}' "$1"; }
# want TAG MODULE GREEN RUN...: one row for each run: green if the comma list GREEN names it, and red else. "all" and
# "no" stand for each run and for none. A name in GREEN that is no run here is an error, never a row that is left out.
# A row that NOSTEP names as TAG:RUN is wanted "stuck".
want() { local tag=$1 mod=$2 green=$3 r w; shift 3
  [ $# -gt 0 ] || { echo "BAD no run for $tag $mod" >&2; return 1; }
  case $green in all|no) ;; *) for r in ${green//,/ }; do [[ " $* " == *" $r "* ]] || { echo "BAD $r is no run of $tag $mod" >&2; return 1; }; done ;; esac
  for r in "$@"; do w=red; [ "$green" = all ] && w=green; [[ ",$green," == *",$r,"* ]] && w=green; [[ " $NOSTEP " == *" $tag:$r "* ]] && w=stuck; printf '%s\t%s\t%s\t%s\n' "$tag" "$mod" "$r" "$w"; done; }
# judge NAME [strict]: runs each row of $work/NAME.want on the copy of its tag, and counts the wrong ones. Only green,
# red and stuck can be right, whatever is wanted. A stuck run counts as red, but not under "strict": there a red row has
# to run to its end, and only a row that wants "stuck" may stop before it. A row can stand only once.
judge() { local w="$work/$1.want" g="$work/$1.got" bad tag; [ -s "$w" ] || { echo "no rows"; return 1; }
  [ -z "$(cut -f1-3 "$w" | sort | uniq -d)" ] || { echo "BAD a row stands twice"; cut -f1-3 "$w" | sort | uniq -d; return 1; }
  awk -F'\t' '{k = $1 FS $2; i = c[k]; c[k] = i + 1; n = int(i / 15); g = k FS n; a[g] = a[g] (a[g] == "" ? "" : "|") $3} END {for (g in a) print g FS a[g]}' "$w" | sort |
    while IFS=$'\t' read -r tag mod _ names; do f=way_a.qnt; [[ $mod == wayALossNear* ]] && f=way_a_loss_near.qnt
      printf '%s\t%s\t%s\t%s\n' "$work/v/$tag/$f" "$mod" "$tag" "$names"; done | work_off > "$g" 2>&1
  awk -F'\t' -v g="$g" -v strict="${2:-}" 'BEGIN {while ((getline l < g) > 0) {split(l, x, " "); got[x[1], x[2], x[3]] = x[4]}}
    {v = got[$1, $2, $3]; ok = (v == $4 && (v == "green" || v == "red" || v == "stuck")) || (strict == "" && $4 == "red" && v == "stuck"); n++; bad += !ok; tool += v == "tool"; halt += v == "stuck"; print (ok ? "OK" : "WRONG"), $1, $2, $3, "want=" $4, "got=" (v == "" ? "none" : v)}
    END {print "rows=" n + 0, "wrong=" bad + 0, "tool=" tool + 0, "stuck=" halt + 0; exit bad > 0 || n == 0}' "$w" > "$work/$1.rows"; bad=$?
  [ "$(grep -cE '^(OK|WRONG) ' "$work/$1.rows")" = "$(wc -l < "$w")" ] || { echo "BAD not each row was judged"; bad=1; }
  grep '^WRONG' "$work/$1.rows"; grep '^OK' "$work/$1.rows"; tail -1 "$work/$1.rows"; [ $bad = 0 ] && return 0
  for tag in $(awk '/^WRONG/{print $2}' "$work/$1.rows" | sort -u); do echo "## $tag"; WHY=${WHY:-80} why "$tag"; done; return 1; }

types() { timeout -k 10 "$LIMIT" "$q" typecheck "$m" && timeout -k 10 "$LIMIT" "$q" typecheck "$near"; }

# ---- The moves after a lost bucket: each case, the planted faults, and a random search. FAULT GREEN RED.
MOVED="MovedStandingCopied MovedNoSilentLoss NoEarlyFollowMail TopicStaysEnded MovedNoUnaskedCopy MovedNoRepeat BucketGapFirst"
export MOVED
MOVEFAULTS='bucket-loss-excuses-none followAfterLossCaseTest bucketPreFollowCaseTest,bucketStopPreFollowCaseTest,bucketNoListYetCaseTest,bucketNoListYetStopCaseTest,bucketListStoodCaseTest
bucket-gap-untold bucketGapUntoldTest,bucketNoListYetCaseTest bucketListStoodCaseTest,bucketPreFollowCaseTest
row-lacks-note rowLacksNoteTest,rowLacksNoteAfterLossTest followLaterCaseTest,followAfterLossCaseTest
takeover-by-newest-list takeoverByNewestListTest followAgedCaseTest
place-before-list-row placeBeforeListRowTest endedBeforeRowCaseTest
move-note-from-old-log moveNoteFromOldLogTest noteBeforeListCaseTest,restoreVoidsNoteCaseTest'
moves_rows() { local f green red
  want none.single-own.two wayAMovesRuns all $(runs "$m" wayAMovesRuns 'CaseTest$') bucketShortGapCounterexample || return 1
  want none.single-own.two wayAMovesRuns no bucketGapUntoldTest rowLacksNoteTest rowLacksNoteAfterLossTest takeoverByNewestListTest placeBeforeListRowTest moveNoteFromOldLogTest || return 1
  while read -r f green red; do want "$f.single-own.two" wayAMovesRuns "$green" ${green//,/ } ${red//,/ } || return 1; done <<< "$MOVEFAULTS"; }
# A search that broke nothing says something only of the samples that it looked at. "samples" is their number in the
# tool's own words, and a row with fewer than FULL, or without that number, is not judged as right.
export FULL=20000
samples() { local n; n=$(grep -oE 'trace\(s\) out of [0-9]+' "$1" | grep -oE '[0-9]+$' | tail -1); echo "${n:-none}"; }
# count WITNESS FILE: the samples in which the witness was seen.
count() { grep -oE "$1 was [a-z]+ in [0-9]+" "$2" | grep -oE '[0-9]+$' | tail -1; }
met() { local n; n=$(count "$1" "$2"); echo "${n:-none}"; }
export -f samples count met
# full FILE: names each row without a break that has too few samples.
full() { awk -v full="$FULL" -v slow=" $SLOW " '/^SEARCH / && / exit=0 / {n = "none"; need = full; if (index(slow, " " $3 " ")) need = full / 2
    for (i = 1; i <= NF; i++) if ($i ~ /^samples=/) n = substr($i, 9)
    if (n !~ /^[0-9]+$/ || n + 0 < need) {print "NOT JUDGED", $0; bad = 1}} END {exit bad + 0}' "$1"; }
# The tool's seed is a counter: it goes up by one with each random draw, and each sample goes on where the last one
# ended. So two seeds near each other give the same samples. Each start has three blocks of ROOM draws of its own, and a
# search begins at the first draw of its block. A control has the blocks of its start, so it differs from the form by the
# fault alone. The numbers lie far apart in their low 32 bits too.
export ROOM=$((1 << 36)) STARTS="init startNoList startListStands startRefilled startLate startLateRead startGap startRecovers startBelowLimit startUsedAgain startValueBefore startValueSigned startValueBucket startValueAfter startValueTable startValueNoList startBehindWide startBehindNear startBehindPass startValueBetween startBehindOwed startBehindAged startNearRestored"
# From these starts a search of FULL samples came near the limit of a call. So each has six searches of half as many.
export SLOW="startBehindOwed startBehindPass startValueAfter startNearRestored"
# seeds START: its three seeds, or six for a slow start. The other three have blocks behind those of all starts.
seeds() { local x i=0 k more=""; [[ " $SLOW " == *" $1 "* ]] && more="96 97 98"
  for x in $STARTS; do [ "$x" = "$1" ] && { for k in 0 1 2 $more; do printf '0x%x\n' $((0x91 + (3 * i + k) * (ROOM + (1 << 26)))); done; return 0; }; i=$((i + 1)); done; echo "BAD no seeds for $1" >&2; return 1; }
# ends SEED FILE: the first and the last trace seed of a search. The tool names the last one only where a property broke.
# "draws" is then the mean number of draws of a sample.
ends() { local l n d=none; l=$(grep -oE 'Use --seed=0x[0-9a-f]+' "$2" | grep -oE '0x[0-9a-f]+' | tail -1); n=$(samples "$2")
  [ -z "$l" ] || [[ ! $n =~ ^[0-9]+$ ]] || [ "$n" -lt 2 ] || d=$(((l - $1) / (n - 1))); echo "first=$1 last=${l:-unsaid} draws=$d"; }
export -f ends
# apart FILE: for each start the number of different samples of the form. It names a search whose last trace seed lies
# outside its block, two searches of the form that begin in one block, and a start whose samples need more than a block.
apart() { local st f n a l d most sum bad=0 seen; for st in $STARTS; do
    grep -qE "^SEARCH none .*\b$st " "$1" || continue; most=0; sum=0; seen=" "
    while read -r f n a l d; do
      [ "$l" = unsaid ] || [ $((l)) -ge $((a)) ] && { [ "$l" = unsaid ] || [ $((l)) -lt $((a + ROOM)) ]; } || { echo "BAD $f $st from $a ended at $l, outside its block"; bad=1; }
      [ "$d" = none ] || [ "$d" -le $most ] || most=$d
      [ "$f" = none ] || continue
      [[ $seen != *" $((a / ROOM)) "* ]] || { echo "BAD two searches of the form from $st begin in one block"; bad=1; }
      seen+="$((a / ROOM)) "; [[ ! $n =~ ^[0-9]+$ ]] || sum=$((sum + n)); done < <(sed -nE "s/^SEARCH ([^ ]+) (.* )?$st .*samples=([^ ]+) .*first=([^ ]+) last=([^ ]+) draws=([^ ]+).*/\1 \3 \4 \5 \6/p" "$1")
    [ $((most * FULL)) -lt $ROOM ] || { echo "BAD the samples from $st need more than a block"; bad=1; }
    echo "DIFFERENT $st samples=$sum draws=$([ $most = 0 ] && echo unmeasured || echo $most) room=$((ROOM / FULL))"; done; return $bad; }
# FAULT:MODULE:INIT:STEPS:PROPERTIES:SEED: one random search. "early" counts the samples that made a copy of mail from
# before its topic's follow. Where that is 0, the row says nothing about "NoEarlyFollowMail". Each search has one
# thread: the tool takes one for each processor of the host, and "P" searches run at a time. A property counts as broken
# only if the tool's own line says "[violation]". It names each one on a line with a cross. A search for one property can
# break no other one, so there the name may be missing.
moves_one() { local f mod st n inv s out e bad="" w; IFS=: read -r f mod st n inv s <<< "$1"; [ "$inv" = all ] && inv=$MOVED
  out="$work/out/search.$f.$mod.$st.$s"
  timeout -k 10 "$LIMIT" "$q" run "$work/v/$f.single-own.two/way_a.qnt" --main "$mod" --init "$st" --step step --invariants $inv --witnesses earlyMailSeen --max-steps "$n" --max-samples "${SAMPLES:-20000}" --seed "$s" --n-threads 1 --verbosity 2 > "$out" 2>&1; e=$?
  if [ $e = 1 ] && grep -qF '[violation]' "$out"; then
    bad=$(grep -F '❌' "$out" | grep -oE "${MOVED// /|}" | sort -u | tr '\n' ','); [ -n "$bad" ] || [[ $inv == *' '* ]] || bad=$inv; fi
  w=$(count earlyMailSeen "$out")
  echo "SEARCH $f $mod $st steps=$n seed=$s exit=$e broken=[${bad%,}] early=${w:-none} samples=$(samples "$out") $(ends "$s" "$out")"
  [ $e -le 1 ] && { [ $e = 0 ] || [ -n "$bad" ]; } || tail -4 "$out" | cut -c1-300; }
export -f moves_one
# The form must break nothing. Near the loss it must also reach such a copy, and each control must break its property in
# at least one seed. Else the rows of the form say nothing there.
moves_search() { local s x o="$work/moves.search" bad=0; {
    for s in $(seeds init); do echo "none:wayAMovesNoRestoreTlc:init:60:all:$s"; done
    for x in startNoList startListStands; do for s in $(seeds $x); do echo "none:wayAMovesNearSim:$x:40:all:$s"; echo "bucket-loss-excuses-none:wayAMovesNearSim:$x:40:NoEarlyFollowMail:$s"; done; done
    for s in $(seeds startListStands); do echo "bucket-gap-untold:wayAMovesNearSim:startListStands:40:BucketGapFirst:$s"; done; } |
    xargs -d '\n' -P "${P:-6}" -I{} bash -c 'moves_one "$1"' _ {} > "$o" 2>&1; sort "$o"
  [ "$(grep -c '^SEARCH ' "$o")" = 18 ] || { echo "BAD not each search gave a row"; bad=1; }
  grep '^SEARCH none ' "$o" | grep -v ' exit=0 ' && { echo "WRONG the form broke, or a search did not end"; bad=1; }
  # A control that was stopped or failed as a tool says nothing, also where another seed of it broke its property.
  grep '^SEARCH ' "$o" | grep -vE ' exit=0 broken=\[\] | exit=1 broken=\[[A-Za-z,]+\] ' && { echo "WRONG a search gave no result of its own"; bad=1; }
  for x in startNoList startListStands; do
    grep -qE "^SEARCH none wayAMovesNearSim $x .* early=[1-9]" "$o" || { echo "WRONG no search from $x reached such a copy"; bad=1; }
    grep -qE "^SEARCH bucket-loss-excuses-none wayAMovesNearSim $x .*NoEarlyFollowMail" "$o" || { echo "WRONG the control from $x broke nothing"; bad=1; }; done
  grep -qE '^SEARCH bucket-gap-untold .*BucketGapFirst' "$o" || { echo "WRONG the control of the gap broke nothing"; bad=1; }
  full "$o" || bad=1; apart "$o" || bad=1
  return $bad; }
moves() { local f bad=0; moves_rows > "$work/moves.want" || return 1
  for f in $(cut -f1 "$work/moves.want" | sort -u); do copy "${f%%.*}" off false single-own two "$f" || return 1; done
  judge moves || bad=1; moves_search || bad=1; return $bad; }

# ---- The orders of the gap rule, single writes only, with the look "gap-copy" and a loss only with a change of lead.
EACH=rsTakeoverEachCopySwitch
SW=$EACH,rsLeadLossListSignedSwitch,rsLeadLossCutSignedSwitch,rsOldDeliveredListSignedSwitch,rsOldDeliveredCutSignedSwitch,rsLateLookSignedSwitch,rsRestoredTakeoverNoStopSwitch,rsRestoredLookNoStopSwitch,rsClosedOlderListNoStopSwitch
SIGNED=rsTakeoverOwnCopySwitch,rsTakeoverOnTheWayOwnCopySwitch,rsTakeoverRefusedSignedSwitch,rsTakeoverThenLossSignedSwitch
TOLD=rsTakeoverToldGapOrder,rsTakeoverNoLostCopyToldGapOrder,rsTakeoverOnTheWayToldGapOrder,rsTakeoverThenLossToldGapOrder,rsClosedOlderListGapOrder,rsNoLostCopyOnTheWayToldGapOrder,rsGapThenTakeoverGapOrder,rsTwoOwnersGapOrder,rsGapAnswerLostGapOrder,rsGapNeverLandsGapOrder,rsCopyAfterGapOrder,rsCopyBeforeGapOrder
BOUND=rsPastMBoundSignedGapOrder,rsRecordBoundSignedGapOrder
# "gap-silent" writes no gap: what a sign shows stays, and what only a gap shows is lost without a word.
# In these rows a step cannot be taken, and that is what they show. On the form the mailbox place cannot pass a copy
# above the log place, so "writeM" is refused. Under "gap-silent" there is no gap to send, and a session's only entry
# cannot be lost, since the model's mailbox store loses older entries alone.
NOSTEP=""
for x in none gap-clears-row-time; do for y in PastMUnseen PastMOwnCopy RecordThenLossUnseen RecordThenLossSigned; do NOSTEP+=" $x:rsTakeover${y}Switch"; done; done
for x in CopyBeforeGap GapAnswerLostGap GapNeverLandsGap TwoOwnersGap LostCopyUnderRow{Signed,Unseen} GapAbovePlace{Signed,Unseen} LateGap{BeforeLoss,NextOwner}{Signed,Unseen} Late{OldLog,Aged}Gap{NoStop,Stop}; do NOSTEP+=" gap-silent:rs${x}Order"; done
SILENT=rsNoLostCopyOnTheWayUnseenGapOrder,rsTakeoverToldGapOrder,rsTakeoverOnTheWayToldGapOrder,rsTakeoverThenLossToldGapOrder,rsHalfRoundNoGapOrder,rsHalfRoundThenLossSignedGapOrder,$BOUND,rsBatchHalfThereOnceGapOrder
NEARFORM=rsRestoredLostListToldOrder,rsRestoredHeldNoGapOrder,rsReusedNumberSignedOrder,rsGapBelowRowToldOrder,rsTwoAbsentToldOrder
# A message that the log lost before the owner read it: silent where the name says "Limit", and a sign elsewhere.
QUIET=rsLostWithoutGapLimitOrder,rsLostAloneLimitOrder
LOOKED=rsLostAtPlaceSignedOrder,rsLostEarlyLookSignedOrder,rsLostLateLookSignedOrder,rsNumberLeftEmptySignedOrder
LIMIT_FORM=rsLostBesideGapLimitOrder,$QUIET
# The takeover finds a lost number below a right one: a copy, a row or a row's list still names it.
NAMED=rsCopyNamesLostSignedOrder,rsRowNamesLostSignedOrder,rsRowReplacedSignedOrder,rsLostBesideRowSignedOrder
# Nothing names it any more: the log and the mailboxes have both lost it, and no look came in between.
BOTH_LOST=rsLostCopyAndLogLimitOrder,rsLostCopyAndLogNoGapLimitOrder
# The loss falls between the comparison of a takeover and the place that passes the number.
LED=rsLedBeforeWriteSignedOrder,rsLedAfterWriteSignedOrder,rsStaleTakeoverSignedOrder,rsLateAfterLossSignedOrder
# A late copy that was right before the loss, and one that the next owner finds at its place.
LATE=rsLateBeforeLossSignedOrder,rsLateNextOwnerSignedOrder
# A gap for an absent copy, late in the same two ways, and one above the place at a takeover. Then a late gap that names
# a number of an earlier log, or one that has ended by its age: no sign.
GAPS=rsLateGapBeforeLossSignedOrder,rsLateGapNextOwnerSignedOrder,rsGapAbovePlaceSignedOrder,rsLateOldLogGapNoStopOrder,rsLateAgedGapNoStopOrder
# The same for a late copy, for copies on both sides of a recovery's limit, for the message at the limit itself, and for
# two losses above the limit before the first place.
HARMLESS=rsLateOldLogCopyNoStopOrder,rsLateAgedCopyNoStopOrder,rsLimitNoLossNoStopOrder,rsLimitAgedNoStopOrder,rsLimitLedTwiceNoStopOrder
# After a recovery the log loses a restored message. Only the comparison at the limit shows it.
RECOVERED=rsLimitOldCopySignedOrder,rsLimitNextOwnerSignedOrder,rsLimitRunningSignedOrder,rsLimitAfterPlaceSignedOrder,rsLimitFromPlaceSignedOrder,rsLimitBelowPlaceSignedOrder,rsLimitStartLostSignedOrder,rsLimitLedRunningSignedOrder,rsLimitLedNewOwnerSignedOrder
# The slice's place is lost too: each mailbox's newest entry is compared, and an older copy is a limit.
PLACELESS=rsPlaceLossNamedSignedOrder,rsPlaceLossOlderCopyLimitOrder
# The log loses its end twice: delivery stands while the sign stands, and the operator's recovery tells the rest.
SECOND=rsSecondLossSignStandsOrder,rsSecondLossRecoveredToldOrder
# A late copy names the lost message, and the place passes the number before the follower has read that copy.
UNREAD=rsLateUnreadOpenOrder,rsLateUnreadSignedOrder
NEW=$LED,$LATE,$HARMLESS,$RECOVERED,$PLACELESS,$SECOND,$UNREAD,rsNamedLossSignedOrder,rsLostAtPlaceTakeoverOrder
NEARFORM=$NEARFORM,$LIMIT_FORM,$LOOKED,$NAMED,$BOTH_LOST,$NEW,$GAPS,rsLostCopyUnderRowSignedOrder,rsLostCopyTakenOverNeedlessOrder,rsLostUnderRowSignedOrder,rsCopyWithoutRowSignedOrder,rsUnreadCopySignedOrder,rsPlacePastCopySignedOrder,rsMailboxPlaceKeptOrder
FORM=$SW,$SIGNED,$TOLD,$BOUND,rsHalfRoundNoGapOrder,rsHalfRoundThenLossSignedGapOrder,rsBatchHalfThereOnceGapOrder
# swap LIST NAME... : each name is the start of a run; its colour goes from "Signed" to "Unseen", or back with "+NAME".
swap() { local x a b l=",$1,"; shift; for x in "$@"; do a=${x#+}SignedOrder; b=${x#+}UnseenOrder; [[ $x == +* ]] && { a=${x#+}UnseenOrder; b=${x#+}SignedOrder; }
    [[ $l == *",$a,"* ]] || { echo "BAD $a is not in the list" >&2; return 1; }; l=${l/,$a,/,$b,}; done; l=${l#,}; echo "${l%,}"; }
order_rows() { local f s g n l few="rsTakeoverNoLostCopyUnseenSwitch ${SIGNED//,/ }"
  s=$(runs "$m" wayAReadService '^rs[A-Za-z]+Switch$'); g=$(runs "$m" wayAReadService '^rs[A-Za-z]+GapOrder$'); n=$(runs "$near" wayALossNearOrders '^rs[A-Za-z]+Order$')
  want none wayAReadService "$FORM" $s $g || return 1
  want gap-silent wayAReadService "$SILENT,$SIGNED,rsTakeoverNoLostCopyUnseenSwitch" $g $few || return 1
  # The two faults of the mailbox place. An order in which that place never runs ahead keeps its colour. A loss after the
  # takeover is a sign here too, since the record of the mailbox place names the number that the takeover compares.
  want mailbox-ahead wayAReadService "$TOLD,$SIGNED,rsHalfRoundNeedlessGapOrder,rsHalfRoundThenLossSignedGapOrder,rsRecordBoundSignedGapOrder,rsBatchHalfThereOnceGapOrder" $g $few || return 1
  want mailbox-ahead-row-trusted wayAReadService "$TOLD,$SIGNED,rsHalfRoundNoGapOrder,rsHalfRoundThenLossSignedGapOrder,rsPastMBoundUnseenGapOrder,rsRecordBoundSignedGapOrder,rsBatchHalfThereOnceGapOrder" $g $few || return 1
  for f in mailbox-ahead mailbox-ahead-row-trusted; do want $f wayALossNearOrders no rsMailboxPlaceKeptOrder || return 1; done
  # This fault leaves the record of the mailbox place as it was. The slice's own place names the same lost message, and the
  # takeover compares it, so the order stays a sign. The step "shared" shows the fault.
  want end-mark-stale wayALossNearOrders all rsPlacePastCopySignedOrder || return 1
  want none wayALossNearOrders "$NEARFORM" $n || return 1
  want gap-silent wayALossNearOrders rsRestoredLostListUnseenOrder,rsRestoredHeldNoGapOrder,rsReusedNumberEarlySignOrder,rsGapBelowRowUnseenOrder,rsTwoAbsentUnseenOrder,rsLostBesideGapUnseenOrder,$QUIET,$LOOKED,$NAMED,$NEW,rsLostCopyAndLogNoGapLimitOrder,rsMailboxPlaceKeptOrder $n || return 1
  # Without the stored time a gap has nothing to compare. So this fault changes each order in which a gap alone names the
  # lost message. Each of the next two changes its own order, and no other one here.
  f=$(swap "$NEARFORM" rsReusedNumber rsLateGapBeforeLoss rsLateGapNextOwner rsGapAbovePlace) || return 1
  want gap-by-number wayALossNearOrders "$f" $n || return 1
  want gap-time-beside-higher-number wayALossNearOrders "${NEARFORM/rsGapBelowRowToldOrder/rsGapBelowRowStopOrder}" $n || return 1
  # An owner that keeps what it had read tells nobody of a message that a copy from before the restore settles.
  want restore-keeps-reading wayALossNearOrders "$NEARFORM" $n || return 1
  # An id without the number and the time takes the gap for another message as well: so also for the reused number.
  want gap-id-without-message wayALossNearOrders "${f/rsTwoAbsentToldOrder/rsTwoAbsentOneIdOrder}" $n || return 1
  # The row without its time, over every order. A copy above the mailbox place, or that place's record, still names the
  # lost message. Only where no read finds that copy, the row alone names it.
  want gap-clears-row-time wayAReadService "$FORM" $s $g || return 1
  f=${NEARFORM/rsUnreadCopySignedOrder/rsUnreadCopyUnseenOrder}; want gap-clears-row-time wayALossNearOrders "${f/rsLostCopyUnderRowSignedOrder/rsLostCopyUnderRowUnseenOrder}" $n || return 1
  # The look without the copies above the mailbox place: a copy whose row is not stored names nothing, at the takeover and
  # at each later comparison.
  f=$(swap "$NEARFORM" rsCopyWithoutRow rsLedBeforeWrite rsLedAfterWrite rsStaleTakeover rsPlaceLossNamed rsLateNextOwner rsLateGapNextOwner rsGapAbovePlace) || return 1
  want look-without-later-copies wayALossNearOrders "$f" $n || return 1
  local core=$SIGNED,$TOLD,$BOUND,rsHalfRoundNoGapOrder,rsHalfRoundThenLossSignedGapOrder,rsBatchHalfThereOnceGapOrder
  want look-without-later-copies wayAReadService "$core" $g $few || return 1
  # The look with one highest number over all: a right number hides each lost one below it. Where a copy still stands, a
  # later look finds it all the same.
  f=${NEARFORM/rsRowNamesLostSignedOrder/rsRowNamesLostUnseenOrder}; f=${f/rsRowReplacedSignedOrder/rsRowReplacedUnseenOrder}
  f=$(swap "$f" rsLostBesideRow rsPlaceLossNamed) || return 1; f=${f/rsNamedLossSignedOrder/rsNamedLossUnsignedOrder}
  want look-highest-only wayALossNearOrders "$f" $n || return 1
  want look-highest-only wayAReadService "$core" $g $few $EACH || return 1
  # The comparison as the place moves: it misses what a row named before the owner replaced it, and nothing else here. It
  # finds the late copy before the place moves, so there the place never passes that number.
  f=$(swap "$NEARFORM" rsRowReplaced) || return 1; f=${f/rsLateUnreadOpenOrder,/}
  want compare-as-place-moves wayALossNearOrders "${f/rsNamedLossSignedOrder/rsNamedLossUnsignedOrder}" $n || return 1
  want compare-as-place-moves wayAReadService "$core" $g $few $EACH || return 1
  # The next look starts at what the slice has read itself. A loss before the first write is still found, by the repeated
  # comparison; one after it is not, and neither is one that a stale answer hid, or one after a late copy or gap was read.
  f=$(swap "$NEARFORM" rsLedAfterWrite rsStaleTakeover rsLateBeforeLoss rsLateGapBeforeLoss) || return 1; want next-look-from-own-reads wayALossNearOrders "$f" $n || return 1
  want next-look-from-own-reads wayAReadService "$core,$EACH" $g $few $EACH || return 1
  # A late copy or gap that nobody compares, and one that is compared and then does not count as compared.
  f=$(swap "$NEARFORM" rsLateAfterLoss rsLateUnread rsLateBeforeLoss rsLateGapBeforeLoss) || return 1; want late-copy-uncompared wayALossNearOrders "$f" $n || return 1
  f=$(swap "$NEARFORM" rsLateBeforeLoss rsLateGapBeforeLoss) || return 1; want late-copy-not-read wayALossNearOrders "$f" $n || return 1
  # A takeover that leaves out the copies and gaps at or below the log place, and one that leaves out the gaps above it.
  f=$(swap "$NEARFORM" rsLateNextOwner rsLateGapNextOwner) || return 1; want below-place-skipped wayALossNearOrders "$f" $n || return 1
  f=$(swap "$NEARFORM" rsGapAbovePlace) || return 1; want gap-above-place-uncompared wayALossNearOrders "$f" $n || return 1
  for f in late-copy-uncompared late-copy-not-read below-place-skipped gap-above-place-uncompared; do
    want $f wayAReadService "$core,$EACH" $g $few $EACH || return 1; done
  # The look after a recovery: no comparison, one at the stored place in its stead, one before the first place alone, and
  # one whose number does not count as compared.
  f=$(swap "$NEARFORM" rsLimitOldCopy rsLimitNextOwner rsLimitRunning rsLimitAfterPlace rsLimitFromPlace rsLimitBelowPlace rsLimitStartLost rsLimitLedRunning rsLimitLedNewOwner) || return 1
  want place-time-anew wayALossNearOrders "$f" $n || return 1
  f=$(swap "$NEARFORM" rsLimitOldCopy rsLimitNextOwner rsLimitRunning rsLimitAfterPlace rsLimitBelowPlace rsLimitLedRunning rsLimitLedNewOwner) || return 1; want place-above-limit-skipped wayALossNearOrders "$f" $n || return 1
  f=$(swap "$NEARFORM" rsLimitOldCopy rsLimitNextOwner) || return 1; want limit-only-at-first-place wayALossNearOrders "$f" $n || return 1
  f=$(swap "$NEARFORM" rsLimitRunning) || return 1; want limit-not-read wayALossNearOrders "$f" $n || return 1
  # The excuse for a number that the log lost, by the last loss alone, and a recovery that goes by the last loss alone.
  want second-loss-not-counted wayALossNearOrders "${NEARFORM/rsSecondLossSignStandsOrder,/}" $n || return 1
  want through-from-last-loss wayALossNearOrders "${NEARFORM/rsSecondLossRecoveredToldOrder/rsSecondLossRecoveredUnseenOrder}" $n || return 1
  # A look before the first place that still counts once the lead has changed. Only the orders after a recovery have one.
  f=$(swap "$RECOVERED" rsLimitLedRunning rsLimitLedNewOwner) || return 1
  want first-place-keeps-comparison wayALossNearOrders "$f,rsLimitNoLossNoStopOrder,rsLimitAgedNoStopOrder" $(runs "$near" wayALossNearOrders '^rsLimit[A-Za-z]*Order$') || return 1
  # The controls of the orders without a sign. The one fault stops the slice where a copy or a gap names a number of the
  # former log, and the other where a message has ended by its age.
  l=$(runs "$near" wayALossNearOrders '^rs(Late(OldLog|Aged)(Copy|Gap)|Limit(NoLoss|Aged))(No)?StopOrder$')
  want old-identity-counts wayALossNearOrders rsLateOldLogCopyStopOrder,rsLateOldLogGapStopOrder,rsLimitNoLossStopOrder,rsLateAgedCopyNoStopOrder,rsLateAgedGapNoStopOrder,rsLimitAgedNoStopOrder $l || return 1
  want age-without-time wayALossNearOrders rsLateOldLogCopyNoStopOrder,rsLateOldLogGapNoStopOrder,rsLimitNoLossNoStopOrder,rsLateAgedCopyStopOrder,rsLateAgedGapStopOrder,rsLimitAgedStopOrder $l || return 1
  # ".same-lead" is outside what the repair rests on: there new messages take lost numbers under one lead. The rows only
  # show what that would cost. A number that stays empty is inside it, and is a sign under the same lead too.
  l=$(runs "$near" wayALossNearOrders '^rs(Lost(BesideGap|BesideRow|WithoutGap|Alone|AtPlace|EarlyLook|LateLook)|NumberLeftEmpty)[A-Za-z]*Order$')
  want none.same-lead wayALossNearOrders "$LIMIT_FORM,rsLostBesideRowSignedOrder,rsLostAtPlaceTakeoverOrder,rsLostAtPlaceSignedOrder,rsLostEarlyLookSignedOrder,rsLostLateLookUnseenOrder,rsNumberLeftEmptySignedOrder" $l || return 1
  want place-without-look wayALossNearOrders "$LIMIT_FORM,rsLostBesideRowSignedOrder,rsLostAtPlaceUnseenOrder,rsLostLateLookUnseenOrder" $l; }
# share: each n-th line of the standard input, from the k-th on.
share() { awk -v k="${PART%/*}" -v n="${PART#*/}" '(NR - 1) % n == k - 1'; }
# part TABLE: leaves the rows of this part alone in the table, once the whole table was built and checked.
part() { local all tags; all=$(wc -l < "$1"); tags=$(cut -f1 "$1" | sort -u | share | tr '\n' ' ')
  [ -z "$(cut -f1-3 "$1" | sort | uniq -d)" ] || { echo "BAD a row stands twice"; cut -f1-3 "$1" | sort | uniq -d; return 1; }
  [ -n "$tags" ] || { echo "BAD part $PART has no tag"; return 1; }
  awk -F'\t' -v tags="$tags" 'BEGIN {c = split(tags, t, " "); for (i = 1; i <= c; i++) on[t[i]] = 1} $1 in on' "$1" > "$1.part" && mv "$1.part" "$1" || return 1
  echo "PART $PART rows=$(wc -l < "$1") of=$all tags=$(wc -w <<< "$tags")"; }
orders() { local f lead; order_rows > "$work/orders.want" || return 1
  [ "$(grep -c 'stuck$' "$work/orders.want")" = "$(wc -w <<< "$NOSTEP")" ] || { echo "BAD a name in NOSTEP has no row"; return 1; }
  part "$work/orders.want" || return 1
  for f in $(cut -f1 "$work/orders.want" | sort -u); do
    lead=true; [[ $f == *.same-lead ]] && lead=false
    copy "${f%%.*}" gap-copy $lead single-own two "$f" "$OLD_AT" || return 1; done; judge orders strict; }

# ---- The log alone is replaced. The form gives each session each new message, with the look and without it. Under the
# fault the mail up to the row's old number is missing: without a word where nothing looks for an absent copy, and with a
# gap for each message under "gap-copy".
oldlog() { local mod=wayALossNearOldLog f=row-number-from-old-log n look; n=$(runs "$near" $mod 'Order$')
  { want none.off $mod rsListStandsKeptOrder,rsListArrivesKeptOrder $n && want none.gap-copy $mod rsListStandsKeptOrder,rsListArrivesKeptOrder $n &&
    want $f.off $mod rsListStandsSilentOrder,rsListArrivesSilentOrder $n && want $f.gap-copy $mod rsListStandsToldOrder,rsListArrivesToldOrder $n; } > "$work/oldlog.want" || return 1
  for look in off gap-copy; do copy none $look true single-own two none.$look "$OLD_AT" && copy $f $look true single-own two $f.$look "$OLD_AT" || return 1; done; judge oldlog strict; }

# ---- The scripts and the planted faults of the shared part, on its own form: the look "off", single writes. A fault is
# caught where its run is red on the form and green on the copy with the fault. FAULT MODE SESSIONS MODULE RUN,RUN.
SHARED='adopt-older-row single-own one wayARuns adoptOlderRowFaultRow,agedPubAdoptFaultRow
age-without-time single-own two wayARuns cutAgedSignFaultTest
batch-condition-first-only batch two wayARuns batchConditionFirstOnlyTest
began-by-rests-on single-own one wayARuns beganByRestsOnFaultRow
bid-after-list single-own one wayATinyLostRuns bidNotedLateFaultTest
client-resend single-own two wayARuns clientResendTest
copied-judged-before-b single-own one wayARuns copiedJudgedBeforeBFaultRow
done-while-named single-own two wayAHeldRuns doneWhileNamedTest
empty-as-damage single-own two wayARuns emptyAsDamageTest
end-mark-keeps-one single-own two wayARuns cutTwoCopiesKeptFaultSingle,cutTwoCopiesKeptFaultTest
end-mark-stale single-own two wayARuns cutAfterMStaleFaultSingle,cutLaterCopyStaleFaultTest,cutOneSessionStaleFaultTest,cutReusedCopyStaleFaultTest
endless-ok single-own two wayARuns endlessConnectionTest
exact-subject single-own two wayARuns exactSubjectTest
finished-kept single-own two wayAOpenBothRuns finishedKeptTest
first-list-starts-at-zero single-own one wayARuns firstListAtZeroFaultRow
first-number-decides single-own two wayARuns gapLostStartFaultTest
follower-stops-at-read single-own two wayARuns followerStopsAtReadTest
full-for-good single-own two wayARuns fullForGoodTest
gap-all-again single-own two wayARuns gapServedAgainFaultTest
gap-hides-copy single-own one wayARuns gapHidesCopyFaultRow
gap-loses-copy-floor single-own one wayARuns gapLosesCopyFloorFaultRow
gap-names-message single-own two wayARuns gapNamesMessageFaultTest
gap-names-none single-own two wayARuns gapNamesNoneFaultSingle
gap-not-in-row single-own two wayARuns gapNotInRowFaultTest,gapNotInRowFaultSingle
gap-only-in-answer single-own one wayATinyLossRuns gapNotedOnlyInAnswerFaultTest
gap-place-first single-own two wayARuns gapPlaceFirstFaultTest
judge-by-names single-own two wayAHeldRuns judgeByNamesFaultTest
keys-without-owner-key batch two wayARuns lateKeysTest
later-link-ignored single-own two wayAOpenBothRuns laterLinkIgnoredTest
list-not-kept single-own two wayARuns listNotKeptTest
live-short single-own two wayARuns liveShortTest
m-before-row single-own two wayARuns mBeforeRestoreFaultSingle,mBeforeRestoreGoesOnFaultSingle,mBeforeRowsFaultSingle
m-past-tail-read single-own two wayARuns lateCopyNoRestoreFaultSingle,lateCopyRestoreFaultSingle
m-past-unanswered single-own two wayARuns noAnswerRestoreFaultSingle
margin-short single-own two wayARuns marginShortReadTest,marginShortTest
new-conn-keeps-list single-own two wayARuns newConnKeepsListTest
no-barrier single-own two wayARuns noBarrierTest
no-end-look single-own two wayARuns cutNoLookTest
no-gap single-own two wayARuns listEndedTest
no-log-id single-own two wayARuns numberWithoutLogTest
no-tail-read single-own two wayARuns noTailReadTest
no-wait single-own two wayARuns noWaitTest
noindex-readable single-own two wayARuns noIndexReadableTest
not-there-as-damage single-own two wayARuns notThereAsDamageTest
noted-one-low single-own one wayATinyLossRuns gapNotedLowFaultTest
old-answer-new-conn single-own two wayARuns oldAnswerOnNewConnTest
old-identity-counts single-own two wayARuns cutRestoreOldIdFaultTest
older-left single-own two wayAHeldRuns olderLeftFaultTest
older-row-no-age-check single-own one wayARuns olderRowNoAgeCheckFaultRow
out-unanswered single-own two wayAHeldRuns outUnansweredFaultTest
out-whatever single-own two wayAHeldRuns outWhateverTest
page-before-bid single-own one wayATinyLostRuns pageBeforeBidFaultTest
pass-unreadable single-own two wayARuns passUnreadableTest
place-before-row single-own two wayARuns placeBeforeRowFaultSingle
place-no-owner single-own two wayARuns placeNoOwnerFaultSingle
read-named-mail single-own two wayAHeldRuns readNamedMailFaultTest
refusal-clears-by-number single-own one wayARuns refusalClearsFaultRow
refusal-done single-own two wayARuns refusalDoneTest
renew-without-compare single-own one wayARuns renewWithoutCompareFaultRow
renewal-new-number single-own two wayAOpenBothRuns renewalNewNumberTest
resend-only single-own two wayARuns resendOnlyTest
row-lost-keeps-mark single-own one wayARuns rowLostKeepsMarkGoneFaultRow,rowLostKeepsMarkAgedFaultRow
row-no-condition single-own two wayARuns rowNoConditionFaultSingle
running-owner-tells single-own one wayARuns runningOwnerTellsFaultRow
same-identity single-own two wayARuns sameIdentityTest
short-follow single-own two wayARuns shortFollowTest
stale-inclusive single-own two wayARuns staleAtTwentyTest
tail-no-mark single-own two wayARuns tailNoMarkTest
upstream-zero single-own two wayARuns resendOverLostIndexTest
wait-without-margin single-own two wayARuns waitWithoutMarginTest
write-over-live single-own two wayAHeldRuns writeOverLiveTest
writeback-keeps-number single-own two wayAHeldRuns writebackNumberFaultTest
writeback-order single-own two wayAHeldRuns writebackOrderFaultTest
written-back-as-new single-own one wayARuns writtenBackAsNewFaultRow
zero-on-named single-own two wayARuns zeroOnNamedTest
zero-row-no-gap single-own one wayARuns zeroRowNoGapFaultRow'
shared_rows() { local f mo s mod names x
  for mod in $(awk '/^module /{x = $2} /^ +run /{print x}' "$m" | uniq | grep -vE '^wayA(ReadService|Runs|TinyLossRuns|TinyLostRuns)$'); do
    want none.single-own.two "$mod" all $(runs "$m" "$mod" '(CaseTest|Case(Behind|Row|Stays|Rec))$') || return 1; done
  want none.single-own.two wayARuns all $(runs "$m" wayARuns 'Case(Test|Single)$') || return 1
  want none.single-own.one wayARuns all $(runs "$m" wayARuns 'CaseRow$') || return 1
  for mod in wayATinyLossRuns wayATinyLostRuns; do want none.single-own.one $mod all $(runs "$m" $mod 'CaseTest$') || return 1; done
  while read -r f mo s mod names; do want "$f.$mo.$s" "$mod" all ${names//,/ } && want "none.$mo.$s" "$mod" no ${names//,/ } || return 1; done <<< "$SHARED"; }
shared() { local tag f mo s; shared_rows > "$work/shared.want" || return 1
  for tag in $(cut -f1 "$work/shared.want" | sort -u); do IFS=. read -r f mo s <<< "$tag"; copy "$f" off false "$mo" "$s" "$tag" || return 1; done; judge shared; }

# ---- The literal cases of the read service, in the mode for which they were written.
own() { local f=place-takes-entry-number x=rsEntryTakesLogNumberFaultControl
  { want own wayAReadService all $(runs "$m" wayAReadService '^rs.*CaseTest$') && want own wayAReadService no $x &&
    want $f wayAReadService $x $x rsEntryKeepsLogNumberCaseTest rsBeginsBehindEntryCaseTest rsNumberBackWithNextCopyCaseTest; } > "$work/own.want" || return 1
  copy none off false batch two own && copy $f off false batch two $f && judge own; }

# ---- The same cases under the look "gap-copy", with the row's time and without it. Each one holds on both copies:
# none of them has a takeover after a loss of the log's end, so none rests on the row's time.
rowtime() { local c; c=$(runs "$m" wayAReadService '^rs.*CaseTest$')
  { want none.gap-copy wayAReadService all $c && want gap-clears-row-time.gap-copy wayAReadService all $c; } > "$work/rowtime.want" || return 1
  copy none gap-copy true batch two none.gap-copy "$OLD_AT" && copy gap-clears-row-time gap-copy true batch two gap-clears-row-time.gap-copy "$OLD_AT" && judge rowtime; }

# ---- The search for a lost message that a copy, a gap, a row or a list still names while nobody is told, by random steps
# from four scripted starts. FAULT:START:PROPERTIES:SEED. "signed" counts the samples in which a takeover raised the sign.
# A property counts as broken as in "moves_one". The search after a recovery has its own step, properties and number of
# steps, and its "signed" counts the samples in which a sign stands after the recovered log has lost something. From
# "startUsedAgain" it counts those in which the slice has passed the number that was given again. There "second" counts
# the samples in which the log has lost its end twice. In the search near a loss value "signed" counts the samples that
# went past the order of their start. Each count begins after the script, so it is the work of the random steps. Near the
# stored start "signed" counts the samples with a sign, and "second" those with a second takeover. From
# "startNearRestored" it counts those with a place under the drawn value, and "second" those with a second loss. From
# "startValueBetween" "second" counts those in which a stale answer kept the value. "old": the samples in which an owner
# got an old message. "oldpass": those in which the pass of a session that is behind got one, so a young lead, an old
# message and a mark came together. "stops": those that end in the one stop that nobody needed (`rsSignsOld`), a cost.
NAMEDLOSS="NamedLossSigned NamedLossNotPassed SignOnlyAfterLoss"
RECOVEREDLOSS="AtLeastOnce RestoredLossNotPassed StoredReadLossTold $NAMEDLOSS"
VALUELOSS="AtLeastOnce LostAboveThrough OldSignEnds StoredReadLossTold SignOnlyAfterLoss"
BUCKETLOSS="AtLeastOnce StoredReadLossTold NoGapWithoutLogLoss NoNeedlessValue SignOnlyAfterLoss"
AFTERLOSS="AtLeastOnce StoredReadLossTold NoNeedlessValue RestoredLossNotPassed SignOnlyAfterLoss"
TABLELOSS="AtLeastOnceFromEnd LostKeyTold LostKeyNew StoredReadLossTold NoNeedlessValue RestoredLossNotPassed SignOnlyAfterLoss"
LISTLOSS="NoListRecoveryTold RSGapStart RSRecoveryStart SignOnlyAfterLoss"
# `PlaceReadLossTold` asks for all that `StoredReadLossTold` asks for, for what a place says was read, and for what a
# copy that stands names. Where a stale answer keeps the value, `LostKeyNew` and `RestoredLossNotPassed` hold only once
# the limit is right: until then the next comparison of it raises the sign (`LostKeyNewOrOpen`).
BEHINDLOSS="AtLeastOnce SignOnlyAfterLoss PlaceReadLossTold"
BETWEENLOSS="AtLeastOnceFromEnd LostKeyTold LostKeyNewOrOpen StoredReadLossTold NoNeedlessValue SignOnlyAfterLoss"
export NAMEDLOSS RECOVEREDLOSS VALUELOSS BUCKETLOSS AFTERLOSS TABLELOSS LISTLOSS BEHINDLOSS BETWEENLOSS
named_one() { local f st inv s out e bad="" w more="" two=- all=$NAMEDLOSS mod=wayALossNearNamed go=stepNamed seen=takeoverSignSeen len=60 many=$FULL; IFS=: read -r f st inv s <<< "$1"
  case $st in startRecovers|startBelowLimit) all=$RECOVEREDLOSS go=stepRecovered seen=recoveredSignSeen more=secondLossSeen len=80 ;;
    startUsedAgain) all=$RECOVEREDLOSS go=stepRecovered seen=usedAgainSeen more=secondLossSeen len=80 ;;
    startNearRestored) all=$BEHINDLOSS go=stepNearRestored seen=nearRestoredSeen more=secondLossSeen len=80 ;;
    startBehind*) all=$BEHINDLOSS go=stepBehind seen=behindSignSeen more=secondTakeoverSeen len=80
      # These scripts take 31 and 50 steps, and a third owner has to serve both sessions after them. From the second one
      # each gap without a number takes three steps, and a lost answer one more.
      case $st in startBehindOwed) len=100 ;; startBehindAged) len=110 ;; esac ;;
    startValueBetween) mod=wayALossNearValue all=$BETWEENLOSS go=stepBetween seen=valueSeen more=staleKeySeen len=100 ;;
    startValue*) mod=wayALossNearValue go=stepValue seen=valueSeen len=80
      # After these two scripts the owner has some twenty steps to go before a kept value shows as a silent loss.
      case $st in startValueAfter|startValueTable) len=100 ;; esac
      case $st in startValueBucket) all=$BUCKETLOSS ;; startValueAfter) all=$AFTERLOSS ;; startValueTable) all=$TABLELOSS ;; startValueNoList) all=$LISTLOSS ;; *) all=$VALUELOSS ;; esac ;; esac
  [ "$inv" = all ] && inv=$all
  [[ " $SLOW " == *" $st "* ]] && many=$((FULL / 2))
  out="$work/out/named.$f.$st.$s"; local t=$SECONDS
  timeout -k 10 "$LIMIT" "$q" run "$work/v/search.$f/way_a_loss_near.qnt" --main $mod --init "$st" --step $go --invariants $inv --witnesses $seen $more staleReadSeen staleInPassSeen needlessStopSeen --max-steps $len --max-samples "${SAMPLES:-$many}" --seed "$s" --n-threads 1 --verbosity 2 > "$out" 2>&1 3>&-; e=$?
  if [ $e = 1 ] && grep -qF '[violation]' "$out"; then
    bad=$(grep -F '❌' "$out" | grep -oE "${all// /|}" | sort -u | tr '\n' ','); [ -n "$bad" ] || [[ $inv == *' '* ]] || bad=$inv; fi
  w=$(count $seen "$out"); [ -z "$more" ] || { two=$(count $more "$out"); two=${two:-none}; }
  echo "SEARCH $f $st seed=$s exit=$e broken=[${bad%,}] signed=${w:-none} second=$two old=$(met staleReadSeen "$out") oldpass=$(met staleInPassSeen "$out") stops=$(met needlessStopSeen "$out") samples=$(samples "$out") $(ends "$s" "$out") seconds=$((SECONDS-t))"
  if [ -n "$bad" ] && [ "${f%@*}" = none ]; then tail -"${TRACE:-400}" "$out" | cut -c1-600
  elif [ $e -gt 1 ] || { [ $e = 1 ] && [ -z "$bad" ]; }; then tail -4 "$out" | cut -c1-300; fi; }
export -f named_one
# FAULT START PROPERTY: what each control has to break in at least one seed.
NAMEDFAULTS='look-highest-only startRefilled NamedLossSigned
below-place-skipped startLate NamedLossNotPassed
late-copy-not-read startLateRead NamedLossNotPassed
gap-above-place-uncompared startGap NamedLossSigned'
# The look after a recovery. The first start is wide, and the second one is near the two orders that come after the first
# place. In the third one the log loses its end again before the value is drawn. Under "by-start" a recovery goes back
# below the stored start, so the limit and the drawn value decide nothing there that the start does not. So these
# faults run at "own-copy", where they show. The form runs under the rule alone. The last fault is about the start's own
# work, so it runs under the rule: only the start's time says that the drawn value has to tell of the loss.
RECOVEREDFAULTS='place-time-anew@own-copy startRecovers RestoredLossNotPassed
place-above-limit-skipped@own-copy startRecovers RestoredLossNotPassed
limit-only-at-first-place@own-copy startBelowLimit NamedLossSigned
limit-not-read@own-copy startBelowLimit RestoredLossNotPassed
draw-from-standing-entry@own-copy startUsedAgain StoredReadLossTold
draw-without-starts startNearRestored PlaceReadLossTold'
# search_copy FAULT[@POSITION]: the model for a search, under the rule where no position is named. A position in the
# place of a fault is a control too.
search_copy() { case $1 in free|young-start|stored-start|stored-sum|own-place|served-start|own-copy) copy none gap-copy true single-own two "search.$1" "$1" ;;
    *@*) copy "${1%@*}" gap-copy true single-own two "search.$1" "${1#*@}" ;; *) copy "$1" gap-copy true single-own two "search.$1" ;; esac; }
# search_items FAULTS: a line for each search: the seeds of each start for the form, and for each control.
search_items() { local f st inv; { cut -d' ' -f2 <<< "$1" | sort -u | sed 's/.*/none:&:all/'; tr ' ' : <<< "$1"; } | while IFS=: read -r f st inv; do
    seeds "$st" | sed "s/^/$f:$st:$inv:/"; done; }
# searches NAME FAULTS: runs these searches and judges them. A search that the limit stops has its own line, "NO RESULT",
# and the step stays red. What needs that search is then not judged, so it gets no second line.
searches() { local s f st inv want o="$work/$1.search" rows="$work/out/$1.row" bad=0
  for f in none $(cut -d' ' -f1 <<< "$2" | sort -u); do search_copy $f || return 1; done
  search_items "$2" > "$work/$1.items"
  want=$(wc -l < "$work/$1.items"); export rows
  xargs -d '\n' -P "${P:-6}" -I{} bash -c 'o="$rows.$(tr -c "A-Za-z0-9\n" - <<< "$1")"; named_one "$1" > "$o" 2>&1
    [ -z "${LIVE:-}" ] || sed -n "s/^SEARCH /NOW &/p" "$o" >&3' _ {} < "$work/$1.items"
  cat "$rows".* > "$o"; grep '^SEARCH ' "$o"; grep -v '^SEARCH ' "$o"
  [ "$(grep -c '^SEARCH ' "$o")" = "$want" ] || { echo "BAD not each search gave a row"; bad=1; }
  local cut=' exit=(124|137) '; ! grep -qE "^SEARCH .*$cut" "$o" || bad=1
  grep -E "^SEARCH .*$cut" "$o" | sed -E 's/^SEARCH ([^ ]+) ([^ ]+) seed=([^ ]+) .*/NO RESULT \2 \3: limit, \1/; s/, none$//; s/, (.*)$/ (control \1)/'
  grep '^SEARCH none ' "$o" | grep -vE "( exit=0 |$cut)" && { echo "WRONG the form broke, or a search failed as a tool"; bad=1; }
  grep '^SEARCH ' "$o" | grep -vE "$cut" | grep -vE ' exit=0 broken=\[\] | exit=1 broken=\[[A-Za-z,]+\] ' && { echo "WRONG a search gave no result of its own"; bad=1; }
  while read -r f st inv; do
    grep -qE "^SEARCH none $st .*($cut| signed=[1-9])" "$o" || { echo "WRONG no search from $st reached the sign"; bad=1; }
    [[ $st != startBehind* ]] || grep -qE "^SEARCH none $st .*($cut| oldpass=[1-9])" "$o" || { echo "WRONG no pass from $st got an old message"; bad=1; }
    grep -qE "^SEARCH $f $st .*($cut|broken=\[([A-Za-z]+,)*$inv[],])" "$o" || { echo "WRONG $f did not break $inv from $st"; bad=1; }; done <<< "$2"
  grep -E '^SEARCH none .* second=(0|none) ' "$o" | grep -vE "$cut" && { echo "WRONG a search of the form never met what \"second\" counts"; bad=1; }
  full "$o" || bad=1; apart "$o" || bad=1
  echo "searches=$want"; return $bad; }
# ---- Orders near the stored start: an old answer in a lead's first seconds, a session that is behind, and a place that
# was written then. Each position has rows of its own, and so has each fault, at the position where nothing else finds the
# same loss. "none.by-start" is the rule. The orders of the own position, of the judgement by each message's own copy and
# of what the stored start decides (STARTNEW) have rows from "stored-sum" on.
STARTNEW='^rs(Owed|GapNumber|TwoDays|LateLands|ShortCut|LaterPass|Floor|WalkPastGap|SignLate|LimitStart|SlowRecovery|SecondRead|StartGone|NoteStart|NoteThird|NoteOlder|NoteNewer|UndatedSign|LateOwed|AgedPass|AgedPlace|Ended|MarkAgain|SinceAgain|OlderGap|MarkStandsIn|StartEnded|SinceUnsent|SinceUnanswered|SinceReadBack|SinceBoth|MarkFull|NoCopy)[A-Z]'
START_ALWAYS=rsUntoldReadNoStopOrder,rsOldReadNoLossOrder,rsRowBetweenToldOrder,rsPlaceCheckedSignedOrder,rsPlaceConfirmedSignedOrder,rsPassRunningSignedOrder,rsPassReceivedSignedOrder,rsOldReadLowerSignedOrder,rsOldReadComparedSignedOrder,rsOldReadDueSignedOrder
START_UNSEEN=rsPassOldOwnerUnseenOrder,rsPassMarkMovedUnseenOrder,rsPassTwoOwnersUnseenOrder
START_TOLD=rsPassOldOwnerToldOrder,rsPassMarkMovedToldOrder,rsPassTwoOwnersToldOrder
# From "stored-sum" on.
SUM_ALWAYS=$START_ALWAYS,$START_TOLD,rsUntoldReadSignedOrder,rsUntoldTwiceSignedOrder,rsSumAgainNoStopOrder,rsPassNextOwnerSignedOrder
SUM_ALWAYS=$SUM_ALWAYS,rsTwoDaysStartOrder,rsLaterPassToldOrder,rsFloorToldOrder,rsWalkPastGapToldOrder,rsLimitStartSignedOrder,rsStartGoneSignedOrder,rsStartEndedSignedOrder
# A message of which no copy can be made brings each session one entry at each of these positions.
SUM_ALWAYS=$SUM_ALWAYS,rsNoCopyNextToldOrder,rsNoCopyBehindToldOrder,rsNoCopyBackToldOrder
# The start passes what a session is owed, and what the own position keeps.
OWED_UNSEEN=rsOwedMarkUnseenOrder,rsOwedGapUnseenOrder,rsOwedLostCopyUnseenOrder,rsOwedCopyUnseenOrder
OWED_TOLD=rsOwedMarkToldOrder,rsOwedGapToldOrder,rsOwedLostCopyToldOrder,rsOwedCopyToldOrder
# A mark below the message, with a higher number in the row.
BELOW_UNSEEN=rsOwedBelowCopyUnseenOrder,rsOwedFullUnseenOrder
BELOW_TOLD=rsOwedBelowCopyToldOrder,rsOwedFullToldOrder
# A late copy brings that number after the start has passed the message.
LATE_UNSEEN=rsLateLandsUnseenOrder,rsShortCutUnseenOrder
LATE_TOLD=rsLateLandsToldOrder,rsShortCutToldOrder
TIME_SIGNED=rsLimitStartNextSignedOrder,rsSlowRecoverySignedOrder
TIME_UNSEEN=rsLimitStartNextUnseenOrder,rsSlowRecoveryUnseenOrder
# A recovery by the note alone passes a loss that only the stored list knows, or the earlier one of two losses under one
# value. By the start's time it tells of it.
NOTE_UNTOLD=rsNoteStartUntoldOrder,rsNoteThirdUntoldOrder,rsNoteOlderUntoldOrder,rsNoteNewerUntoldOrder
NOTE_SIGNED=rsNoteStartSignedOrder,rsNoteThirdSignedOrder,rsNoteOlderSignedOrder,rsNoteNewerSignedOrder
# Ended mail between the start and the place. Up to "own-copy" the lost message in the stored list is a sign in both
# orders. "by-start" is silent in the first one: an older gap spares its session. What closes that is the time at which a
# gap was stored, and this model has no clock for it. The second one needs the gap for a session that is behind.
ENDED_TOLD=rsOlderGapToldOrder,rsMarkStandsInToldOrder
ENDED_UNTOLD=rsOlderGapUntoldOrder
# A session that is behind gets the gap too, and its mark owes the one that a full mailbox refuses.
MARK_TOLD=rsMarkStandsInToldOrder,rsMarkFullTakenOrder,rsMarkFullToldOrder
# The log has aged past what a session, or the slice, still has to get.
AGED_OLD=rsAgedPassUnseenOrder,rsAgedPlaceRowOrder
AGED_TOLD=rsAgedPassToldOrder,rsAgedPlaceToldOrder
# The gap without a number counts once it is answered or read back.
SENT_TOLD=rsSinceUnsentToldOrder,rsSinceUnansweredStaysOrder,rsSinceReadBackOrder,rsSinceBothOnceOrder
START_RULE=$NOTE_SIGNED,$AGED_TOLD,$SENT_TOLD,$MARK_TOLD,rsLateOwedToldOrder,rsSlowRecoveryToldOrder,rsEndedToldOrder,rsMarkAgainSparedOrder,rsSinceAgainToldOrder,$ENDED_UNTOLD
# FAULT POSITION GREEN RED.
STARTROWS="takeover-from-place stored-start rsPassNextOwnerUnseenOrder,$START_UNSEEN rsPassNextOwnerSignedOrder,$START_TOLD
start-in-first-minute stored-start rsPassNextOwnerUnseenOrder,rsPassRunningUnseenOrder,rsPassReceivedUnseenOrder,$START_UNSEEN rsPassNextOwnerSignedOrder,rsPassRunningSignedOrder,rsPassReceivedSignedOrder,$START_TOLD
mark-beyond-start stored-start rsPassMarkMovedUnseenOrder,rsPassOldOwnerToldOrder rsPassMarkMovedToldOrder
start-kept-as-place stored-start rsPassTwoOwnersUnseenOrder,rsPassOldOwnerToldOrder rsPassTwoOwnersToldOrder
place-check-skipped stored-start rsPlaceCheckedUntoldOrder,rsPlaceConfirmedUntoldOrder rsPlaceCheckedSignedOrder,rsPlaceConfirmedSignedOrder
place-number-not-read stored-start rsPlaceConfirmedUntoldOrder,rsPlaceCheckedSignedOrder rsPlaceConfirmedSignedOrder
sum-ignored stored-sum rsUntoldReadUntoldOrder,rsUntoldTwiceUntoldOrder rsUntoldReadSignedOrder,rsUntoldTwiceSignedOrder
pass-read-uncompared stored-sum rsPassNextOwnerUnseenOrder,rsPassRunningUnseenOrder,rsPassReceivedUnseenOrder rsPassNextOwnerSignedOrder,rsPassRunningSignedOrder,rsPassReceivedSignedOrder
counts-when-handled stored-sum rsPassReceivedUnseenOrder,rsPassNextOwnerSignedOrder rsPassReceivedSignedOrder
own-read-below-skipped young-start rsOldReadLowerUnseenOrder,rsOldReadComparedUnseenOrder,rsOldReadDueUnseenOrder,rsPassNextOwnerSignedOrder rsOldReadLowerSignedOrder,rsOldReadComparedSignedOrder,rsOldReadDueSignedOrder
passed-by-start stored-sum rsRowBetweenUntoldOrder rsRowBetweenToldOrder
start-past-owed own-copy $OWED_UNSEEN $OWED_TOLD
mark-above-start-counts own-copy rsOwedMarkUnseenOrder,rsOwedGapToldOrder rsOwedMarkToldOrder
unanswered-gap-counts own-copy rsOwedGapUnseenOrder,rsOwedLostCopyUnseenOrder,rsOwedCopyToldOrder rsOwedGapToldOrder,rsOwedLostCopyToldOrder
unanswered-copy-counts own-copy rsOwedCopyUnseenOrder,rsOwedGapToldOrder rsOwedCopyToldOrder
start-waits-for-marks own-copy rsTwoDaysWaitsOrder rsTwoDaysStartOrder
pass-by-row-number own-copy $BELOW_UNSEEN,rsLateLandsUnseenOrder,rsOwedMarkToldOrder $BELOW_TOLD,rsLateLandsToldOrder
later-pass-by-row-number own-copy rsLaterPassUnseenOrder,rsLateLandsToldOrder rsLaterPassToldOrder
pass-takes-short-cut own-copy rsShortCutUnseenOrder,rsLateLandsToldOrder rsShortCutToldOrder
floor-by-number own-copy rsFloorUnseenOrder,rsLaterPassToldOrder rsFloorToldOrder
cover-by-number own-copy rsGapNumberUnseenOrder,rsOwedBelowCopyToldOrder rsGapNumberToldOrder
unanswered-gap-forgotten own-copy rsOwedFullUnseenOrder,rsOwedBelowCopyToldOrder rsOwedFullToldOrder
walk-ends-at-gap own-copy rsWalkPastGapNeedlessOrder,rsOwedMarkToldOrder rsWalkPastGapToldOrder
stopped-slice-skips-late-copy own-copy rsSignLateUnnotedOrder rsSignLateNotedOrder
look-leaves-start-out own-copy rsLimitStartUnseenOrder,rsLimitStartNextSignedOrder rsLimitStartSignedOrder
start-time-from-log own-copy rsLimitStartNextUnseenOrder,rsLimitStartSignedOrder rsLimitStartNextSignedOrder
start-set-before-first-place own-copy rsSlowRecoveryUnseenOrder,rsLimitStartNextSignedOrder rsSlowRecoverySignedOrder
no-restart-after-sum own-copy rsSecondReadStopOrder rsSecondReadToldOrder
start-check-skipped own-copy rsStartGoneLaterOrder rsStartGoneSignedOrder
draw-without-starts by-start $NOTE_UNTOLD,rsUndatedSignOrder,rsLateOwedUntoldOrder,rsSlowRecoverySignedOrder $NOTE_SIGNED,rsUntoldReadSignedOrder,rsLateOwedToldOrder,rsSlowRecoveryToldOrder
mark-waits-for-pass by-start rsMarkAgainNeedlessOrder,rsEndedToldOrder rsMarkAgainSparedOrder
copy-number-hides-age by-start rsAgedPassUnseenOrder,rsAgedPlaceOpenOrder $AGED_TOLD
age-by-log-place by-start rsAgedPlaceOpenOrder,rsAgedPassToldOrder rsAgedPlaceToldOrder
ended-sum-tells-nobody by-start rsEndedUntoldOrder,rsAgedPassToldOrder rsEndedToldOrder
ended-sum-never-done by-start rsEndedStaysOrder,rsAgedPassToldOrder rsEndedToldOrder
gap-forgotten by-start rsEndedTwiceOrder,rsAgedPassToldOrder rsEndedToldOrder
open-gap-not-sought by-start rsSinceAgainTwiceOrder,rsAgedPassToldOrder rsSinceAgainToldOrder
numbered-gap-spares by-start rsEndedUntoldOrder,rsAgedPassToldOrder rsEndedToldOrder
sent-gap-counts by-start rsSinceUnsentUntoldOrder,rsSinceUnansweredPassedOrder,rsSinceReadBackOrder rsSinceUnsentToldOrder,rsSinceUnansweredStaysOrder
no-condition by-start rsSinceBothTwiceOrder,rsSinceReadBackOrder rsSinceBothOnceOrder
any-mark-stands-in by-start rsMarkStandsInUntoldOrder,rsSinceUnsentToldOrder rsMarkStandsInToldOrder
refused-gap-holds-place by-start rsMarkFullStaysOrder,rsMarkStandsInToldOrder rsMarkFullTakenOrder
refused-gap-forgotten by-start rsMarkFullUntoldOrder,rsMarkStandsInToldOrder rsMarkFullToldOrder
rewrite-drops-owed-gap by-start rsMarkFullUntoldOrder,rsMarkFullTakenOrder rsMarkFullToldOrder
no-copy-silent by-start rsNoCopyNextUnseenOrder,rsOwedMarkToldOrder rsNoCopyNextToldOrder
no-copy-told-twice by-start rsNoCopyNextTwiceOrder,rsNoCopyBehindTwiceOrder,rsNoCopyBackTwiceOrder,rsOwedMarkToldOrder rsNoCopyNextToldOrder,rsNoCopyBehindToldOrder,rsNoCopyBackToldOrder
sum-ignored by-start rsStartEndedUntoldOrder rsStartEndedSignedOrder"
start_rows() { local mod=wayALossNearStartOrders all one two f at green red
  all=$(runs "$near" $mod 'Order$'); one=$(grep -vE "^rsSum|$STARTNEW" <<< "$all"); two=$(grep -v '^rsUntoldTwice' <<< "$one")
  want none.free $mod "$START_ALWAYS,rsUntoldReadUntoldOrder,rsPassNextOwnerUnseenOrder,$START_UNSEEN" $two || return 1
  want none.young-start $mod "$START_ALWAYS,rsUntoldReadUntoldOrder,rsPassNextOwnerSignedOrder,$START_UNSEEN" $two || return 1
  want none.stored-start $mod "$START_ALWAYS,rsUntoldReadUntoldOrder,rsUntoldTwiceUntoldOrder,rsPassNextOwnerSignedOrder,$START_TOLD" $one || return 1
  want none.stored-sum $mod "$SUM_ALWAYS,rsSumAfterLookStopOrder,$OWED_UNSEEN,$BELOW_UNSEEN,$LATE_UNSEEN,$TIME_UNSEEN,rsGapNumberUnseenOrder,rsSignLateUnnotedOrder,rsSecondReadStopOrder,$NOTE_UNTOLD,$AGED_OLD,$ENDED_TOLD,rsEndedSignedOrder" $all || return 1
  want none.own-place $mod "$SUM_ALWAYS,rsSumAfterLookNoStopOrder,$OWED_TOLD,$BELOW_UNSEEN,$LATE_UNSEEN,$TIME_SIGNED,rsGapNumberUnseenOrder,rsSignLateUnnotedOrder,rsSecondReadToldOrder,$NOTE_UNTOLD,$AGED_OLD,$ENDED_TOLD,rsEndedSignedOrder,rsMarkAgainSparedOrder" $all || return 1
  want none.served-start $mod "$SUM_ALWAYS,rsSumAfterLookNoStopOrder,$OWED_TOLD,$BELOW_TOLD,$LATE_UNSEEN,$TIME_SIGNED,rsGapNumberCopiedOrder,rsSignLateUnnotedOrder,rsSecondReadToldOrder,$NOTE_UNTOLD,$AGED_OLD,$ENDED_TOLD,rsEndedSignedOrder" $all || return 1
  want none.own-copy $mod "$SUM_ALWAYS,rsSumAfterLookNoStopOrder,$OWED_TOLD,$BELOW_TOLD,$LATE_TOLD,$TIME_SIGNED,rsGapNumberToldOrder,rsSignLateNotedOrder,rsSecondReadToldOrder,$NOTE_UNTOLD,$AGED_OLD,$ENDED_TOLD,rsEndedSignedOrder,rsMarkAgainSparedOrder" $all || return 1
  want none.by-start $mod "$SUM_ALWAYS,rsSumAfterLookNoStopOrder,$OWED_TOLD,$BELOW_TOLD,$LATE_TOLD,rsLimitStartNextSignedOrder,rsGapNumberToldOrder,rsSignLateNotedOrder,rsSecondReadToldOrder,$START_RULE" $all || return 1
  while read -r f at green red; do want "$f.$at" $mod "$green" ${green//,/ } ${red//,/ } || return 1; done <<< "$STARTROWS"; }
# FAULT START PROPERTY, as in "named". From "startBehindNear" the message that the place says was read is lost untold
# without the sum. From "startBehindPass" the next owner begins behind an old message. From "startBehindOwed" the owner
# still owes s2 the message at 3: "stored-sum" lets the start pass it, and each of the two other positions and of the
# four faults lets a number stand in for its copy. From "startBehindAged" that message has ended by its age before the
# pass of s2 went on. Without the starts a recovery passes a loss that only the stored list knows.
STARTFAULTS='place-without-look startBehindWide AtLeastOnce
stored-start startBehindNear PlaceReadLossTold
sum-ignored startBehindNear PlaceReadLossTold
young-start startBehindPass AtLeastOnce
stored-sum startBehindOwed AtLeastOnce
own-place startBehindOwed AtLeastOnce
served-start startBehindOwed AtLeastOnce
pass-by-row-number startBehindOwed AtLeastOnce
later-pass-by-row-number startBehindOwed AtLeastOnce
pass-takes-short-cut startBehindOwed AtLeastOnce
floor-by-number startBehindOwed AtLeastOnce
draw-without-starts startBehindNear PlaceReadLossTold
copy-number-hides-age startBehindAged AtLeastOnce'
# The searches from one start stay in one part: `apart` compares their seeds and their draws, and each control is judged
# beside the form from the same start.
start() { local f bad=0 starts faults; local -x LIVE="$work/start.want"; start_rows > "$LIVE" || return 1
  part "$LIVE" || return 1
  starts=$(cut -d' ' -f2 <<< "$STARTFAULTS" | sort -u | share | tr '\n' ' ')
  [ -n "$starts" ] || { echo "BAD part $PART has no search"; return 1; }
  faults=$(awk -v on=" $starts" 'index(on, " " $2 " ")' <<< "$STARTFAULTS")
  echo "PART $PART searches=$(search_items "$faults" | wc -l) of=$(search_items "$STARTFAULTS" | wc -l) starts=$starts"
  echo "NOW PART $PART rows=$(wc -l < "$LIVE") searches=$(search_items "$faults" | wc -l) starts=$starts" >&3
  for f in $(cut -f1 "$work/start.want" | sort -u); do copy "${f%%.*}" gap-copy true single-own two "$f" "${f#*.}" || return 1; done
  judge start strict || bad=1; searches start "$faults" || bad=1; return $bad; }

# "both" judges the rows of "start" that the order of two gaps in flight can change, with the wants of "start". The
# control "old-time" puts the ten minutes back, in which the hub server drops the first write: then nothing is refused,
# and Once has to be red.
both() { local f mod=wayALossNearStartOrders d="$work/v/old-time.by-start/way_a_loss_near.qnt"
  start_rows > "$work/both.all" || return 1
  awk -F'\t' '$1 == "none.by-start" || $1 == "no-condition.by-start" || $1 == "sent-gap-counts.by-start"' "$work/both.all" > "$work/both.want"
  want old-time.by-start $mod no rsSinceBothOnceOrder rsSinceBothTwiceOrder >> "$work/both.want" || return 1
  for f in none.by-start no-condition.by-start sent-gap-counts.by-start; do
    copy "${f%%.*}" gap-copy true single-own two "$f" "${f#*.}" || return 1; done
  copy none gap-copy true single-own two old-time.by-start by-start || return 1
  sed -i 's/^        pause("r2").then(resume("r1")).then(rsAlive("r1")).then(takeover("r1")).then(rsOldRows("r1")))$/        secondTakeover.then(rsOldRows("r1")))/' "$d"
  [ "$(diff "$near" "$d" | grep -c '^>')" = 1 ] || { echo "BAD the control is not one line"; return 1; }
  echo "rows by tag:"; cut -f1 "$work/both.want" | sort | uniq -c; judge both strict; }

named() { searches named "$NAMEDFAULTS"; }
recovered() { searches recovered "$RECOVEREDFAULTS"; }

# ---- The orders of a loss value: the scripts with their planted faults, and a search from seven starts.
VALUEFORM=valueBeforeToldOrder,valueBeforeZeroToldOrder,valueSignedGoesOnOrder,valueSignedHourToldOrder,valueUsedAgainToldOrder
# Fan-out's bucket has gone back, without a loss in the log and with one. The last but one shows a known limit.
VALUEFORM=$VALUEFORM,valueCarriedNoGapOrder,valueCarriedMovedNoGapOrder,valueTimeNoGapOrder,valuePlaceOnlyNoGapOrder,valueEndedKeepsOrder,valueUnplacedKeepsOrder,valueNoCopyNewValueOrder,valueReusedGapOrder,valueNumberNoStopOrder
VALUEFORM=$VALUEFORM,valueOwedToldOrder,valueOwedEmptyToldOrder,valueOwedStartToldOrder,valueKeyStaysOrder,valueLaterLossSignedOrder,valueReturnedSignedOrder,valueAbovePlaceCounterexample,valueAtPlaceToldOrder
# The recovery takes each list of a session, or the newest one alone.
NOLISTS=valueNoListsToldOrder,valueNoListsLateToldOrder,valueNoListsYoungToldOrder,valueOneListToldOrder
VALUEFORM=$VALUEFORM,$NOLISTS,valueRenewedOpenOrder,valueKeptClosedOrder,valueOlderMissedOpenOrder,valueRenewedTwiceClosedOrder
# FAULT GREEN RED: the runs that the fault turns, and those of the same order that keep their colour. The fault
# "key-without-comparison" ends in a needless stop, and each other fault of the key in silence or a needless word.
VALUEROWS="through-from-store-last valueBeforeUnseenOrder,valueSignedUnseenOrder,valueSignedHourUnseenOrder valueBeforeToldOrder,valueBeforeZeroToldOrder,valueSignedGoesOnOrder,valueSignedHourToldOrder
old-sign-counts valueSignedStaysOrder,valueBeforeToldOrder valueSignedGoesOnOrder
draw-from-standing-entry valueUsedAgainUntoldOrder valueUsedAgainToldOrder
served-copy-settles-nothing valueCarriedNeedlessGapOrder,valueTimeNoGapOrder valueCarriedNoGapOrder,valueCarriedMovedNoGapOrder
earlier-time-settles-nothing valueTimeNeedlessGapOrder,valueCarriedNoGapOrder,valueCarriedMovedNoGapOrder valueTimeNoGapOrder
key-draws-always valueCarriedNeedlessValueOrder valueCarriedNoGapOrder
ended-draws-value valueEndedDrawsOrder,valueUnplacedDrawsOrder valueEndedKeepsOrder,valueUnplacedKeepsOrder
earlier-copy-by-number valueReusedUnseenOrder valueReusedGapOrder
earlier-number-is-sign valueNumberStopOrder valueNumberNoStopOrder
key-without-comparison valueOwedSignedOrder,valueOwedEmptySignedOrder valueOwedToldOrder,valueOwedEmptyToldOrder
copy-value-though-gone valueOwedUnseenOrder,valueOwedEmptyUnseenOrder valueOwedToldOrder,valueOwedEmptyToldOrder
young-place-ended valueOwedStartKeptOrder valueOwedStartToldOrder
copy-value-wins valueCopyWinsOrder valueKeyStaysOrder
place-without-look valueLaterLossLateOrder,valueReturnedUnseenOrder,valueReachedToldOrder,valueReachedYoungerOrder,valueReachedLaterOrder,valueReachedBelowOrder valueLaterLossSignedOrder,valueReturnedSignedOrder
no-list-no-loss-gap valueNoListsSilentOrder,valueOneListSilentOrder $NOLISTS
open-start-missing valueRenewedClosedOrder,valueKeptClosedOrder,valueRenewedTwiceClosedOrder,valueOlderMissedLateOrder valueRenewedOpenOrder,valueOlderMissedOpenOrder
open-start-by-first-writing valueRenewedClosedOrder,valueKeptClosedOrder,valueRenewedTwiceClosedOrder,valueOlderMissedLateOrder valueRenewedOpenOrder,valueOlderMissedOpenOrder
open-start-always valueKeptOpenOrder,valueRenewedOpenOrder,valueOlderMissedOpenOrder valueKeptClosedOrder,valueRenewedTwiceClosedOrder"
# FAULT START PROPERTY, as in "named". Three of them show only where the start does not decide (RECOVEREDFAULTS).
VALUEFAULTS='through-from-store-last startValueBefore LostAboveThrough
through-from-store-last startValueSigned LostAboveThrough
old-sign-counts startValueSigned OldSignEnds
served-copy-settles-nothing@own-copy startValueBucket NoGapWithoutLogLoss
look-without-later-copies@own-copy startValueBucket StoredReadLossTold
key-draws-always startValueBucket NoNeedlessValue
look-without-later-copies@own-copy startValueAfter StoredReadLossTold
key-without-comparison startValueTable LostKeyNew
copy-value-though-gone startValueTable LostKeyTold
sign-after-key-value startValueTable SignOnlyAfterLoss
no-list-no-loss-gap startValueNoList NoListRecoveryTold
key-by-start startValueBetween LostKeyTold'
# The orders that the rule brought: a loss between the start and the place, a stale answer to the key's table, and the
# stop that nobody needed. They run at "own-copy" (".rule") and at "by-start" (".start"). FAULT GREEN RED.
VALUERULE='^value(Between|KeyStale|OldRead|NoRead)[A-Z]'
VALUERULEROWS="none valueBetweenToldOrder,valueKeyStaleSignedOrder,valueKeyStaleNextSignedOrder,valueOldReadNeedlessStopOrder,valueNoReadNoStopOrder valueBetweenUntoldOrder,valueKeyStaleUntoldOrder,valueKeyStaleNextUntoldOrder,valueNoReadNeedlessSignOrder
key-by-start valueBetweenUntoldOrder valueBetweenToldOrder
limit-not-read valueKeyStaleUntoldOrder,valueKeyStaleNextSignedOrder valueKeyStaleSignedOrder
limit-only-at-first-place valueKeyStaleNextUntoldOrder,valueKeyStaleSignedOrder valueKeyStaleNextSignedOrder
sign-after-key-value valueNoReadNeedlessSignOrder valueNoReadNoStopOrder"
value_rows() { local f green red mod=wayALossNearValueOrders
  want none $mod "$VALUEFORM" $(runs "$near" $mod '(Order|Counterexample)$' | grep -vE "$VALUERULE") || return 1
  while read -r f green red; do want $f $mod "$green" ${green//,/ } ${red//,/ } || return 1; done <<< "$VALUEROWS"
  [ "$(sed -n 1p <<< "$VALUERULEROWS" | cut -d' ' -f2- | tr ' ,' '\n\n' | sort)" = "$(runs "$near" $mod "$VALUERULE" | sort)" ] || { echo "BAD the rule's rows do not name each of its runs" >&2; return 1; }
  while read -r f green red; do want $f.rule $mod "$green" ${green//,/ } ${red//,/ } && want $f.start $mod "$green" ${green//,/ } ${red//,/ } || return 1; done <<< "$VALUERULEROWS"; }
lossvalue() { local f bad=0 at; value_rows > "$work/lossvalue.want" || return 1
  for f in $(cut -f1 "$work/lossvalue.want" | sort -u); do at=$OLD_AT; case $f in *.rule) at=own-copy ;; *.start) at=by-start ;; esac
    copy ${f%.*} gap-copy true single-own two $f $at || return 1; done
  judge lossvalue strict || bad=1; searches lossvalue "$VALUEFAULTS" || bad=1; return $bad; }

# ---- The five repairs of the lists: the number that a list rests on, a whole list over the session's own end, a list
# that goes back, a lost list before and after fan-out's place has passed it, and a first start below the log's end. This
# step has the new runs and faults, and of the other steps and faults only the rows that one of these repairs reaches.
# It runs the cases under the look "off" and under "gap-copy", the one-session rows, the orders near a loss value that
# have a lost list, and that search. FAULT GREEN RED, with "-" for no run.
LISTNEW='rests-on-newest-writing rsRestsOnNewestFaultControl rsRestsOnFirstWritingCaseTest
whole-rests-on-newest rsWholeRestsOnEndFaultControl rsWholeRestsOnNoneCaseTest
back-rests-on-none rsBackRestsOnNoneFaultControl rsChangedBackNotNewCaseTest
gone-before-place rsGoneBeforePlaceFaultControl rsListNotMissedYetCaseTest
answer-hides-loss rsAnswerHidesLossFaultControl rsListNotMissedYetCaseTest
first-start-at-end rsFirstStartAtEndFaultControl rsFirstStartBelowEndCaseTest'
LISTFAULTS='list-no-condition - rsTwoListsCaseTest
began-by-rests-on rsBeganByRestsOnFaultControl rsNinetyRowLostCaseTest,rsRowLostAfterRenewalCaseTest
began-by-first-seq rsBeganByFirstSeqFaultControl rsNinetyRowLostCaseTest,rsRowLostAfterRenewalCaseTest
began-across-log-identities rsBeganOtherLogFaultControl rsRowLostAcrossLogsCaseTest,rsNinetyOtherLogCaseTest
began-missing rsBeganMissingFaultControl rsNinetyBeganMissingCaseTest
began-unreadable rsBeganUnreadableFaultControl rsNinetyBeganUnreadableCaseTest
began-predecessor-from-log rsBeganFromLogFaultControl rsNinetyHeaderNamesLostRowCaseTest
began-from-new-place rsBeganFromNewPlaceFaultControl rsNinetyPlaceLostCaseTest
every-missing-row-lost rsMissingRowLostFaultControl rsRowNeverWrittenCaseTest
new-despite-mailbox rsNewDespiteMailboxFaultControl rsNoneBeforeOtherLogCaseTest
none-before-counts-at-zero rsCountsAtZeroFaultControl rsRowAndPlaceLostCaseTest,rsBucketEmptiedNoGapCaseTest
end-counts-as-new rsEndCountsAsNewFaultControl rsEndBackNotNewCaseTest
written-back-is-new rsWrittenBackIsNewFaultControl rsRenewedBackNotNewCaseTest
list-back-keeps-first rsListKeepsFirstFaultControl rsEndGoesBackCaseTest,rsRenewedListBackCaseTest
handover-loses-first-number rsHandoverLosesNumberFaultControl rsHandoverKeepsNumberNewLogCaseTest,rsHandoverKeepsNumberSameLogCaseTest
handover-keeps-taken-number rsHandoverTakenNumberFaultControl rsHandoverNumberTakenCaseTest
back-as-list rsHandoverBackAsListFaultControl rsHandoverGoesBackCaseTest
handover-not-back rsHandoverNotBackFaultControl rsHandoverGoesBackCaseTest
handover-time-from-writing rsHandoverNewTimeFaultControl rsHandoverGoesBackCaseTest
copy-identity-before-gap rsCopyBeforeGapFaultControl rsHandoverGoesBackCaseTest
old-answer-counts rsOldAnswerCountsFaultControl rsAnswerBeforeStartLossCaseTest,rsAnswerBeforeBucketLossCaseTest
list-beside-lost rsLostListBackFirstCaseTest,rsListBesideLostFaultControl rsNoListBesideLostCaseTest,rsNoListAfterLogBackCaseTest
standing-list-gone rsStandingListGoneFaultControl rsStandingListDrawsNoGapCaseTest
gap-without-cause rsGapWithoutCauseFaultControl rsStandingListDrawsNoGapCaseTest
join-forgets-older rsForgottenLossFaultControl rsJoinKeepsOlderLossCaseTest
join-keeps-gap-id - rsLostListJoinsFreshIdCaseTest
host-forgets-gaps - rsGapAgainAfterReconnectCaseTest,rsPageListTwicePageCaseTest
list-gap-beside-log - rsListTakenCaseTest
list-gap-by-id rsListGapByIdFaultControl rsPageThenListTellsTwiceCaseTest,rsPageListTwicePageCaseTest,rsHostPageThenListCaseTest
list-gap-each-time - rsSameListAgainTellsNothingCaseTest,rsPageListTwicePageCaseTest
list-gap-from-now - rsListLossStartCaseTest
list-gap-not-saved rsListGapNotSavedFaultControl rsListThenPageTellsOnceCaseTest,rsListGapConfirmedCaseTest,rsHostListThenPageCaseTest'
LISTNEWCASES='RestsOnFirstWriting WholeRestsOnNone ChangedBackNotNew ListNotMissedYet ListMissedOncePassed FirstStartBelowEnd FirstStartShortLog'
LISTCASES='ListLossStart AnswerBeforeStartLoss AnswerAfterStartLoss AnswerBeforeBucketLoss NoListBesideLost LostListBackFirst LostListJoinsFreshId
ThreeNoticesTwoJoins JoinKeepsOlderLoss PageThenListTellsTwice ListThenPageTellsOnce SameListAgainTellsNothing PageListTwicePage
NextLostListTellsJoined ListGapConfirmed ListTaken StandingListDrawsNoGap NoListAfterLogBack NoPlaceTwoGaps NoPlaceOneGap NoPlaceStoodStill
ListMissingAfterBucketLoss NoTimeOfEndedEntry SkippedMessageStaysTold PlaceLostKeepsRows PlaceLostNoCopyTwice RowAndPlaceLost RowAndPlaceLostNextCopy
RowLostBelowList RowAndPlaceLostNew NoneBeforeOtherLog OwnWaits OwnAfterMinute RenewedHandoverMinute ExpiryReplacedMailbox RecopyReopensMailbox
TwoLists PageGapLimitMore PageCutOwnGap PageCutThenRest PageCutFoundGap PageCutJoinedGap NewEntryAtThrough NewEntryBelowThrough ClipKeepsOthersLog
FirstReaderHighest AboveRowWritesNothing AboveRowThenWritten RestoredHandoverStillRead OnlyLogConfirmationAllowsList GiveAgainOfReplaced
GiveAgainOfReplacedWritesNothing GivenAgainPassesWaitingGap GivenAgainAfterMinute GivenAgainPassesCutGap GivenAgainLowestFirst ListMissingAtLook
WholeAcrossLogs WholeWithNull NewLogBesidePresence EndGoesBack ListRowLoss ChainGapFirst ChainGapStored RowLostFirst RowLostTold SecondEntryHasNoCause
RowNeverWritten RowLostAcrossLogs RowLostAfterRenewal RunningOwnerWritesRow RunningOwnerReadsFirst RunningOwnerNoGap NewOwnerHoldsNoRow
PlaceLostRunningOwner BeganResetToZero BeganResetEachHour BeganSetAnewIsCause RenewedBackNotNew FirstListBackIsNew EndBackNotNew HandoverGoesBack
HandoverKeepsNumberNewLog HandoverKeepsNumberSameLog HandoverNumberTaken LossDealtToldOnce GiveAgainInReplaced GiveAgainNeedsName GiveAgainAfterFinish
WholeWanted WholeStored WholeAfterMove LateWholeAfterEnd LateWholeThenBack LateWholeOverHandover WholeBeforeHandover WholeAfterOtherList
WholeHearsNewLast WholeAfterRenewal WholeWithoutField NinetyRowLost NinetyOtherLog NinetyBeganMissing NinetyBeganUnreadable NinetyBeganLater
NinetyHeaderNamesLostRow NinetyPlaceLost ListGoesBack RenewedListBack ListRenewed BucketEmptiedNoGap GapAgainAfterReconnect HostListThenPage
HostPageThenList'
LISTONE='noted-one-low wayATinyLossRuns gapNotedLowFaultTest
gap-only-in-answer wayATinyLossRuns gapNotedOnlyInAnswerFaultTest
began-by-rests-on wayARuns beganByRestsOnFaultRow
first-list-starts-at-zero wayARuns firstListAtZeroFaultRow
written-back-as-new wayARuns writtenBackAsNewFaultRow
zero-row-no-gap wayARuns zeroRowNoGapFaultRow'
lists_rows() { local f green red x c=() mod=wayAReadService val=wayALossNearValueOrders silent=valueNoListsSilentOrder,valueOneListSilentOrder
  for x in $LISTNEWCASES $LISTCASES; do c+=("rs${x}CaseTest"); done
  want none.batch $mod all "${c[@]}" && want none.gap-copy $mod all "${c[@]}" && want none.batch $mod no $(cut -d' ' -f2 <<< "$LISTNEW") || return 1
  while read -r f green red; do want "$f.batch" $mod "${green/#-/no}" ${green//[-,]/ } ${red//[-,]/ } || return 1; done <<< "$LISTNEW"$'\n'"$LISTFAULTS"
  want none.one wayATinyLossRuns all signInAfterLossCaseTest gapNotedCaseTest noListNoCopyCaseTest || return 1
  want none.one wayARuns all firstListCaseRow firstListEndedCaseRow restoredCaseRow restoredGapAloneCaseRow restoredNewCaseRow beganCaseRow || return 1
  while read -r f mod x; do want "$f.one" "$mod" all $x && want none.one "$mod" no $x || return 1; done <<< "$LISTONE"
  want none.near $val "$NOLISTS,valueRenewedOpenOrder,valueKeptClosedOrder,valueOlderMissedOpenOrder,valueRenewedTwiceClosedOrder" ${NOLISTS//,/ } valueRenewedOpenOrder valueKeptClosedOrder valueOlderMissedOpenOrder valueRenewedTwiceClosedOrder ${silent//,/ } || return 1
  want no-list-no-loss-gap.near $val $silent ${silent//,/ } ${NOLISTS//,/ }; }
lists() { local f bad=0; lists_rows > "$work/lists.want" || return 1
  for f in $(cut -f1 "$work/lists.want" | sort -u); do
    case $f in none.gap-copy) copy none gap-copy true batch two $f "$OLD_AT" ;; *.near) copy ${f%.*} gap-copy true single-own two $f "$OLD_AT" ;;
      *.one) copy ${f%.*} off false single-own one $f ;; *) copy ${f%.*} off false batch two $f ;; esac || return 1; done
  judge lists || bad=1; searches lists 'no-list-no-loss-gap startValueNoList NoListRecoveryTold' || bad=1; return $bad; }

# ---- The seeds at which a search broke version 5g or 5h, one sample each. None may break now. A version with other
# steps or other scripts takes another way from the same seed, so this says less than an order of its own does. At
# "own-copy" the steps are those of version 5j.
KNOWN="startRecovers:0x398c6 startRecovers:0x61c54a startBelowLimit:0x5eb46f startUsedAgain:0x688431 startValueBefore:0x12e486e startValueSigned:0x12e486e startValueTable:0xa67628 startValueTable:0x49c5df startValueTable:0x133239f"
known() { local x at bad=0 o="$work/known.search"; search_copy none && search_copy none@own-copy || return 1
  for x in $KNOWN; do for at in none none@own-copy; do SAMPLES=1 named_one "$at:${x%:*}:all:${x#*:}"; done; done > "$o" 2>&1; cat "$o"
  [ "$(grep -cE '^SEARCH none(@own-copy)? .* exit=0 broken=\[\] ' "$o")" = $((2 * $(wc -w <<< "$KNOWN"))) ] || { echo "WRONG a known seed broke the form, or gave no result"; bad=1; }
  return $bad; }

# ---- The free searches: the read service and its lists from each of their profiles, and the lists from the two profiles
# in which the log loses its end.
# conjuncts NAME: the properties that NAME joins. The tool names a broken property only if each one stands alone.
conjuncts() { awk -v v="$1" '$0 ~ "^  val " v ": bool" {on = 1; sub(/.*bool = */, "")} on && /^ *(val|\/\/)|^$/ {on = 0} on' "$m" | grep -oE '\w+' | grep -vx and; }
export SIMSEEN="presenceSeen presenceUnheardSeen presenceBesideSeen ownEndSeen ownEndDueSeen oldAnswerSeen noteAfterRestoreSeen beganNewSeen noGapDueSeen placeSignSeen lossDealtSeen lossDealtPageSeen lossHiddenSeen"
# sims_one MODULE:INIT:SAMPLES:SEED[:LEFT-OUT]. In the profile "readTail" nothing looks at the place, so a loss of the
# log's end stays untold there. That break is known. It is named, and the search runs again without the property.
sims_one() { local mod st n s skip inv=" $SIMRULES " out e bad="" at=- got t=$SECONDS; IFS=: read -r mod st n s skip <<< "$1"
  [ "$mod" != wayAListSim ] || inv=${inv/ AtLeastOnce / AtLeastOnceButHidden }
  [ -z "$skip" ] || inv=${inv/ $skip / }
  out="$work/out/sims.$mod.$st.$s.$skip"; local init=init; [ "$st" = init ] || init="initProfile(\"$st\")"
  timeout -k 10 "$LIMIT" "$q" run "$work/v/sims/way_a.qnt" --main "$mod" --init "$init" --invariants $inv --witnesses $SIMSEEN --max-steps 40 --max-samples "$n" --seed "$s" --n-threads 1 --mbt --out-itf "$out.itf.json" --verbosity 2 > "$out" 2>&1 3>&-; e=$?
  if [ $e = 1 ] && grep -qF '[violation]' "$out"; then bad=$(grep -F '❌' "$out" | grep -oE '\w+' | sort -u | grep -xF "$(tr ' ' '\n' <<< "$inv" | grep .)" | paste -sd ,)
    at=$(grep -oE '"profile": *"\w+"' "$out.itf.json" | grep -oE '\w+"$' | tr -d '"' | sort -u | paste -sd ,); fi
  got=$(samples "$out")
  if [ "$mod $bad $at" = "wayAReadServiceSim AtLeastOnce readTail" ]; then
    echo "KNOWN $mod $st seed=$s AtLeastOnce in readTail, samples=$got $(ends "$s" "$out") seconds=$((SECONDS-t))"; sims_one "$mod:$st:$n:$s:AtLeastOnce"; return; fi
  echo "SEARCH none $mod $st seed=$s exit=$e broken=[$bad] profile=${at:--} without=${skip:--} sign=$(met placeSignSeen "$out") dealt=$(met lossDealtSeen "$out") hidden=$(met lossHiddenSeen "$out") samples=$got $(ends "$s" "$out") seconds=$((SECONDS-t))"
  [ $e != 0 ] || [ "$got" != "$n" ] || return 0
  echo "WRONG $mod $st seed=$s: the form broke, or the search did not see its $n samples"; tail -8 "$out" | cut -c1-300; [ $e != 1 ] || node $d/itf.cjs "$out.itf.json" 220; }
export -f sims_one
sims() { local x s o="$work/sims.search" bad=0
  for x in wayAOtherChecks rsListChecks rsReaderChecks rsChecks; do [ -n "$(conjuncts $x)" ] || { echo "BAD $x joins no property"; return 1; }; done
  SIMRULES=$(echo AtLeastOnce $(conjuncts wayAOtherChecks) $(conjuncts rsListChecks) $(conjuncts rsReaderChecks) $(conjuncts rsChecks | grep -v '^rs')); export SIMRULES
  copy none off false batch two sims || return 1
  { for s in $(seeds init | sed -n 1,2p); do for x in wayAListSim wayAReadServiceSim; do echo "$x:init:10000:$s"; done; done
    for x in listLoss listSign; do for s in $(seeds init); do echo "wayAListSim:$x:20000:$s"; done; done; } |
    xargs -d '\n' -P "${P:-6}" -I{} bash -c 'sims_one "$1" > "$(mktemp "$work/out/simsrow.XXXXXX")" 2>&1' _ {}; cat "$work"/out/simsrow.* > "$o"; cat "$o"
  [ "$(grep -c '^SEARCH ' "$o")" = 10 ] || { echo "BAD not each search gave a row"; bad=1; }
  ! grep -q '^WRONG' "$o" || bad=1; echo "searches=10"; return $bad; }

# ---- Each state of a small profile, with one session: TLC ends such a search only when no state is left. LIMIT is for
# the whole step here. At the limit, at a full heap or without TLA+ of the model the row is "undecided", and wrong.
tlc_tools() { local ap="$QUINT_HOME/apalache-dist-0.62.4"; mkdir -p "$work/jre" "$ap" &&
  (get https://github.com/apalache-mc/apalache/releases/download/v0.62.4/apalache.tgz "$work/ap.tgz" 8ac8488422c30d552735bae11b92a2d014d8e02e8608702acc08f9a2d8a9abb2
   get https://github.com/adoptium/temurin21-binaries/releases/download/jdk-21.0.13.1%2B2/OpenJDK21U-jre_x64_linux_hotspot_21.0.13.1_2.tar.gz "$work/jre.tgz" 18f44fab9065217f3ba61d0eef8a7b5f3c3713aa7293001b0d4ac10ede3850f0) &&
  tar -xzf "$work/ap.tgz" -C "$ap" && tar -xzf "$work/jre.tgz" --strip-components=1 -C "$work/jre"; }
tiny() { local mod=$1 tag=none.single-own.one o="$work/tlc" got=undecided t=$SECONDS left
  mkdir -p "$o" && copy none off false single-own one $tag && tlc_tools || return 1
  export JAVA_HOME="$work/jre" PATH="$work/jre/bin:$PATH"
  if JVM_ARGS='-Xmx8g -Xss16m' timeout -k 10 "$LIMIT" "$q" compile --target=tlaplus --main "$mod" --init init --step step --invariant checks --server-endpoint "localhost:$((20000 + RANDOM % 20000))" "$work/v/$tag/way_a.qnt" > "$o/$mod.tla" 2> "$o/compile.err"; then
    echo "NOW $mod is TLA+ after $((SECONDS-t)) seconds" >&3; printf 'INIT q_init\nNEXT q_step\nINVARIANT q_inv\n' > "$o/$mod.cfg"
    left=$((LIMIT - SECONDS + t)); [ $left -gt 0 ] || left=1
    (cd "$o" && timeout -k 10 $left java -Xmx24g -Xss515m -XX:+UseParallelGC -cp "$QUINT_HOME/apalache-dist-0.62.4/apalache/lib/apalache.jar" tlc2.TLC -deadlock -workers 8 -metadir "$o/meta" "$mod.tla" > tlc.out 2>&1)
    if grep -q 'No error has been found' "$o/tlc.out"; then got=green; elif grep -q 'Invariant q_inv is violated' "$o/tlc.out"; then got=red; fi
    grep -E '^([0-9,]+ states generated|The depth of|Progress)' "$o/tlc.out" | tail -3
  else tail -c 3000 "$o/compile.err"; fi
  [ $got != green ] || { echo "OK $tag $mod checks want=green got=green"; echo "rows=1 wrong=0"; return 0; }
  echo "WRONG $tag $mod checks want=green got=$got"; echo "rows=1 wrong=1"; [ -f "$o/tlc.out" ] || return 1
  if [ $got = red ]; then sed -n '/^State 1:/,/states generated/p' "$o/tlc.out" | sed -n 1,5000p; else tail -25 "$o/tlc.out"; fi; return 1; }
tinyloss() { tiny wayATinyLossTlc; }
tinylost() { tiny wayATinyLostTlc; }

# ---- trace:START:STEP:SEED:STEPS[:PROPERTY,...[:MODULE]]: one counterexample whole, each state of it, for a seed that a
# search named. It reads the two files that the other steps read, on the form, so another version of the model goes there
# first. TRACE_AT=stored-start traces another position. It ends well only if the property broke. Nothing cuts what it
# prints.
trace() { local st go s n inv mod rest out="$work/trace.log" e t=$SECONDS; IFS=: read -r _ st go s n inv mod rest <<< "$1"
  inv=${inv:-AtLeastOnce}; [ -n "$mod" ] || { mod=wayALossNearNamed; [[ $st == startValue* ]] && mod=wayALossNearValue; }
  [[ $st =~ ^[A-Za-z]+$ && $go =~ ^[A-Za-z]+$ && $s =~ ^(0x[0-9a-fA-F]+|[0-9]+)$ && $n =~ ^[1-9][0-9]*$ && $inv =~ ^[A-Za-z]+(,[A-Za-z]+)*$ && $mod =~ ^[A-Za-z]+$ && -z $rest ]] ||
    { echo "usage: trace:START:STEP:SEED:STEPS[:PROPERTY,...[:MODULE]], and not $1"; return 2; }
  echo "=== $1"; copy none gap-copy true single-own two trace "${TRACE_AT:-as-is}" || return 1
  grep '^  pure val PROGRESS = ' "$work/v/trace/way_a.qnt" || echo "this version has no position"
  timeout -k 10 "$LIMIT" "$q" run "$work/v/trace/way_a_loss_near.qnt" --main "$mod" --init "$st" --step "$go" --invariants ${inv//,/ } --max-steps "$n" --max-samples 1 --seed "$s" --n-threads 1 --backend=rust --verbosity 3 > "$out" 2>&1; e=$?
  cat "$out"; echo "=== trace $st seed=$s steps=$n module=$mod exit=$e seconds=$((SECONDS-t)) lines=$(wc -l < "$out")"
  [ $e = 1 ] && grep -qF '[violation]' "$out" && return 0; echo "WRONG this seed broke none of $inv"; return 1; }

[ $# -gt 0 ] || set -- types
for x in "$@"; do
  case $x in types|moves|orders|oldlog|shared|own|rowtime|start|both|named|recovered|lossvalue|known|lists|sims|tinyloss|tinylost|trace:*) ;; *) echo "no step $x"; exit 2 ;; esac
  [ $SECONDS -lt "${TOTAL:-5400}" ] || { echo "=== $x exit=not-started seconds=0"; rc=1; continue; }
  [[ $x == trace:* ]] && { trace "$x" || { [ $? = 2 ] && exit 2; rc=1; }; continue; }
  step "$x" "$x" || { rc=1; [ "$x" = types ] && break; }
done
exit $rc
