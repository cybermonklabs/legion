package delivery

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty/dutytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAReconcilePassWhoseLeaseIsHeldElsewhereAsksGitHubNothing(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	leases := deliveryTestLeases(t, pool)
	seedDeliverySettings(t, ctx, pool)
	fake := newFakeGitHub(t)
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
	settings, err := GetSettings(ctx, pool)
	if err != nil {
		t.Fatalf("read the settings after the skipped pass: %v", err)
	}
	if settings.LastReconcileAt != nil || settings.LastError != nil {
		t.Fatalf("the skipped pass recorded last_reconcile_at=%v last_error=%v; want neither",
			settings.LastReconcileAt, settings.LastError)
	}
	releaseHolder()
	if !testwait.Receive(t, "the other caller's pass to return", held) {
		t.Fatal("the other caller never held the lease, so the pass was free to reconcile")
	}

	reconcile.leasedPass(ctx, leases, due)
	settings, err = GetSettings(ctx, pool)
	if err != nil {
		t.Fatalf("read the settings after the pass that ran: %v", err)
	}
	if settings.LastReconcileAt == nil && settings.LastError == nil {
		t.Fatal("the pass with the lease free recorded neither a reconcile nor a failure: it did not run")
	}
}

func TestTwoReconcileTicksTheShortestWaitApartBothRun(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	leases := deliveryTestLeases(t, pool)
	settings := seedDeliverySettings(t, ctx, pool)
	fake := newFakeGitHub(t)
	var checks atomic.Int64
	fake.handle("GET /repos/"+settings.DeployRepo+"/installation", func(w http.ResponseWriter, _ *http.Request) {
		checks.Add(1)
		mustEncode(t, w, map[string]any{"id": fake.installID, "app_slug": "delivery-test", "permissions": fake.permissions})
	})
	reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor())

	interval := ReconcileInterval.Nanoseconds()
	first := time.Unix(0, time.Now().UnixNano()/interval*interval)
	second := first.Add(ReconcileInterval - ReconcileInterval/10 + 1)

	reconcile.leasedPass(ctx, leases, first)
	afterFirst := checks.Load()
	if afterFirst == 0 {
		t.Fatal("the first tick asked GitHub for no permission check: it did not run")
	}
	reconcile.leasedPass(ctx, leases, second)
	if afterSecond := checks.Load(); afterSecond == afterFirst {
		t.Fatalf("the second tick, %v after the first, asked GitHub for no permission check: it did not run, when it is due more than a lease period after the first, in a period no pass has served", second.Sub(first))
	}
}

func TestAReconcilePassThatLostItsLeaseWritesNothingItRead(t *testing.T) {
	t.Parallel()
	const readAt = "2024-01-01T02:00:00Z"
	unreadHead := func(t *testing.T, ctx context.Context, pool *store.Pool) { seedUnreadHead(t, ctx, pool, 42) }
	leaveUnread := func(ctx context.Context, pool *store.Pool) error {
		_, err := pool.Exec(ctx, `update pull_request_heads set checked_at = null, event_at = $1 where number = 42`, readAt)
		return err
	}
	gone := func(t *testing.T, w http.ResponseWriter) { w.WriteHeader(http.StatusNotFound) }
	for _, row := range []struct {
		name       string
		attributor *Attributor
		seed       func(t *testing.T, ctx context.Context, pool *store.Pool)
		answer     func(t *testing.T, w http.ResponseWriter)
		newer      func(ctx context.Context, pool *store.Pool) error
	}{
		{"the stamp of a refused read", NewAttributor(), unreadHead, gone, leaveUnread},
		{"the stamp of a refused read in the merge window", NewAttributor().WithMergeWindow([]string{deliveryRepo}), unreadHead, gone, leaveUnread},
		{"the head row", NewAttributor(), unreadHead, func(t *testing.T, w http.ResponseWriter) {
			mustEncode(t, w, map[string]any{
				"number": 42, "title": "feat: a widget", "html_url": "https://github.com/acme/widgets/pull/42",
				"user": map[string]any{"login": "octocat"}, "state": "open", "updated_at": readAt,
				"head": map[string]any{"ref": "topic", "sha": fmt.Sprintf("%040x", 42), "repo": map[string]any{"full_name": deliveryRepo}},
				"base": map[string]any{"ref": "main"},
			})
		}, leaveUnread},
		{"the delete of a merged row", NewAttributor(), func(t *testing.T, ctx context.Context, pool *store.Pool) {
			oweEnvelope(t, ctx, pool, testID(t), "notifications.github.acme.widgets.pr.42", `{"kind":"pr","action":"closed","repo":"acme/widgets",`+
				`"number":"42","author":"octocat","state":"closed","merged":"true","merged_at":"`+readAt+`","updated_at":"`+readAt+`",`+
				`"head_repo":"acme/fork","head_sha":"cafef00d","base_ref":"main"}`, "")
		}, func(t *testing.T, w http.ResponseWriter) {
			mustEncode(t, w, map[string]any{
				"number": 42, "title": "feat: a widget", "html_url": "https://github.com/acme/widgets/pull/42",
				"user": map[string]any{"login": "octocat"}, "labels": []any{map[string]any{"name": "task"}},
				"state": "closed", "merged": true, "created_at": readAt, "updated_at": readAt, "merged_at": readAt,
			})
		}, func(ctx context.Context, pool *store.Pool) error {
			merged := time.Date(2024, 1, 1, 2, 0, 0, 0, time.UTC)
			return UpsertPullRequest(ctx, pool, DeliveryPullRequest{Repo: deliveryRepo, Number: 42, Title: "feat: a widget",
				URL: "https://github.com/acme/widgets/pull/42", Author: "octocat", CreatedAt: &merged, MergedAt: &merged})
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedDeliverySettings(t, ctx, pool)
			row.seed(t, ctx, pool)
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
				newerErr = row.newer(ctx, pool)
			}); !ran || newerErr != nil {
				t.Fatalf("the successor's pass ran %t, %v", ran, newerErr)
			}
			stored := func() string {
				t.Helper()
				var rows string
				if err := pool.QueryRow(ctx, `select format('heads [%s], merged rows [%s], last pass %s, last error %s',
						(select string_agg(format('#%s %s %s read at %s', number, head_sha, state, coalesce(checked_at::text, 'never')), ', ') from pull_request_heads),
						(select string_agg(format('#%s', number), ', ') from delivery_pull_requests),
						coalesce(last_reconcile_at::text, 'none'), coalesce(last_error, 'none'))
					from delivery_settings`).Scan(&rows); err != nil {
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
