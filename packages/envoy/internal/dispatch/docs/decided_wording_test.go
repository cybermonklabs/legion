package docs

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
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

	moved := model.AskAnswer{User: "bob", Selected: []string{"Tuesday"}, At: time.Date(2026, 10, 10, 9, 0, 0, 0, time.UTC)}
	encoded, err := json.Marshal(moved)
	if err != nil {
		t.Fatalf("encode the second pod's answer: %v", err)
	}
	if _, err := service.store.Pool.Exec(ctx, `update asks set answer = $2 where id = $1`, source.ID, encoded); err != nil {
		t.Fatalf("answer the decided ask again: %v", err)
	}

	if err := ledger.writes.Send(ctx); !errors.Is(err, errDecidedWordingsMoved) {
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

//nolint:paralleltest // it installs a process-wide block schema.
func TestARestorationAnInstallOvertakesIsMadeAgainAndStoredOnce(t *testing.T) {
	useCalloutKindUncreatable(t)
	ctx := context.Background()
	service, original := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, original, "Context\n\n"+shipBlock)
	settleCurrentGeneration(t, service, original)
	answer, _ := decidedShip("answered")
	if err := closeSource(ctx, service, original, "ship", blockAskOn(t, service, original, "ship"), answer, nil); err != nil {
		t.Fatal(err)
	}
	rewordAsAnEarlierRelease(t, service, original, blockAskOn(t, service, original, "ship"))

	checks := 0
	OnTransactionSchemaCheckForTest(func() {
		checks++
		if checks == 1 {
			installRespellingSchema(t)
		}
	})
	testcleanup.Add(t, func() { OnTransactionSchemaCheckForTest(nil) })
	if restored, copies, err := service.RestoreDecidedWordings(ctx); err != nil || restored != 1 || copies != 0 {
		t.Fatalf("the restoration an install overtook restored %d asks and marked %d copies owed (%v), want the one ask and no copy", restored, copies, err)
	}
	if checks != 2 {
		t.Fatalf("the restoration reached %d commits, want 2: the one the install overtook and its repeat", checks)
	}
	if decided := blockAskOn(t, service, original, "ship"); decided.Question != "Ship on Monday?" {
		t.Fatalf("the ask reads %q after the restoration, want the wording it was decided on", decided.Question)
	}
}

// On a closed issue, an earlier build's delete of a document rewrote each ask the close withdrew
// to document_deleted, and the document's restore rewrote it back to withdrawn, each with an
// ask.resolved marked quiet; no route of this build writes such a rewrite, but a database that
// build served can hold one. That rewrite decides nothing, so the repair weighs no edit against
// it: an ask the close withdrew, reworded after that by a task of an earlier release and then
// rewritten by the delete, gets back the wording the close withdrew it on, and keeps the
// resolution the delete wrote.
func TestARestorationTakesNoQuietResolutionForADecision(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	service, original := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, original, "Context\n\n"+shipBlock)
	settleCurrentGeneration(t, service, original)
	resolveAsTheServer(t, service, original, blockAskOn(t, service, original, "ship"),
		model.AskResolutionWithdrawn, "Withdrawn by the close of DOC-1.", false)
	rewordAsAnEarlierRelease(t, service, original, blockAskOn(t, service, original, "ship"))
	resolveAsTheServer(t, service, original, blockAskOn(t, service, original, "ship"),
		model.AskResolutionDocumentDeleted, "Withdrawn by the delete of the document.", true)

	if restored, copies, err := service.RestoreDecidedWordings(ctx); err != nil || restored != 1 || copies != 0 {
		t.Fatalf("the boot's restoration restored %d asks and marked %d copies owed (%v), want the withdrawn ask and no copy", restored, copies, err)
	}
	decided := blockAskOn(t, service, original, "ship")
	if decided.Question != "Ship on Monday?" || len(decided.Options) != 2 || decided.Options[0].Label != "Yes" {
		t.Fatalf("the withdrawn ask reads %q %v after the restoration, want the wording the close withdrew it on", decided.Question, decided.Options)
	}
	if decided.State != "resolved" || decided.Resolution == nil || decided.Resolution.Kind != model.AskResolutionDocumentDeleted {
		t.Fatalf("the withdrawn ask is %s %+v after the restoration, want the delete's resolution", decided.State, decided.Resolution)
	}
}

func resolveAsTheServer(t *testing.T, service *Service, document string, ask model.Ask, kind, reason string, quiet bool) {
	t.Helper()
	ctx := context.Background()
	alice := model.Actor{Kind: "user", ID: "alice"}
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the %s resolution: %v", kind, err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	owner, _, err := lockArtifactOwner(joined, tx, document)
	if err != nil {
		t.Fatalf("lock the document's owner row: %v", err)
	}
	var held graphstore.Uncaused
	resolved, err := WriteAskResolution(joined, tx, ask, kind, reason, alice, &held)
	if err != nil {
		t.Fatalf("write the %s resolution: %v", kind, err)
	}
	payload := model.NewAskEventPayload(resolved, model.ReferenceChanges{}, "")
	if quiet {
		payload.Quiet = true
		payload.ThreadLogins = []string{}
	}
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		if err := service.events.QueueAppend(b, documentAskEvent(owner, document, "ask.resolved", alice, payload), func(model.Event) {}); err != nil {
			return err
		}
		graphstore.QueueCaused(b, held, graphstore.LatestEvent)
		return nil
	}); err != nil {
		t.Fatalf("queue the %s resolution's ask.resolved: %v", kind, err)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit the %s resolution: %v", kind, err)
	}
}
