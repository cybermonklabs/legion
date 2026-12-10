package mergebot_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

type refusingStagingWork struct {
	mergebot.StagingBuilder
	err       error
	refSuffix string
}

func (b refusingStagingWork) Stage(ctx context.Context, req conflicts.StageRequest) (conflicts.StageAnswer, error) {
	if slices.ContainsFunc(req.Members, func(m conflicts.StageMember) bool { return m.Number == 2 }) && (b.refSuffix == "" || strings.HasSuffix(req.Ref, b.refSuffix)) {
		return conflicts.StageAnswer{}, b.err
	}
	return b.StagingBuilder.Stage(ctx, req)
}

func TestStagingTypedStaleStackLeavesOnlyTheNamedMember(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.b.Builder = refusingStagingWork{StagingBuilder: r.builder, err: &conflicts.StaleStackError{Number: 2}}
	r.step(t)
	s := r.first(t)
	left, err := r.s.DayStagingLeft(t.Context(), stagingRepo, s.StartedAt)
	if err != nil || s.Verdict != mergebot.StagingLeaves || len(left) != 1 || left[0].Number != 2 || left[0].Reason != "stale_stack" || left[0].Test != "" {
		t.Fatalf("stale stack was not isolated: %+v %+v %v", s, left, err)
	}
	excluded, err := r.s.ExcludedHeads(t.Context(), stagingRepo, s.Members)
	if err != nil || len(excluded) != 1 || len(excluded[2]) != 1 || excluded[2][0] != "head-2" {
		t.Fatalf("stale stack head was not held: %+v %v", excluded, err)
	}
	r.b.Builder = r.builder
	r.group.Members[1].Head = "rebased-head"
	r.recordGroup(t)
	r.step(t)
	all := r.all(t)
	if len(all) != 2 || all[1].Verdict != mergebot.StagingPassed {
		t.Fatalf("a new upper head did not release the stack: %+v", all)
	}
}

func TestStagingPermanentBuildFailureEndsAtTheDatabaseBound(t *testing.T) {
	t.Parallel()
	for _, invalidNumber := range []bool{false, true} {
		t.Run(map[bool]string{false: "worker_error", true: "invalid_stale_member"}[invalidNumber], func(t *testing.T) {
			r := newStagingRig(t)
			refusal := errors.New("worker cannot build the saved inputs")
			if invalidNumber {
				refusal = &conflicts.StaleStackError{Number: 999}
			}
			r.b.Builder = refusingStagingWork{StagingBuilder: r.builder, err: refusal}
			r.b.Now = func() time.Time { t.Fatal("stall timeout read the pod clock"); return time.Time{} }
			r.step(t)
			if r.first(t).Verdict != "" {
				t.Fatal("a young failed build ended before its bound")
			}
			r.group.Members = []mergebot.Member{{Number: 9, Head: "head-9"}}
			r.recordGroup(t)
			if _, err := r.p.Exec(t.Context(), `update merge_bot_stagings set started_at=now()-interval '31 minutes' where ended_at is null`); err != nil {
				t.Fatal(err)
			}
			r.step(t)
			first := stagingForTimeout(t, r)
			if string(first.Verdict) != "stalled" {
				t.Fatalf("permanent build failure retained repository authority forever: %+v; %s", first, r.logs.String())
			}
			left, err := r.s.DayStagingLeft(t.Context(), stagingRepo, first.StartedAt)
			if err != nil || len(left) != 0 {
				t.Fatalf("stall invented a culprit: %+v %v", left, err)
			}
			if invalidNumber && !strings.Contains(r.logs.String(), "999") {
				t.Fatalf("invalid stale member was not logged: %s", r.logs.String())
			}
			r.step(t)
			var total int
			if err := r.p.QueryRow(t.Context(), `select count(*) from merge_bot_stagings`).Scan(&total); err != nil {
				t.Fatal(err)
			}
			if last := stagingForTimeout(t, r); total != 2 || last.Verdict != mergebot.StagingPassed {
				t.Fatalf("stalled build blocked another ready group: %+v, count %d", last, total)
			}
		})
	}
}

type unreadableStagingCause struct{ *stagingReads }

func (unreadableStagingCause) FailedTargets(context.Context, string, mergebot.GroupRun) (mergebot.RunFailures, error) {
	return mergebot.RunFailures{}, errors.New("failed-target evidence is unavailable")
}
func TestStagingCompletedWithoutVerdictUsesItsDatabaseStamp(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.g.jobs[100] = redStagingJobs()
	r.b.StagingGitHub = unreadableStagingCause{r.g}
	r.b.Now = func() time.Time { t.Fatal("completed-run bound read the pod clock"); return time.Time{} }
	r.step(t)
	if s := r.first(t); s.Verdict != "" || s.Pushes[0].CompletedAt.IsZero() {
		t.Fatalf("completion was not preserved before the evidence error: %+v", s)
	}
	if _, err := r.p.Exec(t.Context(), `update merge_bot_staging_pushes set completed_at=now()-interval '29 minutes'`); err != nil {
		t.Fatal(err)
	}
	r.step(t)
	if r.first(t).Verdict != "" {
		t.Fatal("a younger completion stamp ended prematurely")
	}
	if _, err := r.p.Exec(t.Context(), `update merge_bot_staging_pushes set completed_at=now()-interval '31 minutes'`); err != nil {
		t.Fatal(err)
	}
	r.step(t)
	if s := r.first(t); string(s.Verdict) != "stalled" {
		t.Fatalf("completed run stayed in flight after the database bound: %+v", s)
	}
}

func TestStagingLaterPushHasItsOwnSendDeadline(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.b.Builder = refusingStagingWork{StagingBuilder: r.builder, err: errors.New("push refused"), refSuffix: "/2"}
	r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "completed", Conclusion: "cancelled"}}
	r.step(t)
	if s := r.first(t); len(s.Pushes) != 2 || !s.Pushes[1].SentAt.IsZero() {
		t.Fatalf("control did not retain a pending recovery push: %+v", s)
	}
	if _, err := r.p.Exec(t.Context(), `update merge_bot_stagings set started_at=now()-interval '2 hours'`); err != nil {
		t.Fatal(err)
	}
	if _, err := r.p.Exec(t.Context(), `update merge_bot_staging_pushes set intended_at=now()-interval '29 minutes' where n=2`); err != nil {
		t.Fatal(err)
	}
	r.step(t)
	if stagingForTimeout(t, r).Verdict != "" {
		t.Fatal("a fresh recovery push inherited the initial deadline")
	}
	if _, err := r.p.Exec(t.Context(), `update merge_bot_staging_pushes set intended_at=now()-interval '31 minutes' where n=2`); err != nil {
		t.Fatal(err)
	}
	r.step(t)
	if s := stagingForTimeout(t, r); string(s.Verdict) != "stalled" {
		t.Fatalf("a later push exceeded its own send bound: %+v", s)
	}
}
func TestStagingLongCIStillSendsAFreshRecoveryPush(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
	r.step(t)
	if _, err := r.p.Exec(t.Context(), `update merge_bot_stagings set started_at=now()-interval '2 hours'`); err != nil {
		t.Fatal(err)
	}
	r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "completed", Conclusion: "cancelled"}}
	r.g.jobs[200] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
	r.step(t)
	if s := stagingForTimeout(t, r); s.Verdict != "" || len(s.Pushes) != 2 || s.Pushes[1].SentAt.IsZero() {
		t.Fatalf("long CI caused the fresh recovery push to stall: %+v", s)
	}
}

func stagingForTimeout(t *testing.T, r *stagingRig) mergebot.Staging {
	t.Helper()
	s, _, ok, err := r.s.InFlightStaging(t.Context(), stagingRepo)
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		return s
	}
	s, ok, err = r.s.LastEndedStaging(t.Context(), stagingRepo)
	if err != nil || !ok {
		t.Fatalf("no active or ended staging was observed: %v %v", ok, err)
	}
	return s
}

func TestStagingInitialPushSharesTheBuildStartBound(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.b.Builder = refusingStagingWork{StagingBuilder: r.builder, err: errors.New("first push refused"), refSuffix: "/1"}
	r.step(t)
	if s := r.first(t); s.SHA == "" || len(s.Pushes) != 1 || !s.Pushes[0].SentAt.IsZero() {
		t.Fatalf("control did not retain the first push: %+v", s)
	}
	if _, err := r.p.Exec(t.Context(), `update merge_bot_stagings set started_at=now()-interval '31 minutes'`); err != nil {
		t.Fatal(err)
	}
	r.step(t)
	if s := stagingForTimeout(t, r); string(s.Verdict) != "stalled" {
		t.Fatalf("initial push received a new budget after the build: %+v", s)
	}
}

func TestStagingStalledUnitUsesTheSharedHold(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.group.Members = []mergebot.Member{r.group.Members[1]}
	r.recordGroup(t)
	r.b.Builder = refusingStagingWork{StagingBuilder: r.builder, err: errors.New("permanent build error")}
	count := func() int {
		t.Helper()
		var n int
		if err := r.p.QueryRow(t.Context(), `select count(*) from merge_bot_stagings`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for n := range 3 {
		r.group.BaseSHA = string(rune('a' + n))
		r.recordGroup(t)
		r.step(t)
		if count() != n+1 {
			t.Fatal("a new base did not release the below-limit stalled unit")
		}
		if _, err := r.p.Exec(t.Context(), `update merge_bot_stagings set started_at=now()-interval '31 minutes' where ended_at is null`); err != nil {
			t.Fatal(err)
		}
		r.step(t)
		if stagingForTimeout(t, r).Verdict != mergebot.StagingStalled {
			t.Fatal("control did not end stalled")
		}
		for range 3 {
			r.step(t)
		}
		if count() != n+1 {
			t.Fatal("stalled heads restaged at the same base")
		}
	}
	r.group.BaseSHA = "after-third"
	r.recordGroup(t)
	r.step(t)
	if count() != 3 {
		t.Fatal("a new base reset three stalled endings")
	}
	r.group.Members[0].Head = "new-head"
	r.recordGroup(t)
	r.b.Builder = r.builder
	r.step(t)
	if count() != 4 || stagingForTimeout(t, r).Verdict != mergebot.StagingPassed {
		t.Fatal("a new head did not release the stalled unit")
	}
}
