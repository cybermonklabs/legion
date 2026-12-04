package docs

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A restoration holds no lock on the ask it restores, so a second pod on the release before
// LEGION-651 can answer the ask again between the plan and the write phase. The plan read the
// answer the decision was given on, and the parts queued behind the restore would write that
// answer back over the new one and clear owed_at over it. The restore's update names the answer
// the plan read, so it leaves the moved row alone and returns no id, and the restoration is
// refused (errDecidedWordingsMoved).
func TestARestorationRefusesAnAskAnsweredSinceItsPlan(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	service, original := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, original, "Context\n\n"+shipBlock)
	settleCurrentGeneration(t, service, original)
	answer, _ := decidedShip("answered")
	if err := closeSource(ctx, service, original, "ship", blockAskOn(t, service, original, "ship"), answer, nil); err != nil {
		t.Fatal(err)
	}
	source := blockAskOn(t, service, original, "ship")
	rewordAsAnEarlierRelease(t, service, original, source)

	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the restoration: %v", err)
	}
	defer tx.Rollback(ctx)
	queued, ledger := queueWrites(ctx, tx)
	restored, err := service.restoreWordings(queued, tx, nil)
	if err != nil {
		t.Fatalf("plan the restoration: %v", err)
	}
	if len(restored) != 1 || restored[0].ask != source.ID {
		t.Fatalf("the restoration planned %d asks (%v), want the reworded one", len(restored), restored)
	}

	// The second pod's answer, written on a connection of its own while the restoration's update
	// is still queued: the restoration holds no row of the ask, so this commits at once.
	moved := model.AskAnswer{User: "bob", Selected: []string{"Tuesday"}, At: time.Date(2026, 10, 10, 9, 0, 0, 0, time.UTC)}
	encoded, err := json.Marshal(moved)
	if err != nil {
		t.Fatalf("encode the second pod's answer: %v", err)
	}
	if _, err := service.store.Pool.Exec(ctx, `update asks set answer = $2 where id = $1`, source.ID, encoded); err != nil {
		t.Fatalf("answer the decided ask again: %v", err)
	}

	if err := ledger.runQueue(ctx, nil); !errors.Is(err, errDecidedWordingsMoved) {
		t.Fatalf("the restoration's write phase = %v, want %v", err, errDecidedWordingsMoved)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("roll the refused restoration back: %v", err)
	}
}

func TestRestoreDecidedWordingsCommitsEachAskOnItsOwn(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	service, firstDoc := newTestService(t)
	service.settle = time.Hour
	secondDoc := createIssueDocument(t, service.store, 2, "# Second")
	documents := make(map[string]string, 2)
	var asks []string
	for _, document := range []string{firstDoc, secondDoc} {
		seedServiceText(t, service, document, "Context\n\n"+shipBlock)
		settleCurrentGeneration(t, service, document)
		answer, _ := decidedShip("answered")
		if err := closeSource(ctx, service, document, "ship", blockAskOn(t, service, document, "ship"), answer, nil); err != nil {
			t.Fatal(err)
		}
		ask := blockAskOn(t, service, document, "ship")
		rewordAsAnEarlierRelease(t, service, document, ask)
		documents[ask.ID] = document
		asks = append(asks, ask.ID)
	}
	slices.Sort(asks)
	if _, err := service.store.Pool.Exec(ctx, `delete from doc_settlements_pending`); err != nil {
		t.Fatal(err)
	}
	hold, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = hold.Rollback(context.Background()) }()
	if _, err := hold.Exec(ctx, `select id from asks where id = $1 for no key update`, asks[1]); err != nil {
		t.Fatal(err)
	}
	var blocker int32
	if err := hold.QueryRow(ctx, `select pg_backend_pid()`).Scan(&blocker); err != nil {
		t.Fatal(err)
	}
	type outcome struct {
		restored, copies int
		err              error
	}
	finished := make(chan outcome, 1)
	go func() {
		restored, copies, err := service.RestoreDecidedWordings(ctx)
		finished <- outcome{restored, copies, err}
	}()
	testwait.Eventually(t, "the restoration to wait on the later ask", func() bool {
		var blocked bool
		err := service.store.Pool.QueryRow(ctx, `
			select exists (select from pg_stat_activity
				where datname = current_database() and $1 = any(pg_blocking_pids(pid)))`, blocker).Scan(&blocked)
		if err != nil {
			t.Fatal(err)
		}
		return blocked
	})
	require := func(ctx context.Context, id, wantQuestion string, wantOwed bool) {
		t.Helper()
		var question string
		var owes bool
		if err := service.store.Pool.QueryRow(ctx, `
			select question, exists (select from doc_settlements_pending where artifact_id = $2)
			from asks where id = $1`, id, documents[id]).Scan(&question, &owes); err != nil {
			t.Fatal(err)
		}
		if question != wantQuestion || owes != wantOwed {
			t.Errorf("ask %s: question %q, settlement owed %t; want %q, %t", id, question, owes, wantQuestion, wantOwed)
		}
	}
	require(ctx, asks[0], "Ship on Monday?", true)
	require(ctx, asks[1], "Ship on Tuesday?", false)
	cancel()
	if got := testwait.Receive(t, "the interrupted restore to roll back", finished); got.restored != 1 || got.copies != 0 || got.err == nil {
		t.Fatalf("interrupted restore = %+v, want one committed ask and an error", got)
	}
	ctx = testwait.Context(t)
	if err := hold.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if restored, copies, err := service.RestoreDecidedWordings(ctx); restored != 1 || copies != 0 || err != nil {
		t.Fatalf("resumed restore = %d asks, %d copies, %v; want only the later ask", restored, copies, err)
	}
	require(ctx, asks[1], "Ship on Monday?", true)
}
