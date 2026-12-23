package textversions

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/sessionanswers"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions/textversionstest"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestOneFillHoldsTheLeaseAndAnotherTakesOverWithinSixtySeconds runs the fill as two serving
// processes run it, each on a store of its own and on a fake clock of its own (Config.Clock), which
// its hold runs on too, and writes events while both are woken by each: the hold and the cursor row
// name the first process alone, which writes every event's rows, while the second stands by. No
// release wakes the standby, so only its ticker of standbyRetry brings a try: the test moves the
// standby's clock to each tick, ten times, one for each event, and each try finds the first's hold
// live and is refused. The first's clock never moves, so its hold is never renewed: its expiry is
// planted a day ahead once it holds, so the hold stays live on the database's clock however long a
// loaded machine takes over the ten tries. Then the first dies with its hold held: its pool closes,
// so no renewal and no release of its reaches the database, and its context ends, and the lapse
// its TTL would bring is planted (expires_at = now()). The second takes the hold at its first tick
// after the lapse, on its clock, and writes the next events, and the cursor row's holder, once it
// names the second, never names the first again.
//
// The 60 s of the name is a fact of the configuration, read from the constants and on no clock: a
// dead holder's hold lapses holdOptions.TTL after its last renewal, and a standby takes a lapsed
// hold at its next tick, within standbyRetry. Each wait is on its fact, bounded by the test
// binary's deadline alone: each tick armed, the take, and the rows, which wait on the event horizon
// (textversionstest.AwaitRows).
func TestOneFillHoldsTheLeaseAndAnotherTakesOverWithinSixtySeconds(t *testing.T) {
	t.Parallel()
	if holdOptions.TTL+standbyRetry > time.Minute {
		t.Fatalf("holdOptions.TTL %v and standbyRetry %v: a standby may take a dead holder's hold more than 60 s after its death",
			holdOptions.TTL, standbyRetry)
	}
	database := storetest.Open(t)
	textversionstest.SeedIssue(t, database)
	broker := events.NewBroker()
	first := startFillWith(t, storetest.SecondProcess(t, database), nil, true, func(config *Config) { config.Clock = clocktest.New(fakeStart) })
	firstHolder := awaitLiveHolder(t, database, "a fill to take the hold")
	plantHoldExpiry(t, database, firstHolder, 24*time.Hour)
	standbyClock := clocktest.New(fakeStart)
	second := startFillWith(t, storetest.SecondProcess(t, database), nil, true, func(config *Config) { config.Clock = standbyClock })
	second.AwaitLine(t, standingByMessage)
	tick := fakeStart.Add(standbyRetry)
	standbyClock.AwaitArmedAt(t, "the standby's first tick, standbyRetry after it stood by", tick)

	var holders cursorHolders
	var ids []int64
	for range 10 {
		ids = append(ids, commitComment(t, database, broker, textversionstest.Issue).id)
		first.Wake()
		second.Wake()
		holders.sample(t, database)
		standbyClock.Set(tick)
		nextTick := tick.Add(standbyRetry)
		testwait.Until(t, fmt.Sprintf("the standby's try at its tick %s to be refused and arm its next tick", tick.Format(time.RFC3339)),
			func() (string, bool) {
				if live := liveHolder(t, database); live != firstHolder {
					t.Fatalf("while both fills run, the hold names %q after the standby's try at its tick %s; want the first's, %s",
						live, tick.Format(time.RFC3339), firstHolder)
				}
				armed := standbyClock.Armed()
				return fmt.Sprintf("the standby's clock holds %v", armed), slices.ContainsFunc(armed, nextTick.Equal)
			})
		tick = nextTick
	}
	textversionstest.AwaitRows(t, database, ids, func() { holders.sample(t, database) })
	if got := holders.read; len(got) != 1 || got[0] != firstHolder {
		t.Fatalf("while both fills ran the cursor row named %v; want the first's holder %s alone", got, firstHolder)
	}
	if second.Logged(t, batchMessage) {
		t.Fatalf("the standby wrote a batch while the first held the hold:\n%s", second.Log())
	}

	first.db.Pool.Close()
	first.Stop(t)
	plantHoldExpiry(t, database, firstHolder, 0)
	var next []int64
	for range 3 {
		next = append(next, commitComment(t, database, broker, textversionstest.Issue).id)
	}
	second.Wake()
	if live := liveHolder(t, database); live != "" || second.Logged(t, tookHoldMessage) {
		t.Fatalf("the standby took the lapsed hold before its tick: the hold names %q live:\n%s", live, second.Log())
	}
	standbyClock.Set(tick)
	var standby string
	testwait.Until(t, fmt.Sprintf("the standby's try at its first tick after the lapse, %s, to take the dead holder's hold", tick.Format(time.RFC3339)),
		func() (string, bool) {
			holders.sample(t, database)
			if standby = liveHolder(t, database); standby != "" && standby != firstHolder {
				return "the hold names " + standby, true
			}
			return fmt.Sprintf("%s; the standby's clock holds %v", holdRow(t, database), standbyClock.Armed()), false
		})
	standbyClock.AwaitArmedAt(t, "the loss deadline of the hold the standby took at its tick", tick.Add(holdOptions.TTL-holdOptions.Margin))
	plantHoldExpiry(t, database, standby, 24*time.Hour)
	textversionstest.AwaitRows(t, database, next, func() {
		holders.sample(t, database)
		second.Wake()
	})
	holders.sample(t, database)
	got := holders.read
	if len(got) != 2 || got[0] != firstHolder || got[1] == firstHolder {
		t.Fatalf("the cursor row named %v in turn; want the first's holder %s, then the second's, and never the first's again",
			got, firstHolder)
	}
	if live := liveHolder(t, database); live != got[1] {
		t.Fatalf("the hold names %q; want the second's holder %s, which wrote the cursor row", live, got[1])
	}
}

// TestAStandbyTakesTheReleasedHoldAtOnce stops the holder as a serving process stops, by its
// context: the batch in flight commits or rolls back and the hold is released, which notifies
// the standby through its listener (duty.HoldReleasedChannel on a pglisten.Hub, as the server
// registers it). The standby runs on a fake clock the test never moves (Config.Clock), so its
// ticker of standbyRetry never ticks, and its released wake is signalled by a notification naming
// the fill's hold alone (releasedWake), so the notification is the one thing that can make it take
// the hold: it takes the hold, and a pass writes the next event. Its hold runs on that clock too,
// so it is never renewed: its expiry is planted a day ahead once it holds (plantHoldExpiry), so no
// check after the take waits on the hold's TTL on the database's clock. Its events are woken only
// once it is seen to hold the hold, so a standby that needs an event's wake to take it fails
// (handOver.standbyTakes). Each wait is on its fact, bounded by the test binary's deadline alone: a
// fixed span from the stop would include the pass's wait on the event horizon, which waits on the
// database's open event writes (textversionstest.AwaitRows), not on the standby.
func TestAStandbyTakesTheReleasedHoldAtOnce(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	hand := startHandOver(t, database, storetest.SecondProcess(t, database), nil)
	hand.first.Stop(t)
	id := commitComment(t, database, hand.broker, textversionstest.Issue).id
	hand.standbyTakes(t, id)
}

// TestCancelledKeywordBatchReleasesItsHold stops the holder of the fill's hold, as a serving
// process stops, while a batch of its fill holds an open transaction that has written the row of
// the event it reads: the batch waits, before pgx sends its move of the cursor
// (advanceCursorQuery), for the holder's context to end (storetest.StatementGate), and then rolls
// back on that ended context. A batch that rolls back on a context the holder cannot end sends its
// rollback, which the database answers, so the row fails on how the rollback ended. The holder
// still releases its hold, and the standby, whose clock never moves, takes it on the release's
// notification alone, as in TestAStandbyTakesTheReleasedHoldAtOnce. The test forwards that
// notification to the standby only once it has read what the stopped batch left, so the standby
// cannot write the event first.
func TestCancelledKeywordBatchReleasesItsHold(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	gate := storetest.NewStatementGate()
	released := make(chan struct{}, 1)
	hand := startHandOver(t, database, storetest.TracedStore(t, database, gate), released)

	reached := make(chan *pgx.Conn, 1)
	gate.Arm(func(data pgx.TraceQueryStartData) bool {
		if data.SQL != advanceCursorQuery || len(data.Args) == 0 {
			return false
		}
		cursor, ok := data.Args[0].(int64)
		return ok && cursor > hand.written
	}, func(ctx context.Context, conn *pgx.Conn) {
		reached <- conn
		<-ctx.Done()
	})
	id := commitComment(t, database, hand.broker, textversionstest.Issue).id
	hand.first.Wake()
	held := testwait.Receive(t, "the holder's batch of the next event to reach its move of the cursor", reached)
	if opened := storetest.ReadBackend(database, held.PgConn().PID()); !opened.IdleInTransaction() || !opened.Xid {
		t.Fatalf("at its move of the cursor the batch's backend read %+v; want it idle in transaction, with a transaction id", opened)
	}

	hand.first.Stop(t)
	storetest.RequireUnsentRollback(t, database, gate, held, "the stopped batch's rollback")
	notification := testwait.Receive(t, "the notification of the stopped holder's release", hand.notified)
	if rows := textversionstest.RowsOf(t, database, id); rows != 0 {
		t.Fatalf("event %d has %d rows after its batch was stopped; want none", id, rows)
	}
	if cursor := readCursorRow(t, database).eventID; cursor != hand.written {
		t.Fatalf("the cursor stands at event %d after the stopped batch; want event %d, where the batch found it", cursor, hand.written)
	}
	released <- notification
	hand.standbyTakes(t, id)
}

type handOver struct {
	database      *store.Store
	broker        *events.Broker
	first, second *fillProcess
	firstHolder   string
	written       int64
	notified      <-chan struct{}
}

func startHandOver(t *testing.T, database, holder *store.Store, relay <-chan struct{}) *handOver {
	t.Helper()
	textversionstest.SeedIssue(t, database)
	hand := &handOver{database: database, broker: events.NewBroker()}
	hand.first = startFill(t, holder, nil, true)
	hand.firstHolder = awaitLiveHolder(t, database, "a fill to take the hold")
	standbyStore := storetest.SecondProcess(t, database)
	hand.notified = releasedWake(t, standbyStore)
	released := hand.notified
	if relay != nil {
		released = relay
	}
	standbyClock := clocktest.New(fakeStart)
	hand.second = startFillWith(t, standbyStore, released, true, func(config *Config) { config.Clock = standbyClock })
	hand.second.AwaitLine(t, standingByMessage)
	hand.written = commitComment(t, database, hand.broker, textversionstest.Issue).id
	hand.first.Wake()
	textversionstest.AwaitRows(t, database, []int64{hand.written}, nil)
	return hand
}

func (h *handOver) standbyTakes(t *testing.T, id int64) {
	t.Helper()
	if !h.first.Logged(t, releasedHoldMessage) {
		t.Fatalf("the holder stopped without logging its release:\n%s", h.first.Log())
	}
	if live := liveHolder(t, h.database); live == h.firstHolder {
		t.Fatalf("the holder stopped and the hold still names it, %s", h.firstHolder)
	}
	standby := awaitLiveHolder(t, h.database, "the standby to take the released hold on the release's notification")
	plantHoldExpiry(t, h.database, standby, 24*time.Hour)
	h.second.Wake()
	textversionstest.AwaitRows(t, h.database, []int64{id}, nil)
	if standby == h.firstHolder {
		t.Fatalf("the hold names the holder that released it, %s; want the standby's", h.firstHolder)
	}
	if got := readCursorRow(t, h.database).holder; got != standby {
		t.Fatalf("the cursor row names holder %q; want the standby's, %s, which holds the hold", got, standby)
	}
}

// TestAStandbyTakesAFreeHoldWithNoNotification gives the standby a released wake that is never
// signalled, as a standby whose listener is down has: the holder releases its hold and nothing
// tells the standby, which leaves the hold free until its next retry. The standby's ticker of
// standbyRetry runs on a fake clock (Config.Clock), which the test moves to each tick once the
// ticker has armed it, as standbyRetry passing does, until a try at a tick takes the free hold.
// Its hold runs on that clock too, which the test does not move again, so it is never renewed: its
// expiry is planted a day ahead once it holds (plantHoldExpiry), so no check after the take waits
// on the hold's TTL on the database's clock. Nothing wakes the standby's events, so a standby that
// took the hold only once an event woke it would not pass; its first pass under the hold writes
// what was written while it stood by.
//
// Each wait is on its fact, bounded by the test binary's deadline alone: the hold coming free, the
// tick's try, and the row, which the pass writes only once the event horizon, which waits on the
// database's open event writes, has passed the event (textversionstest.AwaitRows). A fixed span
// from the holder's stop, the ticker's 10 s and 5 s more, read the instance's load as well as the
// standby (merge-group run 44963211024: `the events [1] had 0 rows within 14.996081355s; want 1`).
func TestAStandbyTakesAFreeHoldWithNoNotification(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	textversionstest.SeedIssue(t, database)
	broker := events.NewBroker()
	first := startFill(t, storetest.SecondProcess(t, database), nil, true)
	firstHolder := awaitLiveHolder(t, database, "a fill to take the hold")
	standbyClock := clocktest.New(fakeStart)
	second := startFillWith(t, storetest.SecondProcess(t, database), make(chan struct{}), true, func(config *Config) { config.Clock = standbyClock })
	second.AwaitLine(t, standingByMessage)
	tick := fakeStart.Add(standbyRetry)
	standbyClock.AwaitArmedAt(t, "the standby's first tick, standbyRetry after it stood by", tick)

	first.Stop(t)
	testwait.Until(t, "the stopped holder's hold to end", func() (string, bool) {
		live := liveHolder(t, database)
		return live, live != firstHolder
	})
	id := commitComment(t, database, broker, textversionstest.Issue).id
	if live := liveHolder(t, database); live != "" || second.Logged(t, tookHoldMessage) {
		t.Fatalf("the standby took the hold before its tick, with no wake for the release: the hold names %q live:\n%s", live, second.Log())
	}

	var standby string
	for standby == "" {
		standbyClock.Set(tick)
		next := tick.Add(standbyRetry)
		testwait.Until(t, fmt.Sprintf("the standby's try at its tick %s to take the free hold, or to arm its next tick", tick.Format(time.RFC3339)),
			func() (string, bool) {
				if standby = liveHolder(t, database); standby != "" {
					return "the hold names " + standby, true
				}
				armed := standbyClock.Armed()
				return fmt.Sprintf("%s; the standby's clock holds %v", holdRow(t, database), armed), slices.Contains(armed, next)
			})
		tick = next
	}
	plantHoldExpiry(t, database, standby, 24*time.Hour)
	textversionstest.AwaitRows(t, database, []int64{id}, nil)
	if standby == firstHolder {
		t.Fatalf("the hold names the holder that released it, %s; want the standby's", firstHolder)
	}
	if got := readCursorRow(t, database).holder; got != standby {
		t.Fatalf("the cursor row names holder %q; want the standby's, %s, which holds the hold", got, standby)
	}
}

// TestTheFillWritesNothingUntilTheServerListens holds Serving open with events written and the
// fill woken: Run's goroutine waits at its gate on Serving (Config.awaitingServing), and the fill
// has written no row, no cursor row and no hold, then and after a span of 5 s (notServingWhy).
// Once Serving closes, as it does once the server listens and is admitted to the registry of live
// server processes, the rows come.
//
//nolint:paralleltest // it holds a span of 5 s of real time with Serving open (notServingWhy), in which a write the parallel tests' load delayed past the span would pass.
func TestTheFillWritesNothingUntilTheServerListens(t *testing.T) {
	database := storetest.Open(t)
	textversionstest.SeedIssue(t, database)
	broker := events.NewBroker()
	atGate := make(chan struct{})
	fill := startFillWith(t, storetest.SecondProcess(t, database), nil, false, func(config *Config) {
		config.awaitingServing = func() { close(atGate) }
	})
	var ids []int64
	for range 3 {
		ids = append(ids, commitComment(t, database, broker, textversionstest.Issue).id)
	}
	fill.Wake()

	testwait.Receive(t, "the fill's Run to reach its gate on Serving", atGate)
	requireNothingWritten(t, database, "at the fill's gate on Serving")
	testwait.Span(t, 5*time.Second, notServingWhy)
	requireNothingWritten(t, database, "5 s after the fill reached its gate on Serving")

	close(fill.serving)
	textversionstest.AwaitRows(t, database, ids, nil)
}

const notServingWhy = "the gate hook and the reads show Run's one goroutine waiting on Serving with nothing written, " +
	"but no state reports, no clock of the test drives and no later action is ordered against a write from a goroutine " +
	"Run starts before its gate, and synctest.Wait cannot hold the fill's real Postgres connections; " +
	"5 s is main's window, so a write within it fails here as it failed there"

func requireNothingWritten(t *testing.T, database *store.Store, when string) {
	t.Helper()
	var rows, cursors, holds int
	if err := database.Pool.QueryRow(t.Context(), `
		select (select count(*) from search_text_versions), (select count(*) from search_text_versions_fill),
		       (select count(*) from duty_holds where name = $1)
	`, fillHoldName).Scan(&rows, &cursors, &holds); err != nil {
		t.Fatalf("read the keyword rows, the cursor row and the hold: %v", err)
	}
	if rows != 0 || cursors != 0 || holds != 0 {
		t.Fatalf("%s, before the process serves, the fill wrote %d rows, %d cursor rows and %d holds; want none", when, rows, cursors, holds)
	}
}

// TestACaughtUpFillSendsNoStatement runs the fill, and its hold, on a fake clock (Config.Clock),
// on a store whose every statement a tracer sees, the hold's renewals counted apart from the rest.
// Once the fill has written the events, it waits for its next pass with no timer, no wake standing
// and no statement since (Config.waiting), and the fake, which has not moved, holds only its hold's
// first renewal and its loss deadline. The test then moves the fake through four renewal
// intervals, 20 s of its time, each move to the renewal armed: each brings one renewal and no other
// statement, and arms the next renewal and the loss deadline holdOptions.TTL - holdOptions.Margin
// past the renewal's moment, so every timer the fill and its hold run on the fake has had 20 s to
// fire. A renewal that left the deadline where it was would let the hold lapse 13 s in, and the
// fill release it and take it again. Then, with the fake standing still, the fill sends no
// statement at all, renewals included, over a span of 19 s (caughtUpWhy).
//
//nolint:paralleltest // it holds a span of 19 s of real time over every statement of the fill (caughtUpWhy), in which a statement the parallel tests' load delayed past the span would pass.
func TestACaughtUpFillSendsNoStatement(t *testing.T) {
	database := storetest.Open(t)
	textversionstest.SeedIssue(t, database)
	broker := events.NewBroker()
	fill, watch := startWatchedFill(t, database)
	holder := awaitLiveHolder(t, database, "a fill to take the hold")
	plantHoldExpiry(t, database, holder, 24*time.Hour)
	var ids []int64
	for range 3 {
		ids = append(ids, commitComment(t, database, broker, textversionstest.Issue).id)
	}
	fill.Wake()
	textversionstest.AwaitRows(t, database, ids, nil)
	watch.requireQuiet(t, fill, holder, "a fill caught up with nothing written")
}

type caughtUpWatch struct {
	tracer   renewalsApart
	fake     *clocktest.Fake
	database *store.Store
	waited   struct {
		sync.Mutex
		seen, woken bool
		due         time.Duration
		others      int64
	}
}

func startWatchedFill(t *testing.T, database *store.Store) (*fillProcess, *caughtUpWatch) {
	t.Helper()
	watch := &caughtUpWatch{fake: clocktest.New(fakeStart), database: database}
	fill := startFillWith(t, storetest.TracedStore(t, database, &watch.tracer), nil, true, func(config *Config) {
		config.Clock = watch.fake
		config.waiting = func(due time.Duration) {
			watch.waited.Lock()
			defer watch.waited.Unlock()
			watch.waited.seen, watch.waited.woken, watch.waited.due, watch.waited.others = true, len(config.Events) > 0, due, watch.tracer.others.Count()
		}
	})
	return fill, watch
}

func (w *caughtUpWatch) requireQuiet(t *testing.T, fill *fillProcess, holder, what string) {
	t.Helper()
	tracer, fake := &w.tracer, w.fake
	testwait.Until(t, "the fill to wait for its next pass with no wake standing and no statement since it began to wait", func() (string, bool) {
		w.waited.Lock()
		seen, woken, due, others := w.waited.seen, w.waited.woken, w.waited.due, w.waited.others
		w.waited.Unlock()
		switch since := tracer.others.Count() - others; {
		case !seen:
			return "the fill has not waited for a pass", false
		case since != 0:
			return fmt.Sprintf("%d statements since the fill last began to wait", since), false
		case woken:
			return "a wake stood on the fill's events channel as it last began to wait", false
		case due != 0:
			t.Fatalf("the fill wrote what it writes and waits for its next pass with a timer of %v; want none for %s:\n%s",
				due, what, fill.Log())
		}
		return "the fill waits for its next pass with no timer and no wake", true
	})
	renewal := fakeStart.Add(holdOptions.Renew)
	armed := fake.AwaitArmedAt(t, "the hold's first renewal", renewal)
	if want := []time.Time{renewal, fakeStart.Add(holdOptions.TTL - holdOptions.Margin)}; !slices.EqualFunc(armed, want, time.Time.Equal) {
		t.Fatalf("the fill rests with %v armed on its clock; want only its hold's first renewal and loss deadline, %v", armed, want)
	}

	renewed, others := tracer.renewals.Load(), tracer.others.Count()
	for range 4 {
		plantHoldExpiry(t, w.database, holder, 24*time.Hour)
		fake.Set(renewal)
		renewed++
		want := []time.Time{renewal.Add(holdOptions.Renew), renewal.Add(holdOptions.TTL - holdOptions.Margin)}
		testwait.Until(t, fmt.Sprintf("the hold's renewal at %s, and its next renewal and its loss deadline armed from it", renewal.Format(time.RFC3339)),
			func() (string, bool) {
				n, armed := tracer.renewals.Load(), fake.Armed()
				if n > renewed {
					t.Fatalf("the move to the hold's renewal at %s brought %d renewals; want one", renewal.Format(time.RFC3339), n-renewed+1)
				}
				return fmt.Sprintf("%d renewals, %v armed on the fill's clock; want %d, and %v", n, armed, renewed, want),
					n == renewed && slices.EqualFunc(armed, want, time.Time.Equal)
			})
		if made := tracer.others.Count() - others; made != 0 {
			t.Fatalf("by the hold's renewal at %s the fill sent %d statements but its renewals; want none:\n%s", renewal.Format(time.RFC3339), made, fill.Log())
		}
		renewal = want[0]
	}

	storetest.RequireNoStatementsBecause(t, &tracer.all, 19*time.Second, what+", on a clock standing still", caughtUpWhy)
}

const (
	keptRoundRows    = 2
	keptRoundLeft    = 5
	keptRoundBatches = (1+keptRoundRows-1)/keptRoundRows + 1
)

// TestARoundOverTheKeptKeysEndsOverRowsLeftForALaterSweep clones keptRoundTemplate: an issue whose
// replaced versions name spec versions that have markdown and no vector, keptRoundLeft of them,
// past the trigger that makes the vector, so the pass can decide none of them and leaves each for
// a later first sweep, and its events not filled. It runs the fill and its pass on a fake clock
// that stands still (Config.Clock), so a batch's rest takes no time and no timer of the fill
// fires, with batches of keptRoundRows rows. It has two leaves over the clone and one running
// fill, the second run only where the first passed; the fill is the parent test's, which stops it
// once it ends, so it runs through both. In the first the fill writes the issue's rows and the
// first sweep leaves those rows unmarked. In the second a new spec version of the issue replaces
// its latest version, and the round over the issue's kept key takes that version alone, in one
// batch that leaves no row, marks it as the rule decides, and ends.
//
// The left rows come before that version in the key's order, in which the round reads its issue's
// rows (sweepKeysQuery), and there are more of them than a batch takes: a round that took them
// would fill each batch with them, take them again in the next, and never mark the version or
// end. Each batch of the pass tells the test what it did before it commits (Config.sweepWritten),
// and a batch over the kept keys that left a row for a later sweep raises leftBehind, which the
// wait for the mark reads at each try: such a round fails the test at its first batch, naming it.
// The test also counts the batches of the pass once the first sweep has ended, and the wait for
// the mark reads that count at each try too, before it reads the mark: a round whose batches take
// no row never marks the version, so that wait would run to the test binary's deadline, and a
// count that reaches keptRoundBatches, which a round that ends never does, fails the test there.
// A round that marks the version and goes on, its batches taking no row, would never end either.
// Once the mark is read, the test waits until the fill reports that it waits for its next pass
// (Config.waiting) with no batch since the last it counted, which a fill whose round does not end
// never does, or until that count reaches keptRoundBatches. On the fake, which never moves, a
// round that does not end runs its batches one after another with no rest, and reaches that count
// at once, in either wait. The left rows stay unmarked, and no batch over the kept keys took one.
func TestARoundOverTheKeptKeysEndsOverRowsLeftForALaterSweep(t *testing.T) {
	t.Parallel()
	database := storetest.OpenFilled(t, keptRoundTemplate)
	issue := keptRoundIssue
	parent := t
	var leftBehind, keptBatches, restedAfter atomic.Int64
	sweptAll := false
	var (
		fill   *fillProcess
		latest ruleRow
	)

	if !t.Run("the first sweep leaves each version whose spec version has no vector unmarked", func(t *testing.T) {
		fill = startFillFor(t, parent, database, nil, true, func(config *Config) {
			config.Clock = clocktest.New(fakeStart)
			config.sweepRows = keptRoundRows
			config.sweepWritten = func(_ context.Context, _ pgx.Tx, result sweepResult) {
				if result.keys == 0 && result.left > 0 {
					leftBehind.Add(1)
				}
				if sweptAll {
					keptBatches.Add(1)
				}
				sweptAll = sweptAll || result.done
			}
			config.waiting = func(time.Duration) { restedAfter.Store(keptBatches.Load()) }
		})
		plantHoldExpiry(t, database, awaitLiveHolder(t, database, "a fill to take the hold"), 24*time.Hour)
		fill.AwaitLine(t, sweptMessage)
		left := 0
		for _, row := range issueRowsUnderTheRule(t, database) {
			switch {
			case row.latest:
				latest = row
			case row.expected == "" && row.mark == "":
				left++
			}
		}
		if left != keptRoundLeft || left <= keptRoundRows {
			t.Fatalf("the first sweep left %d replaced versions of %s unmarked for a later sweep; the test needs %d, more than a batch's %d",
				left, issue.Key, keptRoundLeft, keptRoundRows)
		}
	}) {
		return
	}

	t.Run("the round over the issue's kept key marks the version the new spec version replaced, and ends", func(t *testing.T) {
		textversionstest.Commit(t, database, func(tx pgx.Tx) {
			textversionstest.AppendEvents(t, tx, events.NewBroker(), issue.InsertVersion(t, tx, keptRoundLeft+2, keptRoundSpec(keptRoundLeft+2)))
		})
		fill.Wake()
		testwait.Until(t, fmt.Sprintf("%s/%d, the version the new spec version replaced, to be marked by the round over %s's kept key", latest.id, latest.seq, issue.Key),
			func() (string, bool) {
				if n := leftBehind.Load(); n > 0 {
					t.Fatalf("%d batches over the kept keys took rows they leave for a later sweep, which the round takes again in each batch:\n%s", n, fill.Log())
				}
				if batches := keptBatches.Load(); batches >= keptRoundBatches {
					t.Fatalf("%d batches over the kept keys ran once the first sweep ended, before the test read a mark of %s/%d; the round over %s's key takes %d, so it did not end:\n%s",
						batches, latest.id, latest.seq, issue.Key, keptRoundBatches-1, fill.Log())
				}
				var mark string
				if err := database.Pool.QueryRow(t.Context(), `
					select coalesce((select spec_vector from search_text_versions_spec where id = $1 and event_seq = $2), '')`,
					latest.id, latest.seq).Scan(&mark); err != nil {
					t.Fatalf("read the mark of %s/%d: %v", latest.id, latest.seq, err)
				}
				return "marked " + mark, mark != ""
			})
		testwait.Until(t, fmt.Sprintf("the round over %s's kept key to end, the fill waiting for its next pass", issue.Key),
			func() (string, bool) {
				batches, rested := keptBatches.Load(), restedAfter.Load()
				return fmt.Sprintf("%d batches over the kept keys; the fill last began to wait after %d", batches, rested),
					batches >= keptRoundBatches || (rested > 0 && rested == batches)
			})
		if batches := keptBatches.Load(); batches >= keptRoundBatches {
			t.Fatalf("%d batches over the kept keys ran once the first sweep ended; the round over %s's key takes %d, so it did not end:\n%s",
				batches, issue.Key, keptRoundBatches-1, fill.Log())
		}
		requireSweptRows(t, issueRowsUnderTheRule(t, database), "once the round over the kept key ended")
		if n := leftBehind.Load(); n > 0 {
			t.Errorf("%d batches over the kept keys took rows they leave for a later sweep", n)
		}
	})
}

// The holder's release of its hold (runner.end) is bounded by one renewal interval unless
// Config.ReleaseTimeout names a shorter bound: the zero value every deployment leaves is
// holdOptions.Renew, a longer value is cut to it, and a shorter one is taken, so the setting can
// only shorten the release and production's keeps its five seconds.
func TestTheFillsReleaseBoundIsTheRenewalUnlessShorter(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		timeout time.Duration
		want    time.Duration
	}{
		{name: "zero", timeout: 0, want: holdOptions.Renew},
		{name: "above the renewal", timeout: holdOptions.Renew + time.Second, want: holdOptions.Renew},
		{name: "below the renewal", timeout: 90 * time.Millisecond, want: 90 * time.Millisecond},
	} {
		if got := (Config{ReleaseTimeout: row.timeout}).releaseBound(); got != row.want {
			t.Errorf("%s: Config{ReleaseTimeout: %v}.releaseBound() = %v, want %v", row.name, row.timeout, got, row.want)
		}
	}
}

const caughtUpWhy = "the waiting hook and the fake's armed set show the fill between passes with no timer but its hold's renewal and loss deadline, " +
	"and the four renewals on the fake give every timer of the fill and its hold on Config.Clock 20 s to fire, " +
	"but no state reports, no clock of the test drives and no later action is ordered against a statement from a timer left on the wall clock " +
	"or from work no state reports, and synctest.Wait cannot hold the fill's real Postgres connections; " +
	"19 s is main's 9 s of quiet and the 10 s after it: main fails a statement that recurs with a period under 19 s, " +
	"one under 9 s never giving the quiet and one from 9 s to 19 s landing in the 10 s after it, so a shorter span would pass one main fails"

type renewalsApart struct {
	all, others storetest.StatementCounter
	renewals    atomic.Int64
}

func (r *renewalsApart) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	ctx = r.all.TraceQueryStart(ctx, conn, data)
	if strings.HasPrefix(strings.TrimSpace(data.SQL), "update duty_holds set expires_at = now() + make_interval") {
		r.renewals.Add(1)
		return ctx
	}
	return r.others.TraceQueryStart(ctx, conn, data)
}

func (r *renewalsApart) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

type fillProcess struct {
	*textversionstest.Fill
	db      *store.Store
	serving chan struct{}
}

func startFill(t *testing.T, db *store.Store, released <-chan struct{}, serving bool) *fillProcess {
	t.Helper()
	return startFillWith(t, db, released, serving, func(*Config) {})
}

func startFillWith(t *testing.T, db *store.Store, released <-chan struct{}, serving bool, configure func(*Config)) *fillProcess {
	t.Helper()
	return startFillFor(t, t, db, released, serving, configure)
}

func startFillFor(t, owner *testing.T, db *store.Store, released <-chan struct{}, serving bool, configure func(*Config)) *fillProcess {
	t.Helper()
	process := &fillProcess{db: db, serving: make(chan struct{})}
	if serving {
		close(process.serving)
	}
	callers, err := db.Pool.Leases()
	if err != nil {
		t.Fatalf("open the lease pool: %v", err)
	}
	leases, err := ReserveLeases(callers)
	if err != nil {
		t.Fatalf("reserve the keyword fill's lease-pool connections: %v", err)
	}
	config := Config{
		Leases:   leases,
		Horizon:  events.NewHorizon(db.Pool),
		Latency:  sessionanswers.NewLatency(time.Now),
		Serving:  process.serving,
		Released: released,
	}
	configure(&config)
	process.Fill = textversionstest.StartFill(owner, func(ctx context.Context, wake <-chan struct{}, logger *slog.Logger) error {
		config.Events, config.Logger = wake, logger
		return Run(ctx, config)
	})
	return process
}

func releasedWake(t *testing.T, db *store.Store) <-chan struct{} {
	t.Helper()
	hub := &pglisten.Hub{Owner: "textversions test", Dial: db.Pool.Listener}
	wake := make(chan struct{}, 1)
	hub.Handle(duty.HoldReleasedChannel, func(payload string) {
		if payload != fillHoldName {
			return
		}
		select {
		case wake <- struct{}{}:
		default:
		}
	})
	listening := make(chan struct{})
	var once sync.Once
	hub.OnConnected(func() { once.Do(func() { close(listening) }) })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		hub.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the standby's listener hub to return", done)
	})
	testwait.Receive(t, "the standby's listener hub to listen", listening)
	return wake
}

func liveHolder(t *testing.T, database *store.Store) string {
	t.Helper()
	var holder string
	if err := database.Pool.QueryRow(t.Context(), `
		select coalesce((select holder::text from duty_holds where name = $1 and expires_at > now()), '')
	`, fillHoldName).Scan(&holder); err != nil {
		t.Fatalf("read the fill's hold: %v", err)
	}
	return holder
}

func awaitLiveHolder(t *testing.T, database *store.Store, what string) string {
	t.Helper()
	var holder string
	testwait.Until(t, what, func() (string, bool) {
		if holder = liveHolder(t, database); holder != "" {
			return "the hold names " + holder, true
		}
		return holdRow(t, database), false
	})
	return holder
}

func holdRow(t *testing.T, database *store.Store) string {
	t.Helper()
	var row string
	if err := database.Pool.QueryRow(t.Context(), `
		select coalesce((select format('duty_holds names holder %s, expiring %s after now()', holder, expires_at - now())
			from duty_holds where name = $1), format('duty_holds has no row for %s', $1::text))
	`, fillHoldName).Scan(&row); err != nil {
		t.Fatalf("read the fill's hold row: %v", err)
	}
	return row
}

func plantHoldExpiry(t *testing.T, database *store.Store, holder string, left time.Duration) {
	t.Helper()
	tag, err := database.Pool.Exec(t.Context(),
		`update duty_holds set expires_at = now() + make_interval(secs => $3) where name = $1 and holder::text = $2`,
		fillHoldName, holder, left.Seconds())
	if err != nil {
		t.Fatalf("plant the fill's hold's expiry %v after now() for holder %s: %v", left, holder, err)
	}
	if tag.RowsAffected() != 1 {
		t.Fatalf("plant the fill's hold's expiry %v after now(): %s, not holder %s", left, holdRow(t, database), holder)
	}
}

type cursorHolders struct {
	read []string
}

func (h *cursorHolders) sample(t *testing.T, database *store.Store) {
	t.Helper()
	var holder string
	err := database.Pool.QueryRow(t.Context(),
		`select coalesce(holder::text, '') from search_text_versions_fill where id = 1`).Scan(&holder)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return
	case err != nil:
		t.Fatalf("read the cursor row's holder: %v", err)
	}
	if holder != "" && (len(h.read) == 0 || h.read[len(h.read)-1] != holder) {
		h.read = append(h.read, holder)
	}
}
