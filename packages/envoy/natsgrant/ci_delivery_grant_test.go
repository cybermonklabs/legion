package natsgrant_test

import (
	"slices"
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
// them, the create through which a holder makes or changes the durable, and the three reads the
// intake replays lost deliveries with: the durable's info, the stream's info and a stored-message
// get of the stream. An acknowledgement is sent on the subject the server names for one delivery:
// $JS.ACK.<stream>.<durable>.<delivered>.<stream sequence>.<consumer sequence>.<time>.<pending>.
const (
	ciDeliveryPull   = "$JS.API.CONSUMER.MSG.NEXT." + topology.CIEventsStream + "." + topology.DispatchCIDeliveryDurable
	ciDeliveryAck    = "$JS.ACK." + topology.CIEventsStream + "." + topology.DispatchCIDeliveryDurable + ".1.7.3.1796845598000000000.0"
	ciDeliveryCreate = "$JS.API.CONSUMER.CREATE." + topology.CIEventsStream + "." + topology.DispatchCIDeliveryDurable
	ciDeliveryInfo   = "$JS.API.CONSUMER.INFO." + topology.CIEventsStream + "." + topology.DispatchCIDeliveryDurable
	ciEventsInfo     = "$JS.API.STREAM.INFO." + topology.CIEventsStream
	ciEventsGet      = "$JS.API.STREAM.MSG.GET." + topology.CIEventsStream
)

// Of every grant this package builds (grantTable), Dispatch's alone pulls from its CI durable,
// acknowledges what it delivers and reads a stored message of the CI events stream, and the
// topology service's alone creates or changes the durable, through the create with or without a
// filter token after the durable's name; no grant holds its legacy durable create. So the reader
// can neither make the durable again nor change its settings, and the provisioning reads nothing the
// durable holds. The durable's info is Dispatch's beside the grants that read every declared
// durable's: the topology service's and the two JetStream readers', JSRead's and Measure's. The
// stream's info is theirs too, and the webhook listener's, which reads it to tell a stream in a
// leader change from a gone one. The controls are the session's grant, which holds none of the
// calls, and a grant of the whole JetStream API, which holds each.
func TestOnlyDispatchReadsItsCIDurableAndOnlyTheTopologyMakesIt(t *testing.T) {
	t.Parallel()
	creates := []string{
		ciDeliveryCreate,
		ciDeliveryCreate + ".notifications.ci.*.*.workflow_job",
	}
	legacyCreate := "$JS.API.CONSUMER.DURABLE.CREATE." + topology.CIEventsStream + "." + topology.DispatchCIDeliveryDurable
	readers := map[string]bool{"Topology()": true, "JSRead()": true, "Measure()": true}
	for name, grant := range grantTable(t) {
		t.Run(name, func(t *testing.T) {
			dispatch := strings.HasPrefix(name, "Dispatch(")
			webhook := strings.HasPrefix(name, "WebhookListener(") || strings.HasPrefix(name, "WebhookListenerHost(")
			require.Equal(t, dispatch, publishes(grant, ciDeliveryPull), "%s publishes %s", name, ciDeliveryPull)
			require.Equal(t, dispatch, publishes(grant, ciDeliveryAck), "%s publishes %s", name, ciDeliveryAck)
			require.Equal(t, dispatch, publishes(grant, ciEventsGet), "%s publishes %s", name, ciEventsGet)
			require.Equal(t, dispatch || readers[name], publishes(grant, ciDeliveryInfo), "%s publishes %s", name, ciDeliveryInfo)
			require.Equal(t, dispatch || readers[name] || webhook, publishes(grant, ciEventsInfo), "%s publishes %s", name, ciEventsInfo)
			for _, create := range creates {
				require.Equal(t, name == "Topology()", publishes(grant, create), "%s publishes %s", name, create)
			}
			require.False(t, publishes(grant, legacyCreate), "%s publishes %s", name, legacyCreate)
		})
	}
	t.Run("controls", func(t *testing.T) {
		whole := natsgrant.Permissions{Publish: []string{"$JS.API.>", "$JS.ACK.>"}}
		for _, call := range []string{ciDeliveryPull, ciDeliveryAck, ciDeliveryCreate, ciDeliveryInfo, ciEventsInfo, ciEventsGet} {
			require.False(t, publishes(natsgrant.SessionPattern(), call), "SessionPattern() publishes %s", call)
			require.True(t, publishes(whole, call), "the whole JetStream API publishes %s", call)
		}
	})
}

// Dispatch's grant holds the CI intake's binding and its three replay reads, and nothing else of the
// CI events stream: no publish entry of it collides, by nats-server's own rule for two subjects one
// literal subject could both match (SubjectsCollide), with a create, a delete, a pause or a leader
// step-down of any consumer of the stream, the info, the pull or the acknowledgement of another of
// its consumers, a direct get or a delete of a stored message, the stream's own writes, or its
// consumer lists, nor with the stream info or the stored-message get of another stream, the CI
// revisions stream, of which Dispatch reads nothing. Each read widened past its durable or its
// stream, to every durable of the stream or to every stream, collides with the call it would then
// admit. Of every grant (grantTable), Dispatch's alone subscribes the CI intake's own inbox prefix
// under the reply root (DispatchCIInbox), where its pulls and reads are answered, and that prefix
// is outside the shared _INBOX.> that every listener, host and daemon user subscribes, the host
// user that a host's sessions share among them. Dispatch subscribes no CI lane subject. The
// controls are a grant of the whole JetStream API, which collides with each of those calls, and
// the host's grant, which subscribes a reply under the shared _INBOX.
func TestDispatchHoldsTheCIIntakesBindingAlone(t *testing.T) {
	t.Parallel()
	stream := topology.CIEventsStream
	other := "event-store"
	otherStream := topology.CIRevisionsStream
	forbidden := []string{
		"$JS.API.CONSUMER.CREATE." + stream + ".>",
		"$JS.API.CONSUMER.CREATE." + stream + ".*",
		"$JS.API.CONSUMER.DURABLE.CREATE." + stream + ".*",
		"$JS.API.CONSUMER.INFO." + stream + "." + other,
		"$JS.API.CONSUMER.DELETE." + stream + ".*",
		"$JS.API.CONSUMER.PAUSE." + stream + ".*",
		"$JS.API.CONSUMER.LEADER.STEPDOWN." + stream + ".*",
		"$JS.API.CONSUMER.LIST." + stream,
		"$JS.API.CONSUMER.NAMES." + stream,
		"$JS.API.CONSUMER.MSG.NEXT." + stream + "." + other,
		"$JS.ACK." + stream + "." + other + ".>",
		"$JS.API.DIRECT.GET." + stream,
		"$JS.API.DIRECT.GET." + stream + ".>",
		"$JS.API.STREAM.MSG.DELETE." + stream,
		"$JS.API.STREAM.CREATE." + stream,
		"$JS.API.STREAM.UPDATE." + stream,
		"$JS.API.STREAM.DELETE." + stream,
		"$JS.API.STREAM.PURGE." + stream,
		"$JS.API.STREAM.INFO." + otherStream,
		"$JS.API.STREAM.MSG.GET." + otherStream,
	}
	for _, id := range []string{"example-host-a", "example-dispatch"} {
		require.Empty(t, collisions(natsgrant.Dispatch(id), forbidden),
			"Dispatch(%q) publishes a call on %s past its CI durable's pull, acknowledgements and replay reads", id, stream)
	}
	requireTheWholeJetStreamAPICollides(t, forbidden)
	t.Run("control: each read widened", func(t *testing.T) {
		for _, mutant := range []struct{ held, widened, admits string }{
			{ciDeliveryInfo, "$JS.API.CONSUMER.INFO." + stream + ".*", "$JS.API.CONSUMER.INFO." + stream + "." + other},
			{ciEventsInfo, "$JS.API.STREAM.INFO.*", "$JS.API.STREAM.INFO." + otherStream},
			{ciEventsGet, "$JS.API.STREAM.MSG.GET.*", "$JS.API.STREAM.MSG.GET." + otherStream},
		} {
			grant := natsgrant.Dispatch("example-dispatch")
			i := slices.Index(grant.Publish, mutant.held)
			require.GreaterOrEqual(t, i, 0, "Dispatch's grant holds no %s", mutant.held)
			grant.Publish[i] = mutant.widened
			require.Contains(t, collisions(grant, forbidden), mutant.widened+" collides with "+mutant.admits)
		}
	})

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
