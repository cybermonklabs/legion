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
