package topology_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

// The CI events stream's row is pending: an apply of the table makes every other missing store
// and not that stream, which it returns as owed to its provisioning, and a check counts the
// missing stream as owed, not as a difference. An apply with the row provisioned makes it. Once
// the hub holds it, the pending row is checked and applied like any other: a drifted setting is a
// difference, and an apply without the row provisioned sets it back.
func TestAPendingStoreIsMadeOnlyWhenProvisionedAndComparedOnceHeld(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	row := rowNamed(t, topology.CIEventsStream)
	if row.Pending == "" {
		t.Fatalf("the CI events row is not pending, want its byte limit to wait for the load proof")
	}
	stores := topology.Declared()
	pendingOwed := []reconcile.Owed{{Stream: topology.CIEventsStream, Pending: row.Pending}}

	changes, owed, err := reconcile.Apply(testwait.Context(t), h.api, stores, reconcile.FixedNames)
	if err != nil {
		t.Fatalf("apply the table: %v", err)
	}
	if slices.Contains(changes, reconcile.Change{Stream: topology.CIEventsStream}) || !slices.Contains(changes, reconcile.Change{Stream: topology.MeasureStream}) {
		t.Fatalf("the apply made %v, want %s made and %s not", changes, topology.MeasureStream, topology.CIEventsStream)
	}
	if !slices.Equal(owed, pendingOwed) {
		t.Fatalf("the apply owed %v, want %v", owed, pendingOwed)
	}
	if _, err := h.admin.StreamInfo(topology.CIEventsStream); !errors.Is(err, nats.ErrStreamNotFound) {
		t.Fatalf("read %s after the apply: %v, want it not found", topology.CIEventsStream, err)
	}
	made := slices.DeleteFunc(slices.Clone(stores), func(store topology.Store) bool { return store.Pending != "" })
	h.settle(t, made)
	differences, owed, err := reconcile.Check(testwait.Context(t), h.api, stores, reconcile.FixedNames)
	if err != nil || len(differences) > 0 || !slices.Equal(owed, pendingOwed) {
		t.Fatalf("Check without the stream returned differences %v, owed %v and %v; want no difference and %v owed", differences, owed, err, pendingOwed)
	}

	provisioned, err := topology.Provision(stores, []string{topology.CIEventsStream})
	if err != nil {
		t.Fatal(err)
	}
	changes, owed, err = reconcile.Apply(testwait.Context(t), h.api, provisioned, reconcile.FixedNames)
	if err != nil || len(owed) > 0 || !slices.Equal(changes, []reconcile.Change{{Stream: topology.CIEventsStream}}) {
		t.Fatalf("the provisioned apply made %v, owed %v and returned %v; want the CI events stream alone made", changes, owed, err)
	}
	h.settle(t, []topology.Store{row})
	if differences, owed, err := reconcile.Check(testwait.Context(t), h.api, stores, reconcile.FixedNames); err != nil || len(differences) > 0 || len(owed) > 0 {
		t.Fatalf("Check with the stream held returned differences %v, owed %v and %v; want neither", differences, owed, err)
	}

	h.updateStream(t, topology.CIEventsStream, func(c *nats.StreamConfig) { c.MaxAge = time.Hour })
	differences, _, err = reconcile.Check(testwait.Context(t), h.api, stores, reconcile.FixedNames)
	if err != nil || !slices.ContainsFunc(differences, func(d reconcile.Difference) bool {
		return d.Stream == topology.CIEventsStream && d.Field == "max_age"
	}) {
		t.Fatalf("Check over a drifted held CI events stream returned %v and %v, want its max_age difference", differences, err)
	}
	changes, owed, err = reconcile.Apply(testwait.Context(t), h.api, stores, reconcile.FixedNames)
	if err != nil || len(owed) > 0 || !slices.ContainsFunc(changes, func(c reconcile.Change) bool {
		return c.Stream == topology.CIEventsStream && c.Field == "max_age"
	}) {
		t.Fatalf("the unprovisioned apply over the held drifted stream made %v, owed %v and returned %v; want its max_age set", changes, owed, err)
	}
}
