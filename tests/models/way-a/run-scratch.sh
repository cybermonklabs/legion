#!/usr/bin/env bash
# Scratch runner for the joined core: the typecheck, the orders of the gap rule, and the scripts and planted faults of
# the shared part. Never merged. Each row names the colour that it has to have, and each step counts the wrong rows.
# Steps: types moves orders shared own rowtime. Without a step it runs "types".
set -uo pipefail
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
# judgement alone: an "expect" that does not hold (QNT508), a run that is false (QNT511), a step that cannot be taken
# (QNT513). A run that failed with anything else is "tool", and so is a run without a result where the call was stopped,
# broke down or read no model. "none": the call ended well and does not name the run.
colour() { awk -v run="$1" -v e="$2" '
  $1 == "ok" && $2 == run && $3 == "passed" {ok = 1}
  $1 ~ /^[0-9]+\)$/ && $2 == run && $3 == "failed" {bad = 1}
  $1 ~ /^[0-9]+\)$/ && NF == 2 && $2 ~ /:$/ {block = 1; on = $2 == run ":"}
  {own = /Error \[QNT5(08|11|13)\]:/; broke = !own && /\[QNT|recursion limit|panicked|^STOPPED after|breakpoint trap/}
  on && own {judged = 1}
  broke && on {tool = 1}
  broke && !block {down = 1}
  /to repeat\.$/ {block = on = 0}
  END {if (bad) c = judged && !tool ? "red" : "tool"
    else if (ok) c = "green"
    else c = (down || e + 0 >= 124) ? "tool" : "none"
    print c}'; }
export -f colour

# Work items are lines "FILE<tab>MODULE<tab>TAG<tab>name|name|...". Many runs in one call exhaust the checker's
# memory, and each call reads and checks the whole file again, so a call takes a few names.
item() {
  IFS=$'\t' read -r file mod tag names <<< "$1"
  local out t=$SECONDS; out=$(one "$file" "$mod" "^($names)\$"); local e=$?
  printf '%s\n' "$out" > "$(mktemp "$work/out/$tag.$mod.XXXXXX")"
  tr '|' '\n' <<< "$names" | while read -r run; do echo "$tag $mod $run $(colour "$run" "$e" <<< "$out")"; done
  echo "# $tag $mod exit=$e seconds=$((SECONDS-t))"
}
export -f item
mkdir -p "$work/out"
work_off() { xargs -d '\n' -P "${P:-6}" -I{} bash -c 'item "$1"' _ {}; }
# The errors of the failed runs of a tag.
why() { cat "$work"/out/"$1".* 2>/dev/null | awk '/^ +[0-9]+ (passing|failed)/{next} /^ +[0-9]+\) .*:$/{on = 1} on' | head -"${WHY:-160}"; }

# copy FAULT LEAD_LOOK ASSUMPTION MODE SESSIONS TAG: the core with these values, and the near file beside it. The core has
# "none", "off", false, "single-own" and two sessions.
copy() { local dir="$work/v/$6" s='Set("s1", "s2")' x; [ "$5" = one ] && s='Set("s1")'
  mkdir -p "$dir" && cp "$near" "$dir/" && sed "s/^  pure val FAULT = \"none\"\$/  pure val FAULT = \"$1\"/
    s/^  pure val LEAD_LOOK = \"off\"\$/  pure val LEAD_LOOK = \"$2\"/
    s/^  pure val LOSS_ONLY_WITH_LEAD_CHANGE = false\$/  pure val LOSS_ONLY_WITH_LEAD_CHANGE = $3/
    s/^  pure val MODE = \"single-own\"\$/  pure val MODE = \"$4\"/
    s/^  pure val SESSIONS = Set(\"s1\", \"s2\")\$/  pure val SESSIONS = $s/" "$m" > "$dir/way_a.qnt" || return 1
  for x in "FAULT = \"$1\"" "LEAD_LOOK = \"$2\"" "LOSS_ONLY_WITH_LEAD_CHANGE = $3" "MODE = \"$4\"" "SESSIONS = $s"; do
    [ "$(grep -cxF "  pure val $x" "$dir/way_a.qnt")" = 1 ] || { echo "BAD copy $6: not one line with $x"; return 1; }; done; }
# runs FILE MODULE REGEX: the names of a module's runs.
runs() { awk -v m="$2" -v re="$3" '/^module /{on = ($2 == m)} on && /^ +run /{sub(/=.*/, "", $2); sub(/\(.*/, "", $2); if ($2 ~ re) print $2}' "$1"; }
# want TAG MODULE GREEN RUN...: one row for each run: green if the comma list GREEN names it, and red else. "all" and
# "no" stand for each run and for none. A name in GREEN that is no run here is an error, never a row that is left out.
want() { local tag=$1 mod=$2 green=$3 r w; shift 3
  [ $# -gt 0 ] || { echo "BAD no run for $tag $mod" >&2; return 1; }
  case $green in all|no) ;; *) for r in ${green//,/ }; do [[ " $* " == *" $r "* ]] || { echo "BAD $r is no run of $tag $mod" >&2; return 1; }; done ;; esac
  for r in "$@"; do w=red; [ "$green" = all ] && w=green; [[ ",$green," == *",$r,"* ]] && w=green; printf '%s\t%s\t%s\t%s\n' "$tag" "$mod" "$r" "$w"; done; }
# judge NAME: runs each row of $work/NAME.want on the copy of its tag, and counts the wrong ones. Only green and red
# can be right, whatever is wanted. A row can stand only once.
judge() { local w="$work/$1.want" g="$work/$1.got" bad tag; [ -s "$w" ] || { echo "no rows"; return 1; }
  [ -z "$(cut -f1-3 "$w" | sort | uniq -d)" ] || { echo "BAD a row stands twice"; cut -f1-3 "$w" | sort | uniq -d; return 1; }
  awk -F'\t' '{k = $1 FS $2; i = c[k]; c[k] = i + 1; n = int(i / 15); g = k FS n; a[g] = a[g] (a[g] == "" ? "" : "|") $3} END {for (g in a) print g FS a[g]}' "$w" | sort |
    while IFS=$'\t' read -r tag mod _ names; do f=way_a.qnt; [[ $mod == wayALossNear* ]] && f=way_a_loss_near.qnt
      printf '%s\t%s\t%s\t%s\n' "$work/v/$tag/$f" "$mod" "$tag" "$names"; done | work_off > "$g" 2>&1
  awk -F'\t' -v g="$g" 'BEGIN {while ((getline l < g) > 0) {split(l, x, " "); got[x[1], x[2], x[3]] = x[4]}}
    {v = got[$1, $2, $3]; ok = v == $4 && (v == "green" || v == "red"); n++; bad += !ok; tool += v == "tool"; print (ok ? "OK" : "WRONG"), $1, $2, $3, "want=" $4, "got=" (v == "" ? "none" : v)}
    END {print "rows=" n + 0, "wrong=" bad + 0, "tool=" tool + 0; exit bad > 0 || n == 0}' "$w" > "$work/$1.rows"; bad=$?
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
takeover-by-newest-list takeoverByNewestListTest followAgedCaseTest'
moves_rows() { local f green red
  want none.single-own.two wayAMovesRuns all $(runs "$m" wayAMovesRuns 'CaseTest$') bucketShortGapCounterexample || return 1
  want none.single-own.two wayAMovesRuns no bucketGapUntoldTest rowLacksNoteTest rowLacksNoteAfterLossTest takeoverByNewestListTest || return 1
  while read -r f green red; do want "$f.single-own.two" wayAMovesRuns "$green" ${green//,/ } ${red//,/ } || return 1; done <<< "$MOVEFAULTS"; }
# FAULT:MODULE:INIT:STEPS:PROPERTIES:SEED: one random search. "early" counts the samples that made a copy of mail from
# before its topic's follow. Where that is 0, the row says nothing about "NoEarlyFollowMail". Each search has one
# thread: the tool takes one for each processor of the host, and "P" searches run at a time.
moves_one() { local f mod st n inv s out e bad="" w; IFS=: read -r f mod st n inv s <<< "$1"; [ "$inv" = all ] && inv=$MOVED
  out="$work/out/search.$f.$mod.$st.$s"
  timeout -k 10 "$LIMIT" "$q" run "$work/v/$f.single-own.two/way_a.qnt" --main "$mod" --init "$st" --step step --invariants $inv --witnesses earlyMailSeen --max-steps "$n" --max-samples "${SAMPLES:-20000}" --seed "$s" --n-threads 1 --verbosity 2 > "$out" 2>&1; e=$?
  [ $e = 1 ] && bad=$(tac "$out" | awk '/^\[State/{exit} 1' | grep -oE "${MOVED// /|}" | sort -u | tr '\n' ',')
  w=$(grep -oE 'earlyMailSeen was observed in [0-9]+' "$out" | grep -oE '[0-9]+$' | tail -1)
  echo "SEARCH $f $mod $st steps=$n seed=$s exit=$e broken=[${bad%,}] early=${w:-none}"
  [ $e -le 1 ] && { [ $e = 0 ] || [ -n "$bad" ]; } || tail -4 "$out" | cut -c1-300; }
export -f moves_one
# The form must break nothing. Near the loss it must also reach such a copy, and each control must break its property in
# at least one seed. Else the rows of the form say nothing there.
moves_search() { local s x o="$work/moves.search" bad=0; for s in 0x91 0x5e1707 0xc0ffee; do
    echo "none:wayAMovesNoRestoreTlc:init:60:all:$s"
    for x in startNoList startListStands; do echo "none:wayAMovesNearSim:$x:40:all:$s"; echo "bucket-loss-excuses-none:wayAMovesNearSim:$x:40:NoEarlyFollowMail:$s"; done
    echo "bucket-gap-untold:wayAMovesNearSim:startListStands:40:BucketGapFirst:$s"; done |
    xargs -d '\n' -P "${P:-6}" -I{} bash -c 'moves_one "$1"' _ {} > "$o" 2>&1; sort "$o"
  [ "$(grep -c '^SEARCH ' "$o")" = 18 ] || { echo "BAD not each search gave a row"; bad=1; }
  grep '^SEARCH none ' "$o" | grep -v ' exit=0 ' && { echo "WRONG the form broke, or a search did not end"; bad=1; }
  for x in startNoList startListStands; do
    grep -qE "^SEARCH none wayAMovesNearSim $x .* early=[1-9]" "$o" || { echo "WRONG no search from $x reached such a copy"; bad=1; }
    grep -qE "^SEARCH bucket-loss-excuses-none wayAMovesNearSim $x .*NoEarlyFollowMail" "$o" || { echo "WRONG the control from $x broke nothing"; bad=1; }; done
  grep -qE '^SEARCH bucket-gap-untold .*BucketGapFirst' "$o" || { echo "WRONG the control of the gap broke nothing"; bad=1; }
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
NEARFORM=$NEARFORM,$LIMIT_FORM,$LOOKED,$NAMED,$BOTH_LOST,rsLostCopyUnderRowSignedOrder,rsLostCopyTakenOverNeedlessOrder,rsLostUnderRowSignedOrder,rsCopyWithoutRowSignedOrder,rsUnreadCopySignedOrder,rsPlacePastCopySignedOrder,rsMailboxPlaceKeptOrder
FORM=$SW,$SIGNED,$TOLD,$BOUND,rsHalfRoundNoGapOrder,rsHalfRoundThenLossSignedGapOrder,rsBatchHalfThereOnceGapOrder
order_rows() { local f s g n l few="rsTakeoverNoLostCopyUnseenSwitch ${SIGNED//,/ }"
  s=$(runs "$m" wayAReadService '^rs[A-Za-z]+Switch$'); g=$(runs "$m" wayAReadService '^rs[A-Za-z]+GapOrder$'); n=$(runs "$near" wayALossNearOrders '^rs[A-Za-z]+Order$')
  want none wayAReadService "$FORM" $s $g || return 1
  want gap-silent wayAReadService "$SILENT,$SIGNED,rsTakeoverNoLostCopyUnseenSwitch" $g $few || return 1
  # The two faults of the mailbox place. An order in which that place never runs ahead keeps its colour.
  want mailbox-ahead wayAReadService "$TOLD,$SIGNED,rsHalfRoundNeedlessGapOrder,rsHalfRoundThenLossToldGapOrder,rsBatchHalfThereOnceGapOrder" $g $few || return 1
  want mailbox-ahead-row-trusted wayAReadService "$TOLD,$SIGNED,rsHalfRoundNoGapOrder,rsHalfRoundThenLossUnseenGapOrder,rsPastMBoundUnseenGapOrder,rsRecordBoundUnseenGapOrder,rsBatchHalfThereOnceGapOrder" $g $few || return 1
  for f in mailbox-ahead mailbox-ahead-row-trusted; do want $f wayALossNearOrders no rsMailboxPlaceKeptOrder || return 1; done
  # Where the mailbox place has passed the copy, its record names the lost message, and this fault leaves it as it was.
  want end-mark-stale wayALossNearOrders no rsPlacePastCopySignedOrder || return 1
  want none wayALossNearOrders "$NEARFORM" $n || return 1
  want gap-silent wayALossNearOrders rsRestoredLostListUnseenOrder,rsRestoredHeldNoGapOrder,rsReusedNumberUnseenOrder,rsGapBelowRowUnseenOrder,rsTwoAbsentUnseenOrder,rsLostBesideGapUnseenOrder,$QUIET,$LOOKED,$NAMED,rsLostCopyAndLogNoGapLimitOrder,rsMailboxPlaceKeptOrder $n || return 1
  # Each planted fault changes the colour of its own order, and of no other one here.
  want gap-by-number wayALossNearOrders "${NEARFORM/rsReusedNumberSignedOrder/rsReusedNumberUnseenOrder}" $n || return 1
  want gap-time-beside-higher-number wayALossNearOrders "${NEARFORM/rsGapBelowRowToldOrder/rsGapBelowRowStopOrder}" $n || return 1
  want restore-keeps-reading wayALossNearOrders "${NEARFORM/rsRestoredHeldNoGapOrder/rsRestoredHeldNeedlessOrder}" $n || return 1
  # An id without the number and the time takes the gap for another message as well: so also for the reused number.
  f=${NEARFORM/rsReusedNumberSignedOrder/rsReusedNumberUnseenOrder}; want gap-id-without-message wayALossNearOrders "${f/rsTwoAbsentToldOrder/rsTwoAbsentOneIdOrder}" $n || return 1
  # The row without its time, over every order. A copy above the mailbox place, or that place's record, still names the
  # lost message. Only where no read finds that copy, the row alone names it.
  want gap-clears-row-time wayAReadService "$FORM" $s $g || return 1
  f=${NEARFORM/rsUnreadCopySignedOrder/rsUnreadCopyUnseenOrder}; want gap-clears-row-time wayALossNearOrders "${f/rsLostCopyUnderRowSignedOrder/rsLostCopyUnderRowUnseenOrder}" $n || return 1
  # The look without the copies above the mailbox place: a copy whose row is not stored names nothing.
  want look-without-later-copies wayALossNearOrders "${NEARFORM/rsCopyWithoutRowSignedOrder/rsCopyWithoutRowUnseenOrder}" $n || return 1
  local core=$SIGNED,$TOLD,$BOUND,rsHalfRoundNoGapOrder,rsHalfRoundThenLossSignedGapOrder,rsBatchHalfThereOnceGapOrder
  want look-without-later-copies wayAReadService "$core" $g $few || return 1
  # The look with one highest number over all: a right number hides each lost one below it. Where a copy still stands, a
  # later look finds it all the same.
  f=${NEARFORM/rsRowNamesLostSignedOrder/rsRowNamesLostUnseenOrder}; f=${f/rsRowReplacedSignedOrder/rsRowReplacedUnseenOrder}
  want look-highest-only wayALossNearOrders "${f/rsLostBesideRowSignedOrder/rsLostBesideRowUnseenOrder}" $n || return 1
  want look-highest-only wayAReadService "$core" $g $few $EACH || return 1
  # The comparison as the place moves: it misses what a row named before the owner replaced it, and nothing else here.
  want compare-as-place-moves wayALossNearOrders "${NEARFORM/rsRowReplacedSignedOrder/rsRowReplacedUnseenOrder}" $n || return 1
  want compare-as-place-moves wayAReadService "$core" $g $few $EACH || return 1
  # ".same-lead" is outside what the repair rests on: there new messages take lost numbers under one lead. The rows only
  # show what that would cost. A number that stays empty is inside it, and is a sign under the same lead too.
  l=$(runs "$near" wayALossNearOrders '^rs(Lost(BesideGap|BesideRow|WithoutGap|Alone|AtPlace|EarlyLook|LateLook)|NumberLeftEmpty)[A-Za-z]*Order$')
  want none.same-lead wayALossNearOrders "$LIMIT_FORM,rsLostBesideRowSignedOrder,rsLostAtPlaceSignedOrder,rsLostEarlyLookSignedOrder,rsLostLateLookUnseenOrder,rsNumberLeftEmptySignedOrder" $l || return 1
  want place-without-look wayALossNearOrders "$LIMIT_FORM,rsLostBesideRowSignedOrder,rsLostAtPlaceUnseenOrder,rsLostLateLookUnseenOrder" $l; }
orders() { local f lead; order_rows > "$work/orders.want" || return 1
  for f in $(cut -f1 "$work/orders.want" | sort -u); do
    lead=true; [[ $f == *.same-lead ]] && lead=false
    copy "${f%%.*}" gap-copy $lead single-own two "$f" || return 1; done; judge orders; }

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
  copy none gap-copy true batch two none.gap-copy && copy gap-clears-row-time gap-copy true batch two gap-clears-row-time.gap-copy && judge rowtime; }

[ $# -gt 0 ] || set -- types
for x in "$@"; do
  case $x in types|moves|orders|shared|own|rowtime) ;; *) echo "no step $x"; exit 2 ;; esac
  [ $SECONDS -lt "${TOTAL:-5400}" ] || { echo "=== $x exit=not-started seconds=0"; rc=1; continue; }
  step "$x" "$x" || { rc=1; [ "$x" = types ] && break; }
done
exit $rc
