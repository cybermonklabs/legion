#!/usr/bin/env bash
# Scratch runner for the joined core: the typecheck, the orders of the gap rule, and the scripts and planted faults of
# the shared part. Never merged. Each row names the colour that it has to have, and each step counts the wrong rows.
# Steps: types orders shared own. Without a step it runs "types".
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

# Work items are lines "FILE<tab>MODULE<tab>TAG<tab>name|name|...". Many runs in one call exhaust the checker's
# memory, and each call reads and checks the whole file again, so a call takes a few names.
item() {
  IFS=$'\t' read -r file mod tag names <<< "$1"
  local out t=$SECONDS; out=$(one "$file" "$mod" "^($names)\$"); local e=$?
  printf '%s\n' "$out" > "$(mktemp "$work/out/$tag.$mod.XXXXXX")"
  tr '|' '\n' <<< "$names" | while read -r run; do
    if grep -qE "^ *[0-9]+\) $run failed" <<< "$out"; then echo "$tag $mod $run red"
    elif grep -qE "ok $run passed" <<< "$out"; then echo "$tag $mod $run green"
    else echo "$tag $mod $run none"; fi
  done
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
# judge NAME: runs each row of $work/NAME.want on the copy of its tag, and counts the wrong ones. A run that gave no
# result is wrong too. A row can stand only once.
judge() { local w="$work/$1.want" g="$work/$1.got" bad tag; [ -s "$w" ] || { echo "no rows"; return 1; }
  [ -z "$(cut -f1-3 "$w" | sort | uniq -d)" ] || { echo "BAD a row stands twice"; cut -f1-3 "$w" | sort | uniq -d; return 1; }
  awk -F'\t' '{k = $1 FS $2; i = c[k]; c[k] = i + 1; n = int(i / 15); g = k FS n; a[g] = a[g] (a[g] == "" ? "" : "|") $3} END {for (g in a) print g FS a[g]}' "$w" | sort |
    while IFS=$'\t' read -r tag mod _ names; do f=way_a.qnt; [[ $mod == wayALossNear* ]] && f=way_a_loss_near.qnt
      printf '%s\t%s\t%s\t%s\n' "$work/v/$tag/$f" "$mod" "$tag" "$names"; done | work_off > "$g" 2>&1
  awk -F'\t' -v g="$g" 'BEGIN {while ((getline l < g) > 0) {split(l, x, " "); got[x[1], x[2], x[3]] = x[4]}}
    {v = got[$1, $2, $3]; ok = v == $4; n++; bad += !ok; print (ok ? "OK" : "WRONG"), $1, $2, $3, "want=" $4, "got=" (v == "" ? "none" : v)}
    END {print "rows=" n + 0, "wrong=" bad + 0; exit bad > 0 || n == 0}' "$w" > "$work/$1.rows"; bad=$?
  [ "$(grep -cE '^(OK|WRONG) ' "$work/$1.rows")" = "$(wc -l < "$w")" ] || { echo "BAD not each row was judged"; bad=1; }
  grep '^WRONG' "$work/$1.rows"; grep '^OK' "$work/$1.rows"; tail -1 "$work/$1.rows"; [ $bad = 0 ] && return 0
  for tag in $(awk '/^WRONG/{print $2}' "$work/$1.rows" | sort -u); do echo "## $tag"; WHY=${WHY:-80} why "$tag"; done; return 1; }

types() { timeout -k 10 "$LIMIT" "$q" typecheck "$m" && timeout -k 10 "$LIMIT" "$q" typecheck "$near"; }

# ---- The orders of the gap rule, single writes only, with the look "gap-copy" and a loss only with a change of lead.
SW=rsLeadLossListSignedSwitch,rsLeadLossCutSignedSwitch,rsOldDeliveredListSignedSwitch,rsOldDeliveredCutSignedSwitch,rsLateLookSignedSwitch,rsRestoredTakeoverNoStopSwitch,rsRestoredLookNoStopSwitch,rsClosedOlderListNoStopSwitch
SIGNED=rsTakeoverOwnCopySwitch,rsTakeoverOnTheWayOwnCopySwitch,rsTakeoverRefusedSignedSwitch,rsTakeoverThenLossSignedSwitch
TOLD=rsTakeoverToldGapOrder,rsTakeoverNoLostCopyToldGapOrder,rsTakeoverOnTheWayToldGapOrder,rsTakeoverThenLossToldGapOrder,rsClosedOlderListGapOrder,rsNoLostCopyOnTheWayToldGapOrder,rsGapThenTakeoverGapOrder,rsTwoOwnersGapOrder,rsGapAnswerLostGapOrder,rsGapNeverLandsGapOrder,rsCopyAfterGapOrder,rsCopyBeforeGapOrder
BOUND=rsPastMBoundSignedGapOrder,rsRecordBoundSignedGapOrder
# "gap-silent" writes no gap: what a sign shows stays, and what only a gap shows is lost without a word.
SILENT=rsNoLostCopyOnTheWayUnseenGapOrder,rsTakeoverToldGapOrder,rsTakeoverOnTheWayToldGapOrder,rsTakeoverThenLossToldGapOrder,rsHalfRoundNoGapOrder,rsHalfRoundThenLossSignedGapOrder,$BOUND,rsBatchHalfThereOnceGapOrder
NEARFORM=rsRestoredLostListToldOrder,rsRestoredHeldNoGapOrder,rsReusedNumberSignedOrder,rsGapBelowRowToldOrder,rsTwoAbsentToldOrder
order_rows() { local f s g n few="rsTakeoverNoLostCopyUnseenSwitch ${SIGNED//,/ }"
  s=$(runs "$m" wayAReadService '^rs[A-Za-z]+Switch$'); g=$(runs "$m" wayAReadService '^rs[A-Za-z]+GapOrder$'); n=$(runs "$near" wayALossNearOrders '^rs[A-Za-z]+Order$')
  want none wayAReadService "$SW,$SIGNED,$TOLD,$BOUND,rsHalfRoundNoGapOrder,rsHalfRoundThenLossSignedGapOrder,rsBatchHalfThereOnceGapOrder" $s $g || return 1
  want gap-silent wayAReadService "$SILENT,$SIGNED,rsTakeoverNoLostCopyUnseenSwitch" $g $few || return 1
  # The two faults of the mailbox place. An order in which that place never runs ahead keeps its colour.
  want mailbox-ahead wayAReadService "$TOLD,$SIGNED,rsHalfRoundNeedlessGapOrder,rsHalfRoundThenLossToldGapOrder,rsBatchHalfThereOnceGapOrder" $g $few || return 1
  want mailbox-ahead-row-trusted wayAReadService "$TOLD,$SIGNED,rsHalfRoundNoGapOrder,rsHalfRoundThenLossUnseenGapOrder,rsPastMBoundUnseenGapOrder,rsRecordBoundUnseenGapOrder,rsBatchHalfThereOnceGapOrder" $g $few || return 1
  want none wayALossNearOrders "$NEARFORM" $n || return 1
  want gap-silent wayALossNearOrders rsRestoredLostListUnseenOrder,rsRestoredHeldNoGapOrder,rsReusedNumberUnseenOrder,rsGapBelowRowUnseenOrder,rsTwoAbsentUnseenOrder $n || return 1
  # Each planted fault changes the colour of its own order, and of no other one here.
  want gap-by-number wayALossNearOrders "${NEARFORM/rsReusedNumberSignedOrder/rsReusedNumberUnseenOrder}" $n || return 1
  want gap-time-beside-higher-number wayALossNearOrders "${NEARFORM/rsGapBelowRowToldOrder/rsGapBelowRowStopOrder}" $n || return 1
  want restore-keeps-reading wayALossNearOrders "${NEARFORM/rsRestoredHeldNoGapOrder/rsRestoredHeldNeedlessOrder}" $n || return 1
  # An id without the number and the time takes the gap for another message as well: so also for the reused number.
  f=${NEARFORM/rsReusedNumberSignedOrder/rsReusedNumberUnseenOrder}; want gap-id-without-message wayALossNearOrders "${f/rsTwoAbsentToldOrder/rsTwoAbsentOneIdOrder}" $n; }
orders() { local f; order_rows > "$work/orders.want" || return 1
  for f in $(cut -f1 "$work/orders.want" | sort -u); do copy "$f" gap-copy true single-own two "$f" || return 1; done; judge orders; }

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
own() { want own wayAReadService all $(runs "$m" wayAReadService '^rs.*CaseTest$') > "$work/own.want" || return 1
  copy none off false batch two own && judge own; }

[ $# -gt 0 ] || set -- types
for x in "$@"; do
  case $x in types|orders|shared|own) ;; *) echo "no step $x"; exit 2 ;; esac
  [ $SECONDS -lt "${TOTAL:-5400}" ] || { echo "=== $x exit=not-started seconds=0"; rc=1; continue; }
  step "$x" "$x" || { rc=1; [ "$x" = types ] && break; }
done
exit $rc
