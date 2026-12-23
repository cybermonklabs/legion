package api

import (
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func queueExec(ledger *docs.Ledger, sql string, args ...any) error {
	return ledger.Queue(func(b *store.WriteBatch) error {
		b.Queue("", sql, args...)
		return nil
	})
}

func (s *server) queueEvent(ledger *docs.Ledger, event model.Event) (*model.Event, error) {
	return s.queueStampedEvent(ledger, event, "", "")
}

func (s *server) queueStampedEvent(ledger *docs.Ledger, event model.Event, fromKind, fromID string) (*model.Event, error) {
	return s.queueLoggedEvent(ledger, event, nil, fromKind, fromID)
}

func (s *server) queueLoggedEvent(ledger *docs.Ledger, event model.Event, logins *events.Logins, fromKind, fromID string) (*model.Event, error) {
	appended := new(model.Event)
	return appended, ledger.Queue(func(b *store.WriteBatch) error {
		return s.queueLoggedEventOn(b, event, logins, fromKind, fromID, func(written model.Event) { *appended = written })
	})
}

func (s *server) queueLoggedEventOn(
	b *store.WriteBatch, event model.Event, logins *events.Logins, fromKind, fromID string, appended func(model.Event),
) error {
	if err := s.deps.Events.QueueAppendWithLogins(b, event, logins, appended); err != nil {
		return err
	}
	if fromKind != "" {
		refs.QueueStamp(b, fromKind, fromID)
	}
	return nil
}

func (s *server) queueNewAskReferences(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, ask model.Ask) (model.ReferenceChanges, error) {
	ctx = ledger.ReadContext(ctx)
	document := refs.PendingAskDocument(ask)
	located := refs.NewReaderInScope(ctx, tx, ask.Author, "ask", ask.ID, s.deps.Origins, document).Mentions(ask.Question)
	replacement, changes, err := planFoundReferences(ctx, tx, "ask", ask.ID, text.Refs(located), nil)
	if err != nil {
		return model.ReferenceChanges{}, err
	}
	if err := queueReplacement(ledger, replacement); err != nil {
		return model.ReferenceChanges{}, err
	}
	return s.queueAskParts(ctx, ledger, ask, document, ask.CreatedAt, true, changes)
}

func (s *server) queueEditedReferences(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, writer model.Actor, fromKind, fromID, previous, body string) (model.ReferenceChanges, error) {
	ctx = ledger.ReadContext(ctx)
	found := text.Refs(refs.NewReader(ctx, tx, writer, fromKind, fromID, s.deps.Origins).Mentions(body))
	replacement, changes, err := planFoundReferences(ctx, tx, fromKind, fromID, found, refs.EditedTargets(previous, body, s.deps.Origins, found))
	if err != nil {
		return model.ReferenceChanges{}, err
	}
	return changes, queueReplacement(ledger, replacement)
}

func (s *server) queueItemReferences(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, writer model.Actor, kind refs.ItemKind, itemID, body string, source refs.PendingSource, at time.Time, cites bool, read *itemReads) (model.ReferenceChanges, error) {
	ctx = ledger.ReadContext(ctx)
	changes, write, err := s.planPendingItem(ctx, tx, writer, kind, itemID, body, source, at, cites, read)
	if err != nil {
		return model.ReferenceChanges{}, err
	}
	return changes, ledger.Queue(write)
}

func (s *server) planPendingItem(
	ctx context.Context, tx pgx.Tx, writer model.Actor, kind refs.ItemKind, itemID, body string,
	source refs.PendingSource, at time.Time, cites bool, read *itemReads,
) (model.ReferenceChanges, docs.WriteStep, error) {
	return s.planItemWrite(ctx, tx, writer, kind, itemID, body, refs.NewPendingDocument(string(kind), source), at, cites, nil, nil, read)
}

func (s *server) queueEditedItemReferences(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, writer model.Actor, kind refs.ItemKind, itemID, previous, body string, at time.Time, carried *refs.CarriedEdit) (model.ReferenceChanges, error) {
	changes, write, err := s.planEditedItem(ledger.ReadContext(ctx), tx, writer, kind, itemID, previous, body, at, carried)
	if err != nil {
		return model.ReferenceChanges{}, err
	}
	return changes, ledger.Queue(write)
}

func (s *server) planEditedItem(
	ctx context.Context, tx pgx.Tx, writer model.Actor, kind refs.ItemKind, itemID, previous, body string, at time.Time, carried *refs.CarriedEdit,
) (model.ReferenceChanges, docs.WriteStep, error) {
	return s.planItemWrite(ctx, tx, writer, kind, itemID, body, nil, at, true, carried, func(found []text.Ref) []refs.Target {
		return refs.EditedTargets(previous, body, s.deps.Origins, found)
	}, nil)
}

func (s *server) planItemWrite(
	ctx context.Context,
	tx pgx.Tx,
	writer model.Actor,
	kind refs.ItemKind,
	itemID, body string,
	document *refs.PendingDocument,
	at time.Time,
	cites bool,
	carried *refs.CarriedEdit,
	edited func(found []text.Ref) []refs.Target,
	read *itemReads,
) (model.ReferenceChanges, docs.WriteStep, error) {
	index, err := read.itemIndex(ctx, tx, kind, itemID)
	if err != nil {
		return model.ReferenceChanges{}, nil, err
	}
	if edited != nil {
		index = index.Edited()
	}
	var located []text.Located
	if cites {
		located = refs.NewReaderInScope(ctx, tx, writer, string(kind), itemID, s.deps.Origins, document).Mentions(body)
	}
	indexing, err := refs.PlanItemIndex(index, kind, itemID, body, s.deps.Origins, at, located, carried)
	if err != nil {
		return model.ReferenceChanges{}, nil, err
	}
	var replacement refs.Replacement
	var changes model.ReferenceChanges
	if cites {
		found := text.Refs(located)
		moved := indexing.Moved()
		if edited != nil {
			moved = slices.Concat(moved, edited(found))
		}
		held, err := read.heldTargets(ctx, tx, string(kind), itemID)
		if err != nil {
			return model.ReferenceChanges{}, nil, err
		}
		if replacement, changes, err = planHeldReferences(ctx, tx, held, string(kind), itemID, found, moved); err != nil {
			return model.ReferenceChanges{}, nil, err
		}
		replacement = replacement.SettlingForms()
	}
	return changes, func(b *store.WriteBatch) error {
		indexing.Queue(b)
		if cites {
			replacement.Queue(b)
		}
		return nil
	}, nil
}

type itemReads struct {
	index refs.ItemIndex
	held  []refs.Target
}

func (r *itemReads) itemIndex(ctx context.Context, tx pgx.Tx, kind refs.ItemKind, itemID string) (refs.ItemIndex, error) {
	if r != nil {
		return r.index, nil
	}
	return refs.ReadItemIndex(ctx, tx, kind, itemID)
}

func (r *itemReads) heldTargets(ctx context.Context, tx pgx.Tx, fromKind, fromID string) ([]refs.Target, error) {
	if r != nil {
		return r.held, nil
	}
	return refs.HeldTargets(ctx, tx, fromKind, fromID)
}

func queueReplacement(ledger *docs.Ledger, replacement refs.Replacement) error {
	return ledger.Queue(func(b *store.WriteBatch) error {
		replacement.Queue(b)
		return nil
	})
}

func planFoundReferences(ctx context.Context, tx pgx.Tx, fromKind, fromID string, found []text.Ref, moved []refs.Target) (refs.Replacement, model.ReferenceChanges, error) {
	held, err := refs.HeldTargets(ctx, tx, fromKind, fromID)
	if err != nil {
		return refs.Replacement{}, model.ReferenceChanges{}, err
	}
	return planHeldReferences(ctx, tx, held, fromKind, fromID, found, moved)
}

func planHeldReferences(ctx context.Context, tx pgx.Tx, held []refs.Target, fromKind, fromID string, found []text.Ref, moved []refs.Target) (refs.Replacement, model.ReferenceChanges, error) {
	replacement := refs.PlanReplaceFrom(held, fromKind, fromID, found, nil)
	changes, err := refs.CountedChanges(ctx, tx, slices.Concat(replacement.Changed(), moved))
	if err != nil {
		return refs.Replacement{}, model.ReferenceChanges{}, err
	}
	return replacement, changes, nil
}

func appendedEvents(events ...*model.Event) []model.Event {
	appended := make([]model.Event, len(events))
	for index, event := range events {
		appended[index] = *event
	}
	return appended
}

// discardLedger ends the request's use of ledger (docs.Ledger.Discard), which each route that
// joins one defers. The one work beneath the discard that can fail is the document settlement it
// may arm, which runs on the document service's timer goroutine after the request has answered and
// logs its own failure, so the census holds it here as a Drops stop, on a function of package api
// whose signature it reads (capabilitycensus.Stops).
func discardLedger(ledger *docs.Ledger) {
	ledger.Discard()
}

// scheduleSettlement queues the settlement of artifactID's document after the request's
// transaction has committed (docs.API.ScheduleSettlement). The settlement runs on the document
// service's timer goroutine after the request has answered and logs its own failure, so the census
// holds it here as a Drops stop, as it holds discardLedger.
func (s *server) scheduleSettlement(artifactID string) {
	s.deps.Docs.ScheduleSettlement(artifactID)
}
