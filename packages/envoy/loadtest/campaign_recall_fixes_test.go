package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestCampaignGivesARerunAfterACutAttemptWhatItsHostsLifeLeaves(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, map[string][]string{"recall/prepared": {"recall-cut"}})
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	rc := tc.stateNow().Dumps[0].Copies[0].Recall
	if len(rc.Attempts) != 2 || rc.Attempts[0].Host != rc.Attempts[1].Host || rc.Passed == nil || !*rc.Passed {
		t.Fatalf("the prepared copy's check is %+v, want a cut attempt and a pass on the same host", rc)
	}
	first, again := rc.Attempts[0], rc.Attempts[1]
	host := tc.cluster.jobs[first.Host]
	deleteAfter, _ := time.Parse(time.RFC3339, argAfter(host.args, "--delete-after"))
	made := tc.cluster.jobs[again.Job].createdAt
	if again.Deadline <= first.Deadline || made.Add(time.Duration(again.Deadline)).After(deleteAfter.Add(-campaignLifeMargin)) ||
		argAfter(tc.cluster.jobs[again.Job].args, "--deadline") != clusterSeconds(again.Deadline) {
		t.Errorf("the rerun after the cut attempt (bound %s) is bounded at %s (--deadline %q), made at %s, want more than the bound within its host's life to %s",
			time.Duration(first.Deadline), time.Duration(again.Deadline), argAfter(tc.cluster.jobs[again.Job].args, "--deadline"), made, deleteAfter)
	}
}

func TestCampaignBoundsARerunWithinItsHostsPause(t *testing.T) {
	t.Parallel()
	table, err := readShapeTable(writeShapeTable(t, t.TempDir(), testShapeTable()))
	if err != nil {
		t.Fatal(err)
	}
	now := testCampaignSnapshot.Add(5 * time.Hour)
	paused := now.Add(-10 * time.Minute)
	c := &campaign{table: table, now: func() time.Time { return now }, st: &campaignState{Config: campaignConfig{RecallTime: campaignDuration(20 * time.Minute),
		Warmup: campaignDuration(30 * time.Minute), PrewarmDuration: campaignDuration(20 * time.Minute)},
		RecallVersions: []*campaignRecallVersion{{Hash: "v1", Time: campaignDuration(20 * time.Minute)}}}}
	host := &campaignJob{Name: "c1a2c-d1-w1-r1", Shape: "prod-32", Kind: shapeKindFirst, PausedAt: &paused,
		Args: []string{"--delete-after", stampUTC(now.Add(30 * time.Hour)), "--pause-max", "3600s"}, Planned: &campaignPlannedRun{Shape: "prod-32", Kind: shapeKindFirst}}
	for _, cut := range []bool{true, false} {
		if bound, err := c.rerunBound(host, cut); err != nil || bound != 35*time.Minute {
			t.Errorf("a rerun (after a cut %t) of a host paused 10 minutes of its hour is bounded at %s (%v), want the 35 minutes its pause leaves less 15 to start it", cut, bound, err)
		}
	}
}

func TestCampaignRunsANamedFixOnlyOnceWhenItsAttemptHasNoResult(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, map[string][]string{"recall/prepared": {"recall-invalid", "recall-none"}})
	var exit exitStatusError
	if err := tc.run(tc.start...); !errors.As(err, &exit) || exit.status != campaignExitStopped {
		t.Fatalf("the campaign ended with %v, want it stopped waiting for a fix; it printed:\n%s", err, &tc.out)
	}
	cp := copyOfState(tc.stateNow(), 1, tableCopyPrepared)
	const ref = "dispatch://example/comment/fix-with-no-result"
	args := []string{"-state", tc.state, "-resume", "-recall-fix", cp.Instance + "@" + stampUTC(testCampaignSnapshot) + "=" + ref}
	for range 2 {
		err := tc.run(args...)
		st := tc.stateNow()
		rc := copyOfState(st, 1, tableCopyPrepared).Recall
		fixed := 0
		for _, a := range rc.Attempts {
			if a.Fix == ref {
				fixed++
			}
		}
		if !errors.As(err, &exit) || exit.status != campaignExitStopped ||
			fixed != 1 || len(rc.Attempts) != 2 || rc.Attempts[1].Failure == "" || rc.Held != shapeRecallInvalid ||
			rc.Passed != nil || rc.FixWaits != "" || rc.HostLost != "" || st.Outcome == nil || st.Outcome.Named != "" {
			t.Fatalf("the same fix ended with %v and the check %+v (%d attempts for %s), want one fixed attempt with no result and a finite stop keeping the invalid check; it printed:\n%s",
				err, rc, fixed, ref, &tc.out)
		}
	}
}

func TestCampaignMovesAFixWithNoHostThatHoldsItsBoundToTheNextDump(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, map[string][]string{"recall/prepared": {"recall-invalid"}})
	var exit exitStatusError
	if err := tc.run(tc.start...); !errors.As(err, &exit) || exit.status != campaignExitStopped {
		t.Fatalf("the campaign ended with %v, want it stopped after every host's run ended; it printed:\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	prepared := copyOfState(st, 1, tableCopyPrepared)
	first := prepared.Recall.Attempts[0]
	if (&campaign{st: st, table: tc.table()}).hostLeft(st.Dumps[0], prepared) {
		t.Fatal("the prepared copy still has a run left to host its fix")
	}
	deleteAfter, _ := time.Parse(time.RFC3339, argAfter(tc.cluster.jobs[first.Host].args, "--delete-after"))
	tc.clock.at = deleteAfter.Add(-campaignLifeMargin - 40*time.Minute)
	const ref = "dispatch://example/comment/fix-late"
	err := tc.run("-state", tc.state, "-resume", "-recall-fix", prepared.Instance+"@"+stampUTC(testCampaignSnapshot)+"="+ref)
	st = tc.stateNow()
	rc := copyOfState(st, 1, tableCopyPrepared).Recall
	if !errors.As(err, &exit) || exit.status != campaignExitNextDump || len(rc.Attempts) != 1 ||
		rc.HostLost == "" || rc.Held != "" || rc.FixWaits != "" || rc.File != "" || st.Outcome != nil {
		t.Fatalf("the last host had only 40 minutes left, and the fix ended with %v and check %+v, want no attempt, no hold and the runs owed to the next dump; it printed:\n%s", err, rc, &tc.out)
	}
	rep, _, err := readStepFile[campaignReport](filepath.Join(st.Reports[len(st.Reports)-1], shapesReportFile), "report", "a shapes-report output", false)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(rep.NextDump, func(n campaignOwedEntry) bool { return slices.Contains(prepared.Shapes, n.Shape) }) ||
		slices.ContainsFunc(rep.CopiesStopped, func(s campaignCopyStop) bool { return s.Copy == prepared.Instance }) ||
		slices.ContainsFunc(rep.CopiesHeldCheck, func(s campaignCopyStop) bool { return s.Copy == prepared.Instance }) {
		t.Errorf("the last report owes %+v, stops %+v and holds %+v, want the prepared copy's runs owed and no copy stop or hold", rep.NextDump, rep.CopiesStopped, rep.CopiesHeldCheck)
	}
	for _, shape := range rep.Shapes {
		if slices.Contains(prepared.Shapes, shape.Name) && (shape.Held || shape.Stopped != "" || st.FailureStops[shape.Name] != "") {
			t.Errorf("the moved shape %s is held %t, stopped %q or failure-stopped %q, want none", shape.Name, shape.Held, shape.Stopped, st.FailureStops[shape.Name])
		}
	}
}

func TestCampaignEndsAHostsStepFourWhereANamedFixWouldNoLongerFit(t *testing.T) {
	t.Parallel()
	clock := &fakeCampaignClock{at: testCampaignSnapshot}
	deleteAfter := testCampaignSnapshot.Add(campaignDeleteAfter)
	threshold := deleteAfter.Add(-campaignLifeMargin - 50*time.Minute - campaignRecallStart)
	cluster := &fakeCampaignCluster{t: t, clock: clock, yields: map[string]string{}, fixRooms: map[string]string{}, steps: map[string]string{}, jobs: map[string]*fakeCampaignJob{
		"c1a2c-d1-w1-r1": {args: []string{"--prewarm", "restart:DISPATCH_MEANING_PREWARM_SESSIONS=3"}, reads: 1, outcome: "pass"}}}
	c := &campaign{dir: t.TempDir(), kube: cluster, now: clock.now, out: io.Discard, st: &campaignState{Schema: campaignSchema,
		Config:         campaignConfig{RecallTime: campaignDuration(20 * time.Minute)},
		RecallVersions: []*campaignRecallVersion{{Hash: "v1", Time: campaignDuration(20 * time.Minute)}},
		RecallFixes:    []string{"example-scratch-copy@" + stampUTC(testCampaignSnapshot) + "=dispatch://example/comment/fix-1"},
		Dumps: []*campaignDump{{Index: 1, Snapshot: testCampaignSnapshot, Copies: []*campaignCopy{{Key: tableCopyPrepared, Instance: "example-scratch-copy",
			Recall: &campaignCopyRecall{Held: shapeRecallInvalid, Attempts: []*campaignRecallAttempt{{Host: "c1a2c-d1-w1-r1", Instance: "example-scratch-host", Job: "c1a2c-0a1b2c3d-rc1"}}}}}}},
		Jobs: []*campaignJob{{Name: "c1a2c-d1-w1-r1", Role: campaignRoleShape, Dump: 1, State: jobRunning, Args: []string{"--delete-after", stampUTC(deleteAfter)}},
			{Name: "c1a2c-0a1b2c3d-rc1", Role: campaignRoleRecall, Dump: 1, State: jobSucceeded, Fetched: true}}}}
	for _, at := range []time.Time{threshold.Add(-time.Minute), threshold} {
		clock.at = at
		if err := c.cutForFixes(context.Background()); err != nil {
			t.Fatal(err)
		}
		if yielded := cluster.fixRooms["c1a2c-d1-w1-r1"] != ""; yielded != !at.Before(threshold) || len(cluster.yields) != 0 || (yielded && c.st.Jobs[0].Yielded != "prewarm-restart") {
			t.Errorf("at %s, %s before its instance's life ends, the host's step 4 ended %t (recorded %q), want it ended from %s on",
				at, deleteAfter.Sub(at), yielded, c.st.Jobs[0].Yielded, threshold)
		}
	}
}

func TestCampaignHoldsAFixWithANewInputUntilItsDryRun(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, map[string][]string{"recall/prepared": {"recall-invalid"}})
	_ = tc.run(tc.start...)
	cp := copyOfState(tc.stateNow(), 1, tableCopyPrepared)
	host := cp.Recall.Attempts[0].Host
	command, inputs := testRecallVersion(t, "v3")
	const ref = "dispatch://example/comment/fix-v3"
	key := cp.Instance + "@" + stampUTC(testCampaignSnapshot)
	reports := len(tc.tools.reports)
	err := tc.run("-state", tc.state, "-resume", "-recall-fix", key+"="+ref, "-recall-version-command", command, "-recall-version-input", inputs[0],
		"-recall-version-input", inputs[1], "-recall-version-commit", "7302730273027302730273027302730273027304", "-recall-value", "window_rows=500")
	st := tc.stateNow()
	rc := copyOfState(st, 1, tableCopyPrepared).Recall
	var exit exitStatusError
	switch {
	case !errors.As(err, &exit) || exit.status != campaignExitWaits:
		t.Errorf("the campaign with a fix that waits for its version's dry run ended with %v, want it waiting for an input; it printed:\n%s", err, &tc.out)
	case len(st.RecallVersions) != 2 || !slices.Equal(st.RecallVersions[1].Unproven, []string{"window_rows"}):
		t.Fatalf("the campaign keeps the versions %+v, want the fix's waiting for a dry run that passed window_rows", st.RecallVersions)
	case len(rc.Attempts) != 1 || rc.Awaiting == "" || rc.HostLost != "" || !strings.Contains(tc.out.String(), "-recall-version-dry-run"):
		t.Fatalf("the prepared copy's check is %+v, want no attempt at the unproven version, its invalid record set aside, its runs not moved, and the dry run asked for; it printed:\n%s", rc, &tc.out)
	case len(tc.tools.reports) == reports:
		t.Fatalf("no shapes-report followed the fix that waits for its dry run")
	}
	last := tc.tools.reports[len(tc.tools.reports)-1]
	if !slices.Contains(last, cp.Instance+"="+rc.File) || slices.Contains(last, "-host-lost") || string(testRecallRecord(t, rc.File)["fault"]) != `"awaiting_dry_run"` {
		t.Errorf("the last shapes-report took %v, want the copy's record %s marked awaiting_dry_run, which holds nothing and counts toward no stop, and no -host-lost", last, rc.File)
	}
	if slices.ContainsFunc(st.Jobs, func(j *campaignJob) bool { return j.Role == campaignRoleDelete && j.Host == host }) {
		t.Errorf("the host %s's instance was deleted while its fix waits for its dry run", host)
	}
	v := st.RecallVersions[1]
	unproven := filepath.Join(t.TempDir(), campaignDryRunCheckFile)
	b, _ := json.Marshal(campaignCheckProof{Version: v.Files, Inputs: recallVersionInputs(false, st.RecallVersions[0]), RecallTime: v.Time, RecallOnly: true})
	if err := os.WriteFile(unproven, b, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := tc.run("-state", tc.state, "-resume", "-recall-version-dry-run", unproven); err == nil || !strings.Contains(err.Error(), "window_rows") {
		t.Errorf("a dry run that passed no window_rows was taken for the version with %v, want it refused naming it", err)
	}
	dryRun := func(outcome string) (*testCampaign, string) {
		t.Helper()
		dry := newTestCampaign(t, map[string][]string{"recall/prepared": {outcome}})
		dry.start = append(dropFlags(testDryRunStart(dry.start), "-recall-command", "-recall-input", "-recall-commit"),
			"-recall-only", "-recall-command", command, "-recall-input", inputs[0], "-recall-input", inputs[1],
			"-recall-commit", "7302730273027302730273027302730273027304", "-recall-value", "window_rows=500")
		runErr := dry.run(dry.start...)
		if (outcome == "pass" && runErr != nil) || (outcome != "pass" && runErr == nil) {
			t.Fatalf("the recall-only producer for %s ended with %v; it printed:\n%s", outcome, runErr, &dry.out)
		}
		return dry, filepath.Join(dry.state, campaignDryRunCheckFile)
	}
	for _, outcome := range []string{"recall-input-fault", "recall-setup-stop"} {
		dry, path := dryRun(outcome)
		proof, proofErr := readRecallOnlyProof(path)
		if proofErr != nil || !maps.Equal(proof.Version, v.Files) || !slices.Contains(proof.Inputs, "window_rows") ||
			(outcome == "recall-input-fault" && (proof.Failure == "" || !strings.Contains(proof.InputFault, "document_cap"))) ||
			(outcome == "recall-setup-stop" && proof.SetupStop == "") {
			t.Fatalf("the recall-only producer for %s wrote %+v (%v), want the fix's proof with its refused input or setup stop; it printed:\n%s", outcome, proof, proofErr, &dry.out)
		}
		err := tc.run("-state", tc.state, "-resume", "-recall-version-dry-run", path)
		st := tc.stateNow()
		w, rc := st.RecallVersions[1], copyOfState(st, 1, tableCopyPrepared).Recall
		if !errors.As(err, &exit) || exit.status != campaignExitWaits || len(w.Unproven) == 0 || w.Failed != "" ||
			rc.Awaiting == "" || len(rc.Attempts) != 1 || st.Outcome != nil || len(st.FailureStops) != 0 {
			t.Errorf("after the produced proof %+v the version is %+v and check %+v (ended %v), want a finite wait with no new attempt or stop", proof, w, rc, err)
		}
		if posted := cmp.Or(proof.SetupStop, proof.InputFault); !strings.Contains(tc.out.String(), posted) {
			t.Errorf("the produced proof %+v did not post %q; it printed:\n%s", proof, posted, &tc.out)
		}
	}
	_, proof := dryRun("pass")
	err = tc.run("-state", tc.state, "-resume", "-recall-version-dry-run", proof)
	rc = copyOfState(tc.stateNow(), 1, tableCopyPrepared).Recall
	again := rc.Attempts[len(rc.Attempts)-1]
	if err != nil || len(rc.Attempts) != 2 || again.Fix != ref || again.Host != host || again.Version != v.Hash ||
		!slices.Contains(checkArgs(tc.cluster.jobs[again.Job].args, "--check-arg"), "window_rows=500") || rc.Passed == nil || !*rc.Passed {
		t.Errorf("after the version's dry run the check is %+v, want the fix run once on its host %s at %s given window_rows=500, and passed; the campaign ended with %v and printed:\n%s",
			rc, host, v.Hash, err, &tc.out)
	}
}

func TestCampaignBuildsATestOnlyFixIntoTheRunsServerCommit(t *testing.T) {
	t.Parallel()
	tc := newTestGoTestCampaign(t, map[string][]string{"recall/prepared": {"recall-invalid"}}, testGoTestServer)
	_ = tc.run(tc.start...)
	cp := copyOfState(tc.stateNow(), 1, tableCopyPrepared)
	key := cp.Instance + "@" + stampUTC(testCampaignSnapshot)
	const fixAt, serverCode = "f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1", "5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e"
	tc.tools.depths[fixAt] = 9000
	tc.tools.testFiles[fixAt] = maps.Clone(testRecallTestFiles)
	tc.tools.testFiles[fixAt][campaignRecallTestFiles[0]] = "func TestMeaningRecallCheck(t *testing.T) { t.Log(\"fixed\") }\n"
	tc.tools.testFiles[serverCode] = maps.Clone(testRecallTestFiles)
	tc.tools.testFiles[serverCode][campaignRecallTestFiles[0]] = "func TestMeaningRecallCheck(t *testing.T) { _ = meaningVectorWalkDepthV2 }\n"
	tc.tools.unbuildable[serverCode] = true
	resume := []string{"-state", tc.state, "-resume", "-recall-fix"}
	if err := tc.run(append(slices.Clone(resume), key+"=dispatch://example/comment/needs-the-server", "-recall-version-commit", serverCode)...); err == nil ||
		!strings.Contains(err.Error(), "server-code fix") {
		t.Errorf("a fixed test that does not build at the runs' server commit was taken with %v, want it refused as a server-code fix", err)
	}
	if n := len(tc.stateNow().RecallVersions); n != 1 {
		t.Fatalf("the refused fix left %d versions", n)
	}
	const ref = "dispatch://example/comment/test-only-fix"
	err := tc.run(append(resume, key+"="+ref, "-recall-version-commit", fixAt)...)
	st := tc.stateNow()
	v := st.RecallVersions[len(st.RecallVersions)-1]
	if len(st.RecallVersions) != 2 || v.Commit != fixAt || v.Fix != key+"="+ref {
		t.Fatalf("the campaign keeps the versions %+v, want the test's files at %s after the first; it ended with %v and printed:\n%s", st.RecallVersions, fixAt, err, &tc.out)
	}
	binary := filepath.Join(tc.state, "inputs", "recall-"+testGoTestServer+"-"+v.Hash[:12]+"-arm64.test")
	if !slices.ContainsFunc(tc.tools.builds, func(b []string) bool { return b[1] == testGoTestServer && b[2] == fixAt && b[7] == binary }) ||
		slices.ContainsFunc(tc.tools.builds, func(b []string) bool { return b[1] != testGoTestServer }) {
		t.Errorf("the check's test was built %v, want the fix's files from %s built into the runs' server commit %s as %s, and no build at another commit", tc.tools.builds, fixAt, testGoTestServer, binary)
	}
	rc := copyOfState(st, 1, tableCopyPrepared).Recall
	again := rc.Attempts[len(rc.Attempts)-1]
	args := tc.cluster.jobs[again.Job].args
	env := checkArgs(args, "--check-env")
	if again.Fix != ref || again.Version != v.Hash || argAfter(args, "--check-binary") != binary || argAfter(args, "--check-commit") != testGoTestServer ||
		!slices.Contains(env, "CB_RECALL_HEAD_SHA="+testGoTestServer) || !slices.Contains(env, "CB_RECALL_ISSUE_L=3000") {
		t.Errorf("the fix's check is %+v and took %q, want the fix's binary %s run at the runs' commit %s with its HEAD_SHA and depths", again, args, binary, testGoTestServer)
	}
	rec := testRecallRecord(t, rc.File)
	if string(rec["server_commit"]) != `"`+testGoTestServer+`"` || string(rec["check_commit"]) != `"`+fixAt+`"` || string(rec["check_version"]) != `"`+v.Hash+`"` ||
		rc.Passed == nil || !*rc.Passed {
		t.Errorf("the fix's check record names server_commit %s, check_commit %s and check_version %s (passed %v), want %s, %s, %s and a pass",
			rec["server_commit"], rec["check_commit"], rec["check_version"], rc.Passed, testGoTestServer, fixAt, v.Hash)
	}
}

func TestCampaignAppliesEachNamedFixResultOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ outcome, decision string }{
		{shapeRecallPass, ""},
		{shapeRecallMiss, ""},
		{shapeRecallInvalid, ""},
		{shapeRecallControlNeverFalls, ""},
		{shapeRecallControlNeverFalls, shapeRecallPass},
		{shapeRecallControlNeverFalls, shapeRecallMiss},
	} {
		outcome := tc.outcome
		t.Run(outcome+"/"+cmp.Or(tc.decision, "result"), func(t *testing.T) {
			dir := t.TempDir()
			firstDir := filepath.Join(dir, "first")
			if err := os.MkdirAll(firstDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := writeIndentedJSON(filepath.Join(firstDir, campaignRecallFile), map[string]any{"outcome": outcome}); err != nil {
				t.Fatal(err)
			}
			at := testCampaignSnapshot
			attempt := &campaignJob{Name: "fixed-check", Role: campaignRoleRecall, Dump: 1, Copy: tableCopyPrepared,
				State: jobSucceeded, Fetched: true, Dir: firstDir}
			run := &campaignJob{Name: "measured-run", Role: campaignRoleShape, Dump: 1, Shape: "prod-32",
				Kind: shapeKindFirst, Judged: true, Decided: true}
			recall := &campaignCopyRecall{ServerCommit: testGoTestServer, File: filepath.Join(dir, "earlier-record.json"),
				Attempts: []*campaignRecallAttempt{{Job: attempt.Name, Fix: "example/fix-one", Version: "v1"}}}
			copy := &campaignCopy{Key: tableCopyPrepared, Role: campaignRolePrepare, Recall: recall}
			c := &campaign{dir: dir, out: io.Discard, now: func() time.Time { return at }, st: &campaignState{Schema: campaignSchema,
				RecallVersions: []*campaignRecallVersion{{Hash: "v1", Commit: testRecallCommit}},
				Dumps:          []*campaignDump{{Index: 1, Copies: []*campaignCopy{copy}}}, Jobs: []*campaignJob{run, attempt}}}
			if next, err := c.recallEnded(context.Background(), attempt); err != nil || next != nil {
				t.Fatalf("first result returned next=%v, error=%v", next, err)
			}
			if run.Decided || recall.File != filepath.Join(firstDir, "recall-record.json") {
				t.Fatalf("first result left decided=%t and record=%q", run.Decided, recall.File)
			}
			if tc.decision != "" {
				if err := c.decideRecall(c.st.Dumps[0], copy, tc.decision+":example/decision"); err != nil {
					t.Fatal(err)
				}
			}
			wantFile, wantPassed, wantHeld := recall.File, recall.Passed, recall.Held
			run.Decided = true
			if err := c.save(); err != nil {
				t.Fatal(err)
			}
			if next, err := c.recallEnded(context.Background(), attempt); err != nil || next != nil {
				t.Fatalf("repeated result returned next=%v, error=%v", next, err)
			}
			saved, err := readCampaignState(dir)
			if err != nil || !run.Decided || !saved.Jobs[0].Decided {
				t.Fatalf("repeated completed fix invalidated a subsequent decision: decided=%t, state error=%v", run.Decided, err)
			}
			savedRecall := saved.Dumps[0].Copies[0].Recall
			if recall.File != wantFile || savedRecall.File != wantFile || recall.Held != wantHeld || savedRecall.Held != wantHeld ||
				(recall.Passed == nil) != (wantPassed == nil) || (savedRecall.Passed == nil) != (wantPassed == nil) {
				t.Fatalf("repeated completed fix replaced the recall decision: recall=%+v, saved=%+v", recall, savedRecall)
			}
			if wantPassed != nil && (*recall.Passed != *wantPassed || *savedRecall.Passed != *wantPassed) {
				t.Fatalf("repeated completed fix changed the decided outcome: recall=%+v, saved=%+v", recall, savedRecall)
			}
			if got := testRecallRecord(t, filepath.Join(firstDir, "recall-record.json")); string(got["outcome"]) != `"`+outcome+`"` {
				t.Fatalf("the original terminal outcome was overwritten: %s", got["outcome"])
			}

			nextDir := filepath.Join(dir, "next")
			if err := os.MkdirAll(nextDir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := writeIndentedJSON(filepath.Join(nextDir, campaignRecallFile), map[string]any{"outcome": outcome}); err != nil {
				t.Fatal(err)
			}
			nextAttempt := &campaignJob{Name: "next-fixed-check", Role: campaignRoleRecall, Dump: 1, Copy: tableCopyPrepared,
				State: jobSucceeded, Fetched: true, Dir: nextDir}
			recall.Attempts = append(recall.Attempts, &campaignRecallAttempt{Job: nextAttempt.Name, Fix: "example/fix-two", Version: "v1"})
			c.st.Jobs = append(c.st.Jobs, nextAttempt)
			if _, err := c.recallEnded(context.Background(), nextAttempt); err != nil {
				t.Fatal(err)
			}
			if run.Decided || recall.File != filepath.Join(nextDir, "recall-record.json") {
				t.Fatalf("a later fix did not replace the earlier result: decided=%t, recall=%+v", run.Decided, recall)
			}
			if outcome == shapeRecallPass || outcome == shapeRecallMiss {
				if recall.Passed == nil || *recall.Passed != (outcome == shapeRecallPass) || recall.Held != "" {
					t.Fatalf("a later fix lost its result: %+v", recall)
				}
			} else if recall.Passed != nil || recall.Held != outcome {
				t.Fatalf("a later fix lost its hold: %+v", recall)
			}
		})
	}
}

func TestCampaignResumesARecallFetchedBeforeItsResultWasApplied(t *testing.T) {
	t.Parallel()
	for _, route := range []string{"advance", "finish"} {
		t.Run(route, func(t *testing.T) {
			tc := newTestCampaign(t, nil)
			if err := tc.run(tc.start...); err != nil {
				t.Fatal(err)
			}
			st := tc.stateNow()
			cp := copyOfState(st, 1, tableCopyPrepared)
			rc := cp.Recall
			a := rc.Attempts[len(rc.Attempts)-1]
			job := jobOfName(st, a.Job)
			wantFile := rc.File
			if route == "advance" {
				st.Outcome = nil
				st.Dumps[0].Done = ""
			} else {
				a.Fix = "example/interrupted-fix"
			}
			rc.File, rc.Passed, rc.Held = "", nil, ""
			a.Record, a.Failure, job.Fetched = "", "", false
			c := &campaign{dir: tc.state, st: st, out: &tc.out, now: tc.clock.now, kube: tc.cluster}
			if err := c.fetch(context.Background(), job); err != nil {
				t.Fatal(err)
			}
			interrupted := tc.stateNow()
			if !jobOfName(interrupted, job.Name).Fetched || copyOfState(interrupted, 1, tableCopyPrepared).Recall.File != "" {
				t.Fatal("the saved interruption is not between fetch and result application")
			}
			made := slices.Clone(tc.cluster.creates)
			kube := &hookedCampaignCluster{fakeCampaignCluster: tc.cluster, fetched: func(name, _ string) {
				if name == job.Name {
					t.Error("resume fetched the completed recall again instead of applying its retained result")
				}
			}}
			if err := tc.runOn(kube, tc.tools, "-state", tc.state, "-resume"); err != nil {
				t.Fatalf("resume ended with %v; it printed:\n%s", err, &tc.out)
			}
			resumed := copyOfState(tc.stateNow(), 1, tableCopyPrepared).Recall
			if resumed.File != wantFile || resumed.Passed == nil || !*resumed.Passed || resumed.Held != "" {
				t.Fatalf("resume lost the fetched recall result: %+v", resumed)
			}
			if len(resumed.Attempts) != len(rc.Attempts) || !slices.Equal(tc.cluster.creates, made) {
				t.Fatal("resume repeated a completed attempt or created another job")
			}
		})
	}
}
