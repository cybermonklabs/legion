package resource_test

import (
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/resource"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// TestEachPolicyOfAKindKeepsWhatTheKindStates: the refusals that a kind shares reach each operation, its
// key and its ids reach the operations that take them, its writes alone say what their kept answer names,
// and its list alone is read as it says, over every project and on the request pool. A kind that does not say how its list is read gives a list that does not.
func TestEachPolicyOfAKindKeepsWhatTheKindStates(t *testing.T) {
	down := apicode.Refusal{Condition: apicode.PriorityInputInvalid, Code: apicode.PriorityInput}
	missing := apicode.Refusal{Condition: apicode.PriorityMissing, Code: apicode.PriorityNotFound}
	own := apicode.Refusal{Condition: apicode.RankInvalid, Code: apicode.RankInput}
	read := routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory}
	ids := &routing.IDRoute{Reason: "a shelf's id is its name"}
	kind := resource.Kind{Policy: routing.Policy{Key: "{shelf}", IDs: ids, Read: read, CrossProject: true, OnRequestPool: true, KeptAnswer: routing.KeptNoProject, Refusals: []apicode.Refusal{down}}, Missing: missing}
	for _, test := range []struct {
		name     string
		policy   routing.Policy
		refusals []apicode.Refusal
		ids      *routing.IDRoute
		list     bool
	}{
		{"the list", kind.List(own), []apicode.Refusal{down, own}, nil, true},
		{"the create", kind.Create(own), []apicode.Refusal{down, own}, nil, false},
		{"the write of one", kind.WriteOne(own), []apicode.Refusal{down, missing, own}, ids, false},
	} {
		got := test.policy
		if !reflect.DeepEqual(got.Refusals, test.refusals) || got.Key != "{shelf}" || got.IDs != test.ids || got.OnRequestPool != test.list || got.CrossProject != test.list {
			t.Errorf("%s has the refusals %v, the key %s, the ids %v, the request pool %t and every project %t, want %v, {shelf}, %v, %t and %t",
				test.name, got.Refusals, got.Key, got.IDs, got.OnRequestPool, got.CrossProject, test.refusals, test.ids, test.list, test.list)
		}
		if stated := got.Read != (routing.Read{}); stated != test.list {
			t.Errorf("%s says how it is read: %t, want %t", test.name, stated, test.list)
		}
		if stated := got.KeptAnswer == routing.KeptNoProject; stated == test.list {
			t.Errorf("%s says what its kept answer names: %t, want %t", test.name, stated, !test.list)
		}
	}
	if got := (resource.Kind{}).List().Read; got != (routing.Read{}) {
		t.Errorf("the list of a kind that does not say how it is read says %+v", got)
	}
}
