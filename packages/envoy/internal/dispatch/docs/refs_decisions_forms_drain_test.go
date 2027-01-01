//go:build testhooks

package docs

import (
	"context"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func decisionsFormsOwedRows(t *testing.T, database *store.Store) map[string]time.Time {
	t.Helper()
	return owedRowsOf(t, database, "refs_decisions_forms_owed")
}

func decisionsFormsSeedOwedRows(t *testing.T, database *store.Store) map[string]time.Time {
	t.Helper()
	return owedRowsOf(t, database, "refs_decisions_forms_seed_owed")
}

func reconcileDecisionsForms(t *testing.T, service *Service) RefsFormsTick {
	t.Helper()
	tick, err := service.ReconcileRefsForms(context.Background(), refs.RefsDecisionsFormsOwed, refs.Owed{}, newFormsLiveAhead())
	if err != nil {
		t.Fatalf("decisions forms drain pass: %v", err)
	}
	return tick
}

func settleTheFormsQueueAsTheReleaseBeforeDoes(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `delete from refs_forms_owed`); err != nil {
		t.Fatalf("settle the forms queue as the release before does: %v", err)
	}
}

func TestTheDecisionsFormsDrainRestoresWhatTheReleaseBeforeIndexedAway(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	ctx := context.Background()
	comment := createRawComment(t, database, "The decisions: dispatch://CORE-2/decisions.")
	notes := createIndexedNotes(t, database, service,
		"The decisions: dispatch://CORE-2/decisions.\n\nThe page: https://dispatch.example/issues/CORE-1/decisions.\n")
	settleTheFormsQueueAsTheReleaseBeforeDoes(t, database)
	owed := decisionsFormsOwedRows(t, database)
	if len(owed) != 2 || owed["comment "+comment].IsZero() || owed["artifact "+notes].IsZero() {
		t.Fatalf("the decisions forms queue holds %v after the release before settled the forms queue, want the comment and the document", owed)
	}
	if forms := formsOwedRows(t, database); len(forms) != 0 {
		t.Fatalf("the forms queue holds %v after the settle, want it empty", forms)
	}
	page := holderOf(t, service, notes, "https://dispatch.example/issues/CORE-1/decisions")
	for _, statement := range []struct {
		sql  string
		args []any
	}{
		{`insert into refs (from_kind, from_id, to_kind, to_id) values ('artifact', $1, 'artifact', 'CORE-1/decisions-md')`, []any{notes}},
		{`insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, created_version)
		  values ($1::uuid, $2, 'CORE-1/notes#' || $2, 'artifact', 'CORE-1/decisions-md', 1)`, []any{notes, page}},
	} {
		if _, err := database.Pool.Exec(ctx, statement.sql, statement.args...); err != nil {
			t.Fatalf("write the edge the release before writes for the page's link: %v", err)
		}
	}

	tick := reconcileDecisionsForms(t, service)

	if tick.Texts != 1 || tick.Documents != 1 || tick.OwedTexts != 0 || tick.LiveAhead != 0 || tick.Unindexed != 0 {
		t.Fatalf("pass = %#v, want the comment and the document indexed and nothing left owed", tick)
	}
	assertRef(t, database, "comment", comment, "issue", "CORE-2", refsGrammarWritten)
	assertRef(t, database, "artifact", notes, "issue", "CORE-2", refsGrammarWritten)
	assertRef(t, database, "artifact", notes, "issue", "CORE-1", refsGrammarWritten)
	if slices.ContainsFunc(refsFrom(t, database, "artifact", notes), func(ref refRow) bool { return ref.ToKind == "artifact" }) {
		t.Fatalf("the document keeps the retired document's edge its link does not write: %#v", refsFrom(t, database, "artifact", notes))
	}
	pairs := blockPairsOf(t, database, notes)
	if slices.ContainsFunc(pairs, func(pair blockPair) bool { return pair.ToKind == "artifact" }) {
		t.Fatalf("the document's blocks keep the retired document's edge: %#v", pairs)
	}
	if !slices.ContainsFunc(pairs, func(pair blockPair) bool {
		return pair.BlockID == page && pair.ToKind == "issue" && pair.ToID == "CORE-1"
	}) {
		t.Fatalf("the document's blocks hold %#v, want block %s citing CORE-1", pairs, page)
	}
	if forms := formsOwedRows(t, database); len(forms) != 0 {
		t.Fatalf("the forms queue holds %v after the pass, want it empty", forms)
	}
	if decisions := decisionsFormsOwedRows(t, database); len(decisions) != 0 {
		t.Fatalf("the decisions forms queue holds %v after the pass, want it empty", decisions)
	}
}

func TestTheDecisionsFormsDrainSettlesAGoneDocument(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	var gone string
	if err := database.Pool.QueryRow(context.Background(), `select gen_random_uuid()::text`).Scan(&gone); err != nil {
		t.Fatalf("draw a uuid: %v", err)
	}
	if _, err := database.Pool.Exec(context.Background(), `insert into refs_decisions_forms_owed (kind, id) values ('artifact', $1::uuid)`, gone); err != nil {
		t.Fatalf("owe the gone document: %v", err)
	}

	tick := reconcileDecisionsForms(t, service)

	if tick.Gone != 1 || tick.OwedTexts != 0 {
		t.Fatalf("pass = %#v, want the gone document's row settled", tick)
	}
}

func TestOneTickOfTheFormsDutyDrainsBothQueues(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	older := createRawComment(t, database, "The plan: dispatch://CORE-2/plan.")
	decisions := createRawComment(t, database, "The decisions: dispatch://CORE-2/decisions.")
	if _, err := database.Pool.Exec(context.Background(), `delete from refs_forms_owed where kind = 'comment' and id = $1::uuid`, decisions); err != nil {
		t.Fatalf("settle the decisions comment's forms row as the release before does: %v", err)
	}

	duty := newFormsDuty()
	duty.drains = []*formsDrain{newFormsDrain(refs.RefsFormsOwed), newFormsDrain(refs.RefsDecisionsFormsOwed)}
	wait := service.refsFormsTick(context.Background(), duty)

	if wait != BlockIndexReconcileInterval {
		t.Fatalf("the tick asks to wait %v, want the interval %v: neither queue was full", wait, BlockIndexReconcileInterval)
	}
	if !citesIssue(t, database, "comment", older, "CORE-2") || !citesIssue(t, database, "comment", decisions, "CORE-2") {
		t.Fatalf("the forms queue's comment cites %#v and the decisions queue's %#v, want each to cite CORE-2",
			refsFrom(t, database, "comment", older), refsFrom(t, database, "comment", decisions))
	}
	if forms, owed := formsOwedRows(t, database), decisionsFormsOwedRows(t, database); len(forms) != 0 || len(owed) != 0 {
		t.Fatalf("the queues hold %v and %v after the tick, want both empty", forms, owed)
	}
}

// If this test fails because it is brittle, delete it.
func TestAFullFormsQueueDoesNotHoldBackTheDecisionsQueue(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		insert into refs_forms_owed (kind, id) select 'artifact', gen_random_uuid() from generate_series(1, $1::int)
	`, blockIndexDocumentBatch+1); err != nil {
		t.Fatalf("owe the forms queue more documents than a pass indexes: %v", err)
	}
	comment := createRawComment(t, database, "The decisions: dispatch://CORE-2/decisions.")
	if _, err := database.Pool.Exec(ctx, `delete from refs_forms_owed where kind = 'comment' and id = $1::uuid`, comment); err != nil {
		t.Fatalf("settle the comment's forms row as the release before does: %v", err)
	}

	duty := newFormsDuty()
	duty.drains = []*formsDrain{newFormsDrain(refs.RefsFormsOwed), newFormsDrain(refs.RefsDecisionsFormsOwed)}
	wait := service.refsFormsTick(ctx, duty)

	if wait != blockIndexStep {
		t.Fatalf("the tick asks to wait %v, want %v: the forms queue's pass was full", wait, blockIndexStep)
	}
	if forms := formsOwedRows(t, database); len(forms) != 1 {
		t.Fatalf("the forms queue holds %v after the tick, want the one document its pass left", forms)
	}
	if !citesIssue(t, database, "comment", comment, "CORE-2") {
		t.Fatalf("the decisions queue's comment cites %#v after a tick whose forms pass was full, want CORE-2", refsFrom(t, database, "comment", comment))
	}
	if decisions := decisionsFormsOwedRows(t, database); len(decisions) != 0 {
		t.Fatalf("the decisions queue holds %v after the tick, want it empty", decisions)
	}
}

func TestAFailedFormsPassDoesNotHoldBackTheDecisionsQueue(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	comment := createRawComment(t, database, "The decisions: dispatch://CORE-2/decisions.")
	if _, err := database.Pool.Exec(context.Background(), `delete from refs_forms_owed where kind = 'comment' and id = $1::uuid`, comment); err != nil {
		t.Fatalf("settle the comment's forms row as the release before does: %v", err)
	}
	forms := newFormsDrain(refs.RefsFormsOwed)
	forms.cursor = refs.Owed{Queue: refs.RefsFormsOwed, Kind: "comment", ID: "not-a-uuid", EnqueuedAt: time.Now()}

	duty := newFormsDuty()
	duty.drains = []*formsDrain{forms, newFormsDrain(refs.RefsDecisionsFormsOwed)}
	wait := service.refsFormsTick(context.Background(), duty)

	if wait != BlockIndexReconcileInterval {
		t.Fatalf("the tick asks to wait %v, want the interval %v: no queue reported a full batch", wait, BlockIndexReconcileInterval)
	}
	if !citesIssue(t, database, "comment", comment, "CORE-2") {
		t.Fatalf("the decisions queue's comment cites %#v after a tick whose forms pass failed, want CORE-2", refsFrom(t, database, "comment", comment))
	}
}

func TestTheBootstrapQueueRestoresTextStoredBeforeTheReleaseAndClearsTheLiveRowToo(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	ctx := context.Background()
	comment := createRawComment(t, database, "The decisions: dispatch://CORE-2/decisions.")
	notes := createIndexedNotes(t, database, service,
		"The decisions: dispatch://CORE-2/decisions.\n\nThe page: https://dispatch.example/issues/CORE-1/decisions.\n")
	page := holderOf(t, service, notes, "https://dispatch.example/issues/CORE-1/decisions")
	for _, statement := range []struct {
		sql  string
		args []any
	}{
		{`insert into refs (from_kind, from_id, to_kind, to_id) values ('artifact', $1, 'artifact', 'CORE-1/decisions-md')`, []any{notes}},
		{`insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, created_version)
		  values ($1::uuid, $2, 'CORE-1/notes#' || $2, 'artifact', 'CORE-1/decisions-md', 1)`, []any{notes, page}},
		{`insert into refs_decisions_forms_seed_owed (kind, id) values ('comment', $1::uuid), ('artifact', $2::uuid)`, []any{comment, notes}},
		{`delete from refs_forms_owed where kind = 'comment' and id = $1::uuid`, []any{comment}},
	} {
		if _, err := database.Pool.Exec(ctx, statement.sql, statement.args...); err != nil {
			t.Fatalf("store the text as a build that does not read the page does: %v", err)
		}
	}
	if live := decisionsFormsOwedRows(t, database); len(live) == 0 || live["comment "+comment].IsZero() {
		t.Fatalf("the live decisions queue holds %v after the relay, want the comment", live)
	}

	tick, err := service.ReconcileRefsForms(ctx, refs.RefsDecisionsFormsSeedOwed, refs.Owed{}, newFormsLiveAhead())
	if err != nil {
		t.Fatalf("bootstrap drain pass: %v", err)
	}

	if tick.Texts != 1 || tick.Documents != 1 || tick.OwedTexts != 0 || tick.LiveAhead != 0 || tick.Unindexed != 0 {
		t.Fatalf("pass = %#v, want the comment and the document indexed and nothing left owed", tick)
	}
	assertRef(t, database, "comment", comment, "issue", "CORE-2", refsGrammarWritten)
	assertRef(t, database, "artifact", notes, "issue", "CORE-2", refsGrammarWritten)
	assertRef(t, database, "artifact", notes, "issue", "CORE-1", refsGrammarWritten)
	if slices.ContainsFunc(refsFrom(t, database, "artifact", notes), func(ref refRow) bool { return ref.ToKind == "artifact" }) ||
		slices.ContainsFunc(blockPairsOf(t, database, notes), func(pair blockPair) bool { return pair.ToKind == "artifact" }) {
		t.Fatalf("the document keeps the retired document's edge: %#v, blocks %#v", refsFrom(t, database, "artifact", notes), blockPairsOf(t, database, notes))
	}
	for queue, owed := range map[string]map[string]time.Time{
		"refs_forms_owed":                formsOwedRows(t, database),
		"refs_store_forms_owed":          storeFormsOwedRows(t, database),
		"refs_result_forms_owed":         resultFormsOwedRows(t, database),
		"refs_one_source_owed":           oneSourceOwedRows(t, database),
		"refs_one_source_seed_owed":      oneSourceSeedOwedRows(t, database),
		"refs_decisions_forms_owed":      decisionsFormsOwedRows(t, database),
		"refs_decisions_forms_seed_owed": decisionsFormsSeedOwedRows(t, database),
	} {
		if len(owed) != 0 {
			t.Fatalf("%s holds %v after the pass, want it empty", queue, owed)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestTheFormsDutyStopsReadingTheBootstrapQueueOnceItIsEmpty(t *testing.T) {
	t.Parallel()
	requireTheDutyStopsReadingABootstrapQueueOnceItIsEmpty(t, refs.RefsDecisionsFormsSeedOwed)
}

func (d *formsDuty) queues() []*formsDrain {
	return append(append([]*formsDrain{}, d.drains...), d.one.live, d.one.bootstrap)
}

func bootstrapDrainOf(t *testing.T, drains []*formsDrain, queue refs.OwedQueue) *formsDrain {
	t.Helper()
	var found *formsDrain
	for _, drain := range drains {
		if drain.queue == queue {
			if found != nil {
				t.Fatalf("the duty drains %s twice", queue.Table())
			}
			found = drain
		}
	}
	if found == nil || !found.oneShot {
		t.Fatalf("the duty's drain of %s is %#v, want a one-shot drain of that bootstrap queue", queue.Table(), found)
	}
	return found
}

func requireTheDutyStopsReadingABootstrapQueueOnceItIsEmpty(t *testing.T, queue refs.OwedQueue) {
	t.Helper()
	database := storetest.Open(t)
	logs := &logtest.Recorder{}
	service := newTestServiceOnTo(t, database, slog.New(logs))
	ctx := testwait.ReadingContext(t)
	type progress struct {
		Wait         time.Duration
		Owed         int
		Done         bool
		Visited      bool
		ReadError    error
		ContextError error
	}
	readTick := func(duty *formsDuty, drain *formsDrain) progress {
		wait := service.refsFormsTick(ctx, duty)
		owed, err := queue.Count(ctx, database.Pool)
		return progress{Wait: wait, Owed: owed, Done: drain.done, ReadError: err, ContextError: ctx.Err()}
	}
	oweGoneDocuments := func(count int) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, `
			insert into `+queue.Table()+` (kind, id) select 'artifact', gen_random_uuid() from generate_series(1, $1::int)
		`, count); err != nil {
			t.Fatalf("owe %s %d gone documents: %v", queue.Table(), count, err)
		}
	}
	completeBootstrap := func(duty *formsDuty, drain *formsDrain) {
		t.Helper()
		if drain.done {
			t.Fatalf("%s is already done before the duty runs", queue.Table())
		}
		testwait.Until(t, queue.Table()+" to become empty and done, then the duty to become idle", func() (progress, bool) {
			wasDone := drain.done
			state := readTick(duty, drain)
			if state.ReadError != nil || state.ContextError != nil {
				return state, false
			}
			if state.Done && state.Owed != 0 {
				t.Fatalf("%s is done with %d rows still owed", queue.Table(), state.Owed)
			}
			if queue == refs.RefsOneSourceSeedOwed && !wasDone && state.Done && state.Wait != BlockIndexReconcileInterval {
				t.Fatalf("the final bootstrap drain of %s completed, but the same tick asks to wait %v, want %v", queue.Table(), state.Wait, BlockIndexReconcileInterval)
			}
			switch state.Wait {
			case blockIndexStep:
			case BlockIndexReconcileInterval:
				if state.Owed != 0 || !state.Done {
					t.Fatalf("the duty is idle with %s owing %d rows and done %t", queue.Table(), state.Owed, state.Done)
				}
			default:
				t.Fatalf("the duty asks to wait %v, want %v while busy or %v when idle", state.Wait, blockIndexStep, BlockIndexReconcileInterval)
			}
			return state, state.Wait == BlockIndexReconcileInterval
		})
	}
	oweGoneDocuments(blockIndexDocumentBatch + 1)
	duty := newFormsDuty()
	seed := bootstrapDrainOf(t, duty.queues(), queue)
	if owed, err := queue.Count(ctx, database.Pool); err != nil || owed != blockIndexDocumentBatch+1 || seed.done {
		t.Fatalf("%s owes %d rows and is done %t before the first tick, want %d rows and not done: %v",
			queue.Table(), owed, seed.done, blockIndexDocumentBatch+1, err)
	}
	first := readTick(duty, seed)
	if first.ReadError != nil || first.ContextError != nil {
		t.Fatalf("read the first duty tick of %s: %+v", queue.Table(), first)
	}
	if first.Wait != blockIndexStep || first.Done || first.Owed == 0 {
		t.Fatalf("after the first tick of %s: %+v, want %v, not done and rows still owed", queue.Table(), first, blockIndexStep)
	}
	completeBootstrap(duty, seed)

	oweGoneDocuments(1)
	testwait.Until(t, "the duty to become idle without reading the completed "+queue.Table(), func() (progress, bool) {
		state := readTick(duty, seed)
		if state.ReadError != nil || state.ContextError != nil {
			return state, false
		}
		if state.Owed != 1 || !state.Done {
			t.Fatalf("%s owes %d rows and is done %t after completion, want the inserted row untouched and done", queue.Table(), state.Owed, state.Done)
		}
		switch state.Wait {
		case blockIndexStep, BlockIndexReconcileInterval:
		default:
			t.Fatalf("the completed duty asks to wait %v, want %v while busy or %v when idle", state.Wait, blockIndexStep, BlockIndexReconcileInterval)
		}
		return state, state.Wait == BlockIndexReconcileInterval
	})

	failing := newFormsDuty()
	failed := bootstrapDrainOf(t, failing.queues(), queue)
	failed.cursor = refs.Owed{Queue: queue, Kind: "artifact", ID: "not-a-uuid", EnqueuedAt: time.Now()}
	if _, err := database.Pool.Exec(ctx, `delete from `+queue.Table()); err != nil {
		t.Fatalf("empty %s: %v", queue.Table(), err)
	}
	testwait.Until(t, "the duty to report "+queue.Table()+"'s invalid cursor and idle cadence without ending its drain", func() (progress, bool) {
		before := len(logs.Records())
		state := readTick(failing, failed)
		if state.ReadError != nil || state.ContextError != nil {
			return state, false
		}
		if state.Done {
			t.Fatalf("a pass of %s that failed ended its drain, want it read again", queue.Table())
		}
		state.Visited = slices.ContainsFunc(logs.Records()[before:], func(record slog.Record) bool {
			if record.Level != slog.LevelError || record.Message != "dispatch: refs forms reconciliation" {
				return false
			}
			var loggedQueue string
			var loggedError error
			record.Attrs(func(attribute slog.Attr) bool {
				switch attribute.Key {
				case "queue":
					loggedQueue = attribute.Value.Resolve().String()
				case "error":
					loggedError, _ = attribute.Value.Resolve().Any().(error)
				}
				return true
			})
			return loggedQueue == queue.Table() && loggedError != nil
		})
		switch state.Wait {
		case blockIndexStep:
		case BlockIndexReconcileInterval:
			if !state.Visited {
				t.Fatalf("the duty is idle without a new invalid-cursor error for %s", queue.Table())
			}
		default:
			t.Fatalf("the failing duty asks to wait %v, want %v while busy or %v when idle", state.Wait, blockIndexStep, BlockIndexReconcileInterval)
		}
		return state, state.Visited && state.Wait == BlockIndexReconcileInterval
	})
	failed.cursor = refs.Owed{}
	completeBootstrap(failing, failed)
}
