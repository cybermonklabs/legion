package mergebot_test

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

type missingStagingRun struct {
	*stagingReads
	listingErr error
}

func (g *missingStagingRun) StagingRuns(ctx context.Context, repo, sha string) ([]mergebot.StagingRun, error) {
	if g.listingErr != nil {
		return nil, g.listingErr
	}
	return g.stagingReads.StagingRuns(ctx, repo, sha)
}

func (*missingStagingRun) RunJobs(context.Context, string, int64) ([]mergebot.RunJob, error) {
	return nil, errors.New("recorded run was deleted")
}

func TestStagingMissingRecordedRunUsesStartCancelBoundAndCooldown(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.g.noRuns = true
	r.b.StagingGitHub = &missingStagingRun{stagingReads: r.g}
	r.step(t)
	for n := 1; n <= 3; n++ {
		s := r.first(t)
		run := int64(n * 101)
		if ok, err := r.s.RecordStagingRun(t.Context(), stagingRepo, s.ID, n, run); err != nil || !ok {
			t.Fatalf("record run: %v %v", ok, err)
		}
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
		if row.Reason != mergebot.LeftCancelledThrice || row.Test != "start" || row.Run != 303 {
			t.Fatalf("deleted-run cause lost its selected identity: %+v", row)
		}
	}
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
	r.g.noRuns = true
	r.step(t)
	s := r.first(t)
	if ok, err := r.s.RecordStagingRun(t.Context(), stagingRepo, s.ID, 1, 101); err != nil || !ok {
		t.Fatal(ok, err)
	}
	if _, err := r.p.Exec(t.Context(), `update merge_bot_staging_pushes set sent_at=now()-interval '11 minutes' where staging=$1`, s.ID); err != nil {
		t.Fatal(err)
	}
	g := &missingStagingRun{stagingReads: r.g, listingErr: errors.New("listing unavailable")}
	r.b.StagingGitHub = g
	r.step(t)
	if got := r.first(t); len(got.Cancels) != 0 || len(got.Pushes) != 1 || got.Verdict != "" {
		t.Fatalf("unreadable listing invented a disappearance: %+v", got)
	}
	g.listingErr = nil
	r.step(t)
	if got := r.first(t); got.Cancels["start"] != 1 || len(got.Pushes) != 2 {
		t.Fatalf("readable disappearance control did not recover: %+v", got)
	}
}
