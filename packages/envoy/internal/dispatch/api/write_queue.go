package api

import (
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/writequeue"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type writeQueue interface {
	Queue(step writequeue.Step) error
	ReadContext(ctx context.Context) context.Context
}

func queueExec(queue writeQueue, sql string, args ...any) error {
	return queue.Queue(func(b *store.WriteBatch) error {
		b.Queue("", sql, args...)
		return nil
	})
}

func (s *server) queueEvent(queue writeQueue, event model.Event) (*model.Event, error) {
	return s.queueStampedEvent(queue, event, "", "")
}

func (s *server) queueStampedEvent(queue writeQueue, event model.Event, fromKind, fromID string) (*model.Event, error) {
	return s.queueLoggedEvent(queue, event, nil, fromKind, fromID)
}

func (s *server) queueLoggedEvent(queue writeQueue, event model.Event, logins *events.Logins, fromKind, fromID string) (*model.Event, error) {
	appended := new(model.Event)
	return appended, queue.Queue(func(b *store.WriteBatch) error {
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
	held, err := refs.AskBlockHeld(ctx, tx, ask)
	if err != nil {
		return model.ReferenceChanges{}, err
	}
	document := refs.PendingAskDocument(ask)
	reader := refs.NewReaderInScope(ctx, tx, ask.Author, "ask", ask.ID, s.deps.Origins, document)
	indexed := refs.AskIndexedText(ask, held)
	located := reader.Mentions(indexed.Question)
	replacement, changes, err := planFoundReferences(ctx, tx, "ask", ask.ID, text.Refs(located), nil)
	if err != nil {
		return model.ReferenceChanges{}, err
	}
	if err := queueReplacement(ledger, replacement); err != nil {
		return model.ReferenceChanges{}, err
	}
	return s.queueAskParts(ctx, ledger, ask, indexed, document, ask.CreatedAt, true, changes)
}

func (s *server) queueEditedReferences(ctx context.Context, tx pgx.Tx, queue writeQueue, writer model.Actor, fromKind, fromID, previous, body string) (model.ReferenceChanges, error) {
	ctx = queue.ReadContext(ctx)
	found := text.Refs(refs.NewReader(ctx, tx, writer, fromKind, fromID, s.deps.Origins).Mentions(body))
	replacement, changes, err := planFoundReferences(ctx, tx, fromKind, fromID, found, refs.EditedTargets(previous, body, s.deps.Origins, found))
	if err != nil {
		return model.ReferenceChanges{}, err
	}
	return changes, queueReplacement(queue, replacement)
}

func (s *server) queueItemReferences(ctx context.Context, tx pgx.Tx, queue writeQueue, writer model.Actor, kind refs.ItemKind, itemID, body string, source refs.PendingSource, at time.Time, cites bool, read *itemReads) (model.ReferenceChanges, error) {
	ctx = queue.ReadContext(ctx)
	changes, write, err := s.planPendingItem(ctx, tx, writer, kind, itemID, body, source, at, cites, read)
	if err != nil {
		return model.ReferenceChanges{}, err
	}
	return changes, queue.Queue(write)
}

func (s *server) planPendingItem(
	ctx context.Context, tx pgx.Tx, writer model.Actor, kind refs.ItemKind, itemID, body string,
	source refs.PendingSource, at time.Time, cites bool, read *itemReads,
) (model.ReferenceChanges, writequeue.Step, error) {
	targets, write, err := s.preparePendingItem(ctx, tx, writer, kind, itemID, body, source, at, cites, read)
	if err != nil {
		return model.ReferenceChanges{}, nil, err
	}
	changes, err := refs.CountedChanges(ctx, tx, targets)
	return changes, write, err
}

func (s *server) preparePendingItem(
	ctx context.Context, tx pgx.Tx, writer model.Actor, kind refs.ItemKind, itemID, body string,
	source refs.PendingSource, at time.Time, cites bool, read *itemReads,
) ([]refs.Target, writequeue.Step, error) {
	return s.prepareItemWrite(ctx, tx, writer, kind, itemID, body, refs.NewPendingDocument(string(kind), source), at, cites, nil, nil, read)
}

func (s *server) queueEditedItemReferences(ctx context.Context, tx pgx.Tx, queue writeQueue, writer model.Actor, kind refs.ItemKind, itemID, previous, body string, at time.Time, carried *refs.CarriedEdit) (model.ReferenceChanges, error) {
	changes, write, err := s.planEditedItem(queue.ReadContext(ctx), tx, writer, kind, itemID, previous, body, at, carried)
	if err != nil {
		return model.ReferenceChanges{}, err
	}
	return changes, queue.Queue(write)
}

func (s *server) planEditedItem(
	ctx context.Context, tx pgx.Tx, writer model.Actor, kind refs.ItemKind, itemID, previous, body string, at time.Time, carried *refs.CarriedEdit,
) (model.ReferenceChanges, writequeue.Step, error) {
	targets, write, err := s.prepareItemWrite(ctx, tx, writer, kind, itemID, body, nil, at, true, carried, func(found []text.Ref) []refs.Target {
		return refs.EditedTargets(previous, body, s.deps.Origins, found)
	}, nil)
	if err != nil {
		return model.ReferenceChanges{}, nil, err
	}
	changes, err := refs.CountedChanges(ctx, tx, targets)
	return changes, write, err
}

func (s *server) prepareItemWrite(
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
) ([]refs.Target, writequeue.Step, error) {
	index, err := read.itemIndex(ctx, tx, kind, itemID)
	if err != nil {
		return nil, nil, err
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
		return nil, nil, err
	}
	var replacement refs.Replacement
	var targets []refs.Target
	if cites {
		found := text.Refs(located)
		moved := indexing.Moved()
		if edited != nil {
			moved = slices.Concat(moved, edited(found))
		}
		held, err := read.heldTargets(ctx, tx, string(kind), itemID)
		if err != nil {
			return nil, nil, err
		}
		replacement = refs.PlanReplaceFrom(held, string(kind), itemID, found, nil).SettlingForms()
		targets = slices.Concat(replacement.Changed(), moved)
	}
	return targets, func(b *store.WriteBatch) error {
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

func queueReplacement(queue writeQueue, replacement refs.Replacement) error {
	return queue.Queue(func(b *store.WriteBatch) error {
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
