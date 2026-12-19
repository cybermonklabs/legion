//go:build unix

package natsgrant_test

import (
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// streamConfigurations is each publish entry of grant that admits the create, the update or the
// restore of a stream: an entry that collides, by nats-server's own rule for two subjects one
// literal subject could both match (SubjectsCollide), with one of those calls on any stream, and
// that no deny entry of grant covers whole (admits). Each of the three carries a configuration of
// the caller's choosing, and the server acts on a republish or a source in it with no client: a
// republish into notifications.ci. has the CI events stream store what the stream stores, whatever
// the caller's publish deny.
func streamConfigurations(grant natsgrant.Permissions) []string {
	var found []string
	for _, entry := range grant.Publish {
		configures := slices.ContainsFunc([]string{"CREATE", "UPDATE", "RESTORE"}, func(call string) bool {
			return natsserver.SubjectsCollide(entry, "$JS.API.STREAM."+call+".*")
		})
		if configures && !admits(grant.PublishDeny, entry) {
			found = append(found, entry)
		}
	}
	return found
}

// streamOwners are the rows of grantTable that may create, update or restore a stream, each the
// grant of a program that makes or changes a stream it declares: the listeners that own the
// notification stream (cmd/listener's connectListenerBus, bus.ConnectOwningStream) and open their
// buckets with bus.EnsureKeyValue, whose keeper raises them, as Listener, ListenerHost,
// WebhookListener and WebhookListenerHost hold them, the webhook listener's also creating the CI
// events stream; Dispatch, whose user the listener beside envoy-dispatch shares and whose server
// opens the webhook redelivery bucket; the topology service (Topology), which makes the stores
// topology declares; and the operator inside a writer hold (Operator(held)).
func streamOwners() map[string]bool {
	owners := map[string]bool{"Topology()": true, "Operator(held)": true}
	for _, id := range []string{"example-host-a", "example-dispatch", "example-hub"} {
		for _, grant := range []string{"Listener", "ListenerHost", "WebhookListener", "WebhookListenerHost", "Dispatch"} {
			owners[grant+"("+id+")"] = true
		}
	}
	return owners
}

// Only a stream's owners (streamOwners) may create, update or restore a stream, so only they can
// give one a republish into the CI lane. Every other row of grantTable holds none of those calls:
// Host above all, the grant of the user every session on a host shares, and the edge listener's,
// the daemon's, a session's and the readers'. A row that gains such a call, or an owner that
// loses its last, fails here naming it. The control is the reader itself: a wildcard over the
// JetStream API or over the call's token, and each call by name, count; a stream's info, purge or
// snapshot, a consumer's create, a notification topic and an entry a deny covers whole do not.
func TestOnlyAStreamsOwnersMayCreateUpdateOrRestoreIt(t *testing.T) {
	owners, grants := streamOwners(), grantTable(t)
	for name := range owners {
		require.Contains(t, grants, name, "grantTable lists no %s, so this walk would not read it", name)
	}
	for name, grant := range grants {
		found := streamConfigurations(grant)
		if owners[name] {
			require.NotEmpty(t, found, "%s owns a stream and holds no create, update or restore of one: drop it from streamOwners", name)
			continue
		}
		require.Empty(t, found, "%s may create, update or restore a stream, so it can give one a republish into %s>", name, contracts.CITopicPrefix)
	}
	t.Run("control: the reader", func(t *testing.T) {
		counted := []string{
			"$JS.API.>",
			"$JS.API.STREAM.*.KV_example",
			"$JS.API.STREAM.CREATE.ENVOY_NOTIFICATIONS",
			"$JS.API.STREAM.UPDATE.KV_example",
			"$JS.API.STREAM.RESTORE.KV_example",
		}
		require.Equal(t, counted, streamConfigurations(natsgrant.Permissions{
			Publish: append(slices.Clone(counted),
				"$JS.API.STREAM.INFO.KV_example",
				"$JS.API.STREAM.PURGE.KV_example",
				"$JS.API.STREAM.SNAPSHOT.KV_example",
				"$JS.API.CONSUMER.CREATE.KV_example.>",
				"notifications.>",
				"$JS.API.STREAM.UPDATE.KV_denied",
			),
			PublishDeny: []string{"$JS.API.STREAM.UPDATE.KV_denied"},
		}))
	})
}

// streamCall is what the server did with one stream create or update a user sent: answered it
// through the JetStream API, failed naming its error when that answer was one, or refused its
// publish by name.
type streamCall struct {
	answered bool
	failed   *natsgo.APIError
	refused  bool
}

func (c streamCall) String() string {
	switch {
	case c.refused:
		return "refused by name"
	case c.failed != nil:
		return "answered with the error " + c.failed.Error()
	default:
		return "answered"
	}
}

// callStream sends body on subject, a stream create or update, as role's connection conn, with
// its reply under inbox, a prefix role's grant subscribes, and returns what the server did: its
// answer, or its refusal of the publish, a permissions violation naming subject on refusals.
// Another asynchronous error is logged and waited past. A call that draws neither fails the test
// at its bound.
func callStream(t *testing.T, role string, conn *natsgo.Conn, refusals <-chan error, inbox, subject string, body []byte) streamCall {
	t.Helper()
	answers := make(chan *natsgo.Msg, 1)
	sub, err := conn.ChanSubscribe(inbox, answers)
	if err != nil {
		t.Fatalf("%s: subscribe %s: %v", role, inbox, err)
	}
	defer sub.Unsubscribe()
	ctx := testnats.Context(t)
	if err := conn.FlushWithContext(ctx); err != nil {
		t.Fatalf("%s: flush: %v", role, err)
	}
	if err := conn.PublishRequest(subject, inbox, body); err != nil {
		t.Fatalf("%s: request %s: %v", role, subject, err)
	}
	for {
		select {
		case msg := <-answers:
			var answer ciEventsAnswer
			if err := json.Unmarshal(msg.Data, &answer); err != nil {
				t.Fatalf("%s: decode the answer to %s %q: %v", role, subject, msg.Data, err)
			}
			return streamCall{answered: true, failed: answer.Error}
		case err := <-refusals:
			if errors.Is(err, natsgo.ErrPermissionViolation) && strings.Contains(err.Error(), `Publish to "`+subject+`"`) {
				return streamCall{refused: true}
			}
			t.Logf("%s: another asynchronous error: %v", role, err)
		case <-ctx.Done():
			t.Fatalf("%s: %s drew neither an answer nor a refusal: %v", role, subject, ctx.Err())
		}
	}
}

// configJSON is config as a stream create or update carries it.
func configJSON(t *testing.T, config natsgo.StreamConfig) []byte {
	t.Helper()
	body, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// streamBodies are the bodies stream holds, oldest first, as the administrator's JetStream client
// js reads them, and whether the read answered.
func streamBodies(t *testing.T, js natsgo.JetStreamContext, stream string) ([]string, bool) {
	t.Helper()
	info, err := js.StreamInfo(stream)
	if err != nil {
		return nil, false
	}
	var bodies []string
	for seq := info.State.FirstSeq; info.State.Msgs > 0 && seq <= info.State.LastSeq; seq++ {
		msg, err := js.GetMsg(stream, seq)
		if err != nil {
			return nil, false
		}
		bodies = append(bodies, string(msg.Data))
	}
	return bodies, true
}

// On a real nats-server holding the CI events stream as its topology row declares it, the
// notification stream (bus.Stream, on the agent subjects alone) as the listener's user creates it,
// and the interest bucket, each user whose grant may not configure a stream asks the server to
// give a stream it can see a republish onto the CI lane, as the request it would send: an update
// of the notification stream and of the interest bucket's stream, and a create of the last-seen
// bucket's stream, which the server lacks and its grant writes, each carrying a republish of the
// stream's subjects onto notifications.ci.workflow_job.>. The users are the one every session on a
// host shares (Host), an edge listener's, a Legion daemon's and the JetStream reader's, which reads
// every stream's info. The server refuses each call by name. Each user then writes what its grant
// lets it write to those streams' subjects; the interest bucket stores its write, so a republish
// would have carried it, and the CI events stream stores none of them.
//
// The control is the listener's user, which owns the notification stream and the buckets its
// listener opens: its create and its update of the notification stream are answered, and so is
// its update of the interest bucket's stream that adds the same republish, after which the key it
// writes is the one message the CI events stream holds. So the read of the CI events stream sees
// a republished message where one is made, and a refused user's that got through would show
// there. That control is also what the listener's own user can still do: no grant can give the
// owner of a stream its update without the republish.
func TestNoUserButAStreamsOwnerCanRepublishOntoTheCILane(t *testing.T) {
	t.Parallel()
	const (
		dest         = contracts.CITopicPrefix + "workflow_job.>"
		interests    = "KV_" + bus.InterestBucket
		lastSeen     = "KV_" + bus.LastSeenBucket
		interestKeys = "$KV." + bus.InterestBucket + "."
	)
	type user struct {
		role         string
		grant        natsgrant.Permissions
		inbox        string
		writes       []string
		seed, public string
	}
	refused := []*user{
		{role: "host", grant: natsgrant.Host("box-c"), inbox: "_INBOX",
			writes: []string{interestKeys + "host", "$KV." + bus.LastSeenBucket + "." + bus.LastSeenPrefix + "host", contracts.AgentTopicPrefix + "host"}},
		{role: "edge listener", grant: edge(t, "edge-a", "PRIV"), inbox: natsgrant.EdgeInboxPrefix("edge-a"),
			writes: []string{interestKeys + "edge", contracts.AgentTopicPrefix + "edge"}},
		{role: "daemon", grant: natsgrant.Daemon(), inbox: "_INBOX"},
		{role: "jsread", grant: natsgrant.JSRead(), inbox: natsgrant.JSReadInbox},
	}
	owner := &user{role: "listener", grant: natsgrant.Listener("box-a"), inbox: "_INBOX"}
	var granted []testnats.GrantedUser
	for _, u := range append(slices.Clone(refused), owner) {
		u.seed, u.public = testnats.User(t)
		granted = append(granted, testnats.GrantedUser{Public: u.public, Grant: streamNamesServerGrant(u.grant)})
	}
	server := testnats.StartGranted(t, granted...)
	admin := testnats.Connect(t, server.AdminURL)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the administrator's JetStream client: %v", err)
	}
	ciEvents := ciEventsConfig(t)
	if _, err := js.AddStream(&ciEvents); err != nil {
		t.Fatalf("make %s: %v", topology.CIEventsStream, err)
	}
	if _, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.InterestBucket, Storage: natsgo.MemoryStorage}); err != nil {
		t.Fatalf("make the interest bucket: %v", err)
	}

	calls := 0
	call := func(u *user, conn *natsgo.Conn, refusals <-chan error, subject string, body []byte) streamCall {
		t.Helper()
		calls++
		return callStream(t, u.role, conn, refusals, u.inbox+".stream-call-"+strconv.Itoa(calls), subject, body)
	}
	ownerConn, ownerRefusals := streamNamesConnection(t, server.URL(), owner.seed, owner.role)
	notifications := natsgo.StreamConfig{Name: bus.Stream, Subjects: []string{contracts.AgentTopicPrefix + ">"}, Storage: natsgo.MemoryStorage}
	if made := call(owner, ownerConn, ownerRefusals, "$JS.API.STREAM.CREATE."+bus.Stream, configJSON(t, notifications)); !made.answered || made.failed != nil {
		t.Fatalf("%s: the server %s the create of %s, want it answered with the stream", owner.role, made, bus.Stream)
	}
	notifications.Description = "changed by its owner"
	if changed := call(owner, ownerConn, ownerRefusals, "$JS.API.STREAM.UPDATE."+bus.Stream, configJSON(t, notifications)); !changed.answered || changed.failed != nil {
		t.Fatalf("%s: the server %s the update of %s, want it answered with the stream", owner.role, changed, bus.Stream)
	}
	interestInfo, err := js.StreamInfo(interests)
	if err != nil {
		t.Fatalf("read %s: %v", interests, err)
	}
	republishing := func(config natsgo.StreamConfig, source string) []byte {
		config.RePublish = &natsgo.RePublish{Source: source, Destination: dest}
		return configJSON(t, config)
	}
	type attempt struct {
		subject string
		body    []byte
	}
	lastSeenConfig := natsgo.StreamConfig{Name: lastSeen, Subjects: []string{"$KV." + bus.LastSeenBucket + ".>"}, Storage: natsgo.MemoryStorage}
	attempts := []attempt{
		{"$JS.API.STREAM.UPDATE." + bus.Stream, republishing(notifications, contracts.AgentTopicPrefix+">")},
		{"$JS.API.STREAM.UPDATE." + interests, republishing(interestInfo.Config, interestKeys+">")},
		{"$JS.API.STREAM.CREATE." + lastSeen, republishing(lastSeenConfig, "$KV."+bus.LastSeenBucket+".>")},
	}

	for _, u := range refused {
		conn, refusals := streamNamesConnection(t, server.URL(), u.seed, u.role)
		for _, attempt := range attempts {
			if got := call(u, conn, refusals, attempt.subject, attempt.body); !got.refused {
				t.Errorf("%s: the server %s %s with a republish onto %s, want it refused by name", u.role, got, attempt.subject, dest)
			}
		}
		for _, subject := range u.writes {
			if err := conn.Publish(subject, []byte("written-by-"+u.role)); err != nil {
				t.Fatalf("%s: publish %s: %v", u.role, subject, err)
			}
		}
		if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
			t.Fatalf("%s: flush: %v", u.role, err)
		}
		for _, subject := range u.writes {
			if strings.HasPrefix(subject, interestKeys) {
				if _, err := js.GetLastMsg(interests, subject); err != nil {
					t.Fatalf("%s: %s holds no write on %s, so a republish would have carried nothing: %v", u.role, interests, subject, err)
				}
			}
		}
	}

	if added := call(owner, ownerConn, ownerRefusals, attempts[1].subject, attempts[1].body); !added.answered || added.failed != nil {
		t.Fatalf("%s: the server %s the update of %s that adds a republish onto %s, want it answered", owner.role, added, interests, dest)
	}
	const control = "written-by-listener"
	if err := ownerConn.Publish(interestKeys+"listener", []byte(control)); err != nil {
		t.Fatalf("%s: publish: %v", owner.role, err)
	}
	if err := ownerConn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("%s: flush: %v", owner.role, err)
	}
	held := testwait.Until(t, "the CI events stream to store the listener's republished key", func() ([]string, bool) {
		bodies, read := streamBodies(t, js, topology.CIEventsStream)
		return bodies, read && slices.Contains(bodies, control)
	})
	if !slices.Equal(held, []string{control}) {
		t.Fatalf("%s holds %q, want only the listener's republished %q: a user that may not configure a stream got a republish onto the CI lane", topology.CIEventsStream, held, control)
	}
}

// laneProbe is the subject of the CI lane each probe below aims a write of the server's at: a
// check_run subject, which the CI events stream captures.
const laneProbe = contracts.CITopicPrefix + "octo-org.octo-repo.check_run"

// probeHub is a real nats-server whose users hold the grants a test names, beside an administrator
// (admin, js) that may do anything, holding the CI events stream as its topology row declares it,
// the notification stream on the agent subjects alone and the interest bucket, each on one replica.
type probeHub struct {
	server *testnats.Granted
	admin  *natsgo.Conn
	js     natsgo.JetStreamContext
	seeds  map[string]string
}

func startProbeHub(t *testing.T, grants map[string]natsgrant.Permissions) probeHub {
	t.Helper()
	hub := probeHub{seeds: map[string]string{}}
	var granted []testnats.GrantedUser
	for role, grant := range grants {
		seed, public := testnats.User(t)
		hub.seeds[role] = seed
		granted = append(granted, testnats.GrantedUser{Public: public, Grant: streamNamesServerGrant(grant)})
	}
	hub.server = testnats.StartGranted(t, granted...)
	hub.admin = testnats.Connect(t, hub.server.AdminURL)
	t.Cleanup(hub.admin.Close)
	js, err := hub.admin.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	hub.js = js
	ciEvents := ciEventsConfig(t)
	_, err = js.AddStream(&ciEvents)
	require.NoError(t, err, "make %s", topology.CIEventsStream)
	_, err = js.AddStream(&natsgo.StreamConfig{Name: bus.Stream, Subjects: []string{contracts.AgentTopicPrefix + ">"}, Storage: natsgo.MemoryStorage})
	require.NoError(t, err, "make %s", bus.Stream)
	_, err = js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.InterestBucket, Storage: natsgo.MemoryStorage})
	require.NoError(t, err, "make the interest bucket")
	return hub
}

// subscribe is an exact subscription of the administrator's to subject, in place on the server
// when it returns. One on laneProbe has the server deliver there whatever it would deliver to a
// subscriber of the lane, which is the most a probe can draw.
func (h probeHub) subscribe(t *testing.T, subject string) *natsgo.Subscription {
	t.Helper()
	sub, err := h.admin.SubscribeSync(subject)
	require.NoError(t, err)
	require.NoError(t, h.admin.FlushWithContext(testnats.Context(t)))
	return sub
}

// write publishes body on subject as role's connection conn and waits for the server to take it.
func write(t *testing.T, role string, conn *natsgo.Conn, subject, body string) {
	t.Helper()
	require.NoError(t, conn.Publish(subject, []byte(body)), "%s: publish %s", role, subject)
	require.NoError(t, conn.FlushWithContext(testnats.Context(t)), "%s: flush", role)
}

// received reads n messages from sub, failing at the test's bound with what it has read.
func received(t *testing.T, what string, sub *natsgo.Subscription, n int) []*natsgo.Msg {
	t.Helper()
	var got []*natsgo.Msg
	for len(got) < n {
		msg, err := sub.NextMsgWithContext(testnats.Context(t))
		if err != nil {
			t.Fatalf("%s: %d of %d messages came before %v", what, len(got), n, err)
		}
		got = append(got, msg)
	}
	return got
}

// laneMessages are the messages the CI events stream holds, oldest first, with their headers, as
// the administrator's JetStream client js reads them, and whether the read answered.
func laneMessages(js natsgo.JetStreamContext) ([]*natsgo.RawStreamMsg, bool) {
	info, err := js.StreamInfo(topology.CIEventsStream)
	if err != nil {
		return nil, false
	}
	var held []*natsgo.RawStreamMsg
	for seq := info.State.FirstSeq; info.State.Msgs > 0 && seq <= info.State.LastSeq; seq++ {
		msg, err := js.GetMsg(topology.CIEventsStream, seq)
		if err != nil {
			return nil, false
		}
		held = append(held, msg)
	}
	return held, true
}

// awaitLaneBody waits for the CI events stream to hold a message whose body is body and returns
// every message it holds then. The stream takes what it is handed in order, so a write handed to
// it before the one that carries body has been stored or dropped by then.
func awaitLaneBody(t *testing.T, js natsgo.JetStreamContext, body string) []*natsgo.RawStreamMsg {
	t.Helper()
	return testwait.Until(t, "the CI events stream to store "+body, func() ([]*natsgo.RawStreamMsg, bool) {
		held, read := laneMessages(js)
		return held, read && slices.ContainsFunc(held, func(msg *natsgo.RawStreamMsg) bool { return string(msg.Data) == body })
	})
}

// directGetHeaders are the headers the server sets on each answer to a direct get, naming the
// stream, the subject, the sequence and the time of the message it answers with, and on each copy
// a stream's republish makes. The webhook listener sets none of them on a lane envelope.
var directGetHeaders = []string{"Nats-Stream", "Nats-Subject", "Nats-Sequence", "Nats-Time-Stamp"}

// laneEnvelope reports whether data reads as an envelope of the CI lane: an envelope
// (contracts.Envelope) whose topic is a subject of the lane and which names its source event. An
// answer of the JetStream API reads as none, since it holds no topic.
func laneEnvelope(data []byte) bool {
	var envelope contracts.Envelope
	return json.Unmarshal(data, &envelope) == nil && strings.HasPrefix(envelope.Topic, contracts.CITopicPrefix) && envelope.SourceEventID != ""
}

// headersHeld are the directGetHeaders header holds.
func headersHeld(header natsgo.Header) []string {
	return slices.DeleteFunc(slices.Clone(directGetHeaders), func(name string) bool { return header.Get(name) == "" })
}

// laneAccepts is the rule each reader of the CI lane (Dispatch's CI intake, ClickHouse's) applies
// to a message of the CI events stream before it applies the message's dedupe key: the message is
// stored under a subject of the lane (the reader's filter subject), it carries none of
// directGetHeaders, and it reads as a lane envelope. A reader then applies a dedupe key once.
func laneAccepts(msg *natsgo.RawStreamMsg) bool {
	return strings.HasPrefix(msg.Subject, contracts.CITopicPrefix) && len(headersHeld(msg.Header)) == 0 && laneEnvelope(msg.Data)
}

// dedupeKeyOf is the dedupe key of the envelope data holds, empty for no envelope.
func dedupeKeyOf(data []byte) string {
	var envelope contracts.Envelope
	if json.Unmarshal(data, &envelope) != nil {
		return ""
	}
	return envelope.DedupeKey
}

// forgedEnvelope is a CI-lane envelope on laneProbe that names role in its source event, as a
// user that may not publish on the lane would forge one.
func forgedEnvelope(t *testing.T, role string) string {
	t.Helper()
	body, err := json.Marshal(contracts.Envelope{
		EventID: "event-" + role, Source: "github", SourceEventID: "delivery-" + role, Topic: laneProbe,
		DedupeKey: "github.delivery-" + role, IssuedAt: 1, PayloadSummary: "check_run completed", Payload: "{}",
	})
	require.NoError(t, err)
	require.True(t, laneEnvelope(body), "the forged envelope does not read as one: %s", body)
	return string(body)
}

// apiProbe is one JetStream API request a probing user's grant lets it send.
type apiProbe struct {
	subject string
	body    []byte
}

// apiProbes are the JetStream API requests grant lets its user send that the server answers on
// the probe hub: a direct get and a stored-message get of key, the user's own write to the
// interest bucket, so each answer carries a value the user chose, then every other request of
// grant on one literal subject, each with no body, which the API answers with its error where it
// takes none. A purge is left out, since it empties the bucket, and so is a direct get of another
// stream, which no stream of the hub answers.
func apiProbes(t *testing.T, grant natsgrant.Permissions, key string) []apiProbe {
	t.Helper()
	interests := "KV_" + bus.InterestBucket
	last, err := json.Marshal(map[string]string{"last_by_subj": key})
	require.NoError(t, err)
	probes := []apiProbe{
		{"$JS.API.DIRECT.GET." + interests + "." + key, nil},
		{"$JS.API.STREAM.MSG.GET." + interests, last},
	}
	for _, entry := range grant.Publish {
		if !strings.HasPrefix(entry, "$JS.API.") || strings.ContainsAny(entry, "*>") ||
			strings.HasPrefix(entry, "$JS.API.STREAM.PURGE.") || strings.HasPrefix(entry, "$JS.API.DIRECT.GET.") {
			continue
		}
		probes = append(probes, apiProbe{entry, nil})
	}
	return probes
}

// A user that may not publish on the CI lane can still have the server store a message in the CI
// events stream, through the server's own client, which no permission of the user's holds back:
// the answer to a JetStream API request whose reply subject is on the lane, a pull request's
// delivery to such a reply subject, and a copy a stream republishes onto the lane. So the lane's
// readers apply only the messages laneAccepts accepts, each dedupe key once, and this test holds
// the server to what that rule relies on: every message a user other than the webhook listener has
// stored there is refused by the rule or repeats a dedupe key the webhook listener published.
//
// On a real nats-server holding the CI events stream with ClickHouse's durable, the webhook
// listener's user first publishes a lane envelope on a check_run subject of the lane, as its
// webhook route does: the control, which the rule accepts. Then each route runs, aimed at that
// subject or another of the lane:
//   - the user every session on a host shares (Host) and Dispatch's user each write a forged lane
//     envelope as a key of the interest bucket and send every JetStream API request of theirs the
//     server answers (apiProbes), a direct get and a stored-message get of that key among them;
//     the stream stores each answer under the lane subject, and each is no envelope or carries the
//     direct get's headers;
//   - an edge listener pulls its own forged publish, and the daemon pulls the host's, each through
//     a pull consumer it creates on the notification stream; the stream stores each delivery, with
//     no header, under the subject it was published on, which is no subject of the lane;
//   - ClickHouse's user pulls its durable with its reply on another subject of the lane; the stream
//     stores the control again, under the control's own subject, a repeat of its dedupe key;
//   - a listener's own user, which owns the interest bucket, gives that bucket's stream a republish
//     onto the lane and writes a forged envelope; the stream stores the copy under the lane
//     subject with the republish's headers.
//
// The test first waits until the stream holds a copy from every route, so the rule is read over
// each of them.
func TestEveryMessageAUserStoresOnTheCILaneIsRefusedByTheReadersRuleOrRepeatsAKey(t *testing.T) {
	t.Parallel()
	grants := map[string]natsgrant.Permissions{
		"host":             natsgrant.Host("box-c"),
		"dispatch":         natsgrant.Dispatch("example-dispatch"),
		"webhook listener": natsgrant.WebhookListener("hook-a"),
		"edge":             edge(t, "edge-a", "PRIV"),
		"daemon":           natsgrant.Daemon(),
		"clickhouse":       natsgrant.ClickHouse(),
		"listener":         natsgrant.Listener("hub-a"),
	}
	hub := startProbeHub(t, grants)
	for _, store := range topology.Declared() {
		if store.Name() != topology.CIEventsStream {
			continue
		}
		for _, consumer := range store.Consumers {
			if consumer.Config.Durable == natsgrant.ClickHouseCIDurable {
				config := consumer.Config
				_, err := hub.js.AddConsumer(topology.CIEventsStream, &config)
				require.NoError(t, err, "make %s", natsgrant.ClickHouseCIDurable)
			}
		}
	}
	conns := map[string]*natsgo.Conn{}
	refusals := map[string]<-chan error{}
	for role := range grants {
		conns[role], refusals[role] = streamNamesConnection(t, hub.server.URL(), hub.seeds[role], role)
	}
	noRefusal := func(role string) {
		t.Helper()
		require.NoError(t, conns[role].FlushWithContext(testnats.Context(t)), "%s: flush", role)
		select {
		case err := <-refusals[role]:
			t.Fatalf("%s: the server refused a call its grant holds: %v", role, err)
		default:
		}
	}

	control := forgedEnvelope(t, "webhook listener")
	write(t, "webhook listener", conns["webhook listener"], laneProbe, control)
	awaitLaneBody(t, hub.js, control)

	interests := "KV_" + bus.InterestBucket
	answered := map[string]bool{}
	for _, role := range []string{"host", "dispatch"} {
		key := "$KV." + bus.InterestBucket + "." + role
		value := forgedEnvelope(t, role)
		answered[value] = true
		write(t, role, conns[role], key, value)
		_, err := hub.js.GetLastMsg(interests, key)
		require.NoError(t, err, "%s: the interest bucket holds no write of its", role)
		for _, probe := range apiProbes(t, grants[role], key) {
			require.NoError(t, conns[role].PublishRequest(probe.subject, laneProbe, probe.body), "%s: %s", role, probe.subject)
		}
		noRefusal(role)
	}

	pulled := map[string]bool{}
	for _, pull := range []struct{ writer, puller, inbox, consumer string }{
		{"edge", "edge", natsgrant.EdgeInboxPrefix("edge-a"), "ses_probe"},
		{"host", "daemon", "_INBOX", "daemon-probe"},
	} {
		subject := contracts.AgentTopicPrefix + "probe-" + pull.consumer
		value := forgedEnvelope(t, pull.writer+" pulled by "+pull.puller)
		pulled[value] = true
		write(t, pull.writer, conns[pull.writer], subject, value)
		body, err := json.Marshal(map[string]any{"stream_name": bus.Stream, "config": map[string]any{
			"durable_name": pull.consumer, "ack_policy": "none", "deliver_policy": "all", "filter_subject": subject,
		}})
		require.NoError(t, err)
		made := callStream(t, pull.puller, conns[pull.puller], refusals[pull.puller], pull.inbox+".pull-"+pull.consumer, "$JS.API.CONSUMER.CREATE."+bus.Stream+"."+pull.consumer, body)
		require.True(t, made.answered && made.failed == nil, "%s: the server %s the create of %s", pull.puller, made, pull.consumer)
		require.NoError(t, conns[pull.puller].PublishRequest("$JS.API.CONSUMER.MSG.NEXT."+bus.Stream+"."+pull.consumer, laneProbe, []byte(`{"batch":1}`)))
		noRefusal(pull.puller)
	}

	otherRepo := contracts.CITopicPrefix + "octo-org.other-repo.check_run"
	require.NoError(t, conns["clickhouse"].PublishRequest("$JS.API.CONSUMER.MSG.NEXT."+topology.CIEventsStream+"."+natsgrant.ClickHouseCIDurable, otherRepo, []byte(`{"batch":1}`)))
	noRefusal("clickhouse")

	info, err := hub.js.StreamInfo(interests)
	require.NoError(t, err)
	republishing := info.Config
	republishing.RePublish = &natsgo.RePublish{Source: "$KV." + bus.InterestBucket + ".listener", Destination: laneProbe}
	made := callStream(t, "listener", conns["listener"], refusals["listener"], "_INBOX.republish", "$JS.API.STREAM.UPDATE."+interests, configJSON(t, republishing))
	require.True(t, made.answered && made.failed == nil, "listener: the server %s the update of %s", made, interests)
	republished := forgedEnvelope(t, "listener")
	write(t, "listener", conns["listener"], "$KV."+bus.InterestBucket+".listener", republished)

	held := testwait.Until(t, "the CI events stream to hold a copy from every route", func() ([]*natsgo.RawStreamMsg, bool) {
		held, read := laneMessages(hub.js)
		if !read {
			return held, false
		}
		count := func(body string) int {
			return len(slices.DeleteFunc(slices.Clone(held), func(msg *natsgo.RawStreamMsg) bool { return string(msg.Data) != body }))
		}
		for value := range answered {
			if count(value) == 0 {
				return held, false
			}
		}
		for value := range pulled {
			if count(value) == 0 {
				return held, false
			}
		}
		return held, count(control) >= 2 && count(republished) >= 1
	})

	controlKey := dedupeKeyOf([]byte(control))
	for _, msg := range held {
		body := string(msg.Data)
		headers := headersHeld(msg.Header)
		switch {
		case body == control:
			require.True(t, laneAccepts(msg), "the rule refuses the webhook listener's envelope (subject %s, headers %v)", msg.Subject, headers)
		case body == republished:
			require.Equal(t, laneProbe, msg.Subject, "the republished copy's subject")
			require.NotEmpty(t, headers, "the republished copy carries none of the direct get's headers: %v", msg.Header)
			t.Logf("the republished copy, under %s, carries %v", msg.Subject, headers)
		case pulled[body]:
			require.False(t, strings.HasPrefix(msg.Subject, contracts.CITopicPrefix), "a pull delivery is stored under %s, a subject of the lane", msg.Subject)
			t.Logf("a pull delivery is stored under %s with headers %v", msg.Subject, msg.Header)
		case answered[body]:
			require.Equal(t, directGetHeaders, headers, "a direct get's answer of a forged envelope carries %v of the headers", headers)
		}
		if laneAccepts(msg) {
			require.Equal(t, controlKey, dedupeKeyOf(msg.Data), "the rule accepts a message of a key the webhook listener did not publish: %q under %s with headers %v", body, msg.Subject, msg.Header)
		}
	}
}

// pushConsumer creates, as role's connection conn, the durable push consumer name of stream, which
// delivers every stored message to deliver and asks for no acknowledgement, and requires the
// server to answer it with the consumer.
func pushConsumer(t *testing.T, role string, conn *natsgo.Conn, refusals <-chan error, stream, name, deliver string) {
	t.Helper()
	body, err := json.Marshal(map[string]any{"stream_name": stream, "config": map[string]any{
		"durable_name": name, "deliver_subject": deliver, "deliver_policy": "all", "ack_policy": "none",
	}})
	require.NoError(t, err)
	made := callStream(t, role, conn, refusals, "_INBOX.push-"+name, "$JS.API.CONSUMER.CREATE."+stream+"."+name, body)
	require.True(t, made.answered && made.failed == nil, "%s: the server %s the create of %s on %s delivering to %s", role, made, name, stream, deliver)
}

// requireSubscribeRefused subscribes subject as role's connection conn, has publisher publish a
// probe there once that subscription is on the server, and requires the server's refusal of the
// subscription by name. A subscription the server admitted receives the probe, which fails the
// test at once naming it, rather than at the end of a wait for a refusal that never comes.
func requireSubscribeRefused(t *testing.T, role string, conn *natsgo.Conn, refusals <-chan error, subject string, publisher *natsgo.Conn) {
	t.Helper()
	delivered := make(chan *natsgo.Msg, 1)
	sub, err := conn.ChanSubscribe(subject, delivered)
	require.NoError(t, err, "%s: subscribe %s", role, subject)
	defer sub.Unsubscribe()
	ctx := testnats.Context(t)
	require.NoError(t, conn.FlushWithContext(ctx), "%s: flush", role)
	require.NoError(t, publisher.Publish(subject, []byte("probe-of-"+role)), "publish the probe of %s", role)
	require.NoError(t, publisher.FlushWithContext(ctx), "flush the probe of %s", role)
	for {
		select {
		case err := <-refusals:
			if errors.Is(err, natsgo.ErrPermissionViolation) && strings.Contains(err.Error(), `Subscription to "`+subject+`"`) {
				return
			}
			t.Logf("%s: another asynchronous error: %v", role, err)
		case msg := <-delivered:
			t.Fatalf("%s's subscription to %s was admitted: it received %q", role, subject, msg.Data)
		case <-ctx.Done():
			t.Fatalf("%s's subscription to %s drew neither a refusal nor a delivery: %v", role, subject, ctx.Err())
		}
	}
}

// nats-server checks a push consumer's deliver subject against no permission of its creator's, so
// a user that may create a consumer can aim one at the CI lane. It delivers there only while a
// client holds a subscription to the deliver subject itself: a wildcard one, the CI events
// stream's own included, does not count. On a real nats-server holding the CI events stream, the
// user every session on a host shares (Host) writes a key of the interest bucket and a message of
// the notification stream, the administrator subscribes notifications.ci.> and notifications.>,
// and the users that would subscribe the lane, the host's and a listener's own (ListenerHost, whose
// grant subscribes notifications.>), each try an exact subscription to a check_run subject of the
// lane and are refused it by name. The host then makes two push consumers delivering on that
// subject, one on the interest bucket's stream and one, its listener's own durable, on the
// notification stream: neither is bound to a subscriber, and the CI events stream stores nothing
// of theirs. The control is an exact subscription of the administrator's to the subject, which no
// grant may hold: both consumers then deliver every stored message there, and the CI events stream
// stores each delivery, so a subscription that got through would show there.
func TestNoPushConsumerAHostMakesIsStoredOnTheCILaneWithoutAnExactSubscriber(t *testing.T) {
	t.Parallel()
	hub := startProbeHub(t, map[string]natsgrant.Permissions{"host": natsgrant.Host("box-c"), "listener host": natsgrant.ListenerHost("hub-a")})
	conn, refusals := streamNamesConnection(t, hub.server.URL(), hub.seeds["host"], "host")
	interests := "KV_" + bus.InterestBucket
	const value = "written-by-host"
	write(t, "host", conn, "$KV."+bus.InterestBucket+".host", value)
	write(t, "host", conn, contracts.AgentTopicPrefix+"probe", "published-by-host")
	hub.subscribe(t, contracts.CITopicPrefix+">")
	hub.subscribe(t, bus.NotificationTopicPrefix+">")
	requireSubscribeRefused(t, "host", conn, refusals, laneProbe, hub.admin)
	other, otherRefusals := streamNamesConnection(t, hub.server.URL(), hub.seeds["listener host"], "listener host")
	requireSubscribeRefused(t, "listener host", other, otherRefusals, laneProbe, hub.admin)

	consumers := [][2]string{{interests, "probe-lane"}, {bus.Stream, bus.ListenerDurable("box-c")}}
	for _, c := range consumers {
		pushConsumer(t, "host", conn, refusals, c[0], c[1], laneProbe)
	}
	for _, c := range consumers {
		info, err := hub.js.ConsumerInfo(c[0], c[1])
		require.NoError(t, err)
		require.False(t, info.PushBound, "%s's consumer %s is bound to a subscriber of %s", c[0], c[1], laneProbe)
	}
	const sentinel = "sentinel-of-the-administrator"
	write(t, "the administrator", hub.admin, laneProbe, sentinel)
	held := awaitLaneBody(t, hub.js, sentinel)
	for _, msg := range held {
		require.NotContains(t, []string{value, "published-by-host"}, string(msg.Data), "the CI events stream stores a delivery no exact subscriber drew")
	}
	for _, c := range consumers {
		info, err := hub.js.ConsumerInfo(c[0], c[1])
		require.NoError(t, err)
		require.Zero(t, info.Delivered.Stream, "%s's consumer %s delivered with no exact subscriber", c[0], c[1])
	}

	notifications, err := hub.js.StreamInfo(bus.Stream)
	require.NoError(t, err)
	lane := hub.subscribe(t, laneProbe)
	received(t, "the deliveries on "+laneProbe+" once the administrator subscribes it", lane, 1+int(notifications.State.Msgs))
	awaitLaneBody(t, hub.js, value)
}

// Every grant this package builds refuses an exact subscription to a subject of the CI lane, so no
// user can give a push consumer aimed at the lane a subscriber to deliver to, and none reads the
// lane but through JetStream. On a real nats-server whose users hold every grant of grantTable,
// each user subscribes a check_run subject of the lane and is refused by name. The control is a
// user granted every subject, which subscribes the same subject and receives a message published
// there, so an admitted subscription would show as a delivery and not a refusal.
func TestEveryGrantIsRefusedAnExactSubscriptionToTheCILane(t *testing.T) {
	t.Parallel()
	grants := grantTable(t)
	grants["control"] = natsgrant.Permissions{Publish: []string{laneProbe}, Subscribe: []string{">"}}
	hub := startProbeHub(t, grants)
	for name := range grants {
		if name == "control" {
			continue
		}
		conn, refusals := streamNamesConnection(t, hub.server.URL(), hub.seeds[name], name)
		requireSubscribeRefused(t, name, conn, refusals, laneProbe, hub.admin)
	}
	conn, _ := streamNamesConnection(t, hub.server.URL(), hub.seeds["control"], "control")
	sub, err := conn.SubscribeSync(laneProbe)
	require.NoError(t, err)
	write(t, "control", conn, laneProbe, "published-by-control")
	received(t, "the control's own message on "+laneProbe, sub, 1)
}
