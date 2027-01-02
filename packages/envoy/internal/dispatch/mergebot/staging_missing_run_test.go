package mergebot_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

type deletedStagingRun struct{ *stagingReads }

func (deletedStagingRun) RunJobs(context.Context, string, int64) ([]mergebot.RunJob, error) {
	return nil, errors.New("recorded run was deleted")
}

type unreadableRunListing struct {
	mergebot.StagingReads
	listingErr error
}

func (d *unreadableRunListing) EventRuns(ctx context.Context, repo, sha, event, ref string) ([]mergebot.StagingRun, error) {
	if d.listingErr != nil {
		return nil, d.listingErr
	}
	return d.StagingReads.EventRuns(ctx, repo, sha, event, ref)
}

func (d *unreadableRunListing) EventRun(ctx context.Context, repo, sha, event string, run int64) ([]mergebot.StagingRun, error) {
	if d.listingErr != nil {
		return nil, d.listingErr
	}
	return d.StagingReads.EventRun(ctx, repo, sha, event, run)
}

func TestStagingMissingRecordedRunUsesStartCancelBoundAndCooldown(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.b.StagingGitHub = deletedStagingRun{r.g}
	r.g.everyRun([]mergebot.RunJob{{Name: mergebot.CIOKCheck, Status: "in_progress"}})
	for n := 1; n <= 3; n++ {
		r.g.noRuns = false
		r.step(t)
		s := r.first(t)
		if got := s.Pushes[n-1]; got.Run != int64(n*100) {
			t.Fatalf("push %d did not bind its run: %+v", n, got)
		}
		r.g.noRuns = true
		r.step(t)
		if got := r.first(t); got.Cancels["start"] != n-1 {
			t.Fatalf("missing run cancelled before its grace: %+v", got)
		}
		if _, err := r.p.Exec(t.Context(), `update merge_bot_staging_pushes set sent_at=now()-interval '11 minutes' where staging=$1 and n=$2`, s.ID, n); err != nil {
			t.Fatal(err)
		}
		r.step(t)
		got := r.first(t)
		if got.Cancels["start"] != n || len(got.Pushes) != min(n+1, 3) {
			t.Fatalf("deleted recorded run did not take bounded start recovery at push %d: %+v", n, got)
		}
		if n < 3 {
			push := got.Pushes[n]
			if push.Reason != mergebot.PushOutsideCancel || push.SentAt.IsZero() || push.Ref != fmt.Sprintf("automation/merge-bot/%s/%d", s.ID, n+1) {
				t.Fatalf("missing run restart not sent on its next ref: %+v", push)
			}
		}
	}
	s := r.first(t)
	if s.Verdict != mergebot.StagingCancelledThrice {
		t.Fatalf("deleted runs never ended: %+v", s)
	}
	left := recoveryLeft(t, r)
	if len(left) != 4 {
		t.Fatalf("third deleted run has %d departures, want four", len(left))
	}
	for _, row := range left {
		if row.Reason != mergebot.LeftCancelledThrice || row.Test != "start" || row.Run != 300 {
			t.Fatalf("deleted-run cause lost its selected identity: %+v", row)
		}
	}
	requireDeparturesName(t, r, map[int][]int{1: {}, 2: {}, 3: {}, 4: {}})
	for range 3 {
		r.step(t)
	}
	if all := r.all(t); len(all) != 1 {
		t.Fatalf("deleted run bypassed cooldown: %+v", all)
	}
}

func TestStagingUnreadableRunListingDoesNotInventAStartCancel(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.g.jobs[100] = []mergebot.RunJob{{Name: mergebot.CIOKCheck, Status: "in_progress"}}
	r.step(t)
	s := r.first(t)
	if len(s.Pushes) != 1 || s.Pushes[0].Run != 100 {
		t.Fatalf("the push did not bind its run: %+v", s)
	}
	if _, err := r.p.Exec(t.Context(), `update merge_bot_staging_pushes set sent_at=now()-interval '11 minutes' where staging=$1`, s.ID); err != nil {
		t.Fatal(err)
	}
	r.g.noRuns = true
	d := &unreadableRunListing{StagingReads: r.g, listingErr: errors.New("listing unavailable")}
	r.b.StagingGitHub = d
	r.step(t)
	if got := r.first(t); len(got.Cancels) != 0 || len(got.Pushes) != 1 || got.Verdict != "" {
		t.Fatalf("unreadable listing invented a disappearance: %+v", got)
	}
	d.listingErr = nil
	r.step(t)
	if got := r.first(t); got.Cancels["start"] != 1 || len(got.Pushes) != 2 {
		t.Fatalf("readable disappearance control did not recover: %+v", got)
	}
}

// runListingNotFound is GitHub's answer where the repository has no ci.yaml to list the runs of.
var runListingNotFound = errors.New("GET /repos/acme/widgets/actions/workflows/ci.yaml/runs: 404 Not Found")

// The checks of a staging's list at its commit decide it where the bot cannot see its push run
// (spec R21): GitHub cannot list the runs, or lists none. Checks that all passed pass it with no
// run. A check that failed fails it, on a later push too: that push's checks leave out the earlier
// push's (pushChecks), so only the push's own failure decides it.
func TestStagingChecksDecideWithoutItsPushRun(t *testing.T) {
	t.Parallel()
	t.Run("passed_checks_pass_an_unlisted_run", func(t *testing.T) {
		t.Parallel()
		r := newStagingRig(t)
		r.b.StagingGitHub = &unreadableRunListing{StagingReads: r.g, listingErr: runListingNotFound}
		r.atStagingCommit(passingChecks(), verdictStatus)
		if s := r.steps(t, 4); s.Verdict != mergebot.StagingPassed || len(s.Pushes) != 1 || s.Pushes[0].Run != 0 {
			t.Fatalf("staging = %+v; want a pass on the checks of its list with no run bound", s)
		}
	})
	t.Run("passed_checks_pass_with_no_run_listed", func(t *testing.T) {
		t.Parallel()
		r := newStagingRig(t)
		r.g.noRuns = true
		r.atStagingCommit(passingChecks(), verdictStatus)
		if s := r.steps(t, 4); s.Verdict != mergebot.StagingPassed || len(s.Pushes) != 1 || s.Pushes[0].Run != 0 {
			t.Fatalf("staging = %+v; want a pass on the checks of its list with no run listed", s)
		}
	})
	t.Run("a_failed_check_on_the_first_push_fails", func(t *testing.T) {
		t.Parallel()
		r := newStagingRig(t)
		r.b.StagingGitHub = &unreadableRunListing{StagingReads: r.g, listingErr: runListingNotFound}
		checks := passingChecks()
		checks[0].Conclusion = "failure"
		r.atStagingCommit(checks, verdictStatus)
		requireRed(t, r.steps(t, 4))
	})
	t.Run("a_later_push_does_not_read_an_earlier_pushs_end", func(t *testing.T) {
		// ci-ok was cancelled at the commit, in the check suite of the first push's run (100): the
		// first push has no result, and the second push, of the same commit, finds that cancelled
		// check there still. It is not the second push's, which waits for its own.
		t.Parallel()
		r := newStagingRig(t)
		r.b.StagingGitHub = &unreadableRunListing{StagingReads: r.g, listingErr: runListingNotFound}
		checks := passingChecks()
		checks[0].Conclusion, checks[0].Suite = "cancelled", 100
		r.atStagingCommit(checks, verdictStatus)
		if s := r.steps(t, 4); s.Verdict != "" || len(s.Pushes) != 2 || s.Pushes[1].Reason != mergebot.PushOutsideCancel || s.Cancels[mergebot.CIOKCheck] != 1 {
			t.Fatalf("staging = %+v; want the first push with no result, and the second push waiting, not ended on the first push's cancelled check", s)
		}
		r.atStagingCommit(passingChecks(), verdictStatus)
		if s := r.steps(t, 2); s.Verdict != mergebot.StagingPassed || len(s.Pushes) != 2 {
			t.Fatalf("staging = %+v; want the second push passed once its checks passed", s)
		}
	})
	t.Run("a_later_push_fails_on_its_own_failed_status", func(t *testing.T) {
		// The first push has no result, as above. The second push's own status fails, set after
		// that push was intended: it fails the group as on a first push, and the commit is not
		// tested a third time.
		t.Parallel()
		r := newStagingRig(t)
		r.b.StagingGitHub = &unreadableRunListing{StagingReads: r.g, listingErr: runListingNotFound}
		checks := passingChecks()
		checks[0].Conclusion, checks[0].Suite = "cancelled", 100
		r.atStagingCommit(checks, verdictStatus)
		if s := r.steps(t, 4); s.Verdict != "" || len(s.Pushes) != 2 {
			t.Fatalf("control: staging = %+v; want the first push with no result, and a second push", s)
		}
		r.atStagingCommit(passingChecks(), mergewindow.CommitStatus{Context: verdictStatus.Context, State: "failure", At: time.Now().Add(time.Minute)})
		if s := r.steps(t, 2); s.Verdict == "" || s.Verdict == mergebot.StagingPassed || s.Verdict == mergebot.StagingCancelledThrice || len(s.Pushes) != 2 {
			t.Fatalf("staging = %+v; want the group failed on its second push's own failed status", s)
		}
	})
}

// A push whose runs GitHub cannot list, and whose listed checks have not all passed, waits for the
// start grace (StagingRunGrace) and both waits for a check (CheckWait) from its push. Then the
// run has no result, and the bot tests the same commit again, naming the check it waited for.
func TestStagingAnUnlistedRunHasNoResultAfterBothWaits(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.b.StagingGitHub = &unreadableRunListing{StagingReads: r.g, listingErr: runListingNotFound}
	r.atStagingCommit(passingChecks()[:1], verdictStatus)
	s := r.steps(t, 4)
	if s.Verdict != "" || len(s.Pushes) != 1 || len(s.Cancels) != 0 || s.Pushes[0].SentAt.IsZero() {
		t.Fatalf("staging = %+v; want a sent push that waits", s)
	}
	age := func(minutes int) {
		if _, err := r.p.Exec(t.Context(), `update merge_bot_staging_pushes set sent_at=now()-make_interval(mins => $2) where staging=$1`, s.ID, minutes); err != nil {
			t.Fatal(err)
		}
	}
	age(29)
	if got := r.steps(t, 2); got.Verdict != "" || len(got.Pushes) != 1 || len(got.Cancels) != 0 {
		t.Fatalf("staging = %+v; want the push to wait within the grace and both waits", got)
	}
	age(31)
	got := r.steps(t, 1)
	if got.Verdict != "" || len(got.Pushes) != 2 || got.Pushes[1].Reason != mergebot.PushOutsideCancel || got.Cancels["pr-title"] != 1 {
		t.Fatalf("staging = %+v; want no result naming pr-title, and the same commit tested again", got)
	}
}

// A sent push whose listed checks have not ended at its test limit, 6 hours 30 minutes after its
// send, while its run still runs and the bot's reads answer, has no result (spec, what must pass on
// a test branch): the bot tests the same commit again, at most twice, and not before the limit.
// After the third run the group ends as cancelled three times, and no staging ends as stalled.
func TestStagingASentPushWithNoCompletionHasNoResultAtItsLimit(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.g.everyRun([]mergebot.RunJob{{Name: mergebot.CIOKCheck, HeadSHA: "sha", Status: "in_progress"}})
	age := func(s mergebot.Staging, n int, interval string) {
		if _, err := r.p.Exec(t.Context(), `update merge_bot_staging_pushes set sent_at=now()-$3::interval where staging=$1 and n=$2`, s.ID, n, interval); err != nil {
			t.Fatal(err)
		}
	}
	for n := 1; n <= 3; n++ {
		s := r.steps(t, 4)
		if len(s.Pushes) != n || s.Pushes[n-1].Run != int64(n*100) || !s.Pushes[n-1].CompletedAt.IsZero() || s.Verdict != "" {
			t.Fatalf("staging = %+v; want push %d with its bound run that runs", s, n)
		}
		age(s, n, "6 hours 29 minutes")
		if got := r.steps(t, 1); got.Verdict != "" || len(got.Pushes) != n {
			t.Fatalf("staging = %+v; want push %d still waited for before its limit", got, n)
		}
		age(s, n, "6 hours 31 minutes")
		got := r.steps(t, 1)
		if got.Cancels[mergebot.CIOKCheck] != n || got.Verdict == mergebot.StagingStalled {
			t.Fatalf("staging = %+v; want push %d with no result at its limit, naming %s", got, n, mergebot.CIOKCheck)
		}
		if n < 3 && (got.Verdict != "" || len(got.Pushes) != n+1 || got.Pushes[n].Reason != mergebot.PushOutsideCancel) {
			t.Fatalf("staging = %+v; want the same commit tested again after push %d", got, n)
		}
	}
	s := r.first(t)
	if s.Verdict != mergebot.StagingCancelledThrice || s.EndedAt.IsZero() || len(s.Pushes) != 3 {
		t.Fatalf("staging = %+v; want the group ended as cancelled three times after its third run", s)
	}
	for _, row := range recoveryLeft(t, r) {
		if row.Reason != mergebot.LeftCancelledThrice || row.Test != mergebot.CIOKCheck || row.Run != 300 {
			t.Fatalf("departure = %+v; want each member left as cancelled three times on %s in run 300", row, mergebot.CIOKCheck)
		}
	}
}

// A push whose run listing stays unreadable before it binds a run waits while the read fails. It
// does not stall StagingStallAfter after its send: the start grace and both waits for a check end
// first (spec R21), and then the run has no result, so the bot tests the same commit again. The
// unbound stall comes StagingStallAfter past the start grace. The control: at 29 minutes the same
// failing read ends and cancels nothing.
func TestStagingUnboundPushWithAnUnreadableListingHasNoResultBeforeItStalls(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.g.noRuns = true
	r.step(t)
	s := r.first(t)
	if len(s.Pushes) != 1 || s.Pushes[0].SentAt.IsZero() || s.Pushes[0].Run != 0 {
		t.Fatalf("the push was not sent unbound: %+v", s)
	}
	r.b.StagingGitHub = &unreadableRunListing{StagingReads: r.g, listingErr: errors.New("listing unavailable")}
	for _, row := range []struct {
		age      string
		noResult bool
	}{{"29 minutes", false}, {"31 minutes", true}} {
		if _, err := r.p.Exec(t.Context(), `update merge_bot_staging_pushes set sent_at=now()-$2::interval where staging=$1`, s.ID, row.age); err != nil {
			t.Fatal(err)
		}
		r.step(t)
		got := r.first(t)
		if row.noResult && (got.Verdict != "" || len(got.Pushes) != 2 || got.Pushes[1].Reason != mergebot.PushOutsideCancel) {
			t.Fatalf("an unbound push whose run listing stayed unreadable %s after its send ended or stalled, not the same commit tested again: %+v", row.age, got)
		}
		if !row.noResult && (got.Verdict != "" || len(got.Cancels) != 0 || len(got.Pushes) != 1) {
			t.Fatalf("an unreadable run listing ended or cancelled the push %s after its send: %+v", row.age, got)
		}
	}
}

// The same push at the longest check wait a deployment may set (14 minutes, under half of
// StagingStallAfter) waits until the start grace and both waits end, 38 minutes after its send.
// Then the run has no result, and the bot tests the same commit again (spec R21). The unbound
// stall, StagingStallAfter past the start grace, comes after that. A stall 30 minutes after the
// send ends the staging at 31 minutes, and the commit is never tested again.
func TestStagingUnboundPushAtTheLongestCheckWaitHasNoResultBeforeItStalls(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.b.CheckWait = 14 * time.Minute
	r.g.noRuns = true
	r.step(t)
	s := r.first(t)
	if len(s.Pushes) != 1 || s.Pushes[0].SentAt.IsZero() || s.Pushes[0].Run != 0 {
		t.Fatalf("the push was not sent unbound: %+v", s)
	}
	r.b.StagingGitHub = &unreadableRunListing{StagingReads: r.g, listingErr: errors.New("listing unavailable")}
	for _, row := range []struct {
		age      string
		noResult bool
	}{{"31 minutes", false}, {"37 minutes", false}, {"39 minutes", true}} {
		if _, err := r.p.Exec(t.Context(), `update merge_bot_staging_pushes set sent_at=now()-$2::interval where staging=$1`, s.ID, row.age); err != nil {
			t.Fatal(err)
		}
		r.step(t)
		got := r.first(t)
		if row.noResult && (got.Verdict != "" || len(got.Pushes) != 2 || got.Pushes[1].Reason != mergebot.PushOutsideCancel) {
			t.Fatalf("%s after the send: want no result and the same commit tested again, got verdict %q, %d pushes: %+v", row.age, got.Verdict, len(got.Pushes), got)
		}
		if !row.noResult && (got.Verdict != "" || len(got.Cancels) != 0 || len(got.Pushes) != 1) {
			t.Fatalf("%s after the send, before the grace and both 14-minute waits end: want the push still waiting, got verdict %q, %d pushes: %+v", row.age, got.Verdict, len(got.Pushes), got)
		}
	}
}

// A push whose run the bot cannot see, whose listed Actions check failed while the failure's
// evidence cannot be read, waits for the start grace and both waits for a check (CheckWait) from
// its send: then the run has no result, and the bot tests the same commit again, naming the listed
// check that it lost. That holds for a bound run that GitHub no longer lists, which does not wait
// for the test limit, and for a push whose run the listing never named, which does not lose its
// start. A bound run whose listing fails is a started run whose reads fail: it still waits then,
// for its test limit (TestStagingStartedGitHubRunWhoseReadsFailRunsAgainAtItsLimit).
func TestStagingAnUnseenRunWhoseFailureEvidenceCannotBeReadHasNoResultAfterBothWaits(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// bound binds the push's run before the bot loses sight of it; unlisted hides the run from
		// GitHub's listing, where the listing otherwise fails; running leaves pr-title running
		// beside the failed ci-ok. lost is the lost work after both waits, none where it waits.
		bound, unlisted, running bool
		lost                     string
	}{
		{name: "bound_no_longer_listed", bound: true, unlisted: true, running: true, lost: "pr-title"},
		{name: "unbound_listing_refused", lost: mergebot.CIOKCheck},
		{name: "control_bound_listing_refused_waits", bound: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newStagingRig(t)
			holdRecoveryPushes(r)
			r.g.jobs[100] = []mergebot.RunJob{{CheckRunID: 100001, Name: mergebot.CIOKCheck, HeadSHA: "sha", Status: "completed", Conclusion: "failure", Steps: 1, FailedSteps: 1},
				{Name: "report", HeadSHA: "sha", Status: "in_progress"}}
			title := "success"
			if row.running {
				title = ""
			}
			r.atStagingCommit([]mergebot.StagingCheck{check(100001, mergebot.CIOKCheck, actionsApp, "failure"), check(2, "pr-title", actionsApp, title)}, verdictStatus)
			refused := actionsRunsRefused{StagingReads: r.g}
			unseen := &unreadableRunListing{StagingReads: refused, listingErr: errors.New("listing unavailable")}
			r.b.StagingGitHub = unseen
			if row.bound {
				r.b.StagingGitHub = refused
			}
			s := r.steps(t, 2)
			if s.Verdict != "" || len(s.Pushes) != 1 || (s.Pushes[0].Run == 100) != row.bound {
				t.Fatalf("staging = %+v; want one push, its run bound: %t, that waits for the failure's evidence", s, row.bound)
			}
			switch {
			case row.unlisted:
				r.g.mu.Lock()
				r.g.noRuns = true
				r.g.mu.Unlock()
			case row.bound:
				r.b.StagingGitHub = unseen
			}
			sentAgo(t, r, s, 29)
			if s = r.steps(t, 1); s.Verdict != "" || len(s.Pushes) != 1 || len(s.Cancels) != 0 {
				t.Fatalf("staging = %+v; want the push to wait within the start grace and both waits", s)
			}
			sentAgo(t, r, s, 31)
			s = r.steps(t, 1)
			if row.lost == "" {
				if s.Verdict != "" || len(s.Pushes) != 1 || len(s.Cancels) != 0 {
					t.Fatalf("staging = %+v; want the bound run whose listing fails to wait for its test limit", s)
				}
				return
			}
			if s.Verdict != "" || len(s.Pushes) != 2 || s.Pushes[1].Reason != mergebot.PushOutsideCancel || s.Cancels[row.lost] != 1 {
				t.Fatalf("staging = %+v; want no result naming %s after the start grace and both waits, and the same commit tested again", s, row.lost)
			}
		})
	}
}

// A failed status is a failure that no evidence of an Actions run clears (spec R3, R21). Where the
// bot cannot see the push's run and cannot read the Actions runs behind the other failed check,
// the status fails the group once the start grace and both waits for a check end, as where the
// bot sees the run and both waits from its completion end. The commit is not tested again, also
// not at the start grace, as where the push's run never started.
func TestStagingAFailedStatusFailsAnUnseenRunWhoseEvidenceCannotBeRead(t *testing.T) {
	t.Parallel()
	for _, unlisted := range []bool{false, true} {
		t.Run(map[bool]string{false: "listing_refused", true: "no_run_listed"}[unlisted], func(t *testing.T) {
			t.Parallel()
			r := newStagingRig(t)
			holdRecoveryPushes(r)
			r.atStagingCommit([]mergebot.StagingCheck{check(100001, mergebot.CIOKCheck, actionsApp, "failure"), check(2, "pr-title", actionsApp, "success")},
				mergewindow.CommitStatus{Context: verdictStatus.Context, State: "failure"})
			refused := actionsRunsRefused{StagingReads: r.g}
			r.b.StagingGitHub = &unreadableRunListing{StagingReads: refused, listingErr: errors.New("listing unavailable")}
			if unlisted {
				r.g.noRuns = true
				r.b.StagingGitHub = refused
			}
			s := r.steps(t, 2)
			if s.Verdict != "" || len(s.Pushes) != 1 || s.Pushes[0].Run != 0 {
				t.Fatalf("staging = %+v; want one unbound push that waits for the failure's evidence", s)
			}
			sentAgo(t, r, s, 11)
			if s = r.steps(t, 1); s.Verdict != "" || len(s.Pushes) != 1 || len(s.Cancels) != 0 {
				t.Fatalf("staging = %+v; want the push to wait past the start grace, and the commit not tested again", s)
			}
			sentAgo(t, r, s, 31)
			requireRed(t, r.steps(t, 1))
		})
	}
}
