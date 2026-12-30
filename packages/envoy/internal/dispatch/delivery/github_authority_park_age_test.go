package delivery

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	authorityHandedBack = "dispatch delivery: a GitHub authority event was not applied; handing the envelope back"
	authorityParkFailed = "dispatch delivery: a GitHub authority delivery could not be parked past the cap; handing the envelope back, still holding an in-flight slot"
	authorityParked     = "dispatch delivery: a GitHub authority delivery was parked past the cap"
	authorityAgeUnknown = "dispatch delivery: neither the stream nor the envelope says when a GitHub authority envelope was received, so it cannot be parked; handing the envelope back"
)

// shiftIntakeClock gives the intakes of t a clock that reads the real time plus a shift, and
// returns the move of that shift and the clock's reading. Its timers and deadlines are the real
// clock's, so only a reading of the time moves with the shift, as the age of an envelope does
// (pastParkAge). A test sets a park age that real time does not reach within the test, an hour, and
// moves the shift by that age at the moment it chooses: before the move no delivery is past the
// park age, and after it each one is, however the broker or the machine schedules the deliveries.
func shiftIntakeClock(t *testing.T) (shift func(by time.Duration), now func() time.Time) {
	t.Helper()
	var shifted atomic.Int64
	now = func() time.Time { return time.Now().Add(time.Duration(shifted.Load())) }
	tuningFor(t).clock = clocktest.WithNow(clock.Real(), now)
	return func(by time.Duration) { shifted.Add(int64(by)) }, now
}

// loggedAge is the age a log record of the intake gives (its age field, in nanoseconds).
func loggedAge(t *testing.T, record map[string]any) time.Duration {
	t.Helper()
	age, ok := record["age"].(float64)
	if !ok {
		t.Fatalf("the log record %v gives no age", record)
	}
	return time.Duration(age)
}

// authorityRecords are the log records of message that name delivery guid, in the order logged.
func authorityRecords(records []map[string]any, guid, message string) []map[string]any {
	var found []map[string]any
	for _, record := range records {
		if record["delivery_guid"] == guid && record["msg"] == message {
			found = append(found, record)
		}
	}
	return found
}

// storedAt is the time the stream stored its message seq, by the NATS server's clock.
func storedAt(t *testing.T, client *bus.Client, seq uint64) time.Time {
	t.Helper()
	stored, err := client.JS().GetMsg(bus.Stream, seq)
	if err != nil {
		t.Fatalf("read message %d of the stream: %v", seq, err)
	}
	return stored.Time
}

func renameTable(t *testing.T, ctx context.Context, pool *store.Pool, from, to string) {
	t.Helper()
	if _, err := pool.Exec(ctx, `alter table `+from+` rename to `+to); err != nil {
		t.Fatalf("rename %s to %s: %v", from, to, err)
	}
}

// A GitHub authority envelope whose transaction keeps failing is handed back while it is younger
// than the park age, and parked and acknowledged once its age, the time since the stream stored it,
// reaches the park age, whatever count of deliveries its consumer gives it. Partway, the intake that
// delivers it stops and another takes the durable over; the take-over creates the consumer again,
// so the new consumer counts the envelope's deliveries from 1. The cap on deliveries is set past
// any count the test reaches, so only the envelope's age can park it. The transaction fails because
// github_repository_generations, which a privatized repository updates, is renamed away. The age
// reaches the park age when the test moves the intakes' clock (shiftIntakeClock), once the new
// consumer has handed the envelope back.
//
// Fails at 12dce21d, where only the consumer's delivery headWriteMaxDeliveries parks the envelope:
// it is never parked, and the ack floor never moves past it (awaitAcknowledged gives up).
func TestAGitHubAuthorityEnvelopeIsParkedOnceItsStreamAgeReachesTheParkAgeAcrossANewConsumer(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedAuthorityGeneration(t, ctx, pool)
	renameTable(t, ctx, pool, "github_repository_generations", "github_generations_away")
	logs := captureIntakeLogs(t)
	const parkAge = time.Hour
	tuningFor(t).envelopeParkAge = parkAge
	shift, _ := shiftIntakeClock(t)
	capHeadWriteDeliveriesAt(t, 1<<20)
	tuningFor(t).headWriteRedeliverAfter = 250 * time.Millisecond
	ackWaitPastTheRun(t)
	client := intakeTestClient(t)
	intakeOf := func() *Intake {
		return newIntake(tuningFor(t), client, pool, deliveryTestLeases(t, pool), noGitHubRequests(t), events.NewBroker(),
			loadedSettingsCache(t, ctx, pool), NewAttributor())
	}
	stopFirst := runIntake(t, intakeOf())
	awaitBoundDurable(t, client)
	envelope := authorityTestEnvelope(t, "parked-by-its-age", "privatized")
	if err := client.Publish(*envelope); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return len(authorityRecords(logs(), envelope.SourceEventID, authorityHandedBack)) >= 2 },
		func() string {
			return fmt.Sprintf("the first intake handed the envelope back fewer than twice: %v", logs())
		})
	first := deliveryConsumerInfo(t, client)
	stopFirst()
	if owed := owedRows(t, ctx, pool, envelope.SourceEventID); owed != 0 {
		t.Fatalf("the envelope was parked below the park age %s: %d rows owe it", parkAge, owed)
	}

	mark := len(logs())
	runIntake(t, intakeOf())
	second := awaitPushBound(t, client, first.Config.DeliverSubject, "the second intake never took the durable over")
	if !second.Created.After(first.Created) {
		t.Fatalf("control: the take-over kept the consumer created at %s (now created at %s), want it created again, so its deliveries count from 1",
			first.Created, second.Created)
	}
	waitFor(t, func() bool {
		return len(authorityRecords(logs()[mark:], envelope.SourceEventID, authorityHandedBack)) >= 1
	},
		func() string {
			return fmt.Sprintf("control: the new consumer never handed the envelope back below the park age: %v", logs()[mark:])
		})
	if owed := owedRows(t, ctx, pool, envelope.SourceEventID); owed != 0 {
		t.Fatalf("the new consumer parked the envelope below the park age %s: %d rows owe it", parkAge, owed)
	}
	shifted := len(logs())
	shift(parkAge)
	awaitAcknowledged(t, client)
	handedBack := authorityRecords(logs()[mark:], envelope.SourceEventID, authorityHandedBack)
	if delivery, _ := handedBack[0]["delivery"].(float64); delivery != 1 {
		t.Fatalf("control: the new consumer's first hand-back = %v, want its delivery 1", handedBack[0])
	}
	for _, record := range handedBack {
		if age := loggedAge(t, record); age >= parkAge {
			t.Errorf("the new consumer handed the envelope back at an age of %s, past the park age %s: %v", age, parkAge, record)
		}
	}
	parked := authorityRecords(logs()[shifted:], envelope.SourceEventID, authorityParked)
	if len(parked) != 1 || parked[0]["level"] != "ERROR" {
		t.Fatalf("the new consumer logged the park %v once its age passed the park age, want one ERROR line", parked)
	}
	if age := loggedAge(t, parked[0]); age < parkAge {
		t.Fatalf("the envelope was parked at an age of %s, want at least the park age %s", age, parkAge)
	}
	if owed := owedRows(t, ctx, pool, envelope.SourceEventID); owed != 1 {
		t.Fatalf("%d rows owe the envelope, want the one the park wrote", owed)
	}
}

// A GitHub authority envelope whose park fails past the park age, because delivery_owed_envelopes
// refuses its write, is handed back and holds the ack floor. The intake stops during that outage,
// the table takes writes again, and another intake takes the durable over, which creates the
// consumer again. The new consumer's first delivery parks the envelope and has it acknowledged:
// its age passed the park age before, and a new consumer's count does not hold it back. The age
// passes the park age when the test moves the intakes' clock (shiftIntakeClock), before the first
// intake's failed parks the test waits for, and a control reads that clock against the stream's
// time of the envelope before the take-over.
//
// Fails at 12dce21d, where a park needs the consumer's delivery headWriteMaxDeliveries (3 here):
// the new consumer hands the envelope back on its deliveries 1 and 2 and parks it on its delivery 3.
func TestAGitHubAuthorityEnvelopeWhoseParkFailedPastTheParkAgeIsParkedOnTheFirstDeliveryOfANewConsumer(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedAuthorityGeneration(t, ctx, pool)
	renameTable(t, ctx, pool, "github_repository_generations", "github_generations_away")
	renameTable(t, ctx, pool, "delivery_owed_envelopes", "delivery_owed_envelopes_away")
	logs := captureIntakeLogs(t)
	const parkAge = time.Hour
	tuningFor(t).envelopeParkAge = parkAge
	shift, intakeNow := shiftIntakeClock(t)
	capHeadWriteDeliveriesAt(t, 3)
	tuningFor(t).headWriteRedeliverAfter = 100 * time.Millisecond
	ackWaitPastTheRun(t)
	client := intakeTestClient(t)
	intakeOf := func() *Intake {
		return newIntake(tuningFor(t), client, pool, deliveryTestLeases(t, pool), noGitHubRequests(t), events.NewBroker(),
			loadedSettingsCache(t, ctx, pool), NewAttributor())
	}
	stopFirst := runIntake(t, intakeOf())
	awaitBoundDurable(t, client)
	envelope := authorityTestEnvelope(t, "park-failed-then-taken", "privatized")
	if err := client.Publish(*envelope); err != nil {
		t.Fatal(err)
	}
	last := streamLastSeq(t, client)
	stored := storedAt(t, client, last)
	waitFor(t, func() bool { return len(authorityRecords(logs(), envelope.SourceEventID, authorityHandedBack)) >= 1 },
		func() string {
			return fmt.Sprintf("the first intake never handed the envelope back below the park age: %v", logs())
		})
	shift(parkAge)
	if age := intakeNow().Sub(stored); age < parkAge {
		t.Fatalf("control: the intakes' clock reads the envelope %s old after the move, want at least the park age %s", age, parkAge)
	}
	waitFor(t, func() bool { return len(authorityRecords(logs(), envelope.SourceEventID, authorityParkFailed)) >= 2 },
		func() string {
			return fmt.Sprintf("the first intake did not fail to park the envelope twice: %v", logs())
		})
	first := deliveryConsumerInfo(t, client)
	if first.AckFloor.Stream >= last {
		t.Fatalf("the envelope was acknowledged while delivery_owed_envelopes could not keep it: %+v", first)
	}
	stopFirst()
	renameTable(t, ctx, pool, "delivery_owed_envelopes_away", "delivery_owed_envelopes")

	mark := len(logs())
	runIntake(t, intakeOf())
	second := awaitPushBound(t, client, first.Config.DeliverSubject, "the second intake never took the durable over")
	if !second.Created.After(first.Created) {
		t.Fatalf("control: the take-over kept the consumer created at %s (now created at %s), want it created again, so its deliveries count from 1",
			first.Created, second.Created)
	}
	awaitAcknowledged(t, client)
	later := logs()[mark:]
	handedBack := authorityRecords(later, envelope.SourceEventID, authorityHandedBack)
	parked := authorityRecords(later, envelope.SourceEventID, authorityParked)
	if len(handedBack) != 0 || len(parked) != 1 {
		t.Fatalf("the new consumer handed the envelope back %d times and parked it %d times, want no hand-back and one park: %v",
			len(handedBack), len(parked), later)
	}
	if deliveries, _ := parked[0]["deliveries"].(float64); deliveries != 1 {
		t.Fatalf("the park = %v, want it on the new consumer's delivery 1", parked[0])
	}
	if owed := owedRows(t, ctx, pool, envelope.SourceEventID); owed != 1 {
		t.Fatalf("%d rows owe the envelope, want the one the park wrote", owed)
	}
}

// A parkable authority delivery whose application exhausts its deadline can still write its
// debt and acknowledge on that delivery.
func TestAGitHubAuthorityEventPastTheParkAgeWhoseTransactionWaitsOnALockIsParkedOnThatDelivery(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedAuthorityGeneration(t, ctx, pool)
	logs := captureIntakeLogs(t)
	tuningFor(t).envelopeParkAge = time.Nanosecond
	redeliverHeadWritesSoon(t)
	tuningFor(t).messageTimeout = 2 * time.Second
	client := intakeTestClient(t)
	startIntake(t, newIntake(tuningFor(t), client, pool, deliveryTestLeases(t, pool), noGitHubRequests(t), events.NewBroker(),
		loadedSettingsCache(t, ctx, pool), NewAttributor()))
	awaitBoundDurable(t, client)
	before := deliveryConsumerInfo(t, client).Delivered.Consumer

	locker, lockerPID := oneConnectionPool(t, pool)
	locking, err := locker.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = locking.Rollback(context.Background()) })
	if _, err := locking.Exec(ctx, `lock table github_repository_generations in access exclusive mode`); err != nil {
		t.Fatalf("lock github_repository_generations: %v", err)
	}
	envelope := authorityTestEnvelope(t, "parked-past-a-lock", "privatized")
	if err := client.Publish(*envelope); err != nil {
		t.Fatal(err)
	}
	last := streamLastSeq(t, client)
	info := deliveryConsumerInfo(t, client)
	waitFor(t, func() bool {
		info = deliveryConsumerInfo(t, client)
		return info.Delivered.Consumer > before+1 || (info.AckFloor.Stream >= last && info.NumAckPending == 0)
	}, func() string {
		return fmt.Sprintf("the durable neither acknowledged the envelope nor delivered it again: %+v", info)
	})
	var locked bool
	if err := pool.QueryRow(ctx, `select exists (select 1 from pg_locks where relation = 'github_repository_generations'::regclass
		and mode = 'AccessExclusiveLock' and granted and pid = $1)`, lockerPID).Scan(&locked); err != nil || !locked {
		t.Fatalf("control: the other session holds its lock of github_repository_generations after the delivery: %t (%v), want true", locked, err)
	}
	if delivered := info.Delivered.Consumer - before; delivered != 1 || info.AckFloor.Stream < last {
		t.Fatalf("the durable delivered the envelope %d times and acknowledged through %d, want 1 delivery acknowledged through %d: the transaction that waited on the lock spent the delivery's budget",
			delivered, info.AckFloor.Stream, last)
	}
	if parked := authorityRecords(logs(), envelope.SourceEventID, authorityParked); len(parked) != 1 {
		t.Fatalf("logged the park %v, want one line", parked)
	}
	if owed := owedRows(t, ctx, pool, envelope.SourceEventID); owed != 1 {
		t.Fatalf("%d rows owe the envelope, want the one the park wrote", owed)
	}
}

func TestAnOldLiveRevocationHasTheFullMessageBudget(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	revocation := revocationWithExistingLinks(t, ctx, pool, "old-live-revocation-with-slow-statements")
	relinkRevokedUser(t, ctx, pool)
	if _, err := pool.Exec(ctx, `
		create function slow_revocation_statement() returns trigger language plpgsql as $$
		begin
			perform pg_sleep(1.3);
			return null;
		end $$;
		create trigger slow_revocation_update before update on github_connections
			for each statement execute function slow_revocation_statement();
		create trigger slow_revocation_delete before delete on github_reader_proofs
			for each statement execute function slow_revocation_statement()
	`); err != nil {
		t.Fatal(err)
	}

	const parkAge = time.Hour
	tuningFor(t).envelopeParkAge = parkAge
	tuningFor(t).messageTimeout = 4 * time.Second
	shift, now := shiftIntakeClock(t)
	shift(2 * parkAge)
	var githubCalls atomic.Int32
	github := newAppClient(t, githubtest.Spec{
		Record: func(*http.Request) { githubCalls.Add(1) },
		Handle: func(w http.ResponseWriter, r *http.Request) { githubtest.Unexpected(t, w, r) },
	})
	client := intakeTestClient(t)
	startIntake(t, newIntake(tuningFor(t), client, pool, deliveryTestLeases(t, pool), github, events.NewBroker(),
		loadedSettingsCache(t, ctx, pool), NewAttributor()))
	awaitBoundDurable(t, client)
	before := deliveryConsumerInfo(t, client).Delivered.Consumer
	if err := client.Publish(*revocation); err != nil {
		t.Fatal(err)
	}
	if age := now().Sub(storedAt(t, client, streamLastSeq(t, client))); age < parkAge {
		t.Fatalf("control: delivery age is %v, want it past %v", age, parkAge)
	}
	awaitAcknowledged(t, client)
	if delivered := deliveryConsumerInfo(t, client).Delivered.Consumer - before; delivered != 1 {
		t.Errorf("the intake acknowledged after %d deliveries, want one", delivered)
	}
	for _, subject := range []string{"does-not-link-again", "links-again"} {
		if state, token, proofs := revocationConnection(t, ctx, pool, subject); state != "reconnect_required" || token || proofs != 0 {
			t.Errorf("after the live revocation %s is %s with token=%t and %d proofs, want reconnect_required without a token or proofs",
				subject, state, token, proofs)
		}
	}
	if owed := owedRows(t, ctx, pool, revocation.SourceEventID); owed != 0 {
		t.Errorf("the intake parked %d revocation envelopes that fit within the full message budget", owed)
	}
	if got := githubCalls.Load(); got != 0 {
		t.Errorf("the live revocation made %d GitHub requests, want zero", got)
	}
}

func TestAParkedRevocationCutoffWaitsForAnInFlightPark(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	revocation := revocationWithExistingLinks(t, ctx, pool, "revocation-with-a-park-in-flight")
	revocation.IssuedAt = time.Now().Add(-2 * time.Hour).UnixMilli()
	if _, err := pool.Exec(ctx, `
		create function pause_authority_park() returns trigger language plpgsql as $$
		begin
			perform pg_advisory_xact_lock(481057000);
			return new;
		end $$;
		create trigger pause_authority_park before insert on delivery_owed_envelopes
			for each row execute function pause_authority_park()
	`); err != nil {
		t.Fatal(err)
	}
	gate, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = gate.Rollback(context.Background()) }()
	var gatePID uint32
	if err := gate.QueryRow(ctx, `select pg_backend_pid() from (select pg_advisory_xact_lock(481057000)) locked`).Scan(&gatePID); err != nil {
		t.Fatal(err)
	}
	parkingPool, parkingPID := oneConnectionPool(t, pool)
	applyingPool, applyingPID := oneConnectionPool(t, pool)
	intake := func(on *store.Pool) *Intake {
		return &Intake{pool: on, events: events.NewBroker(), attributor: NewAttributor(), heldDurable: heldDurable{tuning: tuningFor(t)}}
	}
	parking, applying := intake(parkingPool), intake(applyingPool)
	working, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	parked := make(chan bool, 1)
	go func() {
		msg := &natsgo.Msg{Subject: revocation.Topic, Sub: &natsgo.Subscription{}}
		parked <- !parking.githubAuthorityHandBack(working, msg, revocation, errGitHubAuthorityNotApplied)
	}()
	waiting := func(pid, blocker uint32) bool {
		var blocked bool
		if err := pool.QueryRow(ctx, `select $2 = any(pg_blocking_pids($1))`, pid, blocker).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		return blocked
	}
	waitFor(t, func() bool { return waiting(parkingPID, gatePID) },
		func() string { return "the live park never reached the held insert trigger" })
	if owed := owedRows(t, ctx, pool, revocation.SourceEventID); owed != 0 {
		t.Fatalf("control: the park is still in flight, but %d rows are already visible", owed)
	}
	relinkRevokedUser(t, ctx, pool)
	done := make(chan struct{})
	var routeErr error
	go func() {
		_, routeErr = applying.route(working, nil, revocation)
		close(done)
	}()
	waited := false
	waitFor(t, func() bool {
		select {
		case <-done:
			return true
		default:
			waited = waiting(applyingPID, parkingPID)
			return waited
		}
	}, func() string { return "the redelivery neither finished nor waited for the in-flight park" })
	if err := gate.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if !testwait.Receive(t, "the revocation to be parked", parked) {
		t.Fatal("the intake handed back the revocation after the park insert was released")
	}
	testwait.Receive(t, "the redelivery to finish", done)
	if routeErr != nil {
		t.Fatalf("route the revocation: %v", routeErr)
	}
	if !waited {
		t.Error("the redelivery applied before the earlier park was visible")
	}
	requireOnlyTheLinkAfterTheParkStands(t, ctx, pool, "the redelivery concurrent with the park")
}

func TestARevocationThatAlreadyAppliedDoesNotAcquireDebt(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	revocation := revocationWithExistingLinks(t, ctx, pool, "revocation-applied-before-a-retry-parked")
	revocation.IssuedAt = time.Now().Add(-2 * time.Hour).UnixMilli()
	relinkRevokedUser(t, ctx, pool)
	applyingPool, _ := oneConnectionPool(t, pool)
	parkingPool, _ := oneConnectionPool(t, pool)
	applying := &Intake{pool: applyingPool, events: events.NewBroker(), heldDurable: heldDurable{tuning: tuningFor(t)}}
	if _, err := applying.route(ctx, nil, revocation); err != nil {
		t.Fatal(err)
	}
	if state, token, proofs := revocationConnection(t, ctx, pool, "links-again"); state != "reconnect_required" || token || proofs != 0 {
		t.Fatalf("control: the applying intake left status=%s token=%t proofs=%d, want an applied revocation", state, token, proofs)
	}
	parking := &Intake{pool: parkingPool, heldDurable: heldDurable{tuning: tuningFor(t)}}
	msg := &natsgo.Msg{Subject: revocation.Topic, Sub: &natsgo.Subscription{}}
	if parking.githubAuthorityHandBack(ctx, msg, revocation, errGitHubAuthorityNotApplied) {
		t.Fatal("the intake handed back a delivery whose authority effect already committed")
	}
	if owed := owedRows(t, ctx, pool, revocation.SourceEventID); owed != 0 {
		t.Fatalf("the stale failed attempt created %d owed rows for an already applied delivery", owed)
	}
}

// A revocation whose cutoff read timed out on a locked owed table, and whose park then finds the
// row an earlier park wrote because the lock ended in between, is handed back, not acknowledged
// as parked before: the retry applies it with that park's cutoff.
//
// Fails at 612f50bc, where that park acknowledges the delivery and leaves the revocation to the
// reconcile.
func TestARevocationWhoseCutoffReadFailedIsHandedBackWhenItsParkFindsTheRow(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	revocation := parkARevocationThenLinkAgain(t, ctx, pool, "cutoff-unread-before-the-park")
	revocation.IssuedAt = time.Now().Add(-2 * time.Hour).UnixMilli()
	logs := captureIntakeLogs(t)
	tuningFor(t).messageTimeout = 2 * time.Second
	in := &Intake{pool: pool, events: events.NewBroker(), attributor: NewAttributor(), heldDurable: heldDurable{tuning: tuningFor(t)}}
	locked, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = locked.Rollback(context.Background()) }()
	if _, err := locked.Exec(ctx, `lock table delivery_owed_envelopes in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	handled, cause := in.route(ctx, nil, revocation)
	var cutoff *gitHubRevocationCutoffError
	if handled || !errors.Is(cause, errGitHubAuthorityNotApplied) || !errors.As(cause, &cutoff) {
		t.Fatalf("control: with the owed table locked the delivery returned handled=%t error=%v, want its cutoff read to fail", handled, cause)
	}
	if err := locked.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	msg := &natsgo.Msg{Subject: revocation.Topic, Sub: &natsgo.Subscription{}}
	if !in.githubAuthorityHandBack(ctx, msg, revocation, cause) {
		t.Fatalf("the delivery was acknowledged after its park found the earlier row, want it handed back: %v", logs())
	}
	if again := authorityRecords(logs(), revocation.SourceEventID, "dispatch delivery: a GitHub authority delivery was parked before; acknowledging it again"); len(again) != 0 {
		t.Fatalf("logged %v, want no acknowledgement of a delivery whose cutoff read failed", again)
	}
	if owed := owedRows(t, ctx, pool, revocation.SourceEventID); owed != 1 {
		t.Fatalf("%d rows owe the revocation, want the earlier park's row", owed)
	}
	if handled, err := in.route(ctx, nil, revocation); handled || err != nil {
		t.Fatalf("the retry after the hand-back: handled=%t error=%v", handled, err)
	}
	requireOnlyTheLinkAfterTheParkStands(t, ctx, pool, "the retry after the cutoff read failed")
}

// A delivery of a GitHub authority envelope whose stream metadata gives no time takes the
// envelope's age from its receipt by the listener (the envelope's IssuedAt): an envelope received
// longer ago than the park age is parked and acknowledged, one received since is handed back, and
// one that carries no receipt time is handed back with an ERROR line, since nothing says how old it
// is and a park sooner than the park age after its receipt would break the revocation cut-off. The
// metadata gives no time where the message has no reply subject, so it does not read, and where the
// reply subject's timestamp is not a number, which nats.go reads as the Unix epoch with no error.
// A reply subject whose timestamp is two hours old, for an envelope received now, parks it: the
// stream's time, where there is one, is the age's start. Each delivery carries what its metadata
// gives as a delivery of the intake does (Intake.withDeliveryMetadata).
//
// Fails at 12dce21d, where a delivery whose metadata does not read is handed back with a WARN line
// at a count of 0, whatever its receipt: the envelope received two hours ago is handed back, not
// parked.
func TestAGitHubAuthorityEnvelopeWithoutAStreamTimeIsAgedFromItsReceiptByTheListener(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	logs := captureIntakeLogs(t)
	const parkAge = time.Hour
	tuningFor(t).envelopeParkAge = parkAge
	in := &Intake{pool: pool, events: events.NewBroker(), attributor: NewAttributor(), heldDurable: heldDurable{tuning: tuningFor(t)}}
	cause := fmt.Errorf("%w: the authority transaction failed", errGitHubAuthorityNotApplied)
	twoHoursAgo := fmt.Sprint(time.Now().Add(-2 * time.Hour).UnixNano())
	for _, row := range []struct {
		delivery string
		stamp    string
		receipt  bool
		received time.Duration
		handBack bool
		message  string
		level    string
		owed     int
	}{
		{delivery: "no-metadata-received-two-hours-ago", receipt: true, received: 2 * time.Hour, message: authorityParked, level: "ERROR", owed: 1},
		{delivery: "no-metadata-received-now", receipt: true, handBack: true, message: authorityHandedBack, level: "WARN"},
		{delivery: "no-metadata-no-receipt", handBack: true, message: authorityAgeUnknown, level: "ERROR"},
		{delivery: "stored-two-hours-ago-received-now", stamp: twoHoursAgo, receipt: true, message: authorityParked, level: "ERROR", owed: 1},
		{delivery: "stamp-not-a-time-received-now", stamp: "notatime", receipt: true, handBack: true, message: authorityHandedBack, level: "WARN"},
		{delivery: "stamp-not-a-time-no-receipt", stamp: "notatime", handBack: true, message: authorityAgeUnknown, level: "ERROR"},
	} {
		envelope := authorityTestEnvelope(t, row.delivery, "privatized")
		envelope.IssuedAt = 0
		if row.receipt {
			envelope.IssuedAt = time.Now().Add(-row.received).UnixMilli()
		}
		msg := &natsgo.Msg{Subject: envelope.Topic, Sub: &natsgo.Subscription{}}
		if row.stamp != "" {
			msg.Reply = "$JS.ACK." + bus.Stream + ".delivery-under-test.1.7.1." + row.stamp + ".0"
		}
		meta, err := msg.Metadata()
		switch {
		case row.stamp == "" && err == nil:
			t.Fatalf("%s: control: a message with no reply subject reads its metadata", row.delivery)
		case row.stamp != "" && err != nil:
			t.Fatalf("%s: control: the reply subject %q does not read as metadata: %v", row.delivery, msg.Reply, err)
		case row.stamp == "notatime" && !meta.Timestamp.Equal(time.Unix(0, 0)):
			t.Fatalf("%s: control: the timestamp %q reads as %s, want the Unix epoch", row.delivery, row.stamp, meta.Timestamp)
		}
		delivered := in.withDeliveryMetadata(ctx, msg)
		mark := len(logs())
		if handBack := in.githubAuthorityHandBack(delivered, msg, envelope, cause); handBack != row.handBack {
			t.Fatalf("%s: the delivery handed the envelope back: %t, want %t: %v", row.delivery, handBack, row.handBack, logs()[mark:])
		}
		if records := authorityRecords(logs()[mark:], envelope.SourceEventID, row.message); len(records) != 1 || records[0]["level"] != row.level {
			t.Fatalf("%s: logged %v for %q, want one %s line: %v", row.delivery, records, row.message, row.level, logs()[mark:])
		}
		if owed := owedRows(t, ctx, pool, envelope.SourceEventID); owed != row.owed {
			t.Fatalf("%s: %d rows owe the envelope, want %d", row.delivery, owed, row.owed)
		}
	}
}
