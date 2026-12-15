package natsgrant_test

import (
	"maps"
	"slices"
	"strings"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natsgrant"
)

// revisionsHead is the head whose subject the rows below send and ask about:
// envoy.ci.revisions.o.r.sha (cievidence.HeadSubject).
var revisionsHead = cievidence.Head{Owner: "o", Repo: "r", SHA: "sha"}

// revisionsWriters are the grant functions whose user publishes the CI revisions: the webhook
// listener's two, whose revision loop (internal/cistore, RevisionLoop) publishes each head's
// revision on the head's subject into cievidence.RevisionsStream.
var revisionsWriters = []string{"WebhookListener", "WebhookListenerHost"}

// revisionsClass is what a route of the revisions stream gives its holder: a revision's payload,
// the stream's or a consumer's metadata, or a management operation that reads no payload.
type revisionsClass string

const (
	revisionsPayload    revisionsClass = "payload"
	revisionsMetadata   revisionsClass = "metadata"
	revisionsManagement revisionsClass = "management"
)

// revisionsRoute is one way a client reaches the CI revisions stream (cievidence.RevisionsStream)
// or its subjects (cievidence.RevisionsSubjects): a subscription, or a publish of a JetStream API
// request. subject is every subject of the route, as a pattern, which a grant reaches when one of
// its entries collides with it (revisionsReach); probes are subjects the real-server test sends
// on its payload routes, including the wildcard subscription.
type revisionsRoute struct {
	name      string
	class     revisionsClass
	subscribe bool
	subject   string
	probes    []string
}

// revisionsRoutes are the routes of the revisions stream, in the order the rows read them:
//   - its payload routes, each of which hands its holder a revision's text: a subscription to the
//     revisions' subjects; a consumer's create, in the JetStream API's three forms, which can
//     deliver every revision to a subject of the creator's choosing; a pull of a consumer; the
//     stored-message get and the direct get, by sequence and by subject; a snapshot, which sends
//     every stored revision to its requester; and the stream's create and update, whose
//     configuration can set a republish of every revision to any subject;
//   - its metadata routes: the stream's info, its consumers' names, list and infos, and the
//     account's stream names and list, each of which names the stream, its subjects, its message
//     counts and a consumer's position, and no revision's text;
//   - its management routes, which read no revision: the stream's delete and purge, a stored
//     message's delete, a consumer's delete, and the leader step-down of the stream and of a
//     consumer.
//
// A stream of another name whose configuration sources this one, or a republish set on such a
// stream, also hands its creator the revisions; that reach is every stream create and update a
// grant holds, of any stream, and no route of this stream's names, so it is not a row here.
func revisionsRoutes() []revisionsRoute {
	const (
		stream = cievidence.RevisionsStream
		api    = "$JS.API."
	)
	head := cievidence.HeadSubject(revisionsHead)
	payload := func(name, subject string, probes ...string) revisionsRoute {
		if len(probes) == 0 {
			probes = []string{subject}
		}
		return revisionsRoute{name: name, class: revisionsPayload, subject: subject, probes: probes}
	}
	other := func(class revisionsClass, name, subject string) revisionsRoute {
		return revisionsRoute{name: name, class: class, subject: subject}
	}
	subscription := payload("subscription", cievidence.RevisionsSubjects, cievidence.RevisionsSubjects, head)
	subscription.subscribe = true
	return []revisionsRoute{
		subscription,
		payload("consumer create", api+"CONSUMER.CREATE."+stream),
		payload("named consumer create", api+"CONSUMER.CREATE."+stream+".>",
			api+"CONSUMER.CREATE."+stream+".probe", api+"CONSUMER.CREATE."+stream+".probe."+head),
		payload("durable create", api+"CONSUMER.DURABLE.CREATE."+stream+".*", api+"CONSUMER.DURABLE.CREATE."+stream+".probe"),
		payload("pull", api+"CONSUMER.MSG.NEXT."+stream+".*", api+"CONSUMER.MSG.NEXT."+stream+"."+revisionsReader),
		payload("stored-message get", api+"STREAM.MSG.GET."+stream),
		payload("direct get", api+"DIRECT.GET."+stream),
		payload("direct get by subject", api+"DIRECT.GET."+stream+".>", api+"DIRECT.GET."+stream+"."+head),
		payload("snapshot", api+"STREAM.SNAPSHOT."+stream),
		payload("stream update", api+"STREAM.UPDATE."+stream),
		payload("stream create", api+"STREAM.CREATE."+stream),
		other(revisionsMetadata, "stream info", api+"STREAM.INFO."+stream),
		other(revisionsMetadata, "consumer info", api+"CONSUMER.INFO."+stream+".*"),
		other(revisionsMetadata, "consumer names", api+"CONSUMER.NAMES."+stream),
		other(revisionsMetadata, "consumer list", api+"CONSUMER.LIST."+stream),
		other(revisionsMetadata, "stream names", api+"STREAM.NAMES"),
		other(revisionsMetadata, "stream list", api+"STREAM.LIST"),
		other(revisionsManagement, "stream delete", api+"STREAM.DELETE."+stream),
		other(revisionsManagement, "stream purge", api+"STREAM.PURGE."+stream),
		other(revisionsManagement, "message delete", api+"STREAM.MSG.DELETE."+stream),
		other(revisionsManagement, "consumer delete", api+"CONSUMER.DELETE."+stream+".*"),
		other(revisionsManagement, "stream leader step-down", api+"STREAM.LEADER.STEPDOWN."+stream),
		other(revisionsManagement, "consumer leader step-down", api+"CONSUMER.LEADER.STEPDOWN."+stream+".*"),
	}
}

// revisionsReader is the durable consumer the real-server test makes on the stream, which keeps
// each revision stored under the stream's interest retention and which its pull probes name.
const revisionsReader = "reader"

// revisionsServices are the grant functions that may hold a payload route of the revisions stream:
// Dispatch's, its application reader's, and the root's management and recovery identities, the
// operator's (Operator), the leader step-down service's (StepDown) and the provisioning Job's
// (Topology), each with its own operations alone. No other grant may hold one.
var revisionsServices = []string{"Dispatch", "Operator", "StepDown", "Topology"}

// revisionsReaders are the routes of revisionsRoutes each grant holds, keyed by grantTable's call
// or, for a grant whose rows differ only in their machine id, by its function's name. A grant with
// no row here holds none. The monitoring identities, the measurement job (Measure) and the
// JetStream reader (JSRead), hold every metadata route and no payload one. The held operator holds
// the account's stream names and list, the stream's consumer list, and the stream's and its
// consumers' delete, which its census of undeclared streams and consumers sends; its other phases
// and the leader step-down service hold none. The provisioning Job's identity (Topology) holds the
// stream's info, create and update, and the info and create of the one durable the topology
// declares on it, Dispatch's (topology.DispatchCIRevisionsDurable): the stream's create and update
// and that durable's create are payload routes, since a configuration of the caller's choosing can
// republish or deliver every revision, which Topology's comment in natsgrant.go names and which only
// that Job's service account holds. Every set built on listenerGrant (Listener, ListenerHost,
// WebhookListener, WebhookListenerHost, Host, Dispatch and Edge) holds the account's stream names,
// which a bucket write and a stored publish read after a stream-not-found answer (natsgrant.go,
// listenerGrant's comment): a metadata route that names this stream and no revision's text. The
// webhook listener's two also hold the stream's info, which its revision loop reads around each
// publish (internal/cistore, RevisionLoop.publish) to count a revision only into a stream with a
// consumer, and which names no revision's text. No set holds another route. Dispatch holds no
// other route at this head: the change that gives Dispatch its durable on the stream
// (cievidence.DispatchDurable) writes that durable's routes in this row.
var revisionsReaders = map[string][]string{
	"Dispatch":            {"stream names"},
	"Listener":            {"stream names"},
	"ListenerHost":        {"stream names"},
	"WebhookListener":     {"stream names", "stream info"},
	"WebhookListenerHost": {"stream names", "stream info"},
	"Host":                {"stream names"},
	"Edge":                {"stream names"},
	"Operator(released)":  nil,
	"Operator(prepare)":   nil,
	"Operator(held)":      {"stream names", "stream list", "consumer list", "stream delete", "consumer delete"},
	"StepDown()":          nil,
	"Measure()":           {"stream info", "consumer info", "consumer names", "consumer list", "stream names", "stream list"},
	"JSRead()":            {"stream info", "consumer info", "consumer names", "consumer list", "stream names", "stream list"},
	"Topology()":          {"stream info", "stream create", "stream update", "consumer info", "named consumer create"},
}

// revisionsReach is the entry of grant that reaches route, or "" for none: an allow entry of
// route's direction whose subject, with any queue group after a space cut off, one literal subject
// of route's could match (nats-server's SubjectsCollide), unless a deny entry of that direction
// covers every subject of route's (bus.SubjectContains). Any overlap reads as reach, the stricter
// answer: nats-server admits a subscription to a.> under the allow entry a.* (Edge's comment), and
// an entry with a queue group admits a subscription in that group, whose deliveries carry the
// stream's subjects as any other subscription's do.
func revisionsReach(grant natsgrant.Permissions, route revisionsRoute) string {
	allow, deny := grant.Publish, grant.PublishDeny
	if route.subscribe {
		allow, deny = grant.Subscribe, grant.SubscribeDeny
	}
	for _, entry := range deny {
		if fields := strings.Fields(entry); len(fields) > 0 && bus.SubjectContains(fields[0], route.subject) {
			return ""
		}
	}
	for _, entry := range allow {
		if fields := strings.Fields(entry); len(fields) > 0 && natsserver.SubjectsCollide(fields[0], route.subject) {
			return entry
		}
	}
	return ""
}

// Only the webhook listener's grants, WebhookListener (the auth service's webhook-listener kind)
// and WebhookListenerHost (a gcp:NatsHub user with listenerMachineId and githubWebhook), publish
// the CI revisions: every grant function of the package, found from its source
// (requireTheGrantTableNamesEveryGrant), is asked with publishes whether it admits a publish on
// envoy.ci.revisions.o.r.sha. The webhook listener's must, on every head's subject
// (cievidence.RevisionsSubjects) with no deny entry over any of them; every other must not, and
// holds no publish entry that any head's subject matches. A consumer of the stream takes the
// revision on a head's subject as that head's record, so a revision another grant could publish
// would read as the webhook listener's. The controls show the matcher finds a wide entry and a
// narrow one, and reads a deny as a refusal.
func TestOnlyTheWebhookListenerPublishesTheCIRevisions(t *testing.T) {
	subject := cievidence.HeadSubject(revisionsHead)
	require.Equal(t, "envoy.ci.revisions.o.r.sha", subject)
	require.Equal(t, "envoy.ci.revisions.>", cievidence.RevisionsSubjects)
	every := revisionsRoute{name: "a publish on every head's subject", subject: cievidence.RevisionsSubjects}
	grants := grantTable(t)
	requireTheGrantTableNamesEveryGrant(t, grants)
	for call, grant := range grants {
		writer := slices.Contains(revisionsWriters, grantFunction(call))
		t.Run(call, func(t *testing.T) {
			if got := publishes(grant, subject); got != writer {
				t.Fatalf("%s publishes %s = %t, want %t (publish deny %q)", call, subject, got, writer, grant.PublishDeny)
			}
			if !writer {
				require.Empty(t, revisionsReach(grant, every), "%s holds a publish entry some head's subject matches", call)
				return
			}
			require.True(t, slices.ContainsFunc(grant.Publish, func(entry string) bool { return bus.SubjectContains(entry, cievidence.RevisionsSubjects) }),
				"%s publishes no entry that holds every head's subject, %s", call, cievidence.RevisionsSubjects)
			for _, entry := range grant.PublishDeny {
				require.False(t, natsserver.SubjectsCollide(entry, cievidence.RevisionsSubjects), "%s denies %q, which some head's subject matches", call, entry)
			}
		})
	}
	t.Run("control: the matcher finds a wide entry, a narrow one and a deny", func(t *testing.T) {
		for _, entry := range []string{">", "envoy.>", "envoy.ci.revisions.*.*.*", "envoy.ci.revisions.o.>"} {
			require.Equal(t, entry, revisionsReach(natsgrant.Permissions{Publish: []string{"notifications.>", entry}}, every), "the entry %q", entry)
		}
		require.True(t, publishes(natsgrant.Permissions{Publish: []string{">"}}, subject))
		denied := natsgrant.Permissions{Publish: []string{">"}, PublishDeny: []string{"envoy.ci.revisions.>"}}
		require.False(t, publishes(denied, subject))
		require.Empty(t, revisionsReach(denied, every))
		require.Empty(t, revisionsReach(natsgrant.Permissions{Publish: []string{"notifications.>", "envoy.ci.state.>"}}, every))
	})
}

// Every grant is inventoried from source and checked against the exact named-route matrix.
// Ordinary grants hold no payload route. Measure and JSRead keep metadata reads; the held
// Operator keeps only its existing management operations, and the provisioning Job's identity
// (Topology) only the stream's and Dispatch's durable's declared ones. Dispatch has no reader
// grant yet.
// Removing an expected management operation also fails the matrix.
//
// The controls check broad API permissions, queue subscriptions and denies. The companion
// TestCIRevisionsReaderIsolationIncludesAccountImports in infra/core exercises the direct routes
// and shared-inbox isolation on a real server built from production's authorization renderer.
func TestOnlyServicesReadTheCIRevisions(t *testing.T) {
	routes := revisionsRoutes()
	byName := map[string]revisionsRoute{}
	for _, route := range routes {
		require.NotContains(t, byName, route.name, "two routes are named %q", route.name)
		byName[route.name] = route
	}
	for row, names := range revisionsReaders {
		for _, name := range names {
			route, ok := byName[name]
			require.True(t, ok, "revisionsReaders gives %s the route %q, which revisionsRoutes does not hold", row, name)
			if route.class == revisionsPayload {
				require.Contains(t, revisionsServices, grantFunction(row), "revisionsReaders gives %s the payload route %q", row, name)
			}
		}
	}
	grants := grantTable(t)
	requireTheGrantTableNamesEveryGrant(t, grants)
	for call, grant := range grants {
		want, listed := revisionsReaders[call]
		if !listed {
			want = revisionsReaders[grantFunction(call)]
		}
		t.Run(call, func(t *testing.T) {
			reached := map[string]string{}
			for _, route := range routes {
				if entry := revisionsReach(grant, route); entry != "" {
					reached[route.name] = entry
				}
			}
			require.ElementsMatch(t, want, slices.Collect(maps.Keys(reached)),
				"%s reaches these routes of %s, each through the entry beside it: %v", call, cievidence.RevisionsStream, reached)
		})
	}
	t.Run("control: the matcher finds every route and reads a deny", func(t *testing.T) {
		api := natsgrant.Permissions{Publish: []string{"$JS.API.>"}, Subscribe: []string{"_INBOX.>"}}
		for _, route := range routes {
			want := "$JS.API.>"
			if route.subscribe {
				want = ""
			}
			require.Equal(t, want, revisionsReach(api, route), "a grant of the whole JetStream API on %s", route.name)
		}
		subscription := byName["subscription"]
		for _, entry := range []string{">", "envoy.ci.revisions.*", "envoy.ci.revisions.o.r.sha", "envoy.ci.revisions.> some-queue"} {
			require.Equal(t, entry, revisionsReach(natsgrant.Permissions{Subscribe: []string{"_INBOX.>", entry}}, subscription), "the subscribe entry %q", entry)
		}
		denied := natsgrant.Permissions{Subscribe: []string{">"}, SubscribeDeny: []string{"envoy.ci.>"}}
		require.Empty(t, revisionsReach(denied, subscription))
		require.Empty(t, revisionsReach(natsgrant.Permissions{Publish: []string{"$JS.API.STREAM.INFO.*"}}, byName["stored-message get"]))
	})
}
