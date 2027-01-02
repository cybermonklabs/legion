//go:build testhooks

package writes_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerservertest"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestTheActualDispatchQueueAndKeyedListenerShareADirectSendSequence(t *testing.T) {
	t.Parallel()
	keyFile := filepath.Join(t.TempDir(), "public-message-id-key")
	if err := os.WriteFile(keyFile, []byte(strings.Repeat("19", 32)), 0o600); err != nil {
		t.Fatalf("write the message id key: %v", err)
	}
	_, natsURL := testnats.Start(t)
	var publisher *envoybustest.Client
	rig := newDispatchSendRig(t, func(input *api.DepsInput) {
		publisher = envoybustest.TestClient(t, natsURL, envoybustest.WithEnvironment(func(name string) (string, bool) {
			if name == envoybustest.MessageIDKeyFileEnvVar {
				return keyFile, true
			}
			return "", false
		}))
		input.AgentPublisher = publisher
		input.ListenerTakeoverWindow = apitest.TestTakeoverWindow
	}, listenerservertest.WithNATSURL(natsURL))
	const target, text = "ses_keyed_actual_queue", "the actual queue and listener share one direct publication"
	response := rig.asHuman(t, http.MethodPost, "/api/v1/agents/"+target+"/messages", map[string]any{"body": text, "delivery": rigDeliveryMode})
	if response.Code != http.StatusCreated {
		t.Fatalf("message %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	message := decodeRigBody[rigMessage](t, response)
	attempt := rig.awaitTry(t, "the relay to queue the message", settled, message.ID, "session:"+target)
	if attempt.attempt.State != "queued" || attempt.attempt.Error != nil {
		t.Fatalf("the message's attempt: %s; want it queued", attempt)
	}
	stored, err := publisher.LastStoredMessage(t.Context(), contracts.LegacyAgentSubject(target))
	if err != nil || !strings.HasPrefix(stored.MsgID, "envoy.storage.v1.") {
		t.Fatalf("the queued copy is stored under %q (%v), want an id of the message id key", stored.MsgID, err)
	}
	var queued contracts.Envelope
	if err := json.Unmarshal(stored.Data, &queued); err != nil {
		t.Fatalf("decode the queued copy: %v", err)
	}
	receiver := rig.server.Register(t, target, "Receiver of the actual queued message", rigCapabilities...)
	if handed := receiver.Heard(t, []string{message.ID})[message.ID]; len(handed) != 1 ||
		handed[0].Envelope.EventID != queued.EventID || handed[0].Envelope.DedupeKey != queued.DedupeKey {
		t.Fatalf("a listener without the key handed the session %+v, want the queued copy %s under %q once", handed, queued.EventID, queued.DedupeKey)
	}
	rig.server.Stop(t)

	request, err := json.Marshal(listenerwire.SendRequest{TargetSession: target, MessageBody: listenerwire.MessageBody{
<<<<<<< HEAD:packages/envoy/internal/dispatch/api/tests/rest/keyed_listener_sends_test.go
		Source: "dispatch", Message: queued.PayloadSummary, Payload: &queued.Payload, IdempotencyKey: message.ID + ":" + rigDeliveryMode,
	}, ControllerDelivery: contracts.ControllerDeliveryDeliberate})
=======
		Source: "dispatch", Message: queued.PayloadSummary, Payload: &queued.Payload,
		IdempotencyKey: model.CommentMentionIdempotencyKey(message.ID, "session:"+target, rigDeliveryMode, 1),
	}})
>>>>>>> 0db96eb6b7ed7064f11f4664698cc65ca2ea9993:packages/envoy/internal/dispatch/api/tests/writes/keyed_listener_sends_test.go
	if err != nil {
		t.Fatalf("encode the same send for the listener: %v", err)
	}
	for _, listener := range []string{"the listener with the key", "that listener after a restart"} {
		keyed := listenerservertest.Start(t, listenerservertest.WithNATSURL(natsURL), listenerservertest.WithMessageIDKeyFile(keyFile))
		for range 2 {
			send, err := http.NewRequestWithContext(t.Context(), http.MethodPost, keyed.URL+"/v1/messages/send", bytes.NewReader(request))
			if err != nil {
				t.Fatalf("build the send: %v", err)
			}
			send.Header.Set("Content-Type", "application/json")
			send.Header.Set("Authorization", "Bearer "+keyed.Token(t, listenerservertest.DispatchPrincipal))
			send.Header.Set(listenerwire.ReadsHeader, listenerwire.ReadsKeyTaken)
			answer := askListener(send)
			answer.requireOK(t, listener+"'s answer to the same send")
			var sent listenerwire.SendResponse
			if err := json.Unmarshal(answer.body, &sent); err != nil || !sent.Duplicate || sent.EventID != queued.EventID {
				t.Fatalf("%s answered %s (%v), want the queued event %s as a duplicate", listener, answer.body, err, queued.EventID)
			}
		}
		keyed.Stop(t)
	}
	if copies := rig.server.StoredForSession(t, target, message.ID); copies != 1 {
		t.Fatalf("the stream holds %d copies of the direct message, want the one that Dispatch queued", copies)
	}
}
