package mergebot_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// The checks of newStagingRig's default list (botRequired less merge-bot, cutOverRules): ci-ok
// and pr-title from GitHub Actions alone, and review-status from any App or as a status.
var defaultStagingList = []string{mergebot.CIOKCheck, "pr-title", "review-status"}

const otherCheckApp int64 = 99

func check(id int64, name string, app int64, conclusion string) mergebot.StagingCheck {
	status := "completed"
	if conclusion == "" {
		status = "in_progress"
	}
	return mergebot.StagingCheck{ID: id, Name: name, App: app, Status: status, Conclusion: conclusion}
}

// atStagingCommit puts checks and statuses at the rig's staging commit "sha", which its stand-in
// GitHub answers in place of the checks its jobs make.
func (r *stagingRig) atStagingCommit(checks []mergebot.StagingCheck, statuses ...mergewindow.CommitStatus) {
	r.g.mu.Lock()
	defer r.g.mu.Unlock()
	r.g.checks = map[string][]mergebot.StagingCheck{"sha": checks}
	r.g.statuses = map[string][]mergewindow.CommitStatus{"sha": statuses}
}

// passingChecks is every check of the default list passed, the status review-status's.
func passingChecks() []mergebot.StagingCheck {
	return []mergebot.StagingCheck{check(1, mergebot.CIOKCheck, actionsApp, "success"), check(2, "pr-title", actionsApp, "success")}
}

var verdictStatus = mergewindow.CommitStatus{Context: "review-status", State: "success"}

// requireChecks makes the rules of the rig's snapshot require names beside its own, each passed
// at every member's head.
func (r *stagingRig) requireChecks(names ...string) {
	s := &r.readiness.Snapshot
	s.RequiredChecks = append(slices.Clone(s.RequiredChecks), names...)
	for i := range s.PullRequests {
		pr := &s.PullRequests[i]
		pr.PassedChecks = append(slices.Clone(pr.PassedChecks), names...)
		pr.SuccessfulChecks = append(slices.Clone(pr.SuccessfulChecks), names...)
	}
}

func (r *stagingRig) steps(t *testing.T, n int) mergebot.Staging {
	t.Helper()
	for range n {
		r.step(t)
	}
	return r.first(t)
}

// ageCompletion puts the completion of each completed push of s by minutes into the past, as the
// wait for a check that does not end lets time pass.
func (r *stagingRig) ageCompletion(t *testing.T, s mergebot.Staging, minutes int) {
	t.Helper()
	if _, err := r.p.Exec(t.Context(), `update merge_bot_staging_pushes set completed_at=completed_at-make_interval(mins => $2)
		where staging=$1 and completed_at is not null`, s.ID, minutes); err != nil {
		t.Fatal(err)
	}
}

func requirePassed(t *testing.T, s mergebot.Staging) {
	t.Helper()
	if s.Verdict != mergebot.StagingPassed || len(s.Pushes) != 1 {
		t.Fatalf("staging = %+v; want a pass on its first run", s)
	}
}

func requireWaits(t *testing.T, s mergebot.Staging) {
	t.Helper()
	if s.Verdict != "" || !s.EndedAt.IsZero() || len(s.Pushes) != 1 || s.Pushes[0].CompletedAt.IsZero() {
		t.Fatalf("staging = %+v; want a staging whose completed run waits for a check, with no verdict and no new run", s)
	}
}

// requireNoResult is a staging whose first run had no result: the bot tested the same commit again
// (PushOutsideCancel), and a staging whose runs all have no result ends as cancelled three times,
// never red or passed.
func requireNoResult(t *testing.T, s mergebot.Staging) {
	t.Helper()
	if s.Verdict != "" && s.Verdict != mergebot.StagingCancelledThrice || len(s.Pushes) < 2 ||
		s.Pushes[0].CancelReason != mergebot.PushOutsideCancel || s.Pushes[1].Reason != mergebot.PushOutsideCancel {
		t.Fatalf("staging = %+v; want the same commit tested again as a run with no result, and no verdict but cancelled three times", s)
	}
}

func requireRed(t *testing.T, s mergebot.Staging) {
	t.Helper()
	if s.Verdict == "" || s.Verdict == mergebot.StagingPassed || s.Verdict == mergebot.StagingCancelledThrice || len(s.Pushes) != 1 {
		t.Fatalf("staging = %+v; want the group failed on its first run", s)
	}
}

// failedTargetsReads records each run and attempt whose failed tests the bot read.
type failedTargetsReads struct {
	*stagingReads
	mu   sync.Mutex
	read []mergebot.GroupRun
}

func (g *failedTargetsReads) FailedTargets(ctx context.Context, repo string, run mergebot.GroupRun) (mergebot.RunFailures, error) {
	g.mu.Lock()
	g.read = append(g.read, mergebot.GroupRun{ID: run.ID, Attempt: run.Attempt})
	g.mu.Unlock()
	return g.stagingReads.FailedTargets(ctx, repo, run)
}

// TestMergeBotTestBranchChecks is c-branch-checks (spec R21): a GitHub-tested staging passes when
// each check of its list passed at the staging commit, found by name and App, and at least one
// ended with success. It fails when one failed, a cancelled, stale or startup_failure check is no
// result, and a missing or running check makes it wait. A list that cannot be read or is empty
// starts no group, and a build-service staging reads no check.
func TestMergeBotTestBranchChecks(t *testing.T) {
	t.Run("default_list_from_rulesets", func(t *testing.T) {
		r := newStagingRig(t)
		requirePassed(t, r.steps(t, 4))
		asked, _ := r.g.asked()
		if len(asked) == 0 || slices.ContainsFunc(asked, func(names []string) bool { return !slices.Equal(names, defaultStagingList) }) {
			t.Fatalf("the bot asked for the checks %v; want each ask the rules' list %v", asked, defaultStagingList)
		}
	})

	t.Run("own_app_checks_left_out", func(t *testing.T) {
		r := newStagingRig(t)
		own := []string{checknames.MergeWindowCheck, checknames.MergeOrderCheck, checknames.DispatchVerificationCheck, checknames.LegionVerificationCheck, checknames.LegionVerdictCheck}
		r.requireChecks(own...)
		requirePassed(t, r.steps(t, 4))
		asked, _ := r.g.asked()
		for _, names := range asked {
			if slices.ContainsFunc(names, func(name string) bool { return name == checknames.MergeBotCheck || slices.Contains(own, name) }) {
				t.Fatalf("the bot asked the staging commit for %v; want no check that Dispatch posts", names)
			}
		}
		if len(asked) == 0 {
			t.Fatal("the bot asked for no check")
		}
	})

	t.Run("deployment_list_replaces_default", func(t *testing.T) {
		r := newStagingRig(t)
		r.b.StagingChecks = mergebot.StagingCheckLists{stagingRepo: {"build"}}
		r.atStagingCommit([]mergebot.StagingCheck{check(5, "build", otherCheckApp, "success")})
		requirePassed(t, r.steps(t, 4))
		asked, _ := r.g.asked()
		if len(asked) == 0 || slices.ContainsFunc(asked, func(names []string) bool { return !slices.Equal(names, []string{"build"}) }) {
			t.Fatalf("the bot asked for the checks %v; want the deployment's list [build] alone", asked)
		}
	})

	t.Run("success_neutral_skipped_pass", func(t *testing.T) {
		r := newStagingRig(t)
		r.atStagingCommit([]mergebot.StagingCheck{check(1, mergebot.CIOKCheck, actionsApp, "success"), check(2, "pr-title", actionsApp, "neutral"),
			check(3, "review-status", otherCheckApp, "skipped")})
		requirePassed(t, r.steps(t, 4))
	})

	t.Run("no_success_at_all_is_no_pass", func(t *testing.T) {
		r := newStagingRig(t)
		r.atStagingCommit([]mergebot.StagingCheck{check(1, mergebot.CIOKCheck, actionsApp, "skipped"), check(2, "pr-title", actionsApp, "neutral"),
			check(3, "review-status", otherCheckApp, "neutral")})
		requireNoResult(t, r.steps(t, 4))
	})

	t.Run("cancelled_stale_startup_failure_no_result", func(t *testing.T) {
		for _, conclusion := range []string{"cancelled", "stale", "startup_failure"} {
			t.Run(conclusion, func(t *testing.T) {
				r := newStagingRig(t)
				checks := passingChecks()
				checks[1].Conclusion = conclusion
				r.atStagingCommit(checks, verdictStatus)
				requireNoResult(t, r.steps(t, 4))
			})
		}
	})

	t.Run("other_conclusions_fail", func(t *testing.T) {
		for _, conclusion := range []string{"timed_out", "action_required", "failure"} {
			t.Run(conclusion, func(t *testing.T) {
				r := newStagingRig(t)
				checks := passingChecks()
				checks[1].Conclusion = conclusion
				r.atStagingCommit(checks, verdictStatus)
				requireRed(t, r.steps(t, 4))
			})
		}
		t.Run("failed_status", func(t *testing.T) {
			r := newStagingRig(t)
			r.atStagingCommit(passingChecks(), mergewindow.CommitStatus{Context: "review-status", State: "failure"})
			requireRed(t, r.steps(t, 4))
		})
		t.Run("failed_status_of_a_pinned_check", func(t *testing.T) {
			// The rules take ci-ok from GitHub Actions, whose check passed; a commit status of
			// the same name failed. GitHub requires both to pass, so the group fails.
			r := newStagingRig(t)
			r.atStagingCommit(passingChecks(), verdictStatus, mergewindow.CommitStatus{Context: mergebot.CIOKCheck, State: "failure"})
			requireRed(t, r.steps(t, 4))
		})
	})

	t.Run("summary_check_failed", func(t *testing.T) {
		// Each leg of the run passed (greenStagingJobs); the check that sums them up failed.
		r := newStagingRig(t)
		checks := passingChecks()
		checks[0].Conclusion = "failure"
		r.atStagingCommit(append(checks, check(8, stagingTestLeg, actionsApp, "success")), verdictStatus)
		requireRed(t, r.steps(t, 4))
	})

	t.Run("missing_check_waits", func(t *testing.T) {
		t.Run("until_it_comes", func(t *testing.T) {
			r := newStagingRig(t)
			r.atStagingCommit(passingChecks()[:1], verdictStatus)
			requireWaits(t, r.steps(t, 4))
			r.atStagingCommit(passingChecks(), verdictStatus)
			requirePassed(t, r.steps(t, 2))
		})
		t.Run("both_waits_end_as_no_result", func(t *testing.T) {
			// A check that never comes is waited for twice (CheckWait): the run then has no
			// result, the bot tests the same commit twice more, and after the third run the group
			// ends and its members leave.
			r := newStagingRig(t)
			r.atStagingCommit(passingChecks()[:1], verdictStatus)
			s := r.steps(t, 4)
			requireWaits(t, s)
			r.ageCompletion(t, s, 19)
			requireWaits(t, r.steps(t, 2))
			r.ageCompletion(t, s, 2)
			requireNoResult(t, r.steps(t, 1))
			for run := 2; run <= 3; run++ {
				s = r.steps(t, 4)
				if len(s.Pushes) != run || s.Pushes[run-1].CompletedAt.IsZero() || s.Verdict != "" {
					t.Fatalf("staging = %+v; want run %d of the same commit completed and waiting", s, run)
				}
				r.ageCompletion(t, s, 21)
			}
			s = r.steps(t, 2)
			if s.Verdict != mergebot.StagingCancelledThrice || s.EndedAt.IsZero() || len(s.Pushes) != 3 {
				t.Fatalf("staging = %+v; want the group ended after three runs with no result", s)
			}
		})
	})

	t.Run("running_check_waits", func(t *testing.T) {
		t.Run("a_pending_status_of_a_pinned_check", func(t *testing.T) {
			r := newStagingRig(t)
			r.atStagingCommit(passingChecks(), verdictStatus, mergewindow.CommitStatus{Context: mergebot.CIOKCheck, State: "pending"})
			requireWaits(t, r.steps(t, 4))
		})
		landRig := func(t *testing.T) (*stagingRig, *landingGitHub) {
			r := newStagingRig(t)
			g := wireLandingGitHub(r)
			r.b.Modes[stagingRepo] = mergebot.ModeLand
			r.b.NewStagingTester = mergebot.TesterGitHub
			return r, g
		}
		put := func(g *landingGitHub, checks []mergebot.StagingCheck) {
			g.mu.Lock()
			defer g.mu.Unlock()
			g.stagingChecks = map[string][]mergebot.StagingCheck{"sha": checks}
			g.stagingStatuses = map[string][]mergewindow.CommitStatus{"sha": {verdictStatus}}
		}
		merges := []string{"merge #1 head-1", "merge #2 head-2", "merge #3 head-3", "merge #4 head-4"}
		t.Run("does_not_land_until_it_ends", func(t *testing.T) {
			r, g := landRig(t)
			running := passingChecks()
			running[1] = check(2, "pr-title", actionsApp, "")
			put(g, running)
			r.landSteps(t, g, 6)
			if s := r.first(t); s.Verdict != "" || len(g.merges()) != 0 {
				t.Fatalf("staging = %+v, merges %v; want no verdict and no merge while pr-title runs", s, g.merges())
			}
			put(g, passingChecks())
			r.landSteps(t, g, 6)
			if got := g.merges(); !slices.Equal(got, merges) || !landed(t, r) {
				t.Fatalf("merges = %v, staging %+v; want %v once pr-title ended", got, r.first(t), merges)
			}
		})
		t.Run("a_landing_waits_for_a_rerun_within_both_waits", func(t *testing.T) {
			r, g := landRig(t)
			// The staging passes; then someone runs pr-title again at the staging commit, before the
			// landing reads the checks again: the landing waits for it.
			r.checksAfterThePass(t, g, func() ([]mergebot.StagingCheck, []mergewindow.CommitStatus) {
				rerun, statuses := passedStagingCommit()
				rerun[1] = check(9, "pr-title", actionsApp, "")
				return rerun, statuses
			})
			r.landSteps(t, g, 4)
			if s := r.first(t); s.Verdict != mergebot.StagingPassed || len(g.merges()) != 0 || !s.EndedAt.IsZero() || landingFailure(t, r) != "" {
				t.Fatalf("staging = %+v, merges %v, failure %q; want a passed staging whose landing waits", s, g.merges(), landingFailure(t, r))
			}
			if _, err := r.p.Exec(t.Context(), `update merge_bot_stagings set tested_at=tested_at-interval '21 minutes' where id=$1`, r.first(t).ID); err != nil {
				t.Fatal(err)
			}
			r.landSteps(t, g, 3)
			failure := landingFailure(t, r)
			if len(g.merges()) != 0 || !strings.Contains(failure, "the required check pr-title did not end at the staging commit sha within 20m0s") {
				t.Fatalf("merges %v, landing failure %q; want no merge and a landing that ends after both waits", g.merges(), failure)
			}
		})
		t.Run("a_landing_that_cannot_read_the_checks_ends_after_both_waits", func(t *testing.T) {
			// The staging passes; then GitHub answers each read of the checks at the staging
			// commit with an error. The landing waits, and after both waits from the staging's
			// pass it fails with no merge, as it does for a check that does not end.
			r, g := landRig(t)
			r.checksAfterThePass(t, g, nil)
			g.mu.Lock()
			g.checksErr = func() error {
				if all := r.all(t); len(all) > 0 && all[len(all)-1].Verdict != "" {
					return errors.New("check runs unreadable")
				}
				return nil
			}
			g.mu.Unlock()
			r.landSteps(t, g, 4)
			if s := r.first(t); s.Verdict != mergebot.StagingPassed || len(g.merges()) != 0 || !s.EndedAt.IsZero() || landingFailure(t, r) != "" {
				t.Fatalf("staging = %+v, merges %v, failure %q; want a passed staging whose landing waits", s, g.merges(), landingFailure(t, r))
			}
			if _, err := r.p.Exec(t.Context(), `update merge_bot_stagings set tested_at=tested_at-interval '21 minutes' where id=$1`, r.first(t).ID); err != nil {
				t.Fatal(err)
			}
			r.landSteps(t, g, 3)
			failure := landingFailure(t, r)
			if len(g.merges()) != 0 || !strings.Contains(failure, "could not be read within 20m0s") {
				t.Fatalf("merges %v, landing failure %q; want no merge and a landing that ends after both waits", g.merges(), failure)
			}
		})
	})

	t.Run("other_app_not_counted", func(t *testing.T) {
		t.Run("a_pass_from_another_app_waits", func(t *testing.T) {
			r := newStagingRig(t)
			checks := passingChecks()
			checks[0].App = otherCheckApp
			r.atStagingCommit(checks, verdictStatus)
			requireWaits(t, r.steps(t, 4))
		})
		t.Run("a_failure_from_another_app_is_not_read", func(t *testing.T) {
			r := newStagingRig(t)
			r.atStagingCommit(append(passingChecks(), check(4, mergebot.CIOKCheck, otherCheckApp, "failure")), verdictStatus)
			requirePassed(t, r.steps(t, 4))
		})
	})

	t.Run("job_name_not_read", func(t *testing.T) {
		t.Run("a_passed_job_does_not_pass_its_failed_check", func(t *testing.T) {
			// The run's jobs say ci-ok passed (greenStagingJobs); its check at the commit failed.
			r := newStagingRig(t)
			checks := passingChecks()
			checks[0].Conclusion = "failure"
			r.atStagingCommit(checks, verdictStatus)
			requireRed(t, r.steps(t, 4))
		})
		t.Run("an_extra_failed_job_no_check_lists", func(t *testing.T) {
			// The stand-in's checks are the run's jobs (stagingReads.ChecksAt): a failed report
			// job is a check no list names.
			r := newStagingRig(t)
			r.g.everyRun(append(greenStagingJobs(), mergebot.RunJob{Name: "report", HeadSHA: "sha", Status: "completed", Conclusion: "failure", Steps: 1, FailedSteps: 1}))
			requirePassed(t, r.steps(t, 4))
		})
	})

	startsNoGroup := func(t *testing.T, r *stagingRig, why string) {
		t.Helper()
		for range 3 {
			r.step(t)
		}
		if all := r.all(t); len(all) != 0 || r.builder.calls != 0 {
			t.Fatalf("stagings = %+v, %d builds; want no group started", all, r.builder.calls)
		}
		if !strings.Contains(r.logs.String(), why) {
			t.Fatalf("logs = %s; want the reason no group starts: %s", r.logs.String(), why)
		}
	}
	t.Run("unreadable_list_starts_no_group", func(t *testing.T) {
		// The default list's Apps come from the rules of the default branch: unread, the list
		// cannot be read, and the bot says it starts nothing without those rules.
		r := newStagingRig(t)
		r.readiness.Snapshot.Rules.Read = false
		startsNoGroup(t, r, "the window judged without the rules of the default branch")
	})

	t.Run("empty_list_starts_no_group", func(t *testing.T) {
		r := newStagingRig(t)
		r.readiness.Snapshot.RequiredChecks = []string{checknames.MergeBotCheck, checknames.MergeWindowCheck}
		startsNoGroup(t, r, "the list of checks that must pass at a staging commit is empty")
	})

	t.Run("build_service_list", func(t *testing.T) {
		text, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "..", ".github", "workflows", "ci.yaml"))
		if err != nil {
			t.Fatalf("read the repository's ci.yaml (the test's data names //:workflows): %v", err)
		}
		r := newStagingRig(t)
		tester, finish := mergebot.NewBuildLandingRigForTest(t, r.s, nil, "//pkg:core_test")
		r.b.BuildTester, r.b.NewStagingTester = tester, mergebot.TesterBuild
		r.step(t)
		finish(r.first(t), nil)
		s := r.steps(t, 2)
		if s.Tester != mergebot.TesterBuild || s.Verdict != mergebot.StagingPassed {
			t.Fatalf("staging = %+v; want a build-service staging passed on the full run", s)
		}
		if asked, runs := r.g.asked(); len(asked) != 0 || len(runs) != 0 {
			t.Fatalf("a build-service staging asked GitHub for the checks %v and the runs of %v; want neither", asked, runs)
		}
		r.builder.mu.Lock()
		sent := slices.Clone(r.builder.sent)
		r.builder.mu.Unlock()
		pushed := 0
		for _, request := range sent {
			if !request.Push {
				continue
			}
			pushed++
			starts, err := pushStartsRun(string(text), request.Ref)
			if !strings.HasPrefix(request.Ref, conflicts.BuildStagingRefs) || err != nil || starts {
				t.Fatalf("a build-service staging pushed %s, which starts a run of ci.yaml: %t, %v; want a build-service ref that starts none", request.Ref, starts, err)
			}
		}
		if pushed == 0 {
			t.Fatal("the build-service staging pushed no ref")
		}
	})
}

// For a failing listed check, the bot keeps the Actions run and attempt that made it and reads the
// failed tests of each: two failed checks from two runs keep both, and the bot asks only about
// the failed checks, so an unrelated run at the same commit is kept by neither.
func TestMergeBotKeepsTheRunOfEachFailedCheck(t *testing.T) {
	r := newStagingRig(t)
	reads := &failedTargetsReads{stagingReads: r.g}
	r.b.StagingGitHub = reads
	r.g.attemptFailures = map[int]map[int64]mergebot.RunFailures{2: {300: {}}}
	r.g.actionsRuns = func(ids []int64) []mergebot.GroupRun {
		var runs []mergebot.GroupRun
		for _, id := range ids {
			switch id {
			case 1:
				runs = append(runs, mergebot.GroupRun{ID: 100, Attempt: 1})
			case 2:
				runs = append(runs, mergebot.GroupRun{ID: 300, Attempt: 2})
			}
		}
		return runs
	}
	checks := passingChecks()
	checks[0].Conclusion, checks[1].Conclusion = "failure", "failure"
	r.atStagingCommit(append(checks, check(6, stagingTestLeg, actionsApp, "success")), verdictStatus)
	requireRed(t, r.steps(t, 4))
	_, asked := r.g.asked()
	if len(asked) == 0 || slices.ContainsFunc(asked, func(ids []int64) bool { return !slices.Equal(ids, []int64{1, 2}) }) {
		t.Fatalf("the bot asked for the runs of the check runs %v; want the failed checks 1 and 2 alone", asked)
	}
	reads.mu.Lock()
	read := slices.Clone(reads.read)
	reads.mu.Unlock()
	slices.SortFunc(read, func(a, b mergebot.GroupRun) int { return int(a.ID - b.ID) })
	read = slices.Compact(read)
	if want := []mergebot.GroupRun{{ID: 100, Attempt: 1}, {ID: 300, Attempt: 2}}; !slices.Equal(read, want) {
		t.Fatalf("the bot read the failed tests of %v; want %v", read, want)
	}
}

// The cause of a red staging is read from the failed jobs behind the failed checks of its list, in
// the Actions run and attempt of each (spec R21). Another failed job of the same attempt, which no
// listed check is, names no member: here the listed build failed in a test that no member's change
// reaches, so the group lands, though the unlisted lint's file names a member. Where lint is
// listed too, its file names that member, who leaves. A listed check that sums up the attempt's
// other jobs, as ci-ok does, is no failed job of its own (mergebotgithub.RunFailuresOf), and
// each failed job of the attempt counts.
func TestMergeBotReadsOnlyTheFailedJobsBehindItsListedChecks(t *testing.T) {
	build := failureEntries(failedTargets(t, true, aTest))[0]
	build.CheckRunID, build.Name = 11, "build"
	naming := failureEntries(stagingFile(t, "staging-failed-targets.json"))[0]
	naming.CheckRunID, naming.Name = 12, "lint"
	behindBuild := mergebot.RunFailures{CheckRuns: []int64{11, 12}, Jobs: []mergebot.FailedJob{build, naming}}
	for _, row := range []struct {
		name     string
		list     []string
		failures mergebot.RunFailures
		leaves   bool
	}{
		{name: "an_unlisted_failed_job_names_no_member", list: []string{"build"}, failures: behindBuild},
		{name: "a_listed_failed_job_names_its_member", list: []string{"build", "lint"}, failures: behindBuild, leaves: true},
		{name: "a_summing_check_counts_each_failed_job", list: []string{"build"},
			failures: mergebot.RunFailures{CheckRuns: []int64{11, 12}, Jobs: []mergebot.FailedJob{naming}}, leaves: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newStagingRig(t)
			r.b.StagingChecks = mergebot.StagingCheckLists{stagingRepo: row.list}
			r.atStagingCommit([]mergebot.StagingCheck{check(11, "build", actionsApp, "failure"), check(12, "lint", actionsApp, "failure")})
			r.g.actionsRuns = func([]int64) []mergebot.GroupRun { return []mergebot.GroupRun{{ID: 100, Attempt: 1}} }
			r.g.failures[100] = row.failures
			s := r.steps(t, 4)
			requireRed(t, s)
			if (s.Verdict == mergebot.StagingLeaves) != row.leaves {
				t.Fatalf("staging = %+v; want a member to leave: %t", s, row.leaves)
			}
		})
	}
}

// An open build-service staging, when the deployment sets GitHub's tester in stage mode (as
// agent-infra#27507 does), ends once on its own tester's result, with no landing; the next
// staging uses GitHub's tester.
func TestMergeBotSwitchToTheGitHubTesterEndsTheOpenBuildStaging(t *testing.T) {
	r := newStagingRig(t)
	g := wireLandingGitHub(r)
	tester, finish := mergebot.NewBuildLandingRigForTest(t, r.s, nil, "//pkg:core_test")
	r.b.BuildTester, r.b.NewStagingTester = tester, mergebot.TesterBuild
	r.step(t)
	first := r.first(t)
	if first.Tester != mergebot.TesterBuild {
		t.Fatalf("staging = %+v; want a build-service staging", first)
	}
	r.b.NewStagingTester = mergebot.TesterGitHub
	finish(first, nil)
	r.landSteps(t, g, 3)
	ended := r.first(t)
	if ended.Tester != mergebot.TesterBuild || ended.Verdict != mergebot.StagingPassed || ended.EndedAt.IsZero() || len(g.merges()) != 0 {
		t.Fatalf("staging = %+v, merges %v; want the build-service staging ended once on its pass with no landing", ended, g.merges())
	}
	// The same group, unchanged, starts again on GitHub's tester: the last staging's tester differs.
	r.landSteps(t, g, 3)
	all := r.all(t)
	if len(all) != 2 || all[1].Tester != mergebot.TesterGitHub || all[0].Verdict != ended.Verdict || !all[0].EndedAt.Equal(ended.EndedAt) {
		t.Fatalf("stagings = %+v; want the first unchanged and the next on GitHub's tester", all)
	}
}
