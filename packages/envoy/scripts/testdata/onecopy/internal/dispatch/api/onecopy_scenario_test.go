package api

// onecopy-scenario.sh copies this file into a scratch copy of internal/dispatch/api, at the head and
// at each Dispatch build it holds the head to, and runs its test alone against the one nats-server
// it started: it is no test of this package's own suite. It calls nothing of contracts' builders,
// so it compiles against each build's own AgentSendEnvelope, whatever its parameters.

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testnats"
)

const onecopyText = "Pick up the release notes when you are back."

func onecopyEnv(t *testing.T, name string) string {
	t.Helper()
	value := os.Getenv(name)
	if value == "" {
		t.Fatalf("onecopy: %s is not set", name)
	}
	return value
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

// TestOnecopyDispatchQueued queues one message for ONECOPY_TARGET under the attempt key ONECOPY_KEY
// as Dispatch queues a targeted message whose send found no live session: queueForUnknownSession,
// which builds the envelope (queuedEnvelope) and publishes it through the server's AgentPublisher,
// here a bus client as cmd/dispatch connects one.
func TestOnecopyDispatchQueued(t *testing.T) {
	t.Parallel()
	url := onecopyEnv(t, "ONECOPY_NATS_URL")
	target, key := onecopyEnv(t, "ONECOPY_TARGET"), onecopyEnv(t, "ONECOPY_KEY")
	publisher, err := bus.ConnectOwningStream([]string{url}, bus.WithReplicas(1), bus.WithName("onecopy-dispatch"))
	if err != nil {
		t.Fatalf("connect Dispatch's publisher: %v", err)
	}
	t.Cleanup(publisher.Close)
	watch := onecopyWatch(t, url, target)
	lifetime, stop := context.WithCancel(t.Context())
	defer stop()
	served := register(http.NewServeMux(), lifetime, Deps{AgentPublisher: publisher})
	pending := pendingMessageDelivery{resolved: ResolvedMention{attemptSessionID: target, Delivery: "send"}}
	outcome, cutoff := served.queueForUnknownSession(t.Context(), model.Message{Body: onecopyText}, pending, key,
		contracts.ExpectsReplyOptional, "no live session "+target)
	answer := map[string]any{"queued": outcome.queued, "duplicate": outcome.duplicate, "failure": outcome.failure}
	if outcome.envelopeID != nil {
		answer["envelope_id"] = *outcome.envelopeID
	}
	if cutoff != nil {
		answer["cutoff"] = cutoff.Error()
	}
	encoded, err := json.Marshal(map[string]any{
		"writer":    "dispatch",
		"target":    target,
		"key":       key,
		"duplicate": outcome.duplicate,
		"answer":    answer,
		"published": watch(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(onecopyEnv(t, "ONECOPY_OUT"), append(encoded, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
}
