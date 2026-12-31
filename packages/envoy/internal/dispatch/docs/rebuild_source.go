package docs

import (
	"cmp"
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

// RebuildSource is what a document's stored updates still give a rebuild: Doc, with every update
// applied in order, or else Refused, which says why there is none. Clients names the clients of
// every stored update that could be read.
type RebuildSource struct {
	Doc     *crdt.Doc
	Refused error
	Clients crdt.StateVector
	waiting rebuildWaiting
}

var errNoStoredText = errors.New("the stored updates hold no document text")

// RebuildSource answers an error only where the rebuild must be refused: the updates could not be
// read, or they hold content that this build does not know. It does not find such content in an edit
// that still waits for an earlier one: the rebuild leaves that edit out, and its log counts it.
func (p *PgVersioned) RebuildSource(ctx context.Context, room string) (RebuildSource, error) {
	source := RebuildSource{Refused: errNoStoredText}
	_, _, err := p.loadStored(ctx, room, passUncutRows, func(ctx context.Context, _ persistence.Version, updates updateSource, cuts *guardedCuts) (err error) {
		source, err = p.rebuildSourceFrom(ctx, room, updates, cuts)
		return err
	})
	if err != nil {
		return RebuildSource{}, err
	}
	return source, nil
}

func (p *PgVersioned) rebuildSourceFrom(ctx context.Context, room string, updates updateSource, cuts *guardedCuts) (RebuildSource, error) {
	source, err := readRebuildSource(ctx, updates, p.maxPendingItems)
	if err != nil || source.Doc == nil {
		return source, err
	}
	guarded, err := cuts.guarded(ctx)
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return RebuildSource{}, err
	}
	refused := make(map[crdt.ClientID]uint64)
	var unknown error
	source.Doc.OnGuardedRefused(func(items []crdt.ID, cause error) {
		lowerRefusedClocks(refused, items)
		unknown = cmp.Or(unknown, unknownElementIn(cause))
	})
	defer source.Doc.OnGuardedRefused(nil)
	if err == nil {
		err = restoreGuardedScratch(source.Doc, guarded)
	}
	if err != nil {
		logTo(p.logger).Warn("dispatch: a rebuild leaves out the guarded part of a document's stored updates", "room", room, "error", LoggedError(err))
	}
	if unknown != nil {
		return RebuildSource{}, newerContent(unknown)
	}
	if err == nil {
		source.waiting = waitingContentIn(source.Doc, guarded, refused)
	}
	if source.Refused != nil {
		_, unread := treeOf(source.Doc)
		source.Doc = nil
		if errors.Is(unread, ErrDocNewerContent) {
			return RebuildSource{}, unread
		}
	}
	return source, nil
}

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

func waitingContentIn(doc *crdt.Doc, guarded []byte, refused map[crdt.ClientID]uint64) rebuildWaiting {
	if doc == nil {
		return rebuildWaiting{}
	}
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
		ids, err := crdt.ContentIDsFromUpdateV1(guarded)
		if err != nil {
			return rebuildWaiting{}
		}
		waiting.ids.Inserts = crdt.MergeIDSets(waiting.ids.Inserts, unlandedGuardedIDs(ids.Inserts, clocks, refused))
	}
	if waiting.ids.Inserts != nil {
		waiting.clients = len(waiting.ids.Inserts.Clients())
	}
	return waiting
}

func countStoredWaiting(ctx context.Context, tx pgx.Tx, room string, head int64, waiting rebuildWaiting) (rebuildWaiting, error) {
	if !waiting.read || waiting.known {
		return waiting, nil
	}
	remaining := waiting.ids
	waiting.ids = crdt.ContentIDs{}
	rows, err := tx.Query(ctx, `
		select version, update from doc_updates where artifact_id = $1 and version <= $2 order by version
	`, room, head)
	if err != nil {
		return waiting, err
	}
	defer rows.Close()
	first, count := true, 0
	for rows.Next() {
		var version int64
		var update []byte
		if err := rows.Scan(&version, &update); err != nil {
			return waiting, err
		}
		ids, err := crdt.ContentIDsFromUpdateV1(update)
		if err != nil {
			// What this row left waiting stays in remaining, so the count is then unknown.
			first = false
			continue
		}
		inserts := crdt.IntersectIDSets(remaining.Inserts, ids.Inserts)
		deletes := crdt.IntersectIDSets(remaining.Deletes, ids.Deletes)
		if !inserts.IsEmpty() || !deletes.IsEmpty() {
			if first && version > 1 {
				return waiting, nil
			}
			count++
			remaining.Inserts = crdt.ExcludeIDSet(remaining.Inserts, ids.Inserts)
			remaining.Deletes = crdt.ExcludeIDSet(remaining.Deletes, ids.Deletes)
			if remaining.Inserts.IsEmpty() && remaining.Deletes.IsEmpty() {
				waiting.known, waiting.edits = true, count
				return waiting, nil
			}
		}
		first = false
	}
	return waiting, rows.Err()
}

func readRebuildWaiting(ctx context.Context, tx pgx.Tx, room string, head int64, waiting rebuildWaiting) rebuildWaiting {
	if !waiting.read || waiting.known {
		return waiting
	}
	read, err := tx.Begin(ctx)
	if err != nil {
		waiting.ids = crdt.ContentIDs{}
		return waiting
	}
	defer read.Rollback(context.Background())
	counted, err := countStoredWaiting(ctx, read, room, head, waiting)
	if err == nil {
		err = read.Commit(ctx)
	}
	if err != nil {
		waiting.ids = crdt.ContentIDs{}
		return waiting
	}
	return counted
}

func readCapRebuildWaiting(ctx context.Context, tx pgx.Tx, room string, head int64, doc *crdt.Doc, rebuilt bool) rebuildWaiting {
	read, err := tx.Begin(ctx)
	if err != nil {
		return rebuildWaiting{}
	}
	defer read.Rollback(context.Background())
	if !rebuilt {
		cuts, err := readGuardedCuts(ctx, read, room, head)
		if err != nil {
			return rebuildWaiting{}
		}
		clocks := doc.StateVector()
		for _, ranges := range cuts.rows {
			for client, spans := range ranges {
				for _, span := range spans {
					if span.Clock+span.Len > clocks[client] {
						return rebuildWaiting{}
					}
				}
			}
		}
	}
	waiting := waitingContentIn(doc, nil, nil)
	counted, err := countStoredWaiting(ctx, read, room, head, waiting)
	if err == nil {
		err = read.Commit(ctx)
	}
	if err != nil {
		waiting.ids = crdt.ContentIDs{}
		return waiting
	}
	return counted
}

// readRebuildSource goes on past an update that does not apply, and then answers both Refused and
// what the others give in Doc, since newer content in any of them refuses the rebuild.
func readRebuildSource(ctx context.Context, updates updateSource, maxPending int) (RebuildSource, error) {
	source := RebuildSource{Doc: newCappedDocumentCopy(maxPending), Clients: make(crdt.StateVector)}
	place := 0
	err := updates(ctx, func(update []byte) error {
		place++
		if _, to, err := crdt.ParseUpdateMeta(update); err == nil {
			for client, clock := range to {
				source.Clients[client] = max(source.Clients[client], clock)
			}
		}
		if err := decodeStoredState(source.Doc, update); err != nil && source.Refused == nil {
			source.Refused = fmt.Errorf("apply stored update %d: %w", place, err)
		}
		return nil
	})
	if err != nil {
		return RebuildSource{}, err
	}
	if place == 0 {
		return RebuildSource{Refused: errNoStoredText}, nil
	}
	return source, nil
}

type rebuildText struct {
	held    storedDocument
	refused error
	clients crdt.StateVector
	waiting rebuildWaiting
}

func (s *Service) readRebuildText(ctx context.Context, tx pgx.Tx, artifactID string, head int64) (rebuildText, error) {
	var text rebuildText
	err := whileLoading(ctx, func() error {
		source, err := s.persistence.RebuildSource(ctx, artifactID)
		if err != nil {
			return err
		}
		text.clients, text.waiting = source.Clients, source.waiting
		text.held, text.refused, err = storedText(source, maxUpdateItems)
		return err
	})
	if errors.Is(err, ErrDocNewerContent) {
		return rebuildText{}, rebuildOfNewerContent(err)
	}
	if err != nil {
		return rebuildText{}, fmt.Errorf("%w: read the document's stored updates before rebuild: %v", ErrServiceUnavailable, err)
	}
	text.waiting = readRebuildWaiting(ctx, tx, artifactID, head, text.waiting)
	return text, nil
}

type storedDocument struct {
	tree *pmdoc.Node
	seed []byte
}

func (d storedDocument) seedWith(tree *pmdoc.Node) ([]byte, error) {
	seeded := newDocumentCopy()
	if err := crdt.ApplyUpdateV1(seeded, d.seed, nil); err != nil {
		return nil, fmt.Errorf("read the comments of the stored text: %w", err)
	}
	return encodeDocumentTreeHolding(tree, tree, seeded.GetMap(marksMapName))
}

func storedText(source RebuildSource, maxItems int) (held storedDocument, refused, err error) {
	if source.Refused != nil {
		return storedDocument{}, source.Refused, nil
	}
	if source.Doc.GetXmlFragment(fragmentName).Len() == 0 {
		return storedDocument{}, errNoStoredText, nil
	}
	tree, err := treeOf(source.Doc)
	switch {
	case errors.Is(err, ErrDocNewerContent):
		return storedDocument{}, nil, err
	case err != nil:
		return storedDocument{}, err, nil
	}
	if _, _, err := renderTreeWithOffsets(tree); err != nil {
		return storedDocument{}, err, nil
	}
	seed, err := encodeDocumentTreeHolding(tree, tree, source.Doc.GetMap(marksMapName))
	if err != nil {
		return storedDocument{}, fmt.Errorf("encode the stored text: %w", err), nil
	}
	if items, named := updateItems(seed); named && items > uint64(maxItems) {
		return storedDocument{}, itemCapRefusal(items, maxItems), nil
	}
	return storedDocument{tree: tree, seed: seed}, nil, nil
}
