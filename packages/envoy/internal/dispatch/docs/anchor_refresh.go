package docs

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type anchoredMark struct {
	id       string
	markType string
	anchor   model.Anchor
	closed   bool
	unplaced bool
	decided  bool
	pending  *PendingAnchor
}

func (m anchoredMark) markRef() pmdoc.MarkRef {
	return pmdoc.MarkRef{Type: m.markType, ID: m.anchor.MarkID}
}

type anchorRowKey struct{ table, id string }

func (m anchoredMark) rowKey() anchorRowKey {
	return anchorRowKey{table: anchorTable(m.markType), id: m.id}
}

func (m anchoredMark) isComment(id string) bool {
	return m.id == id && anchorTable(m.markType) == "comments"
}

func openAnchoredMarksQuery(target anchorTarget) string {
	return fmt.Sprintf(`
			select id::text, anchor, %s
			from %s
			where %s and %s
			order by created_at, id
		`, commentMarkType(target.table), target.from, target.anchoredOn(), target.open)
}

var (
	closedAnchoredRowsQuery = anchorTablesUnion(func(target anchorTarget) string {
		return fmt.Sprintf(`%s and (not (%s) or id = any($2::uuid[])) and not id = any($3::uuid[])`, namingABlock, target.open)
	})
	clearedClosedRowsQuery = anchorTablesUnion(func(target anchorTarget) string {
		return fmt.Sprintf(`%s and not (%s) and anchor->>'block_id' is null and anchor ? 'cleared_block_id'
					and anchor->>'mark_id' = any($2::text[]) and %s`, target.anchoredOn(), target.open, target.follows)
	})
	unplacedClosedRowsQuery = anchorTablesUnion(func(target anchorTarget) string {
		return fmt.Sprintf(`%s and not (%s) and anchor->>'block_id' is null and not anchor ? 'cleared_block_id'
					and (anchor->>'mark_id' = any($2::text[]) or (anchor->>'orphaned')::boolean and anchor->>'mark_id' = any($3::text[])) and %s`, target.anchoredOn(), target.open, target.follows)
	})
)

func anchorTablesUnion(where func(anchorTarget) string) string {
	branches := make([]string, len(anchorTargets))
	for index, target := range anchorTargets {
		branches[index] = fmt.Sprintf(`
				select %d as branch, id, created_at, anchor, %s as mark_type, not (%s) as decided
				from %s
				where %s`, index, commentMarkType(target.table), target.follows, target.from, where(target))
	}
	return `
			select listed.id::text, listed.anchor, listed.mark_type, listed.decided
			from (` + strings.Join(branches, `
				union all`) + `
			) as listed
			order by listed.branch, listed.created_at, listed.id
		`
}

func (s *Service) openAnchoredMarks(ctx context.Context, tx pgx.Tx, artifactID string) ([]anchoredMark, error) {
	listed := make([][]anchoredMark, len(anchorTargets))
	b := &pgx.Batch{}
	queueOpenAnchoredMarks(b, artifactID, listed)
	if err := tx.SendBatch(ctx, b).Close(); err != nil {
		return nil, err
	}
	return mergeOpenAnchors(listed, pendingAnchorsOf(ctx, artifactID)), nil
}

func queueOpenAnchoredMarks(b *pgx.Batch, artifactID string, into [][]anchoredMark) {
	for index, target := range anchorTargets {
		b.Queue(openAnchoredMarksQuery(target), artifactID).Query(scanAnchoredRows(target.table, false, &into[index]))
	}
}

func mergeOpenAnchors(listed [][]anchoredMark, pending []*PendingAnchor) []anchoredMark {
	var open []anchoredMark
	for index, target := range anchorTargets {
		open = append(open, mergePendingAnchors(listed[index], pending, target.table, true)...)
	}
	return open
}

type batchSender interface {
	SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults
}

func (s *Service) anchoredMarks(ctx context.Context, tx batchSender, artifactID string, cleared, unplaced []string) (open, closed []anchoredMark, err error) {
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
	var closedRows, clearedRows, unplacedRows []anchoredMark
	b := &pgx.Batch{}
	queueOpenAnchoredMarks(b, artifactID, openRows)
	b.Queue(closedAnchoredRowsQuery, artifactID, closing, reopening).Query(scanAnchoredRows("closed", true, &closedRows))
	if len(cleared) > 0 {
		b.Queue(clearedClosedRowsQuery, artifactID, cleared).Query(scanAnchoredRows("cleared closed", true, &clearedRows))
		b.Queue(unplacedClosedRowsQuery, artifactID, unplaced, cleared).Query(scanAnchoredRows("unplaced closed", true, &unplacedRows))
	}
	if err := tx.SendBatch(ctx, b).Close(); err != nil {
		return nil, nil, err
	}
	open = mergeOpenAnchors(openRows, pending)
	for _, target := range anchorTargets {
		closed = append(closed, mergePendingAnchors(closedRows, pending, target.table, false)...)
	}
	for index := range unplacedRows {
		unplacedRows[index].unplaced = true
	}
	for _, mark := range slices.Concat(clearedRows, unplacedRows) {
		if pendingAnchor(pending, mark.id) == nil {
			closed = append(closed, mark)
		}
	}
	return open, closed, nil
}

func scanAnchoredRows(what string, closed bool, into *[]anchoredMark) func(pgx.Rows) error {
	return func(rows pgx.Rows) error {
		for rows.Next() {
			mark := anchoredMark{closed: closed}
			var encoded []byte
			columns := []any{&mark.id, &encoded, &mark.markType}
			if closed {
				columns = append(columns, &mark.decided)
			}
			if err := rows.Scan(columns...); err != nil {
				return fmt.Errorf("scan %s anchor: %w", what, err)
			}
			if err := model.DecodeAnchor(encoded, &mark.anchor); err != nil {
				return fmt.Errorf("decode %s anchor: %w", what, err)
			}
			*into = append(*into, mark)
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("list %s anchors: %w", what, err)
		}
		return nil
	}
}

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
		if anchorTable(mark.markType) != table {
			continue
		}
		stored[mark.id] = struct{}{}
		if row := pendingAnchor(pending, mark.id); row != nil {
			decided, kept := mark.decided, false
			if mark, kept = read(row); !kept {
				continue
			}
			mark.decided = decided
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

type markRecord struct {
	kind  markRecordKind
	at    pmdoc.RangeBlock
	quote string
}

type markRecordKind uint8

const (
	markUnknown markRecordKind = iota
	markFound
	markRemoved
	markKeptByUpload
	markLostByUpload
)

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

// RefreshWrites is what a refresh that moves a pending anchor writes for the anchor's row. A
// refresh that moves a pending anchor holding any other value than the three below fails.
type RefreshWrites uint8

const (
	// RefreshWritesRowAndEvent updates the row's anchor and appends its refresh event: the one the
	// pending anchor's Event builds, or without Event one read from the stored row.
	RefreshWritesRowAndEvent RefreshWrites = iota
	// RefreshWritesRow is for a row whose insert its transaction queues before its document writes
	// and whose own event it appends after them. The refresh updates the row's anchor and the clear's
	// record and appends no event: the row's writer appends the refresh after its own event
	// (model.AnchorRefreshOf of the anchor it registered and the one the ledger holds,
	// Ledger.RefreshedAnchor). Every row is written this way where a refresh changes nothing but the
	// record of torn words, and a closed row where nothing but its orphaned flag goes on: no event
	// tells either.
	RefreshWritesRow
	// RefreshWritesNothing is for an ask that its transaction opens after its document writes. The
	// refresh moves the anchor the ledger holds for the ask (Ledger.RefreshedAnchor) and writes
	// nothing for it: asks.Open stores the ask with that anchor and the clear's record, and hands out
	// the refresh's event after the ask's own. SnapshotVersion moves it where it writes no version too.
	RefreshWritesNothing
)

func anchoredMarkSplits(tree *pmdoc.Node) map[pmdoc.MarkRef]bool {
	marks := pmdoc.ListMarks(tree)
	if len(marks) == 0 {
		return nil
	}
	splits := make(map[pmdoc.MarkRef]bool, len(marks))
	for _, mark := range marks {
		splits[mark.MarkRef] = mark.Split
	}
	return splits
}

func recordRemovedMarkBlocks(
	removed map[pmdoc.MarkRef]markRecord,
	before *pmdoc.Node,
	was, now map[pmdoc.MarkRef]bool,
) (map[pmdoc.MarkRef]markRecord, error) {
	if removed == nil {
		removed = make(map[pmdoc.MarkRef]markRecord)
	}
	var gone []pmdoc.MarkRef
	for ref, split := range was {
		if _, recorded := removed[ref]; recorded {
			continue
		}
		if split {
			removed[ref] = markRecord{kind: markUnknown}
			continue
		}
		if _, stands := now[ref]; !stands {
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
	for index, ref := range marks {
		removed[ref] = markRecord{kind: markRemoved, at: blocks[index], quote: anchorQuote(found[ref].Quote)}
	}
	return removed, nil
}

func anchorMarkIDs(tree *pmdoc.Node) []string {
	var ids []string
	for _, mark := range pmdoc.ListMarks(tree) {
		if _, anchors := anchorKinds[mark.Type]; anchors && storableID(mark.ID) {
			ids = append(ids, mark.ID)
		}
	}
	return ids
}

type anchorPlace struct {
	marked, found          bool
	textStands             bool
	blockStays, quoteStays bool
	quote, tornParts       string
	at                     pmdoc.RangeBlock
}

func placesOfAnchors(tree *pmdoc.Node, marks []anchoredMark, settled *settledPlaces) ([]anchorPlace, map[string]struct{}, error) {
	if len(marks) == 0 {
		return nil, nil, nil
	}
	rows := make([]pmdoc.PlaceRow, len(marks))
	for index, mark := range marks {
		rows[index] = placeRowOf(mark, settled.blockToFindBy(mark))
	}
	finder := pmdoc.NewPlaceFinder(pmdoc.NewQuoteFinder(tree), rows)
	places := make([]anchorPlace, len(marks))
	var ranges []pmdoc.Range
	var at []int
	for index, row := range rows {
		if _, marked := finder.Marked(row.Mark); !marked || marks[index].decided {
			if marks[index].closed && !marks[index].decided && !marks[index].anchor.Orphaned {
				stands, err := finder.HoldsQuote(row)
				if err != nil {
					return nil, nil, documentSchemaError(err)
				}
				places[index].textStands = stands
			}
			continue
		}
		places[index].marked = true
		place, found, err := finder.Find(row)
		if err != nil {
			return nil, nil, documentSchemaError(err)
		}
		if found {
			places[index].found, places[index].quote = true, anchorQuote(place.Quote)
			places[index].blockStays, places[index].quoteStays = len(place.Beside) > 0, place.Stays
			places[index].tornParts = place.TornParts
			ranges, at = append(ranges, place.Range), append(at, index)
		}
	}
	blocks, ids, err := pmdoc.BlockIDsForRanges(tree, ranges)
	if err != nil {
		return nil, nil, err
	}
	for index, block := range blocks {
		places[at[index]].at = block
	}
	return places, ids, nil
}

type changedAnchor struct {
	mark    anchoredMark
	refresh model.AnchorRefresh
	comment bool
	quiet   bool
	writes  RefreshWrites
	build   func(model.AnchorRefresh) (model.Event, error)
	ask     *asks.Event
}

type anchorRefreshing struct {
	decidedComment string
	settled        *settledPlaces
	quoteStays     bool
	decidedAlone   bool
}

func (s *Service) endWithoutVersion(ctx context.Context, tx pgx.Tx, artifactID string, tree *pmdoc.Node, actor model.Actor, settled *settledPlaces) error {
	if err := oweDocumentWindows(ctx, tx, artifactID); err != nil {
		return err
	}
	return s.refreshAnchorsOf(ctx, tx, artifactID, tree, actor, anchorRefreshing{settled: settled, quoteStays: settled != nil})
}

func (s *Service) refreshAnchorsOf(ctx context.Context, tx pgx.Tx, artifactID string, tree *pmdoc.Node, actor model.Actor, refreshing anchorRefreshing) error {
	var cleared, unplaced []string
	if refreshing.settled != nil {
		unplaced = refreshing.settled.blockless
		cleared = append(anchorMarkIDs(tree), unplaced...)
	}
	open, closed, err := s.anchoredMarks(ctx, tx, artifactID, cleared, unplaced)
	if err != nil {
		return err
	}
	anchors := slices.DeleteFunc(append(open, closed...), func(mark anchoredMark) bool {
		return mark.isComment(refreshing.decidedComment) || refreshing.decidedAlone && !refreshing.settled.decides(mark)
	})
	changed, err := movedAnchors(ctx, artifactID, tree, anchors, refreshing)
	if err != nil {
		return err
	}
	s.serviceSeams.runAfterAnchorRefresh(artifactID, len(changed))
	ledger := queueFor(ctx, tx)
	written := make([]changedAnchor, 0, len(changed))
	for _, anchor := range changed {
		row := PendingAnchor{
			ID: anchor.mark.id, Kind: MarkKind(anchor.mark.markType),
			Anchor: anchor.refresh.Anchor, Open: !anchor.mark.closed,
		}
		if pending := anchor.mark.pending; pending != nil {
			row.Writes, row.Event = pending.Writes, pending.Event
		}
		switch row.Writes {
		case RefreshWritesRowAndEvent:
			if row.Event != nil && !anchor.quiet {
				if anchor.build, err = row.Event(ctx, tx); err != nil {
					return err
				}
			}
		case RefreshWritesRow, RefreshWritesNothing:
		default:
			return fmt.Errorf("refresh the anchor of %s: unknown refresh write mode %d", row.ID, row.Writes)
		}
		if ledger != nil && (anchor.comment || row.Writes == RefreshWritesNothing) {
			ledger.RegisterPendingAnchor(row)
		}
		if row.Writes != RefreshWritesNothing {
			anchor.writes = row.Writes
			if anchor.quiet {
				anchor.writes = RefreshWritesRow
			}
			written = append(written, anchor)
		}
	}
	return s.writeRefreshedAnchors(ctx, tx, artifactID, written, actor)
}

func (s *Service) writeRefreshedAnchors(ctx context.Context, tx pgx.Tx, artifactID string, written []changedAnchor, actor model.Actor) error {
	if len(written) == 0 {
		return nil
	}
	var quotes []asks.RefreshedAnchor
	var commentIDs, commentQuotes, commentTorn, storedCommentIDs []string
	var commentOrphaned []bool
	var commentBlocks, commentCleared []*string
	for _, anchor := range written {
		left := anchor.refresh.Anchor
		if !anchor.comment {
			quotes = append(quotes, asks.RefreshedAnchor{
				ID: anchor.mark.id, Quote: left.Quote, Orphaned: left.Orphaned, BlockID: left.BlockID, TornParts: left.TornParts, Quiet: anchor.quiet,
			})
			continue
		}
		var cleared *string
		if anchor.refresh.ClearedBlockID != "" {
			cleared = &anchor.refresh.ClearedBlockID
		}
		commentIDs, commentQuotes = append(commentIDs, anchor.mark.id), append(commentQuotes, left.Quote)
		commentOrphaned, commentTorn = append(commentOrphaned, left.Orphaned), append(commentTorn, left.TornParts)
		commentBlocks, commentCleared = append(commentBlocks, left.BlockID), append(commentCleared, cleared)
		if anchor.writes == RefreshWritesRowAndEvent && anchor.build == nil {
			storedCommentIDs = append(storedCommentIDs, anchor.mark.id)
		}
	}
	if len(quotes) > 0 {
		unsent, lock, err := lockedAsks(ctx, tx, artifactID)
		if err != nil {
			return err
		}
		handed, err := asks.RefreshAnchors(ctx, unsent, lock, quotes, actor)
		if err != nil {
			return err
		}
		for index := range written {
			if !written[index].comment {
				written[index].ask, handed = handed[0], handed[1:]
			}
		}
	}
	comments, err := loadAnchorRefreshedCommentPayloads(ctx, tx, storedCommentIDs)
	if err != nil {
		return err
	}
	sink := eventSink(ctx)
	return write(ctx, tx, func(b *store.WriteBatch) error {
		if len(commentIDs) > 0 {
			b.Queue("update comments anchor", `
				update comments as target
				set anchor = jsonb_set(
					jsonb_set(
						jsonb_set(
							jsonb_set(target.anchor - 'torn_parts', '{quote}', to_jsonb(refreshed.quote)),
							'{orphaned}', to_jsonb(refreshed.orphaned)),
						'{block_id}', coalesce(to_jsonb(refreshed.block_id), 'null'::jsonb)),
					'{cleared_block_id}',
					coalesce(to_jsonb(refreshed.cleared), target.anchor->'cleared_block_id', 'null'::jsonb),
					refreshed.cleared is not null)
					|| case refreshed.torn when '' then '{}'::jsonb else jsonb_build_object('torn_parts', refreshed.torn::jsonb) end
				from unnest($1::uuid[], $2::text[], $3::boolean[], $4::text[], $5::text[], $6::text[])
					as refreshed(id, quote, orphaned, block_id, cleared, torn)
				where target.id = refreshed.id
			`, commentIDs, commentQuotes, commentOrphaned, commentBlocks, commentCleared, commentTorn)
		}
		var refreshed []model.Event
		queue := func() error {
			if err := s.events.OwnerAppends(b).QueueRun(refreshed, sink); err != nil {
				return fmt.Errorf("append anchor refresh event: %w", err)
			}
			refreshed = nil
			return nil
		}
		for _, anchor := range written {
			if !anchor.comment {
				if anchor.ask == nil {
					continue
				}
				if err := queue(); err != nil {
					return err
				}
				if err := anchor.ask.Append(b, s.events, sink); err != nil {
					return fmt.Errorf("append anchor refresh event: %w", err)
				}
				continue
			}
			if anchor.writes != RefreshWritesRowAndEvent {
				continue
			}
			event, err := anchor.commentEvent(comments, actor)
			if err != nil {
				if queued := queue(); queued != nil {
					return queued
				}
				return err
			}
			refreshed = append(refreshed, event)
		}
		return queue()
	})
}

func movedAnchors(ctx context.Context, artifactID string, tree *pmdoc.Node, anchors []anchoredMark, refreshing anchorRefreshing) ([]changedAnchor, error) {
	found, ids, err := placesOfAnchors(tree, anchors, refreshing.settled)
	if err != nil {
		return nil, fmt.Errorf("find the places of the anchored marks of %s: %w", artifactID, err)
	}
	live := joinedLiveWrite(ctx, artifactID)
	var changed []changedAnchor
	for index, mark := range anchors {
		refreshed := mark.anchor
		place := found[index]
		doubtful := refreshing.settled.leftInDoubt(mark) && !place.found
		var record markRecord
		if live != nil {
			record, _ = live.markRecordOf(mark)
		}
		switch {
		case place.found && !place.blockStays:
			record = markRecord{kind: markFound, at: place.at, quote: place.quote}
		case place.marked || doubtful:
			record = markRecord{kind: markUnknown}
		}
		if !mark.closed && !refreshing.decidedAlone {
			refreshed.Orphaned = doubtful || !place.marked
			if place.found && !refreshing.quoteStays {
				refreshed.TornParts = place.tornParts
				if !place.quoteStays {
					refreshed.Quote = place.quote
				}
			}
		}
		if lostText := !place.marked && !place.textStands && mark.markType != string(MarkSuggestion); mark.closed && (doubtful || lostText || place.found) {
			refreshed.Orphaned = !place.found
		}
		if record.kind == markRemoved && record.quote != mark.anchor.Quote {
			record = markRecord{kind: markUnknown}
		}
		if !mark.unplaced {
			refreshed.BlockID = anchorBlockAfter(record, mark.closed, refreshing.settled.blockNamedBy(mark), ids)
		}
		refresh, moved := model.AnchorRefreshOf(mark.anchor, refreshed)
		if !moved && refreshed.TornParts == mark.anchor.TornParts {
			continue
		}
		orphan := mark.anchor
		orphan.Orphaned = true
		_, movedElse := model.AnchorRefreshOf(orphan, refreshed)
		changed = append(changed, changedAnchor{mark: mark, refresh: refresh, comment: anchorTable(mark.markType) == "comments", quiet: !moved || mark.closed && !movedElse})
	}
	return changed, nil
}

func refreshUnstoredAnchors(ctx context.Context, artifactID string, tree *pmdoc.Node) error {
	if live := joinedLiveWrite(ctx, artifactID); live != nil && live.anchorsTree == tree {
		return nil
	}
	var unstored []anchoredMark
	for _, row := range pendingAnchorsOf(ctx, artifactID) {
		if row.Writes == RefreshWritesNothing {
			unstored = append(unstored, anchoredMark{id: row.ID, markType: string(row.Kind), anchor: row.Anchor, closed: !row.Open, pending: row})
		}
	}
	if len(unstored) == 0 {
		return nil
	}
	moved, err := movedAnchors(ctx, artifactID, tree, unstored, anchorRefreshing{})
	if err != nil {
		return err
	}
	for _, anchor := range moved {
		left := *anchor.mark.pending
		left.Anchor = anchor.refresh.Anchor
		ledgerFrom(ctx).RegisterPendingAnchor(left)
	}
	return nil
}

func (anchor changedAnchor) commentEvent(comments map[string]model.CommentEventPayload, actor model.Actor) (model.Event, error) {
	if anchor.build != nil {
		return anchor.build(anchor.refresh)
	}
	payload := comments[anchor.mark.id]
	if payload.Anchor != nil {
		refreshedAnchor := anchor.refresh.Anchor
		payload.Anchor = &refreshedAnchor
	}
	orphanedBefore := anchor.refresh.OrphanedBefore
	payload.ClearedBlockID, payload.OrphanedBefore = anchor.refresh.ClearedBlockID, &orphanedBefore
	return model.CommentAnchorRefreshed.New(
		model.Event{IssueKey: payload.IssueKey, ArtifactID: payload.ArtifactID}, actor, payload), nil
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
		payload.Body, payload.BodyTruncated = model.EventBody(comments[id].Body)
		payloads[id] = payload
	}
	return payloads, nil
}

type anchorArtifactPlace struct{ name, projectKey, slug string }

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
		comment.ResolvedAt = storedTime(resolvedAt)
		comment.EditedAt = storedTime(editedAt)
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

func storedTime(value *time.Time) *string {
	if value == nil {
		return nil
	}
	return new(value.UTC().Format(time.RFC3339Nano))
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
