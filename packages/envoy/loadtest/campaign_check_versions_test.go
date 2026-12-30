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
	t.Parallel()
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
		"-recall-version-input", inputs[0], "-recall-version-input", inputs[1], "-recall-version-input", inputs[2], "-recall-version-commit", commit}
	if err := tc.run(append(slices.Clone(fix), "-recall-version-time", "16h")...); err == nil || !strings.Contains(err.Error(), "does not fit") {
		t.Errorf("a fix version of 16 hours was taken with %v, want it refused as not fitting an instance's life", err)
	}
	if n := len(tc.stateNow().RecallVersions); n != 1 {
		t.Fatalf("the refused version left %d versions", n)
	}
	err := tc.run(append(fix, "-recall-version-time", "1h")...)
	st := tc.stateNow()
	files, ferr := recallFileHashes(command, inputs)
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
	if argAfter(args, "--command-file") != filepath.Join(kept, "meaning-recall-check.sh") || argAfter(args, "--check-commit") != testFullServerCommit ||
		!slices.Equal(checkArgs(args, "--check-input"), []string{filepath.Join(kept, "meaning-recall-check.md"),
			filepath.Join(kept, "api__meaning_recall_check_test.go"), filepath.Join(kept, "meaning_recall_contract_test.go.txt")}) {
		t.Errorf("the fix's check ran %q beside %q at server %q, want the fix's version kept under %s at %s", argAfter(args, "--command-file"),
			checkArgs(args, "--check-input"), argAfter(args, "--check-commit"), kept, testFullServerCommit)
	}
	if argAfter(args, "--deadline") != "5760s" || again.Deadline != campaignDuration(96*time.Minute) {
		t.Errorf("the fix's check is bounded at %s (--deadline %q), want its version's hour, 30 minutes, 60-second stop and 5-minute session bound", time.Duration(again.Deadline), argAfter(args, "--deadline"))
	}
	rec := testRecallRecord(t, rc.File)
	var binary string
	_ = json.Unmarshal(rec["binary_sha256"], &binary)
	if string(rec["check_version"]) != `"`+hash+`"` || string(rec["fix"]) != `"`+ref+`"` || string(rec["check_commit"]) != `"`+commit+`"` || binary == "" {
		t.Errorf("the fix's check record names check_version %s, fix %s, check_commit %s and binary %q, want %s, %s, %s and the hash of what ran",
			rec["check_version"], rec["fix"], rec["check_commit"], binary, hash, ref, commit)
	}
	if rc.Passed == nil || !*rc.Passed {
		t.Errorf("the prepared copy's check after the fix is %+v, want it passed", rc)
	}
}

func TestCampaignSendsAFailedRecallPartDryRunToTheChecksOwnerAsInvalid(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, map[string][]string{"recall/prepared": {"recall-invalid"}})
	_ = tc.run(tc.start...)
	cp := copyOfState(tc.stateNow(), 1, tableCopyPrepared)
	command, inputs := testRecallVersion(t, "v4")
	_ = tc.run("-state", tc.state, "-resume", "-recall-fix", cp.Instance+"@"+stampUTC(testCampaignSnapshot)+"=dispatch://example/comment/fix-v4",
		"-recall-version-command", command, "-recall-version-input", inputs[0], "-recall-version-input", inputs[1], "-recall-version-input", inputs[2],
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
