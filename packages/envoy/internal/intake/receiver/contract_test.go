package receiver_test

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/intake/bodies"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestARedeliveryWithinTheDuplicateWindowAddsNoCopy(t *testing.T) {
	t.Parallel()
	rig, served := realReceiver(t, nil)
	for _, route := range delivery.Routes() {
		for range 2 {
			request := intaketest.GitHubRequest(t, "/webhook/github", "push", "duplicate", []byte(`{}`), nil)
			if route == delivery.Slack {
				request = intaketest.SlackRequest(t, "/webhook/slack", []byte(`{"type":"event_callback","event_id":"duplicate"}`), time.Now())
			}
			require.Equal(t, http.StatusOK, served.serve(request).Code)
		}
		require.EqualValues(t, 1, intaketest.Count(served.registry, "envoy_intake_deliveries_total", map[string]string{"route": string(route), "outcome": "duplicate"}))
		messages := intaketest.Take(t, rig.JS, route, 1)
		require.Equal(t, delivery.MessageID(intaketest.Identity(t, route, "duplicate", messages[0].Header.Get("Envoy-Intake-Digest"))), messages[0].Header.Get(nats.MsgIdHdr))
	}
	require.EqualValues(t, 2, rig.Stored(t))
}

func TestIdsThatDifferOnlyInATrailingSpaceAreBothStored(t *testing.T) {
	t.Parallel()
	rig, served := realReceiver(t, nil)
	for _, id := range []string{"same", "same "} {
		body, err := json.Marshal(map[string]string{"type": "event_callback", "event_id": id})
		require.NoError(t, err)
		require.Equal(t, http.StatusOK, served.serve(intaketest.SlackRequest(t, "/webhook/slack", body, time.Now())).Code)
	}
	require.EqualValues(t, 2, rig.Stored(t))
	for i, message := range intaketest.Take(t, rig.JS, delivery.Slack, 2) {
		d, err := delivery.Read(testnats.Context(t), message, nil)
		require.NoError(t, err)
		require.Equal(t, []string{"same", "same "}[i], d.SenderID)
	}
}

func TestASenderIdAbove64KiBIsStoredAndProcessed(t *testing.T) {
	t.Parallel()
	rig, served := realReceiver(t, nil)
	id := strings.Repeat("L", 70<<10)
	body, err := json.Marshal(map[string]string{"type": "event_callback", "event_id": id})
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, served.serve(intaketest.SlackRequest(t, "/webhook/slack", body, time.Now())).Code)
	message := intaketest.Take(t, rig.JS, delivery.Slack, 1)[0]
	d, err := delivery.Read(testnats.Context(t), message, nil)
	require.NoError(t, err)
	require.Equal(t, id, d.SenderID)
	require.Equal(t, body, d.Body)
	require.Equal(t, delivery.MessageID(intaketest.Identity(t, d.Route, id, d.Digest)), message.Header.Get(nats.MsgIdHdr))
}

func TestAnySenderIdIsStoredUnderItsToken(t *testing.T) {
	t.Parallel()
	for _, large := range []bool{false, true} {
		t.Run(fmt.Sprint(large), func(t *testing.T) {
			rig, served := realReceiver(t, nil)
			objects, err := rig.JS.ObjectStore(bus.IntakeBodiesBucket)
			require.NoError(t, err)
			ids := []string{"a.b", "a b", "*", ">", strings.Repeat("x", 300)}
			for _, id := range ids {
				padding := ""
				if large {
					padding = strings.Repeat("x", 600<<10)
				}
				body, err := json.Marshal(map[string]string{"type": "event_callback", "event_id": id, "padding": padding})
				require.NoError(t, err)
				require.LessOrEqual(t, len(body), 1<<20)
				request := intaketest.SlackRequest(t, "/webhook/slack", body, time.Now())
				request.Header.Set("X-GitHub-Hook-Installation-Target-Type", "integration")
				require.Equal(t, http.StatusOK, served.serve(request).Code)
				message := intaketest.Take(t, rig.JS, delivery.Slack, 1)[0]
				d, err := delivery.Read(testnats.Context(t), message, objects)
				require.NoError(t, err)
				require.Equal(t, id, d.SenderID)
				require.Empty(t, d.TargetType, "Slack must not store GitHub hook headers")
				require.Equal(t, body, d.Body)
				identity := intaketest.Identity(t, delivery.Slack, id, d.Digest)
				require.Equal(t, delivery.Subject(identity, d.Attempt), message.Subject)
				require.LessOrEqual(t, len(message.Subject), 86)
				require.Equal(t, delivery.MessageID(identity), message.Header.Get(nats.MsgIdHdr))
				if large {
					require.Equal(t, delivery.ObjectName(identity, d.Attempt), d.Object)
					require.LessOrEqual(t, len(d.Object), 127)
					require.LessOrEqual(t, len("$O."+bus.IntakeBodiesBucket+".M."+base64.URLEncoding.EncodeToString([]byte(d.Object))), 197)
				}
			}
		})
	}
}

func TestTheReceiverStoresEveryEventAndAction(t *testing.T) {
	t.Parallel()
	rig, served := realReceiver(t, nil)
	unknownAction, err := os.ReadFile("testdata/workflow_job-unknown_action.json")
	require.NoError(t, err)
	unknownRepository, err := os.ReadFile("testdata/workflow_job-unknown_repository.json")
	require.NoError(t, err)
	rows := []struct {
		event string
		body  []byte
	}{
		{"push", unknownRepository},
		{"unrecognized_event", unknownAction},
		{"workflow_job", unknownAction},
		{"workflow_job", unknownRepository},
	}
	for _, action := range []string{"queued", "in_progress", "completed", "waiting"} {
		rows = append(rows, struct {
			event string
			body  []byte
		}{"workflow_job", intaketest.GitHubFixture(t, "recorded/workflow_job-"+action+".json")})
	}
	for i, row := range rows {
		body := row.body
		require.Equal(t, http.StatusOK, served.serve(intaketest.GitHubRequest(t, "/webhook/github", row.event, fmt.Sprint(i), body, nil)).Code)
		d, err := delivery.Read(testnats.Context(t), intaketest.Take(t, rig.JS, delivery.GitHub, 1)[0], nil)
		require.NoError(t, err)
		require.Equal(t, row.event, d.Event)
		require.Equal(t, "integration", d.TargetType)
		require.Equal(t, body, d.Body)
	}
	require.EqualValues(t, len(rows), rig.Stored(t))
}

func TestADeleteIsTwoPurgesAndLeavesNothing(t *testing.T) {
	for _, later := range []bool{false, true} {
		t.Run(map[bool]string{false: "receiver refusal", true: "later put with same name"}[later], func(t *testing.T) {
			rig, served := realReceiver(t, nil, intaketest.DeliveriesMessages(1))
			stream := "OBJ_" + bus.IntakeBodiesBucket
			purges, err := rig.Conn.SubscribeSync("$JS.API.STREAM.PURGE." + stream)
			require.NoError(t, err)
			defer purges.Unsubscribe()
			require.NoError(t, rig.Conn.Flush())
			if !later {
				require.Equal(t, 200, served.serve(intaketest.GitHubRequest(t, "/webhook/github", "push", "fill", []byte(`{}`), nil)).Code)
				require.Equal(t, 503, served.serve(intaketest.GitHubRequest(t, "/webhook/github", "push", "refused", paddedBody(600<<10), nil)).Code)
				info, err := rig.JS.StreamInfo(stream, &nats.StreamInfoRequest{SubjectsFilter: "$O." + bus.IntakeBodiesBucket + ".>"})
				require.NoError(t, err)
				require.Zero(t, info.State.Msgs)
				require.Empty(t, info.State.Subjects)
			} else {
				name := delivery.ObjectName(intaketest.Identity(t, delivery.GitHub, "same-name", strings.Repeat("a", 64)), "attempt")
				store, err := bodies.Open(rig.JS, bus.IntakeBodiesBucket)
				require.NoError(t, err)
				require.NoError(t, store.Put(testnats.Context(t), name, bytes.Repeat([]byte("old"), 60000)))
				meta := "$O." + bus.IntakeBodiesBucket + ".M." + base64.URLEncoding.EncodeToString([]byte(name))
				old, err := rig.JS.GetLastMsg(stream, meta)
				require.NoError(t, err)
				proxy := testnats.StartProxy(t, rig.URL)
				held := proxy.Withhold("$JS.API.STREAM.PURGE."+stream, fmt.Sprintf(`"seq":%d`, old.Sequence+1))
				defer held.Release()
				conn, err := testnats.ConnectSeed(t, proxy.URL(), "", nats.Name(t.Name()), nats.CustomInboxPrefix("_INBOX_delete"))
				require.NoError(t, err)
				t.Cleanup(conn.Close)
				js, err := conn.JetStream(testnats.MaxWait(t))
				require.NoError(t, err)
				deleting, err := bodies.Open(js, bus.IntakeBodiesBucket)
				require.NoError(t, err)
				done := make(chan error, 1)
				go func() { done <- deleting.Delete(testnats.Context(t), name) }()
				testwait.Receive(t, "metadata purge held after chunk purge", held.Held())
				newBody := []byte("new body's complete bytes")
				require.NoError(t, store.Put(testnats.Context(t), name, newBody))
				held.Release()
				require.NoError(t, testwait.Receive(t, "two-purge deletion", done))
				latest, err := rig.JS.GetLastMsg(stream, meta)
				require.NoError(t, err)
				require.Greater(t, latest.Sequence, old.Sequence)
				read, err := store.Objects().GetBytes(name)
				require.NoError(t, err)
				require.Equal(t, newBody, read)
			}
			require.NoError(t, rig.Conn.Flush())
			pending, _, err := purges.Pending()
			require.NoError(t, err)
			var own []nats.StreamPurgeRequest
			for range pending {
				message, err := purges.NextMsgWithContext(testwait.Context(t))
				require.NoError(t, err)
				if later && !strings.HasPrefix(message.Reply, "_INBOX_delete.") {
					continue
				}
				var purge nats.StreamPurgeRequest
				require.NoError(t, json.Unmarshal(message.Data, &purge))
				own = append(own, purge)
			}
			require.Len(t, own, 2, "delete must send exactly two purges")
			require.Contains(t, own[0].Subject, ".C.")
			require.Zero(t, own[0].Sequence)
			require.Contains(t, own[1].Subject, ".M.")
			require.Positive(t, own[1].Sequence)
		})
	}
}

func TestNeitherProgramMakesADurableOrAConsumerOnTheDeliveryStream(t *testing.T) {
	t.Parallel()
	rig, served := realReceiver(t, nil, intaketest.DeliveriesMessages(3))
	const unrelatedStream = "UNRELATED"
	testnats.CreateStreamOn(t, rig.Conn, nats.StreamConfig{Name: unrelatedStream, Subjects: []string{"unrelated.>"}, Storage: nats.MemoryStorage})
	_, err := rig.JS.AddConsumer(unrelatedStream, &nats.ConsumerConfig{Durable: "unrelated-reader", AckPolicy: nats.AckExplicitPolicy})
	require.NoError(t, err)
	inventory := func() map[string]map[string]nats.ConsumerConfig {
		consumers := make(map[string]map[string]nats.ConsumerConfig)
		for stream := range rig.JS.StreamNames() {
			consumers[stream] = make(map[string]nats.ConsumerConfig)
			for info := range rig.JS.ConsumersInfo(stream) {
				consumers[stream][info.Name] = info.Config
			}
		}
		return consumers
	}
	before := inventory()
	advisories, err := rig.Conn.SubscribeSync("$JS.EVENT.ADVISORY.CONSUMER.CREATED.>")
	require.NoError(t, err)
	defer advisories.Unsubscribe()
	require.NoError(t, rig.Conn.Flush())
	for i, id := range []string{"small", "large", "large", "refusal", "full"} {
		body := []byte(`{}`)
		if i > 0 {
			body = paddedBody(600 << 10)
		}
		code := served.serve(intaketest.GitHubRequest(t, "/webhook/github", "push", id, body, nil)).Code
		if i == 4 {
			require.Equal(t, 503, code)
		} else {
			require.Equal(t, 200, code)
		}
	}
	// A fresh receiver uses the same stores without replacing either durable.
	restarted := rig.StartReceiver(t, intaketest.ReceiverSetup{})
	require.Equal(t, 200, intaketest.Send(t, intaketest.GitHubRequest(t, restarted.URL(t, delivery.GitHub), "push", "small", []byte(`{}`), nil)))
	require.NoError(t, rig.Conn.Flush())
	pending, _, err := advisories.Pending()
	require.NoError(t, err)
	for range pending {
		message, err := advisories.NextMsgWithContext(testwait.Context(t))
		require.NoError(t, err)
		var event struct{ Stream, Consumer string }
		require.NoError(t, json.Unmarshal(message.Data, &event))
		require.NotEqual(t, bus.IntakeDeliveriesStream, event.Stream, "receiver created a delivery consumer: %s", message.Data)
		info, err := rig.JS.ConsumerInfo(event.Stream, event.Consumer)
		require.NoError(t, err)
		require.Equal(t, "OBJ_"+bus.IntakeBodiesBucket, event.Stream)
		require.Empty(t, info.Config.Durable)
		require.EqualValues(t, 1, info.Config.Replicas)
	}
	after := inventory()
	bodyStream := "OBJ_" + bus.IntakeBodiesBucket
	for name, config := range after[bodyStream] {
		if _, existed := before[bodyStream][name]; !existed {
			require.Empty(t, config.Durable)
			require.EqualValues(t, 1, config.Replicas)
			delete(after[bodyStream], name)
		}
	}
	var names []string
	for name := range after[bus.IntakeDeliveriesStream] {
		names = append(names, name)
	}
	slices.Sort(names)
	require.Equal(t, []string{bus.IntakeGitHubDurable, bus.IntakeSlackDurable}, names)
	require.Equal(t, before, after, "receiver changed the preprovisioned consumer inventory")
}
