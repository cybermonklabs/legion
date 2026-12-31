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

func streamOwners() map[string]bool {
	owners := map[string]bool{"Topology()": true, "Operator(held)": true, "OperatorHeldIn(ENVOY_NOTIFICATIONS)": true}
	for _, name := range listenerStreamOwners() {
		owners[name] = true
	}
	return owners
}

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

func configJSON(t *testing.T, config natsgo.StreamConfig) []byte {
	t.Helper()
	body, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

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
		"listener":      natsgrant.Listener("box-a", storeWords),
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

const laneProbe = contracts.CITopicPrefix + "octo-org.octo-repo.check_run"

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
	age, err := natsgrant.ConsumerAge([]string{"ACME"})
	require.NoError(t, err)
	hub := startProbeHub(t, map[string]natsgrant.Permissions{
		"baseline": age,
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

// The consumer-age job, under its own grant on a server, reads the info of each of a project's three
// wake readers and of theorem-session's watch while a wake waits for each, and each stored wake by its
// sequence. It is refused the info of the project's dispatch reader and the pull of a wake reader.
// A read fails the test as soon as the server refuses it, and a refusal has its own short wait, so a
// grant that lacks a read or holds a refused call fails in seconds and not at the test's deadline.
func TestConsumerAgeReadsAWaitingWakeOnTheBroker(t *testing.T) {
	t.Parallel()
	const (
		stream   = "ENVOY_NOTIFICATIONS"
		dispatch = "legion-go-ACME-dispatch"
	)
	// Each reader's filter is the wake subject that it reads for ACME, written out.
	wakes := []string{"notifications.legion.wake", "private.ACME.notifications.legion.wake", "notifications.legion.acme.wake"}
	filters := map[string]string{
		"legion-go-ACME-wake":         wakes[0],
		"legion-go-ACME-private-wake": wakes[1],
		"legion-go-ACME-wake-project": wakes[2],
		"theorem-session-watch-wake":  wakes[0],
		dispatch:                      wakes[0],
	}
	readers := []string{"legion-go-ACME-wake", "legion-go-ACME-private-wake", "legion-go-ACME-wake-project", "theorem-session-watch-wake"}
	age, err := natsgrant.ConsumerAge([]string{"ACME"})
	require.NoError(t, err)
	hub := startProbeHub(t, map[string]natsgrant.Permissions{"age": age})
	info, err := hub.js.StreamInfo(stream)
	require.NoError(t, err)
	config := info.Config
	config.Subjects = append(config.Subjects, wakes...)
	_, err = hub.js.UpdateStream(&config)
	require.NoError(t, err)
	for name, filter := range filters {
		_, err := hub.js.AddConsumer(stream, &natsgo.ConsumerConfig{Durable: name, FilterSubject: filter, AckPolicy: natsgo.AckExplicitPolicy})
		require.NoError(t, err)
	}
	stored := map[string]uint64{}
	for _, wake := range wakes {
		ack, err := hub.js.Publish(wake, []byte("stored wake on "+wake))
		require.NoError(t, err)
		require.Equal(t, stream, ack.Stream)
		stored[wake] = ack.Sequence
	}

	conn, errs := streamNamesConnection(t, hub.server.URL(), hub.seeds["age"], "age", natsgo.CustomInboxPrefix(natsgrant.ConsumerAgeInbox))
	for _, name := range readers {
		var consumer struct {
			natsgo.ConsumerInfo
			Error *natsgo.APIError `json:"error"`
		}
		answer := requestUnrefused(t, testnats.Context(t), conn, errs, "$JS.API.CONSUMER.INFO."+stream+"."+name, nil, "consumer-age")
		require.NoError(t, json.Unmarshal(answer.Data, &consumer), "the info of %s: %s", name, answer.Data)
		require.Nil(t, consumer.Error, "the info of %s: %s", name, answer.Data)
		require.Equal(t, name, consumer.Name)
		require.EqualValues(t, 1, consumer.NumPending, "the wake that waits for %s", name)
	}
	for _, wake := range wakes {
		var got struct {
			Message struct {
				Subject string `json:"subject"`
				Data    []byte `json:"data"`
			} `json:"message"`
			Error *natsgo.APIError `json:"error"`
		}
		answer := requestUnrefused(t, testnats.Context(t), conn, errs, "$JS.API.STREAM.MSG.GET."+stream, []byte(`{"seq":`+strconv.FormatUint(stored[wake], 10)+`}`), "consumer-age")
		require.NoError(t, json.Unmarshal(answer.Data, &got), "the stored wake on %s: %s", wake, answer.Data)
		require.Nil(t, got.Error, "the stored wake on %s: %s", wake, answer.Data)
		require.Equal(t, wake, got.Message.Subject)
		require.Equal(t, "stored wake on "+wake, string(got.Message.Data))
	}
	intakePublishRefused(t, conn, errs, "$JS.API.CONSUMER.INFO."+stream+"."+dispatch, nil)
	intakePublishRefused(t, conn, errs, "$JS.API.CONSUMER.MSG.NEXT."+stream+"."+readers[0], map[string]int{"batch": 1})
}

func (h probeHub) subscribe(t *testing.T, subject string) *natsgo.Subscription {
	t.Helper()
	sub, err := h.admin.SubscribeSync(subject)
	require.NoError(t, err)
	require.NoError(t, h.admin.FlushWithContext(testnats.Context(t)))
	return sub
}

func awaitStored(t *testing.T, js natsgo.JetStreamContext, stream, subject, what string) {
	t.Helper()
	testwait.Until(t, what, func() (error, bool) {
		_, err := js.GetLastMsg(stream, subject)
		return err, err == nil
	})
}

func write(t *testing.T, role string, conn *natsgo.Conn, subject, body string) {
	t.Helper()
	require.NoError(t, conn.Publish(subject, []byte(body)), "%s: publish %s", role, subject)
	require.NoError(t, conn.FlushWithContext(testnats.Context(t)), "%s: flush", role)
}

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

func awaitLaneBody(t *testing.T, js natsgo.JetStreamContext, body string) []*natsgo.RawStreamMsg {
	t.Helper()
	return testwait.Until(t, "the CI events stream to store "+body, func() ([]*natsgo.RawStreamMsg, bool) {
		held, err := testnats.StoredMessages(js, topology.CIEventsStream)
		return held, err == nil && slices.ContainsFunc(held, func(msg *natsgo.RawStreamMsg) bool { return string(msg.Data) == body })
	})
}

var directGetHeaders = []string{"Nats-Stream", "Nats-Subject", "Nats-Sequence", "Nats-Time-Stamp"}

func envelopeOf(data []byte) (contracts.Envelope, bool) {
	var envelope contracts.Envelope
	return envelope, json.Unmarshal(data, &envelope) == nil
}

func laneEnvelope(data []byte) bool {
	envelope, ok := envelopeOf(data)
	return ok && strings.HasPrefix(envelope.Topic, contracts.CITopicPrefix) && envelope.SourceEventID != ""
}

func headersHeld(header natsgo.Header) []string {
	return slices.DeleteFunc(slices.Clone(directGetHeaders), func(name string) bool { return header.Get(name) == "" })
}

func laneAccepts(msg *natsgo.RawStreamMsg) bool {
	envelope, _ := envelopeOf(msg.Data)
	return strings.HasPrefix(msg.Subject, contracts.CITopicPrefix) && len(headersHeld(msg.Header)) == 0 && laneEnvelope(msg.Data) &&
		laneMsgID(msg.Header.Get(natsgo.MsgIdHdr), envelope.SourceEventID)
}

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

func dedupeKeyOf(data []byte) string {
	envelope, _ := envelopeOf(data)
	return envelope.DedupeKey
}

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

type apiProbe struct {
	subject string
	body    []byte
}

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

func TestEveryMessageAUserStoresOnTheCILaneIsRefusedByTheReadersRuleOrRepeatsAKey(t *testing.T) {
	t.Parallel()
	grants := map[string]natsgrant.Permissions{
		"host":             natsgrant.Host("box-c"),
		"dispatch":         natsgrant.Dispatch("example-dispatch", storeWords),
		"webhook listener": natsgrant.WebhookListener("hook-a", storeWords),
		"edge":             edge(t, "edge-a", "PRIV"),
		"daemon":           natsgrant.Daemon(),
		"clickhouse":       natsgrant.ClickHouse(),
		"listener":         natsgrant.Listener("hub-a", storeWords),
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
		"host": natsgrant.Host("box-c"), "dispatch": natsgrant.Dispatch("dispatch-a", storeWords),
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
	for _, row := range []struct{ session, directGet, planted string }{
		{"ses_control", "", ""}, {"ses_headers", "{}", ""}, {"ses_no_headers", `{"no_hdr":true}`, ""},
		{"ses_undecodable", "{}", "no colon\r\n"}, {"ses_early_end", "{}", "\r\nAfter: the block's first empty line\r\n"},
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
		claim.Subject = "$KV." + bus.InterestBucket + "." + row.session
		if row.planted == "" {
			publishMsg(t, "host", host, claim)
			awaitStored(t, hub.js, "KV_"+bus.InterestBucket, claim.Subject, "the planted source value")
		} else {
			block := "NATS/1.0\r\n" + natsgo.MsgIdHdr + ": " + handlingSubject + "\r\n" + row.planted + "\r\n"
			testnats.PublishHeaderBlock(t, hub.server.URL(), hub.seeds["host"], claim.Subject, []byte(block), claim.Data)
		}
		require.NoError(t, host.PublishRequest("$JS.API.DIRECT.GET.KV_"+bus.InterestBucket+"."+claim.Subject, handlingSubject, []byte(row.directGet)))
		if row.planted == "" {
			awaitStored(t, hub.js, bus.Stream, handlingSubject, "the server-written handling record")
		}
		got, event, err := reader.DirectSendReceivedAt(ctx, row.session, message, 1, key, token)
		require.ErrorContains(t, err, "invalid direct Send record", row.session)
		require.True(t, got.IsZero())
		require.Empty(t, event)
	}
}

func underSourceID(t *testing.T, subject, body string) *natsgo.Msg {
	t.Helper()
	envelope, ok := envelopeOf([]byte(body))
	require.True(t, ok, "%s is no envelope", body)
	msg := natsgo.NewMsg(subject)
	msg.Header.Set(natsgo.MsgIdHdr, envelope.SourceEventID)
	msg.Data = []byte(body)
	return msg
}

func publishMsg(t *testing.T, role string, conn *natsgo.Conn, msg *natsgo.Msg) {
	t.Helper()
	require.NoError(t, conn.PublishMsg(msg), "%s: publish %s", role, msg.Subject)
	require.NoError(t, conn.FlushWithContext(testnats.Context(t)), "%s: flush", role)
}

func createConsumer(t *testing.T, role string, conn *natsgo.Conn, refusals <-chan error, inbox, stream string, config map[string]any) {
	t.Helper()
	name, _ := config["durable_name"].(string)
	require.NotEmpty(t, name, "the consumer's config names no durable_name")
	body, err := json.Marshal(map[string]any{"stream_name": stream, "config": config})
	require.NoError(t, err)
	made := callStream(t, role, conn, refusals, inbox+".consumer-"+name, "$JS.API.CONSUMER.CREATE."+stream+"."+name, body)
	require.True(t, made.answered && made.failed == nil, "%s: the server %s the create of %s on %s (%v)", role, made, name, stream, config)
}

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

func TestNoPushConsumerAHostMakesIsStoredOnTheCILaneWithoutAnExactSubscriber(t *testing.T) {
	t.Parallel()
	hub := startProbeHub(t, map[string]natsgrant.Permissions{"host": natsgrant.Host("box-c"), "listener host": natsgrant.ListenerHost("hub-a", storeWords)})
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
