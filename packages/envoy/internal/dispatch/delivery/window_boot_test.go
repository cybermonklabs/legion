package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// publishWindowBody publishes, on acme/widgets' subject kind, an envelope that carries body whole
// as event's body and no payload, waits for the stream to store it and answers its sequence.
func publishWindowBody(t *testing.T, natsClient *bus.Client, kind, event string, body map[string]any) uint64 {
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

// windowPositionOf is the stream sequence the window's state of repo is applied through, as the
// write of its last event recorded it, 0 where none is recorded.
func windowPositionOf(t *testing.T, ctx context.Context, pool *store.Pool, repo string) uint64 {
	t.Helper()
	var seq int64
	if err := pool.QueryRow(ctx, `select coalesce(max(stream_seq), 0) from merge_window_event_positions where repo = $1`, repo).Scan(&seq); err != nil {
		t.Fatalf("read the window's position of %s: %v", repo, err)
	}
	return uint64(seq)
}

// windowGapsRecorded is how many gaps of the window's stream are recorded.
func windowGapsRecorded(t *testing.T, ctx context.Context, pool *store.Pool) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(ctx, `select count(*) from merge_window_event_gaps`).Scan(&n); err != nil {
		t.Fatalf("read the window's gaps: %v", err)
	}
	return n
}

// A boot catches the window up from where its stored state stands, with no read of GitHub: the
// intake applies #7's opened, its write recording the stream position with the facts, and stops;
// a synchronize and an approval are published while no intake runs; a new intake takes the durable
// over and applies both, so the facts hold head-7b, the opinion is recorded, and the position is the
// approval's sequence. Every acknowledgement follows its write's commit, so the durable resumes at
// the first event the stored state does not hold.
//
// A durable lost while no intake runs is created again at the stream's next message, past the
// events published meanwhile, which no write then holds: the take-over records a gap of the
// window's stream, which owes each repository its cold start, rather than taking the stored state
// for whole.
//
// Fails at the base: the intake drops each envelope that carries no payload, and no table holds a
// position or a gap.
func TestABootCatchesUpFromTheStoredPosition(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		lose     bool
		facts    string
		position func(opened, approved uint64) uint64
		gaps     int
	}{
		{"the durable kept", false, "head=head-7b files=2 +9 -1", func(_, approved uint64) uint64 { return approved }, 0},
		{"the durable lost while no intake runs", true, "head=head-7 files=1 +3 -0", func(opened, _ uint64) uint64 { return opened }, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			fake := newFakeGitHub(t)
			var requested atomic.Int64
			github := newAppClient(t, githubtest.Spec{Handle: fake.mux.ServeHTTP, Record: func(*http.Request) { requested.Add(1) }},
				githubapp.WithRequestDeadline(githubtest.RequestDeadlineAtTheGiveUp(t)))
			start := func() func() {
				in := newIntake(tuningFor(t), intakeTestClient(t), pool, deliveryTestLeases(t, pool), github, events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
				in.windowRepos, in.windowCI = []string{"acme/widgets"}, &windowTestCI{present: true}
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
				if err := observer.JS().DeleteConsumer(bus.Stream, bus.DispatchDeliveryDurable); err != nil {
					t.Fatalf("delete the durable while no intake runs: %v", err)
				}
			}
			publishWindowBody(t, observer, "pr.7", "pull_request", windowPullRequestBody("synchronize", 7, "head-7b", "2026-09-03T12:02:00Z", 2, 9, 1))
			approved := publishWindowBody(t, observer, "pr.7.review", "pull_request_review", windowReviewBody(7, 702, "bob", "approved", "head-7b", "head-7b", "2026-09-03T12:03:00Z"))
			requests := requested.Load()

			start()
			awaitBoundDurable(t, observer)
			awaitAcknowledged(t, observer)
			if got := windowFactsCounts(t, ctx, pool, 7); got != row.facts {
				t.Errorf("#7's facts after the boot = %s, want %s", got, row.facts)
			}
			if got, want := windowPositionOf(t, ctx, pool, "acme/widgets"), row.position(opened, approved); got != want {
				t.Errorf("the window's position after the boot = %d, want %d", got, want)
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
		in.windowRepos, in.windowCI = []string{"acme/widgets"}, &windowTestCI{present: true}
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
	if !windowWaitFor(t, "the durable to hold four deliveries outstanding", func() bool {
		// The restarted intake binds the durable on its own goroutine: until it has, there is none to
		// read, which is not yet, rather than a failure.
		info, err := observer.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
		return err == nil && info.NumAckPending == 4
	}) {
		t.Fatalf("the durable never held four deliveries outstanding while the window's writes waited")
	}
	if got := windowGapsRecorded(t, ctx, pool); got != 0 {
		t.Fatalf("control: %d gaps recorded before the purge, want none", got)
	}
	if err := observer.JS().PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Subject: contracts.GithubTopicPrefix + "acme.widgets.pr.8"}); err != nil {
		t.Fatalf("purge #8's events: %v", err)
	}
	if err := lock.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	awaitAcknowledged(t, observer)
	if !windowWaitFor(t, "the purge's gap", func() bool { return windowGapsRecorded(t, ctx, pool) == 1 }) {
		t.Fatalf("%d gaps recorded after the purge, want one", windowGapsRecorded(t, ctx, pool))
	}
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
	in.windowRepos, in.windowCI = []string{"acme/widgets"}, &windowTestCI{present: true}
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
	other, err := observer.JS().Publish(bus.DispatchTopicPrefix+"window.probe", []byte(`{}`))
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

// windowWaitFor polls until holds answers true, for at most windowTestWait, so a row that fails
// fails in seconds rather than at the test binary's deadline: a test that holds a lock of its own
// cannot wait for the intake's stop, which waits for the handler the lock holds.
func windowWaitFor(t *testing.T, what string, holds func() bool) bool {
	t.Helper()
	deadline := time.Now().Add(windowTestWait)
	for !holds() {
		if time.Now().After(deadline) {
			t.Logf("gave up waiting %s for %s", windowTestWait, what)
			return false
		}
		time.Sleep(20 * time.Millisecond)
	}
	return true
}

// windowTestWait bounds windowWaitFor: long enough for a bound durable to hand over four messages
// on a loaded build machine, short enough to leave the binary's deadline for the rest.
const windowTestWait = 30 * time.Second
