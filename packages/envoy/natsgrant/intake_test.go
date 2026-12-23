package natsgrant_test

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/natsgrant"
)

// intakeCarriers carries delivery bytes or receiver replies.
var intakeCarriers = []string{
	bus.IntakeDeliverySubjects + ".>",
	"$O." + bus.IntakeBodiesBucket + ".>",
	bus.IntakeReceiverInbox + ".>",
}

// intakeStreams are the streams behind those subjects.
var intakeStreams = []string{
	bus.IntakeDeliveriesStream,
	"OBJ_" + bus.IntakeBodiesBucket,
}

// intakeStreamReads is each JetStream call that hands a client what one of intakeStreams stores:
// a stored message's get, a direct get, a consumer's create, durable or not, whose deliveries go
// to a subject of the creator's choosing, a durable's pull, and a snapshot, which sends the whole
// store to its requester.
func intakeStreamReads() []string {
	var reads []string
	for _, stream := range intakeStreams {
		reads = append(reads,
			"$JS.API.STREAM.MSG.GET."+stream,
			"$JS.API.DIRECT.GET."+stream,
			"$JS.API.DIRECT.GET."+stream+".>",
			"$JS.API.CONSUMER.CREATE."+stream,
			"$JS.API.CONSUMER.CREATE."+stream+".>",
			"$JS.API.CONSUMER.DURABLE.CREATE."+stream+".*",
			"$JS.API.CONSUMER.MSG.NEXT."+stream+".*",
			"$JS.API.STREAM.SNAPSHOT."+stream,
		)
	}
	return reads
}

// intakeGrants are the rows of grantTable the rule does not hold, by the grant function's name,
// each with why: only the receiver's own grant reads intake's stores.
var intakeGrants = map[string]string{
	"IntakeReceiver": "puts and deletes body objects, whose stream-wide message get can read any body-stream message",
}

// deliveryStoreReaches is each way grant can read intake's stored bytes: a subscribe allow entry
// that admits a subject one of intakeCarriers covers, unless a deny entry refuses every such
// subject, and a publish allow entry that admits one of intakeStreamReads, unless a deny entry
// refuses that call whole. Two entries collide by nats-server's own rule for two subjects one
// literal subject could both match (SubjectsCollide).
func deliveryStoreReaches(grant natsgrant.Permissions) []string {
	var found []string
	for _, carrier := range intakeCarriers {
		if slices.ContainsFunc(grant.SubscribeDeny, func(deny string) bool { return bus.SubjectContains(deny, carrier) }) {
			continue
		}
		for _, allow := range grant.Subscribe {
			subject, _, _ := strings.Cut(allow, " ")
			if natsserver.SubjectsCollide(subject, carrier) {
				found = append(found, fmt.Sprintf("subscribes %s, which reaches %s", allow, carrier))
			}
		}
	}
	for _, read := range intakeStreamReads() {
		if slices.ContainsFunc(grant.PublishDeny, func(deny string) bool { return bus.SubjectContains(deny, read) }) {
			continue
		}
		for _, allow := range grant.Publish {
			if natsserver.SubjectsCollide(allow, read) {
				found = append(found, fmt.Sprintf("publishes %s, which reaches %s", allow, read))
			}
		}
	}
	return found
}

// The receiver grant reads intake's stored bytes. The provisioning grant can create the
// two route durables; NATS also accepts push configuration on those create endpoints.
// Topology and unrelated grants must hold no other way to read the bytes. This walk covers
// new grants, and the controls show that it detects broad grants and respects explicit denies.
// If this test fails because it is brittle, delete it.
func TestNoSessionOrDaemonGrantReadsTheDeliveryStore(t *testing.T) {
	grants := grantTable(t)
	require.NotEmpty(t, grants, "the grant table lists no grant, so the walk read nothing")
	walked := 0
	for _, call := range slices.Sorted(maps.Keys(grants)) {
		name, _, _ := strings.Cut(call, "(")
		if _, own := intakeGrants[name]; own {
			continue
		}
		walked++
		t.Run(call, func(t *testing.T) {
			grant := grants[call]
			if call == "Topology()" {
				grant.Publish = slices.DeleteFunc(slices.Clone(grant.Publish), func(subject string) bool {
					switch subject {
					case "$JS.API.CONSUMER.CREATE.ENVOY_INTAKE_DELIVERIES.envoy-intake-github",
						"$JS.API.CONSUMER.CREATE.ENVOY_INTAKE_DELIVERIES.envoy-intake-github.>",
						"$JS.API.CONSUMER.CREATE.ENVOY_INTAKE_DELIVERIES.envoy-intake-slack",
						"$JS.API.CONSUMER.CREATE.ENVOY_INTAKE_DELIVERIES.envoy-intake-slack.>":
						return true
					}
					return false
				})
			}
			if found := deliveryStoreReaches(grant); len(found) > 0 {
				t.Errorf("%s reads webhook intake's stored bytes:\n%s", call, strings.Join(found, "\n"))
			}
		})
	}
	require.NotZero(t, walked, "every row of the grant table is an intake program's own, so the walk held none")
	t.Run("control: a grant of every subject reaches each carrier and each read", func(t *testing.T) {
		found := deliveryStoreReaches(natsgrant.Permissions{Publish: []string{">"}, Subscribe: []string{">"}})
		require.Len(t, found, len(intakeCarriers)+len(intakeStreamReads()), "%q", found)
	})
	t.Run("control: a deny entry over a carrier refuses it", func(t *testing.T) {
		denied := natsgrant.Permissions{Subscribe: []string{bus.IntakeDeliverySubjects + ".>"}, SubscribeDeny: []string{bus.IntakeDeliverySubjects + ".>"}}
		require.Empty(t, deliveryStoreReaches(denied))
		d := delivery.Delivery{Route: delivery.GitHub, SenderID: "72d3162e-cc78-11e3-81ab-4c9367dc0958", Digest: strings.Repeat("a", 64)}
		identity, err := d.Identity()
		require.NoError(t, err)
		attempt := delivery.Subject(identity, "attempt-1")
		require.NotEmpty(t, deliveryStoreReaches(natsgrant.Permissions{Subscribe: []string{attempt}}), "a subscribe of %s", attempt)
	})
}
