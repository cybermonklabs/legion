package docs

import (
	"context"
	"fmt"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const rowsBehindStatement = catchUpBounds + `,
	guards as (
		select retained.version, jsonb_agg(` + guardedMarkerSQL + `) as markers
		from ` + retainedGuardsSQL + `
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
	select bounds.low, bounds.high, wanted.version, wanted.update, guards.markers, bounds.generation,
	       case when lead(wanted.version) over (order by wanted.version) is null
	            then (select jsonb_agg(` + guardedMarkerSQL + `) from doc_guarded_ranges g where g.artifact_id = (select $1::uuid)) end
	from bounds
	left join wanted on wanted.version <= bounds.high and ((select $2::bigint) = 0 or bounds.low <= (select $2::bigint))
	left join guards on guards.version = wanted.version
	order by wanted.version`

func readBehind(ctx context.Context, q store.Queryer, room string, from int64) (bounds storedBounds, rows []storedRow, err error) {
	var markers []byte
	bounds, rows, err = queryCatchUp(ctx, q, rowsBehindStatement, room, from, func(row *storedRow) any { return &row.markers }, &markers)
	bounds.markers = markers
	return bounds, rows, err
}

func (s *Service) treeBehindHead(ctx context.Context, room string, live *crdt.Doc) (tree *pmdoc.Node, err error) {
	err = whileLoading(ctx, func() error {
		return loadTimedOut(store.Within(ctx, s.log(), coldReadTimeout, "the stored updates that a document's room lacks", func(ctx context.Context) (err error) {
			tree, err = s.treeBehindHeadWithin(ctx, room, live)
			return err
		}))
	})
	return tree, err
}

func (s *Service) treeBehindHeadWithin(ctx context.Context, room string, live *crdt.Doc) (*pmdoc.Node, error) {
	tree, whole, err := s.treeOfRoomAndRows(ctx, room, live)
	if err != nil || !whole {
		return tree, err
	}
	unstored, err := s.unstoredShare(room, live)
	if err != nil {
		return nil, err
	}
	doc, err := s.storedDocument(ctx, room)
	if err != nil {
		return nil, err
	}
	if len(unstored) > 0 {
		lost, err := s.mayHoldLostEdit(ctx, room, live)
		if err != nil {
			return nil, err
		}
		if !lost {
			if err := crdt.ApplyUpdateV1(doc, unstored, nil); err != nil {
				return nil, fmt.Errorf("%w: merge a room's not-yet-stored updates into the stored document: %w", ErrServiceUnavailable, err)
			}
		}
	}
	return treeOf(doc)
}

func (s *Service) mayHoldLostEdit(ctx context.Context, room string, live *crdt.Doc) (bool, error) {
	cursor := s.cursorOf(live)
	if len(s.unstoredSnapshot(room, live)) > 0 || s.instanceOf(live).hasOpenRepair() {
		if err := cursor.resolved(ctx); err != nil {
			return false, err
		}
	}
	return cursor.droppedRefusal() || s.instanceOf(live).deliveryFailure() != nil, nil
}

func (s *Service) treeOfRoomAndRows(ctx context.Context, room string, live *crdt.Doc) (tree *pmdoc.Node, whole bool, err error) {
	defer accesslog.EditOf(ctx).Load()()
	select {
	case s.readsBehind <- struct{}{}:
		defer func() { <-s.readsBehind }()
	case <-ctx.Done():
		return nil, false, ctx.Err()
	}
	cursor := s.cursorOf(live)
	from := cursor.heldInDocument()
	s.serviceSeams.runBeforeBehindCopy(room)
	doc := copyOfRoom(live)
	s.serviceSeams.runBeforeRowsBehindRead(room)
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
	s.serviceSeams.runBeforeRowsBehindDecode(room)
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	if err := addRows(doc, bounds, rows); err != nil {
		s.log().Warn("dispatch: add the newer stored updates to a copy of a document's room; the read loads the whole document",
			"room", room, "from", from, "head", bounds.high, "error", LoggedError(err))
		return nil, true, nil
	}
	lost, err := s.mayHoldLostEdit(ctx, room, live)
	if err != nil {
		return nil, false, err
	}
	if lost || (from == 0 && cursor.countsBelow(bounds.low)) {
		return nil, true, nil
	}
	tree, err = treeOf(doc)
	return tree, false, err
}

func copyOfRoom(live *crdt.Doc) (doc *crdt.Doc) {
	live.View(func(view *crdt.ApplyView) {
		doc = view.Clone(documentCopyOptions(maxUpdateItems)...)
	})
	return doc
}

func addRows(doc *crdt.Doc, bounds storedBounds, rows []storedRow) error {
	cuts, err := markedCuts(bounds.markers)
	if err != nil {
		return err
	}
	kept, guarded, err := cutStoredRows(cuts, rows)
	if err != nil {
		return err
	}
	if len(rows) > 0 {
		if err := crdt.ApplyUpdateV1(doc, kept, nil); err != nil {
			return fmt.Errorf("apply stored updates to a copy of a room: %w", err)
		}
	}
	if err := restoreGuardedScratch(doc, guarded); err != nil {
		return fmt.Errorf("judge the guarded part of stored updates on a copy of a room: %w", err)
	}
	return nil
}
