package topology_test

import (
	"fmt"
	"regexp"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

// identityRule is an identity Apply mints, id.New's 32 lower-case hex digits.
var identityRule = regexp.MustCompile(`^[0-9a-f]{32}$`)

// ciIdentity is the identity the hub's CI events stream carries under its row's identity key.
func (h *hub) ciIdentity(t *testing.T, row topology.Store) string {
	t.Helper()
	identity := h.stream(t, topology.CIEventsStream).Metadata[row.Identity]
	if !identityRule.MatchString(identity) {
		t.Fatalf("%s carries %s %q, want 32 lower-case hex digits", topology.CIEventsStream, row.Identity, identity)
	}
	return identity
}

// The CI events stream's identity (topology.Store.Identity) is minted when Apply makes the stream,
// and every later apply keeps it: one that sends nothing, and an update that sets a drifted setting
// back. A delete and a create are another stream, which the event store must not take for the old
// one, so the apply that makes it again mints a new identity, and makes Dispatch's CI durable again
// with it, since the delete took the durable too. Check finds no difference in either.
func TestTheStreamIdentityStaysAcrossUpdatesAndChangesWithARecreate(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	row := rowNamed(t, topology.CIEventsStream)
	if row.Identity != "envoy_stream_id" {
		t.Fatalf("the CI events row's identity key is %q, want envoy_stream_id, the event store's key", row.Identity)
	}
	stores := []topology.Store{row}
	h.applied(t, stores)
	first := h.ciIdentity(t, row)

	if changes := h.applied(t, stores); len(changes) != 0 {
		t.Fatalf("a second apply made %v, want nothing", changes)
	}
	h.updateStream(t, topology.CIEventsStream, func(c *nats.StreamConfig) { c.Duplicates = time.Minute })
	changes := h.applied(t, stores)
	if len(changes) != 1 || changes[0].Field != "duplicate_window" {
		t.Fatalf("the apply over a drifted duplicate window made %v, want the one update of duplicate_window", changes)
	}
	if got := h.ciIdentity(t, row); got != first {
		t.Fatalf("the update changed the identity from %s to %s, want it kept", first, got)
	}
	if differences := h.check(t, stores); len(differences) != 0 {
		t.Fatalf("Check after the update found %v, want none", differences)
	}

	if err := h.admin.DeleteStream(topology.CIEventsStream); err != nil {
		t.Fatalf("delete %s: %v", topology.CIEventsStream, err)
	}
	want := []reconcile.Change{{Stream: topology.CIEventsStream}, {Stream: topology.CIEventsStream, Consumer: topology.DispatchCIDeliveryDurable}}
	if changes := h.applied(t, stores); !slices.Equal(changes, want) {
		t.Fatalf("the apply after the delete made %v, want the stream and its durable %v", changes, want)
	}
	if second := h.ciIdentity(t, row); second == first {
		t.Fatalf("the stream made again carries the deleted stream's identity %s, want a new one", first)
	}
	if differences := h.check(t, stores); len(differences) != 0 {
		t.Fatalf("Check after the recreate found %v, want none", differences)
	}
}

// A held CI events stream an earlier release's apply made, before its row declared the identity key
// and Dispatch's CI durable, holding messages its writer stored then, is reported by Check under
// that key and as missing the durable. The next apply gives the stream an identity and makes the
// durable, deleting no stored message, and the apply after makes nothing and keeps the identity.
func TestAHeldStreamOfAnEarlierReleaseIsGivenItsIdentityAndItsDurable(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	row := rowNamed(t, topology.CIEventsStream)
	earlier := withoutConsumers([]topology.Store{row})
	h.cluster.CreateStream(t, row.Config())
	h.settle(t, earlier)
	for n := range 3 {
		if _, err := h.js.Publish(fmt.Sprintf("notifications.ci.acme.widgets%d.workflow_job", n), []byte("an earlier release's job")); err != nil {
			t.Fatalf("store message %d: %v", n, err)
		}
	}
	stores := []topology.Store{row}

	differences := h.check(t, stores)
	want := []changeKey{{topology.CIEventsStream, "", "metadata." + row.Identity}, {topology.CIEventsStream, topology.DispatchCIDeliveryDurable, ""}}
	if !slices.Equal(differenceKeys(differences), want) || differences[0].Deployed == differences[0].Declared {
		t.Fatalf("Check of a stream of an earlier release found %v, want %v", differences, want)
	}
	changes := h.applied(t, stores)
	if !slices.Equal(changeKeys(changes), want) {
		t.Fatalf("the apply made %v, want %v", changes, want)
	}
	given := h.ciIdentity(t, row)
	if stored := h.stored(t, topology.CIEventsStream); stored != 3 {
		t.Fatalf("%s holds %d messages after the apply, want the earlier release's 3", topology.CIEventsStream, stored)
	}
	if changes := h.applied(t, stores); len(changes) != 0 {
		t.Fatalf("the apply after made %v, want nothing", changes)
	}
	if got := h.ciIdentity(t, row); got != given {
		t.Fatalf("the apply after changed the identity from %s to %s", given, got)
	}
}
