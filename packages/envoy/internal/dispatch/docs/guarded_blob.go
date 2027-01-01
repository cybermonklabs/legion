package docs

import (
	"encoding/json"
	"fmt"

	"github.com/reearth/ygo/crdt"
)

func hasGuardedMarkers(markers []byte) bool {
	return len(markers) != 0 && string(markers) != "null"
}

func splitGuardedBlob(update, markers []byte) (kept, guarded []byte, err error) {
	if !hasGuardedMarkers(markers) {
		return update, nil, nil
	}
	var triples [][3]int64
	if err := json.Unmarshal(markers, &triples); err != nil {
		return nil, nil, fmt.Errorf("decode a document blob's guarded markers: %w", err)
	}
	ranges := make(map[crdt.ClientID][]crdt.ClockRange)
	for _, triple := range triples {
		addClockRange(ranges, triple[0], triple[1], triple[2])
	}
	return cutRanges(update, ranges)
}

func incrementalWithGuarded(kept, guarded []byte, maxPending int) ([]byte, error) {
	if len(guarded) == 0 {
		return kept, nil
	}
	doc := newCappedDocumentCopy(maxPending)
	defer doc.Destroy()
	if err := decodeStoredState(doc, kept); err != nil {
		return nil, err
	}
	parts := [][]byte{kept}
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
