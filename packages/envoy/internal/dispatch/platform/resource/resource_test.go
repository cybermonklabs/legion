package resource_test

import (
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/resource"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// TestEachPolicyOfAKindKeepsWhatTheKindStates: the refusals that a kind shares reach each operation, its
// key and its ids reach the operations that take them, and its two reads alone are read as it says, over every
// project and on the request pool. A kind that does not say how it is read gives reads that do not.
func TestEachPolicyOfAKindKeepsWhatTheKindStates(t *testing.T) {
	down := apicode.Refusal{Condition: apicode.PriorityInputInvalid, Code: apicode.PriorityInput}
	missing := apicode.Refusal{Condition: apicode.PriorityMissing, Code: apicode.PriorityNotFound}
	own := apicode.Refusal{Condition: apicode.RankInvalid, Code: apicode.RankInput}
	read := routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory}
	ids := &routing.IDRoute{Reason: "a shelf's id is its name"}
	kind := resource.Kind{Policy: routing.Policy{Key: "{shelf}", IDs: ids, Read: read, CrossProject: true, OnRequestPool: true, Refusals: []apicode.Refusal{down}}, Missing: missing}
	for _, test := range []struct {
		name     string
		policy   routing.Policy
		refusals []apicode.Refusal
		ids      *routing.IDRoute
		reads    bool
	}{
		{"the list", kind.List(own), []apicode.Refusal{down, own}, nil, true},
		{"the paged list", kind.PagedList(resource.PagedBy(byName), own), slices.Concat([]apicode.Refusal{down}, resource.PagedBy(byName).Refusals(), []apicode.Refusal{own}), nil, true},
		{"the read of one", kind.ReadOne(own), []apicode.Refusal{down, missing, own}, ids, true},
		{"the create", kind.Create(own), []apicode.Refusal{down, own}, nil, false},
		{"the write of one", kind.WriteOne(own), []apicode.Refusal{down, missing, own}, ids, false},
	} {
		got := test.policy
		if !reflect.DeepEqual(got.Refusals, test.refusals) || got.Key != "{shelf}" || got.IDs != test.ids || got.OnRequestPool != test.reads || got.CrossProject != test.reads {
			t.Errorf("%s has the refusals %v, the key %s, the ids %v, the request pool %t and every project %t, want %v, {shelf}, %v, %t and %t",
				test.name, got.Refusals, got.Key, got.IDs, got.OnRequestPool, got.CrossProject, test.refusals, test.ids, test.reads, test.reads)
		}
		if stated := got.Read != (routing.Read{}); stated != test.reads {
			t.Errorf("%s says how it is read: %t, want %t", test.name, stated, test.reads)
		}
	}
	for _, got := range []routing.Policy{resource.Kind{}.List(), resource.Kind{}.ReadOne()} {
		if got.Read != (routing.Read{}) {
			t.Errorf("a %v of a kind that does not say how it is read says %+v", got.Kind, got.Read)
		}
	}
}

// TestAReadOfAKindIsJudgedByItsAddress: the address of one thing names its project, and the kind says by
// ListSight that the address of the list names none. Neither read says what a write belongs to.
func TestAReadOfAKindIsJudgedByItsAddress(t *testing.T) {
	policy := routing.Policy{Sight: routing.SightPath, ProjectOf: routing.ProjectPathIssue, Scope: routing.ScopeProject}
	under := resource.Kind{Policy: policy}
	apart := resource.Kind{Policy: policy, ListSight: routing.SightFiltered}
	for _, test := range []struct {
		name  string
		got   routing.Policy
		kind  routing.ResourceKind
		sight routing.SightClass
		names routing.ProjectPath
	}{
		{"one thing", apart.ReadOne(), routing.KindItem, routing.SightPath, routing.ProjectPathIssue},
		{"a list whose address names the project", under.List(), routing.KindCollection, routing.SightPath, routing.ProjectPathIssue},
		{"a list whose address names none", apart.List(), routing.KindCollection, routing.SightFiltered, routing.ProjectPathNone},
		{"a paged list whose address names none", apart.PagedList(resource.PagedBy(byName)), routing.KindCollection, routing.SightFiltered, routing.ProjectPathNone},
	} {
		if test.got.Kind != test.kind || test.got.Sight != test.sight || test.got.ProjectOf != test.names || test.got.Scope != "" {
			t.Errorf("%s is read as a %v by %s, its project by %v and the scope %q, want a %v by %s, %v and no scope",
				test.name, test.got.Kind, test.got.Sight, test.got.ProjectOf, test.got.Scope, test.kind, test.sight, test.names)
		}
	}
	if orders := apart.PagedList(resource.PagedBy(byName)).Orders; len(orders) != 1 || orders[0].Name != byName.Name {
		t.Errorf("a paged list has the orders %v, want %s alone", orders, byName.Name)
	}
}
