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
	replacement, changes, err := planFoundReferences(ctx, tx, store.OwnerOf(ask.IssueKey, ask.ArtifactID), "ask", ask.ID, text.Refs(located), nil)
	if err != nil {
		return model.ReferenceChanges{}, err
	}
	if err := queueReplacement(ledger, replacement); err != nil {
		return model.ReferenceChanges{}, err
	}
	return s.queueAskParts(ctx, ledger, ask, document, ask.CreatedAt, true, changes)
}

// of its edges shows, cut against this server's deployment (refs.EditedTargets), and are named
// for the event of owner, the source's (refs.CountedChanges). The source's row
func (s *server) queueEditedReferences(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, writer model.Actor, owner *store.Owner, fromKind, fromID, previous, body string) (model.ReferenceChanges, error) {
	ctx = ledger.ReadContext(ctx)
	found := text.Refs(refs.NewReader(ctx, tx, writer, fromKind, fromID, s.deps.Origins).Mentions(body))
	replacement, changes, err := planFoundReferences(ctx, tx, owner, fromKind, fromID, found, refs.EditedTargets(previous, body, s.deps.Origins, found))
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
	return s.planItemWrite(ctx, tx, writer, store.OwnerOf(source.IssueKey, source.ArtifactID), kind, itemID, body, refs.NewPendingDocument(string(kind), source), at, cites, nil, nil, read)
}

// text, refs.IndexItem); writer is the author the comment's row records and owner the owner of
// its events: planEditedItem, read under the ledger the write queues on and queued on it. A
// carried id the index refuses returns its *itemblocks.CarriedError.
func (s *server) queueEditedItemReferences(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, writer model.Actor, owner *store.Owner, kind refs.ItemKind, itemID, previous, body string, at time.Time, carried *refs.CarriedEdit) (model.ReferenceChanges, error) {
	changes, write, err := s.planEditedItem(ledger.ReadContext(ctx), tx, writer, owner, kind, itemID, previous, body, at, carried)
	if err != nil {
		return model.ReferenceChanges{}, err
	}
	return changes, ledger.Queue(write)
}

func (s *server) planEditedItem(
	ctx context.Context, tx pgx.Tx, writer model.Actor, owner *store.Owner, kind refs.ItemKind, itemID, previous, body string, at time.Time, carried *refs.CarriedEdit,
) (model.ReferenceChanges, docs.WriteStep, error) {
	return s.planItemWrite(ctx, tx, writer, owner, kind, itemID, body, nil, at, true, carried, func(found []text.Ref) []refs.Target {
		return refs.EditedTargets(previous, body, s.deps.Origins, found)
	}, nil)
}

// for a row only queued, whom its short ids resolve for (refs.NewReader), and owner the owner of
// the item's events, the one its counted targets are named for (refs.CountedChanges).
func (s *server) planItemWrite(
	ctx context.Context,
	tx pgx.Tx,
	writer model.Actor,
	owner *store.Owner,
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
		if replacement, changes, err = planHeldReferences(ctx, tx, owner, held, string(kind), itemID, found, moved); err != nil {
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

// resolves the counted targets it and moved move, for the event of owner, the source's
// (refs.CountedChanges). The resolution reads issues, asks and artifacts, which the
// reconciliation does not write, so it reads what it read after the write. No document operation
// reconciles a comment's, an ask's or a message's references, so the source's held edges are the
// stored ones.
func planFoundReferences(ctx context.Context, tx pgx.Tx, owner *store.Owner, fromKind, fromID string, found []text.Ref, moved []refs.Target) (refs.Replacement, model.ReferenceChanges, error) {
	held, err := refs.HeldTargets(ctx, tx, fromKind, fromID)
	if err != nil {
		return refs.Replacement{}, model.ReferenceChanges{}, err
	}
	return planHeldReferences(ctx, tx, owner, held, fromKind, fromID, found, moved)
}

func planHeldReferences(ctx context.Context, tx pgx.Tx, owner *store.Owner, held []refs.Target, fromKind, fromID string, found []text.Ref, moved []refs.Target) (refs.Replacement, model.ReferenceChanges, error) {
	replacement := refs.PlanReplaceFrom(held, fromKind, fromID, found, nil)
	changes, err := refs.CountedChanges(ctx, tx, owner, slices.Concat(replacement.Changed(), moved))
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
