package docs

import (
	"encoding/json"
	"fmt"

	"github.com/reearth/ygo/crdt"
)

// splitGuardedBlob cuts the ranges a blob's own read returned in the same snapshot. Single-blob
// readers aggregate the bigint triples as JSON in their one statement, so neither a landing nor
// a refusal can remove a marker between the read of its blob and the read of its markers.
func splitGuardedBlob(update, markers []byte) (kept, guarded []byte, err error) {
	if len(markers) == 0 || string(markers) == "null" {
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

// incrementalWithGuarded preserves GetUpdate's incremental bytes, including ordinary pending
// structs. Only a guarded landing's committed diff is added; encoding the scratch document would
// instead discard an incomplete guarded group and could change the incremental update's shape.
func incrementalWithGuarded(kept, guarded []byte, maxPending int, issue string) ([]byte, error) {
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
	if err := restoreGuardedScratch(doc, guarded, issue); err != nil {
		return nil, err
	}
	return mergeUpdates(parts)
}
