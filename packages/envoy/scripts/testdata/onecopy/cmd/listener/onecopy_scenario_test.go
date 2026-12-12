package main

// onecopy-scenario.sh copies this file into a scratch copy of cmd/listener and runs each test below
// alone, against the one nats-server it started: it is no test of this package's own suite. Each
// test reads its arguments from the environment the script sets and writes its result as JSON to
// ONECOPY_OUT.

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
)

// onecopyPrincipal is the principal the scenario's listener verifies as Dispatch's, so a send that
// carries source dispatch and a project is one Dispatch made.
const onecopyPrincipal = "system:serviceaccount:example-ns:example-dispatch"

const onecopyText = "Pick up the release notes when you are back."

func onecopyEnv(t *testing.T, name string) string {
	t.Helper()
	value := os.Getenv(name)
	if value == "" {
		t.Fatalf("onecopy: %s is not set", name)
	}
	return value
}

func onecopyWrite(t *testing.T, result any) {
	t.Helper()
	encoded, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(onecopyEnv(t, "ONECOPY_OUT"), append(encoded, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
}

func onecopyListener(t *testing.T, url string) *senderLimitRig {
	t.Helper()
	client, err := bus.ConnectOwningStream([]string{url}, bus.WithReplicas(1), answeredRequests(t))
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	t.Cleanup(client.Close)
	return newSenderLimitRigOn(t, client, url)
}

func onecopyStreamID(t *testing.T, js natsgo.JetStreamContext) string {
	t.Helper()
	info, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read %s: %v", bus.Stream, err)
	}
	return info.Config.Metadata[bus.StreamIDMetadataKey]
}

// TestOnecopySetup makes the stream with this tree's configuration (the listener's own
// connection) and registers each session of ONECOPY_TARGETS through this tree's registration
// route, which makes the session's consumer.
func TestOnecopySetup(t *testing.T) {
	t.Parallel()
	url := onecopyEnv(t, "ONECOPY_NATS_URL")
	rig := onecopyListener(t, url)
	targets := strings.Fields(onecopyEnv(t, "ONECOPY_TARGETS"))
	for _, target := range targets {
		rig.register(t, target, nil)
	}
	onecopyWrite(t, map[string]any{
		"stream_id":  onecopyStreamID(t, rig.harness.client.JS()),
		"registered": targets,
	})
}

type onecopyPublish struct {
	Subject   string `json:"subject"`
	MsgID     string `json:"msg_id"`
	DedupeKey string `json:"dedupe_key"`
}

// onecopyWatch subscribes, on a connection of its own, to both forms of target's agent subject. A
// stored publish is a core message on its subject too, so what the subscription receives is each
// publish as the stream received it, the Nats-Msg-Id it goes under included, a duplicate the
// stream drops among them.
func onecopyWatch(t *testing.T, url, target string) func() []onecopyPublish {
	t.Helper()
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	received := make(chan *natsgo.Msg, 64)
	for _, subject := range []string{"notifications.agent." + target, "notifications.agent.*." + target} {
		if _, err := conn.ChanSubscribe(subject, received); err != nil {
			t.Fatalf("subscribe to %s: %v", subject, err)
		}
	}
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	return func() []onecopyPublish {
		// The publish was answered before this flush was sent, so the server queued its copy for
		// this connection ahead of the flush's answer.
		if err := conn.Flush(); err != nil {
			t.Fatal(err)
		}
		var published []onecopyPublish
		for {
			select {
			case msg := <-received:
				var envelope struct {
					DedupeKey string `json:"dedupe_key"`
				}
				if err := json.Unmarshal(msg.Data, &envelope); err != nil {
					t.Fatalf("decode the publish on %s: %v", msg.Subject, err)
				}
				published = append(published, onecopyPublish{Subject: msg.Subject, MsgID: msg.Header.Get(natsgo.MsgIdHdr), DedupeKey: envelope.DedupeKey})
			default:
				return published
			}
		}
	}
}

// TestOnecopyListenerSend makes one send through this tree's POST /v1/messages/send as Dispatch
// makes it, to ONECOPY_TARGET under the idempotency key ONECOPY_KEY, naming ONECOPY_PROJECT when it
// is set and no project otherwise.
func TestOnecopyListenerSend(t *testing.T) {
	t.Parallel()
	url := onecopyEnv(t, "ONECOPY_NATS_URL")
	target, key, project := onecopyEnv(t, "ONECOPY_TARGET"), onecopyEnv(t, "ONECOPY_KEY"), os.Getenv("ONECOPY_PROJECT")
	rig := onecopyListener(t, url)
	rig.deps.dispatchPrincipal = onecopyPrincipal
	watch := onecopyWatch(t, url, target)
	body := map[string]any{"target_session": target, "source": "dispatch", "message": onecopyText, "idempotency_key": key}
	if project != "" {
		body["project"] = project
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	request := postJSON("/v1/messages/send", string(encoded))
	answer := serveLimited(t, rig.mux, rig.harness.logs.String, request.WithContext(withVerifiedPrincipal(request.Context(), onecopyPrincipal)))
	onecopyWrite(t, map[string]any{
		"writer":    "listener",
		"target":    target,
		"key":       key,
		"project":   project,
		"status":    answer.status,
		"duplicate": answer.Duplicate,
		"answer":    json.RawMessage(answer.raw),
		"published": watch(),
	})
}

type onecopyPosition struct {
	Consumer uint64 `json:"consumer_seq"`
	Stream   uint64 `json:"stream_seq"`
}

// TestOnecopyRead reads the stream whole: its identity, every message it stores (sequence,
// subject, headers and data) and every consumer's filter and positions. It changes nothing.
func TestOnecopyRead(t *testing.T) {
	t.Parallel()
	conn := testnats.Connect(t, onecopyEnv(t, "ONECOPY_NATS_URL"))
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(natsgo.MaxWait(30 * time.Second))
	if err != nil {
		t.Fatal(err)
	}
	info, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read %s: %v", bus.Stream, err)
	}
	type stored struct {
		Sequence uint64              `json:"sequence"`
		Subject  string              `json:"subject"`
		Headers  map[string][]string `json:"headers"`
		Data     string              `json:"data"`
	}
	messages := []stored{}
	for seq := info.State.FirstSeq; info.State.Msgs > 0 && seq <= info.State.LastSeq; seq++ {
		msg, err := js.GetMsg(bus.Stream, seq)
		if err != nil {
			t.Fatalf("read message %d of %s: %v", seq, bus.Stream, err)
		}
		messages = append(messages, stored{Sequence: msg.Sequence, Subject: msg.Subject, Headers: msg.Header, Data: string(msg.Data)})
	}
	type consumer struct {
		Name           string          `json:"name"`
		FilterSubjects []string        `json:"filter_subjects"`
		Delivered      onecopyPosition `json:"delivered"`
		AckFloor       onecopyPosition `json:"ack_floor"`
		NumPending     uint64          `json:"num_pending"`
		NumAckPending  int             `json:"num_ack_pending"`
	}
	consumers := []consumer{}
	for each := range js.Consumers(bus.Stream) {
		filters := slices.Clone(each.Config.FilterSubjects)
		if each.Config.FilterSubject != "" {
			filters = append([]string{each.Config.FilterSubject}, filters...)
		}
		consumers = append(consumers, consumer{
			Name:           each.Name,
			FilterSubjects: filters,
			Delivered:      onecopyPosition{Consumer: each.Delivered.Consumer, Stream: each.Delivered.Stream},
			AckFloor:       onecopyPosition{Consumer: each.AckFloor.Consumer, Stream: each.AckFloor.Stream},
			NumPending:     each.NumPending,
			NumAckPending:  each.NumAckPending,
		})
	}
	slices.SortFunc(consumers, func(a, b consumer) int { return strings.Compare(a.Name, b.Name) })
	onecopyWrite(t, map[string]any{
		"stream_id": info.Config.Metadata[bus.StreamIDMetadataKey],
		"messages":  messages,
		"consumers": consumers,
	})
}
