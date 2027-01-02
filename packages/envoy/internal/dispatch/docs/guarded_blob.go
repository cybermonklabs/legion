package docs

import (
	"encoding/json"
	"fmt"

	"github.com/reearth/ygo/crdt"
)

func hasGuardedMarkers(markers []byte) bool {
	return len(markers) != 0 && string(markers) != "null"
}

func splitGuardedBlob(update, markers []byte) (kept []byte, guarded guardedPart, err error) {
	if !hasGuardedMarkers(markers) {
		return update, guardedPart{}, nil
	}
	cuts, err := markedCuts(markers)
	if err != nil {
		return nil, guardedPart{}, err
	}
	return cuts.split(0, update)
}

func markedCuts(markers []byte) (*guardedCuts, error) {
	var cuts guardedCuts
	if len(markers) == 0 {
		return &cuts, nil
	}
	var rows []json.RawMessage
	if err := json.Unmarshal(markers, &rows); err != nil {
		return nil, fmt.Errorf("decode a document blob's guarded markers: %w", err)
	}
	for _, row := range rows {
		var marker storedMarker
		var column json.RawMessage
		if err := json.Unmarshal(row, &[]any{&marker.client, &marker.clock, &marker.length, &marker.version, &marker.size.growth, &marker.size.visible,
			&marker.size.hidden, &marker.size.repeated, &column, &marker.original, &marker.owed}); err != nil {
			return nil, fmt.Errorf("decode a document blob's guarded marker: %w", err)
		}
		if marker.client == nil || marker.clock == nil || marker.length == nil || marker.version == nil {
			return nil, fmt.Errorf("a document blob's guarded marker has no identity")
		}
		marker.deletes = column
		if err := cuts.add(0, marker); err != nil {
			return nil, err
		}
	}
	return &cuts, nil
}

func incrementalWithGuarded(kept []byte, guarded guardedPart, maxPending int) ([]byte, error) {
	if !guarded.restores() {
		return kept, nil
	}
	doc := newCappedDocumentCopy(maxPending)
	defer doc.Destroy()
	if err := decodeStoredState(doc, kept); err != nil {
		return nil, err
	}
	parts := append([][]byte{kept}, guarded.heldDeletions()...)
	doc.OnAfterTransaction(func(txn *crdt.Transaction) {
		if landing, ok := txn.Origin.(*crdt.GuardedLanding); ok && landing.Update != nil {
			parts = append(parts, landing.Update)
		}
	})
	if err := restoreGuardedScratch(doc, guarded); err != nil {
		return nil, err
	}
	return mergeUpdates(parts)
}

func cutStoredRows(cuts *guardedCuts, rows []storedRow) (kept []byte, guarded guardedPart, err error) {
	if len(rows) == 0 {
		return nil, guardedPart{}, nil
	}
	updates := make([][]byte, 0, len(rows))
	guardedParts := make([]guardedPart, 0, len(rows))
	for _, row := range rows {
		update, err := cuts.withoutHeld(row.version, row.update)
		var cut guardedPart
		if err == nil {
			update, cut, err = splitGuardedBlob(update, row.markers)
		}
		if err != nil {
			return nil, guardedPart{}, fmt.Errorf("cut the guarded part of stored update %d: %w", row.version, err)
		}
		updates = append(updates, update)
		guardedParts = append(guardedParts, cut)
	}
	kept, err = mergeUpdates(updates)
	if err == nil {
		guarded, err = mergeGuardedParts(guardedParts)
	}
	if err != nil {
		return nil, guardedPart{}, fmt.Errorf("merge stored updates %d to %d: %w", rows[0].version, rows[len(rows)-1].version, err)
	}
	return kept, guarded, nil
}
