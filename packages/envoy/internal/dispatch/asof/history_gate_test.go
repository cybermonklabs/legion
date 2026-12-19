package asof_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// historyGateReread is how long a process waits between two reads of the progress rows while a
// fill it does not hold is owed (store.RunHistoryGate): 30 s, as the design names it.
const historyGateReread = 30 * time.Second

// A process reads an entity's history within one re-read of its gate after another process records
// the entity's fill done, and a repeatable-read transaction at a cut that it began before then
// binds every statement to the payload derivation (store.RunHistoryGate, asof.WithCutDecorator).
// For each picked entity, the state of its first read row (historyEntity.reads) is written before
// the history tables and their triggers, and the progress rows' migrations then leave its fill
// owed. Process B, a store of its own under the cut decorator with a gate of its own, starts its
// gate's loop on a fake clock: the loop reads the rows and waits one re-read. B reads the state at
// the row's cut by the payload derivation, and begins a repeatable-read transaction at that cut,
// which reads it too. Process A, the run's store, runs the fill to done (store.FillHistory) and
// changes the fill's history row of the state's event to disagree with the event's payload. B still
// reads the payload's value, and begins a second such transaction, which reads it too. Once the
// fake clock moves one re-read and B's loop has read the rows again, B reads the history's value at
// the cut, and each transaction still reads the payload's. A statement of the first bound to the
// history reader would find no history row of the state's event, since its snapshot was taken
// before the fill; one of the second would read the changed row.
//
// Negative controls: a gate loop that reads the rows once and never again leaves B reading the
// payload after the re-read; a transaction that reads the gate at each statement binds the history
// reader once B's gate holds the fill, and the second transaction reads the changed row.
func TestAProcessReadsHistoryWithinOneReReadOfAFillDone(t *testing.T) {
	t.Parallel()
	for _, entity := range registeredHistory() {
		t.Run(entity.table, func(t *testing.T) {
			t.Parallel()
			if len(entity.reads) == 0 {
				t.Fatalf("%s registers no read row (historyEntity.reads) to read at its cut", entity.table)
			}
			r := openHistoryRun(t, entity, theReleaseBeforeTheHistory)
			entity.seed(r.w)
			read := entity.reads[0].prepare(r.w)
			r.applyTriggers()
			r.applyProgressRows()
			ctx := context.Background()
			atCut := asof.WithCut(ctx, mustCut(t, read.cut))

			gate := store.NewHistoryGate()
			b, err := store.Open(ctx, r.w.database.Pool.Config().ConnString(), asof.WithCutDecorator(gate))
			if err != nil {
				t.Fatalf("open process B's store: %v", err)
			}
			t.Cleanup(b.Pool.Close)
			fake := clocktest.New(time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC))
			loop, stop := context.WithCancel(ctx)
			exited := make(chan struct{})
			go func() {
				defer close(exited)
				store.RunHistoryGateOnClockForTest(loop, b, gate, fake)
			}()
			t.Cleanup(func() {
				stop()
				<-exited
			})
			// nextRead waits for B's loop to read the rows and wait for a read later than after,
			// and answers that read's moment, or zero where the loop ended instead.
			nextRead := func(after time.Time) time.Time {
				t.Helper()
				return testwait.Until(t, "process B's gate loop to read the progress rows and wait for its next read, or to end", func() (time.Time, bool) {
					select {
					case <-exited:
						return time.Time{}, true
					default:
					}
					armed := fake.Armed()
					if len(armed) == 0 || !armed[0].After(after) {
						return time.Time{}, false
					}
					return armed[0], true
				})
			}

			reread := nextRead(time.Time{})
			if reread.IsZero() {
				t.Fatalf("process B's gate loop ended after one read while the %s fill is owed, so it never reads the progress rows again", entity.table)
			}
			if wait := reread.Sub(fake.Now()); wait != historyGateReread {
				t.Errorf("process B's gate loop waits %s before it reads the progress rows again, want %s", wait, historyGateReread)
			}
			if gate.Done().Of(entity.table) {
				t.Fatalf("process B's gate holds the %s fill before any process ran it", entity.table)
			}
			requireReadAt(t, b.Pool, atCut, read, read.payload, "process B while the fill is owed")
			before, err := b.Pool.BeginTx(atCut, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
			if err != nil {
				t.Fatalf("begin process B's repeatable-read transaction at %s: %v", read.cut, err)
			}
			defer func() { _ = before.Rollback(ctx) }()
			requireReadAt(t, before, ctx, read, read.payload, "process B's transaction begun before the fill")

			if err := r.w.database.FillHistory(ctx, entity.table, r.gate, store.HistoryFillOptions{}); err != nil {
				t.Fatalf("process A's %s history fill: %v", entity.table, err)
			}
			r.w.exec(read.change, read.event)
			requireReadAt(t, b.Pool, atCut, read, read.payload, "process B once process A recorded the fill done, before B's gate read the rows again")
			after, err := b.Pool.BeginTx(atCut, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
			if err != nil {
				t.Fatalf("begin process B's second repeatable-read transaction at %s: %v", read.cut, err)
			}
			defer func() { _ = after.Rollback(ctx) }()
			requireReadAt(t, after, ctx, read, read.payload, "process B's transaction begun after the fill, before B's gate read the rows again")

			fake.Set(reread)
			nextRead(reread)
			if !gate.Done().Of(entity.table) {
				t.Errorf("process B's gate does not hold the %s fill one re-read (%s) after process A recorded it done", entity.table, historyGateReread)
			}
			requireReadAt(t, b.Pool, atCut, read, read.history, "process B one re-read after process A recorded the fill done")
			requireReadAt(t, before, ctx, read, read.payload, "process B's transaction begun before the fill, once B's gate holds it")
			requireReadAt(t, after, ctx, read, read.payload, "process B's transaction begun after the fill and before B's gate held it, once the gate holds it")
		})
	}
}

// requireReadAt holds read's statement, sent through q under ctx, to want, nil for SQL null, where
// what names the reader; a statement that answers no row fails it too.
func requireReadAt(t *testing.T, q eventAppender, ctx context.Context, read historyRead, want any, what string) {
	t.Helper()
	var value *string
	err := q.QueryRow(ctx, read.read, read.args...).Scan(&value)
	if errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("%s: %q at %s answers no row, want %s", what, read.read, read.cut, shown(want))
		return
	}
	if err != nil {
		t.Fatalf("%s: %q at %s: %v", what, read.read, read.cut, err)
	}
	var got any
	if value != nil {
		got = *value
	}
	if got != want {
		t.Errorf("%s: %q at %s answers %s, want %s", what, read.read, read.cut, shown(got), shown(want))
	}
}
