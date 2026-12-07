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

// The subjects that carry webhook intake's stored bytes, each as the pattern of every subject a
// subscription under it could take: the delivery subjects, the body store's chunk and meta
// subjects, the held bucket's keys, and each intake program's reply inbox, where a JetStream
// read's answer comes back.
var intakeCarriers = []string{
	natsgrant.IntakeDeliverySubjects + ".>",
	"$O." + natsgrant.IntakeBodiesBucket + ".>",
	"$KV." + natsgrant.IntakeHeldBucket + ".>",
	natsgrant.IntakeReceiverInbox + ".>",
	natsgrant.IntakeProcessorInbox + ".>",
}

// intakeStreams are the streams behind those subjects: the delivery stream, the body store's and
// the held bucket's.
var intakeStreams = []string{
	natsgrant.IntakeDeliveriesStream,
	"OBJ_" + natsgrant.IntakeBodiesBucket,
	"KV_" + natsgrant.IntakeHeldBucket,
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
// each with why: only the two intake programs' own grants read intake's stores. It is empty until
// natsgrant.IntakeReceiver and natsgrant.IntakeProcessor join the table.
var intakeGrants = map[string]string{}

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

// No grant a session, a host, a daemon, an edge listener, Dispatch, a listener, the measure job,
// the read-only reader or any other client but the two intake programs connects with can read the
// delivery stream, the body store or the held bucket (R2 of dispatch://INFRA-8421): none may
// subscribe a subject under envoy.intake.deliveries, $O.envoy_intake_bodies or
// $KV.envoy_intake_held, or either intake program's reply inbox, and none may publish a JetStream
// call that reads ENVOY_INTAKE_DELIVERIES, OBJ_envoy_intake_bodies or KV_envoy_intake_held. It
// walks every row of grantTable but intakeGrants', so a grant added later is held to it with no
// edit here. A stream create or update whose configuration copies one of those streams is R2's
// too, and INFRA-7052's s-grant-cut tests hold it. The controls are a grant of every subject, which
// reaches each carrier and each read, and one deny entry over a carrier, which refuses it.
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
			if found := deliveryStoreReaches(grants[call]); len(found) > 0 {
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
		denied := natsgrant.Permissions{Subscribe: []string{natsgrant.IntakeDeliverySubjects + ".>"}, SubscribeDeny: []string{natsgrant.IntakeDeliverySubjects + ".>"}}
		require.Empty(t, deliveryStoreReaches(denied))
		attempt := delivery.Subject(delivery.GitHub, "72d3162e-cc78-11e3-81ab-4c9367dc0958", "attempt-1")
		require.NotEmpty(t, deliveryStoreReaches(natsgrant.Permissions{Subscribe: []string{attempt}}), "a subscribe of %s", attempt)
	})
}
