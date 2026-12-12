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

// A route that writes may run its transaction in two phases (INFRA-636): a read phase that takes
// its locks, reads and does the document work holding no transaction id, and a write phase,
// Ledger.Commit, that sends every write as one pipelined batch and commits. A route that takes
// those two phases joins a document ledger (Docs.Join), whatever document work it does: the
// document operations queue their writes on the ledger, and the route queues its own beside them
// with these helpers, at the point it makes each write (Ledger.Queue), so the batch carries the
// route's statements and the document operations' in the order the route made them, and the
// events they append keep that order. No statement's result is read in Go before a later
// statement is sent: a value a later statement needs - an appended event's id for its stamp - is
// named in that statement's SQL (store.LatestEventID), and a value the route needs after Commit -
// the appended event - is written through a pointer the statement's callback fills in.
//
// A failing statement or a callback's error stops the write phase and Ledger.Commit returns it
// unchanged, so the route answers it as it would a statement run at once. A write a transaction
// no ledger joined makes - one that writes outside a route's two phases, as the claim cycle's
// does - runs at once instead, through store.RunWrite.
//
// A read of this transaction must see the rows it has queued, which only a context carrying the
// ledger shows it (refs.Pending). Routes pass these helpers whatever context they hold - the
// request's, or the one Docs.Join returned - so each helper that reads derives its own from the
// ledger it is handed (docs.Ledger.ReadContext) instead of trusting the one it was passed: the
// contract is one thing, and no route can get it wrong by passing the context it has.

// queueExec queues one statement whose result nothing reads. Its failure comes back unwrapped, as
// tx.Exec's would.
func queueExec(ledger *docs.Ledger, sql string, args ...any) error {
	return ledger.Queue(func(b *store.WriteBatch) error {
		b.Queue("", sql, args...)
		return nil
	})
}

// queueEvent queues event's append (events.Broker.QueueAppend). The returned event is the appended
// one, with its id, sequence and time, once Commit has run the write phase: the route publishes it
// after Commit (appendedEvents).
func (s *server) queueEvent(ledger *docs.Ledger, event model.Event) (*model.Event, error) {
	return s.queueStampedEvent(ledger, event, "", "")
}

// queueStampedEvent is queueEvent followed, in the same step, by the stamp of fromKind/fromID's new
// reference edges with the event's id (refs.QueueStamp), which the stamp names as the id sequence
// left it: nothing comes between the event's insert and the stamp. An empty fromKind stamps
// nothing.
func (s *server) queueStampedEvent(ledger *docs.Ledger, event model.Event, fromKind, fromID string) (*model.Event, error) {
	return s.queueLoggedEvent(ledger, event, nil, fromKind, fromID)
}

// queueLoggedEvent is queueStampedEvent for an event whose payload names thread_logins, which the
// event's insert reads (events.Broker.QueueAppendWithLogins): the logins the route's earlier
// queued writes, and the user_threads triggers they fire, leave, as a read after those writes
// would see them. A nil logins names none.
func (s *server) queueLoggedEvent(ledger *docs.Ledger, event model.Event, logins *events.Logins, fromKind, fromID string) (*model.Event, error) {
	appended := new(model.Event)
	return appended, ledger.Queue(func(b *store.WriteBatch) error {
		return s.queueLoggedEventOn(b, event, logins, fromKind, fromID, func(written model.Event) { *appended = written })
	})
}

// queueLoggedEventOn is queueLoggedEvent's step on b itself, for a route that runs its write
// phase as a batch of its own (store.RunWrite: createStoredMessage, editMessageAs, deleteMessageAs):
// the event's insert with the thread_logins it reads, then the stamp of fromKind/fromID's new
// reference edges with the event's id, none for an empty fromKind. appended receives the event
// once the batch has run it, for the route to publish after its commit.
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

// queueNewAskReferences reconciles, in the route's two phases, everything the ask whose insert
// this transaction has just queued writes: its question's references and its parts - the
// question itself, the options, and the answer it carries - each planned here and queued on the
// ledger, with the targets both moved counted together, so the ask.opened the route appends
// names them all. Every route that opens an ask this way - an issue's or a document's ask, an
// approval request - goes through this one call.
//
// The question and the parts are read through readers of their own, since the parts are planned
// by the ledger (queueAskParts), and both are given the same document, the one the queued row
// will belong to (refs.PendingAskDocument): no read of that row can answer it yet, and the two
// readers between them read it once, for the first of the two texts that names a question block
// and not at all for an ask whose texts name none. Both resolve the short ids for the ask's
// author (refs.NewReader).
// insertedAt is nil for ordinary writes; a fixture passes its source creation time.
func (s *server) queueNewAskReferences(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, ask model.Ask, insertedAt *time.Time) (model.ReferenceChanges, error) {
	ctx = ledger.ReadContext(ctx)
	document := refs.PendingAskDocument(ask)
	located := refs.NewReaderInScope(ctx, tx, ask.Author, "ask", ask.ID, s.deps.Origins, document).Mentions(ask.Question)
	replacement, changes, err := planFoundReferences(ctx, tx, "ask", ask.ID, text.Refs(located), nil, insertedAt)
	if err != nil {
		return model.ReferenceChanges{}, err
	}
	if err := queueReplacement(ledger, replacement); err != nil {
		return model.ReferenceChanges{}, err
	}
	// The question's reconciliation is queued before the parts, so the parts' statements settle
	// the ask's row of the forms queue (questionReconciled).
	return s.queueAskParts(ctx, ledger, ask, document, ask.CreatedAt, true, changes)
}

// queueEditedReferences reconciles fromKind/fromID's references in the route's two phases for an
// edit of an ask's question or a comment's body from previous to body, whose short ids resolve
// for writer, the author the source's row records (refs.NewReader): the counted targets also
// name every target the source still cites when the edit moves the head of its text, which each
// of its edges shows, cut against this server's deployment (refs.EditedTargets). The source's row
// is stored - an edit changes a row an earlier transaction wrote - so the document its `#id`s
// resolve against is the one that row answers (refs.ScopeOf), read only if the body names a
// question block.
func (s *server) queueEditedReferences(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, writer model.Actor, fromKind, fromID, previous, body string) (model.ReferenceChanges, error) {
	ctx = ledger.ReadContext(ctx)
	found := text.Refs(refs.NewReader(ctx, tx, writer, fromKind, fromID, s.deps.Origins).Mentions(body))
	replacement, changes, err := planFoundReferences(ctx, tx, fromKind, fromID, found, refs.EditedTargets(previous, body, s.deps.Origins, found), nil)
	if err != nil {
		return model.ReferenceChanges{}, err
	}
	return changes, queueReplacement(ledger, replacement)
}

// queueItemReferences plans the index of the blocks of a comment or an issue message this
// transaction writes at `at`, as writer, and the mentions each holds, with the reconciliation of
// the item's own references (planItemWrite), and queues the index's statements and the
// reconciliation's, in that order, in tx's write phase. A direct message (cites false) writes no
// mention, so its blocks hold none either: its blocks alone are indexed, and it moves nothing.
// insertedAt is nil for ordinary writes; only a fixture supplies its source creation time for
// newly inserted reference rows. Every read below runs under the ledger the write queues on,
// whatever context the route passed (docs.Ledger.ReadContext). read is the item's index and held
// references where its caller read them in a batch of its own (readNewComment), and nil to read
// them here.
func (s *server) queueItemReferences(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, writer model.Actor, kind refs.ItemKind, itemID, body string, source refs.PendingSource, at time.Time, insertedAt *time.Time, cites bool, read *itemReads) (model.ReferenceChanges, error) {
	ctx = ledger.ReadContext(ctx)
	changes, write, err := s.planItemWrite(ctx, tx, writer, kind, itemID, body, refs.NewPendingDocument(string(kind), source), at, insertedAt, cites, nil, nil, read)
	if err != nil {
		return model.ReferenceChanges{}, err
	}
	return changes, ledger.Queue(write)
}

// planPendingItem is planItemWrite for an item of kind kind whose row this transaction has not
// written: it plans the item's index and its references over the fields source says the row
// will hold. The document the item's `#id`s resolve against is handed over unread, read from
// those fields and only for a body that names a question block (refs.NewPendingDocument,
// refs.PendingDocument), since no read of that row can answer it yet.
//
// Ordinary message creation and the two delivery replies plan through this call. A comment whose
// insert is queued on a ledger uses queueItemReferences, which also accepts a fixture's explicit
// reference insertion time. read is what planItemWrite takes.
func (s *server) planPendingItem(
	ctx context.Context, tx pgx.Tx, writer model.Actor, kind refs.ItemKind, itemID, body string,
	source refs.PendingSource, at time.Time, cites bool, read *itemReads,
) (model.ReferenceChanges, docs.WriteStep, error) {
	return s.planItemWrite(ctx, tx, writer, kind, itemID, body, refs.NewPendingDocument(string(kind), source), at, nil, cites, nil, nil, read)
}

// queueEditedItemReferences is queueItemReferences for an edit of a comment from previous to
// body, written at `at`, with the block ids the editor carried (carried; nil: the ids follow the
// text, refs.IndexItem); writer is the author the comment's row records: planEditedItem, read
// under the ledger the write queues on and queued on it. A carried id the index refuses returns
// its *itemblocks.CarriedError.
func (s *server) queueEditedItemReferences(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, writer model.Actor, kind refs.ItemKind, itemID, previous, body string, at time.Time, carried *refs.CarriedEdit) (model.ReferenceChanges, error) {
	changes, write, err := s.planEditedItem(ledger.ReadContext(ctx), tx, writer, kind, itemID, previous, body, at, carried)
	if err != nil {
		return model.ReferenceChanges{}, err
	}
	return changes, ledger.Queue(write)
}

// planEditedItem is planItemWrite for a rewrite of a stored comment's or issue message's body
// from previous to body, at `at`, with the block ids the editor carried (carried; nil: the ids
// follow the text): an edit of either kind, and a delete's clear, whose body is empty
// (clearDeletedPostBody). writer is the author the item's row records, whom its short ids
// resolve for (refs.NewReader). Both kinds it rewrites cite what they mention, and the counted
// targets also name every target the item still cites when the rewrite moves the head of its
// text, which each of its edges shows (refs.EditedTargets, which reads both texts with the shared
// grammar against this server's deployment). It is the one plan of every such rewrite, which its
// caller queues where it makes the write: on a comment's ledger (queueEditedItemReferences, and
// deleteCommentAs's through clearDeletedPostBody) or on the batch a message's route runs itself
// (editMessageAs, and deleteMessageAs's through clearDeletedPostBody).
func (s *server) planEditedItem(
	ctx context.Context, tx pgx.Tx, writer model.Actor, kind refs.ItemKind, itemID, previous, body string, at time.Time, carried *refs.CarriedEdit,
) (model.ReferenceChanges, docs.WriteStep, error) {
	return s.planItemWrite(ctx, tx, writer, kind, itemID, body, nil, at, nil, true, carried, func(found []text.Ref) []refs.Target {
		return refs.EditedTargets(previous, body, s.deps.Origins, found)
	}, nil)
}

// planItemWrite plans the item's index and, when the item cites its mentions, the reconciliation
// of its own references, counts what they and edited (the targets an edit moves although its
// edges stay; nil for a first write) move, and returns those counts with the step that writes
// both, for the route to run where it makes the write: queued on its ledger
// (queueItemReferences), on the batch of a transaction that runs its write phase itself
// (createStoredMessage), or as a batch of its own beside the statements of a route that writes
// as it goes (store.RunWrite, the two delivery replies). The reconciliation is queued after the
// index, so it settles the item's row of the forms queue after both deletes
// (refs.Replacement.SettlingForms), and the excerpt of each block is cut in the plan, against this
// server's deployment (refs.PlanItemIndex).
//
// Every read it makes runs under the context it is given, which its caller derives from the
// ledger the write queues on (queueItemReferences, docs.Ledger.ReadContext), so a mention of a
// row this transaction has queued resolves to that row (refs.Pending). A transaction that runs
// its own write phase has queued no row and reads under the context it holds
// (createStoredMessage, planCommentReply, planMessageReply).
//
// document is what the route hands over for an item whose row this transaction has not written,
// so that no read of it can answer: the document its `#id`s resolve against
// (refs.NewReaderInScope, planPendingItem). It is nil for a write of an item already stored,
// which ScopeOf answers for itself. writer is the author the item's row records, or will record
// for a row only queued, whom its short ids resolve for (refs.NewReader).
//
// read is the item's index and the targets of its own references, where its caller read both
// already (itemReads); nil reads each here, where the plan needs it.
func (s *server) planItemWrite(
	ctx context.Context,
	tx pgx.Tx,
	writer model.Actor,
	kind refs.ItemKind,
	itemID, body string,
	document *refs.PendingDocument,
	at time.Time,
	insertedAt *time.Time,
	cites bool,
	carried *refs.CarriedEdit,
	edited func(found []text.Ref) []refs.Target,
	read *itemReads,
) (model.ReferenceChanges, docs.WriteStep, error) {
	indexing, replacement, moved, err := s.planItemIndexAndReferences(ctx, tx, writer, kind, itemID, body, document, at, insertedAt, cites, carried, edited, read)
	if err != nil {
		return model.ReferenceChanges{}, nil, err
	}
	var changes model.ReferenceChanges
	if cites {
		changes, err = refs.CountedChanges(ctx, tx, slices.Concat(replacement.Changed(), moved))
		if err != nil {
			return model.ReferenceChanges{}, nil, err
		}
	}
	return changes, func(b *store.WriteBatch) error {
		indexing.Queue(b)
		if cites {
			replacement.Queue(b)
		}
		return nil
	}, nil
}

// planItemIndexAndReferences plans the block index and reference reconciliation shared by
// ordinary item writes and eventless fixture messages. It leaves event-only target counts to
// planItemWrite. insertedAt is nil for the ordinary transaction clock; fixture imports explicitly
// supply their source creation time for reference rows, independently of the block index's at.
// The returned moved targets are the index's and the edit's; the replacement reports its own.
// read is what planItemWrite takes.
func (s *server) planItemIndexAndReferences(
	ctx context.Context,
	tx pgx.Tx,
	writer model.Actor,
	kind refs.ItemKind,
	itemID, body string,
	document *refs.PendingDocument,
	at time.Time,
	insertedAt *time.Time,
	cites bool,
	carried *refs.CarriedEdit,
	edited func(found []text.Ref) []refs.Target,
	read *itemReads,
) (refs.ItemIndexing, refs.Replacement, []refs.Target, error) {
	index, err := read.itemIndex(ctx, tx, kind, itemID)
	if err != nil {
		return refs.ItemIndexing{}, refs.Replacement{}, nil, err
	}
	if edited != nil {
		// The update that sets edited_at is queued, so the read above does not show it.
		index = index.Edited()
	}
	var located []text.Located
	if cites {
		located = refs.NewReaderInScope(ctx, tx, writer, string(kind), itemID, s.deps.Origins, document).Mentions(body)
	}
	indexing, err := refs.PlanItemIndex(index, kind, itemID, body, s.deps.Origins, at, located, carried)
	if err != nil {
		return refs.ItemIndexing{}, refs.Replacement{}, nil, err
	}
	var replacement refs.Replacement
	var moved []refs.Target
	if cites {
		found := text.Refs(located)
		moved = indexing.Moved()
		if edited != nil {
			moved = slices.Concat(moved, edited(found))
		}
		held, err := read.heldTargets(ctx, tx, string(kind), itemID)
		if err != nil {
			return refs.ItemIndexing{}, refs.Replacement{}, nil, err
		}
		replacement = refs.PlanReplaceFrom(held, string(kind), itemID, found, insertedAt)
		replacement = replacement.SettlingForms()
	}
	return indexing, replacement, moved, nil
}

// itemReads is what planItemWrite reads of the item before it plans: its block index
// (refs.ReadItemIndex) and the targets of its own references (refs.HeldTargets). A caller that
// read both with its other reads, in one round trip, hands them over (readNewComment); a nil
// *itemReads reads each in place.
type itemReads struct {
	index refs.ItemIndex
	held  []refs.Target
}

// itemIndex is the item's block index: the one read handed over, or else read now.
func (r *itemReads) itemIndex(ctx context.Context, tx pgx.Tx, kind refs.ItemKind, itemID string) (refs.ItemIndex, error) {
	if r != nil {
		return r.index, nil
	}
	return refs.ReadItemIndex(ctx, tx, kind, itemID)
}

// heldTargets is the targets of the item's own references: the ones handed over, or else read
// now.
func (r *itemReads) heldTargets(ctx context.Context, tx pgx.Tx, fromKind, fromID string) ([]refs.Target, error) {
	if r != nil {
		return r.held, nil
	}
	return refs.HeldTargets(ctx, tx, fromKind, fromID)
}

// queueReplacement queues replacement's delete and insert in the transaction's write phase.
func queueReplacement(ledger *docs.Ledger, replacement refs.Replacement) error {
	return ledger.Queue(func(b *store.WriteBatch) error {
		replacement.Queue(b)
		return nil
	})
}

// planFoundReferences plans the reconciliation of fromKind/fromID's references with found and
// resolves the counted targets it and moved move. The resolution reads issues, asks and
// artifacts, which the reconciliation does not write, so it reads what it read after the write.
// No document operation reconciles a comment's, an ask's or a message's references, so the
// source's held edges are the stored ones.
func planFoundReferences(ctx context.Context, tx pgx.Tx, fromKind, fromID string, found []text.Ref, moved []refs.Target, insertedAt *time.Time) (refs.Replacement, model.ReferenceChanges, error) {
	held, err := refs.HeldTargets(ctx, tx, fromKind, fromID)
	if err != nil {
		return refs.Replacement{}, model.ReferenceChanges{}, err
	}
	return planHeldReferences(ctx, tx, held, fromKind, fromID, found, moved, insertedAt)
}

// planHeldReferences is planFoundReferences against held, the targets of the edges the source
// holds, which its caller has read (refs.HeldTargets). insertedAt is planFoundReferences'.
func planHeldReferences(ctx context.Context, tx pgx.Tx, held []refs.Target, fromKind, fromID string, found []text.Ref, moved []refs.Target, insertedAt *time.Time) (refs.Replacement, model.ReferenceChanges, error) {
	replacement := refs.PlanReplaceFrom(held, fromKind, fromID, found, insertedAt)
	changes, err := refs.CountedChanges(ctx, tx, slices.Concat(replacement.Changed(), moved))
	if err != nil {
		return refs.Replacement{}, model.ReferenceChanges{}, err
	}
	return replacement, changes, nil
}

// appendedEvents is the events queueEvent appended, read once Commit has run the write phase, in
// the order given.
func appendedEvents(events ...*model.Event) []model.Event {
	appended := make([]model.Event, len(events))
	for index, event := range events {
		appended[index] = *event
	}
	return appended
}
