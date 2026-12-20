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
// through: a room instance's cursor for an update made in a room, or a transaction's own view of
// it (liveWrite.heldThrough), which adds the versions that transaction has appended itself and no
// room holds until it publishes. droppedRefusal is the mark of the room instance the update was
// made in (roomCursor.refusalDropped), and outlivedDelete says whether that instance was loaded
// before a delete the document has had since (roomCursor.outlivedDelete); the gate reads both for
// every run it judges (gateAppend).
type documentCursor interface {
	heldThrough() int64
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

// errRoomDroppedRefusal refuses a run of a room instance that holds an update the store never
// will (gateAppend, roomCursor.refusalDropped): the gate refused it, or ygo logged it unobserved
// (classifyDrained). Every later update of the instance can build on it, so nothing of the
// instance is stored from then on, a joined writer's flush and the update the writer derived
// included. It is ErrServiceUnavailable for a joined writer's caller: the retry reads the document
// again and forks it from the store. A settlement ends on it as it ends on the refusal itself
// (settlement.abandon). The room's own persistence takes it for the drop it makes already
// (appendRoomTx): its call returns nil, and it starts no second close.
var errRoomDroppedRefusal = fmt.Errorf("%w: the document's room holds an update the store never will, so nothing more of that room is stored", ErrServiceUnavailable)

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
// prune or a compaction replaced (appendGateRead.historyIntact, historyReplaced), how long ago
// the document's issue closed, in microseconds on the database's clock, null while it is open and
// for a document of no issue (as issueOpen has it open), whether the document is deleted
// (artifact_deletions.deleted_at; false for a row that has gone, which the doc_updates foreign
// key refuses itself, and for a document never deleted, which has no row there) and how many times
// it has been deleted (artifact_deletions.delete_count; 0 for a row that has gone and for a
// document never deleted). It is one indexed scan of one document's rows at each end and one
// primary-key lookup in artifacts, in artifact_deletions and in issues, the artifacts row read
// once for the issue and its row of artifact_deletions once for the mark and the count (the
// lateral join, which leaves them null for a row that has gone). The age is read at
// clock_timestamp(), the moment of the read, not now(), the start of the appending transaction.
//
// The room's cursor is no parameter of it: the bound comes back and the comparison is made in Go,
// so the read takes the document's id alone and a batch can queue it into the very pipeline that
// takes the document's lock (queueAppendGate), reading the cursor after that pipeline returns.
// Under the lock neither the cursor nor the head can move, so the later read is in the gate's
// order.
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
	select h.latest, h.oldest, d.closed_micros, h.ceiling, coalesce(d.deleted, false), coalesce(d.deletes, 0)
	from (
		select coalesce(max(version), 0) as latest, coalesce(min(version), 0) as oldest,
			(select ceiling from doc_checkpoints where artifact_id = $1) as ceiling
		from doc_updates where artifact_id = $1 and version >= ` + historyFloor + ` and ($2::bigint is null or version <= $2)
	) h
	left join lateral (
		select (extract(epoch from clock_timestamp() - i.closed_at) * 1000000)::bigint as closed_micros,
			ad.deleted_at is not null as deleted, coalesce(ad.delete_count, 0) as deletes
		from artifacts a left join issues i on i.key = a.issue_key
		left join artifact_deletions ad on ad.artifact_id = a.id
		where a.id = $1
	) d on true`

// appendGateRead is what one appendGateStatement read says about a document: latest, its head
// (0 for an empty history); oldest, the lowest stored version (0 for an empty history); closedFor,
// how long ago its issue closed on the database's clock, nil while it is open and for a document
// of no issue; pruneCeiling, a crashed prune's checkpoint, nil while none stands; deleted,
// whether its delete marked it; and deletes, how many deletes it has had, the one that marks it
// now among them (artifact_deletions.delete_count).
type appendGateRead struct {
	latest       int64
	oldest       int64
	closedFor    *time.Duration
	pruneCeiling *int64
	deleted      bool
	deletes      int64
}

// after is the read as the writes the appending transaction has already queued to the document's
// history leave it (pendingRoom): the head is the one its queued appends and its rebuild's seed
// give, and a queued rebuild deleted every row this read saw, so nothing at or below a room's
// cursor remains - oldest 0, which historyIntact reads as no row of this room's left. A nil
// pending is a transaction whose writes are not queued, which has nothing pending
// (recordPendingRoom): the read is left as it was read.
func (read appendGateRead) after(pending *pendingRoom) appendGateRead {
	if pending == nil {
		return read
	}
	read.latest = pending.head
	if pending.rebuilt {
		read.oldest = 0
	}
	return read
}

func (read appendGateRead) historyIntact(through int64) bool {
	return read.oldest != 0 && read.oldest <= through
}

// scan reads one appendGateStatement row into read.
func (read *appendGateRead) scan(row pgx.Row) error {
	var closedMicros *int64
	if err := row.Scan(&read.latest, &read.oldest, &closedMicros, &read.pruneCeiling, &read.deleted, &read.deletes); err != nil {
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
// cursor holds every version the instance holds through (heldThrough), ruled by kind, each update
// carrying when the room's observer took it (BrowserUpdate.Observed, zero for a derived write or
// an append with no class), and margin the store's close margin (observedBeforeClose).
//
// Every run of a room instance is judged here, whichever path stores it: the room's own batch and
// the bytes it parks (appendRoomTx), a joined writer's flush, the update a live write derives, a
// settlement's repair and the block-id backfill's stamp (appendUpdatesTx). A run is refused whole
// (errRoomDroppedRefusal), for either kind and before any other rule, when the instance holds an
// update the store never will (roomCursor.refusalDropped), one this gate refused or one ygo logged
// unobserved (classifyDrained): nothing of the instance is stored from then on, whatever the
// document's delete or issue read now, after the restore or the reopen that lifted the refusal
// included. A refusal's mark is taken under the document's lock (appendRoomTx) and read here under
// it, so a writer that takes the lock after the refusal finds the mark whether or not the refused
// update has left the room's queue yet. The room's drain marks an instance for an unobserved
// commit under the room's deliver and without that lock: that commit is never queued, and the
// drain marks the instance before it queues any later class of it, so no writer finds a later
// class of the instance without the mark. An append that names no instance - the update the
// room's observer recorded no class for, a cold write's own update (coldFork) - has no cursor, is
// not gated and has no mark to read.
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
// The whole run is refused when the room's history was replaced (historyReplaced); an
// appendDerived run unless the room holds the head exactly. Equality for the derived rule, not
// `through < head`: a room standing past the head holds a history the store no longer has.
//
// A browser's run refused for a replaced history above its room's cursor is admitted at the head
// after all when that history still holds every item the run builds on (historyCheck): a
// compaction folded the rows the room held into a later one, keeping their items, which is no
// replacement for deltas that commute. Refused, the updates were dropped with their room, and a
// browser whose issue closed meanwhile reconnects read-only and cannot send them again. replaced
// reports such an admission: the room cannot catch up to that history, so its caller marks the
// room's cursor once for the run (markReplaced), and once the append is stored the room is closed
// and reloaded at the head (Service.closeRoomOnReplacedHistory), rather than taking every later
// update of its browsers down this path, a decode of the whole stored document under the
// document's lock each. gateAppend makes that check inside the appending transaction, through q
// (storedHistoryHolds); logger is the store's, which a decode of that history writes to when the
// history does not fold (documentThrough). A room's own batch, which holds the document's lock at
// session level, makes it with no transaction open instead (gateAppendChecking, appendRoomTx).
func gateAppend(ctx context.Context, logger *slog.Logger, q store.Queryer, room string, cursor documentCursor, kind appendKind, updates []BrowserUpdate, read appendGateRead, maxPending int, margin time.Duration) (latest int64, admitted int, replaced bool, err error) {
	return gateAppendChecking(room, cursor, kind, updates, read, margin, func(head int64, run []BrowserUpdate) (bool, error) {
		return storedHistoryHolds(ctx, logger, q, room, head, run, maxPending)
	})
}

// historyCheck reports whether the document's stored history through head, which the gate found
// replaced under the run's room, holds every item run builds on (historyTakes).
type historyCheck func(head int64, run []BrowserUpdate) (bool, error)

// gateAppendChecking is gateAppend with the replaced history's check handed in as holds, which it
// calls only on that rare path: a browser's run from a room whose stored history was replaced
// under it, with the head past the room's cursor.
func gateAppendChecking(room string, cursor documentCursor, kind appendKind, updates []BrowserUpdate, read appendGateRead, margin time.Duration, holds historyCheck) (latest int64, admitted int, replaced bool, err error) {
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
	through := cursor.heldThrough()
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
	case historyReplaced(through, latest, read.historyIntact(through)):
		if kind == appendBrowser && latest > through {
			held, holdsErr := holds(latest, updates)
			if holdsErr != nil {
				return 0, 0, false, holdsErr
			}
			if held {
				return latest, admitted, true, nil
			}
		}
		return 0, 0, false, fmt.Errorf("%w: room %s holds the document through update %d, and the stored history was replaced under it (head %d)",
			ErrRoomBehindHead, room, through, latest)
	case kind == appendDerived && through != latest:
		return 0, 0, false, fmt.Errorf("%w: room %s holds the document through update %d, the stored document stands at %d",
			ErrRoomBehindHead, room, through, latest)
	}
	return latest, admitted, false, nil
}

// storedHistoryHolds reports whether room's stored history through head holds every item updates,
// the run the append would store, builds on (historyTakes). The history is decoded once for the
// whole run, not once per update (documentThrough), read through q one row at a time with its
// guarded parts cut out (readGuardedCuts), which historyTakes lands only through the judged
// landing. A compaction's fold keeps every item it folds, so it holds what a room's update was made
// on; a rebuild's seed is a document of other items, which a room's update parks on. logger is the
// store's (documentThrough).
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
	return historyTakes(doc, cuts, updates)
}

// heldHistoryHolds is storedHistoryHolds for a room's own batch (appendRoomTx), whose connection
// holds the document's advisory lock at session level and has ended its read transaction: the
// history is read as a load reads it (foldRead, on the pool that owns loads, in a read-only
// transaction of its own that commits before the decode, within the process's fold slots and fold
// buffer), and decoded holding no transaction anywhere. Every writer of the document's stored rows
// takes that advisory lock, so the rows read are the ones the gate read. The guarded ranges of
// those rows are read in the same transaction, in the snapshot of their count, where that snapshot
// holds any (readGuardedCuts), and cut out as the decode replays the rows (foldLog.cuts).
func (p *PgVersioned) heldHistoryHolds(ctx context.Context, room string, head int64, updates []BrowserUpdate) (bool, error) {
	rooms, err := p.store.Pool.Rooms()
	if err != nil {
		return false, err
	}
	var doc *crdt.Doc
	var cuts *guardedCuts
	if err := p.foldRead(ctx, rooms, room, "replaced history check", func(tx pgx.Tx) (foldLog, error) {
		var log foldLog
		var marked bool
		if err := tx.QueryRow(ctx, `
			select count(*), coalesce(sum(octet_length(update)), 0)::bigint,
				exists (select 1 from doc_guarded_ranges g where g.artifact_id = $1 and g.version <= $2)
			from doc_updates where artifact_id = $1 and version >= `+historyFloor+` and version <= $2
		`, room, head).Scan(&log.rows, &log.bytes, &marked); err != nil {
			return foldLog{}, fmt.Errorf("read the document's stored updates: %w", err)
		}
		if log.rows == 0 {
			return log, nil
		}
		log.through = persistence.Version(head)
		if marked {
			var err error
			if log.cuts, err = readGuardedCuts(ctx, tx, room, head); err != nil {
				return foldLog{}, err
			}
		}
		return log, nil
	}, func(snapshot foldLog, history updateSource) error {
		var err error
		cuts = snapshot.cuts
		doc, err = documentThrough(p.logger, room, snapshot.through, history, p.maxPendingItems)
		return err
	}); err != nil || doc == nil {
		return false, err
	}
	return historyTakes(doc, cuts, updates)
}

// historyTakes reports whether doc, a stored history decoded once for the whole run with the
// guarded parts of cuts cut out of it, takes every update of updates applied in the room's commit
// order. It first lands those guarded parts through the judged landing (restoreGuardedScratch), as
// a room's load does, and then answers false where the history parks or guards anything - an item
// whose origin or predecessor is missing, a delete of an item the history lacks, or a guarded part
// no landing placed - and where the run cannot be applied or leaves any of those: the run is
// admitted whole or not at all. It destroys doc.
func historyTakes(doc *crdt.Doc, cuts *guardedCuts, updates []BrowserUpdate) (bool, error) {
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

// historyReplaced is whether the stored history under a room instance holding every version
// through through is no longer the one it loaded and caught up from: latest, the head, is below
// through (a prune or a deletion lowered it), or through is past nothing and no stored row at or
// below it remains (intact false): a rebuild deleted every row and seeded head+1, or a compaction
// folded the rows the room holds into a later one. Neither leaves a row the room could take in on
// its own, so the room is closed and reloaded instead (catchUpRoom, closeRoomBehindHead). A
// compaction keeps the row it folds into, so a room at the head is unaffected.
func historyReplaced(through, latest int64, intact bool) bool {
	return latest < through || (through > 0 && !intact)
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
