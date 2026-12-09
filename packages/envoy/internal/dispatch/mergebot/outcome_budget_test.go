package mergebot_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestOutcomeReadBudgetRotatesAcrossEveryWatchedGroup(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	s := mergebotstore.New(pool)
	gh := newFakeReads(t)
	var groups []mergebot.QueueGroup
	for n := range 11 {
		name := fmt.Sprintf("g-%02d", n)
		groups = append(groups, group(name, 1, n+1))
		gh.runs[name] = []mergebot.GroupRun{{ID: int64(n + 1), Attempt: 1, Completed: true, Conclusion: "success"}}
	}
	queueRead(t, pool, botRepo, botPassAt.Add(-time.Minute), groups...)
	bot := &mergebot.Bot{Modes: mergebot.Modes{botRepo: mergebot.ModePrint}, GroupSizes: mergebot.GroupSizes{botRepo: 4}, Store: s, GitHub: gh, Now: func() time.Time { return botPassAt }}
	evaluate(t, pool, bot)
	seen := map[string]bool{}
	for step := range 2 {
		if step != 0 {
			expireOutcomeClaim(t, pool)
		}
		before := len(gh.reads())
		bot.Step(t.Context())
		reads := gh.reads()[before:]
		if len(reads) == 0 || len(reads) > 8 {
			t.Fatalf("step %d used %d reads; want 1..8: %v", step, len(reads), reads)
		}
		for _, read := range reads {
			seen[read] = true
		}
	}
	if len(seen) != 11 {
		t.Fatalf("watched groups starved within two steps: seen=%v", seen)
	}
}

func TestPartialCauseReadsSurviveTheNextClaim(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	s := mergebotstore.New(pool)
	gh := newFakeReads(t)
	members := []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}
	queueRead(t, pool, botRepo, botPassAt.Add(-time.Minute), group("g", 1, members...))
	gh.runs["g"] = []mergebot.GroupRun{{ID: 21, Attempt: 1, Completed: true, Conclusion: "failure", CompletedAt: botPassAt.Add(-time.Minute)}}
	gh.files[21] = [][]byte{failedTargets(t, true, aTest)}
	for _, n := range members {
		gh.changes[n] = change(n, "b/else.go")
	}
	gh.changes[10] = change(10, "a/a.go")
	bot := &mergebot.Bot{Modes: mergebot.Modes{botRepo: mergebot.ModePrint}, GroupSizes: mergebot.GroupSizes{botRepo: 4}, Store: s, GitHub: gh, Now: func() time.Time { return botPassAt }}
	evaluate(t, pool, bot)
	for step := range 3 {
		if step != 0 {
			expireOutcomeClaim(t, pool)
		}
		before := len(gh.reads())
		bot.Step(t.Context())
		if got := len(gh.reads()) - before; got > 8 {
			t.Fatalf("step %d exceeded the read budget: %d", step, got)
		}
	}
	causes, err := s.RunCausesBetween(t.Context(), botRepo, botPassAt.Add(-time.Hour), botPassAt)
	if err != nil || len(causes) != 1 || causes[0].Verdict != "leaves" || !slices.Equal(causes[0].Named, []int{10}) {
		t.Fatalf("partial cause never completed: %+v, %v", causes, err)
	}
	counts := map[string]int{}
	for _, read := range gh.reads() {
		counts[read]++
	}
	if counts["failed targets 21"] != 1 {
		t.Fatalf("completed artifact read was repeated: %v", counts)
	}
	for _, n := range members {
		if counts[fmt.Sprintf("changes %d", n)] != 1 {
			t.Fatalf("completed member read was repeated: %v", counts)
		}
	}
}

type oneSlowMember struct {
	*fakeReads
	slow       atomic.Bool
	timeouts   *clocktest.Fake
	timeoutErr error
}

func (r *oneSlowMember) MergeGroupRuns(ctx context.Context, repo, sha string) ([]mergebot.GroupRun, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return r.fakeReads.MergeGroupRuns(ctx, repo, sha)
}
func (r *oneSlowMember) FailedTargets(ctx context.Context, repo string, run mergebot.GroupRun) (mergebot.RunFailures, error) {
	if err := ctx.Err(); err != nil {
		return mergebot.RunFailures{}, err
	}
	return r.fakeReads.FailedTargets(ctx, repo, run)
}
func (r *oneSlowMember) Changes(ctx context.Context, repo string, number int, head string) (mergebot.MemberChange, error) {
	if number == 1 && r.slow.Load() {
		if err := r.fakeReads.read(ctx, "changes 1"); err != nil {
			return mergebot.MemberChange{}, err
		}
		deadline := r.timeouts.Now().Add(mergebot.OutcomeReadTimeout)
		if armed := r.timeouts.Armed(); len(armed) != 1 || !armed[0].Equal(deadline) {
			r.t.Fatalf("slow read deadline is not armed on its timeout clock: %v; want %v", armed, deadline)
		}
		r.timeouts.Advance(mergebot.OutcomeReadTimeout)
		<-ctx.Done()
		r.timeoutErr = ctx.Err()
		return mergebot.MemberChange{}, r.timeoutErr
	}
	if err := ctx.Err(); err != nil {
		return mergebot.MemberChange{}, err
	}
	return r.fakeReads.Changes(ctx, repo, number, head)
}

func TestOneSlowReadDoesNotCancelOtherCausesAndKeepsCompletedReads(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	s := mergebotstore.New(pool)
	gh := newFakeReads(t)
	// The slow group sorts first, while the independent fast group is ahead in
	// the queue and therefore does not include the slow member's changes.
	queueRead(t, pool, botRepo, botPassAt.Add(-time.Minute), group("z-fast", 1, 2), group("a-slow", 2, 1))
	for _, r := range []struct {
		group string
		id    int64
	}{{"a-slow", 21}, {"z-fast", 22}} {
		gh.runs[r.group] = []mergebot.GroupRun{{ID: r.id, Attempt: 1, Completed: true, Conclusion: "failure", CompletedAt: botPassAt.Add(-time.Minute)}}
		gh.files[r.id] = [][]byte{failedTargets(t, true, aTest)}
	}
	gh.changes[1] = change(1, "b/else.go")
	gh.changes[2] = change(2, "a/a.go")
	reads := &oneSlowMember{fakeReads: gh, timeouts: clocktest.New(botPassAt)}
	reads.slow.Store(true)
	bot := &mergebot.Bot{Modes: mergebot.Modes{botRepo: mergebot.ModePrint}, GroupSizes: mergebot.GroupSizes{botRepo: 4}, Store: s, GitHub: reads, Now: func() time.Time { return botPassAt }, TimeoutClock: reads.timeouts}
	evaluate(t, pool, bot)
	bot.Step(t.Context())
	if !errors.Is(reads.timeoutErr, context.DeadlineExceeded) {
		t.Fatalf("slow read ended with %v, want context.DeadlineExceeded", reads.timeoutErr)
	}
	causes, err := s.RunCausesBetween(t.Context(), botRepo, botPassAt.Add(-time.Hour), botPassAt)
	if err != nil || len(causes) != 1 || causes[0].Run != 22 || causes[0].Verdict != "leaves" {
		t.Fatalf("one timed-out read cancelled the independent cause: %+v, %v", causes, err)
	}
	reads.slow.Store(false)
	expireOutcomeClaim(t, pool)
	bot.Step(t.Context())
	causes, err = s.RunCausesBetween(t.Context(), botRepo, botPassAt.Add(-time.Hour), botPassAt)
	if err != nil || len(causes) != 2 {
		t.Fatalf("slow cause did not recover: %+v, %v", causes, err)
	}
	counts := map[string]int{}
	for _, read := range gh.reads() {
		counts[read]++
	}
	if counts["failed targets 21"] != 1 || counts["failed targets 22"] != 1 || counts["changes 2"] != 1 {
		t.Fatalf("successful reads were lost across claims: %v", counts)
	}
}
