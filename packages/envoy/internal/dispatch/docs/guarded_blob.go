package docs

import (
	"encoding/json"
	"fmt"

	"github.com/reearth/ygo/crdt"
)

func splitGuardedBlob(update, markers []byte) (kept []byte, guarded guardedPart, err error) {
	if len(markers) == 0 || string(markers) == "null" {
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
		var client, clock, length, version, growth, visible, hidden *int64
		var column json.RawMessage
		if err := json.Unmarshal(row, &[]any{&client, &clock, &length, &version, &growth, &visible, &hidden, &column}); err != nil {
			return nil, fmt.Errorf("decode a document blob's guarded marker: %w", err)
		}
		if client == nil || clock == nil || length == nil || version == nil {
			return nil, fmt.Errorf("a document blob's guarded marker has no identity")
		}
		facts, err := readStoredFacts(*version, growth, visible, hidden, column)
		if err != nil {
			return nil, err
		}
		if err := cuts.add(0, *version, *client, *clock, *length, facts); err != nil {
			return nil, err
		}
	}
	return &cuts, nil
}

func incrementalWithGuarded(kept []byte, guarded guardedPart, maxPending int) ([]byte, error) {
	if len(guarded.update) == 0 {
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
