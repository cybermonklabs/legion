package graphstore

import "testing"

// Prediction: re-adding a store the summary already holds allocates nothing.
// Before the fix the known-store case allocated one mapStore per call: the
// store was declared in the loop and its address taken for a new store, so it
// escaped on every iteration, the known one included. A new store still lands
// once: one pointer in stores and in its base's list, and its key in storeSet.
func TestWritePathMapAddStoresOfAKnownStoreAllocatesNothing(t *testing.T) {
	resolver := &mapDependencyInvocations{}
	summary := &mapSummary{storeSet: map[mapStore]bool{}, byBase: map[*mapFact][]*mapStore{}}
	// A cell names no global, so these stores are not stores through one.
	base, known, added := &mapFact{kind: mapFactCell}, &mapFact{kind: mapFactNil}, &mapFact{kind: mapFactBool}
	values := []*mapFact{known}
	resolver.addStores(summary, base, "cb", values, nil)
	allocations := testing.AllocsPerRun(100, func() {
		resolver.addStores(summary, base, "cb", values, nil)
	})
	if allocations != 0 {
		t.Errorf("re-adding a known store allocated %v times per call", allocations)
	}
	if len(summary.stores) != 1 || len(summary.byBase[base]) != 1 || len(summary.storeSet) != 1 {
		t.Fatalf("re-adding a known store changed the summary: %d stores, %d by base, %d keys",
			len(summary.stores), len(summary.byBase[base]), len(summary.storeSet))
	}
	resolver.addStores(summary, base, "cb", []*mapFact{added}, nil)
	stored := mapStore{base: base, path: "cb", value: added}
	if len(summary.stores) != 2 || len(summary.byBase[base]) != 2 || len(summary.storeSet) != 2 ||
		summary.stores[1] != summary.byBase[base][1] || *summary.stores[1] != stored || !summary.storeSet[stored] {
		t.Errorf("a new store did not land once in stores, byBase and storeSet: %v", summary.stores)
	}
}
