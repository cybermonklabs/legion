package mergebot_test

import (
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// A landing whose proof fails tests its group once: the same heads wait the cooldown of a stalled
// staging, longer after each such end, and a new head waits for nothing. A group whose run failed
// only for a failure that no member can have caused lands (spec R5), so its landing's proof fails
// only where the CI gate check at attempt 1 of its run did not end with failure, or where another
// required check did not pass: here, pr-title failed.
func TestALandingWithoutItsProofPausesItsGroup(t *testing.T) {
	missing := func() ([]mergewindow.CheckRun, []mergewindow.CommitStatus) {
		runs, statuses := passedStagingCommit()
		return slices.DeleteFunc(runs, func(run mergewindow.CheckRun) bool { return run.Name == "pr-title" }), statuses
	}
	failed := func() ([]mergewindow.CheckRun, []mergewindow.CommitStatus) {
		runs, statuses := passedStagingCommit()
		runs[0].Conclusion, runs[0].Failed = "failure", true
		runs[1].Conclusion, runs[1].Failed = "failure", true
		return runs, statuses
	}
	for _, row := range []struct {
		name   string
		red    bool
		late   bool
		checks func() ([]mergewindow.CheckRun, []mergewindow.CommitStatus)
	}{
		{name: "a_required_check_that_never_comes", checks: missing},
		{name: "a_failure_no_member_caused_beside_another_failed_required_check", red: true, checks: failed},
		{name: "a_rollback_that_a_later_step_ends", late: true, checks: missing},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newStagingRig(t)
			g := wireLandingGitHub(r)
			r.b.Modes[stagingRepo] = mergebot.ModeLand
			r.b.NewStagingTester = mergebot.TesterGitHub
			if row.red {
				for run := int64(100); run <= 1000; run += 100 {
					r.g.jobs[run] = redStagingJobs()
					r.g.failures[run] = mergebot.RunFailures{Jobs: failureEntries(failedTargets(t, true, zTest))}
				}
			}
			runs, statuses := row.checks()
			g.stagingChecks = map[string][]mergewindow.CheckRun{"sha": runs}
			g.stagingStatuses = map[string][]mergewindow.CommitStatus{"sha": statuses}
			steps := func(want int) mergebot.Staging {
				t.Helper()
				for range 8 {
					r.step(t)
				}
				all := r.all(t)
				if len(all) != want || len(g.merges()) != 0 {
					for _, s := range all {
						t.Logf("staging ended %q: %s", s.Verdict, landingFailureOf(t, r, s.ID))
					}
					t.Fatalf("after 8 steps the bot tested the group %d times and merged %v; want %d tests and no merge", len(all), g.merges(), want)
				}
				return all[len(all)-1]
			}
			pause := func(s mergebot.Staging, minutes float64) {
				t.Helper()
				cooldowns, err := r.s.StagingMemberCooldowns(t.Context(), stagingRepo, s.Members)
				if err != nil || s.Verdict != mergebot.StagingStalled || len(cooldowns) != len(s.Members) {
					t.Fatalf("staging ended %q, cooldowns %+v, %v; want a stalled staging and a pause of each member", s.Verdict, cooldowns, err)
				}
				for number, cooldown := range cooldowns {
					if !cooldown.Active || cooldown.Until.Sub(s.EndedAt).Minutes() != minutes {
						t.Fatalf("#%d waits %+v; want a pause of %v minutes", number, cooldown, minutes)
					}
				}
			}
			if row.late {
				g.failPostFor["failure"] = true
				if first := steps(1); !first.EndedAt.IsZero() {
					t.Fatalf("the staging ended %q while GitHub took no failure", first.Verdict)
				}
				g.failPostFor["failure"] = false
			}
			first := steps(1)
			pause(first, 30)
			if _, err := r.p.Exec(t.Context(), `update merge_bot_stagings set ended_at=ended_at-interval '31 minutes'`); err != nil {
				t.Fatal(err)
			}
			pause(steps(2), 60)

			r.group.Members = slices.Clone(r.group.Members)
			r.group.Members[0].Head = "head-1b"
			g.pulls[1].head = "head-1b"
			for i := range r.readiness.Snapshot.PullRequests {
				if pr := &r.readiness.Snapshot.PullRequests[i]; pr.Number == 1 {
					readiness := *pr.GitHubReadiness
					checks := *readiness.HeadChecks
					checks.Commit = "head-1b"
					readiness.Head, readiness.HeadChecks = "head-1b", &checks
					pr.Head, pr.FactsHead, pr.ChecksHead, pr.GitHubReadiness = "head-1b", "head-1b", "head-1b", &readiness
				}
			}
			for i := range r.readiness.Evaluation.Admissions {
				if admission := &r.readiness.Evaluation.Admissions[i]; admission.Number == 1 {
					admission.Head = "head-1b"
				}
			}
			r.recordGroup(t)
			steps(3)
		})
	}
}

func landingFailureOf(t *testing.T, r *stagingRig, id uuid.UUID) string {
	t.Helper()
	failure, err := r.s.LandingFailure(t.Context(), stagingRepo, id)
	if err != nil {
		t.Fatal(err)
	}
	return failure
}
