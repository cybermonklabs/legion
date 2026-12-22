//go:build natslive

package router

import (
	"maps"
	"testing"

	"github.com/sjawhar/envoy/internal/fanout/scan"
)

// The read-once arm's window read carries, beside each partition it runs, the router's count under
// the router's slot, 4294967295: the sources the router routed since its last checkpoint that
// concern a partition. An arm that runs no router reads nothing under the slot.
func TestTheRouterArmsWindowReadCarriesTheRoutersCountUnderItsSlot(t *testing.T) {
	r := &Router{last: map[uint32]uint64{}}
	r.routed(10, []uint32{0, 2})
	r.routed(11, nil)
	r.routed(12, []uint32{1})
	a := &Arm{router: r, owned: map[uint32]*Owner{1: {p: &scan.Partition{}}}}
	if got, want := a.TakeWindowMaxAboveCheckpoint(), map[uint32]int{1: 0, 4294967295: 2}; !maps.Equal(got, want) {
		t.Fatalf("the window read %v, want %v", got, want)
	}
	if got, want := a.TakeWindowMaxAboveCheckpoint(), map[uint32]int{1: 0, 4294967295: 2}; !maps.Equal(got, want) {
		t.Fatalf("the next window, in which the router routed nothing, read %v, want %v", got, want)
	}
	a.router = nil
	if got, want := a.TakeWindowMaxAboveCheckpoint(), map[uint32]int{1: 0}; !maps.Equal(got, want) {
		t.Fatalf("the window of an arm that runs no router read %v, want %v", got, want)
	}
}
