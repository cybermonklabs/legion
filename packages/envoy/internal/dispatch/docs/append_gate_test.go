package docs

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const readsStoredUpdates = "select version, update from doc_updates"

type slowUpdatesRead struct {
	pgx.Tx
	reads         int
	before, after func(ctx context.Context)
}

type lastRowRead struct {
	pgx.Rows
	after func()
}

func (rows *lastRowRead) Next() bool {
	if rows.Rows.Next() {
		return true
	}
	rows.after()
	return false
}

func (tx *slowUpdatesRead) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if !strings.Contains(sql, readsStoredUpdates) {
		return tx.Tx.Query(ctx, sql, args...)
	}
	tx.reads++
	if tx.before != nil {
		tx.before(ctx)
	}
	rows, err := tx.Tx.Query(ctx, sql, args...)
	if err == nil && tx.after != nil {
		return &lastRowRead{Rows: rows, after: func() { tx.after(ctx) }}, nil
	}
	return rows, err
}

const appendIdleBound = time.Second

type replacedHistoryAppend struct {
	tx   pgx.Tx
	room string
	read appendGateRead
}

func newReplacedHistoryAppend(t *testing.T) replacedHistoryAppend {
	t.Helper()
	ctx := context.Background()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "stored before the append")
	service, _ := newTestServiceInstance(t, database)
	seedServiceText(t, service, artifactID, "stored before the append")
	waitForLandedAppends(t, service, artifactID)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { _ = tx.Rollback(ctx) })
	read, err := readAppendGate(ctx, tx, artifactID, nil)
	if err != nil {
		t.Fatal(err)
	}
	return replacedHistoryAppend{tx: tx, room: artifactID, read: read}
}

func (a replacedHistoryAppend) gate(t *testing.T, ctx context.Context, update []byte, slow *slowUpdatesRead) (latest int64, admitted int, replaced bool, err error) {
	t.Helper()
	slow.Tx = a.tx
	if _, err := a.tx.Exec(ctx, `set local idle_in_transaction_session_timeout = `+strconv.FormatInt(appendIdleBound.Milliseconds(), 10)); err != nil {
		t.Fatal(err)
	}
	latest, admitted, replaced, err = gateAppend(ctx, nil, slow, a.room, &roomCursor{generation: a.read.generation - 1}, appendBrowser,
		[]BrowserUpdate{{Update: update}}, a.read, maxUpdateItems, closeMargin)
	if slow.reads != 1 {
		t.Fatalf("the append gate read the stored updates %d times, want once", slow.reads)
	}
	return latest, admitted, replaced, err
}

func (a replacedHistoryAppend) requireIdleBoundBack(t *testing.T, when string) {
	t.Helper()
	var bound string
	if err := a.tx.QueryRow(context.Background(), `select current_setting('idle_in_transaction_session_timeout')`).Scan(&bound); err != nil {
		t.Fatalf("%s, use the append's transaction again: %v", when, err)
	}
	if bound != appendIdleBound.String() {
		t.Errorf("%s, the append's transaction may sit idle for %s, want %s as before the read", when, bound, appendIdleBound)
	}
}

func TestAnAppendOnAReplacedHistoryOutlastsTheIdleBoundWhileItReadsTheStoredDocument(t *testing.T) {
	t.Parallel()
	replacing := newReplacedHistoryAppend(t)
	latest, admitted, replaced, err := replacing.gate(t, context.Background(), emptyUpdateV1, &slowUpdatesRead{before: func(context.Context) {
		testwait.Span(t, 2*appendIdleBound, "the wait is the decoding that the append's transaction sits idle for")
	}})
	if err != nil || latest != replacing.read.latest || admitted != 1 || !replaced {
		t.Fatalf("the append gate = (latest %d, admitted %d, replaced %t, error %v) after its transaction sat idle for %s, want (%d, 1, true, nil)",
			latest, admitted, replaced, err, 2*appendIdleBound, replacing.read.latest)
	}
	replacing.requireIdleBoundBack(t, "after the read")
}

//nolint:paralleltest // it writes the package variable coldReadTimeout.
func TestAnAppendRefusedOnAReplacedHistoryLeavesItsTransactionTheIdleBoundItHad(t *testing.T) {
	usual := coldReadTimeout
	testcleanup.Add(t, func() { coldReadTimeout = usual })
	replacing := newReplacedHistoryAppend(t)

	coldReadTimeout = 2 * appendIdleBound
	reachLimit := func(ctx context.Context) {
		if _, limited := ctx.Deadline(); !limited {
			t.Fatal("the append's read of the stored document has no limit of its own")
		}
		if err := ctx.Err(); err != nil {
			t.Fatalf("the read's own limit ended before the moment that the case is about: %v", err)
		}
		testwait.Receive(t, "the read's own limit to end", ctx.Done())
	}
	for _, late := range []struct {
		when string
		read *slowUpdatesRead
	}{
		{"before its last statement", &slowUpdatesRead{before: reachLimit}},
		{"after its last row", &slowUpdatesRead{after: reachLimit}},
	} {
		_, admitted, _, err := replacing.gate(t, context.Background(), emptyUpdateV1, late.read)
		if admitted != 0 || !errors.Is(err, ErrServiceUnavailable) || errors.Is(err, context.DeadlineExceeded) || blamesDocument(err) {
			t.Errorf("the append gate whose read reached its limit %s admitted %d updates with %v, want none, and ErrServiceUnavailable that is not the deadline of the read and says nothing against the document",
				late.when, admitted, err)
		}
		replacing.requireIdleBoundBack(t, "after a read that reached its limit "+late.when)
	}
	coldReadTimeout = usual

	_, _, _, err := replacing.gate(t, context.Background(), parkedUpdate(305), &slowUpdatesRead{})
	if !errors.Is(err, ErrRoomBehindHead) {
		t.Errorf("the append gate of an edit that the stored document cannot place = %v, want ErrRoomBehindHead", err)
	}
	replacing.requireIdleBoundBack(t, "after a read that refused the edit")

	canceled, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, _, _, err = replacing.gate(t, canceled, emptyUpdateV1, &slowUpdatesRead{after: func(context.Context) { cancel() }})
	if !errors.Is(err, context.Canceled) || errors.Is(err, ErrServiceUnavailable) || errors.Is(err, errWaitingTransaction) {
		t.Errorf("the append gate whose caller left = %v, want the caller's cancellation from the read itself, and not from the transaction after it", err)
	}
}

type askedContext struct {
	context.Context
	asked, ends int
}

func (c *askedContext) Err() error {
	if c.asked++; c.ends > 0 && c.asked >= c.ends {
		return context.DeadlineExceeded
	}
	return nil
}

func TestAReplacedHistoryAdmitsNothingOnceItsReadHasEndedAtAnyStep(t *testing.T) {
	t.Parallel()
	writer := newProofHistory(t, 311)
	stored := &storedOrderReplayTx{updates: [][]byte{writer.write("First.\n"), writer.write("First.\n\nSecond.\n")}}
	fits := writer.write("First.\n\nSecond, typed.\n")
	holds := func(ends int, last []byte) (held bool, asked int, err error) {
		ctx := &askedContext{Context: context.Background(), ends: ends}
		held, err = storedHistoryHolds(ctx, nil, stored, "room", 2, []BrowserUpdate{{Update: fits}, {Update: last}}, maxUpdateItems)
		return held, ctx.asked, err
	}
	steps := []string{
		"the first stored row", "the second stored row", "the decoding of the first row", "the decoding of the second row", "the end of the rows",
		"the reading back of what the rows make", "the restoring of the guarded parts",
		"the first edit", "the last edit", "the answer that the edits fit",
	}
	held, asked, err := holds(0, emptyUpdateV1)
	if err != nil || !held {
		t.Fatalf("the stored history holds two edits that fit it = %t, %v, want true", held, err)
	}
	if asked != len(steps) {
		t.Fatalf("the read asked %d times whether it had ended, want once before each of %q", asked, steps)
	}
	for index, step := range steps {
		if held, asked, err := holds(index+1, emptyUpdateV1); held || asked != index+1 || !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("the read that ended before %s holds the edits = %t, %v after %d questions, want false and the end of the read at question %d",
				step, held, err, asked, index+1)
		}
	}
	held, refusing, err := holds(0, parkedUpdate(312))
	if err != nil || held {
		t.Fatalf("the stored history holds an edit that it cannot place = %t, %v, want false", held, err)
	}
	if refusing != len(steps)-1 {
		t.Errorf("the read asked %d times whether it had ended for a last edit that does not fit, want %d: it asks no more once that edit is refused", refusing, len(steps)-1)
	}
}

func TestTheCloseMarginAdmitsAnUpdateAtItsEdgeAndRefusesOneAMicrosecondPastIt(t *testing.T) {
	t.Parallel()
	observed := time.Unix(1, 0)
	closedFor := time.Hour
	edge := closedFor - closeMargin
	if !observedBeforeClose(observed, edge, closedFor, closeMargin) {
		t.Errorf("the room took an update %s ago, of an issue closed %s ago: the gate refused it, want it admitted at the close margin's edge %s", edge, closedFor, closeMargin)
	}
	if past := edge - time.Microsecond; observedBeforeClose(observed, past, closedFor, closeMargin) {
		t.Errorf("the room took an update %s ago, of an issue closed %s ago: the gate admitted it, want it refused a microsecond past the close margin %s", past, closedFor, closeMargin)
	}
}

func TestTheAppendGateAdmitsOnlyTheUpdateAtTheCloseMarginsEdge(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		closedFor := time.Hour
		edge := time.Now().Add(-closedFor + closeMargin)
		updates := []BrowserUpdate{
			{Observed: edge},
			{Observed: edge.Add(time.Microsecond)},
		}
		latest, admitted, replaced, err := gateAppend(t.Context(), nil, nil, "room-at-close-margin",
			&roomCursor{}, appendBrowser, updates, appendGateRead{closedFor: &closedFor}, 0, closeMargin)
		if latest != 0 || admitted != 1 || replaced || err != nil {
			t.Fatalf("the append gate = (latest %d, admitted %d, replaced %t, error %v), want (0, 1, false, nil): admit the update at the close margin's edge and refuse the one a microsecond past it",
				latest, admitted, replaced, err)
		}
	})
}

func TestAppendGateReadAfterAQueuedRebuildHoldsNothingOfTheRoom(t *testing.T) {
	t.Parallel()
	stored := appendGateRead{latest: 9, oldest: 3}
	for _, row := range []struct {
		name     string
		read     appendGateRead
		through  int64
		latest   int64
		intact   bool
		replaced bool
	}{
		{name: "no queued write", read: stored.after(nil), through: 5, latest: 9, intact: true},
		{
			name: "appends queued", read: stored.after(&pendingRoom{head: 12, appended: 3}),
			through: 5, latest: 12, intact: true,
		},
		{
			name:    "a rebuild queued",
			read:    stored.after(&pendingRoom{head: 10, appended: 1, rebuilt: true}),
			through: 5, latest: 10, intact: false, replaced: true,
		},
		{
			name:    "a rebuild queued, a room at the head it leaves",
			read:    stored.after(&pendingRoom{head: 10, appended: 1, rebuilt: true}),
			through: 10, latest: 10, intact: false, replaced: true,
		},
		{
			name:    "a rebuild queued, a room holding nothing",
			read:    stored.after(&pendingRoom{head: 10, appended: 1, rebuilt: true}),
			through: 0, latest: 10, intact: false, replaced: false,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			if row.read.latest != row.latest {
				t.Errorf("the read's head after the queue is %d, want %d", row.read.latest, row.latest)
			}
			if intact := row.read.historyIntact(row.through); intact != row.intact {
				t.Errorf("a room holding every version through %d reads the history as intact=%t, want %t",
					row.through, intact, row.intact)
			}
			stand := roomStand{through: row.through, generation: row.read.generation}
			if replaced := historyReplaced(stand, row.read.latest, row.read.generation, row.read.historyIntact(row.through)); replaced != row.replaced {
				t.Errorf("a room holding every version through %d reads the history as replaced=%t, want %t",
					row.through, replaced, row.replaced)
			}
		})
	}
}
