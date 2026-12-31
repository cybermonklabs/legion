//go:build testhooks

package docs

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

// Each run of the hourly sweep logs the documents whose rows it leaves as stored because they do not
// fold, with those rows and their bytes: both those it finds so and those it skips because the
// negative cache holds their fold point. The cache knows the rows by the fold point's version and
// xmin, so the last case writes every row again to have them read.
func TestTheCompactionSweepLogsTheDocumentsWhoseRowsDoNotFold(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	logs := &logtest.Recorder{}
	service := newTestServiceOnTo(t, database, slog.New(logs))
	versioned := service.persistence.(*PgVersioned)
	shrinkPendingItems(t, service, versioned)
	writer := NewPgVersioned(database)
	shrinkPendingItems(t, nil, writer)
	unfoldable := createDocument(t, database, "unfoldable")
	rows, _ := unfoldableHistory()
	appendUpdates(t, writer, unfoldable, rows...)
	ageUpdatesThrough(t, database, unfoldable, everyVersion, time.Hour)
	folding := storeAgedRows(t, database, 3, time.Hour)
	unfoldableRows, unfoldableBytes := documentRowsAndBytes(t, database, unfoldable)
	folds := 0
	versioned.duringCompactionFold = func(room string) {
		if room == unfoldable {
			folds++
		}
	}

	for _, row := range []struct {
		name            string
		change          func(t *testing.T)
		documents, rows int64
		bytes           int64
		folds           int
	}{
		{name: "the first sweep", documents: 1, rows: unfoldableRows, bytes: unfoldableBytes, folds: 1},
		{name: "a second sweep, which skips the document through knownUnfoldable", documents: 1, rows: unfoldableRows, bytes: unfoldableBytes, folds: 1},
		{name: "after the document's rows change and fold", change: func(t *testing.T) {
			base := crdt.New(crdt.WithClientID(7))
			text := base.GetText("t")
			base.Transact(func(txn *crdt.Transaction) { text.Insert(txn, 0, "base", nil) })
			base.Transact(func(txn *crdt.Transaction) { text.Insert(txn, 0, "x", nil) })
			if _, err := database.Pool.Exec(ctx, `
				update doc_updates
				set update = case when version = (select min(version) from doc_updates where artifact_id = $1) then $2 else update end
				where artifact_id = $1
			`, unfoldable, crdt.EncodeStateAsUpdateV1(base, nil)); err != nil {
				t.Fatalf("write the document's rows again: %v", err)
			}
		}, folds: 2},
	} {
		if !t.Run(row.name, func(t *testing.T) {
			if row.change != nil {
				row.change(t)
			}
			from := len(unfoldableLines(logs))
			service.compactionSweepPass(ctx)
			lines := unfoldableLines(logs)[from:]
			if len(lines) != 1 {
				t.Fatalf("the pass logged %d lines %q, want one", len(lines), logUnfoldable)
			}
			want := map[string]int64{"documents": row.documents, "rows": row.rows, "bytes": row.bytes}
			for key, value := range want {
				if lines[0][key] != value {
					t.Errorf("the pass's line %q has %s=%d, want %d: %v", logUnfoldable, key, lines[0][key], value, lines[0])
				}
			}
			if folds != row.folds {
				t.Errorf("the unfoldable document's rows were folded %d times, want %d", folds, row.folds)
			}
			if got := storedUpdateCount(t, database, folding); got != 1 {
				t.Errorf("the document whose rows fold holds %d rows after the pass, want one", got)
			}
		}) {
			return
		}
	}
	if got := storedUpdateCount(t, database, unfoldable); got != 1 {
		t.Fatalf("the document whose rows changed holds %d rows after the pass, want them folded into one", got)
	}
}

func TestTheCompactionSweepHandsABusyDocumentToTheQueue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	service := New(Deps{Store: database, Events: events.NewBroker(), Settle: time.Hour})
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		_ = service.Shutdown(context.Background())
	})
	steps := quickCompactionQueue(service, 20*time.Millisecond)
	busy := storeAgedRows(t, database, 3, 20*time.Minute)
	free := storeAgedRows(t, database, 3, 20*time.Minute)
	busyRows := storedRows(t, database, busy)
	unlock := holdDocumentLock(t, database, busy)

	service.compactionSweepTick(ctx, excerptLeases(t, database))

	if got := storedRows(t, database, free); len(got) != 1 {
		t.Fatalf("the free document holds rows %v after the sweep, want it folded into one", rowVersions(got))
	}
	steps.await(t, busy, 0, "the queue to take the busy document", func(step compactionStepRecord) bool {
		return step.next.kind == compactionRetry
	})
	requireRowsAsStored(t, database, busy, busyRows)
	from := steps.count()
	unlock()
	steps.await(t, busy, from, "the queue to compact the document once its lock is free", func(step compactionStepRecord) bool {
		return step.next.kind == compactionAgain
	})
	if got := storedRows(t, database, busy); len(got) != 1 || got[0].version != busyRows[len(busyRows)-1].version {
		t.Fatalf("the busy document holds rows %v, want the head %d alone", rowVersions(got), busyRows[len(busyRows)-1].version)
	}
}
