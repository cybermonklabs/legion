package docs

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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

// On a closed issue, the delete of a document rewrites each ask the close withdrew to
// document_deleted, and the document's restore rewrites it back to withdrawn, each with an
// ask.resolved marked quiet (api's withdrawDocumentAsks and restoreDocumentAsks). That rewrite
// decides nothing, so the repair weighs no edit against it: an ask the close withdrew, reworded
// after that by a task of an earlier release and then rewritten by the delete, gets back the
// wording the close withdrew it on, and keeps the resolution the delete wrote.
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

// resolveAsTheServer resolves ask, a block ask of document, with kind and reason, as alice, the
// way the close of the document's issue withdraws an open ask (api's recordWithdrawnAsksTx) and,
// quiet, the way the delete of the document rewrites an ask the close withdrew
// (withdrawDocumentAsks): through the one writer of an ask's answer state (WriteAskResolution),
// then one ask.resolved event, marked quiet with thread_logins [] when quiet, and what the
// resolution states on the ask's node under it.
func resolveAsTheServer(t *testing.T, service *Service, document string, ask model.Ask, kind, reason string, quiet bool) {
	t.Helper()
	ctx := context.Background()
	alice := model.Actor{ActorRecord: dispatchwire.ActorRecord{Kind: "user", ID: "alice"}}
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
