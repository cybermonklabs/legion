//go:build smoke

package smoke

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
)

// The listener image refuses a send while a hub move's quiesce has narrowed the stream, so that
// it no longer captures the target's agent subject: the send is the 503 that says the message was
// not sent (contracts.MessageNotSentPrefix) and names bus.ErrSubjectNotDeployed, and nothing goes
// out, neither to a core subscriber nor to the stream.
// It is the image's check, not the source's: an image built before the refusal, once its listener
// has read the narrowed subjects, answers such a send 200 and hands it to whoever is subscribed
// at that instant over core NATS, where nothing stores it.
//
// The test creates the stream and narrows it as the quiesce does before the listener starts, so
// the listener's first read of the deployed subjects, at its start, is the narrowed list: the
// narrowing stamps the frozen generation (bustest.NarrowStream), and a start leaves a stream of a
// higher generation than its own as it is. So the first send after the listener is healthy is
// refused, and the test waits for no later read. The listener's read of the subjects every 60 s
// while it runs (streamSubjectsRefresh in internal/bus), and a narrowing it reads only then, are
// cmd/listener's TestASendWhileTheDeployedStreamLacksTheAgentSubjectAnswers503AndStoresNothing
// (subject_not_deployed_routes_test.go), on a refresh it sets short.
//
//nolint:paralleltest // it observes a 500 ms wall-clock quiet window to confirm no stray message reaches core NATS.
func TestSmokeASendWhileTheStreamLacksTheAgentSubjectAnswers503(t *testing.T) {
	const (
		target = "ses_smoke_not_deployed"
		sender = "ses_smoke_not_deployed_sender"
	)
	image := smokeImage(t)
	net, natsC := startSmokeNATS(t)
	ctx := context.Background()
	natsURL, err := natsC.ConnectionString(ctx)
	if err != nil {
		t.Fatalf("read the NATS container's address: %v", err)
	}

	// The stream's owner, as a listener or Dispatch is, creates the stream, narrows it and closes
	// before the listener starts, so no keeper of its own runs beside the listener's. Its
	// environment allows a NATS that is not this machine's, since the container's address names
	// the Docker host, which need not be this machine, and it names no credential and no proxy:
	// the container's server takes any client, and nothing of the process environment reaches it.
	owner, err := bus.ConnectOwningStream([]string{natsURL}, bus.WithReplicas(1),
		bus.WithEnvironment(func(name string) (string, bool) {
			if name == bus.AllowRemoteEnvVar {
				return "1", true
			}
			return "", false
		}))
	if err != nil {
		t.Fatalf("create the stream as its owner: %v", err)
	}
	t.Cleanup(func() { bustest.Close(t, owner) })
	bustest.NarrowStream(t, owner.JS(), nil)
	bustest.Close(t, owner)

	baseURL := startSmokeListener(t, net, image)
	register, err := apiRequest(http.MethodPost, baseURL+"/v1/interests/subscribe",
		`{"session_id":"`+target+`","topics":[],"self_subscribed":true,"delivery":{"consumer":true,"epoch":"smoke"}}`)
	if err != nil {
		t.Fatalf("register %s: %v", target, err)
	}
	register.Body.Close()
	if register.StatusCode != http.StatusOK {
		t.Fatalf("register %s: status %d", target, register.StatusCode)
	}

	conn, err := natsgo.Connect(natsURL, natsgo.Timeout(5*time.Second))
	if err != nil {
		t.Fatalf("connect to NATS: %v", err)
	}
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}

	type answer struct {
		status int
		body   string
		error  string
	}
	send := func() answer {
		t.Helper()
		resp, err := apiRequest(http.MethodPost, baseURL+"/v1/messages/send",
			`{"target_session":"`+target+`","source":"agent","source_session":"`+sender+`","message":"sent while the stream is narrowed"}`)
		if err != nil {
			t.Fatalf("POST /v1/messages/send: %v", err)
		}
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read the send's answer: %v", err)
		}
		var decoded struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(raw, &decoded)
		return answer{status: resp.StatusCode, body: string(raw), error: decoded.Error}
	}
	refused := func(a answer) bool {
		return a.status == http.StatusServiceUnavailable && strings.Contains(a.error, bus.ErrSubjectNotDeployed.Error())
	}

	// Step 1: the first send is refused. The listener read the narrowed subjects at its start, so
	// any other answer fails the test, and nothing sends again: a 200 is an old image's core
	// publish, and a 503 that does not name the refusal is a send the listener took to JetStream.
	a := send()
	if a.status == http.StatusOK {
		t.Fatalf("a send while the stream lacks the agent subject was answered 200: %s", a.body)
	}
	if !refused(a) {
		t.Fatalf("a send while the stream lacks the agent subject: status %d, want the 503 naming %q: %s", a.status, bus.ErrSubjectNotDeployed, a.body)
	}
	// The refusal opens with the prefix envoy-client reads as a message nothing stored, never with
	// "the message bus did not answer": the bus was never asked.
	if !strings.HasPrefix(a.error, contracts.MessageNotSentPrefix+": ") {
		t.Fatalf("the refusal reads %q, want it to open with %q", a.error, contracts.MessageNotSentPrefix+": ")
	}

	// Step 2: only now a core subscriber of every notification topic, and the stream's last
	// sequence as the baseline, so that step 3 reads what its own send does and nothing before it.
	received, err := conn.SubscribeSync(bus.NotificationTopicPrefix + ">")
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush the subscription: %v", err)
	}
	info, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	baseline := info.State.LastSeq

	// Step 3: one more send is refused, and nothing of it goes out. The listener asks a session
	// on consumer delivery whether it is connected before it publishes: a core request on the
	// session's relay subject (bus.DeliverSubject) carrying bus.ConnectionProbeHeader with the
	// value "1" and no body, which is no copy of the message, so the subscriber passes over that
	// probe and nothing else.
	if a := send(); !refused(a) {
		t.Fatalf("the send after the listener's read: %d %s, want the 503 naming %q", a.status, a.body, bus.ErrSubjectNotDeployed)
	}
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush the subscriber: %v", err)
	}
	quiet := time.Now().Add(500 * time.Millisecond)
	for {
		msg, err := received.NextMsg(time.Until(quiet))
		if errors.Is(err, natsgo.ErrTimeout) {
			break
		}
		if err != nil {
			t.Fatalf("read the subscriber: %v", err)
		}
		if msg.Subject == bus.DeliverSubject(target) && msg.Header.Get(bus.ConnectionProbeHeader) == "1" && len(msg.Data) == 0 {
			continue
		}
		t.Fatalf("the subscriber was handed %s (reply %q); a refused send sends nothing", msg.Subject, msg.Reply)
	}
	after, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read the stream after the send: %v", err)
	}
	if after.State.LastSeq != baseline {
		t.Fatalf("the stream's last sequence moved from %d to %d; a refused send stores nothing", baseline, after.State.LastSeq)
	}
}
