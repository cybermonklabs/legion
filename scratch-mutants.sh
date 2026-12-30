#!/usr/bin/env bash
# Scratch: plant one fault at a time in the change, run the tests that must catch it, restore.
set -uo pipefail
cd "$(git rev-parse --show-toplevel)"
V='^(TestADispatchVerificationRunOfItsAppIsMarked|TestADispatchVerificationRunOfAnotherAppIsDropped|TestALegionMergeOrderRunOfTheWindowsAppIsMarked|TestAMarkedVerificationFailureIsInNoGroup|TestAnUnmarkedVerificationRunCountsAsAnyRun|TestAMarkedVerificationRunLeavesTheSnapshotAlone|TestAMarkedVerificationRunSettlesASettledHeadAgain|TestAConclusionUpdateOfAMarkedVerificationRunSettlesAgain|TestTheReconcileWriterDropsAVerificationRunOfAnotherApp|TestTheReconcileWriterMarksANewVerificationRunOfItsApp|TestTheReconcileWriterKeepsTheMarkOnASameIDWrite|TestTheReconcileWriterFirstMarksNoOtherCheck|TestTheReconcileWriterWithNoAppKeepsTodaysBehaviour|TestEachListedAppsVerificationRunIsPublishedByApp|TestADroppedVerificationRunStillCountsInItsSuite|TestAnUpdateWithNoAppOfAKeptVerificationRunIsRecorded|TestCIStoreMarksTheMergeBotRun|TestAMergeWindowRunLeavesTheClaimInPlace|TestReconcileDoesNotRetainAnOlderRunOfTheMarkedApp|TestAHeldRunKeepsItsMark|TestAPendingMarkedVerificationRunHoldsNoSettlement|TestANewConclusionOfAnAppsVerificationRunSettlesAgain|TestAnUnfinishedMarkedVerificationRunHoldsNoReader|TestADropIsLoggedOnlyForAWriteThatLanded|TestACallerThatLeavesABatchLogsNoDrop|TestACallerCancelledInAHandedOverBatchSharesNothingWithIt|TestAHeldDeliveryLogsEachDropThatLanded|TestAMarkedRunOfAnAppTheWriterDoesNotListStaysByApp|TestMergeStatesKeepsEachAppsNewestRunInAnyOrder)$'
plant() { # name file old new
  python3 -I - "$2" "$3" "$4" <<'PY' || exit 70
import sys
p, old, new = sys.argv[1:]
t = open(p).read()
if t.count(old) != 1:
    sys.exit(f"fault does not apply: {old!r} found {t.count(old)} times in {p}")
open(p, 'w').write(t.replace(old, new))
PY
}
run_cistore() {
  (cd packages/envoy && go test -count=1 -run "$V" ./internal/cistore 2>&1) | grep -E '^(--- FAIL|ok|FAIL|panic)|\.go:[0-9]+:' | sed 's/^/    /'
}
summary() { echo "== $1"; }
W='^(TestAHeldCIDeliveryWritesTheLineItsRecordsMakeIt|TestGitHubCheckRunLineUsesHighestRecordDecisionInEitherPullRequestOrder)$'
run_webhook() {
  (cd packages/envoy && go test -count=1 -run "$W" ./internal/webhook 2>&1) | grep -E '^(--- FAIL|ok|FAIL|panic)|\.go:[0-9]+:' | sed 's/^/    /'
}

summary "vet"
(cd packages/envoy && go vet ./internal/cistore ./cmd/dispatch ./internal/webhook 2>&1 | sed -n 1,30p)
summary "control: no fault"
run_cistore
run_webhook

summary "M1 rearms(): only the window re-arms"
plant M1 packages/envoy/internal/cistore/own_checks.go 'return m == markWindow || m == markVerification' 'return m == markWindow'
run_cistore; git checkout -- packages/envoy

summary "M2 grouped(): Dispatch verification is grouped by conclusion"
plant M2 packages/envoy/internal/cistore/own_checks.go 'func (m ownMark) grouped() bool {
	return m != markVerification' 'func (m ownMark) grouped() bool {
	return true'
run_cistore; git checkout -- packages/envoy

summary "M3 dropsRun(): another App's run is kept"
plant M3 packages/envoy/internal/cistore/own_checks.go 'return found && rule.dropsOthers' 'return false && found && rule.dropsOthers'
run_cistore; git checkout -- packages/envoy

summary "M4 Legion merge order is not the window's name"
plant M4 packages/envoy/internal/cistore/own_checks.go 'names: []string{checknames.MergeWindowCheck, checknames.MergeOrderCheck}' 'names: []string{checknames.MergeWindowCheck}'
run_cistore; git checkout -- packages/envoy

summary "M5 the snapshot keeps a marked Dispatch verification run"
plant M5 packages/envoy/internal/cistore/cistore.go '		if check.own() == markNone {
			checkNames = append(checkNames, name)' '		if check.own() == markNone || check.own() == markVerification {
			checkNames = append(checkNames, name)'
run_cistore; git checkout -- packages/envoy

summary "M6 no store first-marks Dispatch verification (the listener's mark removed)"
plant M6 packages/envoy/internal/cistore/own_checks.go 'apps: slices.Clone(verifyApps), firstMarks: true, dropsOthers: true}' 'apps: slices.Clone(verifyApps), firstMarks: false, dropsOthers: true}'
run_cistore; git checkout -- packages/envoy

summary "M8 a dropped run is not noted under its suite"
plant M8 packages/envoy/internal/cistore/cistore.go 'return st.noteDroppedRun(observation), DecisionDropped' 'return false, DecisionDropped'
run_cistore; git checkout -- packages/envoy

summary "M9 no marked run is kept by App"
plant M9 packages/envoy/internal/cistore/cistore.go '		case run.Verification:
			st.keepLegacyApp(name, check.AppID, run)' '		case false && run.Verification:
			st.keepLegacyApp(name, check.AppID, run)'
run_cistore; git checkout -- packages/envoy

summary "M9b a marked run is kept by App only for an App the writer lists"
plant M9b packages/envoy/internal/cistore/cistore.go '		case run.Verification:
			st.keepLegacyApp(name, check.AppID, run)' '		case run.Verification && ownApp(check.AppID):
			st.keepLegacyApp(name, check.AppID, run)'
run_cistore; git checkout -- packages/envoy

summary "M10 the snapshot hashes a marked run kept by App"
plant M10 packages/envoy/internal/cistore/cistore.go '			if run.Verification {
				continue
			}
' ''
run_cistore; git checkout -- packages/envoy

summary "M11 a kept run's App is not taken from the name's other runs"
plant M11 packages/envoy/internal/cistore/cistore.go '	for _, run := range st.Runs[key] {
		if run.CheckRunID == id {
			observation.AppID = run.AppID' '	for _, run := range st.Runs[key] {
		if false && run.CheckRunID == id {
			observation.AppID = run.AppID'
run_cistore; git checkout -- packages/envoy

summary "M12 Record logs the drop before it checks the write's error"
plant M12 packages/envoy/internal/cistore/cistore.go '	if err != nil {
		return "", err
	}
	if line := mark.markedLine(); changed' '	if s.dropsRun(observation) {
		s.logDroppedRun(observation, app)
	}
	if err != nil {
		return "", err
	}
	if line := mark.markedLine(); changed'
plant M12b packages/envoy/internal/cistore/cistore.go '	if decision == DecisionDropped {
		s.logDroppedRun(observation, app)
	}
' ''
run_cistore; git checkout -- packages/envoy

summary "M17 RecordHeld logs no drop"
plant M17 packages/envoy/internal/cistore/cistore.go '		if record.Decision == DecisionDropped {
			held := observation' '		if false && record.Decision == DecisionDropped {
			held := observation'
run_cistore; git checkout -- packages/envoy

summary "M18 a drop answers DecisionRepeat"
plant M18 packages/envoy/internal/cistore/cistore.go 'return st.noteDroppedRun(observation), DecisionDropped' 'return st.noteDroppedRun(observation), DecisionRepeat'
run_cistore; git checkout -- packages/envoy

summary "M19 the held records leave out a drop the record held already"
plant M19 packages/envoy/internal/cistore/cistore.go 'if changed || pending.decision == DecisionRepeat || pending.decision == DecisionDropped {' 'if changed || pending.decision == DecisionRepeat {'
run_cistore; git checkout -- packages/envoy

summary "M20 waitsOnAnEnd waits on a marked verification run"
plant M20 packages/envoy/internal/cistore/cached.go '		if !check.own().holdsHead() {
			continue
		}
		switch classify(check) {
		case catRunning, catQueued:
			return true' '		switch classify(check) {
		case catRunning, catQueued:
			return true'
run_cistore; git checkout -- packages/envoy

summary "M21 the held line counts a marked verification run"
plant M21 packages/envoy/internal/cistore/loop.go '		if !check.own().holdsHead() {
			continue
		}
		counted++' '		counted++'
run_cistore; git checkout -- packages/envoy

summary "M22 the webhook line names a drop a redelivery"
plant M22 packages/envoy/internal/webhook/github.go '		if l.observation == "" {
			l.observation = eventline.ObservationDropped' '		if l.observation == "" {
			l.observation = eventline.ObservationRedelivery'
run_webhook; git checkout -- packages/envoy

summary "M23 a drop counts as stored"
plant M23 packages/envoy/internal/webhook/github.go '	case cistore.DecisionDropped:
	default:
		l.stored = true' '	default:
		l.stored = true'
run_webhook; git checkout -- packages/envoy

summary "M24 a held drop outranks a held repeat"
plant M24 packages/envoy/internal/webhook/github.go 'record.Decision == cistore.DecisionRepeat && decision == cistore.DecisionDropped:' 'record.Decision == cistore.DecisionDropped && decision == cistore.DecisionRepeat:'
run_webhook
run_cistore; git checkout -- packages/envoy

summary "M13 the fold does not re-arm on a changed decision by App"
plant M13 packages/envoy/internal/cistore/cistore.go '		} else if st.SettledEmitted && !maps.Equal(decided, st.verificationDecisions(key)) {' '		} else if false && st.SettledEmitted && !maps.Equal(decided, st.verificationDecisions(key)) {'
run_cistore; git checkout -- packages/envoy

summary "M14 MarkSettled compares no decision by App"
plant M14 packages/envoy/internal/cistore/cistore.go '	for name := range a.ChecksByApp {
		if !maps.Equal(a.verificationDecisions(name), b.verificationDecisions(name)) {' '	for name := range a.ChecksByApp {
		if false && !maps.Equal(a.verificationDecisions(name), b.verificationDecisions(name)) {'
plant M14b packages/envoy/internal/cistore/cistore.go '	for name := range b.ChecksByApp {
		if !maps.Equal(a.verificationDecisions(name), b.verificationDecisions(name)) {' '	for name := range b.ChecksByApp {
		if false && !maps.Equal(a.verificationDecisions(name), b.verificationDecisions(name)) {'
run_cistore; git checkout -- packages/envoy

summary "M16 the publication record hashes no decision by App"
plant M16 packages/envoy/internal/cistore/cistore.go '		if decisions := st.verificationDecisions(name); len(decisions) > 0 {' '		if decisions := st.verificationDecisions(name); false && len(decisions) > 0 {'
run_cistore; git checkout -- packages/envoy

summary "M15 a pending marked run holds readiness"
plant M15 packages/envoy/internal/cistore/cistore.go '		if !check.own().holdsHead() {
			continue
		}
		counted = true' '		counted = true'
run_cistore; git checkout -- packages/envoy

summary "M7 Dispatch passes no verification Apps to the reconcile writer"
plant M7 packages/envoy/cmd/dispatch/cireconcile.go 'cistore.WithWriterVerificationApps(verificationApps),' 'cistore.WithWriterVerificationApps(nil),'
(cd packages/envoy && go test -count=1 -run '^TestTheCIReconcilerGetsTheVerificationApps$' ./cmd/dispatch 2>&1) | grep -E '^(--- FAIL|--- SKIP|ok|FAIL|panic)|skip' | sed 's/^/    /'
git checkout -- packages/envoy
summary "M7 control: no fault"
(cd packages/envoy && go test -count=1 -v -run '^TestTheCIReconcilerGetsTheVerificationApps$' ./cmd/dispatch 2>&1) | grep -E '^(--- |ok|FAIL|panic)|SKIP' | sed 's/^/    /'
echo "== done"
