package graphstore

import (
	"testing"

	"golang.org/x/tools/go/ssa"
)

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

// mapCopyFixture is a summary being built that holds one completed copy
// request: bases b1 and an unknown base, values f1 and f2, path cb, guard g1,
// site s1. The cell base takes two stores; the unknown one takes an Unknown
// effect at s1, since a function value can hold code. g1 and g2 are distinct
// guards of one term each, interned by the resolver, so addEffect's
// canonicalisation keeps each its own.
type mapCopyFixture struct {
	resolver                 *mapDependencyInvocations
	summary                  *mapSummary
	b1, b3, unknown          *mapFact
	f1, f2, f3               *mapFact
	g1, g2                   *mapGuard
	s1, s2                   ssa.CallInstruction
	bases, values, reordered []*mapFact
	reorderedValues          []*mapFact
}

func newMapCopyFixture() *mapCopyFixture {
	resolver := &mapDependencyInvocations{literals: map[mapGuardLiteral]*mapGuardTerm{}, guards: map[string]*mapGuard{}}
	nilFirst := resolver.term(mapGuardLiteral{fact: &mapFact{id: 8, kind: mapFactInput}, nilness: true, want: true})
	nilSecond := resolver.term(mapGuardLiteral{fact: &mapFact{id: 9, kind: mapFactInput}, nilness: true, want: true})
	fixture := &mapCopyFixture{
		resolver: resolver,
		summary: &mapSummary{
			storeSet: map[mapStore]bool{}, byBase: map[*mapFact][]*mapStore{},
			effectSet: map[mapEffectKey]*mapEffect{}, copies: map[mapCopyKey][]mapCopyRequest{},
		},
		b1: &mapFact{id: 1, kind: mapFactCell}, b3: &mapFact{id: 3, kind: mapFactCell},
		unknown: &mapFact{id: 4, kind: mapFactUnknown},
		f1:      &mapFact{id: 5, kind: mapFactFunc}, f2: &mapFact{id: 6, kind: mapFactFunc}, f3: &mapFact{id: 7, kind: mapFactFunc},
		g1: resolver.guard([]*mapGuardTerm{nilFirst}), g2: resolver.guard([]*mapGuardTerm{nilSecond}),
		s1: &ssa.Call{}, s2: &ssa.Call{},
	}
	fixture.bases, fixture.values = []*mapFact{fixture.b1, fixture.unknown}, []*mapFact{fixture.f1, fixture.f2}
	fixture.reordered, fixture.reorderedValues = []*mapFact{fixture.unknown, fixture.b1}, []*mapFact{fixture.f2, fixture.f1}
	fixture.resolver.copyStores(fixture.summary, fixture.bases, "cb", fixture.values, fixture.g1, fixture.s1)
	return fixture
}

// Prediction: the same request again, its bases and values in another order,
// is skipped: copiesSkipped counts it, and the summary's stores, byBase,
// storeSet and effects are what the first request left. Control: with the
// memo disabled (copyStores always calls storeThrough), copiesSkipped stays 0
// and this test fails. Not parallel, like its neighbours: AllocsPerRun in this
// file counts the process's allocations.
func TestWritePathMapCopyStoresSkipsARepeatedRequest(t *testing.T) {
	fixture := newMapCopyFixture()
	summary := fixture.summary
	stores, byBase, keys, effects := len(summary.stores), len(summary.byBase[fixture.b1]), len(summary.storeSet), len(summary.effects)
	if stores != 2 || effects != 1 {
		t.Fatalf("the first request left %d stores and %d effects, want 2 and 1", stores, effects)
	}
	fixture.resolver.copyStores(summary, fixture.reordered, "cb", fixture.reorderedValues, fixture.g1, fixture.s1)
	if fixture.resolver.counts.copiesSkipped != 1 {
		t.Errorf("the repeated request was not skipped: copiesSkipped = %d", fixture.resolver.counts.copiesSkipped)
	}
	if len(summary.stores) != stores || len(summary.byBase[fixture.b1]) != byBase || len(summary.storeSet) != keys || len(summary.effects) != effects {
		t.Errorf("the repeated request changed the summary: %d stores, %d by base, %d keys, %d effects",
			len(summary.stores), len(summary.byBase[fixture.b1]), len(summary.storeSet), len(summary.effects))
	}
}

// Prediction: a request that differs from the completed one in exactly one
// part, its bases, its values, its path, its guard or its site, is not
// skipped, and what it adds lands: a store the first request did not make, or
// for the site an Unknown effect at the new site. A key too weak to tell that
// part apart skips the request and loses it. Control: a key that ignores the
// guard fails the guard row.
func TestWritePathMapCopyStoresKeepsEveryDistinctRequest(t *testing.T) {
	for _, row := range []struct {
		name    string
		request func(fixture *mapCopyFixture)
		landed  func(fixture *mapCopyFixture) bool
	}{
		{"bases", func(fixture *mapCopyFixture) {
			fixture.resolver.copyStores(fixture.summary, []*mapFact{fixture.b3, fixture.unknown}, "cb", fixture.values, fixture.g1, fixture.s1)
		}, func(fixture *mapCopyFixture) bool {
			return fixture.summary.storeSet[mapStore{base: fixture.b3, path: "cb", value: fixture.f1, guard: fixture.g1}]
		}},
		{"values", func(fixture *mapCopyFixture) {
			fixture.resolver.copyStores(fixture.summary, fixture.bases, "cb", []*mapFact{fixture.f1, fixture.f3}, fixture.g1, fixture.s1)
		}, func(fixture *mapCopyFixture) bool {
			return fixture.summary.storeSet[mapStore{base: fixture.b1, path: "cb", value: fixture.f3, guard: fixture.g1}]
		}},
		{"path", func(fixture *mapCopyFixture) {
			fixture.resolver.copyStores(fixture.summary, fixture.bases, "other", fixture.values, fixture.g1, fixture.s1)
		}, func(fixture *mapCopyFixture) bool {
			return fixture.summary.storeSet[mapStore{base: fixture.b1, path: "other", value: fixture.f1, guard: fixture.g1}]
		}},
		{"guard", func(fixture *mapCopyFixture) {
			fixture.resolver.copyStores(fixture.summary, fixture.bases, "cb", fixture.values, fixture.g2, fixture.s1)
		}, func(fixture *mapCopyFixture) bool {
			guarded := map[*mapGuard]bool{}
			for _, effect := range fixture.summary.effects {
				if effect.kind == mapEffectUnknown {
					guarded[effect.guard] = true
				}
			}
			return fixture.summary.storeSet[mapStore{base: fixture.b1, path: "cb", value: fixture.f1, guard: fixture.g2}] &&
				guarded[fixture.g1] && guarded[fixture.g2]
		}},
		{"site", func(fixture *mapCopyFixture) {
			fixture.resolver.copyStores(fixture.summary, fixture.bases, "cb", fixture.values, fixture.g1, fixture.s2)
		}, func(fixture *mapCopyFixture) bool {
			for _, effect := range fixture.summary.effects {
				if effect.kind == mapEffectUnknown && effect.at == ssa.Instruction(fixture.s2) {
					return true
				}
			}
			return false
		}},
	} {
		fixture := newMapCopyFixture()
		row.request(fixture)
		if fixture.resolver.counts.copiesSkipped != 0 || !row.landed(fixture) {
			t.Errorf("%s: a request that differs only in its %s was skipped or lost what it adds (copiesSkipped = %d)",
				row.name, row.name, fixture.resolver.counts.copiesSkipped)
		}
	}
}

// Prediction: a skipped repeat allocates nothing: the ids are sorted in the
// resolver's scratch, and the lookup takes no copy.
func TestWritePathMapCopyStoresOfARepeatAllocatesNothing(t *testing.T) {
	fixture := newMapCopyFixture()
	allocations := testing.AllocsPerRun(100, func() {
		fixture.resolver.copyStores(fixture.summary, fixture.reordered, "cb", fixture.reorderedValues, fixture.g1, fixture.s1)
	})
	if allocations != 0 {
		t.Errorf("a repeated copy request allocated %v times per call", allocations)
	}
	if fixture.resolver.counts.copiesSkipped == 0 {
		t.Error("the measured request was not a skipped repeat")
	}
}

// Prediction: a completed request whose ids differ but whose key collides with
// a new request's does not skip it. The test plants, under the exact key
// request B computes (the hash of B's sorted ids, B's path, guard and site),
// an entry holding the completed request's ids; B, which differs in its bases,
// is copied: copiesSkipped stays 0 and its store lands. Control: with the id
// verification removed, so the hash alone authorises a skip, this test fails.
func TestWritePathMapCopyStoresVerifiesACollidingKey(t *testing.T) {
	fixture := newMapCopyFixture()
	bases := []*mapFact{fixture.b3, fixture.unknown}
	ids := []int{fixture.b3.id, fixture.unknown.id, fixture.f1.id, fixture.f2.id}
	key := mapCopyKey{hash: mapCopyHash(ids, len(bases)), path: "cb", guard: fixture.g1, site: fixture.s1}
	planted := mapCopyRequest{ids: []int{fixture.b1.id, fixture.unknown.id, fixture.f1.id, fixture.f2.id}, bases: len(bases)}
	fixture.summary.copies[key] = append(fixture.summary.copies[key], planted)
	fixture.resolver.copyStores(fixture.summary, bases, "cb", fixture.values, fixture.g1, fixture.s1)
	if fixture.resolver.counts.copiesSkipped != 0 {
		t.Errorf("a colliding key with other ids skipped the request: copiesSkipped = %d", fixture.resolver.counts.copiesSkipped)
	}
	if !fixture.summary.storeSet[mapStore{base: fixture.b3, path: "cb", value: fixture.f1, guard: fixture.g1}] {
		t.Error("the request under a colliding key lost its store")
	}
}
