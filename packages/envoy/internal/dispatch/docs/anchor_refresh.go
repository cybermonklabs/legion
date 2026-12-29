package docs

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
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
	closed   bool
	pending  *PendingAnchor
}

func (m anchoredMark) markRef() pmdoc.MarkRef {
	return pmdoc.MarkRef{Type: m.markType, ID: m.anchor.MarkID}
}

type anchorRowKey struct{ table, id string }

func (m anchoredMark) rowKey() anchorRowKey {
	return anchorRowKey{table: anchorTable(m.markType), id: m.id}
}

func openAnchoredMarksQuery(target anchorTarget) string {
	return fmt.Sprintf(`
			select id::text, anchor, %s
			from %s
			where %s and %s
			order by created_at, id
		`, commentMarkType(target.table), target.table, target.anchoredOn(), target.open)
}

var (
	closedAnchoredRowsQuery = anchorTablesUnion(func(target anchorTarget) string {
		return fmt.Sprintf(`%s and (not (%s) or id = any($2::uuid[])) and not id = any($3::uuid[])`, namingABlock, target.open)
	})
	clearedClosedRowsQuery = anchorTablesUnion(func(target anchorTarget) string {
		return fmt.Sprintf(`%s and not (%s) and anchor->>'block_id' is null and anchor ? 'cleared_block_id'
					and anchor->>'mark_id' = any($2::text[])`, target.anchoredOn(), target.open)
	})
)

func anchorTablesUnion(where func(anchorTarget) string) string {
	branches := make([]string, len(anchorTargets))
	for index, target := range anchorTargets {
		branches[index] = fmt.Sprintf(`
				select %d as branch, id, created_at, anchor, %s as mark_type
				from %s
				where %s`, index, commentMarkType(target.table), target.table, where(target))
	}
	return `
			select listed.id::text, listed.anchor, listed.mark_type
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

func (s *Service) anchoredMarks(ctx context.Context, tx pgx.Tx, artifactID string, surviving []string) (open, closed []anchoredMark, err error) {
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
	var closedRows, clearedRows []anchoredMark
	b := &pgx.Batch{}
	queueOpenAnchoredMarks(b, artifactID, openRows)
	b.Queue(closedAnchoredRowsQuery, artifactID, closing, reopening).Query(scanAnchoredRows("closed", true, &closedRows))
	if len(surviving) > 0 {
		b.Queue(clearedClosedRowsQuery, artifactID, surviving).Query(scanAnchoredRows("unplaced closed", true, &clearedRows))
	}
	if err := tx.SendBatch(ctx, b).Close(); err != nil {
		return nil, nil, err
	}
	open = mergeOpenAnchors(openRows, pending)
	for _, target := range anchorTargets {
		closed = append(closed, mergePendingAnchors(closedRows, pending, target.table, false)...)
	}
	for _, mark := range clearedRows {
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
			if err := rows.Scan(&mark.id, &encoded, &mark.markType); err != nil {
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

type markRecord struct {
	kind markRecordKind
	at   pmdoc.RangeBlock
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

// AnchorRefreshOf is the refresh that took an anchor from before to after, and whether it changed
// the anchor's quote, orphaned flag or block id. It records the block id the refresh cleared, where
// before named a block and after names none, and whether before was orphaned.
func AnchorRefreshOf(before, after model.Anchor) (AnchorRefresh, bool) {
	refresh := AnchorRefresh{Anchor: after, OrphanedBefore: before.Orphaned}
	if held := before.BlockID; held != nil && *held != "" && after.BlockID == nil {
		refresh.ClearedBlockID = *held
	}
	sameBlock := (before.BlockID == nil) == (after.BlockID == nil) && (before.BlockID == nil || *before.BlockID == *after.BlockID)
	return refresh, before.Quote != after.Quote || before.Orphaned != after.Orphaned || !sameBlock
}

// StoredAnchor is an anchor as its row stores it. ClearedBlockID is the block id a refresh cleared
// from it, which a settlement reads to place the row again once the row is closed.
type StoredAnchor struct {
	model.Anchor
	ClearedBlockID string `json:"cleared_block_id,omitempty"`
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
	// (AnchorRefreshOf of the anchor it registered and the one the ledger holds,
	// Ledger.RefreshedAnchor).
	RefreshWritesRow
	// RefreshWritesNothing is for an open row that its transaction stores after its document writes.
	// The refresh moves the anchor the ledger holds for the row (Ledger.RefreshedAnchor) and writes
	// nothing for it: the row's writer stores the row with that anchor and the clear's record
	// (StoredAnchor), and records the refresh after the row's own event (AnchorRefreshOf).
	RefreshWritesNothing
)

// AskAnchorRefreshedEvent is the ask.anchor_refreshed event of a refresh that moved an ask's
// anchor: the ask holding the anchor the refresh left, with the block id the refresh cleared and
// whether the anchor was orphaned before it.
func AskAnchorRefreshedEvent(ask model.Ask, scope string, refresh AnchorRefresh, actor model.Actor) model.Event {
	if ask.Anchor != nil {
		anchor := refresh.Anchor
		ask.Anchor = &anchor
	}
	payload := model.NewAskEventPayload(ask, model.ReferenceChanges{}, scope)
	orphanedBefore := refresh.OrphanedBefore
	payload.ClearedBlockID, payload.OrphanedBefore = refresh.ClearedBlockID, &orphanedBefore
	return model.Event{
		IssueKey: ask.IssueKey, ArtifactID: ask.ArtifactID,
		Type: "ask.anchor_refreshed", Actor: actor, Payload: payload,
	}
}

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

func anchorMarkIDs(tree *pmdoc.Node) []string {
	var ids []string
	for _, mark := range pmdoc.ListMarks(tree) {
		if _, anchors := anchorKinds[mark.Type]; anchors {
			ids = append(ids, mark.ID)
		}
	}
	return ids
}

type changedAnchor struct {
	mark    anchoredMark
	refresh AnchorRefresh
	comment bool
	writes  RefreshWrites
	build   func(AnchorRefresh) (model.Event, error)
}

type refreshedAnchors struct {
	table    string
	ids      []string
	quotes   []string
	orphaned []bool
	blocks   []*string
	cleared  []*string
}

func (s *Service) refreshAnchors(ctx context.Context, tx pgx.Tx, artifactID string, tree *pmdoc.Node, actor model.Actor, decided string) error {
	return s.refreshAnchorsOf(ctx, tx, artifactID, tree, actor, decided, false)
}

func (s *Service) refreshSettledAnchors(ctx context.Context, tx pgx.Tx, artifactID string, tree *pmdoc.Node, actor model.Actor) error {
	return s.refreshAnchorsOf(ctx, tx, artifactID, tree, actor, "", true)
}

func (s *Service) refreshAnchorsOf(ctx context.Context, tx pgx.Tx, artifactID string, tree *pmdoc.Node, actor model.Actor, decided string, settled bool) error {
	var surviving []string
	if settled {
		surviving = anchorMarkIDs(tree)
	}
	open, closed, err := s.anchoredMarks(ctx, tx, artifactID, surviving)
	if err != nil {
		return err
	}
	anchors := slices.DeleteFunc(append(open, closed...), func(mark anchoredMark) bool {
		return mark.id == decided && anchorTable(mark.markType) == "comments"
	})
	var found map[pmdoc.MarkRef]pmdoc.MarkFound
	var blocks []pmdoc.RangeBlock
	var placed map[pmdoc.MarkRef]int
	var ids map[string]struct{}
	if len(anchors) > 0 {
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
	live := joinedLiveWrite(ctx, artifactID)
	var changed []changedAnchor
	for _, mark := range anchors {
		refreshed := mark.anchor
		hit, ok := found[mark.markRef()]
		var record markRecord
		if live != nil {
			record, _ = live.markRecordOf(mark)
		}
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
		refresh, moved := AnchorRefreshOf(mark.anchor, refreshed)
		if !moved {
			continue
		}
		changed = append(changed, changedAnchor{mark: mark, refresh: refresh, comment: anchorTable(mark.markType) == "comments"})
	}
	if s.afterAnchorRefresh != nil {
		s.afterAnchorRefresh(artifactID, len(changed))
	}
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
			if row.Event != nil {
				if anchor.build, err = row.Event(ctx, tx); err != nil {
					return err
				}
			}
		case RefreshWritesRow, RefreshWritesNothing:
		default:
			return fmt.Errorf("refresh the anchor of %s: unknown refresh write mode %d", row.ID, row.Writes)
		}
		if ledger != nil {
			ledger.RegisterPendingAnchor(row)
		}
		if row.Writes != RefreshWritesNothing {
			anchor.writes = row.Writes
			written = append(written, anchor)
		}
	}
	if len(written) == 0 {
		return nil
	}
	changedAsks, changedComments := refreshedAnchors{table: "asks"}, refreshedAnchors{table: "comments"}
	var storedAskIDs, storedCommentIDs []string
	for _, anchor := range written {
		into := &changedAsks
		stored := &storedAskIDs
		if anchor.comment {
			into, stored = &changedComments, &storedCommentIDs
		}
		into.ids = append(into.ids, anchor.mark.id)
		into.quotes = append(into.quotes, anchor.refresh.Anchor.Quote)
		into.orphaned = append(into.orphaned, anchor.refresh.Anchor.Orphaned)
		into.blocks = append(into.blocks, anchor.refresh.Anchor.BlockID)
		var cleared *string
		if anchor.refresh.ClearedBlockID != "" {
			cleared = &anchor.refresh.ClearedBlockID
		}
		into.cleared = append(into.cleared, cleared)
		if anchor.writes == RefreshWritesRowAndEvent && anchor.build == nil {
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
	sink := eventSink(ctx)
	return write(ctx, tx, func(b *store.WriteBatch) error {
		for _, update := range []refreshedAnchors{changedAsks, changedComments} {
			if len(update.ids) == 0 {
				continue
			}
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
		var refreshed []model.Event
		queue := func() error {
			if err := s.events.OwnerAppends(b).QueueRun(refreshed, sink); err != nil {
				return fmt.Errorf("append anchor refresh event: %w", err)
			}
			return nil
		}
		for _, anchor := range written {
			if anchor.writes != RefreshWritesRowAndEvent {
				continue
			}
			event, err := anchor.event(asks, scopes, comments, actor)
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

func (anchor changedAnchor) event(
	asks map[string]model.Ask,
	scopes map[string]string,
	comments map[string]model.CommentEventPayload,
	actor model.Actor,
) (model.Event, error) {
	if anchor.build != nil {
		return anchor.build(anchor.refresh)
	}
	if !anchor.comment {
		ask := asks[anchor.mark.id]
		return AskAnchorRefreshedEvent(ask, scopes[ask.ID], anchor.refresh, actor), nil
	}
	payload := comments[anchor.mark.id]
	if payload.Anchor != nil {
		refreshedAnchor := anchor.refresh.Anchor
		payload.Anchor = &refreshedAnchor
	}
	orphanedBefore := anchor.refresh.OrphanedBefore
	payload.ClearedBlockID, payload.OrphanedBefore = anchor.refresh.ClearedBlockID, &orphanedBefore
	return model.Event{
		IssueKey: payload.IssueKey, ArtifactID: payload.ArtifactID,
		Type: "comment.anchor_refreshed", Actor: actor, Payload: payload,
	}, nil
}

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
