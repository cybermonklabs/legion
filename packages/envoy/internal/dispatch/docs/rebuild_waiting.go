package docs

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type rebuildWaiting struct {
	read, known                    bool
	edits, items, clients, deletes int
	ids                            crdt.ContentIDs
}

func (w rebuildWaiting) fields() []any {
	fields := []any{"waiting_edits_known", w.known}
	if w.known {
		fields = append(fields, "waiting_edits", w.edits)
	}
	if w.read {
		fields = append(fields, "waiting_items", w.items, "waiting_clients", w.clients, "waiting_delete_ranges", w.deletes)
	}
	return fields
}

func waitingContentIn(doc *crdt.Doc, guarded [][]byte, refused map[crdt.ClientID]uint64) rebuildWaiting {
	stats := doc.PendingStats()
	waiting := rebuildWaiting{read: true, items: stats.Items + stats.Guarded, deletes: stats.DeleteRanges}
	if waiting.items == 0 && waiting.deletes == 0 {
		waiting.known = true
		return waiting
	}
	clocks := doc.StateVector()
	if stats.Items > 0 || stats.DeleteRanges > 0 {
		ids, err := crdt.ContentIDsFromUpdateV1(crdt.EncodeStateAsUpdateV1(doc, clocks))
		if err != nil {
			return rebuildWaiting{}
		}
		waiting.ids = ids
		waiting.ids.Deletes = crdt.ExcludeIDSet(ids.Deletes, crdt.DeleteSetFromDoc(doc))
	}
	if stats.Guarded > 0 {
		for _, update := range guarded {
			ids, err := crdt.ContentIDsFromUpdateV1(update)
			if err != nil {
				return rebuildWaiting{}
			}
			waiting.ids.Inserts = crdt.MergeIDSets(waiting.ids.Inserts, unlandedGuardedIDs(ids.Inserts, clocks, refused))
		}
	}
	if waiting.ids.Inserts != nil {
		waiting.clients = len(waiting.ids.Inserts.Clients())
	}
	return waiting
}

func countStoredWaiting(ctx context.Context, q store.Queryer, room string, head int64, remaining crdt.ContentIDs) (edits int, known bool, err error) {
	rows, err := q.Query(ctx, `
		select version, update from doc_updates where artifact_id = $1 and version <= $2 order by version
	`, room, head)
	if err != nil {
		return 0, false, err
	}
	defer rows.Close()
	for first := true; rows.Next(); first = false {
		var version int64
		var update []byte
		if err := rows.Scan(&version, &update); err != nil {
			return 0, false, err
		}
		ids, err := crdt.ContentIDsFromUpdateV1(update)
		if err != nil {
			continue
		}
		inserts := crdt.IntersectIDSets(remaining.Inserts, ids.Inserts)
		deletes := crdt.IntersectIDSets(remaining.Deletes, ids.Deletes)
		if inserts.IsEmpty() && deletes.IsEmpty() {
			continue
		}
		if first && version > 1 {
			return 0, false, nil
		}
		edits++
		remaining.Inserts = crdt.ExcludeIDSet(remaining.Inserts, ids.Inserts)
		remaining.Deletes = crdt.ExcludeIDSet(remaining.Deletes, ids.Deletes)
		if remaining.Inserts.IsEmpty() && remaining.Deletes.IsEmpty() {
			return edits, true, nil
		}
	}
	return 0, false, rows.Err()
}

func readRebuildWaiting(ctx context.Context, tx pgx.Tx, room string, head int64, waiting rebuildWaiting) rebuildWaiting {
	if !waiting.read || waiting.known {
		return waiting
	}
	remaining := waiting.ids
	waiting.ids = crdt.ContentIDs{}
	read, err := tx.Begin(ctx)
	if err != nil {
		return waiting
	}
	defer read.Rollback(context.Background())
	edits, known, err := countStoredWaiting(ctx, read, room, head, remaining)
	if err == nil {
		err = read.Commit(ctx)
	}
	if err == nil && known {
		waiting.known, waiting.edits = true, edits
	}
	return waiting
}

func readCapRebuildWaiting(ctx context.Context, tx pgx.Tx, room string, head int64, doc *crdt.Doc, rebuilt bool) rebuildWaiting {
	if !rebuilt && !guardedEditsLanded(ctx, tx, room, head, doc.StateVector()) {
		return rebuildWaiting{}
	}
	return readRebuildWaiting(ctx, tx, room, head, waitingContentIn(doc, nil, nil))
}

func guardedEditsLanded(ctx context.Context, tx pgx.Tx, room string, head int64, clocks crdt.StateVector) bool {
	read, err := tx.Begin(ctx)
	if err != nil {
		return false
	}
	defer read.Rollback(context.Background())
	cuts, err := readGuardedCuts(ctx, read, room, head)
	if err != nil {
		return false
	}
	for _, ranges := range cuts.rows {
		for client, spans := range ranges {
			for _, span := range spans {
				if span.Clock+span.Len > clocks[client] {
					return false
				}
			}
		}
	}
	return read.Commit(ctx) == nil
}
