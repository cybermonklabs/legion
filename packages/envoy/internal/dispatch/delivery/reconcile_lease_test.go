package delivery

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/duty/dutytest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAReconcilePassWhoseLeaseIsHeldElsewhereAsksGitHubNothing(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	leases := deliveryTestLeases(t, pool)
	seedUnreadHead(t, ctx, pool, 42)
	fake := newFakeGitHub(t)
	answerGitHub(t, fake, map[string]http.HandlerFunc{
		"GET /repos/acme/widgets/pulls/42": func(w http.ResponseWriter, _ *http.Request) {
			mustEncode(t, w, linkTestPull(42, "feat: a widget"))
		},
		"GET /repos/acme/widgets/pulls/42/commits": func(w http.ResponseWriter, _ *http.Request) { mustEncode(t, w, []any{}) },
	})
	reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor())

	taken, release := make(chan struct{}), make(chan struct{})
	held := make(chan bool, 1)
	releaseHolder := sync.OnceFunc(func() { close(release) })
	t.Cleanup(releaseHolder)
	go func() {
		held <- duty.Exclusive(ctx, nil, leases, deliveryReconcileLease, time.Time{}, 0, func(context.Context) {
			close(taken)
			<-release
		})
	}()
	testwait.Receive(t, "the other caller to take the delivery-reconcile lease", taken)

	due := time.Now()
	reconcile.leasedPass(ctx, leases, due)
	if mints := fake.tokenMints.Load(); mints != 0 {
		t.Fatalf("the pass minted %d installation tokens under a lease held elsewhere; want none", mints)
	}
	if head := readHead(t, ctx, pool, deliveryRepo, 42); head.CheckedAt != nil {
		t.Fatalf("the skipped pass left the head of #42 read at %v; want it unread", head.CheckedAt)
	}
	releaseHolder()
	if !testwait.Receive(t, "the other caller's pass to return", held) {
		t.Fatal("the other caller never held the lease, so the pass was free to reconcile")
	}

	reconcile.leasedPass(ctx, leases, due)
	if head := readHead(t, ctx, pool, deliveryRepo, 42); head.CheckedAt == nil || head.HeadSHA != "head-42" {
		t.Fatalf("the pass with the lease free left #42 at %s, read at %v; want the head that GitHub answers: it did not run", head.HeadSHA, head.CheckedAt)
	}
}

func TestTwoReconcileTicksTheShortestWaitApartBothRun(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	leases := deliveryTestLeases(t, pool)
	passes := 0
	reconcile := NewReconcile(pool, newFakeGitHub(t).newTestClient(), events.NewBroker(), NewAttributor()).ClosePullRequests(
		testPullRequestCloser(func(context.Context, time.Time) error {
			passes++
			return nil
		}))

	interval := ReconcileInterval.Nanoseconds()
	first := time.Unix(0, time.Now().UnixNano()/interval*interval)
	second := first.Add(ReconcileInterval - ReconcileInterval/10 + 1)

	reconcile.leasedPass(ctx, leases, first)
	if passes != 1 {
		t.Fatalf("the first tick ran %d passes, want one", passes)
	}
	reconcile.leasedPass(ctx, leases, second)
	if passes != 2 {
		t.Fatalf("the second tick, %v after the first, left %d passes run, want two: it is due more than a lease period after the first, in a period no pass has served", second.Sub(first), passes)
	}
}

func TestAReconcilePassThatLostItsLeaseWritesNothingItRead(t *testing.T) {
	t.Parallel()
	const readAt = "2024-01-01T02:00:00Z"
	gone := func(t *testing.T, w http.ResponseWriter) { w.WriteHeader(http.StatusNotFound) }
	for _, row := range []struct {
		name       string
		attributor *Attributor
		answer     func(t *testing.T, w http.ResponseWriter)
	}{
		{"the stamp of a refused read", NewAttributor(), gone},
		{"the stamp of a refused read in the merge window", NewAttributor().WithMergeWindow([]string{deliveryRepo}), gone},
		{"the head row", NewAttributor(), func(t *testing.T, w http.ResponseWriter) {
			mustEncode(t, w, map[string]any{
				"number": 42, "title": "feat: a widget", "html_url": "https://github.com/acme/widgets/pull/42",
				"user": map[string]any{"login": "octocat"}, "state": "open", "updated_at": readAt,
				"head": map[string]any{"ref": "topic", "sha": fmt.Sprintf("%040x", 42), "repo": map[string]any{"full_name": deliveryRepo}},
				"base": map[string]any{"ref": "main"},
			})
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedUnreadHead(t, ctx, pool, 42)
			entered, release := make(chan struct{}), make(chan struct{})
			var stalled atomic.Bool
			fake := newFakeGitHub(t)
			commits := []any{map[string]any{"sha": fmt.Sprintf("%040x", 42),
				"commit": map[string]any{"message": "feat: a widget", "author": map[string]any{"date": readAt}}}}
			answerGitHub(t, fake, map[string]http.HandlerFunc{
				"GET /repos/acme/widgets/pulls/42": func(w http.ResponseWriter, _ *http.Request) {
					if stalled.CompareAndSwap(false, true) {
						close(entered)
						<-release
					}
					row.answer(t, w)
				},
				"GET /repos/acme/widgets/pulls/42/commits": func(w http.ResponseWriter, _ *http.Request) { mustEncode(t, w, commits) },
				"GET /repos/acme/widgets/compare/{basehead}": func(w http.ResponseWriter, _ *http.Request) {
					mustEncode(t, w, map[string]any{"total_commits": 1, "commits": commits})
				},
			})
			reads := &readRecorder{}
			former := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), row.attributor).RecordGitHubReads(reads.record)
			formerLeases, successorLeases := deliveryTestLeases(t, pool), deliveryTestLeases(t, pool)
			ended := make(chan struct{})
			go func() {
				defer close(ended)
				former.leasedPass(ctx, formerLeases, time.Now())
			}()
			releaseFormer := sync.OnceFunc(func() { close(release) })
			t.Cleanup(func() {
				releaseFormer()
				<-ended
			})
			testwait.Receive(t, "the former holder's read of the pull request", entered)

			dutytest.LoseLease(t, pool, deliveryReconcileLease)
			var newerErr error
			if ran := duty.ExclusiveFenced(ctx, nil, successorLeases, deliveryReconcileLease, time.Time{}, 0, func(ctx context.Context) {
				_, newerErr = pool.Exec(ctx, `update pull_request_heads set checked_at = null, event_at = $1 where number = 42`, readAt)
			}); !ran || newerErr != nil {
				t.Fatalf("the successor's pass ran %t, %v", ran, newerErr)
			}
			stored := func() string {
				t.Helper()
				var rows string
				if err := pool.QueryRow(ctx, `select string_agg(format('#%s %s %s read at %s', number, head_sha, state, coalesce(checked_at::text, 'never')), ', ')
					from pull_request_heads`).Scan(&rows); err != nil {
					t.Fatalf("read the stored rows: %v", err)
				}
				return rows
			}
			want := stored()
			releaseFormer()
			testwait.Receive(t, "the former holder's pass to end", ended)
			if got := stored(); got != want {
				t.Errorf("after the former holder's late read: %s\nwant what its successor left: %s", got, want)
			}
			if recorded := reads.take(); len(recorded) != 0 {
				t.Errorf("the former holder recorded its ended pass as %+v, want no read attempt", recorded)
			}
		})
	}
}
