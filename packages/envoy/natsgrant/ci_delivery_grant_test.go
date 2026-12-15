package natsgrant_test

import (
	"strings"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// The calls on Dispatch's CI durable (topology.DispatchCIDeliveryDurable) on the CI events stream:
// the pull and an acknowledgement the CI intake sends, as nats.go's bound pull subscription sends
// them, and the create through which a holder makes or changes the durable. An acknowledgement is
// sent on the subject the server names for one delivery:
// $JS.ACK.<stream>.<durable>.<delivered>.<stream sequence>.<consumer sequence>.<time>.<pending>.
const (
	ciDeliveryPull   = "$JS.API.CONSUMER.MSG.NEXT." + topology.CIEventsStream + "." + topology.DispatchCIDeliveryDurable
	ciDeliveryAck    = "$JS.ACK." + topology.CIEventsStream + "." + topology.DispatchCIDeliveryDurable + ".1.7.3.1796845598000000000.0"
	ciDeliveryCreate = "$JS.API.CONSUMER.CREATE." + topology.CIEventsStream + "." + topology.DispatchCIDeliveryDurable
)

// Of every grant this package builds (grantTable), Dispatch's alone pulls from its CI durable and
// acknowledges what it delivers, and the topology service's alone creates or changes the durable,
// through the create with or without a filter token after the durable's name; no grant holds its
// legacy durable create. So the reader can neither make the durable again nor change its settings,
// and the provisioning reads nothing the durable holds. The controls are the session's grant, which
// holds neither call, and a grant of the whole JetStream API, which holds both.
func TestOnlyDispatchReadsItsCIDurableAndOnlyTheTopologyMakesIt(t *testing.T) {
	t.Parallel()
	creates := []string{
		ciDeliveryCreate,
		ciDeliveryCreate + ".notifications.ci.*.*.workflow_job",
	}
	legacyCreate := "$JS.API.CONSUMER.DURABLE.CREATE." + topology.CIEventsStream + "." + topology.DispatchCIDeliveryDurable
	for name, grant := range grantTable(t) {
		t.Run(name, func(t *testing.T) {
			dispatch := strings.HasPrefix(name, "Dispatch(")
			require.Equal(t, dispatch, publishes(grant, ciDeliveryPull), "%s publishes %s", name, ciDeliveryPull)
			require.Equal(t, dispatch, publishes(grant, ciDeliveryAck), "%s publishes %s", name, ciDeliveryAck)
			for _, create := range creates {
				require.Equal(t, name == "Topology()", publishes(grant, create), "%s publishes %s", name, create)
			}
			require.False(t, publishes(grant, legacyCreate), "%s publishes %s", name, legacyCreate)
		})
	}
	t.Run("controls", func(t *testing.T) {
		require.False(t, publishes(natsgrant.SessionPattern(), ciDeliveryPull))
		whole := natsgrant.Permissions{Publish: []string{"$JS.API.>", "$JS.ACK.>"}}
		require.True(t, publishes(whole, ciDeliveryPull))
		require.True(t, publishes(whole, ciDeliveryAck))
		require.True(t, publishes(whole, ciDeliveryCreate))
	})
}

// Dispatch's grant holds the CI intake's binding and nothing else of the CI events stream: no
// publish entry of it collides, by nats-server's own rule for two subjects one literal subject could
// both match (SubjectsCollide), with a create, an info, a delete, a pause or a leader step-down of
// any consumer of the stream, the pull or the acknowledgement of another of its consumers, a read
// or delete of a stored message, the stream's own calls, or its consumer lists. Of every grant
// (grantTable), Dispatch's alone subscribes the CI intake's own inbox prefix under the reply root
// (DispatchCIInbox), where its pulls are answered, and that prefix is outside the shared _INBOX.>
// that every listener, host and daemon user subscribes, the host user that a host's sessions share
// among them. Dispatch subscribes no CI lane subject. The controls are a grant of the whole
// JetStream API, which collides with each of those calls, and the host's grant, which subscribes
// a reply under the shared _INBOX.
func TestDispatchHoldsTheCIIntakesBindingAlone(t *testing.T) {
	t.Parallel()
	stream := topology.CIEventsStream
	other := "event-store"
	forbidden := []string{
		"$JS.API.CONSUMER.CREATE." + stream + ".>",
		"$JS.API.CONSUMER.CREATE." + stream + ".*",
		"$JS.API.CONSUMER.DURABLE.CREATE." + stream + ".*",
		"$JS.API.CONSUMER.INFO." + stream + ".*",
		"$JS.API.CONSUMER.DELETE." + stream + ".*",
		"$JS.API.CONSUMER.PAUSE." + stream + ".*",
		"$JS.API.CONSUMER.LEADER.STEPDOWN." + stream + ".*",
		"$JS.API.CONSUMER.LIST." + stream,
		"$JS.API.CONSUMER.NAMES." + stream,
		"$JS.API.CONSUMER.MSG.NEXT." + stream + "." + other,
		"$JS.ACK." + stream + "." + other + ".>",
		"$JS.API.DIRECT.GET." + stream,
		"$JS.API.DIRECT.GET." + stream + ".>",
		"$JS.API.STREAM.MSG.GET." + stream,
		"$JS.API.STREAM.MSG.DELETE." + stream,
		"$JS.API.STREAM.INFO." + stream,
		"$JS.API.STREAM.CREATE." + stream,
		"$JS.API.STREAM.UPDATE." + stream,
		"$JS.API.STREAM.DELETE." + stream,
		"$JS.API.STREAM.PURGE." + stream,
	}
	for _, id := range []string{"example-host-a", "example-dispatch"} {
		require.Empty(t, collisions(natsgrant.Dispatch(id), forbidden),
			"Dispatch(%q) publishes a call on %s past its CI durable's pull and acknowledgements", id, stream)
	}
	requireTheWholeJetStreamAPICollides(t, forbidden)

	require.Equal(t, "_INBOX_envoy._dispatch_ci", natsgrant.DispatchCIInbox)
	reply := natsgrant.DispatchCIInbox + ".Fq3kZ.7"
	ciLane := contracts.GithubCISubject("acme", "widgets", contracts.GithubWorkflowJob)
	for name, grant := range grantTable(t) {
		t.Run(name, func(t *testing.T) {
			dispatch := strings.HasPrefix(name, "Dispatch(")
			require.Equal(t, dispatch, subscribesPlain(grant, reply), "%s subscribes %s", name, reply)
			if dispatch {
				require.False(t, subscribesPlain(grant, ciLane), "%s subscribes %s", name, ciLane)
			}
		})
	}
	t.Run("controls", func(t *testing.T) {
		require.True(t, subscribesPlain(natsgrant.Host("example-host-a"), "_INBOX.Fq3kZ.7"))
		require.False(t, natsserver.SubjectMatchesFilter(reply, "_INBOX.>"))
		require.True(t, natsserver.SubjectMatchesFilter(reply, natsgrant.ReplyRoot+".>"))
	})
}

// subscribesPlain reports whether grant lets a client hold a plain subscription, one with no queue
// group, to subject: an allow entry without a queue group admits it, and no deny entry overlaps it.
// Unlike subscribes, it reads a grant whose role lanes carry a queue group, an entry that admits
// that group alone and no plain subscription.
func subscribesPlain(grant natsgrant.Permissions, subject string) bool {
	for _, deny := range grant.SubscribeDeny {
		if natsserver.SubjectsCollide(subject, strings.Fields(deny)[0]) {
			return false
		}
	}
	for _, allow := range grant.Subscribe {
		if fields := strings.Fields(allow); len(fields) == 1 && natsserver.SubjectMatchesFilter(subject, fields[0]) {
			return true
		}
	}
	return false
}
