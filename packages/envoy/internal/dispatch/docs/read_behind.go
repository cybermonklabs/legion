package docs

import (
	"context"
	"fmt"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The rows at or before the version it starts from are those that still hold an edit waiting for a
// missing one: a copy of the room leaves such an edit out (crdt.ApplyView.Clone). A document with no
// such edit costs one probe of doc_guarded_ranges. It sends no row where the history starts after
// the version it starts from, since that reader loads the whole document on another pool.
const rowsBehindStatement = catchUpBounds + `,
	guards as (
		select retained.version, jsonb_agg(array[g.client, g.clock, g.length]) as markers
		from doc_guarded_ranges g
		cross join lateral (
			select version from doc_updates
			where artifact_id = g.artifact_id and version >= g.version
			order by version limit 1
		) retained
		where g.artifact_id = (select $1::uuid)
		group by retained.version
	),
	wanted as (
		select version, update from doc_updates
		where artifact_id = (select $1::uuid) and version > (select $2::bigint)
		union all
		select stored.version, stored.update
		from guards join doc_updates stored on stored.artifact_id = (select $1::uuid) and stored.version = guards.version
		where guards.version <= (select $2::bigint)
	)
	select bounds.low, bounds.high, wanted.version, wanted.update, guards.markers, bounds.generation
	from bounds
	left join wanted on wanted.version <= bounds.high and ((select $2::bigint) = 0 or bounds.low <= (select $2::bigint))
	left join guards on guards.version = wanted.version
	order by wanted.version`

func readBehind(ctx context.Context, q store.Queryer, room string, from int64) (bounds storedBounds, rows []storedRow, err error) {
	return queryCatchUp(ctx, q, rowsBehindStatement, room, from, func(row *storedRow) any { return &row.markers })
}

// treeBehindHead reads the document at the stored head for an open room that stands behind it. The
// room itself is left to the catch-up lane, so the read neither waits for the lane nor sends a peer
// anything.
func (s *Service) treeBehindHead(ctx context.Context, room string, live *crdt.Doc) (*pmdoc.Node, error) {
	tree, whole, err := s.treeOfRoomAndRows(ctx, room, live)
	if err != nil || !whole {
		return tree, err
	}
	unstored, err := s.unstoredShare(room, live)
	if err != nil {
		return nil, err
	}
	return s.storedWithUpdates(ctx, room, unstored)
}

// treeOfRoomAndRows answers whole where only a load of the whole document can tell what the store
// holds. Its slot is taken before the rows are fetched, so it bounds the rows in memory as well as
// the decodes, and given back before that load, which can wait on the rooms pool.
func (s *Service) treeOfRoomAndRows(ctx context.Context, room string, live *crdt.Doc) (tree *pmdoc.Node, whole bool, err error) {
	select {
	case s.readsBehind <- struct{}{}:
		defer func() { <-s.readsBehind }()
	case <-ctx.Done():
		return nil, false, ctx.Err()
	}
	cursor := s.cursorOf(live)
	from := cursor.heldInDocument()
	if s.beforeRowsBehindRead != nil {
		s.beforeRowsBehindRead(room)
	}
	checks, err := s.store.Pool.DocumentChecks()
	if err != nil {
		return nil, false, fmt.Errorf("%w: %w", ErrServiceUnavailable, err)
	}
	bounds, rows, err := readBehind(ctx, checks, room, from)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, false, ctxErr
		}
		return nil, false, fmt.Errorf("%w: %w", ErrServiceUnavailable, err)
	}
	if storedHistoryReplaced(roomStand{through: from, generation: cursor.historyGeneration()}, bounds) {
		return nil, true, nil
	}
	if s.beforeRowsBehindDecode != nil {
		s.beforeRowsBehindDecode(room)
	}
	doc, err := copyWithRows(live, rows)
	// The room can take a version, or drop a refused edit, up to the moment it is copied, so its
	// cursor is judged after the copy. A room that held nothing when the rows were fetched can by
	// then hold text of a history that a rebuild replaced, and the generation does not tell where a
	// server of the release before it made the rebuild.
	if err != nil || cursor.droppedRefusal() || (from == 0 && cursor.countsBelow(bounds.low)) {
		return nil, true, nil
	}
	tree, err = treeOf(doc)
	return tree, false, err
}

func copyWithRows(live *crdt.Doc, rows []storedRow) (*crdt.Doc, error) {
	kept, guarded, err := cutStoredRows(rows)
	if err != nil {
		return nil, err
	}
	var doc *crdt.Doc
	live.View(func(view *crdt.ApplyView) {
		doc = view.Clone(documentCopyOptions(maxUpdateItems)...)
	})
	if len(kept) > 0 {
		if err := crdt.ApplyUpdateV1(doc, kept, nil); err != nil {
			return nil, fmt.Errorf("apply stored updates to a copy of a room: %w", err)
		}
	}
	if err := restoreGuardedScratch(doc, guarded); err != nil {
		return nil, fmt.Errorf("judge the guarded part of stored updates on a copy of a room: %w", err)
	}
	return doc, nil
}

// cutStoredRows merges the rows, and apart from them the parts that wait for an edit the document
// lacks, which are applied after every row (crdt.Doc.ApplyGuardedUpdateV1).
func cutStoredRows(rows []storedRow) (kept, guarded []byte, err error) {
	if len(rows) == 0 {
		return nil, nil, nil
	}
	updates := make([][]byte, 0, len(rows))
	var guardedParts [][]byte
	for _, row := range rows {
		update, cut, err := splitGuardedBlob(row.update, row.markers)
		if err != nil {
			return nil, nil, fmt.Errorf("cut the guarded part of stored update %d: %w", row.version, err)
		}
		updates = append(updates, update)
		if len(cut) > 0 {
			guardedParts = append(guardedParts, cut)
		}
	}
	kept, err = mergeUpdates(updates)
	if err == nil && len(guardedParts) > 0 {
		guarded, err = mergeUpdates(guardedParts)
	}
	if err != nil {
		return nil, nil, fmt.Errorf("merge stored updates %d to %d: %w", rows[0].version, rows[len(rows)-1].version, err)
	}
	return kept, guarded, nil
}
