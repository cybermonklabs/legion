package textversions

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/textversions/textversionstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pglisten"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// TestOneFillHoldsTheLeaseAndAnotherTakesOverWithinSixtySeconds runs the fill as two serving
// processes run it, each on a store of its own and on a fake clock of its own (Config.Clock), which
// its hold runs on too, and writes events while both are woken by each: the hold and the cursor row
// name the first process alone, which writes every event's rows, while the second stands by. No
// release wakes the standby, so only its ticker of standbyRetry brings a try: the test moves the
// standby's clock to each tick, ten times, one for each event, and each try finds the first's hold
// live and is refused. The first's clock never moves, so its hold is never renewed: the wait for
// its take reads the hold's row whether or not it has lapsed, its expiry is then planted a day
// ahead, and its first transaction waits for both, as the standby's does below, so the hold stays
// live on the database's clock however long a loaded machine takes, over the take and over the
// ten tries. Then the first dies with its hold held: its pool closes, so no renewal and no release
// of its reaches the database, and its context ends, and the lapse its TTL would bring is planted
// (expires_at = now()). The second takes the hold at its first tick after the lapse, on its clock,
// and writes the next events, and the cursor row's holder, once it names the second, never names
// the first again. The wait for that take holds the hold's expiry, lapsed or not, to the take's, as
// in TestAStandbyTakesTheReleasedHoldAtOnce, from the database's now() read before the move of the
// standby's clock to that tick, and the standby's first transaction waits for that read and the
// plant, as in TestAStandbyTakesTheReleasedHoldAtOnce. Without that wait, a take that left the dead
// holder's expiry in place would be read only after that transaction's check had found it lapsed
// and a second take, by insert, had replaced it.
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
	firstStore, releaseFirst := transactionHeldStore(t, database)
	started := databaseNow(t, database)
	first := startFillWith(t, firstStore, nil, true, func(config *Config) { config.Clock = clocktest.New(fakeStart) })
	firstHolder := awaitTakeOver(t, database, "", started, "the first fill, on a clock the test never moves, to take the hold")
	plantHoldExpiry(t, database, firstHolder, 24*time.Hour)
	releaseFirst()
	standbyClock := clocktest.New(fakeStart)
	standbyStore, releaseStandby := transactionHeldStore(t, database)
	second := startFillWith(t, standbyStore, nil, true, func(config *Config) { config.Clock = standbyClock })
	second.AwaitLine(t, standingByMessage)
	tick := fakeStart.Add(standbyRetry)
	standbyClock.AwaitArmedAt(t, "the standby's first tick, standbyRetry after it stood by", tick)

	var holders cursorHolders
	var ids []int64
	// Each event is written while both fills run, and then the standby tries for the hold at its
	// tick: its next tick armed says the try is done, and a try that took the live hold fails here.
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
	// The dead holder's hold lapses as holdOptions.TTL passing with no renewal leaves it: its
	// expiry at the database's now(), its holder kept.
	plantHoldExpiry(t, database, firstHolder, 0)
	var next []int64
	for range 3 {
		next = append(next, commitComment(t, database, broker, textversionstest.Issue).id)
	}
	second.Wake()
	// Nothing tells the standby that the hold lapsed, and its clock has not reached its next tick,
	// so it has not taken it: only its try at that tick, below, can.
	if live := liveHolder(t, database); live != "" || second.Logged(t, tookHoldMessage) {
		t.Fatalf("the standby took the lapsed hold before its tick: the hold names %q live:\n%s", live, second.Log())
	}
	before := databaseNow(t, database)
	standbyClock.Set(tick)
	var standby string
	testwait.Until(t, fmt.Sprintf("the standby's try at its first tick after the lapse, %s, to take the dead holder's hold", tick.Format(time.RFC3339)),
		func() (string, bool) {
			holders.sample(t, database)
			if standby = takeOverHolder(t, database, firstHolder, before); standby != "" {
				return "the hold names " + standby, true
			}
			return fmt.Sprintf("%s; the standby's clock holds %v", holdRow(t, database), standbyClock.Armed()), false
		})
	// The standby took the hold at that tick's moment on its clock: the hold's loss deadline is
	// that moment plus holdOptions.TTL - holdOptions.Margin.
	standbyClock.AwaitArmedAt(t, "the loss deadline of the hold the standby took at its tick", tick.Add(holdOptions.TTL-holdOptions.Margin))
	// The standby's clock does not move again, so its hold is never renewed either: its expiry is
	// planted a day ahead, as the first's was, so the hold stays live while the standby writes.
	plantHoldExpiry(t, database, standby, 24*time.Hour)
	releaseStandby()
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
	requireOneTake(t, second, "the standby")
}

// TestAStandbyTakesTheReleasedHoldAtOnce stops the holder as a serving process stops, by its
// context: the batch in flight commits or rolls back and the hold is released, which notifies
// the standby through its listener (duty.HoldReleasedChannel on a pglisten.Hub, as the server
// registers it). The standby runs on a fake clock the test never moves (Config.Clock), so its
// ticker of standbyRetry never ticks, and its released wake is signalled by a notification naming
// the fill's hold alone (releasedWake), so the notification is the one thing that can make it take
// the hold: it takes the hold, and a pass writes the next event. Its hold runs on that clock too,
// so it is never renewed: its expiry is planted a day ahead once it holds (plantHoldExpiry), so no
// check after the take waits on the hold's TTL on the database's clock. The wait for the take does
// not either: it reads the hold's row whether or not it has lapsed, and holds its expiry to what
// the take writes, its own now() plus holdOptions.TTL, which lies between the database's now()
// read before the stop and the clock_timestamp() of the read that finds the take, each plus
// holdOptions.TTL: the take begins after the first, and the read reads the second after the take
// has committed. The standby's store holds back the begin of its first transaction
// (transactionHeldStore) until the test has read the take and planted its expiry: that
// transaction's check of the hold (holdCheckQuery), finding the take lapsed, would end the hold,
// delete its row and take the name again, so the read would meet a later take and the plant no
// row. It holds the begin, not the check, since the batch's own idle bound (batchBoundsQuery)
// would end a transaction held open, and the test lets the begin go only once it is waiting there,
// so a standby that never begins one fails the test by name. Once its rows are written, the
// standby must have logged its take once and no loss of its hold (requireOneTake): a hold that
// it freed and took again before the read, by whatever path, would otherwise hide what the take
// wrote. Its events are woken only once it is seen to hold the hold, so a standby that needs an
// event's wake to take it fails (handOver.standbyTakes). Each wait is on its fact, bounded by the
// test binary's deadline alone: a fixed span from the stop would include the pass's wait on the
// event horizon, which waits on the database's open event writes (textversionstest.AwaitRows), not
// on the standby.
func TestAStandbyTakesTheReleasedHoldAtOnce(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	hand := startHandOver(t, database, storetest.SecondProcess(t, database), nil)
	released := databaseNow(t, database)
	hand.first.Stop(t)
	id := commitComment(t, database, hand.broker, textversionstest.Issue).id
	hand.standbyTakes(t, id, released)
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
	// The standby's released wake, to which the test forwards the release's notification.
	released := make(chan struct{}, 1)
	hand := startHandOver(t, database, storetest.TracedStore(t, database, gate), released)

	// The batch of the next event is the first whose move of the cursor passes written.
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
	// The standby has not been told of the release yet, and its clock stands still, so it holds
	// no hold and has written nothing: what these read is what the stopped batch left.
	if rows := textversionstest.RowsOf(t, database, id); rows != 0 {
		t.Fatalf("event %d has %d rows after its batch was stopped; want none", id, rows)
	}
	if cursor := readCursorRow(t, database).eventID; cursor != hand.written {
		t.Fatalf("the cursor stands at event %d after the stopped batch; want event %d, where the batch found it", cursor, hand.written)
	}
	relayed := databaseNow(t, database)
	released <- notification
	hand.standbyTakes(t, id, relayed)
}

// handOver is the fill as two serving processes run it, each on a store of its own, for a test of
// the hold passing from one to the other on its release (startHandOver): first holds the hold,
// firstHolder, and has written the rows of event written under it, and second stands by. notified
// is signalled by each notification on the standby's listener that names the fill's hold
// (releasedWake).
type handOver struct {
	database      *store.Store
	broker        *events.Broker
	first, second *fillProcess
	firstHolder   string
	written       int64
	notified      <-chan struct{}
	release       func()
}

// startHandOver runs the fill on holder, a store of database's, until it holds the fill's hold and
// has written the rows of an event, so what its stop meets is a hold it fills under, and the
// standby on a store of its own, on a fake clock the test never moves (Config.Clock), so its
// ticker of standbyRetry never ticks. The standby's released wake is relay, to which the test
// forwards what it reads from notified, or notified itself where relay is nil.
func startHandOver(t *testing.T, database, holder *store.Store, relay <-chan struct{}) *handOver {
	t.Helper()
	textversionstest.SeedIssue(t, database)
	hand := &handOver{database: database, broker: events.NewBroker()}
	hand.first = startFill(t, holder, nil, true)
	hand.firstHolder = awaitLiveHolder(t, database, "a fill to take the hold")
	standbyStore, release := transactionHeldStore(t, database)
	hand.release = release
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

func (h *handOver) standbyTakes(t *testing.T, id int64, before time.Time) {
	t.Helper()
	if !h.first.Logged(t, releasedHoldMessage) {
		t.Fatalf("the holder stopped without logging its release:\n%s", h.first.Log())
	}
	if live := liveHolder(t, h.database); live == h.firstHolder {
		t.Fatalf("the holder stopped and the hold still names it, %s", h.firstHolder)
	}
	// Nothing wakes the standby's events before its take, and its clock stands still: only the
	// release's notification can bring the take.
	standby := awaitTakeOver(t, h.database, h.firstHolder, before, "the standby to take the released hold on the release's notification")
	// The standby's clock never moves, so its hold is never renewed: its expiry is planted a day
	// ahead, so the hold stays live while the standby writes.
	plantHoldExpiry(t, h.database, standby, 24*time.Hour)
	h.release()
	// The standby may have run its first pass under the hold before event id was written, or with
	// the horizon read below it, and its clock never moves, so only a wake of its events brings the
	// pass that writes it.
	h.second.Wake()
	textversionstest.AwaitRows(t, h.database, []int64{id}, nil)
	if got := readCursorRow(t, h.database).holder; got != standby {
		t.Fatalf("the cursor row names holder %q; want the standby's, %s, which holds the hold", got, standby)
	}
	requireOneTake(t, h.second, "the standby")
}

// TestAStandbyTakesAFreeHoldWithNoNotification gives the standby a released wake that is never
// signalled, as a standby whose listener is down has: the holder releases its hold and nothing
// tells the standby, which leaves the hold free until its next retry. The standby's ticker of
// standbyRetry runs on a fake clock (Config.Clock), which the test moves to the ticker's first tick
// after the hold came free once the ticker has armed it, as standbyRetry passing does. The try at
// that tick takes the free hold, as standbyRetry promises after a missed release, and the test
// moves the clock to a further tick only where the standby's log shows that the try before failed.
// Its hold runs on that clock too, which the test does not move again, so it is never renewed: its
// expiry is planted a day ahead once it holds (plantHoldExpiry), so no check after the take waits
// on the hold's TTL on the database's clock. The wait for the take holds the hold's expiry, lapsed
// or not, to the take's, from the database's now() read before the move of the standby's clock to
// the tick, and the standby's first transaction waits for that read and the plant, both as in
// TestAStandbyTakesTheReleasedHoldAtOnce. Nothing wakes the standby's events, so a standby that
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
	standbyStore, releaseStandby := transactionHeldStore(t, database)
	second := startFillWith(t, standbyStore, make(chan struct{}), true, func(config *Config) { config.Clock = standbyClock })
	second.AwaitLine(t, standingByMessage)
	tick := fakeStart.Add(standbyRetry)
	standbyClock.AwaitArmedAt(t, "the standby's first tick, standbyRetry after it stood by", tick)

	first.Stop(t)
	// The holder released its hold as it stopped, or, where its release did not reach the
	// database, the hold lapses holdOptions.TTL after its last renewal: either way the stopped
	// holder's hold ends, and nothing tells the standby.
	testwait.Until(t, "the stopped holder's hold to end", func() (string, bool) {
		live := liveHolder(t, database)
		return live, live != firstHolder
	})
	id := commitComment(t, database, broker, textversionstest.Issue).id
	// Nothing has told the standby that the hold is free, nothing wakes its events, and its clock
	// has not reached its tick, so it has not taken it: only a try at a tick, below, can.
	if live := liveHolder(t, database); live != "" || second.Logged(t, tookHoldMessage) {
		t.Fatalf("the standby took the hold before its tick, with no wake for the release: the hold names %q live:\n%s", live, second.Log())
	}

	var standby string
	for standby == "" {
		failed := len(second.Lines(t, tryFailedMessage))
		before := databaseNow(t, database)
		standbyClock.Set(tick)
		next := tick.Add(standbyRetry)
		testwait.Until(t, fmt.Sprintf("the standby's try at its tick %s to take the free hold, or to arm its next tick", tick.Format(time.RFC3339)),
			func() (string, bool) {
				if standby = takeOverHolder(t, database, firstHolder, before); standby != "" {
					return "the hold names " + standby, true
				}
				armed := standbyClock.Armed()
				return fmt.Sprintf("%s; the standby's clock holds %v", holdRow(t, database), armed), slices.Contains(armed, next)
			})
		if standby == "" && len(second.Lines(t, tryFailedMessage)) == failed {
			t.Fatalf("the standby's try at its tick %s armed its next tick, with the hold free and no failed try in its log; want it to take the free hold at that tick:\n%s",
				tick.Format(time.RFC3339), second.Log())
		}
		tick = next
	}
	// The standby's clock does not move again, so its hold is never renewed: its expiry is planted
	// a day ahead, so the hold stays live while the standby writes.
	plantHoldExpiry(t, database, standby, 24*time.Hour)
	releaseStandby()
	textversionstest.AwaitRows(t, database, []int64{id}, nil)
	if got := readCursorRow(t, database).holder; got != standby {
		t.Fatalf("the cursor row names holder %q; want the standby's, %s, which holds the hold", got, standby)
	}
	requireOneTake(t, second, "the standby")
}

// TestAStandbyOnTheRealClockTakesAFreeHoldAtItsTick runs the standby as cmd/dispatch runs the fill,
// with no Config.Clock, so its ticker of standbyRetry and its hold run on clock.Real(). The first
// holder runs on a fake clock the test never moves: the wait for its take reads the hold's row
// whether or not it has lapsed, its expiry is then planted a day ahead, and its first transaction
// waits for both, as in TestAStandbyTakesTheReleasedHoldAtOnce, so its stop's release is the
// one way the hold comes free. Nothing tells the standby of that release, so only a try at a tick
// of its ticker on the real clock can take the hold; that the first tick after the hold came free
// takes it is TestAStandbyTakesAFreeHoldWithNoNotification's to check, on a fake clock. The wait
// for the take holds the hold's expiry to the take's, from the database's now() read before the
// standby starts, so that every try's own now() comes after it, and its holder to the one the
// standby's log names. Each wait is on its fact, bounded by the test binary's deadline alone: the
// test measures no span of the real clock.
func TestAStandbyOnTheRealClockTakesAFreeHoldAtItsTick(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	textversionstest.SeedIssue(t, database)
	firstStore, releaseFirst := transactionHeldStore(t, database)
	started := databaseNow(t, database)
	first := startFillWith(t, firstStore, nil, true, func(config *Config) { config.Clock = clocktest.New(fakeStart) })
	firstHolder := awaitTakeOver(t, database, "", started, "the first fill, on a clock the test never moves, to take the hold")
	plantHoldExpiry(t, database, firstHolder, 24*time.Hour)
	releaseFirst()
	before := databaseNow(t, database)
	second := startFill(t, storetest.SecondProcess(t, database), nil, true)
	second.AwaitLine(t, standingByMessage)
	line, _ := logtest.LineWhere(logtest.JSONLines(t, second.Log()), func(line map[string]any) bool { return line["msg"] == standingByMessage })
	standbyHolder, _ := line["holder"].(string)

	first.Stop(t)
	standby := awaitTakeOver(t, database, firstHolder, before, "the standby's tick on the real clock to take the hold its holder released")
	if standby != standbyHolder {
		t.Fatalf("the hold names holder %s; want the standby's, %q, which its standing-by line names:\n%s", standby, standbyHolder, second.Log())
	}
}

func TestTheFillWritesNothingUntilTheServerListens(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	textversionstest.SeedIssue(t, database)
	broker := events.NewBroker()
	var ids []int64
	for range 3 {
		ids = append(ids, commitComment(t, database, broker, textversionstest.Issue).id)
	}
	testwait.Bubble(t, func(t testing.TB) {
		atGate := make(chan struct{})
		fill := startFillWith(t, storetest.SecondProcess(t, database), nil, false, func(config *Config) {
			setBeforeServing(t, config, func() { close(atGate) })
		})
		fill.Wake()
		testwait.Receive(t, "the fill's Run to reach its gate on Serving", atGate)
		synctest.Wait()
		requireNothingWritten(t, database, "with a queued wake before startup")
		synctest.Sleep(5 * time.Second)
		synctest.Wait()
		requireNothingWritten(t, database, "5 s after the fill reached its gate on Serving")

		close(fill.serving)
		textversionstest.AwaitRows(t, database, ids, nil)
	})
}

// requireNothingWritten holds the fill to no keyword row, no cursor row and no hold, when names
// the moment.
func requireNothingWritten(t testing.TB, database *store.Store, when string) {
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

func TestACaughtUpFillSendsNoStatement(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	textversionstest.SeedIssue(t, database)
	testwait.Bubble(t, func(t testing.TB) {
		writer := storetest.SecondProcess(t, database)
		broker := events.NewBroker()
		fill, watch := startWatchedFill(t, writer)
		holder := awaitLiveHolder(t, writer, "a fill to take the hold")
		plantHoldExpiry(t, writer, holder, 24*time.Hour)
		var ids []int64
		for range 3 {
			ids = append(ids, commitComment(t, writer, broker, textversionstest.Issue).id)
		}
		fill.Wake()
		textversionstest.AwaitRows(t, writer, ids, nil)
		watch.requireQuiet(t, fill, holder, "a fill caught up with nothing written")
	})
}

// caughtUpWatch is what requireQuiet reads of a fill that startWatchedFill runs: its statements
// (renewalsApart), the fake clock it runs on, the database it runs against, and waited, its last
// report that it waits for its next pass (fillHooks.beforeWait): the wait due then, whether a wake it had
// not taken yet stood on its events channel, which ends that wait at once, and how many statements
// other than the renewals it had sent by then.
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

// startWatchedFill runs the fill, and its hold, on a fake clock (Config.Clock) standing at
// fakeStart, on a store of database's whose every statement a tracer sees, the hold's renewals
// counted apart from the rest, and answers it with what requireQuiet reads of it.
func startWatchedFill(t testing.TB, database *store.Store) (*fillProcess, *caughtUpWatch) {
	t.Helper()
	watch := &caughtUpWatch{fake: clocktest.New(fakeStart), database: database}
	fill := startFillWith(t, storetest.TracedStore(t, database, &watch.tracer), nil, true, func(config *Config) {
		config.Clock = watch.fake
		// config is startFillWith's Config, whose Events the fill's goroutine sets before it runs
		// Run on it, and the hook runs on that goroutine.
		setBeforeWait(t, config, func(due time.Duration) {
			watch.waited.Lock()
			defer watch.waited.Unlock()
			watch.waited.seen, watch.waited.woken, watch.waited.due, watch.waited.others = true, len(config.Events) > 0, due, watch.tracer.others.Count()
		})
	})
	return fill, watch
}

// Move the hold clock through eight renewals. Then leave it stopped and advance
// the bubble clock alone to catch work scheduled outside Config.Clock.
func (w *caughtUpWatch) requireQuiet(t testing.TB, fill *fillProcess, holder, what string) {
	t.Helper()
	tracer, fake := &w.tracer, w.fake
	// The state: the fill's last report, with no statement after it and no wake standing, is of a
	// wait for its next pass that nothing the test does ends. The caller saw the writes after the
	// test's last wake, so that report came after the pass that wrote them, and a timer due then
	// is a re-read at rest. A wake standing at the report starts a pass at once, whose first
	// statements, its read of the horizon, go in a pipeline the tracer does not count
	// (storetest.Traced), so the count alone cannot tell that report from a rest.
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
	// The fake has not moved since the fill took its hold: it holds the hold's first renewal,
	// holdOptions.Renew after the take, and its loss deadline, holdOptions.TTL - holdOptions.Margin
	// after it, and no other timer.
	renewal := fakeStart.Add(holdOptions.Renew)
	armed := fake.AwaitArmedAt(t, "the hold's first renewal", renewal)
	if want := []time.Time{renewal, fakeStart.Add(holdOptions.TTL - holdOptions.Margin)}; !slices.EqualFunc(armed, want, time.Time.Equal) {
		t.Fatalf("the fill rests with %v armed on its clock; want only its hold's first renewal and loss deadline, %v", armed, want)
	}

	// The later action: each move to the renewal armed brings one renewal and no other statement,
	// and arms the next renewal and the loss deadline from the renewal's moment.
	renewed, others := tracer.renewals.Load(), tracer.others.Count()
	for range 8 {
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

	synctest.Wait()
	before := tracer.all.Count()
	synctest.Sleep(19 * time.Second)
	synctest.Wait()
	if made := tracer.all.Count() - before; made != 0 {
		t.Errorf("%s: %d statements in 19 s with the hold clock stopped, want none", what, made)
	}
}

// keptRoundRows bounds a batch of the pass (Config.sweepRows) in
// TestARoundOverTheKeptKeysEndsOverRowsLeftForALaterSweep, and keptRoundLeft is how many replaced
// versions of its issue name a spec version with markdown and no vector: more than two batches'
// worth. keptRoundBatches is one more than the batches its round over the issue's kept key takes:
// that round can take one row, the version the new spec version replaced, and one row in batches
// of keptRoundRows rows, rounded up, is one batch, which leaves no row for another and ends the
// round. A count of batches over the kept keys that reaches keptRoundBatches is a round that did
// not end.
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
// end. Each batch of the pass tells the test what it did before it commits (fillHooks.beforeSweepCommit),
// and a batch over the kept keys that left a row for a later sweep raises leftBehind, which the
// wait for the mark reads at each try: such a round fails the test at its first batch, naming it.
// The test also counts the batches of the pass once the first sweep has ended, and the wait for
// the mark reads that count at each try too, before it reads the mark: a round whose batches take
// no row never marks the version, so that wait would run to the test binary's deadline, and a
// count that reaches keptRoundBatches, which a round that ends never does, fails the test there.
// A round that marks the version and goes on, its batches taking no row, would never end either.
// Once the mark is read, the test waits until the fill reports that it waits for its next pass
// (fillHooks.beforeWait) with no batch since the last it counted, which a fill whose round does not end
// never does, or until that count reaches keptRoundBatches. On the fake, which never moves, a
// round that does not end runs its batches one after another with no rest, and reaches that count
// at once, in either wait. The left rows stay unmarked, and no batch over the kept keys took one.
func TestARoundOverTheKeptKeysEndsOverRowsLeftForALaterSweep(t *testing.T) {
	t.Parallel()
	database := storetest.OpenFilled(t, keptRoundTemplate)
	issue := keptRoundIssue
	parent := t
	// The hooks run on the fill's goroutine alone. keptBatches counts the batches of the pass once
	// the first sweep has ended (sweptAll, which only the hook reads), which here are the batches
	// over the kept keys, and restedAfter is that count as the fill last began to wait for its next
	// pass.
	var leftBehind, keptBatches, restedAfter atomic.Int64
	sweptAll := false
	// What the first leaf leaves for the second: the running fill, and the issue's latest version
	// after the first sweep.
	var (
		fill   *fillProcess
		latest ruleRow
	)

	if !t.Run("the first sweep leaves each version whose spec version has no vector unmarked", func(t *testing.T) {
		fill = startFillFor(t, parent, database, nil, true, func(config *Config) {
			config.Clock = clocktest.New(fakeStart)
			config.sweepRows = keptRoundRows
			setBeforeSweepCommit(t, config, func(_ context.Context, _ pgx.Tx, result sweepResult) {
				if result.keys == 0 && result.left > 0 {
					leftBehind.Add(1)
				}
				if sweptAll {
					keptBatches.Add(1)
				}
				sweptAll = sweptAll || result.done
			})
			setBeforeWait(t, config, func(time.Duration) { restedAfter.Store(keptBatches.Load()) })
		})
		// The fake never moves to the hold's renewals, so the hold is kept live on the database's
		// clock however long the test takes.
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
		// The mark came from a batch over the kept keys, so the fill waits for its next pass once
		// the round has ended with a count of at least one, and no batch since.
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

// renewalsApart counts the statements the store it traces sends (storetest.TracedStore): every
// one in all, and apart, the hold's renewals (duty's renewHold) in renewals and every other
// statement in others.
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

// fillProcess is the fill one serving process runs (Run, through textversionstest.StartFill), on a
// store of the test's own, so two of them take turns on the hold through the database as two
// processes do. Its serving is the process's, open until the test closes it where startFill did
// not.
type fillProcess struct {
	*textversionstest.Fill
	db      *store.Store
	serving chan struct{}
}

// startFill runs the fill on db, woken for a released hold by released, with the process serving
// already when serving is set, and stops it once the test ends. A standby of it retries on its
// ticker of standbyRetry, on the wall clock.
func startFill(t *testing.T, db *store.Store, released <-chan struct{}, serving bool) *fillProcess {
	t.Helper()
	return startFillWith(t, db, released, serving, func(*Config) {})
}

var testPauseLines = PauseLines{Paused: "the fill paused", Continues: "the fill continues", ReadError: "the fill could not read database load"}

// startFillWith is startFill with configure's change to the Config the fill runs with: the clock
// its standby's ticker, its hold and its waits run on (Config.Clock), or a hook that reports its
// state to the test.
func startFillWith(t testing.TB, db *store.Store, released <-chan struct{}, serving bool, configure func(*Config)) *fillProcess {
	t.Helper()
	return startFillFor(t, t, db, released, serving, configure)
}

// startFillFor is startFillWith for a fill that runs on through the leaves after the one that
// starts it: a failure to open its lease pool fails t, the test that starts it, and owner, such as
// t's parent, holds the fill's lifetime: owner's end stops it, and a Run that answers an error
// fails owner.
func startFillFor(t, owner testing.TB, db *store.Store, released <-chan struct{}, serving bool, configure func(*Config)) *fillProcess {
	t.Helper()
	process := &fillProcess{db: db, serving: make(chan struct{})}
	if serving {
		close(process.serving)
	}
	callers, err := db.Pool.Leases()
	if err != nil {
		t.Fatalf("open the lease pool: %v", err)
	}
	leases, err := callers.ForAll(LeaseCallers()...)
	if err != nil {
		t.Fatalf("reserve the keyword fill's lease-pool connections: %v", err)
	}
	config := Config{
		Leases:   leases,
		Horizon:  events.NewHorizon(db.Pool),
		Serving:  process.serving,
		Released: released,
	}
	configure(&config)
	process.Fill = textversionstest.StartFill(owner, func(ctx context.Context, wake <-chan struct{}, logger *slog.Logger) error {
		config.Events, config.Logger = wake, logger
		if config.Pause == nil {
			config.Pause = NewPause(NewLoadSignal(leases), DefaultPauseBackends, cmp.Or(config.Clock, clock.Real()), logger, testPauseLines)
		}
		return Run(ctx, config)
	})
	return process
}

// releasedWake runs a listener hub on db's listener pool, as the server runs its own, and answers
// a wake signalled by each notification on duty.HoldReleasedChannel that names the fill's hold,
// once the hub listens. The server's own wake (pglisten.Hub.Wake) is signalled after each LISTEN
// too, so that a standby catches up on a release sent while it had no connection; this one is
// signalled by a notification alone, so a standby that takes the hold on it took it on the
// release's notification.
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

// liveHolder is the holder duty_holds names live for the fill's hold, as text, or "" for none.
func liveHolder(t testing.TB, database *store.Store) string {
	t.Helper()
	var holder string
	if err := database.Pool.QueryRow(t.Context(), `
		select coalesce((select holder::text from duty_holds where name = $1 and expires_at > now()), '')
	`, fillHoldName).Scan(&holder); err != nil {
		t.Fatalf("read the fill's hold: %v", err)
	}
	return holder
}

func databaseNow(t testing.TB, database *store.Store) time.Time {
	t.Helper()
	var now time.Time
	if err := database.Pool.QueryRow(t.Context(), `select now()`).Scan(&now); err != nil {
		t.Fatalf("read the database's now(): %v", err)
	}
	return now
}

func takeOverHolder(t testing.TB, database *store.Store, firstHolder string, before time.Time) string {
	t.Helper()
	var holder string
	var expires, read time.Time
	err := database.Pool.QueryRow(t.Context(),
		`select holder::text, expires_at, clock_timestamp() from duty_holds where name = $1`, fillHoldName).Scan(&holder, &expires, &read)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return ""
	case err != nil:
		t.Fatalf("read the fill's hold: %v", err)
	}
	if holder == firstHolder {
		return ""
	}
	if low, high := before.Add(holdOptions.TTL), read.Add(holdOptions.TTL); expires.Before(low) || expires.After(high) {
		t.Fatalf("the hold names %s, expiring at %s; want its take's now() plus holdOptions.TTL %v, from %s, the database's now() before the take plus it, to %s, the clock_timestamp() of the read that found the take plus it",
			holder, expires.Format(time.RFC3339Nano), holdOptions.TTL, low.Format(time.RFC3339Nano), high.Format(time.RFC3339Nano))
	}
	return holder
}

// awaitLiveHolder waits, through the shared wait, until the fill's hold names a live holder, and
// answers it; what names what the test waits for. A read that finds none reads what duty_holds
// holds for the hold (holdRow).
func awaitLiveHolder(t testing.TB, database *store.Store, what string) string {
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

func awaitTakeOver(t testing.TB, database *store.Store, firstHolder string, before time.Time, what string) string {
	t.Helper()
	var holder string
	testwait.Until(t, what, func() (string, bool) {
		if holder = takeOverHolder(t, database, firstHolder, before); holder != "" {
			return "the hold names " + holder, true
		}
		return holdRow(t, database), false
	})
	return holder
}

func requireOneTake(t testing.TB, fill *fillProcess, who string) {
	t.Helper()
	if took, lost := len(fill.Lines(t, tookHoldMessage)), len(fill.Lines(t, lostHoldMessage)); took != 1 || lost != 0 {
		t.Fatalf("%s logged %q %d times and %q %d times; want once and never: a hold freed and taken again behind the gate would hide what the take wrote:\n%s", who, tookHoldMessage, took, lostHoldMessage, lost, fill.Log())
	}
}

func transactionHeldStore(t testing.TB, database *store.Store) (*store.Store, func()) {
	t.Helper()
	gate := storetest.NewStatementGate()
	waiting := make(chan struct{}, 1)
	held := make(chan struct{})
	gate.Arm(func(data pgx.TraceQueryStartData) bool { return strings.HasPrefix(data.SQL, "begin") }, func(ctx context.Context, _ *pgx.Conn) {
		waiting <- struct{}{}
		select {
		case <-held:
		case <-ctx.Done():
		}
	})
	return storetest.TracedStore(t, database, gate), func() {
		t.Helper()
		testwait.Receive(t, "the store's first transaction to wait at its begin", waiting)
		close(held)
	}
}

// holdRow says what duty_holds holds for the fill's hold: the holder its row names and how far
// the row's expiry stands from the database's now() (below zero once it has lapsed), or that the
// hold has no row.
func holdRow(t testing.TB, database *store.Store) string {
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

// plantHoldExpiry sets the expiry of the fill's hold, while its row names holder, to the
// database's now() plus left: zero plants the lapse holdOptions.TTL passing with no renewal
// leaves, and a day keeps live the hold of a fill whose clock the test does not move to its
// renewals.
func plantHoldExpiry(t testing.TB, database *store.Store, holder string, left time.Duration) {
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

// cursorHolders is the cursor row's holder as the test read it.
type cursorHolders struct {
	// read is the holders read, each change once, in order: a holder that came back is read twice.
	read []string
}

// sample reads the cursor row's holder and records it when it differs from the last one read. A
// missing row, or one that names no holder, records nothing.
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
