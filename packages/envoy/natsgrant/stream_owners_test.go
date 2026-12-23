//go:build unix

package natsgrant_test

import (
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// streamOwners are the rows of grantTable that may create, update or restore a stream, each the
// grant of a program that makes or changes a stream it declares: the listener-built grants that
// keep those calls (listenerStreamOwners), whose listeners own the notification stream
// (cmd/listener's connectListenerBus, bus.ConnectOwningStream) and open their buckets with
// bus.EnsureKeyValue, whose keeper raises them, the webhook listener's also creating the CI events
// stream, and Dispatch's server opening the webhook redelivery bucket; the topology service
// (Topology), which makes the stores topology declares; and the operator inside a writer hold
// (Operator(held)).
func streamOwners() map[string]bool {
	owners := map[string]bool{"Topology()": true, "Operator(held)": true}
	for _, name := range listenerStreamOwners() {
		owners[name] = true
	}
	return owners
}

// Only a stream's owners (streamOwners) may create, update or restore a stream, so only they can
// give one a republish into the CI lane. Every other row of grantTable holds none of those calls:
// Host above all, the grant of the user every session on a host shares, and the edge listener's,
// the daemon's, a session's and the readers'. A row that gains such a call, or an owner that
// loses its last, fails here naming it.
func TestOnlyAStreamsOwnersMayCreateUpdateOrRestoreIt(t *testing.T) {
	owners, grants := streamOwners(), grantTable(t)
	for name := range owners {
		require.Contains(t, grants, name, "grantTable lists no %s, so this walk would not read it", name)
	}
	for name, grant := range grants {
		found := testnats.StreamConfigurations(grant.Publish, grant.PublishDeny)
		if owners[name] {
			require.NotEmpty(t, found, "%s owns a stream and holds no create, update or restore of one: drop it from streamOwners", name)
			continue
		}
		require.Empty(t, found, "%s may create, update or restore a stream, so it can give one a republish into %s>", name, contracts.CITopicPrefix)
	}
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

// On a real nats-server holding the CI events stream as its topology row declares it, the
// notification stream (bus.Stream, on the agent subjects alone) and the interest bucket
// (startProbeHub), each user whose grant may not configure a stream asks the server to give a
// stream it can see a republish onto the CI lane, as the request it would send: an update of the
// notification stream and of the interest bucket's stream, and a create of the last-seen bucket's
// stream, which the server lacks and its grant writes, each carrying a republish of the stream's
// subjects onto notifications.ci.workflow_job.>. The users are the one every session on a host
// shares (Host), an edge listener's, a Legion daemon's and the JetStream reader's, which reads
// every stream's info. The server refuses each call by name. Each user then writes what its grant
// lets it write to those streams' subjects; the interest bucket stores its write, so a republish
// would have carried it, and the CI events stream stores none of them.
//
// The control is the listener's user, which owns the notification stream and the buckets its
// listener opens: its create of the notification stream, with the configuration the hub holds,
// and its update of it are answered, and so is its update of the interest bucket's stream that
// adds the same republish, after which the key it writes is the one message the CI events stream
// holds. So the read of the CI events stream sees a republished message where one is made, and a
// refused user's that got through would show there. That control is also what the listener's own
// user can still do: no grant can give the owner of a stream its update without the republish.
func TestNoUserButAStreamsOwnerCanRepublishOntoTheCILane(t *testing.T) {
	t.Parallel()
	const (
		dest         = contracts.CITopicPrefix + "workflow_job.>"
		interests    = "KV_" + bus.InterestBucket
		lastSeen     = "KV_" + bus.LastSeenBucket
		interestKeys = "$KV." + bus.InterestBucket + "."
	)
	type user struct {
		role, inbox string
		writes      []string
	}
	refused := []user{
		{"host", "_INBOX", []string{interestKeys + "host", "$KV." + bus.LastSeenBucket + "." + bus.LastSeenPrefix + "host", contracts.AgentTopicPrefix + "host"}},
		{"edge listener", natsgrant.EdgeInboxPrefix("edge-a"), []string{interestKeys + "edge", contracts.AgentTopicPrefix + "edge"}},
		{"daemon", "_INBOX", nil},
		{"jsread", natsgrant.JSReadInbox, nil},
	}
	hub := startProbeHub(t, map[string]natsgrant.Permissions{
		"host":          natsgrant.Host("box-c"),
		"edge listener": edge(t, "edge-a", "PRIV"),
		"daemon":        natsgrant.Daemon(),
		"jsread":        natsgrant.JSRead(),
		"listener":      natsgrant.Listener("box-a"),
	})
	calls := 0
	call := func(role, inbox string, conn *natsgo.Conn, refusals <-chan error, subject string, body []byte) streamCall {
		t.Helper()
		calls++
		return callStream(t, role, conn, refusals, inbox+".stream-call-"+strconv.Itoa(calls), subject, body)
	}
	owner, ownerRefusals := streamNamesConnection(t, hub.server.URL(), hub.seeds["listener"], "listener")
	notifications := natsgo.StreamConfig{Name: bus.Stream, Subjects: []string{contracts.AgentTopicPrefix + ">"}, Storage: natsgo.MemoryStorage}
	made := call("listener", "_INBOX", owner, ownerRefusals, "$JS.API.STREAM.CREATE."+bus.Stream, configJSON(t, notifications))
	require.True(t, made.answered && made.failed == nil, "listener: the server %s the create of %s, want it answered with the stream", made, bus.Stream)
	notifications.Description = "changed by its owner"
	changed := call("listener", "_INBOX", owner, ownerRefusals, "$JS.API.STREAM.UPDATE."+bus.Stream, configJSON(t, notifications))
	require.True(t, changed.answered && changed.failed == nil, "listener: the server %s the update of %s, want it answered with the stream", changed, bus.Stream)
	interestInfo, err := hub.js.StreamInfo(interests)
	require.NoError(t, err, "read %s", interests)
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
		conn, refusals := streamNamesConnection(t, hub.server.URL(), hub.seeds[u.role], u.role)
		for _, attempt := range attempts {
			if got := call(u.role, u.inbox, conn, refusals, attempt.subject, attempt.body); !got.refused {
				t.Errorf("%s: the server %s %s with a republish onto %s, want it refused by name", u.role, got, attempt.subject, dest)
			}
		}
		for _, subject := range u.writes {
			write(t, u.role, conn, subject, "written-by-"+u.role)
			if strings.HasPrefix(subject, interestKeys) {
				awaitStored(t, hub.js, interests, subject, u.role+"'s write on "+subject+", which a republish would have carried")
			}
		}
	}

	added := call("listener", "_INBOX", owner, ownerRefusals, attempts[1].subject, attempts[1].body)
	require.True(t, added.answered && added.failed == nil, "listener: the server %s the update of %s that adds a republish onto %s, want it answered", added, interests, dest)
	const control = "written-by-listener"
	write(t, "listener", owner, interestKeys+"listener", control)
	var held []string
	for _, msg := range awaitLaneBody(t, hub.js, control) {
		held = append(held, string(msg.Data))
	}
	require.Equal(t, []string{control}, held, "%s holds a republish of a user that may not configure a stream", topology.CIEventsStream)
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

func TestCaptureReadOnTheBroker(t *testing.T) {
	t.Parallel()
	const (
		stream     = "ENVOY_NOTIFICATIONS"
		durable    = "clickhouse-notifications"
		other      = "another-reader"
		ci         = "ENVOY_CI_EVENTS"
		info       = "$JS.API.STREAM.INFO." + stream
		messageGet = "$JS.API.STREAM.MSG.GET."
		notice     = contracts.AgentTopicPrefix + "capture-read"
		body       = "stored notification"
	)
	hub := startProbeHub(t, map[string]natsgrant.Permissions{
		"baseline": natsgrant.ConsumerAge(),
		"capture":  natsgrant.CaptureRead(),
	})
	for _, name := range []string{durable, other} {
		_, err := hub.js.AddConsumer(stream, &natsgo.ConsumerConfig{Durable: name})
		require.NoError(t, err)
	}
	stored, err := hub.js.Publish(notice, []byte(body))
	require.NoError(t, err)
	require.Equal(t, stream, stored.Stream)
	require.NotZero(t, stored.Sequence)
	ciStored, err := hub.js.Publish(laneProbe, []byte("stored CI event"))
	require.NoError(t, err)
	require.Equal(t, ci, ciStored.Stream)
	require.NotZero(t, ciStored.Sequence)

	baseline, baselineErrors := streamNamesConnection(t, hub.server.URL(), hub.seeds["baseline"], "baseline",
		natsgo.CustomInboxPrefix(natsgrant.ConsumerAgeInbox))
	baselineJS, err := baseline.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	// The baseline proves the CI message is readable over the wire, while its stream info
	// publish is refused by name.
	ciMsg, err := baselineJS.GetMsg(ci, ciStored.Sequence)
	require.NoError(t, err)
	require.Equal(t, "stored CI event", string(ciMsg.Data))
	intakePublishRefused(t, baseline, baselineErrors, info, nil)
	_, err = hub.js.ConsumerInfo(stream, other)
	require.NoError(t, err)

	capture, captureErrors := streamNamesConnection(t, hub.server.URL(), hub.seeds["capture"], "capture",
		natsgo.CustomInboxPrefix(natsgrant.CaptureReadInbox))
	js, err := capture.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	streamInfo, err := js.StreamInfo(stream)
	require.NoError(t, err)
	require.Equal(t, stream, streamInfo.Config.Name)
	consumerInfo, err := js.ConsumerInfo(stream, durable)
	require.NoError(t, err)
	require.Equal(t, durable, consumerInfo.Name)
	msg, err := js.GetMsg(stream, stored.Sequence)
	require.NoError(t, err)
	require.Equal(t, stored.Sequence, msg.Sequence)
	require.Equal(t, notice, msg.Subject)
	require.Equal(t, body, string(msg.Data))

	for _, subject := range []string{
		"$JS.API.STREAM.INFO." + ci,
		"$JS.API.CONSUMER.INFO." + stream + "." + other,
		"$JS.API.CONSUMER.MSG.NEXT." + stream + "." + durable,
		"$JS.API.CONSUMER.CREATE." + stream + ".new-reader",
		"$JS.API.STREAM.UPDATE." + stream,
		"$JS.ACK." + stream + "." + durable + ".1.1.1.1.0",
		notice,
	} {
		intakePublishRefused(t, capture, captureErrors, subject, nil)
	}
	intakePublishRefused(t, capture, captureErrors, messageGet+ci, map[string]uint64{"seq": ciStored.Sequence})
	requireSubscribeRefused(t, "capture", capture, captureErrors, "_INBOX_envoy._consumer_age.probe", hub.admin)
	requireSubscribeRefused(t, "capture", capture, captureErrors, "_INBOX.capture-read", hub.admin)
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

// awaitStored waits for stream to hold a message on subject, as the administrator's js reads it: a
// flushed publish has reached the server, not yet the stream, which stores it on its own client.
func awaitStored(t *testing.T, js natsgo.JetStreamContext, stream, subject, what string) {
	t.Helper()
	testwait.Until(t, what, func() (error, bool) {
		_, err := js.GetLastMsg(stream, subject)
		return err, err == nil
	})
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

// awaitLaneBody waits for the CI events stream to hold a message whose body is body and returns
// every message it holds then. The stream takes what it is handed in order, so a write handed to
// it before the one that carries body has been stored or dropped by then.
func awaitLaneBody(t *testing.T, js natsgo.JetStreamContext, body string) []*natsgo.RawStreamMsg {
	t.Helper()
	return testwait.Until(t, "the CI events stream to store "+body, func() ([]*natsgo.RawStreamMsg, bool) {
		held, err := testnats.StoredMessages(js, topology.CIEventsStream)
		return held, err == nil && slices.ContainsFunc(held, func(msg *natsgo.RawStreamMsg) bool { return string(msg.Data) == body })
	})
}

// directGetHeaders are the headers the server sets on each answer to a direct get, naming the
// stream, the subject, the sequence and the time of the message it answers with, and on each copy
// a stream's republish makes. The webhook listener sets none of them on a lane envelope.
var directGetHeaders = []string{"Nats-Stream", "Nats-Subject", "Nats-Sequence", "Nats-Time-Stamp"}

// envelopeOf is the envelope (contracts.Envelope) data holds, and whether data decodes as one.
func envelopeOf(data []byte) (contracts.Envelope, bool) {
	var envelope contracts.Envelope
	return envelope, json.Unmarshal(data, &envelope) == nil
}

// laneEnvelope reports whether data reads as an envelope of the CI lane: an envelope whose topic
// is a subject of the lane and which names its source event. An answer of the JetStream API reads
// as none, since it holds no topic.
func laneEnvelope(data []byte) bool {
	envelope, ok := envelopeOf(data)
	return ok && strings.HasPrefix(envelope.Topic, contracts.CITopicPrefix) && envelope.SourceEventID != ""
}

// headersHeld are the directGetHeaders header holds.
func headersHeld(header natsgo.Header) []string {
	return slices.DeleteFunc(slices.Clone(directGetHeaders), func(name string) bool { return header.Get(name) == "" })
}

// laneAccepts is the rule each reader of the CI lane (Dispatch's CI intake, ClickHouse's) applies
// to a message of the CI events stream before it applies the message's dedupe key: the message is
// stored under a subject of the lane (the reader's filter subject), it carries none of
// directGetHeaders, it reads as a lane envelope, and its Nats-Msg-Id is the envelope's source
// event id, as the webhook listener publishes it (bus.Client.PublishCI), or that id followed by
// ".republish." and a stream sequence, the id the webhook listener republishes under after a
// duplicate acknowledgement whose stored copy is not its own (lane plan v30, W1-A5). The message-id
// part refuses the answer to a direct get sent with {"no_hdr":true}, which the server sends with no
// header at all. A reader then applies a dedupe key once.
func laneAccepts(msg *natsgo.RawStreamMsg) bool {
	envelope, _ := envelopeOf(msg.Data)
	return strings.HasPrefix(msg.Subject, contracts.CITopicPrefix) && len(headersHeld(msg.Header)) == 0 && laneEnvelope(msg.Data) &&
		laneMsgID(msg.Header.Get(natsgo.MsgIdHdr), envelope.SourceEventID)
}

// laneMsgID reports whether id, a lane message's Nats-Msg-Id, is sourceEventID, the envelope's
// non-empty source event id, or sourceEventID followed by ".republish." and a decimal stream
// sequence.
func laneMsgID(id, sourceEventID string) bool {
	if sourceEventID == "" {
		return false
	}
	if id == sourceEventID {
		return true
	}
	seq, ok := strings.CutPrefix(id, sourceEventID+".republish.")
	_, err := strconv.ParseUint(seq, 10, 64)
	return ok && err == nil
}

// laneMsgID takes the envelope's source event id, or that id's republish under a stream sequence
// (W1-A5), and no other message id.
func TestLaneMsgIDTakesTheSourceEventIDOrItsRepublish(t *testing.T) {
	t.Parallel()
	const guid = "0f8fad5b-d9cb-469f-a165-70867728950e"
	for id, want := range map[string]bool{
		guid: true, guid + ".republish.17": true,
		"": false, "other": false, guid + "x": false, guid + ".republish.": false,
		guid + ".republish.x": false, guid + ".republish.-1": false, guid + ".republish.17.1": false,
	} {
		require.Equal(t, want, laneMsgID(id, guid), "laneMsgID(%q, %q)", id, guid)
	}
	require.False(t, laneMsgID("", ""), "an empty id against an empty source event id")
}

// dedupeKeyOf is the dedupe key of the envelope data holds, empty for no envelope.
func dedupeKeyOf(data []byte) string {
	envelope, _ := envelopeOf(data)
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
// the probe hub: a direct get of key, the user's own write to the interest bucket, once with no
// body and once with {"no_hdr":true}, which the server answers with the stored value and no header
// at all, and a stored-message get of key, so each answer carries a value the user chose; then
// every other request of grant on one literal subject, each with no body, which the API answers
// with its error where it takes none. A purge is left out, since it empties the bucket, and so is
// a direct get of another stream, which no stream of the hub answers.
func apiProbes(t *testing.T, grant natsgrant.Permissions, key string) []apiProbe {
	t.Helper()
	interests := "KV_" + bus.InterestBucket
	last, err := json.Marshal(map[string]string{"last_by_subj": key})
	require.NoError(t, err)
	probes := []apiProbe{
		{"$JS.API.DIRECT.GET." + interests + "." + key, nil},
		{"$JS.API.DIRECT.GET." + interests + "." + key, []byte(`{"no_hdr":true}`)},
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
// webhook route does (bus.Client.PublishCI, underSourceID): under the message id of its source
// event. That is the control, which the rule accepts. Then each route runs, aimed at that subject
// or another of the lane:
//   - the user every session on a host shares (Host) and Dispatch's user each write a forged lane
//     envelope as a key of the interest bucket, under its source event id as its Nats-Msg-Id, and
//     send every JetStream API request of theirs the server answers (apiProbes), the direct gets
//     and the stored-message get of that key among them; the stream stores each answer under the
//     lane subject, and each is no envelope, carries the direct get's headers beside the planted
//     message id, so the rule's header part alone refuses it, or, for the direct get sent with
//     {"no_hdr":true}, carries no header at all and so no Nats-Msg-Id;
//   - an edge listener pulls its own forged publish, and the daemon pulls the host's, each
//     published under the forged envelope's source event id as its Nats-Msg-Id, as a forger would,
//     through a pull consumer it creates on the notification stream; the stream stores each
//     delivery with that message id under the subject it was published on, which is no subject of
//     the lane, so the rule's lane-subject part alone refuses it;
//   - ClickHouse's user pulls its durable with its reply on another subject of the lane; the copy
//     of the control carries the control's Nats-Msg-Id, so the stream drops it as a duplicate within
//     its duplicate window, and a copy past the window would repeat the control's dedupe key;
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
	controlMsg := underSourceID(t, laneProbe, control)
	controlMsg.Header.Set(natsgo.ExpectedStreamHdr, topology.CIEventsStream)
	publishMsg(t, "webhook listener", conns["webhook listener"], controlMsg)
	awaitLaneBody(t, hub.js, control)

	interests := "KV_" + bus.InterestBucket
	answered := map[string]bool{}
	for _, role := range []string{"host", "dispatch"} {
		key := "$KV." + bus.InterestBucket + "." + role
		value := forgedEnvelope(t, role)
		answered[value] = true
		publishMsg(t, role, conns[role], underSourceID(t, key, value))
		awaitStored(t, hub.js, interests, key, role+"'s write of its key")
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
		publishMsg(t, pull.writer, conns[pull.writer], underSourceID(t, subject, value))
		createConsumer(t, pull.puller, conns[pull.puller], refusals[pull.puller], pull.inbox, bus.Stream, map[string]any{
			"durable_name": pull.consumer, "ack_policy": "none", "deliver_policy": "all", "filter_subject": subject,
		})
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
		held, err := testnats.StoredMessages(hub.js, topology.CIEventsStream)
		if err != nil {
			return held, false
		}
		count := func(body string) int {
			return len(slices.DeleteFunc(slices.Clone(held), func(msg *natsgo.RawStreamMsg) bool { return string(msg.Data) != body }))
		}
		for value := range answered {
			if count(value) < 2 {
				return held, false
			}
		}
		for value := range pulled {
			if count(value) == 0 {
				return held, false
			}
		}
		return held, count(control) >= 1 && count(republished) >= 1
	})

	controlKey := dedupeKeyOf([]byte(control))
	bare := 0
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
		case answered[body] && len(msg.Header) == 0:
			bare++
			require.Equal(t, laneProbe, msg.Subject, "the no_hdr answer's subject")
			t.Logf("a direct get with no_hdr stores the forged envelope under %s with no header", msg.Subject)
		case answered[body]:
			require.Equal(t, directGetHeaders, headers, "a direct get's answer of a forged envelope carries %v of the headers", headers)
		}
		if laneAccepts(msg) {
			require.Equal(t, controlKey, dedupeKeyOf(msg.Data), "the rule accepts a message of a key the webhook listener did not publish: %q under %s with headers %v", body, msg.Subject, msg.Header)
		}
	}
	require.Equal(t, len(answered), bare, "the header-less copies of the no_hdr direct gets")
}

func TestDirectSendHandlingTrustsTheRelayNotAHostOrAServerCopiedReply(t *testing.T) {
	t.Parallel()
	hub := startProbeHub(t, map[string]natsgrant.Permissions{
		"host": natsgrant.Host("box-c"), "dispatch": natsgrant.Dispatch("dispatch-a"),
		"edge": edge(t, "edge-a", "PRIV"),
	})
	info, err := hub.js.StreamInfo(bus.Stream)
	require.NoError(t, err)
	config := info.Config
	config.Subjects = append(config.Subjects, "envoy.private.direct_send.>")
	config.Metadata = map[string]string{bus.StreamIDMetadataKey: "stream-a"}
	_, err = hub.js.UpdateStream(&config)
	require.NoError(t, err)
	reader, err := bus.Connect([]string{hub.server.AdminURL})
	require.NoError(t, err)
	t.Cleanup(reader.Close)
	host, hostRefusals := streamNamesConnection(t, hub.server.URL(), hub.seeds["host"], "host")
	dispatch, dispatchRefusals := streamNamesConnection(t, hub.server.URL(), hub.seeds["dispatch"], "dispatch")
	edge, _ := streamNamesConnection(t, hub.server.URL(), hub.seeds["edge"], "edge")
	const message = "6f1c2b9a-4d3e-4f5a-8b7c-9d0e1f2a3b4a"
	const key = "09cfdc3a-615f-4751-b4b8-0a4a6ac331c8"
	const token = "ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	pub := bus.DirectSendPublication{
		StreamID: "stream-a", Sequence: 17, EventID: "event-a",
		Epoch: "receipt-v1-26e7bc18-8092-4c8f-aec8-25f9528cbe7e.09cfdc3a-615f-4751-b4b8-0a4a6ac331c8",
	}
	at := time.Now().UTC()
	ctx := testwait.Context(t)
	origin, err := json.Marshal(pub)
	require.NoError(t, err)
	handling, err := json.Marshal(map[string]any{"publication": pub, "key": key, "token": token, "at": at})
	require.NoError(t, err)
	for _, row := range []struct{ session, directGet string }{
		{"ses_control", ""}, {"ses_headers", "{}"}, {"ses_no_headers", `{"no_hdr":true}`},
	} {
		originSubject := "envoy.private.direct_send.origin." + row.session + "." + message + ".1"
		handlingSubject := "envoy.private.direct_send.handled." + row.session + "." + message + ".1.stream-a.17.event-a"
		enroll := natsgo.NewMsg(originSubject)
		enroll.Data = origin
		enroll.Header.Set(natsgo.MsgIdHdr, originSubject)
		publishMsg(t, "dispatch", dispatch, enroll)
		awaitStored(t, hub.js, bus.Stream, originSubject, "Dispatch's origin")
		claim := natsgo.NewMsg(handlingSubject)
		claim.Data = handling
		claim.Header.Set(natsgo.MsgIdHdr, handlingSubject)
		if row.directGet == "" {
			publishMsg(t, "edge", edge, claim)
			awaitStored(t, hub.js, bus.Stream, handlingSubject, "the relay's handling record")
			got, event, err := reader.DirectSendReceivedAt(ctx, row.session, message, 1, key, token)
			require.NoError(t, err)
			require.True(t, got.Equal(at), "the control's valid handling proof was not read")
			require.Equal(t, pub.EventID, event)
			continue
		}
		for _, writer := range []struct {
			conn     *natsgo.Conn
			refusals <-chan error
		}{{host, hostRefusals}, {dispatch, dispatchRefusals}} {
			require.NoError(t, writer.conn.PublishMsg(claim))
			refusal := testwait.Receive(t, "the direct handling publish to be refused", writer.refusals)
			require.ErrorIs(t, refusal, natsgo.ErrPermissionViolation)
			require.ErrorContains(t, refusal, handlingSubject)
		}
		// A Host can ask JetStream to deliver directly to the private subject. Use the
		// exact Msg-Id it would need so header validation, not just ID comparison, is tested.
		claim.Subject = "$KV." + bus.InterestBucket + "." + row.session
		publishMsg(t, "host", host, claim)
		awaitStored(t, hub.js, "KV_"+bus.InterestBucket, claim.Subject, "the planted source value")
		require.NoError(t, host.PublishRequest("$JS.API.DIRECT.GET.KV_"+bus.InterestBucket+"."+claim.Subject, handlingSubject, []byte(row.directGet)))
		awaitStored(t, hub.js, bus.Stream, handlingSubject, "the server-written handling record")
		got, event, err := reader.DirectSendReceivedAt(ctx, row.session, message, 1, key, token)
		require.ErrorContains(t, err, "invalid direct Send record")
		require.True(t, got.IsZero())
		require.Empty(t, event)
	}
}

// underSourceID is body, a lane envelope, as a message on subject under the message id of its
// source event, as bus.Client.PublishCI sets it. A user that forges an envelope can set the same id
// on a message of any subject its grant publishes.
func underSourceID(t *testing.T, subject, body string) *natsgo.Msg {
	t.Helper()
	envelope, ok := envelopeOf([]byte(body))
	require.True(t, ok, "%s is no envelope", body)
	msg := natsgo.NewMsg(subject)
	msg.Header.Set(natsgo.MsgIdHdr, envelope.SourceEventID)
	msg.Data = []byte(body)
	return msg
}

// publishMsg publishes msg as role's connection conn and waits for the server to take it.
func publishMsg(t *testing.T, role string, conn *natsgo.Conn, msg *natsgo.Msg) {
	t.Helper()
	require.NoError(t, conn.PublishMsg(msg), "%s: publish %s", role, msg.Subject)
	require.NoError(t, conn.FlushWithContext(testnats.Context(t)), "%s: flush", role)
}

// createConsumer creates, as role's connection conn, the durable consumer config of stream, which
// names it (durable_name), with its answer under inbox, a prefix role's grant subscribes, and
// requires the server to answer it with the consumer.
func createConsumer(t *testing.T, role string, conn *natsgo.Conn, refusals <-chan error, inbox, stream string, config map[string]any) {
	t.Helper()
	name, _ := config["durable_name"].(string)
	require.NotEmpty(t, name, "the consumer's config names no durable_name")
	body, err := json.Marshal(map[string]any{"stream_name": stream, "config": config})
	require.NoError(t, err)
	made := callStream(t, role, conn, refusals, inbox+".consumer-"+name, "$JS.API.CONSUMER.CREATE."+stream+"."+name, body)
	require.True(t, made.answered && made.failed == nil, "%s: the server %s the create of %s on %s (%v)", role, made, name, stream, config)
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
		createConsumer(t, "host", conn, refusals, "_INBOX", c[0], map[string]any{
			"durable_name": c[1], "deliver_subject": laneProbe, "deliver_policy": "all", "ack_policy": "none",
		})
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

// No grant this package builds may subscribe any subject of the CI lane, so no user can give a
// push consumer aimed at the lane a subscriber to deliver to, and none reads the lane but through
// JetStream: no subscribe entry of a grant of grantTable could match a subject of
// notifications.ci.> that its subscribe deny leaves open (testnats.LaneSubscriptions), and on a
// real nats-server whose users hold every grant of grantTable, each user subscribes a check_run
// subject of the lane and is refused by name. The control is a user granted every subject, which
// subscribes the same subject and receives a message published there, so an admitted subscription
// would show as a delivery and not a refusal.
func TestEveryGrantIsRefusedAnExactSubscriptionToTheCILane(t *testing.T) {
	t.Parallel()
	grants := grantTable(t)
	for name, grant := range grants {
		require.Empty(t, testnats.LaneSubscriptions(grant.Subscribe, grant.SubscribeDeny, contracts.CITopicPrefix+">"), "%s may subscribe a subject of the CI lane", name)
	}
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
