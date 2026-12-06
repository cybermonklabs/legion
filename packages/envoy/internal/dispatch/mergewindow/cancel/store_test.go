package cancel_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/cancel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// t0 is where every test's clock starts. Every time is the caller's, as the cancel worker's clock
// gives it, so no test waits on the database's.
var t0 = time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)

// at is t0 and seconds.
func at(seconds int) time.Time { return t0.Add(time.Duration(seconds) * time.Second) }

// claimer is the worker every claim of the store tests names (cancel.Claim, cancel.NextDue) where
// the test leaves no event waiting for a worker (cancel.Wait), so which worker claims is not what
// it tests.
const claimer = "claimer"

func openPool(t *testing.T) (*store.Pool, context.Context) {
	t.Helper()
	return storetest.Open(t).Pool, t.Context()
}

// delivery is a checks_requested delivery of acme/widgets' ci.yaml whose delivery GUID is guid.
func delivery(guid string) cancel.Delivery {
	return cancel.Delivery{
		Key: "github." + guid, GUID: guid, Repo: testRepo, Workflow: testWorkflow, Action: cancel.ChecksRequested,
		HeadRef: cancel.QueueRefPrefix + "main/pr-7-" + guid, HeadSHA: "head-" + guid, BaseRef: "refs/heads/main",
		BaseSHA: "base-" + guid, IssuedAt: t0.Add(-time.Second),
	}
}

func record(t *testing.T, db cancel.DB, d cancel.Delivery, receivedAt time.Time) cancel.Recorded {
	t.Helper()
	recorded, err := cancel.RecordEvent(t.Context(), db, d, receivedAt)
	if err != nil {
		t.Fatalf("record %s: %v", d.GUID, err)
	}
	return recorded
}

// claim takes the event due first at now, held 30 s, its requests ending 60 s after now.
func claim(t *testing.T, db cancel.DB, now time.Time) cancel.Claimed {
	t.Helper()
	return claimAs(t, db, claimer, now)
}

// claimAs is claim for worker.
func claimAs(t *testing.T, db cancel.DB, worker string, now time.Time) cancel.Claimed {
	t.Helper()
	claimed, ok, err := cancel.Claim(t.Context(), db, worker, now, now.Add(30*time.Second), now.Add(time.Minute))
	if err != nil || !ok {
		t.Fatalf("worker %s's claim at %s: %t, %v; want an event", worker, now, ok, err)
	}
	return claimed
}

// refuseClaim fails the test unless a claim at now takes nothing.
func refuseClaim(t *testing.T, db cancel.DB, now time.Time, why string) {
	t.Helper()
	refuseClaimAs(t, db, claimer, now, why)
}

// refuseClaimAs is refuseClaim for worker.
func refuseClaimAs(t *testing.T, db cancel.DB, worker string, now time.Time, why string) {
	t.Helper()
	claimed, ok, err := cancel.Claim(t.Context(), db, worker, now, now.Add(30*time.Second), now.Add(time.Minute))
	if err != nil || ok {
		t.Fatalf("worker %s's claim at %s took %+v (%v); want none: %s", worker, now, claimed, err, why)
	}
}

// due is every open event due at now.
func due(t *testing.T, db cancel.DB, now time.Time) []cancel.Event {
	t.Helper()
	events, err := cancel.DueEvents(t.Context(), db, now)
	if err != nil {
		t.Fatal(err)
	}
	for i := range events {
		events[i] = utc(events[i])
	}
	return events
}

// utc is e with every time in UTC, which reflect.DeepEqual compares.
func utc(e cancel.Event) cancel.Event {
	e.IssuedAt, e.ReceivedAt, e.NextDueAt = e.IssuedAt.UTC(), e.ReceivedAt.UTC(), e.NextDueAt.UTC()
	e.ClaimExpiresAt, e.RequestDeadline, e.DecidedAt = e.ClaimExpiresAt.UTC(), e.RequestDeadline.UTC(), e.DecidedAt.UTC()
	for _, snapshot := range []**cancel.RefSnapshot{&e.First, &e.Second} {
		if *snapshot != nil {
			copied := **snapshot
			copied.At = copied.At.UTC()
			*snapshot = &copied
		}
	}
	return e
}

// decision is event id's outcome as the table holds it, "" while it is open.
func decision(t *testing.T, pool *store.Pool, id int64) string {
	t.Helper()
	var outcome *string
	if err := pool.QueryRow(t.Context(), `select outcome from merge_group_cancel_events where id = $1`, id).Scan(&outcome); err != nil {
		t.Fatalf("read the decision of event %d: %v", id, err)
	}
	if outcome == nil {
		return ""
	}
	return *outcome
}

// calls is the call rows of acme/widgets' runs among runs, every time in UTC.
func calls(t *testing.T, pool *store.Pool, runs ...int64) []cancel.Call {
	t.Helper()
	rows, err := cancel.ReadCalls(t.Context(), pool, testRepo, runs)
	if err != nil {
		t.Fatal(err)
	}
	for i := range rows {
		rows[i] = utcCall(rows[i])
	}
	return rows
}

// utcCall is c with every time in UTC, which == compares.
func utcCall(c cancel.Call) cancel.Call {
	c.AttemptedAt, c.AnsweredAt = c.AttemptedAt.UTC(), c.AnsweredAt.UTC()
	return c
}

// observed is the call row of acme/widgets' run as it stands, the zero Call where there is none:
// what a pass reads before it records an attempt on it (cancel.RecordAttempt).
func observed(t *testing.T, pool *store.Pool, run int64) cancel.Call {
	t.Helper()
	if rows := calls(t, pool, run); len(rows) == 1 {
		return rows[0]
	}
	return cancel.Call{}
}

// listen opens a connection of its own that listens on cancel.Channel, and answers a read of the
// next notification's payload.
func listen(t *testing.T, pool *store.Pool) func() string {
	t.Helper()
	conn, err := pgx.ConnectConfig(t.Context(), pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	if _, err := conn.Exec(t.Context(), "listen "+cancel.Channel); err != nil {
		t.Fatalf("listen on %s: %v", cancel.Channel, err)
	}
	return func() string {
		t.Helper()
		ctx, stop := context.WithTimeout(t.Context(), 30*time.Second)
		defer stop()
		notification, err := conn.WaitForNotification(ctx)
		if err != nil {
			t.Fatalf("wait for a notification on %s: %v", cancel.Channel, err)
		}
		return notification.Payload
	}
}

// A delivery is recorded once, keyed by its dedupe key and its workflow, due at its receipt, with
// a notification on cancel.Channel naming its repository. A repeated delivery records no second
// event: it opens again an event decided failed or handed off, due at its own receipt with no
// reads and no decision, and leaves an open event and one decided cancelled or kept as they stand,
// with no notification. The same delivery is one event for each workflow of its repository.
func TestARepeatedDeliveryAddsNoEventAndReopensOnlyAFailedOrHandedOffOne(t *testing.T) {
	t.Parallel()
	pool, ctx := openPool(t)
	notified := listen(t, pool)
	d := delivery("guid-1")
	// A marker of another repository, never due in this test, whose notification follows each
	// step that should notify nothing, so a notification a step made in error comes first.
	marker := func(guid string) {
		t.Helper()
		m := delivery(guid)
		m.Repo = "acme/gadgets"
		if got := record(t, pool, m, at(1_000_000)); got != cancel.EventInserted {
			t.Fatalf("record the marker %s = %s, want inserted", guid, got)
		}
	}
	var notices []string

	if got := record(t, pool, d, at(0)); got != cancel.EventInserted {
		t.Fatalf("the first delivery = %s, want inserted", got)
	}
	notices = append(notices, notified())
	events := due(t, pool, at(0))
	if len(events) != 1 {
		t.Fatalf("the due events = %+v, want the delivery's one", events)
	}
	recorded := events[0]
	want := cancel.Event{ID: recorded.ID, DeliveryKey: d.Key, GUID: d.GUID, Repo: d.Repo, Workflow: d.Workflow, Action: d.Action,
		HeadRef: d.HeadRef, HeadSHA: d.HeadSHA, BaseRef: d.BaseRef, BaseSHA: d.BaseSHA, IssuedAt: d.IssuedAt, ReceivedAt: at(0), NextDueAt: at(0)}
	if !reflect.DeepEqual(recorded, want) {
		t.Fatalf("the recorded event = %+v, want %+v", recorded, want)
	}

	if got := record(t, pool, d, at(5)); got != cancel.EventUnchanged {
		t.Fatalf("a delivery of the open event again = %s, want unchanged", got)
	}
	if again := due(t, pool, at(5)); !reflect.DeepEqual(again, []cancel.Event{want}) {
		t.Fatalf("the open event after it was delivered again = %+v, want it as it was: %+v", again, want)
	}
	marker("guid-marker-1")
	notices = append(notices, notified())

	failed := claim(t, pool, at(10))
	if err := cancel.Persist(ctx, pool, failed.ID, failed.Owner, cancel.Progress{NextDueAt: at(15), First: &cancel.RefSnapshot{At: at(10), Base: "base-0"}}); err != nil {
		t.Fatal(err)
	}
	if err := cancel.Decide(ctx, pool, failed.ID, failed.Owner, at(11), cancel.OutcomeFailed); err != nil {
		t.Fatal(err)
	}
	if got := record(t, pool, d, at(20)); got != cancel.EventReopened {
		t.Fatalf("a delivery of the failed event again = %s, want reopened", got)
	}
	notices = append(notices, notified())
	reopened := want
	reopened.ReceivedAt, reopened.NextDueAt = at(20), at(20)
	if again := due(t, pool, at(20)); !reflect.DeepEqual(again, []cancel.Event{reopened}) {
		t.Fatalf("the failed event delivered again = %+v, want it open, due at its receipt, with no reads: %+v", again, reopened)
	}

	handedOff := claim(t, pool, at(21))
	if err := cancel.Decide(ctx, pool, handedOff.ID, handedOff.Owner, at(22), cancel.OutcomeHandedOff); err != nil {
		t.Fatal(err)
	}
	if got := record(t, pool, d, at(30)); got != cancel.EventReopened {
		t.Fatalf("a delivery of the handed-off event again = %s, want reopened", got)
	}
	notices = append(notices, notified())

	cancelled := claim(t, pool, at(31))
	if err := cancel.Decide(ctx, pool, cancelled.ID, cancelled.Owner, at(32), cancel.OutcomeCancelled); err != nil {
		t.Fatal(err)
	}
	if got := record(t, pool, d, at(40)); got != cancel.EventUnchanged {
		t.Fatalf("a delivery of the cancelled event again = %s, want unchanged", got)
	}
	if outcome := decision(t, pool, recorded.ID); outcome != string(cancel.OutcomeCancelled) {
		t.Fatalf("the cancelled event delivered again is %q, want still cancelled", outcome)
	}

	keptDelivery := delivery("guid-kept")
	record(t, pool, keptDelivery, at(50))
	notices = append(notices, notified())
	kept := claim(t, pool, at(50))
	if err := cancel.Decide(ctx, pool, kept.ID, kept.Owner, at(51), cancel.OutcomeKept); err != nil {
		t.Fatal(err)
	}
	if got := record(t, pool, keptDelivery, at(60)); got != cancel.EventUnchanged {
		t.Fatalf("a delivery of the kept event again = %s, want unchanged", got)
	}
	if outcome := decision(t, pool, kept.ID); outcome != string(cancel.OutcomeKept) {
		t.Fatalf("the kept event delivered again is %q, want still kept", outcome)
	}

	second := d
	second.Workflow = "merge.yml"
	if got := record(t, pool, second, at(70)); got != cancel.EventInserted {
		t.Fatalf("the delivery for its repository's second workflow = %s, want inserted", got)
	}
	notices = append(notices, notified())
	marker("guid-marker-2")
	notices = append(notices, notified())

	wantNotices := []string{testRepo, "acme/gadgets", testRepo, testRepo, testRepo, testRepo, "acme/gadgets"}
	if !slices.Equal(notices, wantNotices) {
		t.Fatalf("the notifications = %q, want %q: one for each insert and reopen, none for a delivery left as it stands", notices, wantNotices)
	}
	var count int
	if err := pool.QueryRow(ctx, `select count(*) from merge_group_cancel_events where delivery_key = $1`, d.Key).Scan(&count); err != nil || count != 2 {
		t.Fatalf("the events of delivery %s = %d (%v), want one for each of its two workflows", d.Key, count, err)
	}
}

// Two claims made at once never take one event: one takes it and the other takes nothing. A claim
// skips an event whose row another transaction holds locked rather than waiting for it, and takes
// the next due one.
func TestOneOfTwoConcurrentClaimersTakesTheEvent(t *testing.T) {
	t.Parallel()
	pool, ctx := openPool(t)
	for round := range 20 {
		d := delivery(fmt.Sprintf("guid-%d", round))
		now := at(round)
		record(t, pool, d, now)
		start := make(chan struct{})
		var (
			wg      sync.WaitGroup
			claimed [2]cancel.Claimed
			took    [2]bool
			errs    [2]error
		)
		for i := range 2 {
			wg.Go(func() {
				<-start
				claimed[i], took[i], errs[i] = cancel.Claim(ctx, pool, claimer, now, now.Add(30*time.Second), now.Add(time.Minute))
			})
		}
		close(start)
		wg.Wait()
		if errs[0] != nil || errs[1] != nil || took[0] == took[1] {
			t.Fatalf("round %d: two claims at once took %t and %t (%v, %v); want exactly one", round, took[0], took[1], errs[0], errs[1])
		}
		winner := claimed[0]
		if took[1] {
			winner = claimed[1]
		}
		if winner.GUID != d.GUID || winner.Owner == "" || winner.PreviousOwner != "" {
			t.Fatalf("round %d: the winner took %+v, want %s held under a fresh token", round, winner, d.GUID)
		}
		if err := cancel.Decide(ctx, pool, winner.ID, winner.Owner, now, cancel.OutcomeKept); err != nil {
			t.Fatal(err)
		}
	}

	locked, free := delivery("guid-locked"), delivery("guid-free")
	record(t, pool, locked, at(100))
	record(t, pool, free, at(101))
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, `select 1 from merge_group_cancel_events where delivery_key = $1 for update`, locked.Key); err != nil {
		t.Fatal(err)
	}
	bounded, stop := context.WithTimeout(ctx, 20*time.Second)
	defer stop()
	skipped, ok, err := cancel.Claim(bounded, pool, claimer, at(110), at(140), at(170))
	if err != nil || !ok || skipped.GUID != free.GUID {
		t.Fatalf("a claim beside a locked row took %+v, %t, %v; want %s, the next due event, at once", skipped, ok, err, free.GUID)
	}
	refuseClaim(t, pool, at(110), "the one event no pass holds is locked")
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if unlocked := claim(t, pool, at(110)); unlocked.GUID != locked.GUID {
		t.Fatalf("the claim once the lock was gone took %s, want %s", unlocked.GUID, locked.GUID)
	}
}

// Another pass takes a held event over only once both its claim and its request deadline have
// passed, whichever ends first, and draws a token of its own; every write of the pass it took the
// event from is then refused, and changes nothing.
func TestATakeoverWaitsUntilBothTheClaimAndTheRequestDeadlineHavePassed(t *testing.T) {
	t.Parallel()
	pool, ctx := openPool(t)
	if _, _, err := cancel.Claim(ctx, pool, claimer, at(0), at(0), at(60)); err == nil {
		t.Fatal("a claim that expires at once was taken, want it refused")
	}
	record(t, pool, delivery("guid-a"), at(0))
	first, ok, err := cancel.Claim(ctx, pool, claimer, at(0), at(30), at(60))
	if err != nil || !ok || first.Owner == "" || first.PreviousOwner != "" {
		t.Fatalf("the first claim = %+v, %t, %v; want the event under a fresh token", first, ok, err)
	}
	refuseClaim(t, pool, at(10), "the claim has not expired")
	refuseClaim(t, pool, at(45), "the claim expired at 30 s, but its requests may run until 60 s")
	second, ok, err := cancel.Claim(ctx, pool, claimer, at(60), at(1000), at(1000))
	if err != nil || !ok || second.ID != first.ID || second.PreviousOwner != first.Owner || second.Owner == first.Owner {
		t.Fatalf("the claim at the request deadline = %+v, %t, %v; want the event taken over from %s under a token of its own", second, ok, err, first.Owner)
	}

	record(t, pool, delivery("guid-b"), at(0))
	b, ok, err := cancel.Claim(ctx, pool, claimer, at(61), at(200), at(80))
	if err != nil || !ok || b.GUID != "guid-b" {
		t.Fatalf("the claim of guid-b = %+v, %t, %v", b, ok, err)
	}
	refuseClaim(t, pool, at(100), "guid-b's request deadline has passed, but its claim lasts until 200 s")
	if took := claim(t, pool, at(200)); took.ID != b.ID || took.PreviousOwner != b.Owner {
		t.Fatalf("the claim at 200 s took %+v, want guid-b from %s", took, b.Owner)
	}

	stale := []struct {
		name  string
		write func() error
	}{
		{"persist", func() error {
			return cancel.Persist(ctx, pool, first.ID, first.Owner, cancel.Progress{NextDueAt: at(999), First: &cancel.RefSnapshot{At: at(999)}})
		}},
		{"decide", func() error { return cancel.Decide(ctx, pool, first.ID, first.Owner, at(999), cancel.OutcomeKept) }},
		{"release", func() error { return cancel.Release(ctx, pool, first.ID, first.Owner) }},
		{"renew", func() error { return cancel.Renew(ctx, pool, first.ID, first.Owner, at(61), at(999), at(999)) }},
		{"attempt", func() error {
			_, _, err := cancel.RecordAttempt(ctx, pool, first.ID, first.Owner, 1, cancel.Call{}, at(61))
			return err
		}},
		{"mark unknown", func() error {
			_, err := cancel.MarkUnknown(ctx, pool, first.ID, first.Owner)
			return err
		}},
	}
	for _, write := range stale {
		if err := write.write(); !errors.Is(err, cancel.ErrNotOwner) {
			t.Errorf("the stale owner's %s = %v, want ErrNotOwner", write.name, err)
		}
	}
	events := due(t, pool, at(999))
	if len(events) != 2 || events[0].ID != first.ID || events[0].Owner != second.Owner || events[0].NextDueAt != at(0) || events[0].First != nil {
		t.Fatalf("the events after the stale owner's writes = %+v, want guid-a held by %s as it was", events, second.Owner)
	}
	if err := cancel.Decide(ctx, pool, second.ID, second.Owner, at(61), cancel.OutcomeKept); err != nil {
		t.Fatalf("the owner's decision: %v", err)
	}
	if err := cancel.Decide(ctx, pool, second.ID, second.Owner, at(62), "pending"); err == nil || errors.Is(err, cancel.ErrNotOwner) {
		t.Fatalf("a decision of no outcome = %v, want it refused as no outcome", err)
	}
}

// A renewal extends a live claim and its request deadline, never earlier than they were. It is
// refused once the claim has expired, whether or not another pass has taken the event yet, and to
// a pass whose event another has taken.
func TestARenewalByAStaleOwnerIsRefused(t *testing.T) {
	t.Parallel()
	pool, ctx := openPool(t)
	record(t, pool, delivery("guid-a"), at(0))
	first := claim(t, pool, at(0))
	if err := cancel.Renew(ctx, pool, first.ID, first.Owner, at(20), at(50), at(80)); err != nil {
		t.Fatalf("a renewal of a live claim: %v", err)
	}
	if err := cancel.Renew(ctx, pool, first.ID, first.Owner, at(25), at(40), at(70)); err != nil {
		t.Fatalf("a renewal to earlier times: %v", err)
	}
	if events := due(t, pool, at(25)); len(events) != 1 || events[0].ClaimExpiresAt != at(50) || events[0].RequestDeadline != at(80) {
		t.Fatalf("the claim after a renewal to earlier times = %+v, want it to expire at 50 s with its requests ending by 80 s", events)
	}
	if err := cancel.Renew(ctx, pool, first.ID, first.Owner, at(50), at(90), at(120)); !errors.Is(err, cancel.ErrNotOwner) {
		t.Fatalf("a renewal as the claim expires = %v, want ErrNotOwner", err)
	}
	refuseClaim(t, pool, at(79), "the claim expired at 50 s, but its requests may run until 80 s")
	second := claim(t, pool, at(80))
	if err := cancel.Renew(ctx, pool, first.ID, first.Owner, at(81), at(120), at(150)); !errors.Is(err, cancel.ErrNotOwner) {
		t.Fatalf("the stale owner's renewal = %v, want ErrNotOwner", err)
	}
	if err := cancel.Renew(ctx, pool, second.ID, second.Owner, at(90), at(120), at(150)); err != nil {
		t.Fatalf("the owner's renewal: %v", err)
	}
}

// A release leaves the event open and held by no pass, and notifies cancel.Channel once, naming the
// event's repository, in the same statement, so a worker of another process claims it at once,
// before the released claim's expiry and request deadline. A release by a token that does not hold
// the event is refused, changes nothing and notifies nothing.
func TestAReleaseNotifiesTheChannelWithTheEventsRepository(t *testing.T) {
	t.Parallel()
	pool, ctx := openPool(t)
	notified := listen(t, pool)
	// A marker of another repository, never due in this test, whose notification follows each
	// step, so a notification a step made in error, or a second one it made, comes before it.
	marker := func(guid string) {
		t.Helper()
		m := delivery(guid)
		m.Repo = "acme/gadgets"
		record(t, pool, m, at(1_000_000))
		if got := notified(); got != "acme/gadgets" {
			t.Fatalf("the notification before marker %s = %q, want the marker's own acme/gadgets: the step before it notified in error", guid, got)
		}
	}
	record(t, pool, delivery("guid-a"), at(0))
	if got := notified(); got != testRepo {
		t.Fatalf("the delivery's notification = %q, want acme/widgets", got)
	}
	held := claim(t, pool, at(0))

	if err := cancel.Release(ctx, pool, held.ID, "a token that holds nothing"); !errors.Is(err, cancel.ErrNotOwner) {
		t.Fatalf("a release by a token that does not hold the event = %v, want ErrNotOwner", err)
	}
	marker("guid-marker-1")
	if events := due(t, pool, at(0)); len(events) != 1 || events[0].Owner != held.Owner {
		t.Fatalf("the event after a refused release = %+v, want it still held by %s", events, held.Owner)
	}

	if err := cancel.Release(ctx, pool, held.ID, held.Owner); err != nil {
		t.Fatalf("the owner's release: %v", err)
	}
	if got := notified(); got != testRepo {
		t.Fatalf("the release's notification = %q, want the event's repository, acme/widgets", got)
	}
	marker("guid-marker-2")
	if events := due(t, pool, at(0)); len(events) != 1 || events[0].Owner != "" || !events[0].ClaimExpiresAt.IsZero() || !events[0].RequestDeadline.IsZero() {
		t.Fatalf("the released event = %+v, want it open and held by no pass", events)
	}
	if again := claim(t, pool, at(1)); again.ID != held.ID || again.PreviousOwner != "" {
		t.Fatalf("the claim at 1 s took %+v, want the released event, held by no pass, before its old claim expired at 30 s", again)
	}

	if err := cancel.Release(ctx, pool, held.ID, held.Owner); !errors.Is(err, cancel.ErrNotOwner) {
		t.Fatalf("a second release by the released token = %v, want ErrNotOwner", err)
	}
	marker("guid-marker-3")
}

// A force-cancel GitHub answered 202 or 409 is never asked again, by the pass that asked, by a
// pass that took the event over, or by another event's pass, even on the row exactly as it stands.
// One answered another status, or not answered, is asked again; one whose request has not been
// answered refuses a second; and none is asked after its pass's claim or request deadline has
// passed.
func TestAnAcceptedForceCancelIsNeverAskedAgain(t *testing.T) {
	t.Parallel()
	for _, status := range []int{202, 409} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			t.Parallel()
			pool, ctx := openPool(t)
			record(t, pool, delivery("guid-a"), at(0))
			owner := claim(t, pool, at(0))
			call, recorded, err := cancel.RecordAttempt(ctx, pool, owner.ID, owner.Owner, 100, cancel.Call{}, at(1))
			wantCall := cancel.Call{Repo: testRepo, RunID: 100, GUID: "guid-a", State: cancel.CallAttempting, Owner: owner.Owner, AttemptedAt: at(1)}
			if err != nil || !recorded || utcCall(call) != wantCall {
				t.Fatalf("the first attempt = %+v, %t, %v; want %+v recorded", call, recorded, err, wantCall)
			}
			if answered, err := cancel.RecordAnswer(ctx, pool, testRepo, 100, owner.Owner, status, at(2)); err != nil || !answered {
				t.Fatalf("record the answer %d: %t, %v", status, answered, err)
			}
			refused := func(who string, id int64, token string, now time.Time) {
				t.Helper()
				call, recorded, err := cancel.RecordAttempt(ctx, pool, id, token, 100, observed(t, pool, 100), now)
				if err != nil || recorded || !call.Accepted() || call.Status != status || call.Owner != owner.Owner {
					t.Fatalf("%s's attempt after a %d = %+v, %t, %v; want it refused with the accepted call", who, status, call, recorded, err)
				}
			}
			refused("the same pass", owner.ID, owner.Owner, at(3))
			record(t, pool, delivery("guid-b"), at(4))
			other := claim(t, pool, at(4))
			refused("another event's pass", other.ID, other.Owner, at(5))
			takeover := claim(t, pool, at(60))
			if takeover.ID != owner.ID {
				t.Fatalf("the claim at 60 s took %s, want guid-a", takeover.GUID)
			}
			refused("the pass that took the event over", takeover.ID, takeover.Owner, at(61))
			wantRow := cancel.Call{Repo: testRepo, RunID: 100, GUID: "guid-a", State: cancel.CallAnswered, Owner: owner.Owner,
				AttemptedAt: at(1), Status: status, AnsweredAt: at(2)}
			if rows := calls(t, pool, 100); !slices.Equal(rows, []cancel.Call{wantRow}) {
				t.Fatalf("the call rows = %+v, want %+v", rows, wantRow)
			}
		})
	}

	t.Run("another answer, no answer, and an attempt in flight", func(t *testing.T) {
		t.Parallel()
		pool, ctx := openPool(t)
		record(t, pool, delivery("guid-a"), at(0))
		owner := claim(t, pool, at(0))
		attempt := func(now time.Time) (cancel.Call, bool) {
			t.Helper()
			call, recorded, err := cancel.RecordAttempt(ctx, pool, owner.ID, owner.Owner, 100, observed(t, pool, 100), now)
			if err != nil {
				t.Fatalf("attempt at %s: %v", now, err)
			}
			return call, recorded
		}
		if _, recorded := attempt(at(1)); !recorded {
			t.Fatal("the first attempt was refused")
		}
		if answered, err := cancel.RecordAnswer(ctx, pool, testRepo, 100, owner.Owner, 500, at(2)); err != nil || !answered {
			t.Fatalf("record a 500: %t, %v", answered, err)
		}
		if _, recorded := attempt(at(3)); !recorded {
			t.Fatal("a call answered 500 was not asked again")
		}
		if answered, err := cancel.RecordAnswer(ctx, pool, testRepo, 100, owner.Owner, 0, at(4)); err != nil || !answered {
			t.Fatalf("record no answer: %t, %v", answered, err)
		}
		if rows := calls(t, pool, 100); len(rows) != 1 || rows[0].State != cancel.CallUnknown || rows[0].Status != 0 || rows[0].AnsweredAt != at(4) {
			t.Fatalf("the call with no answer = %+v, want it unknown", rows)
		}
		if _, recorded := attempt(at(5)); !recorded {
			t.Fatal("a call with no answer was not asked again")
		}
		if inFlight, recorded := attempt(at(6)); recorded || inFlight.State != cancel.CallAttempting || inFlight.AttemptedAt.UTC() != at(5) {
			t.Fatalf("an attempt beside one in flight = %+v, %t; want it refused with the call attempting since 5 s", inFlight, recorded)
		}
		if _, _, err := cancel.RecordAttempt(ctx, pool, owner.ID, owner.Owner, 101, cancel.Call{}, at(30)); !errors.Is(err, cancel.ErrNotOwner) {
			t.Fatalf("an attempt as the claim expires = %v, want ErrNotOwner", err)
		}
		record(t, pool, delivery("guid-b"), at(0))
		late, ok, err := cancel.Claim(ctx, pool, claimer, at(1), at(100), at(20))
		if err != nil || !ok || late.GUID != "guid-b" {
			t.Fatalf("claim guid-b: %+v, %t, %v", late, ok, err)
		}
		if _, _, err := cancel.RecordAttempt(ctx, pool, late.ID, late.Owner, 102, cancel.Call{}, at(20)); !errors.Is(err, cancel.ErrNotOwner) {
			t.Fatalf("an attempt at the request deadline = %v, want ErrNotOwner", err)
		}
	})
}

// A pass that takes an event over marks unknown each call its delivery's earlier pass left
// attempting, and leaves an answered call, and a call another live pass is attempting, as they
// stand. The old pass's late answer is refused once the new one has asked again.
func TestATakeoverMarksThePriorAttemptUnknown(t *testing.T) {
	t.Parallel()
	pool, ctx := openPool(t)
	d := delivery("guid-a")
	other := d
	other.Workflow = "merge.yml"
	record(t, pool, d, at(0))
	record(t, pool, other, at(0))
	first := claim(t, pool, at(0))
	live, ok, err := cancel.Claim(ctx, pool, claimer, at(1), at(1000), at(1000))
	if err != nil || !ok || first.Workflow != testWorkflow || live.Workflow != "merge.yml" {
		t.Fatalf("the claims took %+v and %+v (%t, %v), want the delivery's two events", first, live, ok, err)
	}
	for _, run := range []int64{7, 8} {
		if _, recorded, err := cancel.RecordAttempt(ctx, pool, first.ID, first.Owner, run, cancel.Call{}, at(2)); err != nil || !recorded {
			t.Fatalf("attempt run %d: %t, %v", run, recorded, err)
		}
	}
	if answered, err := cancel.RecordAnswer(ctx, pool, testRepo, 8, first.Owner, 202, at(3)); err != nil || !answered {
		t.Fatalf("answer run 8: %t, %v", answered, err)
	}
	if _, recorded, err := cancel.RecordAttempt(ctx, pool, live.ID, live.Owner, 9, cancel.Call{}, at(3)); err != nil || !recorded {
		t.Fatalf("attempt run 9: %t, %v", recorded, err)
	}

	second := claim(t, pool, at(60))
	if second.ID != first.ID || second.PreviousOwner != first.Owner {
		t.Fatalf("the takeover took %+v, want the ci.yaml event from %s", second, first.Owner)
	}
	marked, err := cancel.MarkUnknown(ctx, pool, second.ID, second.Owner)
	if err != nil {
		t.Fatal(err)
	}
	wantMarked := cancel.Call{Repo: testRepo, RunID: 7, GUID: "guid-a", State: cancel.CallUnknown, Owner: first.Owner, AttemptedAt: at(2)}
	if len(marked) != 1 || marked[0].RunID != 7 || marked[0].State != cancel.CallUnknown || marked[0].Owner != first.Owner || !marked[0].AttemptedAt.Equal(at(2)) {
		t.Fatalf("the calls marked unknown = %+v, want %+v alone", marked, wantMarked)
	}
	rows := calls(t, pool, 7, 8, 9)
	if len(rows) != 3 || rows[0] != wantMarked || rows[1].State != cancel.CallAnswered || rows[1].Status != 202 ||
		rows[2].State != cancel.CallAttempting || rows[2].Owner != live.Owner {
		t.Fatalf("the call rows after the takeover = %+v, want run 7 unknown, run 8 answered 202 and run 9 still attempting under its live pass", rows)
	}
	if again, err := cancel.MarkUnknown(ctx, pool, second.ID, second.Owner); err != nil || len(again) != 0 {
		t.Fatalf("a second mark = %+v, %v; want nothing left to mark", again, err)
	}
	if _, recorded, err := cancel.RecordAttempt(ctx, pool, second.ID, second.Owner, 7, marked[0], at(61)); err != nil || !recorded {
		t.Fatalf("the new pass's attempt of the unknown call: %t, %v", recorded, err)
	}
	if answered, err := cancel.RecordAnswer(ctx, pool, testRepo, 7, first.Owner, 202, at(62)); err != nil || answered {
		t.Fatalf("the old pass's late answer = %t, %v; want it refused, since the new pass has asked since", answered, err)
	}
	if answered, err := cancel.RecordAnswer(ctx, pool, testRepo, 7, second.Owner, 409, at(62)); err != nil || !answered {
		t.Fatalf("the new pass's answer: %t, %v", answered, err)
	}
}

// A pass records its attempt of a run's force-cancel only on the run's row exactly as it read it
// (cancel.RecordAttempt, a compare-and-set): where it read no row, none may stand; where it read
// one, every column must stand as read, its attempt owner and times as well as its state. A row
// another pass inserted, attempted and left unknown again, answered or deleted since is never
// overwritten into a new attempt on that read: the refusal changes nothing and answers the row as
// it stands, on which the pass then records.
func TestAnAttemptIsRecordedOnlyOnTheRowAsThePassReadIt(t *testing.T) {
	t.Parallel()
	pool, ctx := openPool(t)
	for _, guid := range []string{"guid-a", "guid-b", "guid-c"} {
		record(t, pool, delivery(guid), at(0))
	}
	a, b, c := claim(t, pool, at(0)), claim(t, pool, at(0)), claim(t, pool, at(0))
	attempt := func(who cancel.Claimed, read cancel.Call, now time.Time) (cancel.Call, bool) {
		t.Helper()
		call, recorded, err := cancel.RecordAttempt(ctx, pool, who.ID, who.Owner, 100, read, now)
		if err != nil {
			t.Fatalf("%s's attempt at %s: %v", who.GUID, now, err)
		}
		return utcCall(call), recorded
	}
	recordOn := func(who cancel.Claimed, read cancel.Call, now time.Time) {
		t.Helper()
		if call, recorded := attempt(who, read, now); !recorded || call.State != cancel.CallAttempting || call.Owner != who.Owner || call.AttemptedAt != now {
			t.Fatalf("%s's attempt on %+v = %+v, %t; want it recorded attempting under its token at %s", who.GUID, read, call, recorded, now)
		}
	}
	answer := func(who cancel.Claimed, status int, now time.Time) cancel.Call {
		t.Helper()
		if answered, err := cancel.RecordAnswer(ctx, pool, testRepo, 100, who.Owner, status, now); err != nil || !answered {
			t.Fatalf("%s's answer %d: %t, %v", who.GUID, status, answered, err)
		}
		return observed(t, pool, 100)
	}
	refused := func(who cancel.Claimed, read cancel.Call, now time.Time, why string) {
		t.Helper()
		stands := observed(t, pool, 100)
		if call, recorded := attempt(who, read, now); recorded || call != stands {
			t.Fatalf("%s's attempt on %+v = %+v, %t; want it refused with the row as it stands, %+v: %s", who.GUID, read, call, recorded, stands, why)
		}
		if after := observed(t, pool, 100); after != stands {
			t.Fatalf("the row after %s's refused attempt = %+v, want it as it stood: %+v", who.GUID, after, stands)
		}
	}

	recordOn(a, cancel.Call{}, at(1))
	refused(b, cancel.Call{}, at(2), "b read no row, and a inserted one since")

	readByB := answer(a, 0, at(3))
	recordOn(c, readByB, at(4))
	unknownUnderC := answer(c, 0, at(5))
	if unknownUnderC.State != readByB.State {
		t.Fatalf("the row is %s, want it unknown again, as b read it", unknownUnderC.State)
	}
	refused(b, readByB, at(6), "b read the row unknown under a's attempt; it is unknown again, under c's attempt and times")

	readByB = unknownUnderC
	recordOn(c, unknownUnderC, at(7))
	if again := answer(c, 0, at(8)); again.State != readByB.State || again.Owner != readByB.Owner {
		t.Fatalf("the row is %+v, want it unknown again under c, as b read it", again)
	}
	refused(b, readByB, at(9), "b read the row unknown under c's attempt; it is unknown again under c, at another time")

	readByB = observed(t, pool, 100)
	recordOn(a, readByB, at(10))
	answer(a, 500, at(11))
	refused(b, readByB, at(12), "b read the row unknown; a has answered it 500 since")

	recordOn(b, observed(t, pool, 100), at(13))
	readByB = answer(b, 0, at(14))
	if _, err := pool.Exec(ctx, `delete from merge_group_cancel_calls where repo = $1 and run_id = 100`, testRepo); err != nil {
		t.Fatal(err)
	}
	refused(b, readByB, at(15), "b read a row that has been deleted since")
	recordOn(b, cancel.Call{}, at(16))
}

// A pass that leaves its event waiting for a later due time (cancel.Wait) keeps it held for its
// worker: the event's next due time and reads are persisted, and its claim and request deadline
// last until the hold Wait names, never earlier than they were. No other worker claims the event
// before that hold has passed, and each other worker reads the hold's end as its next due time;
// its own worker reads the due time and takes the event back then, under the same token and as no
// takeover. An event a pass of that worker holds with no wait, as one left to lapse, is taken back
// by no worker before its claim and request deadline have passed. A worker that never takes its
// event back, a stalled one, leaves it to another once the hold has passed, as a takeover. A wait
// by a token that does not hold the event is refused.
func TestALeftWaitingEventIsHeldForItsWorker(t *testing.T) {
	t.Parallel()
	pool, ctx := openPool(t)
	nextDue := func(worker string) time.Time {
		t.Helper()
		next, ok, err := cancel.NextDue(ctx, pool, worker)
		if err != nil || !ok {
			t.Fatalf("worker %s's next due time: %t, %v", worker, ok, err)
		}
		return next.UTC()
	}
	held := func() cancel.Event {
		t.Helper()
		events := due(t, pool, at(1000))
		if len(events) != 1 {
			t.Fatalf("the open events = %+v, want the one", events)
		}
		return events[0]
	}
	record(t, pool, delivery("guid-a"), at(0))
	first := claimAs(t, pool, "one", at(0))
	read := cancel.RefSnapshot{At: at(1), Base: "base-1"}
	if err := cancel.Wait(ctx, pool, first.ID, "a token that holds nothing", "one", cancel.Progress{NextDueAt: at(10)}, at(70)); !errors.Is(err, cancel.ErrNotOwner) {
		t.Fatalf("a wait by a token that does not hold the event = %v, want ErrNotOwner", err)
	}
	if err := cancel.Wait(ctx, pool, first.ID, first.Owner, "one", cancel.Progress{NextDueAt: at(10), First: &read}, at(70)); err != nil {
		t.Fatalf("worker one's wait: %v", err)
	}
	if waiting := held(); waiting.Owner != first.Owner || waiting.WaitingWorker != "one" || waiting.NextDueAt != at(10) ||
		waiting.ClaimExpiresAt != at(70) || waiting.RequestDeadline != at(70) || waiting.First == nil || *waiting.First != read {
		t.Fatalf("the waiting event = %+v, want it held by %s for worker one until 70 s, due at 10 s with its read", waiting, first.Owner)
	}
	if err := cancel.Wait(ctx, pool, first.ID, first.Owner, "one", cancel.Progress{NextDueAt: at(10)}, at(50)); err != nil {
		t.Fatalf("worker one's wait to an earlier hold: %v", err)
	}
	if waiting := held(); waiting.ClaimExpiresAt != at(70) || waiting.RequestDeadline != at(70) || waiting.First == nil {
		t.Fatalf("the event after a wait to an earlier hold = %+v, want its hold until 70 s and its read kept", waiting)
	}
	if next := nextDue("one"); next != at(10) {
		t.Fatalf("worker one's next due time = %s, want its waiting event's 10 s", next.Sub(t0))
	}
	if next := nextDue("two"); next != at(70) {
		t.Fatalf("worker two's next due time = %s, want worker one's hold's end, 70 s", next.Sub(t0))
	}
	refuseClaimAs(t, pool, "two", at(10), "worker one's hold lasts until 70 s")
	refuseClaimAs(t, pool, "two", at(69), "worker one's hold lasts until 70 s")
	back := claimAs(t, pool, "one", at(10))
	if back.ID != first.ID || back.Owner != first.Owner || back.PreviousOwner != "" || back.WaitingWorker != "" ||
		!back.ClaimExpiresAt.Equal(at(40)) || !back.RequestDeadline.Equal(at(70)) {
		t.Fatalf("worker one's claim at its due time = %+v, want its event back under %s, no takeover, held until 40 s with requests until 70 s", back, first.Owner)
	}

	refuseClaimAs(t, pool, "one", at(20), "worker one's pass holds the event with no wait, its claim until 40 s and its requests until 70 s")
	refuseClaimAs(t, pool, "two", at(69), "worker one's pass holds the event, its requests until 70 s")
	if next := nextDue("one"); next != at(70) {
		t.Fatalf("worker one's next due time with its pass holding the event = %s, want its claim's expiry and request deadline, 70 s", next.Sub(t0))
	}

	if err := cancel.Wait(ctx, pool, back.ID, back.Owner, "one", cancel.Progress{NextDueAt: at(80)}, at(100)); err != nil {
		t.Fatalf("worker one's second wait: %v", err)
	}
	refuseClaimAs(t, pool, "two", at(99), "worker one's hold lasts until 100 s")
	taken := claimAs(t, pool, "two", at(100))
	if taken.ID != first.ID || taken.PreviousOwner != first.Owner || taken.Owner == first.Owner || taken.WaitingWorker != "" {
		t.Fatalf("worker two's claim once worker one's hold passed = %+v, want the event taken over from %s under a token of its own", taken, first.Owner)
	}
	if err := cancel.Wait(ctx, pool, first.ID, first.Owner, "one", cancel.Progress{NextDueAt: at(200)}, at(300)); !errors.Is(err, cancel.ErrNotOwner) {
		t.Fatalf("the stalled worker's late wait = %v, want ErrNotOwner", err)
	}
}

// A stopping worker releases every event it left waiting (cancel.ReleaseWaiting): each is open and
// held by no pass, due at its own next due time, and the same statement notifies cancel.Channel
// with the events' repository. It leaves as they stand an event another worker left waiting and
// one its own pass holds with no wait, a claim left to lapse. Release and Decide end a wait too.
func TestAStoppingWorkerReleasesTheEventsItLeftWaiting(t *testing.T) {
	t.Parallel()
	pool, ctx := openPool(t)
	notified := listen(t, pool)
	// A marker of another repository, never due in this test, whose notification follows a step
	// that should notify nothing, so a notification that step made in error comes before it.
	marker := func(guid string) {
		t.Helper()
		m := delivery(guid)
		m.Repo = "acme/gadgets"
		record(t, pool, m, at(1_000_000))
		if got := notified(); got != "acme/gadgets" {
			t.Fatalf("the notification before marker %s = %q, want the marker's own acme/gadgets: the step before it notified in error", guid, got)
		}
	}
	for _, guid := range []string{"guid-a", "guid-b", "guid-c", "guid-d"} {
		record(t, pool, delivery(guid), at(0))
		if got := notified(); got != testRepo {
			t.Fatalf("the notification of %s = %q, want acme/widgets", guid, got)
		}
	}
	waitFor := func(worker string, next int) cancel.Claimed {
		t.Helper()
		held := claimAs(t, pool, worker, at(0))
		if err := cancel.Wait(ctx, pool, held.ID, held.Owner, worker, cancel.Progress{NextDueAt: at(next)}, at(next+60)); err != nil {
			t.Fatalf("worker %s's wait: %v", worker, err)
		}
		return held
	}
	a, b := waitFor("one", 10), waitFor("two", 20)
	lapsing := claimAs(t, pool, "one", at(0))
	d := waitFor("one", 30)
	byGUID := func() map[string]cancel.Event {
		t.Helper()
		events := map[string]cancel.Event{}
		for _, e := range due(t, pool, at(1000)) {
			events[e.GUID] = e
		}
		return events
	}

	if released, err := cancel.ReleaseWaiting(ctx, pool, "one"); err != nil || released != 2 {
		t.Fatalf("worker one's release = %d, %v; want its two waiting events", released, err)
	}
	if got := notified(); got != testRepo {
		t.Fatalf("the release's notification = %q, want acme/widgets", got)
	}
	marker("guid-marker-1")
	events := byGUID()
	for guid, next := range map[string]time.Time{a.GUID: at(10), d.GUID: at(30)} {
		if e := events[guid]; e.Owner != "" || e.WaitingWorker != "" || !e.ClaimExpiresAt.IsZero() || !e.RequestDeadline.IsZero() || e.NextDueAt != next {
			t.Fatalf("%s after worker one's release = %+v, want it held by no pass, due at %s", guid, e, next.Sub(t0))
		}
	}
	if e := events[b.GUID]; e.Owner != b.Owner || e.WaitingWorker != "two" {
		t.Fatalf("%s after worker one's release = %+v, want it still waiting for worker two under %s", b.GUID, e, b.Owner)
	}
	if e := events[lapsing.GUID]; e.Owner != lapsing.Owner || e.WaitingWorker != "" {
		t.Fatalf("%s after worker one's release = %+v, want its pass's claim left to lapse under %s", lapsing.GUID, e, lapsing.Owner)
	}
	if released, err := cancel.ReleaseWaiting(ctx, pool, "one"); err != nil || released != 0 {
		t.Fatalf("worker one's second release = %d, %v; want nothing left to release", released, err)
	}
	marker("guid-marker-2")

	if err := cancel.Release(ctx, pool, b.ID, b.Owner); err != nil {
		t.Fatalf("worker two's release of %s: %v", b.GUID, err)
	}
	if got := notified(); got != testRepo {
		t.Fatalf("the release's notification = %q, want acme/widgets", got)
	}
	if e := byGUID()[b.GUID]; e.Owner != "" || e.WaitingWorker != "" {
		t.Fatalf("%s after its release = %+v, want it held by no pass and waiting for no worker", b.GUID, e)
	}
	if err := cancel.Wait(ctx, pool, lapsing.ID, lapsing.Owner, "one", cancel.Progress{NextDueAt: at(40)}, at(100)); err != nil {
		t.Fatalf("worker one's wait of %s: %v", lapsing.GUID, err)
	}
	if err := cancel.Decide(ctx, pool, lapsing.ID, lapsing.Owner, at(41), cancel.OutcomeKept); err != nil {
		t.Fatalf("worker one's decision of %s: %v", lapsing.GUID, err)
	}
	var waiting *string
	if err := pool.QueryRow(ctx, `select waiting_worker from merge_group_cancel_events where id = $1`, lapsing.ID).Scan(&waiting); err != nil || waiting != nil {
		t.Fatalf("the decided event waits for %v (%v), want no worker", waiting, err)
	}
	if released, err := cancel.ReleaseWaiting(ctx, pool, "one"); err != nil || released != 0 {
		t.Fatalf("worker one's release after its decision = %d, %v; want nothing to release", released, err)
	}
	marker("guid-marker-3")
}

// The due events are the open events whose next due time has come, held or not, in the order they
// fell due; the next due time is the earliest time an open event can be claimed. A pass persists
// when its event is next due and its reads, and a read the event holds already is kept.
func TestTheDueEventsAndTheNextDueTime(t *testing.T) {
	t.Parallel()
	pool, ctx := openPool(t)
	nextDue := func() (time.Time, bool) {
		t.Helper()
		next, ok, err := cancel.NextDue(ctx, pool, claimer)
		if err != nil {
			t.Fatal(err)
		}
		return next.UTC(), ok
	}
	if _, ok := nextDue(); ok {
		t.Fatal("a next due time with no event")
	}
	record(t, pool, delivery("guid-a"), at(0))
	record(t, pool, delivery("guid-b"), at(10))
	guids := func(events []cancel.Event) []string {
		var names []string
		for _, e := range events {
			names = append(names, e.GUID)
		}
		return names
	}
	if got := guids(due(t, pool, at(0))); !slices.Equal(got, []string{"guid-a"}) {
		t.Fatalf("due at 0 s: %v", got)
	}
	if got := guids(due(t, pool, at(10))); !slices.Equal(got, []string{"guid-a", "guid-b"}) {
		t.Fatalf("due at 10 s: %v", got)
	}
	if next, ok := nextDue(); !ok || next != at(0) {
		t.Fatalf("the next due time = %s, %t; want 0 s", next, ok)
	}
	a := claim(t, pool, at(0))
	if next, _ := nextDue(); next != at(10) {
		t.Fatalf("the next due time with guid-a held until 60 s = %s, want guid-b's 10 s", next)
	}
	if held := due(t, pool, at(10)); len(held) != 2 || held[0].Owner != a.Owner {
		t.Fatalf("due at 10 s with guid-a held: %+v", held)
	}

	b := claim(t, pool, at(10))
	firstRead := cancel.RefSnapshot{At: at(10), Base: "base-1"}
	if err := cancel.Persist(ctx, pool, b.ID, b.Owner, cancel.Progress{NextDueAt: at(100), First: &firstRead}); err != nil {
		t.Fatal(err)
	}
	if err := cancel.Release(ctx, pool, b.ID, b.Owner); err != nil {
		t.Fatal(err)
	}
	if next, _ := nextDue(); next != at(60) {
		t.Fatalf("the next due time = %s, want 60 s, when guid-a's claim and request deadline have passed", next)
	}
	if got := guids(due(t, pool, at(99))); !slices.Equal(got, []string{"guid-a"}) {
		t.Fatalf("due at 99 s: %v, want guid-b due at 100 s", got)
	}
	// A pass decides with its own token after its claim expired, while no pass has taken it.
	if err := cancel.Decide(ctx, pool, a.ID, a.Owner, at(61), cancel.OutcomeKept); err != nil {
		t.Fatal(err)
	}
	if next, _ := nextDue(); next != at(100) {
		t.Fatalf("the next due time = %s, want guid-b's 100 s", next)
	}

	again := claim(t, pool, at(100))
	secondRead := cancel.RefSnapshot{At: at(105), Branch: "moved", Base: "base-2"}
	if err := cancel.Persist(ctx, pool, again.ID, again.Owner, cancel.Progress{NextDueAt: at(105),
		First: &cancel.RefSnapshot{At: at(100), Branch: "other", Base: "base-9"}, Second: &secondRead}); err != nil {
		t.Fatal(err)
	}
	persisted := due(t, pool, at(105))
	if len(persisted) != 1 || persisted[0].NextDueAt != at(105) || persisted[0].First == nil || *persisted[0].First != firstRead ||
		persisted[0].Second == nil || *persisted[0].Second != secondRead {
		t.Fatalf("guid-b after its second pass = %+v, want due at 105 s with its first read kept and its second persisted", persisted)
	}
	if err := cancel.Decide(ctx, pool, again.ID, again.Owner, at(106), cancel.OutcomeHandedOff); err != nil {
		t.Fatal(err)
	}
	if next, ok := nextDue(); ok {
		t.Fatalf("a next due time %s with every event decided", next)
	}
	if left := due(t, pool, at(1000)); len(left) != 0 {
		t.Fatalf("due events with every event decided: %+v", left)
	}
}

// The purge deletes each event received more than 72 hours ago that has no active attempt, and
// each call row older than that which is not attempting and which no event left standing names.
// It keeps an event whose call is attempting, one a live claim holds, one received again since,
// and the old call that event names, and a recent call no event names.
func TestPurgeKeepsACallARetainedEventNames(t *testing.T) {
	t.Parallel()
	pool, ctx := openPool(t)
	now := t0.Add(100 * time.Hour)
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	// step records guid at receivedAt, has a pass claim it at claimAt and attempt run, answer it
	// status (none for 0), and decide outcome (none for "").
	step := func(guid string, receivedAt, claimAt time.Time, run int64, status int, outcome cancel.Outcome) {
		t.Helper()
		record(t, pool, delivery(guid), receivedAt)
		owner := claim(t, pool, claimAt)
		if owner.GUID != guid {
			t.Fatalf("the claim at %s took %s, want %s", claimAt, owner.GUID, guid)
		}
		if _, recorded, err := cancel.RecordAttempt(ctx, pool, owner.ID, owner.Owner, run, cancel.Call{}, claimAt.Add(time.Second)); err != nil || !recorded {
			t.Fatalf("attempt run %d: %t, %v", run, recorded, err)
		}
		if status != 0 {
			if answered, err := cancel.RecordAnswer(ctx, pool, testRepo, run, owner.Owner, status, claimAt.Add(2*time.Second)); err != nil || !answered {
				t.Fatalf("answer run %d: %t, %v", run, answered, err)
			}
		}
		if outcome != "" {
			if err := cancel.Decide(ctx, pool, owner.ID, owner.Owner, claimAt.Add(3*time.Second), outcome); err != nil {
				t.Fatal(err)
			}
		}
	}
	step("guid-old", ago(73*time.Hour), ago(73*time.Hour), 1, 202, cancel.OutcomeKept)
	step("guid-recent-call", ago(73*time.Hour), ago(2*time.Hour), 4, 202, cancel.OutcomeKept)
	step("guid-reopened", ago(74*time.Hour), ago(74*time.Hour), 2, 409, cancel.OutcomeFailed)
	if got := record(t, pool, delivery("guid-reopened"), ago(time.Hour)); got != cancel.EventReopened {
		t.Fatalf("guid-reopened delivered again = %s", got)
	}
	record(t, pool, delivery("guid-held"), ago(75*time.Hour))
	if held, ok, err := cancel.Claim(ctx, pool, claimer, ago(time.Second), now.Add(30*time.Second), now.Add(time.Minute)); err != nil || !ok || held.GUID != "guid-held" {
		t.Fatalf("claim guid-held: %+v, %t, %v", held, ok, err)
	}
	step("guid-active", ago(80*time.Hour), ago(80*time.Hour), 3, 0, "")

	events, purgedCalls, err := cancel.Purge(ctx, pool, now)
	if err != nil || events != 2 || purgedCalls != 1 {
		t.Fatalf("the purge deleted %d events and %d calls (%v), want guid-old and guid-recent-call, and run 1", events, purgedCalls, err)
	}
	rows, err := pool.Query(ctx, `select source_guid from merge_group_cancel_events order by source_guid`)
	if err != nil {
		t.Fatal(err)
	}
	left, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"guid-active", "guid-held", "guid-reopened"}; !slices.Equal(left, want) {
		t.Fatalf("the events the purge kept = %v, want %v", left, want)
	}
	var runs []int64
	for _, call := range calls(t, pool, 1, 2, 3, 4) {
		runs = append(runs, call.RunID)
	}
	if want := []int64{2, 3, 4}; !slices.Equal(runs, want) {
		t.Fatalf("the calls the purge kept = %v, want %v: run 2, which guid-reopened names, run 3, attempting, and run 4, recent", runs, want)
	}
	if events, purgedCalls, err := cancel.Purge(ctx, pool, now); err != nil || events != 0 || purgedCalls != 0 {
		t.Fatalf("a second purge deleted %d events and %d calls (%v), want none", events, purgedCalls, err)
	}
}
