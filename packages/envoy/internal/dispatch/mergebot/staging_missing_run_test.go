package mergebot_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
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

// A bound run that GitHub deleted, so the run read answers without it and the jobs read fails, is
// lost as the work "start" once 30 minutes have passed after its last good read
// (StagingPush.BuildReadAt), and the third such loss ends the staging.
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
		if _, err := r.p.Exec(t.Context(), `update merge_bot_staging_pushes set sent_at=now()-interval '31 minutes', build_read_at=now()-interval '31 minutes' where staging=$1 and n=$2`, s.ID, n); err != nil {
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

// A run read that fails invents no loss of a bound run, also 31 minutes after its last good read;
// the control: once the read answers without the run, the run is lost as the work "start".
func TestStagingUnreadableRunListingDoesNotInventAStartCancel(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.g.jobs[100] = []mergebot.RunJob{{Name: mergebot.CIOKCheck, Status: "in_progress"}}
	r.step(t)
	s := r.first(t)
	if len(s.Pushes) != 1 || s.Pushes[0].Run != 100 {
		t.Fatalf("the push did not bind its run: %+v", s)
	}
	if _, err := r.p.Exec(t.Context(), `update merge_bot_staging_pushes set sent_at=now()-interval '31 minutes', build_read_at=now()-interval '31 minutes' where staging=$1`, s.ID); err != nil {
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

// A push whose run listing stays unreadable before it binds a run waits while the read fails, and
// ends the staging as stalled StagingStallAfter after it was sent. The control: at 29 minutes the
// same failing read ends and cancels nothing.
func TestStagingUnboundPushStallsWhileItsRunListingStaysUnreadable(t *testing.T) {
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
		age   string
		stall bool
	}{{"29 minutes", false}, {"31 minutes", true}} {
		if _, err := r.p.Exec(t.Context(), `update merge_bot_staging_pushes set sent_at=now()-$2::interval where staging=$1`, s.ID, row.age); err != nil {
			t.Fatal(err)
		}
		r.step(t)
		got := r.first(t)
		if row.stall && got.Verdict != mergebot.StagingStalled {
			t.Fatalf("an unbound push whose run listing stayed unreadable %s after its send did not stall: %+v", row.age, got)
		}
		if !row.stall && (got.Verdict != "" || len(got.Cancels) != 0 || len(got.Pushes) != 1) {
			t.Fatalf("an unreadable run listing ended or cancelled the push %s after its send: %+v", row.age, got)
		}
	}
}
