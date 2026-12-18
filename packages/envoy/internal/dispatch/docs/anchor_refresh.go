package docs

import (
	"context"
	"encoding/json"
	"fmt"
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
	// comment, an ask no longer open - which the refresh reads apart (closedAnchoredMarks) and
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
// statement, so a counter that watches the statements a transaction runs tells the two reads of
// the open rows, one per table, from the one read of the closed rows (docs' write-hold test).
const (
	openAnchorsMarker   = `/* open anchors */`
	closedAnchorsMarker = `/* closed anchors */`
)

// openAnchoredMarksQuery is the statement openAnchoredMarks runs over target's table: every row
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

// closedAnchoredMarksQuery is the one statement closedAnchoredMarks runs for both tables: every
// row anchored on the document bound to $1 that is no longer open, with the rows this
// transaction closes ($2, uuid[]) and without the rows it reopens ($3), each branch on its
// table's anchor index with the mark type the open read answers with, so one walk can look for
// a closed row's mark as it looks for an open one's.
//
// A pending state decides the row: a transaction that resolves a comment or an ask registers it
// closed before the writes that follow it refresh (RegisterPendingAnchor), and the table holds
// neither that write nor a reopen's until the transaction commits.
func closedAnchoredMarksQuery() string {
	return fmt.Sprintf(`
			select `+closedAnchorsMarker+` 'comments' as source, id::text, anchor, %s
			from comments
			where %s and (resolved or id = any($2::uuid[])) and not id = any($3::uuid[])
			union all
			select 'asks', id::text, anchor, %s
			from asks
			where %s and (state <> 'open' or id = any($2::uuid[])) and not id = any($3::uuid[])
			order by 1, 2
		`, commentMarkType("comments"), commentsAnchorTarget.anchoredOn(),
		commentMarkType("asks"), asksAnchorTarget.anchoredOn())
}

// openAnchoredMarks lists artifactID's open anchors - the open anchored asks, then the unresolved
// anchored comments, each by creation time and id, so a refresh announces its rows, and an upload
// re-anchors them, in the same order every time it runs over the same rows - as the transaction
// sees them: the rows tx holds, with the anchored rows the transaction has queued writes of
// and registered (RegisterPendingAnchor) merged in as they will stand. A stored row so registered
// is read as registered, in its place, or left out once closed; a registered row the table does
// not list follows the stored rows of its table, in the order it was registered. The reads of the
// tables (anchorTargets) go out in one batch, one round trip, and none depends on another; their
// results are read in order, and the first that fails is the error answered.
func (s *Service) openAnchoredMarks(ctx context.Context, tx pgx.Tx, artifactID string) ([]anchoredMark, error) {
	pending := pendingAnchorsOf(ctx, artifactID)
	tables := make([][]anchoredMark, len(anchorTargets))
	b := &pgx.Batch{}
	for index, target := range anchorTargets {
		b.Queue(openAnchoredMarksQuery(target), artifactID).Query(func(rows pgx.Rows) error {
			for rows.Next() {
				var mark anchoredMark
				var encoded []byte
				if err := rows.Scan(&mark.id, &encoded, &mark.markType); err != nil {
					return fmt.Errorf("scan %s anchor: %w", target.table, err)
				}
				if err := model.DecodeAnchor(encoded, &mark.anchor); err != nil {
					return fmt.Errorf("decode %s anchor: %w", target.table, err)
				}
				tables[index] = append(tables[index], mark)
			}
			if err := rows.Err(); err != nil {
				return fmt.Errorf("list %s anchors: %w", target.table, err)
			}
			return nil
		})
	}
	if err := tx.SendBatch(ctx, b).Close(); err != nil {
		return nil, err
	}
	var marks []anchoredMark
	for index, target := range anchorTargets {
		listed := make(map[string]struct{}, len(tables[index]))
		for _, mark := range tables[index] {
			listed[mark.id] = struct{}{}
			if row := pendingAnchor(pending, mark.id); row != nil {
				if !row.Open {
					continue
				}
				mark = anchoredMark{id: row.ID, markType: string(row.Kind), anchor: row.Anchor, pending: row}
			}
			marks = append(marks, mark)
		}
		for _, row := range pending {
			if _, stored := listed[row.ID]; stored || !row.Open || anchorTable(string(row.Kind)) != target.table {
				continue
			}
			marks = append(marks, anchoredMark{id: row.ID, markType: string(row.Kind), anchor: row.Anchor, pending: row})
		}
	}
	return marks, nil
}

// closedAnchoredMarks lists artifactID's closed anchored rows as the transaction sees them: the
// rows the one closed read answers with (closedAnchoredMarksQuery), with the rows the
// transaction has queued writes of and registered (RegisterPendingAnchor) read as they will
// stand. A row the transaction closes is read closed whatever its table still says, one it
// reopens is left to the open read, and a registered closed row the table does not list follows
// the listed ones.
func (s *Service) closedAnchoredMarks(ctx context.Context, source store.Queryer, artifactID string) ([]anchoredMark, error) {
	pending := pendingAnchorsOf(ctx, artifactID)
	closing, reopening := []string{}, []string{}
	for _, row := range pending {
		if row.Open {
			reopening = append(reopening, row.ID)
		} else {
			closing = append(closing, row.ID)
		}
	}
	rows, err := source.Query(ctx, closedAnchoredMarksQuery(), artifactID, closing, reopening)
	if err != nil {
		return nil, fmt.Errorf("list closed anchors: %w", err)
	}
	var marks []anchoredMark
	listed := make(map[string]struct{})
	for rows.Next() {
		mark := anchoredMark{closed: true}
		var table string
		var encoded []byte
		if err := rows.Scan(&table, &mark.id, &encoded, &mark.markType); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scan closed anchor: %w", err)
		}
		if err := model.DecodeAnchor(encoded, &mark.anchor); err != nil {
			rows.Close()
			return nil, fmt.Errorf("decode closed %s anchor: %w", table, err)
		}
		listed[mark.id] = struct{}{}
		if row := pendingAnchor(pending, mark.id); row != nil {
			mark = anchoredMark{id: row.ID, markType: string(row.Kind), anchor: row.Anchor, closed: true, pending: row}
		}
		marks = append(marks, mark)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, fmt.Errorf("list closed anchors: %w", err)
	}
	rows.Close()
	for _, row := range pending {
		if _, stored := listed[row.ID]; stored || row.Open {
			continue
		}
		marks = append(marks, anchoredMark{id: row.ID, markType: string(row.Kind), anchor: row.Anchor, closed: true, pending: row})
	}
	return marks, nil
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

// blockOfTheFoundMark is the block id an anchor takes where the refresh found its mark: the block
// its mark lies in, where a read of that block's id reaches that very block. A second holder of
// the id - a peer's split that left one id on both halves until the settlement repairs it -
// reaches another block, so the anchor names none and the clear records the id it held; nor does
// a block that carries no id yet name one. A mark across top-level blocks lies in no block at
// all, and the anchor keeps the id it holds while a block of the tree carries it.
func blockOfTheFoundMark(place pmdoc.RangeBlock, held *string, ids map[string]struct{}) *string {
	switch {
	case place.ID != "":
		if !place.FirstHolder {
			return nil
		}
		id := place.ID
		return &id
	case place.InsideBlock:
		return nil
	default:
		return blockStillStanding(held, ids)
	}
}

// blockStillStanding is the block id an anchor keeps where the tree holds no mark of it: the id
// it names while a block of the tree carries that id, and none where none does, so an orphan
// whose block still stands keeps it and one whose block is gone loses it.
func blockStillStanding(held *string, ids map[string]struct{}) *string {
	if held == nil {
		return held
	}
	return blockKeptWhile(held, *held, ids)
}

// blockKeptWhile is the block id an anchor keeps while a block of the tree carries standing: the
// id the row holds, while a block of the tree carries that id too, and none otherwise. The id the
// anchor keeps and the id that decides are the same where the tree holds no mark of the row, and
// differ where a write of this transaction took the mark out of the tree: the block that held the
// mark then decides, and the row keeps the id it holds while that block stands. Either way a row
// keeps no id that no block carries, which a block written later under that id would take. An
// empty id names no block (pmdoc's storedBlockID), so such a row keeps what it holds either way:
// there is nothing to take off it, and it stays a candidate for the one-time block-id backfill.
func blockKeptWhile(held *string, standing string, ids map[string]struct{}) *string {
	if held == nil || *held == "" {
		return held
	}
	_, carried := ids[*held]
	_, stands := ids[standing]
	if carried && stands {
		return held
	}
	return nil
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
// before: the block the mark lay in, by the rules a refresh gives an anchor whose mark it finds
// (blockOfTheFoundMark), and the empty string where that block carries no id of its own, where a
// block before it holds the same id, or where the mark lay across top-level blocks. It answers
// the map, made where it had none to record in.
//
// A mark already recorded keeps its first record: the operation that took it out of the tree is
// the one that says where it stood, and an operation after it in the same write never held it.
// The record is what a refresh reads for an anchor whose mark this write removed: the row keeps
// the block id it carries while that block stands and a block carries that id, and loses it where
// the write took the block away, whatever block carries that id now (blockKeptWhile).
func recordRemovedMarkBlocks(
	removed map[pmdoc.MarkRef]string,
	before *pmdoc.Node,
	was, now map[pmdoc.MarkRef]struct{},
) (map[pmdoc.MarkRef]string, error) {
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
		removed = make(map[pmdoc.MarkRef]string, len(marks))
	}
	for index, ref := range marks {
		stood := ""
		if blocks[index].FirstHolder {
			stood = blocks[index].ID
		}
		removed[ref] = stood
	}
	return removed, nil
}

// removedMarkBlocks is where each anchored mark a write of this transaction took out of
// artifactID's live tree stood when it was removed (liveWrite.removedMarkBlocks).
func removedMarkBlocks(ctx context.Context, artifactID string) map[pmdoc.MarkRef]string {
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

// refreshAnchors updates each anchored row of the document from the mark it names in tree. An
// open anchor takes the quote, the orphaned flag and the block of the mark the refresh finds; a
// closed one - a resolved comment, an ask no longer open - takes its mark's block alone, its
// quote and orphaned flag staying as they are. Each persisted change appends the affected row's
// own full refresh event in this transaction; callers publish the collected committed events
// afterward.
//
// A row's block is the block its mark lies in, as the anchor's create sets it: the id
// BlockIDsForRanges gives for the mark's range, where a read of that id reaches that very block.
// Where the mark's block carries no id yet, or another block before it holds the same id - a
// peer's new paragraph, a peer's split, each until the settlement stamps or repairs it - the
// refresh takes the row's block id off and records the clear, and the settlement's refresh
// writes the id that stamp or repair leaves. Where the mark lies across top-level blocks, which
// no block holds, and where the refresh finds no mark at all, the row keeps its block id while a
// block of the tree carries it and loses it, with the clear's record, where none does. A write of
// this transaction that took the mark out of the tree decides also by where the mark stood when it
// did (liveWrite.removedMarkBlocks): the row keeps its id only while that block stands too, since
// a peer's split can have left the id on a block the mark had already left.
//
// The clear writes the id it took off under the row's own anchor key cleared_block_id, which the
// one-time block-id backfill and the reads at a cut take and no answer serves, and the row's
// refresh event carries it.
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
// write of is not in the table at all: it comes from the ledger (openAnchoredMarks,
// closedAnchoredMarks, PendingAnchor), and its event is built from what the registration prepared
// rather than read back. Where the step is queued, the ledger records each refreshed anchor
// (RegisterPendingAnchor), so a later refresh in the same transaction, and the route that writes
// the row's state event, read the anchor this one leaves.
func (s *Service) refreshAnchors(ctx context.Context, tx pgx.Tx, artifactID string, tree *pmdoc.Node, actor model.Actor) error {
	anchors, err := s.openAnchoredMarks(ctx, tx, artifactID)
	if err != nil {
		return err
	}
	closed, err := s.closedAnchoredMarks(ctx, tx, artifactID)
	if err != nil {
		return err
	}
	anchors = append(anchors, closed...)
	skippedRow, skipping := ctx.Value(skippedAnchorRefreshKey{}).(skippedAnchorRow)
	skipped := func(mark anchoredMark) bool {
		return skipping && mark.id == skippedRow.id && anchorTable(mark.markType) == skippedRow.table
	}
	// One walk finds every anchor's mark and a second gives each found mark its block: a walk per
	// row would make each write quadratic in a document carrying many anchors. Rows sharing a key
	// look the same result up, each refreshed in turn.
	keys := make([]pmdoc.MarkRef, 0, len(anchors))
	for _, mark := range anchors {
		if !skipped(mark) {
			keys = append(keys, mark.markRef())
		}
	}
	found := pmdoc.FindMarks(tree, keys)
	ranges := make([]pmdoc.Range, 0, len(found))
	placed := make(map[pmdoc.MarkRef]int, len(found))
	for _, key := range keys {
		hit, ok := found[key]
		if _, done := placed[key]; !ok || done {
			continue
		}
		placed[key] = len(ranges)
		ranges = append(ranges, hit.Range)
	}
	// The same walk gives the block ids the tree holds, which is where a row whose mark is gone
	// is asked whether its block still stands.
	blocks, held, err := pmdoc.BlockIDsForRanges(tree, ranges)
	if err != nil {
		return fmt.Errorf("read the blocks of the anchored marks of %s: %w", artifactID, err)
	}
	removed := removedMarkBlocks(ctx, artifactID)
	var changed []changedAnchor
	for _, mark := range anchors {
		if skipped(mark) {
			continue
		}
		refreshed := mark.anchor
		if hit, ok := found[mark.markRef()]; ok {
			if !mark.closed {
				refreshed.Quote, refreshed.Orphaned = anchorQuote(hit.Quote), false
			}
			refreshed.BlockID = blockOfTheFoundMark(blocks[placed[mark.markRef()]], mark.anchor.BlockID, held)
		} else {
			if !mark.closed {
				refreshed.Orphaned = true
			}
			if stood, byThisWrite := removed[mark.markRef()]; byThisWrite {
				// A write of this transaction took the mark out of the tree, so the block that
				// held the mark when it did decides beside the id the row carries, which a peer's
				// unsettled split can have left on a block the mark had already left.
				refreshed.BlockID = blockKeptWhile(mark.anchor.BlockID, stood, held)
			} else {
				refreshed.BlockID = blockStillStanding(mark.anchor.BlockID, held)
			}
		}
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
		if payload.Comment.Anchor != nil {
			refreshedAnchor := anchor.refreshed
			payload.Comment.Anchor = &refreshedAnchor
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
