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

func TestCampaignSendsAFixTheHostsLifeNoLongerHoldsToTheNextHost(t *testing.T) {
	tc := newTestCampaign(t, map[string][]string{"recall/prepared": {"recall-invalid"}})
	preparedOf := func(st *campaignState) *campaignCopy {
		return st.Dumps[0].Copies[slices.IndexFunc(st.Dumps[0].Copies, func(cp *campaignCopy) bool { return cp.Key == tableCopyPrepared })]
	}
	tc.cluster.crashWhen = func(st *campaignState) bool {
		rc := preparedOf(st).Recall
		return rc != nil && rc.Held == shapeRecallInvalid && jobOfName(st, rc.Attempts[0].Host).Resumed
	}
	if err := tc.run(tc.start...); !errors.Is(err, errFakeCampaignCrash) {
		t.Fatalf("the campaign ended with %v, want the pod replaced once the invalid check's host was resumed; it printed:\n%s", err, &tc.out)
	}
	prepared := preparedOf(tc.stateNow())
	first := prepared.Recall.Attempts[0]
	deleteAfter, _ := time.Parse(time.RFC3339, argAfter(tc.cluster.jobs[first.Host].args, "--delete-after"))
	tc.clock.at = deleteAfter.Add(-campaignLifeMargin - 40*time.Minute)
	const ref = "dispatch://example/comment/fix-late"
	if err := tc.run("-state", tc.state, "-resume", "-recall-fix", prepared.Instance+"@"+stampUTC(testCampaignSnapshot)+"="+ref); errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the campaign taken up with the fix spun past %s without ending its dump: %v; it printed:\n%s", testCampaignBound, err, &tc.out)
	}
	rc := preparedOf(tc.stateNow()).Recall
	if slices.ContainsFunc(rc.Attempts, func(a *campaignRecallAttempt) bool { return a.Fix == ref && a.Host == first.Host }) {
		t.Errorf("the fix ran on the host %s's instance, whose life no longer held a full bound: %+v", first.Host, rc.Attempts)
	}
	if !slices.ContainsFunc(rc.Attempts, func(a *campaignRecallAttempt) bool { return a.Fix == ref && a.Job != "" }) && rc.HostLost == "" {
		t.Errorf("the prepared copy's check is %+v, want the fix run on the copy's next host or its runs moved to the next dump; it printed:\n%s", rc, &tc.out)
	}
}

func TestCampaignEndsAHostsStepFourWhereANamedFixWouldNoLongerFit(t *testing.T) {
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
	for _, waits := range []campaignCheckProof{
		{Failure: "has no result: the check exited 3", InputFault: "it refused the input window_rows"},
		{SetupStop: "pass_index:search_items(project_key,kind,issue_key)"},
	} {
		waits.Version, waits.Inputs, waits.RecallTime, waits.RecallOnly = v.Files, recallVersionInputs(false, v), v.Time, true
		path := filepath.Join(t.TempDir(), campaignDryRunCheckFile)
		b, _ = json.Marshal(waits)
		if err := os.WriteFile(path, b, 0o644); err != nil {
			t.Fatal(err)
		}
		err := tc.run("-state", tc.state, "-resume", "-recall-version-dry-run", path)
		st := tc.stateNow()
		if w, rc := st.RecallVersions[1], copyOfState(st, 1, tableCopyPrepared).Recall; len(w.Unproven) == 0 || w.Failed != "" || rc.Awaiting == "" || len(rc.Attempts) != 1 {
			t.Errorf("after the dry run %+v the version is %+v and the check %+v (the campaign ended with %v), want the version still waiting and failed by none", waits, w, rc, err)
		}
		if posted := cmp.Or(waits.SetupStop, waits.InputFault); !testInputTaken(err) || !strings.Contains(tc.out.String(), posted) {
			t.Errorf("the dry run %+v ended the campaign with %v, want it taken and %q posted; it printed:\n%s", waits, err, posted, &tc.out)
		}
	}
	proof := filepath.Join(t.TempDir(), campaignDryRunCheckFile)
	b, _ = json.Marshal(campaignCheckProof{Version: v.Files, Inputs: recallVersionInputs(false, v), RecallTime: v.Time, RecallOnly: true})
	if err := os.WriteFile(proof, b, 0o644); err != nil {
		t.Fatal(err)
	}
	err = tc.run("-state", tc.state, "-resume", "-recall-version-dry-run", proof)
	rc = copyOfState(tc.stateNow(), 1, tableCopyPrepared).Recall
	again := rc.Attempts[len(rc.Attempts)-1]
	if len(rc.Attempts) != 2 || again.Fix != ref || again.Host != host || again.Version != v.Hash ||
		!slices.Contains(checkArgs(tc.cluster.jobs[again.Job].args, "--check-arg"), "window_rows=500") || rc.Passed == nil || !*rc.Passed {
		t.Errorf("after the version's dry run the check is %+v, want the fix run once on its host %s at %s given window_rows=500, and passed; the campaign ended with %v and printed:\n%s",
			rc, host, v.Hash, err, &tc.out)
	}
}

func TestCampaignBuildsATestOnlyFixIntoTheRunsServerCommit(t *testing.T) {
	tc := newTestGoTestCampaign(t, map[string][]string{"recall/prepared": {"recall-invalid"}}, testGoTestServer)
	_ = tc.run(tc.start...)
	cp := copyOfState(tc.stateNow(), 1, tableCopyPrepared)
	key := cp.Instance + "@" + stampUTC(testCampaignSnapshot)
	const fixAt, serverCode = "f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1", "5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e"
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
