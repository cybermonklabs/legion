package main

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

// testNextDump is -resume's args for the next dump at the fake clock's now, at the new head given
// where it is not "".
func testNextDump(tc *testCampaign, head string) []string {
	snapshot := tc.clock.now().Truncate(time.Second)
	args := []string{"-state", tc.state, "-resume", "-dump-bucket", "example-dumps", "-dump-prefix", "dumps/" + stampUTC(snapshot) + "/", "-dump-snapshot", stampUTC(snapshot)}
	if head != "" {
		args = append(args, "-server-commit", head, "-base-commit", testBaseCommit, "-dispatch-image", "example.invalid/envoy-next"+testDigest)
	}
	return args
}

// testStoppedOnTwoDumps is whether the campaign ended stopped on a copy whose recall check passed on
// neither of two dumps in a row.
func testStoppedOnTwoDumps(err error, st *campaignState) bool {
	var exit exitStatusError
	return errors.As(err, &exit) && exit.status == campaignExitStopped && st.Outcome != nil &&
		slices.ContainsFunc(st.Stops, func(s campaignStop) bool {
			return s.Copy != "" && strings.Contains(s.Reason, "passed on neither of two dumps")
		})
}

// A check that had no proof and that its architect decides a miss is a miss: its record says so with
// the decision's reference, the copy's runs are void and the dump ends as on a missed check, and the
// dump counts toward the two-dumps stop, so a miss on the next dump stops the campaign on the
// prepared copy.
func TestCampaignCountsANoProofCheckDecidedAMissAsAMiss(t *testing.T) {
	tc := newTestCampaign(t, map[string][]string{"recall/prepared": {"recall-no_proof", "recall-miss"}})
	_ = tc.run(tc.start...)
	cp := copyOfState(tc.stateNow(), 1, tableCopyPrepared)
	const ref = "dispatch://example/comment/no-proof-ruled-a-miss"
	err := tc.run("-state", tc.state, "-resume", "-recall-decision", cp.Instance+"@"+stampUTC(testCampaignSnapshot)+"=miss:"+ref)
	st := tc.stateNow()
	rc := copyOfState(st, 1, tableCopyPrepared).Recall
	rec := testRecallRecord(t, rc.File)
	var exit exitStatusError
	switch {
	case rc.Passed == nil || *rc.Passed || rc.Held != "" || string(rec["outcome"]) != `"miss"` || string(rec["decided_by"]) != `"`+ref+`"`:
		t.Fatalf("after the miss decision the check is %+v with outcome %s decided by %s, want a miss recorded with the decision's reference", rc, rec["outcome"], rec["decided_by"])
	case !errors.As(err, &exit) || exit.status != campaignExitNextDump || !st.Dumps[0].RecallMissed:
		t.Fatalf("the campaign after the miss decision ended with %v (dump 1 missed %t), want the dump ended on a missed check; it printed:\n%s", err, st.Dumps[0].RecallMissed, &tc.out)
	}
	if last := tc.tools.reports[len(tc.tools.reports)-1]; !slices.Contains(last, cp.Instance+"="+rc.File) {
		t.Errorf("the last shapes-report took %v, want the decided record %s as the copy's -recall", last, rc.File)
	}
	const head = "fedcba9876543210"
	tc.tools.depths[head] = 4000
	err = tc.run(testNextDump(tc, head)...)
	if st := tc.stateNow(); !testStoppedOnTwoDumps(err, st) {
		t.Errorf("dump 2's miss after dump 1's no proof decided a miss ended with %v and the stops %+v, want the campaign stopped on the prepared copy; it printed:\n%s", err, st.Stops, &tc.out)
	}
}

// A fixed rerun the architect decides on a check that had no proof, named after its host's step 5,
// runs on the instance that host kept with a full attempt's bound: here the host is the head's delay
// control on a dump that carries only a second run and its controls, which ended its last step while
// the copy's runs waited for the decision.
func TestCampaignRunsAFixedRerunDecisionOnAControlHostAfterItsStepFive(t *testing.T) {
	tc := newTestCampaign(t, map[string][]string{"recall/prepared": {"pass", "recall-no_proof"}, "ep-32-cache/second": {"measures-late"}})
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	_ = tc.run(append(testNextDump(tc, ""), "-taken", "ep-32-cache")...)
	st := tc.stateNow()
	cp := copyOfState(st, 2, tableCopyPrepared)
	rc := cp.Recall
	if rc == nil || len(rc.Attempts) != 1 || rc.Held != shapeRecallControlNeverFalls {
		t.Fatalf("dump 2's check is %+v, want it held once on no proof; it printed:\n%s", rc, &tc.out)
	}
	host := jobOfName(st, rc.Attempts[0].Host)
	if host.Kind != shapeKindControlDelay || !tc.cluster.jobs[host.Name].ended {
		t.Fatalf("dump 2's check was hosted by %s's %s run (ended %t), want the head's delay control, its last step ended", host.Shape, host.Kind, tc.cluster.jobs[host.Name].ended)
	}
	const ref = "dispatch://example/comment/no-proof-fixed-rerun"
	err := tc.run("-state", tc.state, "-resume", "-recall-fix", cp.Instance+"@"+stampUTC(st.Dumps[1].Snapshot)+"="+ref)
	rc = copyOfState(tc.stateNow(), 2, tableCopyPrepared).Recall
	again := rc.Attempts[len(rc.Attempts)-1]
	switch {
	case len(rc.Attempts) != 2 || again.Fix != ref || again.Host != host.Name:
		t.Fatalf("dump 2's check after the decision is %+v, want the fixed rerun on the delay control's kept instance; the campaign ended with %v and printed:\n%s", rc, err, &tc.out)
	case again.Deadline != campaignDuration(50*time.Minute) || tc.cluster.jobs[again.Job].createdAt.Before(tc.cluster.jobs[host.Name].endedAt):
		t.Errorf("the fixed rerun is bounded at %s, made at %s, want a full bound of 50 minutes after its host's end at %s",
			time.Duration(again.Deadline), tc.cluster.jobs[again.Job].createdAt, tc.cluster.jobs[host.Name].endedAt)
	case rc.Passed == nil || !*rc.Passed || err != nil:
		t.Errorf("dump 2's check after the fixed rerun is %+v and the campaign ended with %v, want it passed and the campaign on; it printed:\n%s", rc, err, &tc.out)
	}
}

// A Go test campaign taken up at a raise whose commit leaves the test's own files unchanged keeps the
// version its dry run proved: no new dry run, no wait, the check built at the raise's commit and run
// on the next dump.
func TestCampaignTakesAGoTestRaiseWithItsFilesUnchangedWithNoDryRun(t *testing.T) {
	tc := newTestGoTestCampaign(t, map[string][]string{"recall/prepared": {"recall-miss"}}, testGoTestServer)
	var exit exitStatusError
	if err := tc.run(tc.start...); !errors.As(err, &exit) || exit.status != campaignExitNextDump {
		t.Fatalf("the campaign ended with %v, want the next dump to owe the rest; it printed:\n%s", err, &tc.out)
	}
	const head = "fedcba9876543210fedcba9876543210fedcba98"
	tc.tools.depths[head] = 4000
	err := tc.run(testNextDump(tc, head)...)
	st := tc.stateNow()
	if err != nil || len(st.RecallVersions) != 1 || len(st.Dumps) != 2 {
		t.Fatalf("the raise with the test's files unchanged ended with %v and the versions %+v, want the dry run's version kept and the next dump run; it printed:\n%s", err, st.RecallVersions, &tc.out)
	}
	for _, cp := range st.Dumps[1].Copies {
		a := cp.Recall.Attempts[0]
		if args := tc.cluster.jobs[a.Job].args; a.Version != st.RecallVersions[0].Hash || argAfter(args, "--check-commit") != head || cp.Recall.Passed == nil || !*cp.Recall.Passed {
			t.Errorf("dump 2's copy %s's check ran %s at %q (%+v), want the dry run's version %s run at the raise's commit and passed", cp.Key, a.Version, argAfter(args, "--check-commit"), cp.Recall, st.RecallVersions[0].Hash)
		}
	}
}

// A check with no result posts its E and ERROR lines for the check's owner at once, whatever its end:
// a non-zero exit, an M line naming another head, or no V line.
func TestCampaignPostsANoResultChecksLinesForTheChecksOwnerAtOnce(t *testing.T) {
	for _, outcome := range []string{"recall-none", "recall-other-head", "recall-no-verdict"} {
		t.Run(outcome, func(t *testing.T) {
			tc := newTestCampaign(t, map[string][]string{"recall/prepared": {outcome}})
			err := tc.run(tc.start...)
			rc := copyOfState(tc.stateNow(), 1, tableCopyPrepared).Recall
			first := rc.Attempts[0]
			if first.Record == "" || !strings.Contains(tc.out.String(), "post its E and ERROR lines (post in "+first.Record+") for the check's owner") {
				t.Errorf("the check that ended %s (%s) posted nothing for the check's owner; the campaign ended with %v and printed:\n%s", outcome, first.Failure, err, &tc.out)
			}
		})
	}
}

// After a second no result, an invalid check or one that had no proof, the host goes on to its next
// step at once: it is resumed at the poll that reads its check's end, never held until --pause-max.
func TestCampaignSendsTheHostOnAtOnceAfterItsCheckEnds(t *testing.T) {
	for _, c := range []struct {
		name     string
		outcomes map[string][]string
		tries    int
	}{
		{"a second no result", map[string][]string{"recall/prepared": {"recall-none", "recall-none"}, "large-48/first": {"measures-late"}}, 2},
		{"invalid", map[string][]string{"recall/prepared": {"recall-invalid"}}, 1},
		{"no proof", map[string][]string{"recall/prepared": {"recall-no_proof"}}, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			tc := newTestCampaign(t, c.outcomes)
			_ = tc.run(tc.start...)
			rc := copyOfState(tc.stateNow(), 1, tableCopyPrepared).Recall
			last := rc.Attempts[c.tries-1]
			resumed, ended := tc.cluster.resumes[last.Host], tc.cluster.jobs[last.Job].endedAt
			if len(rc.Attempts) < c.tries || rc.Attempts[0].Host != last.Host || resumed.IsZero() || resumed.Before(ended) || resumed.After(ended.Add(10*time.Minute)) {
				t.Errorf("the host %s was resumed at %s, its check's last attempt there ending at %s, want it resumed by the next poll, 10 minutes on; it printed:\n%s", last.Host, resumed, ended, &tc.out)
			}
		})
	}
}

// A fix that is a later version of the check runs that version on the check it fixes and on every
// later attempt: here the fixed copy's rerun and the A' copy's check, whose host is made only after
// the fix is named.
func TestCampaignRunsAFixVersionOnTheCheckItFixesAndEveryLaterAttempt(t *testing.T) {
	tc := newTestCampaign(t, map[string][]string{"recall/prepared": {"recall-invalid"}, tableCopyAPrime: {"slow"}})
	tc.cluster.crashWhen = func(st *campaignState) bool {
		var prepared, aprime *campaignCopy
		for _, cp := range st.Dumps[0].Copies {
			switch cp.Key {
			case tableCopyPrepared:
				prepared = cp
			case tableCopyAPrime:
				aprime = cp
			}
		}
		return prepared != nil && prepared.Recall != nil && prepared.Recall.Held == shapeRecallInvalid && aprime != nil && (aprime.Recall == nil || len(aprime.Recall.Attempts) == 0)
	}
	if err := tc.run(tc.start...); !errors.Is(err, errFakeCampaignCrash) {
		t.Fatalf("the campaign ended with %v, want the pod replaced once the prepared copy's check was invalid, before the A' copy's ran; it printed:\n%s", err, &tc.out)
	}
	cp := copyOfState(tc.stateNow(), 1, tableCopyPrepared)
	command, inputs := testRecallVersion(t, "v2")
	err := tc.run("-state", tc.state, "-resume", "-recall-fix", cp.Instance+"@"+stampUTC(testCampaignSnapshot)+"=dispatch://example/comment/fix-v2",
		"-recall-version-command", command, "-recall-version-input", inputs[0], "-recall-version-input", inputs[1],
		"-recall-version-commit", "7302730273027302730273027302730273027303", "-recall-version-time", "1h")
	st := tc.stateNow()
	if len(st.RecallVersions) != 2 {
		t.Fatalf("the campaign keeps the versions %+v, want the fix's after the first; it ended with %v and printed:\n%s", st.RecallVersions, err, &tc.out)
	}
	v := st.RecallVersions[1]
	later := append(slices.Clone(copyOfState(st, 1, tableCopyPrepared).Recall.Attempts[1:]), copyOfState(st, 1, tableCopyAPrime).Recall.Attempts...)
	if len(later) < 2 {
		t.Fatalf("the attempts after the fix are %+v, want the fixed copy's rerun and the A' copy's check", later)
	}
	for _, a := range later {
		if a.Version != v.Hash || argAfter(tc.cluster.jobs[a.Job].args, "--deadline") != "5400s" {
			t.Errorf("the attempt %s after the fix ran version %s bounded at %q, want the fix's %s at its hour and 30 minutes", a.Job, a.Version, argAfter(tc.cluster.jobs[a.Job].args, "--deadline"), v.Hash)
		}
	}
}

// A fix named once its host's instance's life no longer holds a full bound runs on the next run of
// the copy at the head's build to end its step 2, where one is left: here prod-32, wave 1's seventh
// run, which waits for one of five places and is made once the check held the copy, so it pauses
// after its measured step for the fix.
func TestCampaignRunsALateFixOnTheNextRunOfItsCopyToEndItsStepTwo(t *testing.T) {
	outcomes := map[string][]string{"recall/prepared": {"recall-invalid"}}
	for _, shape := range []string{"large-48", "shared-64", "ep-32-cache", "n4-48", "n4-48-inrow"} {
		outcomes[shape+"/first"] = []string{"slow"}
	}
	tc := newTestCampaign(t, outcomes)
	table := testShapeTable()
	table["fleet"].(map[string]any)["places"] = 5
	tc.start[slices.Index(tc.start, "-table")+1] = writeShapeTable(t, t.TempDir(), table)
	tc.cluster.crashWhen = func(st *campaignState) bool {
		next := jobOfState(st, "prod-32", shapeKindFirst)
		cp := copyOfState(st, 1, tableCopyPrepared)
		return cp.Recall != nil && cp.Recall.Held == shapeRecallInvalid && next != nil && next.State == jobCreating
	}
	if err := tc.run(tc.start...); !errors.Is(err, errFakeCampaignCrash) {
		t.Fatalf("the campaign ended with %v, want the pod replaced at prod-32's create, once the prepared copy's check was invalid; it printed:\n%s", err, &tc.out)
	}
	cp := copyOfState(tc.stateNow(), 1, tableCopyPrepared)
	first := cp.Recall.Attempts[0]
	deleteAfter, _ := time.Parse(time.RFC3339, argAfter(tc.cluster.jobs[first.Host].args, "--delete-after"))
	tc.clock.at = deleteAfter.Add(-campaignLifeMargin - 40*time.Minute)
	const ref = "dispatch://example/comment/fix-late"
	err := tc.run("-state", tc.state, "-resume", "-recall-fix", cp.Instance+"@"+stampUTC(testCampaignSnapshot)+"="+ref)
	st := tc.stateNow()
	rc := copyOfState(st, 1, tableCopyPrepared).Recall
	next := jobOfState(st, "prod-32", shapeKindFirst)
	if !slices.ContainsFunc(rc.Attempts, func(a *campaignRecallAttempt) bool { return a.Fix == ref && a.Host == next.Name }) || rc.HostLost != "" || rc.Passed == nil || !*rc.Passed {
		t.Errorf("the prepared copy's check is %+v, want the fix run on prod-32's run %s, the next of the copy to end its step 2, and passed, its runs not moved; the campaign ended with %v and printed:\n%s",
			rc, next.Name, err, &tc.out)
	}
}

// A recall part's dry run that does not pass sends the copy's record back to invalid, and with no
// fix by the next dump that dump counts in the copy's row: a miss on dump 1, then the failed dry
// run of dump 2's fix, stops the campaign on the prepared copy, two dumps with no pass.
func TestCampaignStopsACopyWhoseRecallPartDryRunFailedOnTheSecondDumpInARow(t *testing.T) {
	tc := newTestCampaign(t, map[string][]string{"recall/prepared": {"recall-miss", "recall-invalid"}})
	var exit exitStatusError
	if err := tc.run(tc.start...); !errors.As(err, &exit) || exit.status != campaignExitNextDump {
		t.Fatalf("the campaign ended with %v, want the next dump to owe the rest; it printed:\n%s", err, &tc.out)
	}
	const head = "fedcba9876543210"
	tc.tools.depths[head] = 4000
	_ = tc.run(testNextDump(tc, head)...)
	cp := copyOfState(tc.stateNow(), 2, tableCopyPrepared)
	if cp.Recall.Held != shapeRecallInvalid {
		t.Fatalf("dump 2's check is %+v, want it invalid; it printed:\n%s", cp.Recall, &tc.out)
	}
	command, inputs := testRecallVersion(t, "v5")
	_ = tc.run("-state", tc.state, "-resume", "-recall-fix", cp.Instance+"@"+stampUTC(tc.stateNow().Dumps[1].Snapshot)+"=dispatch://example/comment/fix-v5",
		"-recall-version-command", command, "-recall-version-input", inputs[0], "-recall-version-input", inputs[1],
		"-recall-version-commit", "7302730273027302730273027302730273027306", "-recall-value", "window_rows=500")
	if st := tc.stateNow(); st.Outcome != nil {
		t.Fatalf("the fix waiting for its dry run ended the campaign %+v, want it waiting, counted toward no stop", st.Outcome)
	}
	v := tc.stateNow().RecallVersions[1]
	err := tc.run("-state", tc.state, "-resume", "-recall-version-dry-run", testRecallOnlyProof(t, v, "has no result: the check exited 2", ""))
	if st := tc.stateNow(); !testStoppedOnTwoDumps(err, st) {
		t.Errorf("after dump 2's fix failed its dry run the campaign ended with %v and the stops %+v, want it stopped on the prepared copy's two dumps with no pass; it printed:\n%s", err, st.Stops, &tc.out)
	}
}

// A counted copy found not ready for its check, by the wait for its fill and pass indexes or by the
// check's own setup stop, is an order fault on the host: its STOPPED line goes to the architect, and
// the check takes the no-result route, once more on its host.
func TestCampaignPostsACountedCopyNotReadyAsAnOrderFaultThenRerunsIt(t *testing.T) {
	for _, outcome := range []string{"recall-not-ready", "recall-setup-stop"} {
		t.Run(outcome, func(t *testing.T) {
			tc := newTestCampaign(t, map[string][]string{"recall/prepared": {outcome}})
			err := tc.run(tc.start...)
			rc := copyOfState(tc.stateNow(), 1, tableCopyPrepared).Recall
			first := rc.Attempts[0]
			if !strings.Contains(tc.out.String(), "an order fault on the host: post its STOPPED line (post in "+first.Record+") for the architect") {
				t.Errorf("the counted copy not ready (%s) was not posted for the architect as an order fault; it printed:\n%s", first.Failure, &tc.out)
			}
			if len(rc.Attempts) != 2 || rc.Attempts[1].Host != first.Host || rc.Passed == nil || !*rc.Passed || err != nil {
				t.Errorf("the check is %+v and the campaign ended with %v, want one rerun on its host, passed", rc, err)
			}
		})
	}
}

// Each attempt's Job waits up to -ready-max for its copy before its check: the given time's fit
// counts that wait in the attempt and its rerun, and a host's instance holds a fix only while its life
// holds the attempt's bound and the wait.
func TestCampaignHoldsTheWaitForTheCopyInEachAttemptsBound(t *testing.T) {
	tc := newTestCampaign(t, nil)
	tc.start = append(tc.start, "-ready-max", "20h")
	if err := tc.run(tc.start...); err == nil || !strings.Contains(err.Error(), "does not fit") || len(tc.cluster.creates) != 0 {
		t.Errorf("the campaign whose copies may take 20 hours to be ready ended with %v and made %v, want its check's time refused as not fitting", err, tc.cluster.creates)
	}
	deleteAfter := testCampaignSnapshot.Add(campaignDeleteAfter)
	c := &campaign{st: &campaignState{Config: campaignConfig{ReadyMax: campaignDuration(30 * time.Minute)},
		RecallVersions: []*campaignRecallVersion{{Hash: "v1", Time: campaignDuration(20 * time.Minute)}}}}
	host := &campaignJob{Name: "c1a2c-d1-w1-r1", Args: []string{"--delete-after", stampUTC(deleteAfter)}}
	for _, at := range []struct {
		left  time.Duration
		holds bool
	}{{80 * time.Minute, true}, {79 * time.Minute, false}} {
		now := deleteAfter.Add(-campaignLifeMargin - at.left)
		c.now = func() time.Time { return now }
		if got := c.holdsBound(host); got != at.holds {
			t.Errorf("with %s of the host's life left beyond its margin, its instance holds a fix %t, want %t: 50 minutes' bound and the 30-minute wait", at.left, got, at.holds)
		}
	}
}
