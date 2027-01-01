package main

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// A missed recall check stops the campaign with its dump open; the next dump runs only at a server
// commit given with it, whatever its depths, since who gives it decides them.
func TestCampaignStopsOnAMissedRecallCheckAndTakesUpTheServerCommitGiven(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, map[string][]string{"recall/prepared": {"recall-miss"}})
	storage, used := tc.cluster.storage, tc.cluster.otherUsed
	testTightRoom(tc)
	err := tc.run(tc.start...)
	st := tc.stateNow()
	if !testStoppedOnAMiss(err, st) {
		t.Fatalf("the campaign ended with %v, dump 1 %q and the outcome %+v, want it stopped on the prepared copy's miss; it printed:\n%s", err, st.Dumps[0].Done, st.Outcome, &tc.out)
	}
	const head = "fedcba9876543210fedcba9876543210fedcba98"
	tc.tools.depths[head] = 2000
	newHead := testNextDump(tc, head)
	for _, refused := range []struct {
		name  string
		args  []string
		names string
	}{
		{"the next dump at the missed commit", testNextDump(tc, ""), "-recall-decision"},
		{"a new head on the dump that missed", append(slices.Clone(newHead[:3]), newHead[9:]...), "only on the next dump"},
	} {
		if err := tc.run(refused.args...); err == nil || !strings.Contains(err.Error(), refused.names) {
			t.Errorf("%s: -resume ended with %v, want a refusal naming %s", refused.name, err, refused.names)
		}
		if after := tc.stateNow(); len(after.Dumps) != 1 || after.Config.ServerCommit != testFullServerCommit || after.Outcome == nil {
			t.Errorf("%s: the refused -resume left %d dumps at server commit %s and the outcome %+v", refused.name, len(after.Dumps), after.Config.ServerCommit, after.Outcome)
		}
	}
	tc.cluster.storage, tc.cluster.otherUsed = storage, used
	err = tc.run(newHead...)
	queued := slices.DeleteFunc(slices.Clone(st.Jobs), func(j *campaignJob) bool { return j.State != jobQueued })
	if len(queued) == 0 {
		t.Fatal("the campaign stopped with no run of dump 1 queued, so none could start at the later commit")
	}
	for _, j := range queued {
		if tc.cluster.jobs[j.Name] != nil {
			t.Errorf("dump 1's %s run of %s, queued when the campaign stopped, was made at the later commit, on a copy checked at the commit before it", j.Kind, j.Shape)
		}
	}
	st = tc.stateNow()
	if len(st.Dumps) != 2 || st.Dumps[1].ServerCommit != head || st.Config.DispatchImage != "example.invalid/envoy-next"+testDigest {
		t.Fatalf("-resume at the server commit given ended with %v and the dumps %+v, config %+v; it printed:\n%s", err, st.Dumps, st.Config, &tc.out)
	}
	for _, cp := range st.Dumps[1].Copies {
		if rc := cp.Recall; rc == nil || rc.Passed == nil || !*rc.Passed || rc.ServerCommit != head || rc.Depths["issue_l"] != 2000 {
			t.Errorf("dump 2's copy %s's recall check is %+v, want one that passed on %s at its depth 2000", cp.Key, cp.Recall, head)
		}
	}
	if err != nil || st.Outcome == nil || st.Outcome.Named != "prod-32" {
		t.Errorf("the campaign at the server commit given ended with %v and the outcome %+v, want prod-32 named; it printed:\n%s", err, st.Outcome, &tc.out)
	}
	sum := readShapesSummary(t, st.Reports[len(st.Reports)-1])
	for _, r := range shapeNamed(t, sum, "prod-32").Runs {
		if at := r.Record.ServerCommit == head; r.Counted != at {
			t.Errorf("prod-32's run %s at server commit %s is counted %t, want only the later commit's runs counted", r.Dir, r.Record.ServerCommit, r.Counted)
		}
	}
}

// The first run of a copy at the head's build to pause after its measured step hosts the copy's
// recall check; a check with no result runs once more on that host while it pauses, and then, or
// where the host is gone, the next run of the copy to pause hosts it; where no run is left, the
// copy's runs on the dump go to the next dump (-host-lost), counting toward no stop.
func TestCampaignHostsARecallCheckOnTheNextRunWhereItsHostGaveNoResult(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		outcomes map[string][]string
		hosts    []string
		lost     bool
	}{
		{"no result twice on the host, then a pass on the next", map[string][]string{"recall/prepared": {"recall-none", "recall-none"}, "large-48/first": {"measures-late"}},
			[]string{"alone-32", "alone-32", "large-48"}, false},
		{"the host gone, then a pass on the next", map[string][]string{"recall/prepared": {"recall-absent"}, "alone-32/first": {"ends-paused"}, "large-48/first": {"measures-late"}},
			[]string{"alone-32", "large-48"}, false},
		{"the host gone and none left", map[string][]string{"recall/prepared": {"recall-absent"}, "alone-32/first": {"ends-paused"}},
			[]string{"alone-32"}, true},
		{"an M line naming another head, then a pass on the host", map[string][]string{"recall/prepared": {"recall-other-head"}},
			[]string{"alone-32", "alone-32"}, false},
		{"a non-zero exit with no V line, then a pass on the host, no miss", map[string][]string{"recall/prepared": {"recall-none"}},
			[]string{"alone-32", "alone-32"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := newTestCampaign(t, tc.outcomes)
			err := c.run(c.start...)
			st := c.stateNow()
			rc := st.Dumps[0].Copies[0].Recall
			var hosts []string
			for _, a := range rc.Attempts {
				hosts = append(hosts, jobOfName(st, a.Host).Shape)
			}
			if !slices.Equal(hosts, tc.hosts) {
				t.Errorf("the prepared copy's check was hosted by %v, want %v; it printed:\n%s", hosts, tc.hosts, &c.out)
			}
			var exit exitStatusError
			if tc.lost {
				if !errors.As(err, &exit) || exit.status != campaignExitWaits || rc.Held != shapeRecallNoResult || rc.HostLost != "" {
					t.Fatalf("the campaign ended with %v and the check %+v, want it waiting for a fix on its host's kept instance; it printed:\n%s", err, rc, &c.out)
				}
				deleteAfter, _ := time.Parse(time.RFC3339, argAfter(c.cluster.jobs[rc.Attempts[0].Host].args, "--delete-after"))
				c.clock.at = deleteAfter.Add(-campaignLifeMargin - 40*time.Minute)
				err = c.run("-state", c.state, "-resume")
				st = c.stateNow()
				rc = st.Dumps[0].Copies[0].Recall
			}
			var lost []string
			for _, args := range c.tools.reports {
				if v := argAfter(args, "-host-lost"); v != "" {
					lost = append(lost, v)
				}
			}
			switch {
			case tc.lost && (rc.HostLost == "" || !slices.Contains(lost, st.Dumps[0].Copies[0].Instance+"@"+stampUTC(testCampaignSnapshot))):
				t.Errorf("the check's host is lost %q, and shapes-report took -host-lost %v, want the prepared copy's on dump 1 once its host's life held no bound", rc.HostLost, lost)
			case tc.lost && (!errors.As(err, &exit) || exit.status != campaignExitNextDump || st.FailureStops["alone-32"] != ""):
				t.Errorf("the campaign ended with %v and the stops %v, want the copy's runs owed to the next dump and no stop", err, st.FailureStops)
			case !tc.lost && (err != nil || rc.Passed == nil || !*rc.Passed):
				t.Errorf("the campaign ended with %v and the check %+v, want it passed on its last host", err, rc)
			}
		})
	}
}

func TestCampaignChecksTheFirstHeadRunToEndItsMeasuredStep(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, map[string][]string{"alone-32/first": {"measures-late"}})
	var firstCreated, firstMeasured string
	hosted := false
	kube := &hookedCampaignCluster{fakeCampaignCluster: tc.cluster, created: func(name string) {
		st := tc.stateNow()
		j := jobOfName(st, name)
		cp := copyOfState(st, 1, tableCopyPrepared)
		if j.Role == campaignRoleShape && j.Kind == shapeKindFirst && slices.Contains(cp.Shapes, j.Shape) && firstCreated == "" {
			firstCreated = name
		}
		if j.Role != campaignRoleRecall || j.Copy != tableCopyPrepared {
			return
		}
		hosted = true
		if firstMeasured == "" || j.Host != firstMeasured || j.Host == firstCreated ||
			jobOfName(st, firstCreated).Shape != "alone-32" || jobOfName(st, j.Host).Shape != "large-48" ||
			tc.cluster.jobs[firstCreated].measured() {
			t.Errorf("the recall host is %s, first created %s and first measured %s, want large-48, measured before the earlier-created alone-32; it printed:\n%s",
				j.Host, firstCreated, firstMeasured, &tc.out)
		}
	}, statused: func(name string) {
		st := tc.stateNow()
		j := jobOfName(st, name)
		cp := copyOfState(st, 1, tableCopyPrepared)
		if firstMeasured == "" && j.Role == campaignRoleShape && j.Kind == shapeKindFirst &&
			slices.Contains(cp.Shapes, j.Shape) && tc.cluster.jobs[name].measured() {
			firstMeasured = name
		}
	}}
	if err := tc.runOn(kube, tc.tools, tc.start...); err != nil || !hosted {
		t.Fatalf("the campaign ended with %v (prepared check hosted %t), want a check on the first head run to finish step 2; it printed:\n%s", err, hosted, &tc.out)
	}
}

// Every run at the head's build of a copy whose check on the dump has not run pauses after its
// measured step, a second run or a delay control made on a dump that owes it as well as a first
// run, and so does one made while the check holds the copy's runs for a fix, which may then run on
// it; the base's control never does, nor any run once the check has a record or does not run.
func TestCampaignPausesTheHeadBuildsRunsUntilTheCopysCheckRuns(t *testing.T) {
	t.Parallel()
	c := &campaign{st: &campaignState{Config: campaignConfig{RecallCommand: "recall.sh"}}}
	d := &campaignDump{Index: 1, ServerCommit: "0123456789abcdef"}
	for _, tc := range []struct {
		name   string
		recall *campaignCopyRecall
		kind   shapeRunKind
		want   bool
	}{
		{"a first run, the check not run", nil, shapeKindFirst, true},
		{"a second run, the check not run", nil, shapeKindSecond, true},
		{"a delay control, the check not run", nil, shapeKindControlDelay, true},
		{"the base's control, the check not run", nil, shapeKindControl, false},
		{"a second run, the check recorded", &campaignCopyRecall{File: "recall-record.json"}, shapeKindSecond, false},
		{"a first run, the check held invalid", &campaignCopyRecall{File: "recall-record.json", Held: shapeRecallInvalid}, shapeKindFirst, true},
		{"the base's control, the check held invalid", &campaignCopyRecall{File: "recall-record.json", Held: shapeRecallInvalid}, shapeKindControl, false},
		{"a first run, the host lost", &campaignCopyRecall{HostLost: "no run left"}, shapeKindFirst, false},
	} {
		if got := c.pausesForCheck(d, &campaignCopy{Key: tableCopyPrepared, Recall: tc.recall}, tc.kind); got != tc.want {
			t.Errorf("%s: pauses %t, want %t", tc.name, got, tc.want)
		}
	}
}

// Each attempt at the check is bounded at its given time and 30 minutes, past 2 hours where the
// given time is, and names the commit its script came from; a run that may host it pauses for all
// its instance's life leaves the check, which holds an attempt, its rerun and their start.
func TestCampaignBoundsEachRecallAttemptAtTheGivenTimeAndHalfAnHour(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	tc.start[slices.Index(tc.start, "-recall-time")+1] = "3h30m"
	if err := tc.run(tc.start...); err != nil {
		t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	for _, cp := range st.Dumps[0].Copies {
		a := cp.Recall.Attempts[0]
		args := tc.cluster.jobs[a.Job].args
		if argAfter(args, "--deadline") != "14760s" || a.Deadline != campaignDuration(4*time.Hour+6*time.Minute) || argAfter(args, "--check-commit") != testFullServerCommit {
			t.Errorf("the copy %s's check took --deadline %q (%s) and --check-commit %q, want 14760s, the given 3h30m, 30 minutes, 60-second stop and 5-minute session bound, and %s",
				cp.Key, argAfter(args, "--deadline"), time.Duration(a.Deadline), argAfter(args, "--check-commit"), testFullServerCommit)
		}
		if argAfter(args, "--ready-max") != "1800s" || slices.Contains(args, "--dry-run") {
			t.Errorf("the copy %s's check took --ready-max %q (--dry-run %t), want the campaign's 30 minutes and no dry run", cp.Key, argAfter(args, "--ready-max"), slices.Contains(args, "--dry-run"))
		}
		if most, err := time.ParseDuration(argAfter(tc.cluster.jobs[a.Host].args, "--pause-max")); err != nil || most < 9*time.Hour+15*time.Minute {
			t.Errorf("the copy %s's check's host pauses for --pause-max %q, want at least two attempts of 4 hours, each with its 30-minute wait for the copy, and 15 minutes to start them", cp.Key, argAfter(tc.cluster.jobs[a.Host].args, "--pause-max"))
		}
	}
}

// A copy with no frozen_at in its record has no check: its start is refused, naming the copy.
func TestCampaignRefusesACheckWithoutItsCopysFrozenAt(t *testing.T) {
	t.Parallel()
	c := &campaign{st: &campaignState{Config: campaignConfig{RecallCommand: "meaning-recall-check.sh"}}}
	host := &campaignJob{Name: "c1a2c-d1-w1-r1", Dir: t.TempDir()}
	_, err := c.recallArgs(context.Background(), &campaignDump{Index: 1}, &campaignCopy{Key: tableCopyAPrime}, host, "example-scratch-x", time.Hour, nil)
	if err == nil || !strings.Contains(err.Error(), "copy aprime") || !strings.Contains(err.Error(), "frozen_at") {
		t.Errorf("a check of a copy with no frozen_at started with %v, want it refused naming the copy", err)
	}
}

// The dry run runs the check through its route on its copies, at the head's depths where they are
// mapped, else at none, the command's defaults, saying which; its records gate no verdict, so an
// invalid or no_proof check on the seed fails nothing. A check with no result (a non-zero exit, no V
// line, a verdict word other than pass, miss, no_proof and invalid, depths other than those passed),
// readings that walked a slice without its graph, or a copy whose guard did not refuse it before its
// mark, fail the dry run.
func TestCampaignDryRunWhoseCheckGaveNoResultKeepsItsReadingsAndFailsAtItsEnd(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, map[string][]string{"recall/prepared": {"recall-none"}})
	err := tc.run(append(testDryRunStart(tc.start), "-one-recall-check", "-no-controls")...)
	st := tc.stateNow()
	if err == nil || !strings.Contains(err.Error(), "has no result") || st.Outcome == nil || st.Outcome.Ended == "" {
		t.Fatalf("the dry run whose check gave no result ended with %v and %+v, want its runs ended and then the failure; it printed:\n%s", err, st.Outcome, &tc.out)
	}
	for _, j := range st.Jobs {
		if j.Role == campaignRoleShape && !j.Judged {
			t.Errorf("%s's %s run was not judged", j.Shape, j.Kind)
		}
	}
	if b, err := os.ReadFile(filepath.Join(tc.state, campaignResultFile)); err != nil || !strings.Contains(string(b), "its check gave no result") {
		t.Errorf("%s does not say that the check gave no result (%v)", campaignResultFile, err)
	}
}

func TestCampaignDryRunGoesOnPastARecallMiss(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, map[string][]string{"recall/prepared": {"recall-miss"}})
	err := tc.run(testDryRunStart(tc.start)...)
	st := tc.stateNow()
	if err != nil || st.Outcome == nil || st.Outcome.Ended == "" {
		t.Fatalf("the dry run whose check missed ended with %v and %+v, want its runs ended; it printed:\n%s", err, st.Outcome, &tc.out)
	}
	prepared := st.Dumps[0].Copies[slices.IndexFunc(st.Dumps[0].Copies, func(cp *campaignCopy) bool { return cp.Key == tableCopyPrepared })]
	if prepared.Recall.Passed == nil || *prepared.Recall.Passed {
		t.Errorf("the prepared copy's check reads %+v, want the miss recorded", prepared.Recall)
	}
}

func TestCampaignWithOneCheckAndNoControlsChecksNoCloneAndRunsEachSecondRunAlone(t *testing.T) {
	t.Parallel()
	for name, start := range map[string]func([]string) []string{"counted": slices.Clone[[]string], "dry run": testDryRunStart} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tc := newTestCampaign(t, nil)
			if err := tc.run(append(start(tc.start), "-one-recall-check", "-no-controls")...); err != nil {
				t.Fatalf("the campaign ended with %v; it printed:\n%s", err, &tc.out)
			}
			st := tc.stateNow()
			if st.Outcome == nil || (st.Outcome.Named == "") != st.Config.DryRun {
				t.Fatalf("the campaign's outcome is %+v, want a named shape, and none of a dry run", st.Outcome)
			}
			seconds := 0
			for _, j := range st.Jobs {
				if j.Role == campaignRoleShape && j.Kind.control() {
					t.Errorf("the campaign made the control %s of %s", j.Name, j.Shape)
				}
				if j.Role == campaignRoleShape && j.Kind == shapeKindSecond {
					seconds++
				}
			}
			if !st.Config.DryRun && jobOfState(st, st.Outcome.Named, shapeKindSecond) == nil {
				t.Errorf("the named shape %s has no second run among %v", st.Outcome.Named, shapeJobs(st, 0))
			}
			if st.Config.DryRun && seconds != 0 {
				t.Errorf("the dry run made %d second runs among %v, want none", seconds, shapeJobs(st, 0))
			}
			clones := 0
			for _, cp := range st.Dumps[0].Copies {
				if cp.Role == campaignRoleDerive {
					clones++
				}
				if want := cp.Role != campaignRoleDerive; (len(cp.Recall.Attempts) == 1) != want || (cp.Recall.NotRun == "") != want {
					t.Errorf("the copy %s (%s) has %d recall attempts and not_run %q, want a check on each copy but a clone", cp.Key, cp.Role, len(cp.Recall.Attempts), cp.Recall.NotRun)
				}
			}
			if clones == 0 {
				t.Error("the campaign made no clone of its prepared copy")
			}
			if j := jobOfState(st, "n4-48", shapeKindFirst); j == nil || !j.Judged {
				t.Errorf("n4-48's first run on the clone is %+v, want it judged", j)
			}
		})
	}
}

func TestCampaignPinsTheDryRunsRecallToTheNamedShapesFirstRun(t *testing.T) {
	t.Parallel()
	for _, outcome := range []string{"measures-late", "job-fails", "pod-dies", "void-cpu", "last-ends-after-measured"} {
		t.Run(outcome, func(t *testing.T) {
			t.Parallel()
			tc := newTestCampaign(t, map[string][]string{"large-48/first": {outcome}})
			err := tc.run(append(testDryRunStart(tc.start), "-one-recall-check", "-no-controls", "-recall-host", "large-48")...)
			if len(tc.cluster.creates) == 0 {
				t.Fatalf("the pinned dry run made no Jobs: %v", err)
			}
			st := tc.stateNow()
			host := jobOfState(st, "large-48", shapeKindFirst)
			if host == nil {
				t.Fatal("the pinned shape has no first run")
			}
			for _, j := range st.Jobs {
				if j.Role == campaignRoleShape && j.Shape != "n4-48-inrow" && slices.Contains(j.Args, "--pause-after-measured") != (j.Name == host.Name) {
					t.Errorf("%s's %s run pauses %t, want only %s", j.Shape, j.Kind, slices.Contains(j.Args, "--pause-after-measured"), host.Name)
				}
				if j.Role == campaignRoleRecall && j.Copy != tableCopyAPrime && j.Host != host.Name {
					t.Errorf("recall ran on %s, want only the pinned host %s", j.Host, host.Name)
				}
			}
			if outcome == "job-fails" || outcome == "pod-dies" {
				rc := copyOfState(st, 1, tableCopyPrepared).Recall
				if err == nil || !strings.Contains(tc.out.String(), "-recall-host large-48") || len(rc.Attempts) != 0 || st.CheckFault == "" {
					t.Errorf("the lost pinned host ended with %v, attempts %d and check fault %q, want its check still owed by name", err, len(rc.Attempts), st.CheckFault)
				}
			} else if rc := copyOfState(st, 1, tableCopyPrepared).Recall; len(rc.Attempts) == 0 {
				t.Errorf("the pinned host paused but ran no check: %v\n%s", err, &tc.out)
			}
			aprime := copyOfState(st, 1, tableCopyAPrime)
			aprimeHost := jobOfState(st, "n4-48-inrow", shapeKindFirst)
			if aprimeHost == nil || !slices.Contains(aprimeHost.Args, "--pause-after-measured") || len(aprime.Recall.Attempts) != 1 ||
				aprime.Recall.Attempts[0].Host != aprimeHost.Name {
				t.Errorf("pinning %s silenced the A' copy's own pause or check: host %+v, recall %+v", host.Shape, aprimeHost, aprime.Recall)
			}
		})
	}
}

func TestCampaignRefusesARecallHostOutsideItsDryRunTable(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		dry, one bool
		host     string
	}{{false, false, "large-48"}, {true, false, "large-48"}, {true, true, "missing-shape"}, {true, true, "large-48,alone-32"}} {
		tc := newTestCampaign(t, nil)
		args := slices.Clone(tc.start)
		if test.dry {
			args = testDryRunStart(args)
		}
		if test.one {
			args = append(args, "-one-recall-check")
		}
		err := tc.run(append(args, "-recall-host", test.host)...)
		if err == nil || !strings.Contains(err.Error(), "-recall-host") || !strings.Contains(err.Error(), test.host) || len(tc.cluster.creates) != 0 {
			t.Errorf("dry=%t one=%t host=%s ended with %v and creates %v", test.dry, test.one, test.host, err, tc.cluster.creates)
		}
	}
}

func TestCampaignLetsADerivedHostCheckThePreparedCopyItShares(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, nil)
	err := tc.run(append(testDryRunStart(tc.start), "-one-recall-check", "-no-controls", "-recall-host", "n4-48")...)
	if err != nil {
		t.Fatalf("the derived pinned host ended with %v\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	host := jobOfState(st, "n4-48", shapeKindFirst)
	prepared := copyOfState(st, 1, tableCopyPrepared)
	if host == nil || !slices.Contains(host.Args, "--pause-after-measured") || len(prepared.Recall.Attempts) != 1 ||
		prepared.Recall.Attempts[0].Host != host.Name {
		t.Errorf("the derived host did not pause and check its shared prepared copy: host %+v, recall %+v", host, prepared.Recall)
	}
	aprime := copyOfState(st, 1, tableCopyAPrime)
	if len(aprime.Recall.Attempts) != 1 {
		t.Errorf("the unrelated A' copy ran %d checks, want its own check", len(aprime.Recall.Attempts))
	}
	for _, j := range st.Jobs {
		if j.Role == campaignRoleRecall && j.Copy == tableCopyPrepared && j.Host != host.Name {
			t.Errorf("prepared recall ran on %s, want the derived host %s", j.Host, host.Name)
		}
	}
}

func TestCampaignRefusesAPinnedHostThatCannotPauseForTheSharedCheck(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, host string
		noCheck    bool
	}{
		{"another copy", "n4-48-inrow", false},
		{"no recall command", "large-48", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			tc := newTestCampaign(t, nil)
			args := testDryRunStart(tc.start)
			if test.noCheck {
				args = dropFlags(args, "-recall-command")
			}
			err := tc.run(append(args, "-one-recall-check", "-recall-host", test.host)...)
			if err == nil || !strings.Contains(err.Error(), test.host) || !strings.Contains(err.Error(), tableCopyPrepared) || len(tc.cluster.creates) != 0 {
				t.Errorf("impossible host %s ended with %v and creates %v, want refusal naming the host and prepared copy", test.host, err, tc.cluster.creates)
			}
		})
	}
}

func TestCampaignReservesRecallLifeOnlyForThePinnedHost(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		life, host, sharedLife string
		taken                  bool
	}{{"9h30m", "", "10h30m", false}, {"9h30m", "seed-shared", "10h30m", true},
		{"7h31m", "seed-shared", "10h30m", true}, {"7h30m", "seed-shared", "10h30m", false},
		{"10h", "seed-shared", "10h28m", true}, {"10h", "seed-shared", "10h27m", false}, {"10h", "seed-shared", "11h", true},
		{"12h28m", "", "10h30m", true}, {"12h27m", "", "10h30m", false}} {
		t.Run(test.life+"/"+test.host+"/"+test.sharedLife, func(t *testing.T) {
			t.Parallel()
			tc := newTestCampaign(t, nil)
			table := testShapeTable()
			shared, ep := testTableShapeAt(table, 0), testTableShapeAt(table, 5)
			shared["name"], shared["run_life"] = "seed-shared", test.sharedLife
			ep["run_life"] = test.life
			table["shapes"] = []any{shared, ep}
			table["ladders"] = map[string]any{"shared": []any{}, "alone": []any{}}
			delete(table, "ladder_disk_limits")
			tc.start = append(testDryRunStart(tc.start), "-table", writeShapeTable(t, t.TempDir(), table),
				"-first-wave-waits", "seed-shared", "-clone", "30m", "-warmup", "30m", "-window", "15m",
				"-headroom-duration", "15m", "-prewarm-duration", "1h", "-prewarm-at", "50m",
				"-recall-time", "45m", "-one-recall-check", "-no-controls")
			tc.start = withHeadroom(t, tc.start, "1.2")
			if test.host != "" {
				tc.start = append(tc.start, "-recall-host", test.host)
			}
			tc.cluster.crashWhen = func(st *campaignState) bool {
				return slices.ContainsFunc(st.Jobs, func(j *campaignJob) bool { return j.Role == campaignRoleShape && j.State == jobCreating })
			}
			err := tc.run(tc.start...)
			taken := errors.Is(err, errFakeCampaignCrash)
			refused := "ep-32-cache"
			if test.sharedLife == "10h27m" {
				refused = "seed-shared"
			}
			if taken != test.taken || (!test.taken && (err == nil || !strings.Contains(err.Error(), refused))) {
				t.Errorf("ep-32-cache life %s with host %q at %s ended with %v, want taken %t", test.life, test.host, test.sharedLife, err, test.taken)
			}
		})
	}
}

func TestCampaignDryRunRunsTheCheckThroughItsRoute(t *testing.T) {
	t.Parallel()
	dry := func(outcomes map[string][]string, change func(*testCampaign)) (*testCampaign, error) {
		tc := newTestCampaign(t, outcomes)
		tc.start = testDryRunStart(tc.start)
		if change != nil {
			change(tc)
		}
		return tc, tc.run(tc.start...)
	}
	tc, err := dry(map[string][]string{"recall/prepared": {"recall-invalid"}, "recall/aprime": {"recall-no_proof"}}, nil)
	st := tc.stateNow()
	if err != nil || st.Outcome == nil || st.Outcome.Ended == "" {
		t.Fatalf("the dry run with an invalid and a no_proof check ended with %v and the outcome %+v, want its runs ended; it printed:\n%s", err, st.Outcome, &tc.out)
	}
	if !slices.ContainsFunc(tc.tools.reports, func(a []string) bool { return slices.Contains(a, "-recall-not-gating") }) {
		t.Errorf("no shapes-report of the dry run took -recall-not-gating: %v", tc.tools.reports)
	}
	for _, cp := range st.Dumps[0].Copies {
		if b, err := os.ReadFile(cp.Recall.File); err != nil || !strings.Contains(string(b), `"issue_l": "head"`) || strings.Contains(string(b), `"stand-in"`) {
			t.Errorf("the dry run's copy %s's check record says %s (%v), want every value's source the head", cp.Key, b, err)
		}
	}
	standIns := func(tc *testCampaign) {
		tc.start = dropFlags(tc.start, "-depth-constant")
		for _, name := range testCheckNames {
			value := "1000"
			switch {
			case strings.HasSuffix(name, "_cap"):
				value = "6488"
			case strings.HasSuffix(name, "_t"), strings.HasSuffix(name, "_r"):
				value = "9617"
			}
			tc.start = append(tc.start, "-dry-run-stand-in", name+"="+value)
		}
	}
	tc, err = dry(nil, standIns)
	if err != nil {
		t.Fatalf("the dry run with stand-ins ended with %v; it printed:\n%s", err, &tc.out)
	}
	for _, cp := range tc.stateNow().Dumps[0].Copies {
		args := tc.cluster.jobs[cp.Recall.Attempts[0].Job].args
		b, _ := os.ReadFile(cp.Recall.File)
		passed := checkArgs(args, "--check-env")
		for _, kv := range []string{"CB_RECALL_DOCUMENT_T=9617", "CB_RECALL_DOCUMENT_CAP=6488", "CB_RECALL_DOCUMENT_R=9617", "CB_RECALL_COMMENT_T=9617", "CB_RECALL_COMMENT_CAP=6488", "CB_RECALL_COMMENT_R=9617"} {
			if !slices.Contains(passed, kv) {
				t.Errorf("the dry run's copy %s's check with stand-ins took %q, want %s passed", cp.Key, passed, kv)
			}
		}
		if len(passed) != 37 || !strings.Contains(string(b), `"document_t": "stand-in"`) || !strings.Contains(string(b), `"comment_cap": "stand-in"`) {
			t.Errorf("the dry run's copy %s's check with stand-ins took %q and recorded %s, want each stand-in passed and named its source", cp.Key, passed, b)
		}
	}
	if c, err := dry(nil, func(tc *testCampaign) { tc.start = dropFlags(tc.start, "-depth-constant") }); err == nil || !strings.Contains(err.Error(), "-dry-run-stand-in") {
		t.Errorf("the dry run with neither the head's constants nor stand-ins ended with %v, want it refused; it printed:\n%s", err, &c.out)
	}
	for _, tc := range []struct {
		outcomes map[string][]string
		names    string
	}{
		{map[string][]string{"recall/prepared": {"recall-none"}}, "has no result: the check exited 2"},
		{map[string][]string{"recall/prepared": {"recall-other-depths"}}, "has no result: readings at depths other than those passed"},
		{map[string][]string{"recall/prepared": {"recall-unknown-verdict"}}, `has no result: the verdict "maybe"`},
		{map[string][]string{"recall/prepared": {"recall-walked-without-graph"}}, "walked a slice without its graph"},
		{map[string][]string{tableCopyPrepared: {"guard-open"}}, "guard_before"},
	} {
		if c, err := dry(tc.outcomes, nil); err == nil || !strings.Contains(err.Error(), tc.names) || !strings.Contains(err.Error(), "dry run's") {
			t.Errorf("the dry run with %v ended with %v, want it failed naming %q; it printed:\n%s", tc.outcomes, err, tc.names, &c.out)
		}
	}
}

// A fix of a check that holds its copy's runs, named once its host's pause is over while the host's
// instance lives, runs the check again on that instance only once the host's later steps have ended,
// never in them, with a full attempt's bound: the check owner's fix of an invalid check, the fixed
// rerun its architect decides on a check that had no proof, and the fix of a second no result where
// no other run of the copy at the head's build is left. The host kept its instance for it, and
// deletes it after. A pass there lets the copy's runs count.
func TestCampaignRunsAFixedCheckOnItsHostsKeptInstanceAfterItsLastStep(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, copy, held string
		outcomes         map[string][]string
	}{
		{"an invalid check's fix", tableCopyPrepared, shapeRecallInvalid, map[string][]string{"recall/prepared": {"recall-invalid"}}},
		{"the fixed rerun decided on a check that had no proof", tableCopyPrepared, shapeRecallControlNeverFalls, map[string][]string{"recall/prepared": {"recall-no_proof"}}},
		{"a second no result's fix, no other run of the copy left", tableCopyAPrime, shapeRecallNoResult,
			map[string][]string{"recall/aprime": {"recall-none", "recall-none"}, "n4-48-inrow/first": {"long-later-steps"}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			tc := newTestCampaign(t, c.outcomes)
			copyOf := func(st *campaignState) *campaignCopy {
				if i := slices.IndexFunc(st.Dumps[0].Copies, func(cp *campaignCopy) bool { return cp.Key == c.copy }); i >= 0 {
					return st.Dumps[0].Copies[i]
				}
				return &campaignCopy{}
			}
			tc.cluster.crashWhen = func(st *campaignState) bool {
				rc := copyOf(st).Recall
				return rc != nil && rc.Held == c.held && jobOfName(st, lastHosted(rc).Host).Resumed
			}
			if err := tc.run(tc.start...); !errors.Is(err, errFakeCampaignCrash) {
				t.Fatalf("the campaign ended with %v, want the pod replaced once the held check's host was resumed; it printed:\n%s", err, &tc.out)
			}
			cp := copyOf(tc.stateNow())
			first, attempts := lastHosted(cp.Recall), len(cp.Recall.Attempts)
			host := tc.cluster.jobs[first.Host]
			if host.ended {
				t.Fatalf("the host %s ended before the fix was named; the test wants it in its later steps", first.Host)
			}
			const ref = "dispatch://example/comment/fix-1"
			err := tc.run("-state", tc.state, "-resume", "-recall-fix", cp.Instance+"@"+stampUTC(testCampaignSnapshot)+"="+ref)
			st := tc.stateNow()
			rc := copyOf(st).Recall
			again := rc.Attempts[len(rc.Attempts)-1]
			if len(rc.Attempts) != attempts+1 || again.Fix != ref || again.Job == "" || again.Host != first.Host || again.Instance != first.Instance {
				t.Fatalf("the copy %s's check is %+v, want it run once more for the fix on its host's instance %s; the campaign ended with %v and printed:\n%s", c.copy, rc, first.Instance, err, &tc.out)
			}
			ran := tc.cluster.jobs[again.Job]
			if ran.createdAt.Before(host.endedAt) || again.Deadline != campaignDuration(56*time.Minute) || argAfter(ran.args, "--deadline") != "3360s" {
				t.Errorf("the fix's check was made at %s bounded at %s, its host in its later steps until %s, want it after them with the full bound of 56 minutes",
					ran.createdAt, time.Duration(again.Deadline), host.endedAt)
			}
			if rc.Passed == nil || !*rc.Passed || rc.Held != "" {
				t.Errorf("the copy %s's check after the fix is %+v, want it passed", c.copy, rc)
			}
			if last := tc.tools.reports[len(tc.tools.reports)-1]; !slices.Contains(last, cp.Instance+"="+filepath.Join(tc.state, "runs", again.Job, "recall-record.json")) {
				t.Errorf("the last shapes-report took %v, want the fix's check record as the copy's -recall", last)
			}
			i := slices.IndexFunc(st.Jobs, func(o *campaignJob) bool { return o.Role == campaignRoleDelete && o.Host == first.Host })
			if i < 0 || st.Jobs[i].Args[len(st.Jobs[i].Args)-1] != first.Instance || tc.cluster.jobs[st.Jobs[i].Name].createdAt.Before(ran.endedAt) {
				t.Errorf("the host's kept instance %s was not deleted once the fix's check ended at %s", first.Instance, ran.endedAt)
			}
			if err := tc.run("-state", tc.state, "-resume", "-recall-fix", "example-scratch-none@"+stampUTC(testCampaignSnapshot)+"="+ref); err == nil {
				t.Errorf("a -recall-fix of no copy of the campaign was taken")
			}
		})
	}
}

// A check that had no proof holds the copy, its host's instance kept for the decision, with no
// rerun; the decision, a pass, is recorded with its reference as the copy's check there.
func TestCampaignAppliesTheDecisionOnACheckThatHadNoProof(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, map[string][]string{"recall/prepared": {"recall-no_proof"}})
	err := tc.run(tc.start...)
	st := tc.stateNow()
	cp := st.Dumps[0].Copies[slices.IndexFunc(st.Dumps[0].Copies, func(cp *campaignCopy) bool { return cp.Key == tableCopyPrepared })]
	host := cp.Recall.Attempts[0].Host
	switch {
	case len(cp.Recall.Attempts) != 1 || cp.Recall.Held != shapeRecallControlNeverFalls || cp.Recall.Passed != nil || testStoppedOnAMiss(err, st):
		t.Fatalf("the check that had no proof is %+v (passed %v) and the outcome %+v, want it held once, with no rerun, and taken as no miss", cp.Recall, cp.Recall.Passed, st.Outcome)
	case slices.ContainsFunc(st.Jobs, func(j *campaignJob) bool { return j.Role == campaignRoleDelete && j.Host == host }):
		t.Errorf("the host %s's instance was deleted while its check waited for the decision", host)
	}
	const ref = "dispatch://example/comment/no-proof-ruled-a-pass"
	_ = tc.run("-state", tc.state, "-resume", "-recall-decision", cp.Instance+"@"+stampUTC(testCampaignSnapshot)+"=pass:"+ref)
	st = tc.stateNow()
	rc := st.Dumps[0].Copies[slices.IndexFunc(st.Dumps[0].Copies, func(cp *campaignCopy) bool { return cp.Key == tableCopyPrepared })].Recall
	b, _ := os.ReadFile(rc.File)
	if rc.Passed == nil || !*rc.Passed || rc.Held != "" || len(rc.Attempts) != 1 || !strings.Contains(string(b), `"decided_by": "`+ref+`"`) ||
		!strings.Contains(string(b), `"outcome": "pass"`) || !strings.Contains(string(b), `"verdict": "no_proof"`) {
		t.Errorf("after the decision the check is %+v with the record %s, want it passed by the decision, recorded with its reference", rc, b)
	}
}

// The dry run's recall part alone (-dry-run -recall-only) makes the prepared copy only, marked and
// frozen, runs its check on that copy's own instance with every input, the one given directly among
// them, and no run; it fetches no catalog and posts no estimate. Its dry-run-check.json, the record
// -resume -recall-version-dry-run takes, is written whether or not the check passed.
func TestCampaignDryRunsTheRecallPartAlone(t *testing.T) {
	t.Parallel()
	recallOnly := func(outcomes map[string][]string) (*testCampaign, error) {
		tc := newTestCampaign(t, outcomes)
		tc.start = append(testDryRunStart(tc.start), "-recall-only", "-recall-value", "window_rows=500")
		return tc, tc.run(tc.start...)
	}
	tc, err := recallOnly(nil)
	if err != nil {
		t.Fatalf("the recall part's dry run ended with %v; it printed:\n%s", err, &tc.out)
	}
	st := tc.stateNow()
	var roles []string
	for _, j := range st.Jobs {
		roles = append(roles, j.Role)
	}
	proof, perr := readRecallOnlyProof(filepath.Join(tc.state, campaignDryRunCheckFile))
	cp := st.Dumps[0].Copies[0]
	switch {
	case !slices.Equal(roles, []string{campaignRolePrepare, campaignRoleRecall, campaignRoleDelete}) || len(st.Dumps[0].Copies) != 1:
		t.Errorf("the recall part's dry run made %v of the copies %+v, want the prepared copy, its check and the copy's delete alone", roles, st.Dumps[0].Copies)
	case cp.Recall.Attempts[0].Host != cp.Job || cp.Recall.Attempts[0].Instance != cp.Instance:
		t.Errorf("the copy's check ran on %+v, want the copy's own instance %s", cp.Recall.Attempts[0], cp.Instance)
	case argAfter(tc.cluster.jobs[cp.Job].args, "--ready-tier") != "":
		t.Errorf("the copy that hosts its own check is brought to %s before it", argAfter(tc.cluster.jobs[cp.Job].args, "--ready-tier"))
	case perr != nil || proof.Failure != "" || !slices.Contains(proof.Inputs, "CB_RECALL_WINDOW_ROWS") || !maps.Equal(proof.Version, st.RecallVersions[0].Files):
		t.Errorf("the recall part's record is %+v (%v), want the check version it ran with every input, window_rows among them", proof, perr)
	case tc.tools.catalogs != 0 || st.Estimate != nil:
		t.Errorf("the recall part's dry run fetched %d catalogs and posted the estimate %+v, want neither", tc.tools.catalogs, st.Estimate)
	case !slices.Contains(tc.cluster.jobs[cp.Recall.Attempts[0].Job].args, "--dry-run") || argAfter(tc.cluster.jobs[cp.Recall.Attempts[0].Job].args, "--ready-max") != "":
		t.Errorf("the recall part's check took %q, want --dry-run and no wait for the copy to be ready", tc.cluster.jobs[cp.Recall.Attempts[0].Job].args)
	}
	tc, err = recallOnly(map[string][]string{"recall/prepared": {"recall-none"}})
	proof, perr = readRecallOnlyProof(filepath.Join(tc.state, campaignDryRunCheckFile))
	if err == nil || perr != nil || !strings.Contains(proof.Failure, "the check exited 2") || proof.InputFault != "" {
		t.Errorf("the recall part's dry run whose check exited 2 ended with %v and left the record %+v (%v), want it failed and its failure recorded", err, proof, perr)
	}
	tc, err = recallOnly(map[string][]string{"recall/prepared": {"recall-input-fault"}})
	proof, perr = readRecallOnlyProof(filepath.Join(tc.state, campaignDryRunCheckFile))
	if err == nil || perr != nil || proof.Failure == "" || !strings.Contains(proof.InputFault, "CB_RECALL_DOCUMENT_CAP") {
		t.Errorf("the recall part's dry run whose check refused the documents' cap it was passed ended with %v and left the record %+v (%v), want it failed and the refused input recorded", err, proof, perr)
	}
	st = tc.stateNow()
	routed := false
	for _, line := range strings.Split(tc.out.String(), "\n") {
		if strings.Contains(line, "CB_RECALL_DOCUMENT_CAP") && strings.Contains(line, "architect") {
			routed = true
		}
		if strings.Contains(line, "for the check's owner") && !strings.Contains(line, "not the check's owner") {
			t.Errorf("the recall-only input refusal went to the check's owner: %s", line)
		}
	}
	if !routed {
		t.Errorf("the recall-only refusal of document_cap was not emitted for the architect; it printed:\n%s", &tc.out)
	}
	if st.Outcome != nil || len(st.Stops) != 0 || len(st.FailureStops) != 0 {
		t.Errorf("the recall-only input refusal left outcome %+v, stops %+v and failure stops %v, want no stop counted",
			st.Outcome, st.Stops, st.FailureStops)
	}
	for outcome, stop := range map[string]string{"recall-setup-stop": "pass_index:search_items(project_key,kind,issue_key)", "recall-graphs-stop": "graphs"} {
		tc, err = recallOnly(map[string][]string{"recall/prepared": {outcome}})
		proof, perr = readRecallOnlyProof(filepath.Join(tc.state, campaignDryRunCheckFile))
		if err == nil || perr != nil || proof.Failure != "" || proof.SetupStop != stop {
			t.Errorf("the recall part's dry run whose check stopped at setup ended with %v and left the record %+v (%v), want no pass, no failure and its setup stop %s recorded", err, proof, perr, stop)
		}
		if rc := tc.stateNow().Dumps[0].Copies[0].Recall; rc.Passed != nil || rc.Held != "" || rc.File != "" {
			t.Errorf("the check that stopped at setup (%s) left the copy's check %+v, want no pass, no miss and no hold", stop, rc)
		}
		if !strings.Contains(tc.out.String(), "stopped at setup, not ready ("+stop+"): neither a pass nor a failure") || strings.Contains(tc.out.String(), "pass indexes") {
			t.Errorf("the check that stopped at setup (%s) was not posted by what was not ready alone; it printed:\n%s", stop, &tc.out)
		}
	}
}

// A new server commit whose check version takes an input no dry run passed waits for that version's
// dry run, as a named fix with a new input does: no check runs, with no fall back to the version
// before it, and the first run of each copy to end its step 2 goes on and keeps its instance for the
// check. Once the recall part's dry run passed, the check runs there, given the new input.
func TestCampaignHoldsANewServerCommitsHostsWhileItsNewInputWaitsForItsDryRun(t *testing.T) {
	t.Parallel()
	tc := newTestCampaign(t, map[string][]string{"recall/prepared": {"recall-miss"}})
	if err := tc.run(tc.start...); !testStoppedOnAMiss(err, tc.stateNow()) {
		t.Fatalf("the campaign ended with %v, want it stopped on dump 1's miss; it printed:\n%s", err, &tc.out)
	}
	const head = "fedcba9876543210fedcba9876543210fedcba98"
	tc.tools.depths[head] = 4000
	snapshot := tc.clock.now().Truncate(time.Second)
	err := tc.run("-state", tc.state, "-resume", "-dump-bucket", "example-dumps", "-dump-prefix", "dumps/"+snapshot.Format(time.RFC3339)+"/",
		"-dump-snapshot", snapshot.Format(time.RFC3339), "-title-check-accept", testTitleColumns, "-server-commit", head, "-base-commit", testBaseCommit, "-dispatch-image", "example.invalid/envoy-next"+testDigest,
		"-recall-value", "window_rows=500")
	st := tc.stateNow()
	v := st.RecallVersions[len(st.RecallVersions)-1]
	var exit exitStatusError
	if !errors.As(err, &exit) || exit.status != campaignExitWaits || len(st.Dumps) != 2 || !slices.Equal(v.Unproven, []string{"window_rows"}) {
		t.Fatalf("the new server commit with a new input ended with %v, dumps %d and the version %+v, want it waiting for the version's dry run; it printed:\n%s", err, len(st.Dumps), v, &tc.out)
	}
	hosts := map[string]string{}
	for _, cp := range st.Dumps[1].Copies {
		rc := cp.Recall
		if rc == nil || len(rc.Attempts) != 0 || rc.WaitHost == "" || rc.HostLost != "" ||
			slices.ContainsFunc(st.Jobs, func(j *campaignJob) bool { return j.Role == campaignRoleDelete && j.Host == rc.WaitHost }) {
			t.Fatalf("dump 2's copy %s's check is %+v, want no attempt, a run keeping its instance for it, and its runs not moved", cp.Key, rc)
		}
		hosts[cp.Key] = rc.WaitHost
	}
	err = tc.run("-state", tc.state, "-resume", "-recall-version-dry-run", testRecallOnlyProof(t, v, "", ""))
	st = tc.stateNow()
	for _, cp := range st.Dumps[1].Copies {
		rc := cp.Recall
		if len(rc.Attempts) != 1 || rc.Attempts[0].Host != hosts[cp.Key] || rc.Attempts[0].Version != v.Hash ||
			!slices.Contains(checkArgs(tc.cluster.jobs[rc.Attempts[0].Job].args, "--check-env"), "CB_RECALL_WINDOW_ROWS=500") || rc.Passed == nil || !*rc.Passed {
			t.Errorf("dump 2's copy %s's check after the dry run is %+v, want one attempt at %s on its kept host %s, given window_rows=500, passed", cp.Key, rc, v.Hash, hosts[cp.Key])
		}
	}
	if err != nil || st.Outcome == nil || st.Outcome.Named == "" {
		t.Errorf("the campaign after the version's dry run ended with %v and the outcome %+v, want a named shape; it printed:\n%s", err, st.Outcome, &tc.out)
	}
}
