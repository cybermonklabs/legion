package main

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func testStoppedOnTwoDumps(err error, st *campaignState) bool {
	var exit exitStatusError
	return errors.As(err, &exit) && exit.status == campaignExitStopped && st.Outcome != nil &&
		slices.ContainsFunc(st.Stops, func(s campaignStop) bool {
			return s.Copy != "" && strings.Contains(s.Reason, "passed on neither of two dumps")
		})
}

func TestCampaignStopsStoredRunsAfterTheSameHeldRecallEndOnTwoDumps(t *testing.T) {
	t.Parallel()
	for _, outcome := range []string{shapeRecallInvalid, shapeRecallControlNeverFalls} {
		t.Run(outcome, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			record := func(name, instance string) string {
				t.Helper()
				path := filepath.Join(root, name)
				if err := writeIndentedJSON(path, map[string]any{"instance": instance, "server_commit": testCommit,
					"exit_status": 0, "outcome": outcome}); err != nil {
					t.Fatal(err)
				}
				return path
			}
			first := withRecall(on(shared("a", 3000, passingLines()), testDump1, "copy-a-1", "first", 1), recallNone)
			second := withRecall(on(shared("a", 3000, passingLines()), testDump2, "copy-a-2", "first", 1), recallNone)
			sum, _ := runShapesReportIn(t, root, []string{"-recall", "copy-a-1=" + record("first.json", "scratch-a-0"),
				"-recall", "copy-a-2=" + record("second.json", "scratch-a-1")}, first, second)
			if len(sum.CopiesStopped) != 1 || sum.CopiesStopped[0].Copy != "copy-a-2" ||
				!slices.Equal(sum.CopiesStopped[0].Shapes, []string{"a"}) || len(sum.NextDump) != 0 ||
				slices.Contains(sum.Rerun, "a") || len(sum.CopiesHeldCheck) != 2 {
				t.Errorf("two dumps ending %s stopped %+v, held %+v, owed %+v and rerun %v, want copy-a-2 stopped and no third-dump work",
					outcome, sum.CopiesStopped, sum.CopiesHeldCheck, sum.NextDump, sum.Rerun)
			}
			for _, recall := range sum.Recalls {
				if recall.Outcome != outcome || recall.DecidedBy != "" {
					t.Errorf("the stored recall is %+v, want its unchanged, unruled %s outcome", recall, outcome)
				}
			}
		})
	}
}

// A check that had no proof and that its architect decides a miss is a miss: its record says so with
// the decision's reference, the copy's runs are void, the campaign stops as on a missed check, and
// the dump counts toward the two-dumps stop, so a miss on the next dump stops the campaign on the
// prepared copy.
func TestCampaignCountsANoProofCheckDecidedAMissAsAMiss(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, map[string][]string{"recall/prepared": {"recall-no_proof", "recall-miss"}})
	_ = tc.run(tc.start...)
	cp := copyOfState(tc.stateNow(), 1, tableCopyPrepared)
	const ref = "dispatch://example/comment/no-proof-ruled-a-miss"
	err := tc.run("-state", tc.state, "-resume", "-recall-decision", cp.Instance+"@"+stampUTC(testCampaignSnapshot)+"=miss:"+ref)
	st := tc.stateNow()
	rc := copyOfState(st, 1, tableCopyPrepared).Recall
	rec := testRecallRecord(t, rc.File)
	switch {
	case rc.Passed == nil || *rc.Passed || rc.Held != "" || string(rec["outcome"]) != `"miss"` || string(rec["decided_by"]) != `"`+ref+`"`:
		t.Fatalf("after the miss decision the check is %+v with outcome %s decided by %s, want a miss recorded with the decision's reference", rc, rec["outcome"], rec["decided_by"])
	case !testStoppedOnAMiss(err, st) || !strings.Contains(st.Outcome.Stopped, ref):
		t.Fatalf("the campaign after the miss decision ended with %v and the outcome %+v, want it stopped on the miss decided; it printed:\n%s", err, st.Outcome, &tc.out)
	}
	if last := tc.tools.reports[len(tc.tools.reports)-1]; !slices.Contains(last, cp.Instance+"="+rc.File) {
		t.Errorf("the last shapes-report took %v, want the decided record %s as the copy's -recall", last, rc.File)
	}
	const head = "fedcba9876543210fedcba9876543210fedcba98"
	tc.tools.depths[head] = 4000
	err = tc.run(testNextDump(tc, head)...)
	if st := tc.stateNow(); !testStoppedOnTwoDumps(err, st) {
		t.Errorf("dump 2's miss after dump 1's no proof decided a miss ended with %v and the stops %+v, want the campaign stopped on the prepared copy; it printed:\n%s", err, st.Stops, &tc.out)
	}
}

func testResultLines(t *testing.T, tc *testCampaign, name string) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(tc.state, name))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(b), "\n")
	if len(lines) < 3 || !strings.HasPrefix(lines[0], "# ") {
		t.Fatalf("%s opens with no title and first line:\n%s", name, b)
	}
	return lines
}

func TestCampaignNamesAShapeProvisionallyOnACheckStoppedAtItsLimit(t *testing.T) {
	t.Parallel()
	const notShown = "the recall at ten times is not shown"
	tc := newTestCampaign(t, map[string][]string{"recall/prepared": {"recall-limit"}})
	err := tc.run(tc.start...)
	st := tc.stateNow()
	cp := copyOfState(st, 1, tableCopyPrepared)
	rc := cp.Recall
	if err != nil || len(st.Dumps) != 1 || st.Outcome == nil || st.Outcome.Named != "prod-32" {
		t.Fatalf("the campaign whose prepared copy's check stopped at its limit ended with %v, %d dumps and the outcome %+v, want prod-32 named on its one dump; it printed:\n%s", err, len(st.Dumps), st.Outcome, &tc.out)
	}
	if len(rc.Attempts) != 1 || rc.Passed != nil || rc.Held != "" || rc.HostLost != "" || string(testRecallRecord(t, rc.File)["outcome"]) != `"incomplete_at_limit"` {
		t.Errorf("the check stopped at its limit is %+v (passed %v), want one attempt, its own outcome recorded and no pass", rc, rc.Passed)
	}
	if args := tc.cluster.jobs[rc.Attempts[0].Job].args; argAfter(args, "--check-limit") != "1200s" || argAfter(args, "--check-stop") != "60s" {
		t.Errorf("the counted check took --check-limit %q and --check-stop %q, want its 20 minutes and 60 s", argAfter(args, "--check-limit"), argAfter(args, "--check-stop"))
	}
	for _, name := range []string{campaignResultFile, campaignPostDatabase, campaignPostStorage} {
		if first := testResultLines(t, tc, name)[2]; !strings.Contains(first, "prod-32") || !strings.Contains(first, "provisional") || !strings.Contains(first, notShown) {
			t.Errorf("%s's first line is %q, want prod-32 named provisional: %s", name, first, notShown)
		}
	}
	row := func(cp *campaignCopy) string {
		t.Helper()
		lines := testResultLines(t, tc, campaignResultFile)
		i := slices.IndexFunc(lines, func(l string) bool {
			return strings.HasPrefix(l, "| 1 | "+stampUTC(testCampaignSnapshot)+" | "+cp.Key+" | "+cp.Instance+" |")
		})
		if i < 0 {
			t.Fatalf("%s has no row of the copy %s", campaignResultFile, cp.Key)
		}
		return lines[i]
	}
	if r := row(cp); !strings.Contains(r, "provisional") || !strings.Contains(r, notShown) || strings.Contains(r, "passed on server") || strings.Contains(r, "no result") {
		t.Errorf("the copy's row is %q, want its check provisional at its limit, called neither a pass nor no result", r)
	}
	if r := row(copyOfState(st, 1, tableCopyAPrime)); !strings.Contains(r, "passed on server") || strings.Contains(r, "provisional") {
		t.Errorf("the A' copy's row is %q, want its passed check unchanged", r)
	}
	if strings.Contains(tc.out.String(), "the copy "+cp.Key+"'s recall check on "+rc.Attempts[0].Instance+" passed") {
		t.Errorf("the campaign printed the check stopped at its limit as a pass:\n%s", &tc.out)
	}
}

func TestCampaignNamesNoShapeWhereOneCopysCheckMissesAndAnothersPasses(t *testing.T) {
	t.Parallel()
	for _, outcome := range []string{"recall-miss", "recall-limit-below"} {
		t.Run(outcome, func(t *testing.T) {
			tc := newTestCampaign(t, map[string][]string{"recall/" + tableCopyAPrime: {outcome}})
			err := tc.run(tc.start...)
			st := tc.stateNow()
			if !testStoppedOnAMiss(err, st) || len(st.Dumps) != 1 || st.Config.ServerCommit != testFullServerCommit {
				t.Fatalf("the campaign ended with %v, the outcome %+v and %d dumps at %s, want it stopped on the A' copy's miss; it printed:\n%s", err, st.Outcome, len(st.Dumps), st.Config.ServerCommit, &tc.out)
			}
			passed, missed := copyOfState(st, 1, tableCopyPrepared), copyOfState(st, 1, tableCopyAPrime)
			keyOf := func(cp *campaignCopy) string { return cp.Instance + "@" + stampUTC(testCampaignSnapshot) }
			for _, part := range []string{keyOf(passed), keyOf(missed), "by hand", "-recall-decision " + keyOf(missed) + "=pass:REFERENCE"} {
				if !strings.Contains(st.Outcome.Stopped, part) {
					t.Errorf("the campaign stopped with %q, which does not say %q", st.Outcome.Stopped, part)
				}
			}
			if strings.Contains(st.Outcome.Stopped, "-server-commit") {
				t.Errorf("the campaign asks for a new server commit by itself: %q", st.Outcome.Stopped)
			}
			if first := testResultLines(t, tc, campaignResultFile)[2]; !strings.Contains(first, "No shape is named") || !strings.Contains(first, keyOf(missed)) {
				t.Errorf("%s's first line is %q, want it to name no shape for the miss", campaignResultFile, first)
			}
			counts := func(cp *campaignCopy, want bool) {
				t.Helper()
				st := tc.stateNow()
				runs := 0
				for _, s := range readShapesSummary(t, st.Reports[len(st.Reports)-1]).Shapes {
					for _, r := range s.Runs {
						if r.Record.Copy != cp.Instance {
							continue
						}
						if runs++; r.Counted != want || r.Void == want {
							t.Errorf("%s's run %s on the copy %s is counted %t, void %t (%q), want it counted %t", s.Name, r.Dir, cp.Key, r.Counted, r.Void, r.VoidReasons, want)
						}
					}
				}
				if runs == 0 {
					t.Errorf("the last report holds no run of the copy %s", cp.Key)
				}
			}
			counts(passed, true)
			counts(missed, false)
			if sum := readShapesSummary(t, st.Reports[len(st.Reports)-1]); sum.Named != nil {
				t.Errorf("shapes-report names %s beside the miss, want none", *sum.Named)
			}

			const stands, overruled = "dispatch://example/comment/the-miss-stands", "dispatch://example/comment/the-pass-stands"
			decide := func(cp *campaignCopy, ruling string) error {
				return tc.run("-state", tc.state, "-resume", "-recall-decision", keyOf(cp)+"="+ruling)
			}
			var exit exitStatusError
			if err := decide(passed, "miss:"+stands); err == nil || errors.As(err, &exit) {
				t.Errorf("a decision on the check that passed ended with %v, want it refused: only a check with no proof or a standing miss is decided", err)
			}
			made := len(tc.cluster.creates)
			err = decide(missed, "miss:"+stands)
			if st := tc.stateNow(); !testStoppedOnAMiss(err, st) || !strings.Contains(st.Outcome.Stopped, stands) || strings.Contains(st.Outcome.Stopped, "by hand") || len(tc.cluster.creates) != made {
				t.Fatalf("after the decision that the miss stands the campaign ended with %v, the outcome %+v and %d Jobs made, want it stopped on that decision and none made", err, st.Outcome, len(tc.cluster.creates)-made)
			}
			err = decide(missed, "pass:"+overruled)
			st = tc.stateNow()
			if err != nil || st.Outcome == nil || st.Outcome.Named != "prod-32" || len(st.Dumps) != 1 {
				t.Fatalf("after the decision that the pass stands the campaign ended with %v, the outcome %+v and %d dumps, want prod-32 named on the same dump; it printed:\n%s", err, st.Outcome, len(st.Dumps), &tc.out)
			}
			counts(passed, true)
			counts(missed, true)
			rc := copyOfState(st, 1, tableCopyAPrime).Recall
			if rec := testRecallRecord(t, rc.File); len(rc.Attempts) != 1 || string(rec["outcome"]) != `"pass"` || string(rec["decided_by"]) != `"`+overruled+`"` {
				t.Errorf("the overruled check is %+v with outcome %s decided by %s, want one attempt, a pass by the decision", rc, rec["outcome"], rec["decided_by"])
			}
		})
	}
}

func TestCampaignVoidsTheRunsOfACheckStoppedAtItsLimitOnAMissAtItsServerCommit(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name     string
		outcomes map[string][]string
		own      bool
	}{
		{"its own form below its floor", map[string][]string{"recall/prepared": {"recall-limit-below"}}, true},
		{"another copy's miss", map[string][]string{"recall/prepared": {"recall-limit"}, "recall/" + tableCopyAPrime: {"recall-miss"}}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			tc := newTestCampaign(t, c.outcomes)
			err := tc.run(tc.start...)
			st := tc.stateNow()
			if !testStoppedOnAMiss(err, st) {
				t.Fatalf("the campaign ended with %v and the outcome %+v, want it stopped on the miss; it printed:\n%s", err, st.Outcome, &tc.out)
			}
			prepared := copyOfState(st, 1, tableCopyPrepared)
			if rc := prepared.Recall; len(rc.Attempts) != 1 || (rc.Passed != nil) != c.own || (rc.Passed != nil && *rc.Passed) {
				t.Errorf("the prepared copy's check is %+v (passed %v), want one attempt, a miss of its own %t and never a pass", rc, rc.Passed, c.own)
			}
			rep, err := (&campaign{st: st}).latestReport()
			if err != nil {
				t.Fatal(err)
			}
			void := 0
			for _, s := range rep.Shapes {
				if !slices.Contains(prepared.Shapes, s.Name) {
					continue
				}
				for _, r := range s.Runs {
					if void++; !r.Void || r.VoidClass != voidRecall {
						t.Errorf("%s's run %s on the prepared copy is void %t (%q), want it void for the miss", s.Name, r.Dir, r.Void, r.VoidClass)
					}
				}
			}
			if void == 0 {
				t.Error("the last report holds no run of the prepared copy")
			}
		})
	}
}

func TestCampaignRunsChecksOnTheControlHostOfADumpWithOnlySecondRuns(t *testing.T) {
	t.Parallel()
	for _, outcome := range []string{"recall-no_proof", "recall-unknown-verdict"} {
		t.Run(outcome, func(t *testing.T) {
			t.Parallel()
			tc := newTestCampaign(t, map[string][]string{"recall/prepared": {"pass", outcome}, "ep-32-cache/second": {"measures-late"}})
			if err := tc.run(tc.start...); err != nil {
				t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
			}
			err := tc.run(append(testNextDump(tc, ""), "-taken", "ep-32-cache")...)
			st := tc.stateNow()
			cp := copyOfState(st, 2, tableCopyPrepared)
			rc := cp.Recall
			if rc == nil || len(rc.Attempts) == 0 {
				t.Fatalf("dump 2 has no recall attempt; it printed:\n%s", &tc.out)
			}
			for _, j := range st.Jobs {
				if j.Dump == 2 && j.Role == campaignRoleShape && j.Kind != shapeKindSecond && !j.Kind.control() {
					t.Fatalf("dump 2 made a %s run, want second runs and their controls only", j.Kind)
				}
			}
			host := jobOfName(st, rc.Attempts[0].Host)
			if host.Kind != shapeKindControlDelay || !tc.cluster.jobs[host.Name].ended {
				t.Fatalf("dump 2's check was hosted by %s's %s run (ended %t), want the head's delay control, its last step ended", host.Shape, host.Kind, tc.cluster.jobs[host.Name].ended)
			}
			if outcome == "recall-unknown-verdict" {
				if err != nil || len(rc.Attempts) != 2 || rc.Attempts[0].Failure == "" || rc.Attempts[1].Host != host.Name ||
					rc.Passed == nil || !*rc.Passed || rc.Held != "" || st.Outcome == nil || st.Outcome.Named == "" {
					t.Errorf("the second-only dump's unknown verdict ended with %v and check %+v, want one rerun on the head delay control and a named shape; it printed:\n%s", err, rc, &tc.out)
				}
				return
			}
			if len(rc.Attempts) != 1 || rc.Held != shapeRecallControlNeverFalls {
				t.Fatalf("dump 2's check is %+v, want it held once on no proof; it printed:\n%s", rc, &tc.out)
			}
			const ref = "dispatch://example/comment/no-proof-fixed-rerun"
			err = tc.run("-state", tc.state, "-resume", "-recall-fix", cp.Instance+"@"+stampUTC(st.Dumps[1].Snapshot)+"="+ref)
			rc = copyOfState(tc.stateNow(), 2, tableCopyPrepared).Recall
			again := rc.Attempts[len(rc.Attempts)-1]
			switch {
			case len(rc.Attempts) != 2 || again.Fix != ref || again.Host != host.Name:
				t.Fatalf("dump 2's check after the decision is %+v, want the fixed rerun on the delay control's kept instance; the campaign ended with %v and printed:\n%s", rc, err, &tc.out)
			case again.Deadline != campaignDuration(56*time.Minute) || tc.cluster.jobs[again.Job].createdAt.Before(tc.cluster.jobs[host.Name].endedAt):
				t.Errorf("the fixed rerun is bounded at %s, made at %s, want a full bound of 56 minutes after its host's end at %s",
					time.Duration(again.Deadline), tc.cluster.jobs[again.Job].createdAt, tc.cluster.jobs[host.Name].endedAt)
			case rc.Passed == nil || !*rc.Passed || err != nil:
				t.Errorf("dump 2's check after the fixed rerun is %+v and the campaign ended with %v, want it passed and the campaign on; it printed:\n%s", rc, err, &tc.out)
			}
		})
	}
}

// A check with no result posts its E and ERROR lines for the check's owner at once, whatever its end:
// a non-zero exit, an M line naming another head, or no V line.
func TestCampaignPostsANoResultChecksLinesForTheChecksOwnerAtOnce(t *testing.T) {
	t.Parallel()
	for _, outcome := range []string{"recall-none", "recall-error-after-readings", "recall-other-head", "recall-no-verdict"} {
		t.Run(outcome, func(t *testing.T) {
			t.Parallel()
			tc := newTestCampaign(t, map[string][]string{"recall/prepared": {outcome}})
			retried := false
			kube := &hookedCampaignCluster{fakeCampaignCluster: tc.cluster, created: func(name string) {
				st := tc.stateNow()
				j := jobOfName(st, name)
				if j.Role != campaignRoleRecall || j.Copy != tableCopyPrepared {
					return
				}
				rc := copyOfState(st, 1, tableCopyPrepared).Recall
				if len(rc.Attempts) != 2 {
					return
				}
				retried = true
				first := rc.Attempts[0]
				if first.Record == "" || first.Failure == "" {
					t.Fatalf("the retry %s was created without its first attempt's failure record: %+v", name, first)
				}
				type failureRecord struct {
					Outcome string   `json:"outcome"`
					Post    []string `json:"post"`
				}
				record, _, err := readStepFile[failureRecord](first.Record, "recall check", "a failed recall record", false)
				if err != nil {
					t.Fatal(err)
				}
				if record.Outcome != shapeRecallNoResult || !strings.Contains(tc.out.String(), first.Record) {
					t.Errorf("the retry %s was created with outcome %q and no emitted failure record %s; it printed:\n%s", name, record.Outcome, first.Record, &tc.out)
				}
				end, diagnostic := false, false
				for _, line := range record.Post {
					isEnd := strings.HasPrefix(line, "E|")
					isError := strings.Contains(line, "ERROR:") || strings.Contains(line, "error:")
					end, diagnostic = end || isEnd, diagnostic || isError
					if (isEnd || isError) && !strings.Contains(tc.out.String(), line) {
						t.Errorf("the retry %s was created before failure evidence %q was emitted; it printed:\n%s", name, line, &tc.out)
					}
				}
				if !end || (outcome == "recall-error-after-readings" && !diagnostic) {
					t.Fatalf("the failed check's post is %q, want its E line and, after readings, its ERROR line", record.Post)
				}
			}}
			err := tc.runOn(kube, tc.tools, tc.start...)
			rc := copyOfState(tc.stateNow(), 1, tableCopyPrepared).Recall
			if !retried || len(rc.Attempts) != 2 || rc.Passed == nil || !*rc.Passed || err != nil {
				t.Errorf("the check that ended %s is %+v (retry observed %t), want one successful rerun; the campaign ended with %v and printed:\n%s",
					outcome, rc, retried, err, &tc.out)
			}
		})
	}
}

// After a second no result, an invalid check or one that had no proof, the host goes on to its next
// step at once: it is resumed at the poll that reads its check's end, never held until --pause-max.
func TestCampaignSendsTheHostOnAtOnceAfterItsCheckEnds(t *testing.T) {
	t.Parallel()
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
			t.Parallel()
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
	t.Parallel()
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
		"-recall-version-command", command, "-recall-version-input", inputs[0], "-recall-version-input", inputs[1], "-recall-version-input", inputs[2],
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
		if a.Version != v.Hash || argAfter(tc.cluster.jobs[a.Job].args, "--deadline") != "5760s" {
			t.Errorf("the attempt %s after the fix ran version %s bounded at %q, want the fix's %s at its hour, 30 minutes, 60-second stop and 5-minute session bound", a.Job, a.Version, argAfter(tc.cluster.jobs[a.Job].args, "--deadline"), v.Hash)
		}
	}
}

// A fix named once its host's instance's life no longer holds a full bound runs on the next run of
// the copy at the head's build to end its step 2, where one is left: here prod-32, wave 1's seventh
// run, which waits for one of five places and is made once the check held the copy, so it pauses
// after its measured step for the fix.
func TestCampaignRunsALateFixOnTheNextRunOfItsCopyToEndItsStepTwo(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
	tc := newTestCampaign(t, map[string][]string{"recall/prepared": {"recall-miss", "recall-invalid"}})
	var exit exitStatusError
	if err := tc.run(tc.start...); !testStoppedOnAMiss(err, tc.stateNow()) {
		t.Fatalf("the campaign ended with %v, want it stopped on dump 1's miss; it printed:\n%s", err, &tc.out)
	}
	const head = "fedcba9876543210fedcba9876543210fedcba98"
	tc.tools.depths[head] = 4000
	_ = tc.run(testNextDump(tc, head)...)
	cp := copyOfState(tc.stateNow(), 2, tableCopyPrepared)
	if cp.Recall.Held != shapeRecallInvalid {
		t.Fatalf("dump 2's check is %+v, want it invalid; it printed:\n%s", cp.Recall, &tc.out)
	}
	command, inputs := testRecallVersion(t, "v5")
	_ = tc.run("-state", tc.state, "-resume", "-recall-fix", cp.Instance+"@"+stampUTC(tc.stateNow().Dumps[1].Snapshot)+"=dispatch://example/comment/fix-v5",
		"-recall-version-command", command, "-recall-version-input", inputs[0], "-recall-version-input", inputs[1], "-recall-version-input", inputs[2],
		"-recall-version-commit", "7302730273027302730273027302730273027306", "-recall-value", "window_rows=500")
	if st := tc.stateNow(); st.Outcome != nil {
		t.Fatalf("the fix waiting for its dry run ended the campaign %+v, want it waiting, counted toward no stop", st.Outcome)
	}
	proofFor := func(outcome string) string {
		t.Helper()
		dry := newTestCampaign(t, map[string][]string{"recall/prepared": {outcome}})
		dry.start = append(dropFlags(testDryRunStart(dry.start), "-recall-command", "-recall-input", "-recall-commit"),
			"-recall-only", "-recall-command", command, "-recall-input", inputs[0], "-recall-input", inputs[1], "-recall-input", inputs[2],
			"-recall-commit", "7302730273027302730273027302730273027306", "-recall-value", "window_rows=500")
		if err := dry.run(dry.start...); err == nil {
			t.Fatalf("the recall-only producer for %s passed, want its failed proof recorded", outcome)
		}
		return filepath.Join(dry.state, campaignDryRunCheckFile)
	}
	err := tc.run("-state", tc.state, "-resume", "-recall-version-dry-run", proofFor("recall-input-fault"))
	st := tc.stateNow()
	rep, _, repErr := readStepFile[campaignReport](filepath.Join(st.Reports[len(st.Reports)-1], shapesReportFile), "report", "a shapes-report output", false)
	if repErr != nil {
		t.Fatal(repErr)
	}
	if !errors.As(err, &exit) || exit.status != campaignExitWaits || st.Outcome != nil ||
		st.RecallVersions[1].Failed != "" || len(copyOfState(st, 2, tableCopyPrepared).Recall.Attempts) != 1 ||
		len(rep.CopiesStopped) != 0 {
		t.Fatalf("the recall-only input refusal after dump 1's miss ended with %v and report copies_stopped %+v, want a finite wait and no two-dump stop; it printed:\n%s", err, rep.CopiesStopped, &tc.out)
	}
	err = tc.run("-state", tc.state, "-resume", "-recall-version-dry-run", proofFor("recall-none"))
	if st := tc.stateNow(); !testStoppedOnTwoDumps(err, st) {
		t.Errorf("after dump 2's fix failed its dry run the campaign ended with %v and the stops %+v, want it stopped on the prepared copy's two dumps with no pass; it printed:\n%s", err, st.Stops, &tc.out)
	}
}

// A counted copy found not ready for its check, by the wait for its fill and pass indexes or by the
// check's own setup stop, is an order fault on the host: its STOPPED line goes to the architect, and
// the check takes the no-result route, once more on its host.
func TestCampaignPostsACountedCopyNotReadyAsAnOrderFaultThenRerunsIt(t *testing.T) {
	t.Parallel()
	for _, outcome := range []string{"recall-not-ready", "recall-setup-stop", "recall-graphs-stop"} {
		t.Run(outcome, func(t *testing.T) {
			t.Parallel()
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
	t.Parallel()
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
	}{{86 * time.Minute, true}, {85 * time.Minute, false}} {
		now := deleteAfter.Add(-campaignLifeMargin - at.left)
		c.now = func() time.Time { return now }
		if got := c.holdsBound(host); got != at.holds {
			t.Errorf("with %s of the host's life left beyond its margin, its instance holds a fix %t, want %t: 56 minutes' bound including the check's stop and session confirmation, and the 30-minute wait", at.left, got, at.holds)
		}
	}
}
