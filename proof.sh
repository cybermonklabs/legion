#!/usr/bin/env bash
# Runs the planted faults of the metadata-free intake against the checkout it starts in, from the
# repository root: proof.sh [record] [admit] [intake] [daemon], all four without an argument. The environment
# gives the tests' PostgreSQL and NATS settings. The tree stays as it is: a Go build overlay holds the
# faults, and H1_FAULT turns one on. A fault must fail the row that is named for it, and with no fault
# every row must pass. The exit is 0 only where all of that holds. GO replaces the go command. ONLY="<fault> ..." runs those faults alone.
set -u
W=$PWD D=$(mktemp -d) bad=0
trap 'rm -rf "$D"' EXIT
[ -d "$W/packages/daemon/internal/intake" ] || { echo "start this at the repository root"; exit 2; }
cat > "$D/faults.json" <<'FAULTS'
{
 "packages/daemon/internal/intake/consume.go": [
  [
   "\t\"log/slog\"\n",
   "\t\"log/slog\"\n\t\"os\"\n"
  ],
  [
   "\tconsumers := &Consumers{spec: spec, pool: pool, js: js, remade: remade,",
   "\tif os.Getenv(\"H1_FAULT\") == \"start\" {\n\t\tasking, cancel := context.WithTimeout(ctx, 300*time.Millisecond)\n\t\t_, _ = js.Stream(asking, notificationStream)\n\t\tcancel()\n\t}\n\tconsumers := &Consumers{spec: spec, pool: pool, js: js, remade: remade,"
  ],
  [
   "\tconfig.DeliverPolicy, config.OptStartTime, config.OptStartSeq = jetstream.DeliverByStartTimePolicy, &start, 0\n",
   "\tif os.Getenv(\"H1_FAULT\") == \"recreate\" {\n\t\tasking, cancel := context.WithTimeout(ctx, 300*time.Millisecond)\n\t\t_, _ = js.Stream(asking, notificationStream)\n\t\tcancel()\n\t}\n\tconfig.DeliverPolicy, config.OptStartTime, config.OptStartSeq = jetstream.DeliverByStartTimePolicy, &start, 0\n"
  ],
  [
   "\t\t\tif err != nil {\n\t\t\t\treturn fmt.Errorf(\"read the last message on the Dispatch consumer",
   "\t\t\tif err != nil && os.Getenv(\"H1_FAULT\") == \"target\" {\n\t\t\t\treturn nil\n\t\t\t}\n\t\t\tif err != nil {\n\t\t\t\treturn fmt.Errorf(\"read the last message on the Dispatch consumer"
  ],
  [
   "\t\t} else {\n\t\t\tposition.Idle = false\n",
   "\t\t} else {\n\t\t\tposition.Idle = os.Getenv(\"H1_FAULT\") == \"idle\"\n"
  ],
  [
   "\t\t\t\t\"consumer\", info.Name, \"target\", target, \"error\", err)\n\t\t}\n\t\treturn false\n",
   "\t\t\t\t\"consumer\", info.Name, \"target\", target, \"error\", err)\n\t\t}\n\t\tif os.Getenv(\"H1_FAULT\") == \"nobackoff\" {\n\t\t\tcoverage.retryAt = time.Time{}\n\t\t}\n\t\treturn os.Getenv(\"H1_FAULT\") == \"covered\"\n"
  ],
  [
   "\tlast, err := c.readSharedDispatchLast(ctx, name, info)\n",
   "\tlast, err := c.readSharedDispatchLast(ctx, name, info)\n\tif err != nil && os.Getenv(\"H1_FAULT\") == \"guess\" {\n\t\treturn 0, nil\n\t}\n"
  ],
  [
   "\tlast, err := c.scopedReads.lastStoredOnFilters(ctx, c.js, consumer, true)\n",
   "\tswitch os.Getenv(\"H1_FAULT\") {\n\tcase \"search\":\n\t\t_, _ = c.messages.GetLastMsg(notificationStream, consumerFilters(consumer)[0], nats.Context(ctx))\n\tcase \"info\":\n\t\t_, _ = c.js.Stream(ctx, notificationStream)\n\t}\n\tlast, err := c.scopedReads.lastStoredOnFilters(ctx, c.js, consumer, true)\n"
  ],
  [
   "\tif target <= coverage.cut && coverage.latest <= uint64(known) {\n",
   "\tif target <= coverage.cut && coverage.latest <= uint64(known) && os.Getenv(\"H1_FAULT\") != \"noreuse\" {\n"
  ],
  [
   "\tif latest > uint64(known) {\n\t\tcoverage.retryAt = c.spec.Clock.Now().Add(dispatchCoverageRetry)\n",
   "\tif latest > uint64(known) && os.Getenv(\"H1_FAULT\") != \"uncounted\" {\n\t\tcoverage.retryAt = c.spec.Clock.Now().Add(dispatchCoverageRetry)\n\t\tif os.Getenv(\"H1_FAULT\") == \"noretry\" {\n\t\t\tcoverage.retryAt = c.spec.Clock.Now().Add(24 * time.Hour)\n\t\t}\n"
  ],
  [
   "\tif current.Name != consumer.Name || !current.Created.Equal(consumer.Created) ||\n\t\t!slices.Equal(consumerFilters(current), consumerFilters(consumer)) {\n",
   "\tif os.Getenv(\"H1_FAULT\") != \"identity\" && (current.Name != consumer.Name || !current.Created.Equal(consumer.Created) ||\n\t\t!slices.Equal(consumerFilters(current), consumerFilters(consumer))) {\n"
  ],
  [
   "\treturn generation%2 == 0 && generation == c.dispatchGen.Load()\n",
   "\treturn os.Getenv(\"H1_FAULT\") == \"generation\" || generation%2 == 0 && generation == c.dispatchGen.Load()\n"
  ],
  [
   "\tif info.NumPending > 0 && last <= info.Delivered.Stream {\n",
   "\tif info.NumPending > 0 && last <= info.Delivered.Stream && os.Getenv(\"H1_FAULT\") != \"waiting\" {\n"
  ],
  [
   "\tif info.NumAckPending > 0 {\n\t\t// A change",
   "\tif info.NumAckPending > 0 && os.Getenv(\"H1_FAULT\") != \"open\" {\n\t\t// A change"
  ],
  [
   "\tread, cancel := c.spec.Clock.WithTimeout(ctx, dispatchTargetBound)\n",
   "\tbound := dispatchTargetBound\n\tif os.Getenv(\"H1_FAULT\") == \"unbounded\" {\n\t\tbound = time.Hour\n\t}\n\tread, cancel := c.spec.Clock.WithTimeout(ctx, bound)\n"
  ],
  [
   "\t\tif err := consumers.openScoped(ctx); err != nil {\n\t\t\treturn nil, fmt.Errorf(\"open the consumers of %s: %w\", notificationStream, err)\n",
   "\t\tif err := consumers.openScoped(ctx); err != nil {\n\t\t\tif os.Getenv(\"H1_FAULT\") == \"unnamed\" {\n\t\t\t\treturn nil, err\n\t\t\t}\n\t\t\treturn nil, fmt.Errorf(\"open the consumers of %s: %w\", notificationStream, err)\n"
  ],
  [
   "\t\t\tif err := consumers.openLane(ctx, config, i == 0); err != nil {\n\t\t\t\treturn nil, fmt.Errorf(\"open the consumers of %s: %w\", notificationStream, err)\n",
   "\t\t\tif err := consumers.openLane(ctx, config, i == 0); err != nil {\n\t\t\t\tif os.Getenv(\"H1_FAULT\") == \"unnamed\" {\n\t\t\t\t\treturn nil, err\n\t\t\t\t}\n\t\t\t\treturn nil, fmt.Errorf(\"open the consumers of %s: %w\", notificationStream, err)\n"
  ]
 ],
 "packages/daemon/internal/intake/task_issue.go": [
  [
   "\t\"log/slog\"\n",
   "\t\"log/slog\"\n\t\"os\"\n"
  ],
  [
   "\t\t\t\t\tc.spec.DispatchGap()\n",
   "\t\t\t\t\tswitch os.Getenv(\"H1_FAULT\") {\n\t\t\t\t\tcase \"noroster\":\n\t\t\t\t\t\tcontinue\n\t\t\t\t\tcase \"rosterwaits\":\n\t\t\t\t\t\tif _, err := c.DispatchTarget(ctx); err != nil {\n\t\t\t\t\t\t\tcontinue\n\t\t\t\t\t\t}\n\t\t\t\t\t}\n\t\t\t\t\tc.spec.DispatchGap()\n"
  ]
 ],
 "packages/daemon/internal/record/intake_failures.go": [
  [
   "\t\"math\"\n",
   "\t\"math\"\n\t\"os\"\n"
  ],
  [
   "delete from intake_failures\n\t\twhere project = $1 and consumer = $2 and stream_seq = $3 and stored_at = $4 and given_up_at is null`",
   "delete from intake_failures\n\t\twhere project = $1 and consumer = $2 and stream_seq = $3 and (stored_at = $4 or '`+os.Getenv(\"H1_FAULT\")+`' = 'clear') and given_up_at is null`"
  ],
  [
   "held.stream_seq = old.stream_seq and held.stored_at = old.stored_at)`",
   "held.stream_seq = old.stream_seq and (held.stored_at = old.stored_at or '`+os.Getenv(\"H1_FAULT\")+`' = 'move'))`"
  ],
  [
   "\tif _, err := tx.Exec(ctx, `update intake_failures old set consumer = $3\n",
   "\tif os.Getenv(\"H1_FAULT\") == \"delete\" {\n\t\tif _, err := tx.Exec(ctx, `delete from intake_failures old using intake_failures held\n\t\t\twhere old.project = $1 and old.consumer = $2 and old.given_up_at is null and encode(old.subject, 'escape') ~ $4\n\t\t\tand held.consumer = $3 and held.stream_seq = old.stream_seq and held.stored_at = old.stored_at`,\n\t\t\tproject, from, to, subjectPattern); err != nil {\n\t\t\treturn err\n\t\t}\n\t}\n\tif _, err := tx.Exec(ctx, `update intake_failures old set consumer = $3\n"
  ]
 ],
 "packages/daemon/internal/daemon/workflow_hold_release.go": [
  [
   "\t\"fmt\"\n",
   "\t\"fmt\"\n\t\"os\"\n"
  ],
  [
   "\t\tif position.CoveredThrough > position.AckFloorStream {\n",
   "\t\tif position.CoveredThrough > position.AckFloorStream && os.Getenv(\"H1_FAULT\") != \"oldhold\" {\n"
  ]
 ],
 "packages/daemon/internal/admit/admit.go": [
  [
   "\t\"log/slog\"\n",
   "\t\"log/slog\"\n\t\"os\"\n"
  ],
  [
   "(position.HoldVersion != 0 && position.HoldVersion != a.holds)",
   "(position.HoldVersion != 0 && position.HoldVersion != a.holds && os.Getenv(\"H1_FAULT\") != \"anyhold\")"
  ]
 ],
 "packages/daemon/internal/intake/handoff.go": [
  [
   "\t\"fmt\"\n",
   "\t\"fmt\"\n\t\"os\"\n"
  ],
  [
   "\t\tnames.close()\n\t\treturn nil, fmt.Errorf(\"open the hand-off",
   "\t\tnames.close()\n\t\tif os.Getenv(\"H1_FAULT\") == \"unnamed\" {\n\t\t\treturn nil, err\n\t\t}\n\t\treturn nil, fmt.Errorf(\"open the hand-off"
  ]
 ]
}
FAULTS
python3 - "$W" "$D" <<'OVERLAY' || exit 2
import json, os, sys
w, d = sys.argv[1:]
replace = {}
for i, (path, pairs) in enumerate(json.load(open(d + "/faults.json")).items()):
    text = open(os.path.join(w, path)).read()
    for old, new in pairs:
        if text.count(old) != 1:
            sys.exit(f"{path} holds {text.count(old)} times, want once: {old!r}")
        text = text.replace(old, new)
    replace[os.path.join(w, path)] = f"{d}/fault{i}.go"
    open(f"{d}/fault{i}.go", "w").write(text)
json.dump({"Replace": replace}, open(d + "/overlay.json", "w"))
OVERLAY

build() {
  GOFLAGS="-overlay=$D/overlay.json" ${GO:-go} -C packages/daemon test -vet=off -c -o "$D/$1.test" "./internal/$1" || { echo "=== $1 does not build"; exit 2; }
}

# row <fault> <package> <rows> [<row that must fail> <test file> <text on the line that must fail first>]
row() {
  [[ -n ${ONLY:-} && " $ONLY " != *" $1 "* ]] && return
  (cd "packages/daemon/internal/$2" && H1_FAULT=$1 "$D/$2.test" -test.count=1 -test.v -test.timeout "${T:-200s}" -test.run "$3") > "$D/out" 2>&1
  local exit=$? first="" lines=""
  grep -aE '^(PASS|FAIL|panic)|^\s*--- (PASS|FAIL)|^\s+\S+_test\.go:[0-9]+: ' "$D/out" | cut -c1-420
  if ! grep -aqE '^--- (PASS|FAIL)' "$D/out"; then echo "=== WRONG: fault $1 in $2: no row ran, exit $exit"; tail -5 "$D/out"; bad=1; return; fi
  if [ $# = 3 ]; then
    if [ $exit = 0 ]; then echo "=== RIGHT: no fault in $2: every row passes"; else echo "=== WRONG: no fault in $2: exit $exit"; bad=1; fi
    return
  fi
  lines=" $(grep -nF -- "$6" "packages/daemon/internal/$2/$5" | cut -d: -f1 | tr '\n' ' ')"
  first=$(grep -aoE "^\s+$5:[0-9]+: .*" "$D/out" | grep -avE ': the daemon (answered /healthz|.s log)| ordinary stored-message GETs with |NATS refused [0-9]+ publishes to [^ ,]+$' | head -1 | sed -E 's/^[^:]*:([0-9]+):.*/\1/')
  if [ $exit = 1 ] && [ -n "$first" ] && grep -aqE -- "--- FAIL: \S*$4" "$D/out" && [[ $lines == *" $first "* ]]; then echo "=== RIGHT: fault $1 in $2 fails $4 first at $5:$first"
  else echo "=== WRONG: fault $1 in $2: exit $exit, first failure at $5:${first:-none}, want $4 at line$lines"; bad=1; fi
}

for package in ${*:-record admit intake daemon}; do
  case $package in
    record)
      build record
      moved=TestOpenIntakeFailuresMoveToTheConsumerThatTakesTheirSubjects
      apart=TestAFailureOfAnEarlierStreamStaysApartFromTheMessageNowAtItsSequence
      row none record "$moved|$apart"
      row delete record "$moved" "$moved" intake_failures_test.go 'holds(t, st, "MoveOpenIntakeFailures", want)'
      row move record "$apart" "$apart" intake_failures_test.go 'holds(t, st, "MoveOpenIntakeFailures", want)'
      row clear record "$apart" "$apart" intake_failures_test.go 'the clear of the current message %d'
      ;;
    admit)
      build admit
      proof=TestAQuietPositionProofCannotReleaseAReplacementHoldAtTheSameTarget
      row none admit "$proof"
      row anyhold admit "$proof" "$proof" held_release_late_test.go 'after a replacement hold, want zero'
      ;;
    intake)
      build intake
      life=TestTheIntakeLosesNoWorkWhileNATSRefusesTheStreamsInfo f=stream_info_refused_test.go
      outlives=TestAnEarlierStreamsFailureOutlivesTheCurrentMessageAtItsSequence
      row none intake "$life"
      row start intake "$life/scoped" /start $f 'run(t); r.requireNoInfoRead(t)'
      row recreate intake "$life/scoped" /a_missing_reader_with_a_saved_place $f 'run(t); r.requireNoInfoRead(t)'
      row idle intake "$life/scoped" /a_reconcile_whose_probe_is_unanswered $f 'DispatchPosition with its probe unanswered'
      row target intake "$life/scoped" /a_reconcile_whose_probe_is_unanswered $f 'DispatchTarget with its probe unanswered'
      row covered intake "$life/fixed" /a_reconcile_whose_probe_is_unanswered $f 'DispatchPosition with its probe unanswered'
      row guess intake "$life/fixed" /a_reconcile_whose_probe_is_unanswered $f 'DispatchTarget with its probe unanswered'
      row noroster intake "$life/scoped" /a_reconnect $f 'r.requireRosterAfter(t, before, "the reconnect'
      row rosterwaits intake "$life/scoped" /a_reconnect $f 'r.requireRosterAfter(t, before, "the reconnect'
      row none intake "$outlives"
      row clear intake "$outlives" "$outlives" earlier_stream_failure_test.go "the current message's own record to go"

      missing=TestAnOpenWithoutTheNotificationStreamNamesIt
      row none intake "$missing"
      for path in fixed_names fresh_names scoped; do row unnamed intake "$missing/$path" "/$path" event_lines_test.go 'opened without its stream'; done

      # The guards of the shared Dispatch reads.
      p=position_test.go d=dispatch_target_test.go
      wire=TestSharedDispatchReadsDoNotSearchStoredMessages uncounted=TestDispatchPositionStaysShortWhileAStoredMessageIsNotCounted
      deleted=TestDispatchPositionRetriesWhenAnUncountedMatchIsDeleted again=TestDispatchPositionRejectsADurableRecreatedDuringCoverage
      filters=TestDispatchPositionRejectsRankFiltersChangedDuringCoverage refusedread=TestDispatchPositionStaysShortWhenTheLeaderReadIsRefused
      waiting=TestADispatchTargetThatMissesAWaitingEventIsAnError open=TestAnOpenEventOnNoneOfTheFiltersCountsTowardsTheDispatchTarget
      bound=TestTheReadsOfADispatchTargetHaveOneBound
      row none intake "TestDispatchPosition|$wire|DispatchTarget"
      row search intake "$wire" "$wire" $p 'target selection made %d ordinary stored-message GETs'
      row info intake "$wire" "$wire" $p 'checkNoStreamInfo("target selection")'
      row noreuse intake "$wire" "$wire" $p 'checks through the same cut made'
      row uncounted intake "$uncounted" "$uncounted" $p 'position for the stored matching event'
      row noretry intake "$deleted" "$deleted" $p 'position after retrying the same cut'
      row identity intake "$again/the_consumer_alone" /the_consumer_alone $p 'position during durable replacement'
      row identity intake "$again/with_its_stream" /with_its_stream $p 'position during durable replacement'
      row generation intake "$filters" "$filters" $p 'position while filters change'
      row covered intake "$refusedread" "$refusedread" $p 'checkShort("DispatchPosition before backoff"'
      row nobackoff intake "$refusedread" "$refusedread" $p 'checkRefusals("during backoff"'
      row waiting intake "$waiting" "$waiting" $d 'with an empty probe and one message waiting'
      row open intake "$open" "$open" $d 'with an event open after the last one'
      row unbounded intake "$bound" "$bound" $d 'DispatchTarget armed deadlines'
      ;;
    daemon)
      build daemon
      lost=TestABootedDaemonTakesAMoveWhoseMessageTheStreamLostFromTheRosterOfAReconnect
      hold=TestPollHoldReleaseKeepsAReplacementHoldAtTheSameTarget
      row none daemon "$lost|$hold|TestRunRefusesToBootWithoutTheNotificationStream"
      row noroster daemon "$lost" "$lost" stream_info_refused_test.go "the daemon's copy of the issue to leave backlog"
      row oldhold daemon "$hold" "$hold" hold_release_test.go 'the stale position read released the replacement hold'
      row anyhold daemon "$hold" "$hold" hold_release_test.go 'the stale position read released the replacement hold'
      ;;
    *) echo "no package $package here"; exit 2 ;;
  esac
done
[ $bad = 0 ] && echo "PROOF: every fault failed its row, and every row passes without one" || echo "PROOF FAILED"
exit $bad
