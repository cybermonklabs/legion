package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp/githubapptest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/githubtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
)

func publishWindowBody(t *testing.T, natsClient *envoybustest.Client, kind, event string, body map[string]any) uint64 {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	id := testID(t)
	stored, err := natsClient.PublishAckWithin(testwait.Context(t), contracts.Envelope{
		EventID: id, Source: "github", SourceEventID: id, Topic: contracts.GithubTopicPrefix + "acme.widgets." + kind,
		GithubEvent: event, GithubBody: string(raw), TraceID: "test-trace", IssuedAt: time.Now().Unix(),
	})
	if err != nil {
		t.Fatalf("publish %s: %v", kind, err)
	}
	return stored.Sequence
}

func windowPositionOf(t *testing.T, ctx context.Context, pool *store.Pool, repo string) uint64 {
	t.Helper()
	var seq int64
	if err := pool.QueryRow(ctx, `select coalesce(max(stream_seq), 0) from merge_window_event_positions where repo = $1`, repo).Scan(&seq); err != nil {
		t.Fatalf("read the window's position of %s: %v", repo, err)
	}
	return uint64(seq)
}

func windowGapsRecorded(t *testing.T, ctx context.Context, pool *store.Pool) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(ctx, `select count(*) from merge_window_event_gaps`).Scan(&n); err != nil {
		t.Fatalf("read the window's gaps: %v", err)
	}
	return n
}

func TestABootCatchesUpFromTheStoredPosition(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		lose, purge bool
		facts       string
		gaps        int
	}{
		{name: "the durable kept", facts: "head=head-7b files=2 +9 -1"},
		{name: "the durable lost while no intake runs", lose: true, facts: "head=head-7b files=2 +9 -1"},
		{name: "the durable and an event lost while no intake runs", lose: true, purge: true, facts: "head=head-7 files=1 +3 -0", gaps: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			fake := newFakeGitHub(t)
			var requested atomic.Int64
			github := newAppClient(t, githubtest.Spec{Handle: fake.mux.ServeHTTP, Record: func(*http.Request) { requested.Add(1) }},
				githubapptest.WithRequestDeadline(githubtest.RequestDeadlineAtTheGiveUp(t)))
			start := func() func() {
				in := newIntake(tuningFor(t), intakeTestClient(t), pool, deliveryTestLeases(t, pool), github, events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
				in.windowRepos = []string{"acme/widgets"}
				return runIntake(t, in)
			}
			observer := intakeTestClient(t)
			stop := start()
			awaitBoundDurable(t, observer)
			opened := publishWindowBody(t, observer, "pr.7", "pull_request", windowPullRequestBody("opened", 7, "head-7", "2026-09-03T12:00:00Z", 1, 3, 0))
			awaitAcknowledged(t, observer)
			if got := windowPositionOf(t, ctx, pool, "acme/widgets"); got != opened {
				t.Fatalf("control: the window's position after #7's opened is %d, want its sequence %d", got, opened)
			}
			stop()

			if row.lose {
				if err := observer.JS().DeleteConsumer(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable); err != nil {
					t.Fatalf("delete the durable while no intake runs: %v", err)
				}
			}
			publishWindowBody(t, observer, "pr.7", "pull_request", windowPullRequestBody("synchronize", 7, "head-7b", "2026-09-03T12:02:00Z", 2, 9, 1))
			approved := publishWindowBody(t, observer, "pr.7.review", "pull_request_review", windowReviewBody(7, 702, "bob", "approved", "head-7b", "head-7b", "2026-09-03T12:03:00Z"))
			if row.purge {
				if err := observer.JS().PurgeStream(testnatsstream.NotificationsStream, &natsgo.StreamPurgeRequest{Sequence: approved}); err != nil {
					t.Fatalf("purge the synchronize while no intake runs: %v", err)
				}
			}
			requests := requested.Load()

			start()
			awaitBoundDurable(t, observer)
			awaitAcknowledged(t, observer)
			if got := windowFactsCounts(t, ctx, pool, 7); got != row.facts {
				t.Errorf("#7's facts after the boot = %s, want %s", got, row.facts)
			}
			if got := windowPositionOf(t, ctx, pool, "acme/widgets"); got != approved {
				t.Errorf("the window's position after the boot = %d, want the approval's sequence %d", got, approved)
			}
			if got := windowGapsRecorded(t, ctx, pool); got != row.gaps {
				t.Errorf("%d gaps recorded after the boot, want %d", got, row.gaps)
			}
			if got := requested.Load(); got != requests {
				t.Errorf("the boot made %d requests to GitHub, want none", got-requests)
			}
		})
	}
}

func TestAQuietRepositorysFirstEventLostWithTheDurableIsFoundByACompleteRead(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	ctx := t.Context()
	seedLinkIssues(t, ctx, r.pool, 1)
	observer := intakeTestClient(t)
	r.WithEventFeed(NewWindowEventFeed(observer))
	start := func() func() {
		in := newIntake(tuningFor(t), intakeTestClient(t), r.pool, deliveryTestLeases(t, r.pool), r.github, events.NewBroker(), loadedSettingsCache(t, ctx, r.pool), NewAttributor())
		in.windowRepos = []string{"acme/widgets"}
		return runIntake(t, in)
	}
	stop := start()
	awaitBoundDurable(t, observer)
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the cold start: %v", err)
	}
	lists := windowGitHubReadsOf(fake).lists
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the repair pass with nothing lost: %v", err)
	}
	if got := windowGitHubReadsOf(fake).lists; lists == 0 || got != lists {
		t.Fatalf("control: the cold start read the list of open pull requests %d times and the pass after it %d more, want a complete read and then none", lists, got-lists)
	}
	stop()
	if position, gaps := windowPositionOf(t, ctx, r.pool, "acme/widgets"), windowGapsRecorded(t, ctx, r.pool); position != 0 || gaps != 0 {
		t.Fatalf("control: the window stands at position %d with %d gaps after a first boot with no event, want neither", position, gaps)
	}

	if err := observer.JS().DeleteConsumer(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable); err != nil {
		t.Fatalf("delete the durable while no intake runs: %v", err)
	}
	fake.mu.Lock()
	fake.pulls = append(fake.pulls, windowTestPull(8, "main"))
	fake.rest[8] = windowRESTPullAt(8, "LINK-1: the work", "main", "head-8")
	fake.mu.Unlock()
	publishWindowBody(t, observer, "pr.8", "pull_request", windowPullRequestBody("opened", 8, "head-8", "2026-09-03T12:02:00Z", 1, 3, 0))
	if err := observer.JS().PurgeStream(testnatsstream.NotificationsStream); err != nil {
		t.Fatalf("purge #8's opened while no intake runs: %v", err)
	}

	start()
	awaitBoundDurable(t, observer)
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the repair pass after the loss: %v", err)
	}
	snapshot, err := windowAttributor().LoadWindowSnapshot(ctx, r.pool, "acme/widgets", windowSnapshotNow(t, ctx, r.pool))
	if err != nil {
		t.Fatalf("load the merge window: %v", err)
	}
	if !slices.ContainsFunc(snapshot.PullRequests, func(p mergewindow.PullRequest) bool { return p.Number == 8 }) {
		t.Errorf("the merge window lacks #8, whose only event was purged with the durable gone, after a repair pass with %d gaps recorded: %+v",
			windowGapsRecorded(t, ctx, r.pool), snapshot.PullRequests)
	}
}

// A purge of the stream that takes events the delivery durable has not yet delivered is a gap of
// the window's events: the server moves the durable past what it purged and leaves no trace in its
// floor, but the count of messages its filters still hold for it (NumPending, read off each
// delivery) falls by more than the one delivery took. Nine events are stored while no intake runs,
// #7's synchronizes but for three of #8's in the middle; the restarted intake takes the first four
// and holds them, its window write waiting on a lock of merge_window_event_positions, so the
// durable has four outstanding and delivers nothing more; the stand-in purges #8's subject; the
// lock goes. The delivery after the four counts one message left where it should count at least
// four, and the intake records the gap, which owes each repository a cold start. #7's last
// synchronize is still applied. Control: no gap is recorded before the purge, with the same
// deliveries.
//
// Fails without the check of NumPending: no gap.
func TestAPurgeOfTheWindowsUndeliveredEventsIsAGap(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	github := newFakeGitHub(t).newTestClient()
	start := func() func() {
		in := newIntake(tuningFor(t), intakeTestClient(t), pool, deliveryTestLeases(t, pool), github, events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
		in.windowRepos = []string{"acme/widgets"}
		return runIntake(t, in)
	}
	observer := intakeTestClient(t)
	stop := start()
	awaitBoundDurable(t, observer)
	stop()
	for i := 1; i <= 9; i++ {
		number := 7
		if i >= 5 && i <= 7 {
			number = 8
		}
		publishWindowBody(t, observer, fmt.Sprintf("pr.%d", number), "pull_request",
			windowPullRequestBody("synchronize", number, fmt.Sprintf("head-%d", i), fmt.Sprintf("2026-09-03T12:%02d:00Z", i), 1, 1, 0))
	}
	lock, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer rollbackOnItsOwnContext(ctx, lock)
	if _, err := lock.Exec(ctx, `lock table merge_window_event_positions in share mode`); err != nil {
		t.Fatalf("hold the window's writes: %v", err)
	}
	start()
	testwait.Eventually(t, "the durable to hold four deliveries outstanding", func() bool {
		info, err := observer.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
		return err == nil && info.NumAckPending == 4
	})
	if got := windowGapsRecorded(t, ctx, pool); got != 0 {
		t.Fatalf("control: %d gaps recorded before the purge, want none", got)
	}
	if err := observer.JS().PurgeStream(testnatsstream.NotificationsStream, &natsgo.StreamPurgeRequest{Subject: contracts.GithubTopicPrefix + "acme.widgets.pr.8"}); err != nil {
		t.Fatalf("purge #8's events: %v", err)
	}
	if err := lock.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	awaitAcknowledged(t, observer)
	testwait.Eventually(t, "the purge's gap", func() bool { return windowGapsRecorded(t, ctx, pool) == 1 })
	if got := windowFactsCounts(t, ctx, pool, 7); got != "head=head-9 files=1 +1 -0" {
		t.Errorf("#7's facts after the purge = %s, want its last synchronize's head-9", got)
	}
}

// The window's events count as applied, read off the real delivery durable through the production
// feed (NewWindowEventFeed), where the durable holds nothing for its holder though its
// acknowledgement floor lies below the stream's last sequence: a real intake applies one window
// event and acknowledges it, then a message of another lane, notifications.dispatch.*, which the
// durable's filters leave out, is stored last, as the stream carries between GitHub's events in
// production. The floor moves only on a message the filters take, so it stays below the stream's
// last sequence; the feed reads NumPending and NumAckPending 0 off the durable, and the repair
// pass stamps read_at. Control: the feed reads the floor below the stream's last sequence, so the
// floor alone cannot say caught up.
//
// Fails where the feed's reading of the durable's pending counts is not NumPending and
// NumAckPending (a delivered count, say), or where the floor alone decides.
func TestTheWindowsEventsCountAsAppliedWhereTheDurableHoldsNothing(t *testing.T) {
	t.Parallel()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	ctx := t.Context()
	fake.mu.Lock()
	fake.direct[7] = windowTestPull(7, "main")
	fake.mu.Unlock()
	in := newIntake(tuningFor(t), intakeTestClient(t), r.pool, deliveryTestLeases(t, r.pool), r.github, events.NewBroker(), loadedSettingsCache(t, ctx, r.pool), NewAttributor())
	in.windowRepos = []string{"acme/widgets"}
	stop := runIntake(t, in)
	defer stop()
	observer := intakeTestClient(t)
	awaitBoundDurable(t, observer)
	feed := NewWindowEventFeed(observer)
	r.WithEventFeed(feed)
	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the cold start: %v", err)
	}
	cold, _ := windowReadAt(t, ctx, r.pool)

	publishWindowBody(t, observer, "pr.7.review", "pull_request_review", windowReviewBody(7, 701, "bob", "approved", "head-7", "head-7", "2026-09-03T12:03:00Z"))
	awaitAcknowledged(t, observer)
	other, err := observer.JS().Publish(envoybustest.DispatchTopicPrefix+"window.probe", []byte(`{}`))
	if err != nil {
		t.Fatalf("publish a message of another lane: %v", err)
	}
	stream, err := feed.Stream(ctx)
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	consumer, err := feed.Consumer(ctx)
	if err != nil {
		t.Fatalf("read the delivery durable: %v", err)
	}
	if !consumer.Bound || stream.LastSeq < other.Sequence || consumer.AckFloor >= stream.LastSeq {
		t.Fatalf("control: the feed reads bound=%t floor %d and the stream's last sequence %d (the other lane's message %d), want a bound durable whose floor lies below the stream's last sequence",
			consumer.Bound, consumer.AckFloor, stream.LastSeq, other.Sequence)
	}

	if err := r.Repair(ctx); err != nil {
		t.Fatalf("the repair pass: %v", err)
	}
	if stamped, _ := windowReadAt(t, ctx, r.pool); !stamped.After(cold) {
		t.Errorf("read_at after the repair pass = %s, the cold start's %s: the feed read %+v off the durable, want it caught up (nothing pending or unacknowledged)",
			stamped, cold, consumer)
	}
}
