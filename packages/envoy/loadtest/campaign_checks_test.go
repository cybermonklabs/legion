package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// A Job that ends after its measured step and before its copy's recall check ends keeps its
// verdict, taken once the check ended, and counts toward no stop.
func TestCampaignTakesTheVerdictOfARunEndedBeforeTheCheckOnceTheCheckEnds(t *testing.T) {
	tc := newTestCampaign(t, map[string][]string{"recall/prepared": {"slow"}, "large-48/first": {"ends-after-measured"}})
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	j := jobOfState(st, "large-48", shapeKindFirst)
	a := st.Dumps[0].Copies[0].Recall.Attempts[0]
	recall := tc.cluster.jobs[a.Job]
	switch {
	case a.Host == j.Name:
		t.Fatalf("large-48's first run hosted the prepared copy's check; the test wants another host")
	case j.State != jobFailed || !tc.cluster.jobs[j.Name].endedAt.Before(recall.endedAt):
		t.Errorf("large-48's first run is %s, its Job ended at %s, want failed before the check ended at %s", j.State, tc.cluster.jobs[j.Name].endedAt, recall.endedAt)
	case !j.Judged || tc.tools.judged[j.Name].Before(recall.endedAt):
		t.Errorf("large-48's first run was judged (%t) at %s, want once the check ended at %s", j.Judged, tc.tools.judged[j.Name], recall.endedAt)
	case st.FailureStops["large-48"] != "" || jobOfState(st, "large-48", shapeKindRerun) != nil:
		t.Errorf("large-48's Job, ended after its measured step, counted for nothing: stops %v, runs %v", st.FailureStops, shapeJobs(st, 0))
	}
}

// A recall check that ends control_never_falls or invalid holds the copy's runs for the architect:
// it runs once, with no rerun, and no shape the copy serves runs again. An invalid check's output goes
// to the check's owner; no proof goes to the architect alone.
func TestCampaignHoldsACopysRunsWhoseCheckHoldsThem(t *testing.T) {
	for _, outcome := range []string{shapeRecallControlNeverFalls, shapeRecallInvalid} {
		t.Run(outcome, func(t *testing.T) {
			tc := newTestCampaign(t, map[string][]string{"recall/prepared": {"recall-" + outcome}})
			err := tc.run(tc.start...)
			st := tc.stateNow()
			prepared := st.Dumps[0].Copies[slices.IndexFunc(st.Dumps[0].Copies, func(cp *campaignCopy) bool { return cp.Key == tableCopyPrepared })]
			if rc := prepared.Recall; rc == nil || len(rc.Attempts) != 1 || rc.Held != outcome || rc.Passed != nil || rc.File == "" {
				t.Fatalf("the prepared copy's check is %+v, want one attempt held on %s; the campaign ended with %v and printed:\n%s", rc, outcome, err, &tc.out)
			}
			if !slices.ContainsFunc(st.Stops, func(s campaignStop) bool {
				return s.Copy == prepared.Instance && strings.Contains(s.Reason, "holds its runs for the architect")
			}) {
				t.Errorf("the stops are %+v, want the prepared copy held for the architect; it printed:\n%s", st.Stops, &tc.out)
			}
			if posted := strings.Contains(tc.out.String(), "post its output (post in "+prepared.Recall.File+") for the check's owner"); posted != (outcome == shapeRecallInvalid) {
				t.Errorf("the %s check's output was posted for the check's owner %t, want %t; it printed:\n%s", outcome, posted, outcome == shapeRecallInvalid, &tc.out)
			}
			checked := tc.cluster.jobs[prepared.Recall.Attempts[0].Job].endedAt
			for _, j := range st.Jobs {
				if serving, _ := (&campaign{st: st, table: tc.table()}).copyOf(st.Dumps[j.Dump-1], j.Shape); j.Role == campaignRoleShape && serving != nil &&
					serving.Key == tableCopyPrepared && tc.cluster.jobs[j.Name].createdAt.After(checked) {
					t.Errorf("the run %s of a shape the held copy serves was made at %s, after its check ended at %s", j.Name, tc.cluster.jobs[j.Name].createdAt, checked)
				}
			}
		})
	}
}

// The check's Go test is built from a git worktree of the server commit given, not from the
// repository's working tree, with the test's own files taken from the commit they came from, and
// runs; test files that do not build against the server commit fail the build. The test's own files
// are read at their commit, each under a directory named.
func TestCampaignBuildsTheRecallTestAtItsCommit(t *testing.T) {
	t.Setenv("GOWORK", "off")
	t.Setenv("GOFLAGS", "")
	repo := t.TempDir()
	git := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-c", "user.email=campaign@example.invalid", "-c", "user.name=campaign"}, args...)...)
		cmd.Dir = repo
		b, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, b)
		}
		return strings.TrimSpace(string(b))
	}
	write := func(name, text string) {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(repo, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repo, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	commit := func(message string) string {
		git("add", ".")
		git("commit", "-q", "-m", message)
		return git("rev-parse", "HEAD")
	}
	test := func(say string) string {
		return "package recall\n\nimport (\n\t\"fmt\"\n\t\"testing\"\n)\n\nfunc TestDepth(t *testing.T) { fmt.Println(\"" + say + "\", " + say[strings.LastIndex(say, " ")+1:] + ") }\n"
	}
	git("init", "-q")
	write("go.mod", "module example.invalid/recall\n\ngo 1.22\n")
	write("depth.go", "package recall\n\nconst depth = 1\n")
	write("depth_test.go", test("depth"))
	write("testdata/check/queries.txt", "q1\n")
	server := commit("depth 1")
	write("depth.go", "package recall\n\nconst depth = 2\n")
	write("depth_test.go", test("fixed depth"))
	write("testdata/check/more.txt", "q2\n")
	fixed := commit("the test fixed, the server's depth 2")
	write("depth.go", "package recall\n\nconst depth, depthTwo = 2, 2\n")
	write("depth_test.go", test("fixed depthTwo"))
	serverCode := commit("a test that needs the server's depthTwo")
	write("depth.go", "package recall\n\nconst depth = 3\n")
	files := []string{"depth_test.go", "testdata/check/"}
	run := func(from string) (string, error) {
		out := filepath.Join(t.TempDir(), "recall.test")
		if err := (podCampaignTools{}).BuildRecallTest(context.Background(), repo, server, from, files, "example.invalid/recall", runtime.GOARCH, filepath.Join(t.TempDir(), "build.lock"), out); err != nil {
			return "", err
		}
		b, err := exec.Command(out, "-test.run", "^TestDepth$", "-test.v").CombinedOutput()
		return string(b), err
	}
	if out, err := run(server); err != nil || !strings.Contains(out, "depth 1\n") {
		t.Errorf("the test built at %s printed %q (%v), want the commit's depth 1", server, out, err)
	}
	if out, err := run(fixed); err != nil || !strings.Contains(out, "fixed depth 1\n") {
		t.Errorf("the test from %s built at %s printed %q (%v), want the fixed test at the server commit's depth 1", fixed, server, out, err)
	}
	if _, err := run(serverCode); err == nil || !strings.Contains(err.Error(), "depthTwo") {
		t.Errorf("the test from %s, which needs the server's depthTwo, built at %s with %v, want it refused", serverCode, server, err)
	}
	if trees := git("worktree", "list"); strings.Count(trees, "\n") != 0 {
		t.Errorf("the builds left the worktrees %q", trees)
	}
	got, err := (podCampaignTools{}).RecallTestFiles(context.Background(), repo, fixed, files)
	want := map[string]string{}
	for name, text := range map[string]string{"depth_test.go": test("fixed depth"), "testdata/check/queries.txt": "q1\n", "testdata/check/more.txt": "q2\n"} {
		sum := sha256.Sum256([]byte(text))
		want[name] = hex.EncodeToString(sum[:])
	}
	if err != nil || !maps.Equal(got, want) {
		t.Errorf("the test's files at %s are %v (%v), want %v", fixed, got, err, want)
	}
	if _, err := (podCampaignTools{}).RecallTestFiles(context.Background(), repo, server, []string{"testdata/none/"}); err == nil || !strings.Contains(err.Error(), "testdata/none/") {
		t.Errorf("the test's files under a directory the commit holds none of were read with %v, want it refused naming it", err)
	}
}

// A check that exits 3 with a REFUSED|input| line naming an input the campaign passed, as the check
// names it (the command's -v name, or the Go test's CB_RECALL_ name in capitals), wherever the line
// is, is the campaign's fault: its record says so, the copy waits, posted for the architect, not the
// check's owner, and nothing reruns it until -resume brings the corrected input with a fix, which
// runs on the host's kept instance.
func TestCampaignHoldsACheckThatExitsNamingAnInputUntilTheInputIsCorrected(t *testing.T) {
	for _, c := range []struct {
		name, outcome string
		goTest        bool
	}{
		{"the command's refusal before any read", "recall-input-fault", false},
		{"the command's refusal after its M line", "recall-refused-after-m", false},
		{"the Go test's refusal in capitals", "recall-input-fault", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			outcomes := map[string][]string{"recall/prepared": {c.outcome}}
			tc := newTestCampaign(t, outcomes)
			if c.goTest {
				tc = newTestGoTestCampaign(t, outcomes, testGoTestServer)
			}
			_ = tc.run(tc.start...)
			cp := copyOfState(tc.stateNow(), 1, tableCopyPrepared)
			b, _ := os.ReadFile(cp.Recall.File)
			if rc := cp.Recall; len(rc.Attempts) != 1 || rc.Held != campaignRecallInputFault || !strings.Contains(string(b), `"fault": "campaign_input"`) ||
				!strings.Contains(tc.out.String(), "post it for the architect, not the check's owner") {
				t.Fatalf("the check that exited 3 refusing the documents' cap it was passed is %+v with the record %s, want it held once as the campaign's inputs' fault for the architect; it printed:\n%s", rc, b, &tc.out)
			}
			_ = tc.run("-state", tc.state, "-resume", "-depth-constant", "document_cap=api.document_cap", "-recall-fix", cp.Instance+"@"+stampUTC(testCampaignSnapshot)+"=dispatch://example/comment/cap-corrected")
			if rc := copyOfState(tc.stateNow(), 1, tableCopyPrepared).Recall; len(rc.Attempts) != 2 || rc.Attempts[1].Fix == "" || rc.Passed == nil || !*rc.Passed {
				t.Errorf("after the corrected input the check is %+v, want it run once more by the fix route and passed; it printed:\n%s", rc, &tc.out)
			}
		})
	}
}

// A verdict word other than pass, miss, no_proof and invalid is no result, and so is a check whose
// one verdict line reads pass where cluster.sh judged its record no result (its M line names another
// head): the campaign takes recall.json's outcome, never its verdict, and reruns the check on its host.
func TestCampaignTakesACheckByItsOutcomeNeverItsVerdictWord(t *testing.T) {
	for _, outcome := range []string{"recall-unknown-verdict", "recall-other-head"} {
		t.Run(outcome, func(t *testing.T) {
			tc := newTestCampaign(t, map[string][]string{"recall/prepared": {outcome}})
			if err := tc.run(tc.start...); err != nil {
				t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
			}
			rc := copyOfState(tc.stateNow(), 1, tableCopyPrepared).Recall
			if len(rc.Attempts) != 2 || rc.Attempts[1].Host != rc.Attempts[0].Host || !strings.Contains(rc.Attempts[0].Failure, "no result") ||
				rc.Passed == nil || !*rc.Passed {
				t.Errorf("the check is %+v, want its first end no result and one rerun on its host that passed; it printed:\n%s", rc, &tc.out)
			}
		})
	}
}

// A fix that is a later version of the check runs that version: its own files, kept under the
// version's hash and delivered as the first were, from its own commit, bounded at its own posted time
// and 30 minutes, which must fit an attempt and its rerun in an instance's life; each attempt's record
// names the version it ran, beside the hash of what ran, and the fix. A version that takes the same
// inputs runs with no dry run of its own.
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

// The Go test's version is the hash of its own files at its commit, never the server commit: a
// campaign at another server commit whose test files are the dry run's starts, and one whose test
// files differ from them is refused.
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

// A recall part's dry run that refused an input the campaign passed is the campaign's fault, for the
// architect: the copy's record stays awaiting_dry_run and the version waits for a corrected dry run.
// One that did not pass otherwise goes to the check's owner as an invalid check does: the fix's
// version never runs, and the copy's record is invalid again, with no awaiting_dry_run fault, so it
// holds the copy and its dump counts toward the two-dumps stop.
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

// A Go test campaign whose -recall-time is not its dry run's starts, its time held to the fit rule
// alone: a time that fits bounds its attempts, and one that does not is refused.
func TestCampaignTakesAGoTestTimeOtherThanItsDryRunsByTheFitRule(t *testing.T) {
	tc := newTestGoTestCampaign(t, nil, testGoTestServer)
	tc.start[slices.Index(tc.start, "-recall-time")+1] = "30m"
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the Go test campaign of 30 minutes, its dry run's 20, ended with %v; it printed:\n%s", err, &tc.out)
	}
	if a := tc.stateNow().Dumps[0].Copies[0].Recall.Attempts[0]; argAfter(tc.cluster.jobs[a.Job].args, "--deadline") != "3600s" {
		t.Errorf("the check is bounded at %q, want its 30 minutes and 30 more", argAfter(tc.cluster.jobs[a.Job].args, "--deadline"))
	}
	unfit := newTestGoTestCampaign(t, nil, testGoTestServer)
	unfit.start[slices.Index(unfit.start, "-recall-time")+1] = "16h"
	if err := unfit.run(unfit.start...); err == nil || !strings.Contains(err.Error(), "does not fit") {
		t.Errorf("the Go test campaign of 16 hours ended with %v, want it refused by the fit rule", err)
	}
}
