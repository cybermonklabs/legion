package docs

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type anchoredMark struct {
	id       string
	markType string
	anchor   model.Anchor
	// closed is whether the row is one of the document's closed anchored rows - a resolved
	// comment, an ask no longer open - which the refresh reads apart (closedAnchoredRowsQuery) and
	// gives its mark's block while leaving its quote and orphaned flag as they are.
	closed bool
	// pending is the row's registration on the transaction's ledger (RegisterPendingAnchor), nil
	// for a row read as the table stores it.
	pending *PendingAnchor
}

func (m anchoredMark) markRef() pmdoc.MarkRef {
	return pmdoc.MarkRef{Type: m.markType, ID: m.anchor.MarkID}
}

// openAnchorsMarker and closedAnchorsMarker name each anchor read of a refresh in its own
// statement, so a counter that watches the statements a transaction runs tells the reads of the
// open rows from the reads of the closed rows, one of each per table (docs' write-hold test).
const (
	openAnchorsMarker   = `/* open anchors */`
	closedAnchorsMarker = `/* closed anchors */`
)

// openAnchoredMarksQuery is the statement anchoredMarks runs over target's open rows: every row
// anchored on the document bound to $1 whose mark is still open, oldest first. The open filter
// is the target's own (anchorTarget.open), so a table added to anchorTargets brings the
// predicate that holds its rows open with it. It takes no row lock: the caller holds the
// document owner's lock, which every writer of an anchored row takes first.
func openAnchoredMarksQuery(target anchorTarget) string {
	return fmt.Sprintf(`
			select `+openAnchorsMarker+` id::text, anchor, %s
			from %s
			where %s and %s
			order by created_at, id
		`, commentMarkType(target.table), target.table, target.anchoredOn(), target.open)
}

// closedAnchoredRowsQuery is the statement anchoredMarks runs over target's closed rows: every row
// anchored on the document bound to $1 whose anchor names a block id and that is no longer open,
// with the rows this transaction closes ($2, uuid[]) and without the rows it reopens ($3), oldest
// first, through the table's block id index (namingABlock), with the mark type the
// open read answers with, so one walk can look for a closed row's mark as it looks for an open
// one's. A refresh changes a closed row's block id alone, so it reads only the rows that name one.
//
// A pending state decides the row: a transaction that resolves a comment or an ask registers it
// closed before the writes that follow it refresh (RegisterPendingAnchor), and the table holds
// neither that write nor a reopen's until the transaction commits.
func closedAnchoredRowsQuery(target anchorTarget) string {
	return fmt.Sprintf(`
			select `+closedAnchorsMarker+` id::text, anchor, %s
			from %s
			where %s and (not (%s) or id = any($2::uuid[])) and not id = any($3::uuid[])
			order by created_at, id
		`, commentMarkType(target.table), target.table, namingABlock, target.open)
}

// anchoredMarks lists artifactID's anchored rows as the transaction sees them: the open ones - the
// open anchored asks, then the unresolved anchored comments, each by creation time and id, so a
// refresh announces its rows, and an upload re-anchors them, in the same order every time it runs
// over the same rows - and the closed ones that name a block id, in the same order. It reads the
// rows tx holds, with the anchored rows the transaction has queued writes of and registered
// (RegisterPendingAnchor) merged in as they will stand. A stored row so registered is read as
// registered, in its place, under the state it will stand in; a registered row the table does not
// list follows the stored rows of its table, in the order it was registered, and a closed one is
// read only where its anchor names a block id, as the closed read reads a stored row. The reads of
// the tables (anchorTargets) go out in one batch, one round trip, and none depends on another;
// their results are read in order, and the first that fails is the error answered.
func (s *Service) anchoredMarks(ctx context.Context, tx pgx.Tx, artifactID string) (open, closed []anchoredMark, err error) {
	pending := pendingAnchorsOf(ctx, artifactID)
	closing, reopening := []string{}, []string{}
	for _, row := range pending {
		if row.Open {
			reopening = append(reopening, row.ID)
		} else {
			closing = append(closing, row.ID)
		}
	}
	openRows := make([][]anchoredMark, len(anchorTargets))
	closedRows := make([][]anchoredMark, len(anchorTargets))
	b := &pgx.Batch{}
	for index, target := range anchorTargets {
		b.Queue(openAnchoredMarksQuery(target), artifactID).Query(scanAnchoredRows(target.table, false, &openRows[index]))
		b.Queue(closedAnchoredRowsQuery(target), artifactID, closing, reopening).
			Query(scanAnchoredRows(target.table, true, &closedRows[index]))
	}
	if err := tx.SendBatch(ctx, b).Close(); err != nil {
		return nil, nil, err
	}
	for index, target := range anchorTargets {
		open = append(open, mergePendingAnchors(openRows[index], pending, target.table, true)...)
	}
	for index, target := range anchorTargets {
		closed = append(closed, mergePendingAnchors(closedRows[index], pending, target.table, false)...)
	}
	return open, closed, nil
}

// scanAnchoredRows reads the rows of one of anchoredMarks' reads of table into into, each marked
// closed as the read is.
func scanAnchoredRows(table string, closed bool, into *[]anchoredMark) func(pgx.Rows) error {
	return func(rows pgx.Rows) error {
		for rows.Next() {
			mark := anchoredMark{closed: closed}
			var encoded []byte
			if err := rows.Scan(&mark.id, &encoded, &mark.markType); err != nil {
				return fmt.Errorf("scan %s anchor: %w", table, err)
			}
			if err := model.DecodeAnchor(encoded, &mark.anchor); err != nil {
				return fmt.Errorf("decode %s anchor: %w", table, err)
			}
			*into = append(*into, mark)
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("list %s anchors: %w", table, err)
		}
		return nil
	}
}

// mergePendingAnchors is the rows one read of table listed, open or closed as open says, with the
// rows the transaction registered read as they will stand: a listed row registered in the other
// state, or closed with an anchor naming no block id, is left out, one registered in this state
// takes the registration's anchor in its place, and a registered row the read did not list
// follows the listed ones.
func mergePendingAnchors(listed []anchoredMark, pending []*PendingAnchor, table string, open bool) []anchoredMark {
	read := func(row *PendingAnchor) (anchoredMark, bool) {
		if row.Open != open || (!open && row.Anchor.BlockID == nil) {
			return anchoredMark{}, false
		}
		return anchoredMark{id: row.ID, markType: string(row.Kind), anchor: row.Anchor, closed: !open, pending: row}, true
	}
	marks := make([]anchoredMark, 0, len(listed))
	stored := make(map[string]struct{}, len(listed))
	for _, mark := range listed {
		stored[mark.id] = struct{}{}
		if row := pendingAnchor(pending, mark.id); row != nil {
			var kept bool
			if mark, kept = read(row); !kept {
				continue
			}
		}
		marks = append(marks, mark)
	}
	for _, row := range pending {
		if _, listedHere := stored[row.ID]; listedHere || anchorTable(string(row.Kind)) != table {
			continue
		}
		if mark, kept := read(row); kept {
			marks = append(marks, mark)
		}
	}
	return marks
}

func pendingAnchor(pending []*PendingAnchor, id string) *PendingAnchor {
	for _, row := range pending {
		if row.ID == id {
			return row
		}
	}
	return nil
}

func anchorTable(markType string) string {
	if markType == string(MarkComment) || markType == string(MarkSuggestion) {
		return "comments"
	}
	return "asks"
}

func commentMarkType(table string) string {
	if table == "comments" {
		return `case when suggestion is null then 'proofComment' else 'proofSuggestion' end`
	}
	return `'dispatchAsk'`
}

// markRecord is what a write knows of an anchored mark, which decides the block of every row
// anchored on that mark (anchorBlockAfter). Its zero value knows nothing but that the tree holds
// no mark of the row, which a refresh reads where no write of its transaction took the mark out:
// a peer's update did, before the settlement whose refresh this is, or an earlier write.
type markRecord struct {
	kind markRecordKind
	// at is where the mark's range lies, read off the tree that holds it (pmdoc.BlockIDsForRanges):
	// the tree the refresh reads where the mark is found there, and the tree just before the
	// operation that took it out where a write removed it. Its id is the id of the deepest block
	// holding the whole range that carries one, and it says whether that block is the first holder
	// of its id and whether any block holds the range at all, which none does where the mark lies
	// across top-level blocks.
	at pmdoc.RangeBlock
}

type markRecordKind uint8

const (
	// markUnknown is the zero value: the refreshed tree holds no mark of the row, and no write of
	// this transaction took it out.
	markUnknown markRecordKind = iota
	// markFound is a mark the refreshed tree holds, at at.
	markFound
	// markRemoved is a mark an operation of this transaction's write took out of the tree, which
	// stood at at just before.
	markRemoved
	// markKeptByUpload is a mark an upload wrote nowhere again, of a row whose block the upload
	// keeps standing for its own (uploadAnchors.keptBlock).
	markKeptByUpload
	// markLostByUpload is a mark an upload wrote nowhere again, of a row whose block it leaves no
	// block standing for.
	markLostByUpload
)

// anchorBlockAfter is the block id a row anchored on a mark holds after a write: the one rule for
// every path that sets an anchor's block - the refresh of a server write, of a peer's update at its
// settlement and of an upload, the anchor's create, and the one-time block-id backfill. It reads
// what the write knows of the mark (record), whether the row is closed - a resolved comment, an
// ask no longer open - (closed), the block id the row holds (held), and the block ids the
// document holds now (ids).
//
// The candidate is, in this order:
//
//   - where the tree holds the mark, or a write of this transaction took the mark of an open row
//     out of the tree, the block its range lay in, by the first-holder rule: the id of that block
//     where it is the first holder of its id in document order, which every read of the id
//     reaches. A block whose id another block before it holds - a peer's split that left one id
//     on both halves until the settlement repairs it - and a block that carries no id yet give
//     none, and the row takes none. A mark across top-level blocks lies in no block, and the
//     candidate is the row's own id;
//   - where an upload decided an open row, its own id where the upload keeps its block standing
//     for its own, and none where it does not;
//   - otherwise the row's own id, which is all a closed row whose mark the tree does not hold
//     has, whatever a write or an upload recorded of that mark - a record another row naming the
//     same mark can have left: no refresh orphans a closed row, so where its mark is gone it
//     keeps its block only as the clear allows.
//
// The row keeps the candidate while a block of the document holds it and takes none otherwise, so
// it keeps no id that no block holds, which a block written later under that id would take. Where
// a block written under the id since stands, the refresh does not tell it from the block that
// stood there. An empty id names no block, so where the candidate is a row's own empty id the row
// keeps it: there is nothing to clear.
func anchorBlockAfter(record markRecord, closed bool, held *string, ids map[string]struct{}) *string {
	if closed && record.kind != markFound {
		record.kind = markUnknown
	}
	var candidate *string
	switch record.kind {
	case markFound, markRemoved:
		switch {
		case !record.at.InsideBlock:
			candidate = held
		case record.at.ID == "" || !record.at.FirstHolder:
			return nil
		default:
			id := record.at.ID
			candidate = &id
		}
	case markUnknown, markKeptByUpload:
		candidate = held
	case markLostByUpload:
		return nil
	}
	if candidate == nil || *candidate == "" {
		return candidate
	}
	if _, stands := ids[*candidate]; !stands {
		return nil
	}
	return candidate
}

// markRanges is the range of each mark of rows that found holds, each mark once, in the order of
// the rows, and where each mark's range stands in that list: the ranges one walk reads the blocks
// of (pmdoc.BlockIDsForRanges, pmdoc.TextblocksForRanges), where a walk per row would make a write
// cost the document once for each anchor it carries.
func markRanges(rows []anchoredMark, found map[pmdoc.MarkRef]pmdoc.MarkFound) ([]pmdoc.Range, map[pmdoc.MarkRef]int) {
	ranges := make([]pmdoc.Range, 0, len(found))
	at := make(map[pmdoc.MarkRef]int, len(found))
	for _, row := range rows {
		ref := row.markRef()
		hit, ok := found[ref]
		if _, read := at[ref]; !ok || read {
			continue
		}
		at[ref] = len(ranges)
		ranges = append(ranges, hit.Range)
	}
	return ranges, at
}

// sameAnchor is whether two anchors hold the same values, their block ids compared by the id each
// names and not by the pointer that carries it: a refresh that read the pointers would announce
// every anchored row of every write.
func sameAnchor(a, b model.Anchor) bool {
	if (a.BlockID == nil) != (b.BlockID == nil) || (a.BlockID != nil && *a.BlockID != *b.BlockID) {
		return false
	}
	a.BlockID, b.BlockID = nil, nil
	return a == b
}

// anchoredMarkSet is every anchored mark identity tree holds (pmdoc.ListMarks), nil for a tree
// holding none, which is every document no comment, suggestion or ask is anchored in.
func anchoredMarkSet(tree *pmdoc.Node) map[pmdoc.MarkRef]struct{} {
	marks := pmdoc.ListMarks(tree)
	if len(marks) == 0 {
		return nil
	}
	set := make(map[pmdoc.MarkRef]struct{}, len(marks))
	for _, mark := range marks {
		set[mark.MarkRef] = struct{}{}
	}
	return set
}

// recordRemovedMarkBlocks records in removed where each mark of was that now lacks stood in
// before (markRemoved), for anchorBlockAfter to read for every row anchored on it. It answers the
// map, made where it had none to record in.
//
// A mark already recorded keeps its first record: the operation that took it out of the tree is
// the one that says where it stood, and an operation after it in the same write never held it.
func recordRemovedMarkBlocks(
	removed map[pmdoc.MarkRef]markRecord,
	before *pmdoc.Node,
	was, now map[pmdoc.MarkRef]struct{},
) (map[pmdoc.MarkRef]markRecord, error) {
	var gone []pmdoc.MarkRef
	for ref := range was {
		if _, stands := now[ref]; stands {
			continue
		}
		if _, recorded := removed[ref]; !recorded {
			gone = append(gone, ref)
		}
	}
	if len(gone) == 0 {
		return removed, nil
	}
	found := pmdoc.FindMarks(before, gone)
	ranges := make([]pmdoc.Range, 0, len(gone))
	marks := make([]pmdoc.MarkRef, 0, len(gone))
	for _, ref := range gone {
		hit, ok := found[ref]
		if !ok {
			continue
		}
		marks = append(marks, ref)
		ranges = append(ranges, hit.Range)
	}
	blocks, _, err := pmdoc.BlockIDsForRanges(before, ranges)
	if err != nil {
		return removed, fmt.Errorf("read the blocks of the marks a write removed: %w", err)
	}
	if removed == nil {
		removed = make(map[pmdoc.MarkRef]markRecord, len(marks))
	}
	for index, ref := range marks {
		removed[ref] = markRecord{kind: markRemoved, at: blocks[index]}
	}
	return removed, nil
}

// removedMarkBlocks is what a write of this transaction knows of each anchored mark it took out of
// artifactID's live tree (liveWrite.removedMarkBlocks).
func removedMarkBlocks(ctx context.Context, artifactID string) map[pmdoc.MarkRef]markRecord {
	if write := joinedLiveWrite(ctx, artifactID); write != nil {
		return write.removedMarkBlocks
	}
	return nil
}

// changedAnchor is one row the refresh writes: the row it read, the anchor it writes, the block
// id it takes off that anchor (empty where it takes none) and the event the row owes.
type changedAnchor struct {
	mark      anchoredMark
	refreshed model.Anchor
	cleared   string
	comment   bool
	event     func() (model.Event, error)
}

// refreshedAnchors is one table's writes of a refresh, column by column: each row's id with the
// quote, the orphaned flag and the block id the refresh writes it, and the block id it clears,
// nil for a row it clears none of.
type refreshedAnchors struct {
	table    string
	ids      []string
	quotes   []string
	orphaned []bool
	blocks   []*string
	cleared  []*string
}

// refreshAnchors updates each anchored row of the document from the mark it names in tree, except
// the comment row decided, which its caller writes itself in the same transaction ("" for none).
// An open anchor takes the quote, the orphaned flag and the block of the mark the refresh finds; a
// closed one - a resolved comment, an ask no longer open - takes its block alone, its quote and
// orphaned flag staying as they are. Each persisted change appends the affected row's own full
// refresh event in this transaction; callers publish the collected committed events afterward.
//
// Every row takes its block by the one rule (anchorBlockAfter), from the record of its mark: the
// mark found in tree, else where a write of this transaction took it out of the tree
// (liveWrite.removedMarkBlocks), else nothing but the block id the row holds.
//
// A row whose block id the rule takes off has the id it took written under the row's own anchor
// key cleared_block_id, which the one-time block-id backfill and the reads at a cut take and no
// answer serves, and the row's refresh event carries it.
//
// Every changed anchor is found, and every event it owes read, before anything is written, and
// then all of them are written together: one update of each table and one append per event, put
// on the transaction's write phase as one step (write), so a transaction whose writes are queued
// runs them in its write phase and one whose writes are not runs them as a batch of its own. The
// round trips spent holding the document's owner, which every event writer of that owner waits
// for, therefore stay the same however many anchors changed.
//
// The rows the events carry are read before their updates run, so each is given the anchor its
// update writes, which is the row the update leaves. A row this transaction has only queued the
// write of is not in the table at all: it comes from the ledger (anchoredMarks, PendingAnchor),
// and its event is built from what the registration prepared rather than read back. Where the
// step is queued, the ledger records each refreshed anchor (RegisterPendingAnchor), so a later
// refresh in the same transaction, and the route that writes the row's state event, read the
// anchor this one leaves.
func (s *Service) refreshAnchors(ctx context.Context, tx pgx.Tx, artifactID string, tree *pmdoc.Node, actor model.Actor, decided string) error {
	open, closed, err := s.anchoredMarks(ctx, tx, artifactID)
	if err != nil {
		return err
	}
	anchors := slices.DeleteFunc(append(open, closed...), func(mark anchoredMark) bool {
		return mark.id == decided && anchorTable(mark.markType) == "comments"
	})
	// A document no row is anchored in, which is most of them, has no mark to look for.
	var found map[pmdoc.MarkRef]pmdoc.MarkFound
	var blocks []pmdoc.RangeBlock
	var placed map[pmdoc.MarkRef]int
	var ids map[string]struct{}
	if len(anchors) > 0 {
		// One walk finds every anchor's mark and a second gives each found mark its block, with
		// the block ids the tree holds. Rows sharing a mark look the same result up.
		keys := make([]pmdoc.MarkRef, len(anchors))
		for index, mark := range anchors {
			keys[index] = mark.markRef()
		}
		found = pmdoc.FindMarks(tree, keys)
		var ranges []pmdoc.Range
		ranges, placed = markRanges(anchors, found)
		if blocks, ids, err = pmdoc.BlockIDsForRanges(tree, ranges); err != nil {
			return fmt.Errorf("read the blocks of the anchored marks of %s: %w", artifactID, err)
		}
	}
	removed := removedMarkBlocks(ctx, artifactID)
	var changed []changedAnchor
	for _, mark := range anchors {
		refreshed := mark.anchor
		hit, ok := found[mark.markRef()]
		record := removed[mark.markRef()]
		if ok {
			record = markRecord{kind: markFound, at: blocks[placed[mark.markRef()]]}
		}
		if !mark.closed {
			refreshed.Orphaned = !ok
			if ok {
				refreshed.Quote = anchorQuote(hit.Quote)
			}
		}
		refreshed.BlockID = anchorBlockAfter(record, mark.closed, mark.anchor.BlockID, ids)
		if sameAnchor(refreshed, mark.anchor) {
			continue
		}
		anchor := changedAnchor{mark: mark, refreshed: refreshed, comment: anchorTable(mark.markType) == "comments"}
		if before := mark.anchor.BlockID; before != nil && *before != "" && refreshed.BlockID == nil {
			anchor.cleared = *before
		}
		changed = append(changed, anchor)
	}
	if s.afterAnchorRefresh != nil {
		s.afterAnchorRefresh(artifactID, len(changed))
	}
	if len(changed) == 0 {
		return nil
	}
	changedAsks, changedComments := refreshedAnchors{table: "asks"}, refreshedAnchors{table: "comments"}
	// A row the transaction has only queued carries its own event builder, so it is left out of
	// the reads by id: the table holds no row of it to read.
	var storedAskIDs, storedCommentIDs []string
	for _, anchor := range changed {
		into := &changedAsks
		stored := &storedAskIDs
		if anchor.comment {
			into, stored = &changedComments, &storedCommentIDs
		}
		into.ids = append(into.ids, anchor.mark.id)
		into.quotes = append(into.quotes, anchor.refreshed.Quote)
		into.orphaned = append(into.orphaned, anchor.refreshed.Orphaned)
		into.blocks = append(into.blocks, anchor.refreshed.BlockID)
		var cleared *string
		if anchor.cleared != "" {
			cleared = &anchor.cleared
		}
		into.cleared = append(into.cleared, cleared)
		if anchor.mark.pending == nil || anchor.mark.pending.Event == nil {
			*stored = append(*stored, anchor.mark.id)
		}
	}
	asks, scopes, err := loadAnchorRefreshedAsks(ctx, tx, storedAskIDs)
	if err != nil {
		return err
	}
	comments, err := loadAnchorRefreshedCommentPayloads(ctx, tx, storedCommentIDs)
	if err != nil {
		return err
	}
	ledger := queueFor(ctx, tx)
	for index := range changed {
		anchor := &changed[index]
		if anchor.event, err = s.anchorRefreshEvent(ctx, tx, *anchor, asks, scopes, comments, actor); err != nil {
			return err
		}
		if ledger != nil {
			row := PendingAnchor{
				ID: anchor.mark.id, Kind: MarkKind(anchor.mark.markType),
				Anchor: anchor.refreshed, Open: !anchor.mark.closed,
			}
			if anchor.mark.pending != nil && row.Open {
				row.Event = anchor.mark.pending.Event
			}
			ledger.RegisterPendingAnchor(row)
		}
	}
	sink := eventSink(ctx)
	return write(ctx, tx, func(b *store.WriteBatch) error {
		for _, update := range []refreshedAnchors{changedAsks, changedComments} {
			if len(update.ids) == 0 {
				continue
			}
			// Only the keys this refresh owns are written: the quote, the orphaned flag and the
			// block id of every row it writes, and, on a row whose block id it took off, the id
			// it took (create_if_missing false, so a refresh that clears nothing leaves a row
			// that holds no such key without one). The rows were read before the events and
			// lookups, so writing the whole anchor column back would erase what another writer -
			// the one-time block-id backfill - put in it in between (LEGION-149).
			b.Queue("update "+update.table+" anchor", fmt.Sprintf(`
				update %s as target
				set anchor = jsonb_set(
					jsonb_set(
						jsonb_set(
							jsonb_set(target.anchor, '{quote}', to_jsonb(refreshed.quote)),
							'{orphaned}', to_jsonb(refreshed.orphaned)),
						'{block_id}', coalesce(to_jsonb(refreshed.block_id), 'null'::jsonb)),
					'{cleared_block_id}',
					coalesce(to_jsonb(refreshed.cleared), target.anchor->'cleared_block_id', 'null'::jsonb),
					refreshed.cleared is not null)
				from unnest($1::uuid[], $2::text[], $3::boolean[], $4::text[], $5::text[])
					as refreshed(id, quote, orphaned, block_id, cleared)
				where target.id = refreshed.id
			`, update.table), update.ids, update.quotes, update.orphaned, update.blocks, update.cleared)
		}
		for _, anchor := range changed {
			event, err := anchor.event()
			if err != nil {
				return err
			}
			if err := s.events.QueueAppend(b, event, sink); err != nil {
				return fmt.Errorf("append anchor refresh event: %w", err)
			}
		}
		return nil
	})
}

// anchorRefreshEvent builds the anchor-refresh event of anchor's row as its update leaves it: the
// row with the anchor that update writes, the block id the update takes off it
// (cleared_block_id, absent where it takes none) and the orphaned flag the refresh read on the
// row before it (orphaned_before), which a read at a cut takes for the flag just before this
// event. A row the transaction registered with an event of its own (PendingAnchor.Event) prepares
// it now, in the read phase, and builds it when the write phase reaches it; any other is taken
// from the rows read by id here, where the refresh is worked out, and given what the update
// writes. An ask's event names the ask's scope read with its row (scopes): the document its block
// is on where it is on one, which is not the anchor's document this refresh rewrites, else that
// anchor's document.
func (s *Service) anchorRefreshEvent(
	ctx context.Context,
	tx pgx.Tx,
	anchor changedAnchor,
	asks map[string]model.Ask,
	scopes map[string]string,
	comments map[string]model.CommentEventPayload,
	actor model.Actor,
) (func() (model.Event, error), error) {
	refresh := AnchorRefresh{
		Anchor:         anchor.refreshed,
		ClearedBlockID: anchor.cleared,
		OrphanedBefore: anchor.mark.anchor.Orphaned,
	}
	if anchor.mark.pending != nil && anchor.mark.pending.Event != nil {
		build, err := anchor.mark.pending.Event(ctx, tx)
		if err != nil {
			return nil, err
		}
		return func() (model.Event, error) { return build(refresh) }, nil
	}
	var event model.Event
	if !anchor.comment {
		ask := asks[anchor.mark.id]
		if ask.Anchor != nil {
			refreshedAnchor := anchor.refreshed
			ask.Anchor = &refreshedAnchor
		}
		// Re-anchoring moves the mark, never the question text, so it cites nothing new.
		payload := model.NewAskEventPayload(ask, model.ReferenceChanges{}, scopes[ask.ID])
		payload.ClearedBlockID, payload.OrphanedBefore = refresh.ClearedBlockID, &refresh.OrphanedBefore
		event = model.Event{
			IssueKey: ask.IssueKey, ArtifactID: ask.ArtifactID,
			Type:    "ask.anchor_refreshed",
			Actor:   actor,
			Payload: payload,
		}
	} else {
		payload := comments[anchor.mark.id]
		if payload.Anchor != nil {
			refreshedAnchor := anchor.refreshed
			payload.Anchor = &refreshedAnchor
		}
		payload.ClearedBlockID, payload.OrphanedBefore = refresh.ClearedBlockID, &refresh.OrphanedBefore
		event = model.Event{
			IssueKey: payload.IssueKey, ArtifactID: payload.ArtifactID,
			Type: "comment.anchor_refreshed", Actor: actor, Payload: payload,
		}
	}
	return func() (model.Event, error) { return event, nil }, nil
}

// loadAnchorRefreshedAsks reads each ask of ids as its refresh event carries it, by id, in one
// read of the rows and one of their opened events, and each one's scope, read with its row
// (refs.AskScopeColumn). Every id must name an ask.
func loadAnchorRefreshedAsks(ctx context.Context, tx pgx.Tx, ids []string) (map[string]model.Ask, map[string]string, error) {
	asks := make(map[string]model.Ask, len(ids))
	scopes := make(map[string]string, len(ids))
	if len(ids) == 0 {
		return asks, scopes, nil
	}
	rows, err := tx.Query(ctx, `
		select `+AskColumns+`, ba.id::text, ba.slug, ba.is_primary,
			aa.project_key, aa.slug, aa.name, aa.is_primary, `+refs.AskScopeColumn("a", "sp")+`::text
		from asks a
		left join artifacts ba on ba.id = a.block_artifact_id
		left join artifacts aa on aa.id = `+store.CastableUUID(`a.anchor->>'artifact_id'`)+`
		`+refs.AskScopeJoin("a", "sp")+`
		where a.id = any($1::uuid[])
	`, ids)
	if err != nil {
		return nil, nil, fmt.Errorf("load refreshed asks: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var blockArtifactID, blockArtifactSlug *string
		var blockArtifactPrimary *bool
		var anchorProject, anchorSlug, anchorName *string
		var anchorPrimary *bool
		var scope *string
		ask, err := ScanAsk(rows, &blockArtifactID, &blockArtifactSlug, &blockArtifactPrimary, &anchorProject, &anchorSlug, &anchorName, &anchorPrimary, &scope)
		if err != nil {
			return nil, nil, fmt.Errorf("load refreshed asks: %w", err)
		}
		if blockArtifactID != nil {
			ask.BlockArtifact = &model.AskBlockArtifact{
				ID: *blockArtifactID, Slug: *blockArtifactSlug, Primary: *blockArtifactPrimary,
			}
		}
		if anchorProject != nil {
			ask.AnchorArtifact = &model.AskAnchorArtifact{
				Project: *anchorProject, Slug: *anchorSlug, Name: *anchorName, Primary: *anchorPrimary,
			}
		}
		asks[ask.ID] = ask
		if scope != nil {
			scopes[ask.ID] = *scope
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("load refreshed asks: %w", err)
	}
	rows.Close()
	for _, id := range ids {
		if _, found := asks[id]; !found {
			return nil, nil, fmt.Errorf("load refreshed ask %q: %w", id, pgx.ErrNoRows)
		}
	}
	openedEventIDs, err := events.OpenedEventIDs(ctx, tx, ids)
	if err != nil {
		return nil, nil, fmt.Errorf("load refreshed asks' opened events: %w", err)
	}
	for _, id := range ids {
		openedEventID, ok := openedEventIDs[id]
		if !ok {
			return nil, nil, fmt.Errorf("load refreshed ask %q opened event: ask has no event", id)
		}
		ask := asks[id]
		ask.OpenedEventID = &openedEventID
		asks[id] = ask
	}
	return asks, scopes, nil
}

func loadAnchorRefreshedCommentPayloads(ctx context.Context, tx pgx.Tx, ids []string) (map[string]model.CommentEventPayload, error) {
	payloads := make(map[string]model.CommentEventPayload, len(ids))
	if len(ids) == 0 {
		return payloads, nil
	}
	comments, places, err := loadAnchorRefreshedComments(ctx, tx, ids)
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		if comments[id].Anchor == nil {
			return nil, fmt.Errorf("refreshed comment %q has no anchor", id)
		}
	}
	for _, id := range ids {
		place, found := places[id]
		if !found {
			return nil, fmt.Errorf("load refreshed comment %q artifact: %w", id, pgx.ErrNoRows)
		}
		payload := model.CommentEventPayload{
			Comment: comments[id], ArtifactName: place.name, ProjectKey: place.projectKey, ArtifactSlug: place.slug,
		}
		// A body is bounded block by block, so it can be longer than one event carries: the event
		// takes its first part and says so, and a reader gets the rest from the comment itself.
		payload.Body, payload.BodyTruncated = model.EventBody(comments[id].Body)
		payloads[id] = payload
	}
	return payloads, nil
}

type anchorArtifactPlace struct{ name, projectKey, slug string }

// loadAnchorRefreshedComments reads each comment of ids with its mentions and deliveries, by id,
// and the place of the artifact each anchored comment's anchor is on, by comment id, for the
// comments whose anchor names an artifact that exists. Every id must name a comment. A deleted
// comment carries its delete mark (model.DeletedPostMark), as every other read of it does: the
// event this builds is stored as built, and a reader that takes the stored payload unmasked
// would otherwise read a comment with an empty body and no mark as one that stands.
func loadAnchorRefreshedComments(ctx context.Context, tx pgx.Tx, ids []string) (map[string]model.Comment, map[string]anchorArtifactPlace, error) {
	comments := make(map[string]model.Comment, len(ids))
	places := make(map[string]anchorArtifactPlace, len(ids))
	rows, err := tx.Query(ctx, `
		select c.id::text, c.issue_key, c.artifact_id::text, c.author, c.body, c.anchor, c.reply_to::text, c.ask_id::text, c.turn, c.resolved, c.resolved_by, c.resolved_at, c.edited_at, c.suggestion, c.created_at,
			c.deleted_at, c.deleted_by,
			aa.name, coalesce(aa.project_key, ''), aa.slug
		from comments c
		left join artifacts aa on aa.id = `+store.CastableUUID(`c.anchor->>'artifact_id'`)+`
		where c.id = any($1::uuid[])
	`, ids)
	if err != nil {
		return nil, nil, fmt.Errorf("load refreshed comments: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var comment model.Comment
		var author, anchor, resolvedBy, suggestion, deletedBy []byte
		var resolvedAt, editedAt, deletedAt *time.Time
		var anchorName, anchorSlug *string
		var anchorProject string
		if err := rows.Scan(
			&comment.ID, &comment.IssueKey, &comment.ArtifactID, &author, &comment.Body, &anchor, &comment.ReplyTo, &comment.AskID, &comment.Turn, &comment.Resolved,
			&resolvedBy, &resolvedAt, &editedAt, &suggestion, &comment.CreatedAt, &deletedAt, &deletedBy,
			&anchorName, &anchorProject, &anchorSlug,
		); err != nil {
			return nil, nil, fmt.Errorf("load refreshed comments: %w", err)
		}
		id := comment.ID
		if comment.DeletedAt, comment.DeletedBy, err = model.DeletedPostMark(deletedAt, deletedBy); err != nil {
			return nil, nil, fmt.Errorf("refreshed comment %q: %w", id, err)
		}
		if err := json.Unmarshal(author, &comment.Author); err != nil {
			return nil, nil, fmt.Errorf("decode refreshed comment %q author: %w", id, err)
		}
		if len(anchor) > 0 {
			value := model.Anchor{}
			if err := model.DecodeAnchor(anchor, &value); err != nil {
				return nil, nil, fmt.Errorf("decode refreshed comment %q anchor: %w", id, err)
			}
			comment.Anchor = &value
		}
		if len(resolvedBy) > 0 {
			value := model.Actor{}
			if err := json.Unmarshal(resolvedBy, &value); err != nil {
				return nil, nil, fmt.Errorf("decode refreshed comment %q resolver: %w", id, err)
			}
			comment.ResolvedBy = &value
		}
		comment.ResolvedAt = askTimestamp(resolvedAt)
		comment.EditedAt = askTimestamp(editedAt)
		if len(suggestion) > 0 {
			value := model.Suggestion{}
			if err := json.Unmarshal(suggestion, &value); err != nil {
				return nil, nil, fmt.Errorf("decode refreshed comment %q suggestion: %w", id, err)
			}
			comment.Suggestion = &value
		}
		comment.Mentions = []model.Mention{}
		comment.Deliveries = []model.CommentDelivery{}
		comments[id] = comment
		if anchorName != nil {
			places[id] = anchorArtifactPlace{name: *anchorName, projectKey: anchorProject, slug: *anchorSlug}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("load refreshed comments: %w", err)
	}
	rows.Close()
	for _, id := range ids {
		if _, found := comments[id]; !found {
			return nil, nil, fmt.Errorf("load refreshed comment %q: %w", id, pgx.ErrNoRows)
		}
	}
	if err := loadAnchorRefreshedCommentMentions(ctx, tx, ids, comments); err != nil {
		return nil, nil, err
	}
	if err := loadAnchorRefreshedCommentDeliveries(ctx, tx, ids, comments); err != nil {
		return nil, nil, err
	}
	return comments, places, nil
}

func loadAnchorRefreshedCommentMentions(ctx context.Context, tx pgx.Tx, ids []string, comments map[string]model.Comment) error {
	rows, err := tx.Query(ctx, `
		select comment_id::text, target, delivery, resolved_session_id
		from comment_mentions
		where comment_id = any($1::uuid[])
		order by comment_id, target
	`, ids)
	if err != nil {
		return fmt.Errorf("load refreshed comments' mentions: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var commentID string
		mention := model.Mention{}
		if err := rows.Scan(&commentID, &mention.Target, &mention.Delivery, &mention.SessionID); err != nil {
			return fmt.Errorf("scan refreshed comment mention: %w", err)
		}
		comment := comments[commentID]
		comment.Mentions = append(comment.Mentions, mention)
		comments[commentID] = comment
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate refreshed comments' mentions: %w", err)
	}
	return nil
}

func loadAnchorRefreshedCommentDeliveries(ctx context.Context, tx pgx.Tx, ids []string, comments map[string]model.Comment) error {
	rows, err := tx.Query(ctx, `
		select comment_id::text, target, attempt, delivery, session_id, envelope_id, duplicate, state, error, resolve_error, reply_id::text, created_at
		from comment_deliveries
		where comment_id = any($1::uuid[])
		order by comment_id, target, attempt
	`, ids)
	if err != nil {
		return fmt.Errorf("load refreshed comments' deliveries: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		delivery := model.CommentDelivery{}
		if err := rows.Scan(
			&delivery.CommentID, &delivery.Target, &delivery.Attempt, &delivery.Delivery, &delivery.SessionID,
			&delivery.EnvelopeID, &delivery.Duplicate, &delivery.State, &delivery.Error, &delivery.ResolveError,
			&delivery.ReplyID, &delivery.CreatedAt,
		); err != nil {
			return fmt.Errorf("scan refreshed comment delivery: %w", err)
		}
		comment := comments[delivery.CommentID]
		comment.Deliveries = append(comment.Deliveries, delivery)
		comments[delivery.CommentID] = comment
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate refreshed comments' deliveries: %w", err)
	}
	return nil
}
