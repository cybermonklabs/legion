package main

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestCampaignRunsAFixThatIsALaterVersionOfTheCheck(t *testing.T) {
	tc := newTestCampaign(t, map[string][]string{"recall/prepared": {"recall-invalid"}})
	_ = tc.run(tc.start...)
	cp := copyOfState(tc.stateNow(), 1, tableCopyPrepared)
	if cp.Recall.Held != shapeRecallInvalid {
		t.Fatalf("the prepared copy's check is %+v, want it invalid; it printed:\n%s", cp.Recall, &tc.out)
	}
	command, inputs := testRecallVersion(t, "v2")
	const ref = "dispatch://example/comment/fix-v2"
	const commit = "7302730273027302730273027302730273027303"
	key := cp.Instance + "@" + stampUTC(testCampaignSnapshot)
	fix := []string{"-state", tc.state, "-resume", "-recall-fix", key + "=" + ref, "-recall-version-command", command,
		"-recall-version-input", inputs[0], "-recall-version-input", inputs[1], "-recall-version-commit", commit}
	if err := tc.run(append(slices.Clone(fix), "-recall-version-time", "16h")...); err == nil || !strings.Contains(err.Error(), "does not fit") {
		t.Errorf("a fix version of 16 hours was taken with %v, want it refused as not fitting an instance's life", err)
	}
	if n := len(tc.stateNow().RecallVersions); n != 1 {
		t.Fatalf("the refused version left %d versions", n)
	}
	err := tc.run(append(fix, "-recall-version-time", "1h")...)
	st := tc.stateNow()
	files, ferr := psqlRecallFiles(command, inputs)
	if ferr != nil {
		t.Fatal(ferr)
	}
	hash := recallVersionHash(files)
	if n := len(st.RecallVersions); n != 2 || st.RecallVersions[1].Hash != hash || st.RecallVersions[1].Fix != key+"="+ref || len(st.RecallVersions[1].Unproven) != 0 {
		t.Fatalf("the campaign keeps the versions %+v, want the fix's %s after the first; it ended with %v and printed:\n%s", st.RecallVersions, hash, err, &tc.out)
	}
	rc := copyOfState(st, 1, tableCopyPrepared).Recall
	first, again := rc.Attempts[0], rc.Attempts[len(rc.Attempts)-1]
	if len(rc.Attempts) != 2 || again.Fix != ref || again.Version != hash || first.Version != st.RecallVersions[0].Hash {
		t.Fatalf("the prepared copy's check is %+v, want its invalid attempt at the first version, then one for the fix at %s", rc, hash)
	}
	args := tc.cluster.jobs[again.Job].args
	kept := filepath.Join(tc.state, "inputs", "recall", hash)
	if argAfter(args, "--command-file") != filepath.Join(kept, "meaning-recall-check.sh") || argAfter(args, "--check-commit") != commit ||
		!slices.Equal(checkArgs(args, "--check-input"), []string{filepath.Join(kept, "meaning-recall-check.sql"), filepath.Join(kept, "meaning-recall-worker.sql")}) {
		t.Errorf("the fix's check ran %q beside %q from %q, want the fix's version kept under %s, from %s", argAfter(args, "--command-file"),
			checkArgs(args, "--check-input"), argAfter(args, "--check-commit"), kept, commit)
	}
	if argAfter(args, "--deadline") != "5400s" || again.Deadline != campaignDuration(90*time.Minute) {
		t.Errorf("the fix's check is bounded at %s (--deadline %q), want its version's hour and 30 minutes", time.Duration(again.Deadline), argAfter(args, "--deadline"))
	}
	rec := testRecallRecord(t, rc.File)
	var ran struct {
		SHA256 string `json:"sha256"`
	}
	_ = json.Unmarshal(rec["check"], &ran)
	if string(rec["check_version"]) != `"`+hash+`"` || string(rec["fix"]) != `"`+ref+`"` || string(rec["check_commit"]) != `"`+commit+`"` || ran.SHA256 == "" {
		t.Errorf("the fix's check record names check_version %s, fix %s, check_commit %s and ran %q, want %s, %s, %s and the hash of what ran",
			rec["check_version"], rec["fix"], rec["check_commit"], ran.SHA256, hash, ref, commit)
	}
	if rc.Passed == nil || !*rc.Passed {
		t.Errorf("the prepared copy's check after the fix is %+v, want it passed", rc)
	}
}

func TestCampaignVersionsTheGoTestByItsOwnFilesNotTheServerCommit(t *testing.T) {
	const dryRunAt = "dddddddddddddddddddddddddddddddddddddddd"
	tc := newTestGoTestCampaign(t, nil, dryRunAt)
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign at %s with the test files the dry run at %s ran ended with %v; it printed:\n%s", testGoTestServer, dryRunAt, err, &tc.out)
	}
	if v := tc.stateNow().RecallVersions[0]; v.Commit != testGoTestServer || len(v.Files) != len(testRecallTestFiles) {
		t.Errorf("the campaign's check version is %+v, want the test's files at %s", v, testGoTestServer)
	}
	changed := newTestGoTestCampaign(t, nil, dryRunAt)
	changed.tools.testFiles[testGoTestServer] = map[string]string{campaignRecallTestFiles[0]: "func TestMeaningRecallCheck(t *testing.T) { t.Log(\"v2\") }\n",
		campaignRecallTestFiles[1] + "queries.json": "[]\n"}
	if err := changed.run(changed.start...); err == nil || !strings.Contains(err.Error(), "no dry run ran this check version") {
		t.Errorf("the campaign whose test files differ from the dry run's ended with %v, want it refused", err)
	}
	if len(changed.cluster.creates) != 0 {
		t.Errorf("the refused campaign made %v", changed.cluster.creates)
	}
}

func TestCampaignSendsAFailedRecallPartDryRunToTheChecksOwnerAsInvalid(t *testing.T) {
	tc := newTestCampaign(t, map[string][]string{"recall/prepared": {"recall-invalid"}})
	_ = tc.run(tc.start...)
	cp := copyOfState(tc.stateNow(), 1, tableCopyPrepared)
	command, inputs := testRecallVersion(t, "v4")
	_ = tc.run("-state", tc.state, "-resume", "-recall-fix", cp.Instance+"@"+stampUTC(testCampaignSnapshot)+"=dispatch://example/comment/fix-v4",
		"-recall-version-command", command, "-recall-version-input", inputs[0], "-recall-version-input", inputs[1],
		"-recall-version-commit", "7302730273027302730273027302730273027305", "-recall-value", "window_rows=500")
	v := tc.stateNow().RecallVersions[1]
	_ = tc.run("-state", tc.state, "-resume", "-recall-version-dry-run", testRecallOnlyProof(t, v, "has no result: the check exited 3", "it refused the input window_rows"))
	st := tc.stateNow()
	rc := copyOfState(st, 1, tableCopyPrepared).Recall
	if rec := testRecallRecord(t, rc.File); rc.Awaiting == "" || string(rec["fault"]) != `"awaiting_dry_run"` || st.RecallVersions[1].Failed != "" ||
		len(st.RecallVersions[1].Unproven) == 0 || !strings.Contains(tc.out.String(), "post it for the architect, not the check's owner") {
		t.Errorf("after the recall part's dry run refused an input the check is %+v with the fault %s and the version %+v, want it still awaiting its dry run, for the architect; it printed:\n%s",
			rc, rec["fault"], st.RecallVersions[1], &tc.out)
	}
	_ = tc.run("-state", tc.state, "-resume", "-recall-version-dry-run", testRecallOnlyProof(t, v, "has no result: the check exited 2", ""))
	st = tc.stateNow()
	rc = copyOfState(st, 1, tableCopyPrepared).Recall
	rec := testRecallRecord(t, rc.File)
	switch {
	case len(rc.Attempts) != 1 || rc.Held != shapeRecallInvalid || rc.Awaiting != "" || st.RecallVersions[1].Failed == "":
		t.Errorf("the check after its fix's failed dry run is %+v and the version %+v, want it held invalid, the version failed, and nothing run", rc, st.RecallVersions[1])
	case string(rec["outcome"]) != `"invalid"` || rec["fault"] != nil:
		t.Errorf("the copy's record after the failed dry run has outcome %s and fault %s, want invalid and none", rec["outcome"], rec["fault"])
	case !strings.Contains(tc.out.String(), "post it for the check's owner"):
		t.Errorf("the failed dry run was not posted for the check's owner; it printed:\n%s", &tc.out)
	}
}

func TestCampaignTakesAGoTestTimeOtherThanItsDryRunsByTheFitRule(t *testing.T) {
	tc := newTestGoTestCampaign(t, nil, testGoTestServer)
	tc.start[slices.Index(tc.start, "-recall-time")+1] = "30m"
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the Go test campaign of 30 minutes, its dry run's 20, ended with %v; it printed:\n%s", err, &tc.out)
	}
	if a := tc.stateNow().Dumps[0].Copies[0].Recall.Attempts[0]; argAfter(tc.cluster.jobs[a.Job].args, "--deadline") != "3600s" {
		t.Errorf("the check is bounded at %q, want its 30 minutes and 30 more", argAfter(tc.cluster.jobs[a.Job].args, "--deadline"))
	}
	if a := tc.stateNow().Dumps[0].Copies[0].Recall.Attempts[0]; !slices.Contains(checkArgs(tc.cluster.jobs[a.Job].args, "--check-arg"), "-test.timeout=1800s") {
		t.Errorf("the check took %q, want its given 30-minute test timeout, not the dry run's 20 minutes", checkArgs(tc.cluster.jobs[a.Job].args, "--check-arg"))
	}
	unfit := newTestGoTestCampaign(t, nil, testGoTestServer)
	unfit.start[slices.Index(unfit.start, "-recall-time")+1] = "16h"
	if err := unfit.run(unfit.start...); err == nil || !strings.Contains(err.Error(), "does not fit") {
		t.Errorf("the Go test campaign of 16 hours ended with %v, want it refused by the fit rule", err)
	}
}
