package textversions

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions/textversionstest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTheFillDropsWhatItKeptFromAnOlderGeneration holds the fill to the horizon generation each
// value it keeps was read in. A filler keeps two: the bound a pass reads once before its batches,
// and the progress of a re-read (filler.reread), which outlives a pass, a failed one included,
// since the runner retries on the same filler. The test reset hook empties the event log and
// starts its ids again at 1 under a filler that keeps running, and resets the horizon, which moves
// its generation; the fill's own reset check (events.EventLogWasReset) sees nothing, since the
// hook deletes the cursor row too. A bound of the old log can then stand past an id of the new log
// that is still open, and the re-read's progress names, by the cursor number the new log's cursor
// row holds again, events the new log no longer holds.
//
// Each subtest is one row of the plan's state table at which a reset can fall, on one filler and
// one horizon it keeps for the whole row. It resets as the hook does to this reader (reset), and
// holds the filler only at its seams: the pause before each batch (filler.pause), the report after
// each attempt at a batch (filler.afterBatch), and, for row 1, the horizon's database, which holds
// an observation in flight (heldObservationDB). A bound row asserts that the attempt the old bound
// would have made wrote nothing and that the new log's first event, open while the attempt ran,
// gets its version (requireTheBoundsAssertion); a re-read row asserts that the re-read started
// again from the new log's first event (requireTheReReadStartedAgain). Rows 7 and 9 of the table
// need no row here: a pass that ended reads a new bound
// (TestTheFillStartsAgainAfterTheEventLogIsReset), and a batch runs inside its entry of the test
// gate, which the hook closes before it resets (testgate's
// TestTheGateWaitsForOpenEntriesAndNamesThemAtItsBound).
func TestTheFillDropsWhatItKeptFromAnOlderGeneration(t *testing.T) {
	t.Parallel()
	if again := rereadTypes(1, RulesVersion); !slices.Contains(again, rereadType) {
		t.Fatalf("rereadTypes(1, %d) is %v, which does not name %s: no event these rows write is one a re-read reads again",
			RulesVersion, again, rereadType)
	}

	t.Run("row 1: a reset while the retry pass's horizon read has its observation in flight", func(t *testing.T) {
		t.Parallel()
		r := newGenerationRow(t)
		held := newHeldObservationDB(t, r.database.Pool)
		r.horizon = events.NewHorizon(held)
		r.fill.horizon = r.horizon
		kept := r.failedReread(t)

		held.armed.Store(true)
		passed := r.startPass(t)
		testwait.Receive(t, "the retry pass's observation of the horizon to read the old log and commit", held.observed)
		r.reset(t)
		newLog := r.writeNewLog(t, kept.cursor)
		held.let()
		requirePassed(t, "the retry pass", passed)

		first := r.next(t, "the retry pass's first attempt at a batch")
		if now := r.horizon.Generation(); first.outcome != attemptReread || first.generation != now || first.generation == kept.generation {
			t.Errorf("the retry pass's first attempt reported %+v; want a re-read batch under a bound of generation %d, the one the reset moved to, not %d",
				first, now, kept.generation)
		}
		r.requireTheReReadStartedAgain(t, newLog, kept)
	})

	t.Run("row 2: a reset after the pass read its bound, before its first batch", func(t *testing.T) {
		t.Parallel()
		r := newGenerationRow(t)
		bound := r.commitOldLog(t)
		paused := newHold(t)
		r.fill.pause = paused.wait
		passed := r.startPass(t)
		testwait.Receive(t, "the pass to read its bound and reach the pause before its first batch", paused.reached)
		r.requireTheBoundsAssertion(t, bound, paused.let, passed)
	})

	t.Run("row 3: a reset between two batches of a pass", func(t *testing.T) {
		t.Parallel()
		r := newGenerationRow(t)
		r.fill.maxEvents = 1
		bound := r.commitOldLog(t)
		held := newHold(t)
		r.after = func(ctx context.Context, attempt batchAttempt) error {
			if attempt.outcome == attemptWrote {
				return held.wait(ctx)
			}
			return nil
		}
		passed := r.startPass(t)
		testwait.Receive(t, "the pass's first batch to commit and the filler to be held after it", held.reached)
		if first := r.next(t, "the pass's first batch"); first.outcome != attemptWrote || first.cursor != 1 {
			t.Fatalf("the pass's first batch reported %+v; want a full batch of one event that moved the cursor to event 1, leaving the rest of the bound %d",
				first, bound)
		}
		r.requireTheBoundsAssertion(t, bound, held.let, passed)
	})

	t.Run("row 4: a reset between two re-read batches", func(t *testing.T) {
		t.Parallel()
		r := newGenerationRow(t)
		r.fill.maxEvents = 2
		oldLog := r.commitRereadEvents(t, 4)
		cursor := oldLog[len(oldLog)-1]
		r.writeLowerRulesCursor(t, cursor)
		held := newHold(t)
		r.after = func(ctx context.Context, attempt batchAttempt) error {
			if attempt.outcome == attemptReread {
				return held.wait(ctx)
			}
			return nil
		}
		passed := r.startPass(t)
		testwait.Receive(t, "the first re-read batch to commit and the filler to be held after it", held.reached)
		committed := r.next(t, "the first re-read batch")
		want := rereadProgress{cursor: cursor, after: oldLog[1], generation: r.horizon.Generation()}
		if committed.outcome != attemptReread || committed.reread != want {
			t.Fatalf("the first re-read batch reported %+v; want a re-read batch that committed the progress %+v, past the log's first event",
				committed, want)
		}

		r.reset(t)
		newLog := r.writeNewLog(t, cursor)
		held.let()
		requirePassed(t, "the pass after the reset", passed)
		r.requireTheReReadStartedAgain(t, newLog, committed.reread)
	})

	t.Run("row 5: a reset after a pass whose re-read committed progress and failed, before the retry", func(t *testing.T) {
		t.Parallel()
		r := newGenerationRow(t)
		kept := r.failedReread(t)
		r.reset(t)
		newLog := r.writeNewLog(t, kept.cursor)
		if _, err := r.fill.pass(t.Context()); err != nil {
			t.Fatalf("the retry pass on the same filler, as the runner retries: %v", err)
		}
		r.requireTheReReadStartedAgain(t, newLog, kept)
	})

	t.Run("row 6: a reset after the retry pass read its bound, before its first batch", func(t *testing.T) {
		t.Parallel()
		r := newGenerationRow(t)
		kept := r.failedReread(t)
		paused := newHold(t)
		r.fill.pause = paused.wait
		passed := r.startPass(t)
		testwait.Receive(t, "the retry pass to read its bound and reach the pause before its first batch", paused.reached)
		r.reset(t)
		newLog := r.writeNewLog(t, kept.cursor)
		paused.let()
		requirePassed(t, "the retry pass", passed)

		if first := r.next(t, "the retry pass's first attempt at a batch"); first.outcome != attemptStaleGeneration || first.generation != kept.generation {
			t.Errorf("the retry pass's first attempt after the reset reported %+v; want %s, for the bound of generation %d it read before the reset",
				first, attemptStaleGeneration, kept.generation)
		}
		r.requireTheReReadStartedAgain(t, newLog, kept)
	})

	t.Run("row 8: a reset after a failed re-read pass, then a retry pass that ends without an error", func(t *testing.T) {
		t.Parallel()
		r := newGenerationRow(t)
		kept := r.failedReread(t)
		r.reset(t)
		// No cursor row of a lower rules version stands now, so the retry pass's batch creates one
		// with this build's rules, reads no re-read, and the pass ends without an error.
		if _, err := r.fill.pass(t.Context()); err != nil {
			t.Fatalf("the retry pass over the emptied log: %v", err)
		}
		if retry := r.next(t, "the retry pass's first attempt at a batch"); retry.outcome != attemptWrote || retry.reread != (rereadProgress{}) {
			t.Errorf("the retry pass's first attempt reported %+v; want a batch that wrote, with no re-read progress kept: the progress %+v is of generation %d, which the reset ended",
				retry, kept, kept.generation)
		}

		newLog := r.commitNewLog(t, kept.cursor)
		if _, err := r.database.Pool.Exec(t.Context(), `delete from search_text_versions`); err != nil {
			t.Fatalf("empty the keyword table: %v", err)
		}
		r.writeLowerRulesCursor(t, kept.cursor)
		if err := r.fill.toHorizon(t.Context()); err != nil {
			t.Fatalf("the fill after the new log's cursor row of rules version 1: %v", err)
		}
		r.requireTheReReadStartedAgain(t, newLog, kept)
	})
}

// rereadType is the type of the events the rows' re-reads read again: one that rules version 1
// passed over (rereadTypes(1, RulesVersion)), and that this build's rules give a version of its
// own.
const rereadType = "message.edited"

// generationRow is one row of TestTheFillDropsWhatItKeptFromAnOlderGeneration: a database holding
// textversionstest.Issue and otherIssue, the broker its events are appended through, the one
// horizon and the one filler the row keeps throughout, and every attempt at a batch the filler
// reported (filler.afterBatch), in order. after, when the row sets it, runs in that seam after the
// report, so the row can hold the filler there.
type generationRow struct {
	database *store.Store
	broker   *events.Broker
	horizon  *events.Horizon
	fill     *filler
	attempts testwait.Stream[batchAttempt]
	after    func(ctx context.Context, attempt batchAttempt) error
}

// newGenerationRow is a row on a database of its own, its filler a testFiller of its horizon
// whose afterBatch reports to the row.
func newGenerationRow(t *testing.T) *generationRow {
	t.Helper()
	database := storetest.Open(t)
	textversionstest.SeedIssue(t, database)
	seedOtherIssue(t, database)
	r := &generationRow{database: database, broker: events.NewBroker(), horizon: events.NewHorizon(database.Pool)}
	r.fill = testFiller(database, r.horizon, io.Discard)
	r.fill.afterBatch = r.report
	return r
}

// report is the row's filler.afterBatch: it adds attempt to the row's attempts, then runs after.
func (r *generationRow) report(ctx context.Context, attempt batchAttempt) error {
	r.attempts.Add(attempt)
	if r.after != nil {
		return r.after(ctx, attempt)
	}
	return nil
}

// next waits for the next attempt the filler reported and answers it.
func (r *generationRow) next(t *testing.T, what string) batchAttempt {
	t.Helper()
	return testwait.Next(t, what, &r.attempts, func(batchAttempt) bool { return true })
}

// startPass starts a pass of the row's filler on a goroutine of its own, and answers the channel
// that receives what the pass returned.
func (r *generationRow) startPass(t *testing.T) <-chan error {
	ctx := t.Context()
	passed := make(chan error, 1)
	go func() {
		_, err := r.fill.pass(ctx)
		passed <- err
	}()
	return passed
}

// requirePassed waits for the pass whose end passed receives, and fails t when it answered an
// error.
func requirePassed(t *testing.T, what string, passed <-chan error) {
	t.Helper()
	if err := testwait.Receive(t, what+" to return", passed); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

// reset resets the event log under the filler as the test reset hook resets it for this reader:
// in one transaction it deletes the events, the keyword table and the fill's cursor row, and
// starts the events' ids again at 1, as TestTheFillStartsAgainAfterTheEventLogIsReset's second
// form does; then it resets the horizon, which moves its generation.
func (r *generationRow) reset(t *testing.T) {
	t.Helper()
	textversionstest.Commit(t, r.database, func(tx pgx.Tx) {
		for _, statement := range []string{
			`delete from events`,
			`delete from search_text_versions`,
			`delete from search_text_versions_fill`,
			`alter sequence events_id_seq restart`,
		} {
			if _, err := tx.Exec(t.Context(), statement); err != nil {
				t.Fatalf("reset the event log (%s): %v", statement, err)
			}
		}
	})
	r.horizon.Reset()
}

// commitOldLog is a bound row's old log: three comment.created events of textversionstest.Issue,
// each in a transaction of its own. It awaits the horizon until it has proven them, so the pass the
// row starts next reads them as its bound B, and answers B.
func (r *generationRow) commitOldLog(t *testing.T) int64 {
	t.Helper()
	var bound int64
	for range 3 {
		bound = commitComment(t, r.database, r.broker, textversionstest.Issue).id
	}
	if safe, err := r.horizon.Await(t.Context()); err != nil || safe != bound {
		t.Fatalf("the horizon over the old log of %d events is %d, %v; want %d", bound, safe, err, bound)
	}
	return bound
}

// requireTheBoundsAssertion is the bound's assertion, made while the filler is held at a seam
// with the bound B (bound, at least 3) it read before the reset: the row resets, holds the new
// log's event 1 open, commits events 2 to B+1 of otherIssue, lets the filler go (let), and waits
// for the attempt the old bound would have made, which must have written nothing. The new log's
// newest id has passed B, so only the boundary's check of the generation keeps that attempt from
// reading the new log up to B past the open event 1. Then the row commits event 1, lets the
// filler run to its horizon, and requires every event of the new log to have its version, event
// 1's first.
func (r *generationRow) requireTheBoundsAssertion(t *testing.T, bound int64, let func(), passed <-chan error) {
	t.Helper()
	ctx := t.Context()
	read := r.horizon.Generation()
	r.reset(t)
	open, startedAt := textversionstest.BeginTransaction(t, r.database)
	defer func() { _ = open.Rollback(context.Background()) }()
	first := appendComment(t, open, r.broker, textversionstest.Issue, startedAt)
	later := make([]int64, 0, bound)
	for range bound {
		later = append(later, commitComment(t, r.database, r.broker, otherIssue).id)
	}
	if first != 1 || later[0] != 2 || later[len(later)-1] != bound+1 {
		t.Fatalf("the new log's events took the ids %d and %v, want 1 held open and 2 to %d: the reset did not start the ids again",
			first, later, bound+1)
	}

	let()
	stale := r.next(t, "the attempt the bound read before the reset would have made")
	if stale.outcome != attemptStaleGeneration || stale.generation != read {
		t.Errorf("the attempt under the bound %d of generation %d, read before the reset, reported %+v; want %s: a batch under it reads the new log up to %d, past the open event %d",
			bound, read, stale, attemptStaleGeneration, bound, first)
	}
	if rows := countRows(t, r.database); rows != 0 {
		t.Errorf("while the new log's event %d was open the fill wrote %d rows of the new log, under the old log's bound %d", first, rows, bound)
	}

	if err := open.Commit(ctx); err != nil {
		t.Fatalf("commit the new log's event %d: %v", first, err)
	}
	requirePassed(t, "the pass once event 1 committed", passed)
	if err := r.fill.toHorizon(ctx); err != nil {
		t.Fatalf("the fill to the new log's horizon: %v", err)
	}
	if rows := textversionstest.RowsOf(t, r.database, first); rows != 1 {
		t.Fatalf("event %d, the new log's first, has %d versions in search_text_versions, want 1: the fill's cursor stands at %d, past it",
			first, rows, readCursorRow(t, r.database).eventID)
	}
	textversionstest.RequireOnlyRowsOf(t, r.database, textversionstest.OneEach(append([]int64{first}, later...)...))
}

// failedReread is row 5's setup, which rows 1, 6 and 8 share: an old log of two events of
// rereadType and a third whose payload no rule reads, under a cursor row of rules version 1 at the
// third, C. The row calls pass itself: its re-read batch decides the first two, commits, and fails
// at the third (rereadBatch), so the filler keeps the progress (C, A), with A the second event,
// past the log's first, and f.afterBatch reports failed. It answers that progress.
func (r *generationRow) failedReread(t *testing.T) rereadProgress {
	t.Helper()
	readable := r.commitRereadEvents(t, 2)
	unreadable := r.commitUnreadableRereadEvent(t)
	r.writeLowerRulesCursor(t, unreadable)
	if _, err := r.fill.pass(t.Context()); !errors.Is(err, errUnreadablePayload) {
		t.Fatalf("the pass whose re-read meets the unreadable event %d answered %v; want the rules' unreadable payload", unreadable, err)
	}
	failed := r.next(t, "the failed re-read pass's attempt at a batch")
	generation := r.horizon.Generation()
	want := batchAttempt{
		outcome: attemptFailed, generation: generation, cursor: unreadable, first: readable[0],
		reread: rereadProgress{cursor: unreadable, after: readable[1], generation: generation},
	}
	if failed != want {
		t.Fatalf("the failed re-read pass reported %+v; want %+v: a re-read batch that committed progress past the log's first event, then failed", failed, want)
	}
	return failed.reread
}

// commitRereadEvents commits n events of rereadType, each editing a message of its own on
// textversionstest.Issue and each in a transaction of its own, and answers their ids. Each starts
// a version under this build's rules and none under rules version 1.
func (r *generationRow) commitRereadEvents(t *testing.T, n int) []int64 {
	t.Helper()
	ids := make([]int64, 0, n)
	for index := range n {
		textversionstest.Commit(t, r.database, func(tx pgx.Tx) {
			ids = append(ids, appendPostEvent(t, tx, r.broker, rereadType, uuid.NewString(), fmt.Sprintf("The rotation moved to week %d.", index+1)))
		})
	}
	return ids
}

// commitUnreadableRereadEvent commits an event of rereadType whose payload carries no body, which
// no rule can read (errUnreadablePayload), as TestAFillStopsAtAnEventItsRulesCannotRead writes a
// comment.created, and answers its id.
func (r *generationRow) commitUnreadableRereadEvent(t *testing.T) int64 {
	t.Helper()
	key := textversionstest.Issue
	var id int64
	textversionstest.Commit(t, r.database, func(tx pgx.Tx) {
		appended, err := r.broker.Append(t.Context(), tx, model.Event{IssueKey: &key, Type: rereadType,
			Actor: model.Actor{Kind: "user", ID: "alice"}, Payload: map[string]any{"id": uuid.NewString(), "issue_key": key}})
		if err != nil {
			t.Fatalf("append the unreadable %s: %v", rereadType, err)
		}
		id = appended.ID
	})
	return id
}

// writeLowerRulesCursor runs a fill of rules version 1 (rulesVersion1), on a horizon of its own, to
// the log's horizon, as a fill of the build before this one writes the cursor row
// (TestTheCursorKeepsTheLowestRulesVersionThatWroteUpToIt): it passes over every event of
// rereadType and leaves the cursor row at the log's last event, want, with rules version 1, so the
// next batch of the row's filler reads again what it passed over (rereadBatch).
func (r *generationRow) writeLowerRulesCursor(t *testing.T, want int64) {
	t.Helper()
	older := testFiller(r.database, events.NewHorizon(r.database.Pool), io.Discard)
	older.rules = &rulesVersion1
	if err := older.toHorizon(t.Context()); err != nil {
		t.Fatalf("a fill of rules version 1: %v", err)
	}
	if got := readCursorRow(t, r.database); got.eventID != want || got.rules != 1 {
		t.Fatalf("the fill of rules version 1 left the cursor row at event %d with rules %d; want event %d and rules 1", got.eventID, got.rules, want)
	}
}

// commitNewLog commits the new log of the re-read's assertion after the reset: events 1 to cursor
// of rereadType (commitRereadEvents), and answers their ids.
func (r *generationRow) commitNewLog(t *testing.T, cursor int64) []int64 {
	t.Helper()
	ids := r.commitRereadEvents(t, int(cursor))
	if ids[0] != 1 || ids[len(ids)-1] != cursor {
		t.Fatalf("the new log's events took the ids %v, want 1 to %d: the reset did not start the ids again", ids, cursor)
	}
	return ids
}

// writeNewLog is the new log of the re-read's assertion (commitNewLog) under the cursor row
// written again at its last event, cursor, with rules version 1 (writeLowerRulesCursor): the
// cursor number the progress the filler kept from the old log names.
func (r *generationRow) writeNewLog(t *testing.T, cursor int64) []int64 {
	t.Helper()
	ids := r.commitNewLog(t, cursor)
	r.writeLowerRulesCursor(t, cursor)
	return ids
}

// requireTheReReadStartedAgain is the re-read's assertion, once the filler has run to its horizon
// over newLog, events 1 to C of rereadType under a cursor row of rules version 1 at C: event 1 has
// its version, which only a re-read that started again from the log's first event writes, since
// the progress kept from the old log (kept) stands after it at the same cursor number; and every
// event of the new log has its one version.
func (r *generationRow) requireTheReReadStartedAgain(t *testing.T, newLog []int64, kept rereadProgress) {
	t.Helper()
	if rows := textversionstest.RowsOf(t, r.database, newLog[0]); rows != 1 {
		t.Fatalf("event %d, the new log's first, has %d versions in search_text_versions, want 1: the re-read went on after event %d, from the progress %+v kept from the old log, whose cursor number %d the new log's cursor row names again, rather than start again from the log's first event",
			newLog[0], rows, kept.after, kept, kept.cursor)
	}
	textversionstest.RequireOnlyRowsOf(t, r.database, textversionstest.OneEach(newLog...))
}

// hold holds a filler in a seam the first time the seam calls wait, until the row lets it go:
// reached closes once the filler is held there, and let lets it go. Every later call passes at
// once. The row's end lets it go too, so a row that fails first leaves no filler held.
type hold struct {
	reached, release chan struct{}
	first, released  sync.Once
}

// newHold is a hold that t's end lets go.
func newHold(t *testing.T) *hold {
	h := &hold{reached: make(chan struct{}), release: make(chan struct{})}
	t.Cleanup(h.let)
	return h
}

// wait is the seam's call: the first holds the caller until let or until ctx ends.
func (h *hold) wait(ctx context.Context) error {
	held := false
	h.first.Do(func() { held = true })
	if !held {
		return nil
	}
	close(h.reached)
	select {
	case <-h.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// let lets the held filler go.
func (h *hold) let() { h.released.Do(func() { close(h.release) }) }

// heldObservationDB, once armed, lets one observation of the horizon run to its commit and then
// holds it, before the horizon sees its result, until the row lets it go: package events'
// gatedHorizonDB (horizon_test.go), which this package's tests cannot import. observed closes once
// the observation has committed. The row's end lets it go too.
type heldObservationDB struct {
	events.HorizonDB
	armed    atomic.Bool
	observed chan struct{}
	release  chan struct{}
	released sync.Once
}

// newHeldObservationDB is a heldObservationDB over db, unarmed, that t's end lets go.
func newHeldObservationDB(t *testing.T, db events.HorizonDB) *heldObservationDB {
	held := &heldObservationDB{HorizonDB: db, observed: make(chan struct{}), release: make(chan struct{})}
	t.Cleanup(held.let)
	return held
}

// let lets the held observation go.
func (db *heldObservationDB) let() { db.released.Do(func() { close(db.release) }) }

func (db *heldObservationDB) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	results := db.HorizonDB.SendBatch(ctx, batch)
	if !db.armed.CompareAndSwap(true, false) {
		return results
	}
	return &heldObservation{BatchResults: results, db: db}
}

// heldObservation is the armed observation's results, whose Close holds it.
type heldObservation struct {
	pgx.BatchResults
	db *heldObservationDB
}

func (r *heldObservation) Close() error {
	err := r.BatchResults.Close()
	close(r.db.observed)
	<-r.db.release
	return err
}
