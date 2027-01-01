package asking

import (
	"context"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

// RunEdit is the edit that a run of a model makes to the words of an ask.
type RunEdit struct {
	Run  asks.Rewriting
	Edit Edit
	// Judge refuses the edit where the run may no longer make it. ask is the ask as the edit
	// finds it, and state the state of the run, or "" where a newer run took its place.
	Judge func(ask asks.Ask, state string) error
	// Record queues what the run keeps of the edit that it made at a time.
	Record func(b *store.WriteBatch, at time.Time)
}

// EditRefused is an edit that the ask, its owner or its document does not take. Err can also be
// a read that failed on the way to that answer, which is no refusal.
type EditRefused struct{ Err error }

func (e *EditRefused) Error() string { return e.Err.Error() }

func (e *EditRefused) Unwrap() error { return e.Err }

// RewordInRun is Reword for a run of a model, which returns when the ask took the words. It fails
// with an EditRefused, with what Judge returns, or with what kept it from writing.
func (a *Asks) RewordInRun(ctx context.Context, run RunEdit, who model.Actor) (Reworded, time.Time, error) {
	type taken struct {
		words Reworded
		at    time.Time
	}
	made, err := docs.UnderTransactionSchema(ctx, func(ctx context.Context) (taken, error) {
		words, at, err := a.rewordInRun(ctx, run, who)
		return taken{words: words, at: at}, err
	})
	return made.words, made.at, err
}

func (a *Asks) rewordInRun(ctx context.Context, run RunEdit, who model.Actor) (Reworded, time.Time, error) {
	var reworded Reworded
	var event *model.Event
	var at time.Time
	var lock store.OwnerLock
	committed, err := a.withDocuments(ctx, func(ctx context.Context, tx store.Tx) error {
		if err := a.holding(run.Run.AskID, ToRewordInRun, &lock)(ctx, tx); err != nil {
			return &EditRefused{err}
		}
		return nil
	}, nil, func(joined context.Context, tx store.Tx, ledger *docs.Ledger) error {
		current, err := a.heldAsk(joined, ledger, lock, run.Run.AskID)
		if err != nil {
			return &EditRefused{err}
		}
		if err := a.Server.RefuseDeletedScope(joined, tx, current.Ask); err != nil {
			return &EditRefused{err}
		}
		state, err := run.Run.State(joined, tx)
		if err != nil {
			return err
		}
		if err := run.Judge(current.Ask, state); err != nil {
			return err
		}
		edit := run.Edit
		if document := current.Ask.BlockArtifactID; document != nil {
			deletes, err := docs.DocumentDeletes(joined, tx, *document)
			if err != nil {
				return &EditRefused{err}
			}
			edit.QuestionMarkdown, edit.Deletes = true, &deletes
			edit.rewriteStarted, err = run.Run.StartedAt(joined, tx)
			if err != nil {
				return err
			}
		}
		if reworded, event, err = a.rewordHeld(joined, ledger, lock, current.Ask, edit, who); err != nil {
			return &EditRefused{err}
		}
		if at, err = ledger.Now(joined); err != nil {
			return err
		}
		return ledger.Queue(func(b *store.WriteBatch) error {
			run.Record(b, at)
			return nil
		})
	})
	if err != nil {
		return Reworded{}, time.Time{}, err
	}
	reworded.Events, reworded.CommittedAt = stored([]*model.Event{event}), committed
	return reworded, at, nil
}
