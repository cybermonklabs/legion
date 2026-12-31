//go:build testhooks

package docs

import "testing"

// If this test fails because it is brittle, delete it.
func TestAStateReleasedAsALookupFindsItTakesNoWrite(t *testing.T) {
	t.Parallel()
	service, id := newTestService(t)
	var found *roomState
	service.afterStateLookup = func(room string) {
		if room != id || found != nil {
			return
		}
		value, _ := service.rooms.Load(id)
		found = value.(*roomState)
		service.releaseIfUnused(room)
	}
	state := service.lockState(id)
	defer service.unlockState(id, state)
	if found == nil || !found.released {
		t.Fatal("the state the lookup found was not released before the lookup locked it, so nothing here is tested")
	}
	if current, held := service.rooms.Load(id); state.released || !held || current != state {
		t.Fatalf("the lookup answered a state with released=%t that the service holds=%t, want the one the service holds",
			state.released, held && current == state)
	}
}
