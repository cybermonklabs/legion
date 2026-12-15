package topology_test

import (
	"regexp"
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
// one, so the apply that makes it again mints a new identity. Check finds no difference in either.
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
	if changes := h.applied(t, stores); len(changes) != 1 || changes[0] != (reconcile.Change{Stream: topology.CIEventsStream}) {
		t.Fatalf("the apply after the delete made %v, want the stream alone", changes)
	}
	if second := h.ciIdentity(t, row); second == first {
		t.Fatalf("the stream made again carries the deleted stream's identity %s, want a new one", first)
	}
	if differences := h.check(t, stores); len(differences) != 0 {
		t.Fatalf("Check after the recreate found %v, want none", differences)
	}
}

// A held CI events stream that carries no identity, one made before its row declared the key, is
// reported by Check under that key, and the next apply gives it one, which the apply after keeps.
func TestAHeldStreamWithNoIdentityIsReportedAndGivenOne(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	row := rowNamed(t, topology.CIEventsStream)
	h.cluster.CreateStream(t, row.Config())
	h.settle(t, []topology.Store{row})
	stores := []topology.Store{row}

	differences := h.check(t, stores)
	if len(differences) != 1 || differences[0].Field != "metadata."+row.Identity || differences[0].Deployed == differences[0].Declared {
		t.Fatalf("Check of a stream with no identity found %v, want the one difference of metadata.%s", differences, row.Identity)
	}
	changes := h.applied(t, stores)
	if len(changes) != 1 || changes[0].Field != "metadata."+row.Identity {
		t.Fatalf("the apply made %v, want the one update of metadata.%s", changes, row.Identity)
	}
	given := h.ciIdentity(t, row)
	if changes := h.applied(t, stores); len(changes) != 0 {
		t.Fatalf("the apply after made %v, want nothing", changes)
	}
	if got := h.ciIdentity(t, row); got != given {
		t.Fatalf("the apply after changed the identity from %s to %s", given, got)
	}
}
