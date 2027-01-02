package delivery

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestReviewerAMergeStoredAfterTheLastDeployIsHeard(t *testing.T) {
	t.Parallel()
	for _, late := range []bool{false, true} {
		name := "the merge is stored in time"
		if late {
			name = "the merge gets its issue after the deploy before it is told"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			issue := seedWaitingIssue(t, ctx, pool, 1, 1, checkText(waitsForRenderer))
			merged := time.Now()
			owner := &issue
			if late {
				owner = nil
			}
			seedMerge(t, ctx, pool, "acme/widgets", 2, merged, owner)
			first := fanOutOf(t, ctx, pool, "renderer", 1)[issue]
			if _, err := pool.Exec(ctx, `update pull_request_heads set issue_key = $1 where number = 2`, issue); err != nil {
				t.Fatal(err)
			}
			second := fanOutOf(t, ctx, pool, "renderer", 2)[issue]
			seedMerge(t, ctx, pool, "acme/widgets", 3, merged.Add(time.Hour), nil)
			third := fanOutOf(t, ctx, pool, "renderer", 3)[issue]
			t.Logf("late=%v: the deploy before the merge %d, the first deploy that holds it %d, the next one %d", late, first, second, third)
			if second != 1 {
				t.Errorf("%s heard the first deploy that holds its newest merge %d times, want 1 (and the next one %d times)", issue, second, third)
			}
		})
	}
}

func TestReviewerAnIssueWhoseResultIsRetractedHearsTheDeployOfItsMerge(t *testing.T) {
	t.Parallel()
	for _, between := range []bool{false, true} {
		name := "no deploy before the retraction"
		if between {
			name = "a deploy from before the merge is told before the retraction"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			issue := seedLiveCheck(t, ctx, pool, 1, "renderer")
			seedVerification(t, ctx, pool, issue, checkText(waitsForRenderer))
			seedMerge(t, ctx, pool, "acme/widgets", 1, mergedAt(1), nil)
			seedMerge(t, ctx, pool, "acme/widgets", 2, time.Now(), &issue)
			if between {
				if got := fanOutOf(t, ctx, pool, "renderer", 1)[issue]; got != 1 {
					t.Fatalf("with its result, %s heard the deploy %d times, want 1", issue, got)
				}
			}
			if _, err := pool.Exec(ctx, `insert into check_result_retractions (result_id, reason, actor)
				select id, 'the deploy does not hold the merge', actor from check_results where issue_key = $1`, issue); err != nil {
				t.Fatal(err)
			}
			if got := fanOutOf(t, ctx, pool, "renderer", 2)[issue]; got != 1 {
				t.Errorf("%s heard the first deploy that holds its newest merge %d times, want 1", issue, got)
			}
		})
	}
}

type afterStatement struct {
	part string
	once sync.Once
	do   func()
}

type afterStatementKey struct{}

func (a *afterStatement) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, afterStatementKey{}, strings.Contains(data.SQL, a.part))
}

func (a *afterStatement) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if matches, _ := ctx.Value(afterStatementKey{}).(bool); matches {
		a.once.Do(a.do)
	}
}

func TestReviewerTwoWorkersTellTwoDeploysOfOneMergeOnce(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedWaitingIssue(t, ctx, pool, 1, 1, checkText(waitsForRenderer))
	seedMerge(t, ctx, pool, "acme/widgets", 2, mergedAt(2), nil)
	for commit := 1; commit <= 2; commit++ {
		if _, _, err := RecordDeploy(ctx, pool, events.NewBroker(), routeDeploy("renderer", commit)); err != nil {
			t.Fatal(err)
		}
	}
	other := -1
	between := &afterStatement{part: "wanted(id)", do: func() {
		appended, err := FanOutDeploys(ctx, pool, events.NewBroker())
		if err != nil {
			t.Errorf("the other worker: %v", err)
		}
		other = appended
	}}
	own, err := FanOutDeploys(ctx, storetest.Traced(t, pool, between, nil), events.NewBroker())
	if err != nil {
		t.Fatal(err)
	}
	if got := deployEventsOf(t, ctx, pool)[issue]; got != 1 {
		t.Errorf("two workers told %s %d deploys of one merge (%d and %d), want 1", issue, got, own, other)
	}
}

func TestReviewerAFirstResultDuringTheSpreadDoesNotCostTheIssueItsDeploy(t *testing.T) {
	t.Parallel()
	for _, result := range []bool{false, true} {
		name := "no result comes"
		if result {
			name = "a first result comes between two passes"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			answered := seedLiveCheck(t, ctx, pool, 2000, "renderer")
			waiting := make([]string, deployFanOutWaiting+1)
			for index := range waiting {
				waiting[index] = seedWaitingIssue(t, ctx, pool, 1000+index, 1+index, checkText(waitsForRenderer))
			}
			seedMerge(t, ctx, pool, "acme/widgets", 100, mergedAt(100), nil)
			if _, _, err := RecordDeploy(ctx, pool, events.NewBroker(), routeDeploy("renderer", 100)); err != nil {
				t.Fatal(err)
			}
			if _, err := FanOutDeploys(ctx, pool, events.NewBroker()); err != nil {
				t.Fatal(err)
			}
			left := ""
			for issue, told := 0, deployEventsOf(t, ctx, pool); issue < len(waiting); issue++ {
				if told[waiting[issue]] == 0 {
					left = waiting[issue]
				}
			}
			if left == "" {
				t.Fatal("the first pass left no waiting issue")
			}
			if result {
				recordLiveResult(t, ctx, pool, left, answered)
				if _, err := pool.Exec(ctx, `update check_results set verdict = 'fail', observed = 'production runs the build before' where issue_key = $1`, left); err != nil {
					t.Fatal(err)
				}
			}
			for owesDeploys(t, ctx, pool) {
				if _, err := FanOutDeploys(ctx, pool, events.NewBroker()); err != nil {
					t.Fatal(err)
				}
			}
			for issue, count := range deployEventsOf(t, ctx, pool) {
				if count != 1 {
					t.Errorf("%s heard the deploy %d times, want 1", issue, count)
				}
			}
			if got := deployEventsOf(t, ctx, pool)[left]; got != 1 {
				t.Errorf("%s, which the first pass left, heard the deploy that holds its newest merge %d times, want 1", left, got)
			}
		})
	}
}

func TestReviewerAHeardMergeWithNoStoredTimeDoesNotSilenceTheIssue(t *testing.T) {
	t.Parallel()
	for _, undated := range []bool{false, true} {
		name := "the heard merge has its time"
		if undated {
			name = "the heard merge has no stored time"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			issue := seedLiveCheck(t, ctx, pool, 1, "renderer")
			seedVerification(t, ctx, pool, issue, checkText(waitsForRenderer))
			seedMerge(t, ctx, pool, "acme/widgets", 1, mergedAt(1), nil)
			seedMerge(t, ctx, pool, "acme/widgets", 2, mergedAt(2), &issue)
			if undated {
				if _, err := pool.Exec(ctx, `update pull_request_heads set merged_at = null where number = 1`); err != nil {
					t.Fatal(err)
				}
			}
			if got := fanOutOf(t, ctx, pool, "renderer", 1)[issue]; got != 1 {
				t.Fatalf("with its result, %s heard the deploy %d times, want 1", issue, got)
			}
			if _, err := pool.Exec(ctx, `insert into check_result_retractions (result_id, reason, actor)
				select id, 'the deploy does not hold the merge', actor from check_results where issue_key = $1`, issue); err != nil {
				t.Fatal(err)
			}
			if got := fanOutOf(t, ctx, pool, "renderer", 2)[issue]; got != 1 {
				t.Errorf("%s heard the first deploy that holds its newest merge %d times, want 1", issue, got)
			}
		})
	}
}
