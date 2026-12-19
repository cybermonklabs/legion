package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// documentCursor is the durable version the document a write was made on holds every update
// through, with the history generation that document's room loaded: a room instance's cursor for
// an update made in a room, or a transaction's own view of it (liveWrite.heldThrough), which adds
// the versions that transaction has appended itself and no room holds until it publishes. The
// generation is the room instance's either way: a transaction appends no generation. resolved
// waits for the room instance's in-flight versions, the run another writer's commit is about to
// make durable, so heldThrough is read from the committed run alone (roomCursor.resolved).
// droppedRefusal is the mark of the room instance the update was made in
// (roomCursor.refusalDropped), and outlivedDelete says whether that instance was loaded before a
// delete the document has had since (roomCursor.outlivedDelete); the gate reads both for every
// run it judges (gateAppend).
type documentCursor interface {
	heldThrough() int64
	historyGeneration() int64
	resolved(ctx context.Context) error
	droppedRefusal() bool
	outlivedDelete(deletes int64) bool
}

// ErrRoomBehindHead refuses an append the gate cannot admit from the room it was made in
// (gateAppend): a derived write from a room whose instance does not hold the durable head - with
// two envoy-dispatch processes on one Postgres, an update the other process appended has not been
// caught up into it yet, and a version, an ask reconciliation or a conditional edit rendered from
// it would be written over text this process has not seen - and any append from a room whose
// stored history was replaced under it (historyReplaced). It is ErrServiceUnavailable, which is
// what it is for a caller: this process cannot serve that write until the room catches up, or for
// a replaced history until it reloads.
var ErrRoomBehindHead = fmt.Errorf("%w: the document's room is behind its durable head", ErrServiceUnavailable)

// ErrDocumentDeleted refuses an update of a room to a document its delete marked, and every
// update of a room instance that was loaded before a delete the document has had since, whether
// or not the document's restore has cleared the mark by then (gateAppend,
// roomCursor.outlivedDelete): a room of this build that a person held open when the delete
// committed, on a process that has not closed it yet - the delete's announcement on its way, or
// its listener redialing - stores nothing after the delete, nothing it took while the document
// was deleted among it, and what it holds is not stored after the restore either. Its room is
// closed (Service.refuseDeletedDocumentAppend), as the announcement closes it
// (Service.documentRemoved).
var ErrDocumentDeleted = errors.New("docs: the document is deleted")

// errRoomDroppedRefusal refuses a run of a room instance that has dropped an update the gate
// refused (gateAppend, roomCursor.refusalDropped): the instance holds that update and the store
// never will, and every later update of the instance can build on it, so nothing of the instance
// is stored from then on, a joined writer's flush and the update the writer derived included. It
// is ErrServiceUnavailable for a joined writer's caller: the retry reads the document again and
// forks it from the store. A settlement ends on it as it ends on the refusal itself
// (settlement.abandon). The room's own persistence takes it for the drop it makes already
// (appendRoomTx): its call returns nil, and it starts no second close.
var errRoomDroppedRefusal = fmt.Errorf("%w: the document's room holds an update the store refused, so nothing more of that room is stored", ErrServiceUnavailable)

// appendKind is which rule the gate applies to an append (gateAppend).
type appendKind int

const (
	// appendBrowser is a raw client delta (servicePersistenceAdapter.StoreUpdateStored): a Yjs
	// update commutes with whatever landed since, so it is admitted from a room that is behind
	// with its history intact, at the head, and its room's cursor folds it in once catch-up fills
	// the gap. A replaced history refuses it unless that history still holds every item it builds
	// on (storedHistoryHolds, a compaction's fold), and so does a closed issue (ErrIssueClosed),
	// unless the room's observer took the update before the close took effect
	// (observedBeforeClose). A deleted document refuses every one (ErrDocumentDeleted).
	appendBrowser appendKind = iota
	// appendDerived is an update computed from the room's content - settlement's repair append
	// (settleRoomWithin), a live write's fork (applyLive through the transaction's liveWrite),
	// the block-id backfill's stamp - and keeps the strict rule: the room must hold the head. It
	// is not refused for a closed issue: a live write has already checked its issue under the
	// issue's owner lock (lockArtifactOwner), the backfill stamps a closed issue's document on
	// purpose, and a settlement, which settles a closed issue's document as an open one's,
	// repairs a tree whose updates it has stored first (Ledger.flushThrough) and saves nothing of
	// a room whose update the gate refused (endOnRefusedUpdate). Nor for a deleted document: every
	// route that writes a document refuses a deleted one first (410 ARTIFACT_DELETED), a
	// settlement of one ends before it writes (settlement.documentRemoved), and the restore's own
	// write into it, made while its row still reads deleted, is a write of no room instance: a room
	// open when the delete committed is behind the row's count of deletes, so the write forks the
	// stored document instead (readFork), and the gate refuses every run of such an instance, of
	// this kind as of the other (gateAppend).
	appendDerived
)

// closeMargin is how long after an issue's close committed a browser update the room observed is
// still taken as one made while the issue was open (observedBeforeClose). The close's notification
// (dispatch_issue_open_changed) normally reaches every process's rooms within milliseconds of its
// commit, and closes them (setRoomIssueOpen); the margin covers that latency, the moment between
// the close's stamp of closed_at and its commit, and the drift between this process's clock and
// the database's over the update's age. It is measured from closed_at, which the close's
// transaction stamps after its last document write (clock_timestamp(), in PATCH
// /api/v1/issues/{key}), not from the transaction's start: the close withdraws the issue's open
// asks first, writing their blocks under each document's lock until it commits, and a browser
// update waiting on that lock is no later for how long that took. After the stamp the close
// appends its events and writes no document. An update observed later than this is the case the
// gate's issue read exists for: a room on a process that has not heard the close - its listener
// redialing, up to RedialBackoff's ceiling - still taking edits on a closed issue.
const closeMargin = 2 * time.Second

// appendGateStatement is the gate's one read, under the document's advisory lock the appending
// transaction holds: the head (max(version), 0 for none), the oldest stored version (min(version),
// 0 for none), which tells a room behind an intact history from one whose history a rebuild, a
// prune or a compaction replaced (appendGateRead.historyIntact, historyReplaced), the document's
// history generation (historyGenerationSQL), which tells a room from a history replaced at a head
// it reuses, how long ago the document's issue closed, in microseconds on the database's clock,
// null while it is open and for a document of no issue (as issueOpen has it open), whether the
// document is deleted (artifact_deletions.deleted_at; false for a row that has gone, which the
// doc_updates foreign key refuses itself, and for a document never deleted, which has no row
// there) and how many times it has been deleted (artifact_deletions.delete_count; 0 for a row
// that has gone and for a document never deleted). It is one indexed scan of one document's rows
// at each end and one primary-key lookup in doc_room_state, in artifacts, in artifact_deletions
// and in issues, the artifacts row read once for the issue and its row of artifact_deletions once
// for the mark and the count (the lateral join, which leaves them null for a row that has gone).
// The age is read at clock_timestamp(), the moment of the read, not now(), the start of the
// appending transaction.
//
// The room's cursor is no parameter of it: the bound comes back and the comparison is made in Go,
// so the read takes the document's id alone and a batch can queue it into the very pipeline that
// takes the document's lock (queueAppendGate), reading the cursor after that pipeline returns.
// Under the lock the head cannot move, and the cursor is read only once it holds no version in
// flight (resolvedAppendingCursor), so the later read is in the gate's order.
//
// The issue is read here, in the append's own transaction, because a room whose process has not
// heard the issue close (its listener redialing, up to RedialBackoff's ceiling, or the notification
// still on its way) would otherwise store edits on a closed issue, which takes no new text from a
// person, and the document's next settlement would save them. The read takes no lock on the
// issue's row: an append whose read precedes the close's commit lands, as it would have a moment
// earlier, and the document's next settlement saves it, whether or not the issue is closed by then.
// The prune checkpoint comes back with it, so the recovery a crashed prune owes
// (PgVersioned.recoverPruneTx) costs a round trip only where one stands rather than one on every
// append: normally the column is null and the append goes on from this read alone. $2 is that
// recovery's ceiling when one is being recovered, and null otherwise: the recovery's deletes of
// the rows above it go on the transaction's write phase, so the read that follows it has to
// leave those rows out itself.
const appendGateStatement = `
	select h.latest, h.oldest, h.generation, d.closed_micros, h.ceiling, coalesce(d.deleted, false), coalesce(d.deletes, 0)
	from (
		select coalesce(max(version), 0) as latest, coalesce(min(version), 0) as oldest,
			` + historyGenerationSQL + ` as generation,
			(select ceiling from doc_checkpoints where artifact_id = $1) as ceiling
		from doc_updates where artifact_id = $1 and ($2::bigint is null or version <= $2)
	) h
	left join lateral (
		select (extract(epoch from clock_timestamp() - i.closed_at) * 1000000)::bigint as closed_micros,
			ad.deleted_at is not null as deleted, coalesce(ad.delete_count, 0) as deletes
		from artifacts a left join issues i on i.key = a.issue_key
		left join artifact_deletions ad on ad.artifact_id = a.id
		where a.id = $1
	) d on true`

// appendGateRead is what one appendGateStatement read says about a document: latest, its head
// (0 for an empty history); oldest, the lowest stored version (0 for an empty history);
// generation, the history generation its room state row holds (0 where no row stands); closedFor,
// how long ago its issue closed on the database's clock, nil while it is open and for a document
// of no issue; pruneCeiling, a crashed prune's checkpoint, nil while none stands; deleted,
// whether its delete marked it; and deletes, how many deletes it has had, the one that marks it
// now among them (artifact_deletions.delete_count).
type appendGateRead struct {
	latest       int64
	oldest       int64
	generation   int64
	closedFor    *time.Duration
	pruneCeiling *int64
	deleted      bool
	deletes      int64
}

// after is the read as the writes the appending transaction has already queued to the document's
// history leave it (pendingRoom): the head is the one its queued appends and its rebuild's seed
// give, and a queued rebuild deleted every row this read saw, so nothing at or below a room's
// cursor remains - oldest 0, which historyIntact reads as no row of this room's left - and left
// it at the generation its row write raises (pendingRoom.generation). A nil pending is a
// transaction whose writes are not queued, which has nothing pending (recordPendingRoom): the
// read is left as it was read.
func (read appendGateRead) after(pending *pendingRoom) appendGateRead {
	if pending == nil {
		return read
	}
	read.latest = pending.head
	if pending.rebuilt {
		read.oldest = 0
		read.generation = pending.generation
	}
	return read
}

func (read appendGateRead) historyIntact(through int64) bool {
	return read.oldest != 0 && read.oldest <= through
}

// historyHead is the stored history this read found: its head and its generation, which the
// transaction's own pending record keeps for the reads that follow (recordPendingRoom).
func (read appendGateRead) historyHead() historyHead {
	return historyHead{head: read.latest, generation: read.generation}
}

// scan reads one appendGateStatement row into read.
func (read *appendGateRead) scan(row pgx.Row) error {
	var closedMicros *int64
	if err := row.Scan(&read.latest, &read.oldest, &read.generation, &closedMicros, &read.pruneCeiling, &read.deleted, &read.deletes); err != nil {
		return fmt.Errorf("read the document's head for the append gate: %w", err)
	}
	if closedMicros != nil {
		closed := time.Duration(*closedMicros) * time.Microsecond
		read.closedFor = &closed
	}
	return nil
}

// readAppendGate is appendGateStatement for room, read through q inside the appending transaction,
// under the document's advisory lock that transaction's session holds. ceiling bounds the rows it
// reads to those an interrupted prune's queued recovery leaves, nil for a read of every stored
// row.
func readAppendGate(ctx context.Context, q store.Queryer, room string, ceiling *int64) (appendGateRead, error) {
	var read appendGateRead
	if err := read.scan(q.QueryRow(ctx, appendGateStatement, room, ceiling)); err != nil {
		return appendGateRead{}, err
	}
	return read, nil
}

// appendGate is the gate's read queued into a caller's batch (queueAppendGate) and its answer once
// that batch has run (result). A batch of a room's browser updates queues the read into the
// pipeline that takes the document's lock (appendRoomTx), so the read costs it no round trip of
// its own.
type appendGate struct {
	room string
	ran  bool
	err  error
	read appendGateRead
}

// queueAppendGate queues the gate's read of room into b, the caller's batch. The caller holds the
// document's advisory lock in the transaction b runs in, and once b has run asks result. ceiling
// bounds the rows it reads to those an interrupted prune's recovery leaves, for the re-read a
// batch makes once its first read found a checkpoint and queued that recovery's deletes with its
// own writes (appendRoomTx); nil reads every stored row.
func queueAppendGate(b *pgx.Batch, room string, ceiling *int64) *appendGate {
	gate := &appendGate{room: room}
	b.Queue(appendGateStatement, room, ceiling).QueryRow(gate.scan)
	return gate
}

func (g *appendGate) scan(row pgx.Row) error {
	if err := g.read.scan(row); err != nil {
		g.err = err
		return err
	}
	g.ran = true
	return nil
}

// result is the gate's read once its batch has run. A read that failed, or never ran because a
// statement before it in the batch failed, is an error too.
func (g *appendGate) result() (appendGateRead, error) {
	if g.err != nil {
		return appendGateRead{}, g.err
	}
	if !g.ran {
		return appendGateRead{}, fmt.Errorf("read the document's head for the append gate: room %s's read did not run", g.room)
	}
	return g.read, nil
}

// observedBeforeClose is whether a browser update the room's observer took age ago, on this
// process's monotonic clock, was taken no later than margin after its issue's close committed,
// closedFor ago on the database's clock (closed_at, which the close stamps after its last
// document write and just before its events and its commit). margin is the store's
// (PgVersioned.closeMargin): closeMargin, unless a test gave its service another
// (Deps.CloseMargin). Both are measured at the gate's read, so the two clocks need not agree, only
// run at about the same rate. Such an update was made while the issue was open, or before its
// room could have heard of the close, and is stored as it would have been had its append reached
// the store just ahead of the close: the document owes a settlement for it, which runs whether or
// not the issue is closed (settleRoomWithin). An update with no observed time is not taken as one.
func observedBeforeClose(observed time.Time, age, closedFor, margin time.Duration) bool {
	return !observed.IsZero() && age+margin >= closedFor
}

func updateAge(observed time.Time) time.Duration {
	if observed.IsZero() {
		return 0
	}
	return time.Since(observed)
}

// gateAppend is the gate: the verdict over read, one appendGateStatement read of room taken under
// the document's advisory lock the appending transaction's session holds, so no append lands
// between that read and its own - the version the run's first update goes after (it is stored at
// latest+1), how many of the run are admitted, errRoomDroppedRefusal, ErrDocumentDeleted,
// ErrIssueClosed or ErrRoomBehindHead. The run comes from a room instance, the one cursor names:
// where that instance stands (standOf) - every version it holds through (heldThrough), its
// committed run once its caller has waited out its in-flight versions (resolvedAppendingCursor),
// and the history generation it loaded (historyGeneration) - ruled by kind, each update carrying
// when the room's observer took it (BrowserUpdate.Observed, zero for a derived write or an append
// with no class), and margin the store's close margin (observedBeforeClose).
//
// Every run of a room instance is judged here, whichever path stores it: the room's own batch and
// the bytes it parks (appendRoomTx), a joined writer's flush, the update a live write derives, a
// settlement's repair and the block-id backfill's stamp (appendUpdatesTx). A run is refused whole
// (errRoomDroppedRefusal), for either kind and before any other rule, when the instance has
// dropped an update this gate refused (roomCursor.refusalDropped): nothing of the instance is
// stored from then on, whatever the document's delete or issue read now, after the restore or the
// reopen that lifted the refusal included. The mark is taken under the document's lock for a run
// refused whole, and after the commit, before the stored run lands, for an update cut from a run
// (appendRoomTx); it is read here under the lock once the instance holds no version in flight, so
// a writer that takes the lock after the refusal finds the mark whether or not the refused update
// has left the room's queue yet. An append that names
// no instance - the update the room's observer recorded no class for, a cold write's own update
// (coldFork) - has no cursor, is not gated and has no mark to read.
//
// A run, of either kind, of a room instance that was loaded before a delete the document has had
// since is refused whole as well (ErrDocumentDeleted), whether the document's restore has
// cleared the mark by now or not, and before any rule but the instance's mark
// (roomCursor.outlivedDelete): the delete's count (artifact_deletions.delete_count) is read here
// with the mark, and the instance recorded the count when its room loaded, so a count above the
// instance's says the instance was open when a delete committed. The room's close for the delete
// may not have run yet - the announcement on its way, the deleting process's own close behind a restore
// that committed first, which finds the document live and closes nothing - and the mark alone
// cannot tell, since the restore cleared it. Such an instance holds what its browsers typed while
// the document was deleted, and that is stored never, whatever the mark reads. An appendBrowser
// run to a deleted document is refused whole too (ErrDocumentDeleted), whatever the instance
// recorded: nothing a person types into a room of it is stored after the delete commits. The
// refusal starts the instance's close (Service.refuseDeletedDocumentAppend) and marks it
// (roomCursor.dropRefused) where the append drops the update (appendRoomTx), as the delete's
// does.
//
// An appendBrowser run is cut at the first update the document's closed issue no longer admits
// (observedBeforeClose): the admitted updates are a prefix, because the run ascends in the order
// the room took them and the rule is monotone in an update's age, so this stores exactly what the
// same updates would have stored one transaction each, and ErrIssueClosed refuses the run only
// when the prefix is empty.
// The whole run is refused when the room's history was replaced (historyReplaced), the generation
// the row holds past the one its room loaded among the ways it can be; an appendDerived run
// unless the room holds the head exactly. Equality for the derived rule, not `through < head`: a
// room standing past the head holds a history the store no longer has.
//
// A browser's run refused for a replaced history above its room's cursor is admitted at the head
// after all when that history still holds every item the run builds on (storedHistoryHolds): a
// compaction folded the rows the room held into a later one, keeping their items, which is no
// replacement for deltas that commute. Refused, the updates were dropped with their room, and a
// browser whose issue closed meanwhile reconnects read-only and cannot send them again. replaced
// reports such an admission: the room cannot catch up to that history, so its caller marks the
// room's cursor once for the run (markReplaced), and once the append is stored the room is closed
// and reloaded at the head (Service.closeRoomOnReplacedHistory), rather than taking every later
// update of its browsers down this path, a decode of the whole stored document under the
// document's lock each. logger is the store's, which a decode of that history writes to when the
// history does not fold (documentThrough).
func gateAppend(ctx context.Context, logger *slog.Logger, q store.Queryer, room string, cursor documentCursor, kind appendKind, updates []BrowserUpdate, read appendGateRead, maxPending int, margin time.Duration) (latest int64, admitted int, replaced bool, err error) {
	if len(updates) == 0 {
		return 0, 0, false, fmt.Errorf("append document updates: no update to append")
	}
	if cursor.droppedRefusal() {
		return 0, 0, false, fmt.Errorf("%w: room %s", errRoomDroppedRefusal, room)
	}
	if cursor.outlivedDelete(read.deletes) {
		return 0, 0, false, fmt.Errorf("%w: room %s was loaded before the document's delete number %d",
			ErrDocumentDeleted, room, read.deletes)
	}
	stand := standOf(cursor)
	through := stand.through
	latest, admitted = read.latest, len(updates)
	if kind == appendBrowser && read.deleted {
		return 0, 0, false, fmt.Errorf("%w: room %s's document was deleted", ErrDocumentDeleted, room)
	}
	if kind == appendBrowser && read.closedFor != nil {
		for admitted = 0; admitted < len(updates); admitted++ {
			observed := updates[admitted].Observed
			if !observedBeforeClose(observed, updateAge(observed), *read.closedFor, margin) {
				break
			}
		}
		if admitted == 0 {
			return 0, 0, false, fmt.Errorf("%w: room %s's document belongs to an issue closed %s ago, and the room took the update %s ago",
				ErrIssueClosed, room, read.closedFor.Round(time.Millisecond), updateAge(updates[0].Observed).Round(time.Millisecond))
		}
		updates = updates[:admitted]
	}
	switch {
	case historyReplaced(stand, read.latest, read.generation, read.historyIntact(through)):
		if kind == appendBrowser && latest > through {
			holds, holdsErr := storedHistoryHolds(ctx, logger, q, room, latest, updates, maxPending)
			if holdsErr != nil {
				return 0, 0, false, holdsErr
			}
			if holds {
				return latest, admitted, true, nil
			}
		}
		return 0, 0, false, fmt.Errorf("%w: room %s holds the document through update %d of history generation %d, and the stored history was replaced under it (head %d, generation %d)",
			ErrRoomBehindHead, room, through, stand.generation, latest, read.generation)
	case kind == appendDerived && through != latest:
		return 0, 0, false, fmt.Errorf("%w: room %s holds the document through update %d, the stored document stands at %d",
			ErrRoomBehindHead, room, through, latest)
	}
	return latest, admitted, false, nil
}

// storedHistoryHolds reports whether room's stored history through head holds every item updates,
// the run the append would store, builds on: applied in the room's commit order to the document
// that history decodes into (documentThrough), no update parks anything, neither an item whose
// origin or predecessor is missing nor a delete of an item the history lacks. The history is
// decoded once for the whole run, not once per update. A compaction's fold keeps every item it
// folds, so it holds what a room's update was made on; a rebuild's seed is a document of other
// items, which a room's update parks on. A history that already parks something answers false, as
// does a run it cannot apply: the run is admitted whole or not at all. logger is the store's
// (documentThrough).
func storedHistoryHolds(ctx context.Context, logger *slog.Logger, q store.Queryer, room string, head int64, updates []BrowserUpdate, maxPending int) (bool, error) {
	version := persistence.Version(head)
	cuts, err := readGuardedCuts(ctx, q, room, head)
	if err != nil {
		return false, err
	}
	doc, err := documentThrough(logger, room, version, storedUpdates(ctx, q, room, version, cuts), maxPending)
	if err != nil || doc == nil {
		return false, err
	}
	defer doc.Destroy()
	guarded, err := cuts.guarded()
	if err != nil {
		return false, err
	}
	if err := restoreGuardedScratch(doc, guarded); err != nil {
		return false, err
	}
	if parksOrGuards(doc) {
		return false, nil
	}
	for _, update := range updates {
		if err := crdt.ApplyUpdateV1(doc, update.Update, nil); err != nil {
			return false, nil
		}
		if parksOrGuards(doc) {
			return false, nil
		}
	}
	return true, nil
}

// historyReplaced is whether the stored history under a room instance standing at stand - holding
// every version through stand.through, loaded at history generation stand.generation - is no
// longer the one it loaded and caught up from:
//
//   - generation, the generation the document's room state row holds now, is past the one the
//     room loaded: a prune, a rebuild or a history delete replaced the history in a transaction
//     that raised it, whatever the bounds say. This is the only rule that catches a replacement
//     the bounds cannot tell apart - a prune that regrew to a head at or past the room's cursor,
//     or a rebuild whose seed stands where the room already does - and the bounds stay beside it
//     for the build before this one, which replaces a history and writes no row;
//   - latest, the head, is below through (a prune or a deletion lowered it);
//   - through is past nothing and no stored row at or below it remains (intact false): a rebuild
//     deleted every row and seeded head+1, or a compaction folded the rows the room holds into a
//     later one.
//
// None of them leaves a row the room could take in on its own, so the room is closed and reloaded
// instead (catchUpRoom, closeRoomBehindHead). A compaction keeps the row it folds into and raises
// no generation, so a room at the head is unaffected.
func historyReplaced(stand roomStand, latest, generation int64, intact bool) bool {
	return generation > stand.generation || latest < stand.through || (stand.through > 0 && !intact)
}

// roomOffHistory reports whether a room instance standing at stand does not stand exactly on
// stored, the document's stored history as one read under its advisory lock saw it (historyHead):
// the history's generation is past the one the room loaded, so the history was replaced whatever
// the heads say, or the room's committed run is not the head, so another process appended or a
// replacement moved it. It is what a decision taken under that lock asks before it treats the
// room as the document (settlement.readLocked, captureLiveTextAndAuthors), and the gate asks the
// same of an appendDerived run with the bounds beside it (gateAppend). Which of the two it is
// decides what the caller does next, and a catch-up tells them apart itself
// (storedHistoryReplaced).
func roomOffHistory(stand roomStand, stored historyHead) bool {
	return stored.generation > stand.generation || stand.through != stored.head
}

type roomCursorContextKey struct{}

// withRoomCursor marks ctx with cursor for the gate (appendingCursor). The appends made from a
// room outside any live write mark their own context, since no ledger of theirs names the document
// they were made on: settlement's repairs (settleRoomWithin), the block-id backfill's stamp
// (backfillBlockIDs) and the room's own append of an update its observer recorded no class for
// (servicePersistenceAdapter.StoreUpdateStored). A room's own batch of browser updates is gated
// on the flush it stores instead (RoomFlush, appendRoomTx).
func withRoomCursor(ctx context.Context, cursor *roomCursor) context.Context {
	if cursor == nil {
		return ctx
	}
	return context.WithValue(ctx, roomCursorContextKey{}, cursor)
}

func roomCursorFrom(ctx context.Context) *roomCursor {
	cursor, _ := ctx.Value(roomCursorContextKey{}).(*roomCursor)
	return cursor
}
