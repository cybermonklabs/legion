package main

// The driver copies this template into each release so every request uses that release's routes.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/testnats"
)

// Dispatch's source stamp is accepted only on its verified principal.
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
	Subject   string              `json:"subject"`
	MsgID     string              `json:"msg_id"`
	DedupeKey string              `json:"dedupe_key"`
	Headers   map[string][]string `json:"headers"`
	Data      string              `json:"data"`
}

// A core subscription also observes the duplicate publications JetStream does not retain.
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
				published = append(published, onecopyPublish{
					Subject: msg.Subject, MsgID: msg.Header.Get(natsgo.MsgIdHdr), DedupeKey: envelope.DedupeKey,
					Headers: msg.Header, Data: string(msg.Data),
				})
			default:
				return published
			}
		}
	}
}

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

type onecopyConsumer struct {
	Name           string          `json:"name"`
	FilterSubjects []string        `json:"filter_subjects"`
	Delivered      onecopyPosition `json:"delivered"`
	AckFloor       onecopyPosition `json:"ack_floor"`
	NumPending     uint64          `json:"num_pending"`
	NumAckPending  int             `json:"num_ack_pending"`
}

func onecopyConsumerState(info *natsgo.ConsumerInfo) onecopyConsumer {
	filters := slices.Clone(info.Config.FilterSubjects)
	if info.Config.FilterSubject != "" {
		filters = append([]string{info.Config.FilterSubject}, filters...)
	}
	return onecopyConsumer{
		Name: info.Name, FilterSubjects: filters,
		Delivered:     onecopyPosition{Consumer: info.Delivered.Consumer, Stream: info.Delivered.Stream},
		AckFloor:      onecopyPosition{Consumer: info.AckFloor.Consumer, Stream: info.AckFloor.Stream},
		NumPending:    info.NumPending,
		NumAckPending: info.NumAckPending,
	}
}

func TestOnecopyScoped(t *testing.T) {
	t.Parallel()
	const target = "ses_onecopy_scoped"
	const allowed = "notifications.dispatch.issue.PRIV.PRIV-1.comment.created"
	const refused = "notifications.dispatch.issue.INFRA.INFRA-1.comment.created"
	const path = "/v1/interests/subscribe"
	rig := onecopyListener(t, onecopyEnv(t, "ONECOPY_NATS_URL"))
	broker := ciphertokentest.NewStubBroker(t)
	caller := ciphertokentest.NewCaller(t)
	projects := []string{"PRIV", "SECOND"}
	handler := apiAuth(listenerAPIAuth{
		brokers: listenerBrokerTokens(t, broker), edgeProjects: projects, logger: rig.harness.config.logger,
	}, rig.mux)
	named := sessionAnswer(target, "outside@example.com", caller.JKT())
	named.ProjectScope, named.Projects = ciphertoken.ProjectScopeNamed, []string{"PRIV"}
	person := sessionAnswer(target, "outside@example.com", caller.JKT())
	person.Projects = []string{"SECOND"}
	empty := sessionAnswer(target, "outside@example.com", caller.JKT())
	empty.Projects = []string{}
	exchanges := []map[string]any{}
	for _, row := range []struct {
		name   string
		grant  ciphertoken.Introspection
		topic  string
		status int
		reason string
		code   string
	}{
		{"named-granted", named, allowed, http.StatusOK, "", ""},
		{"person-refused", person, allowed, http.StatusForbidden, "topic_not_in_project", ""},
		{"named-refused", named, refused, http.StatusForbidden, "topic_not_in_project", ""},
		{"empty-refused", empty, allowed, http.StatusForbidden, "token_not_admitted", ""},
		{"inactive-token", ciphertoken.Introspection{Active: false}, allowed, http.StatusUnauthorized, "", "BROKER_TOKEN_NOT_ACTIVE"},
	} {
		token := "onecopy-" + row.name
		broker.Says(token, row.grant)
		// Name the own-topic form explicitly so this authorization exchange does not also test
		// which own topics the registration planner adds implicitly.
		body := consumerRegistration(target, "epoch-onecopy-scoped", row.topic, "notifications.agent.*."+target)
		answer := httptest.NewRecorder()
		handler.ServeHTTP(answer, brokerTokenRequest(t, caller, http.MethodPost, path, token, body))
		var refusal struct {
			Reason  string   `json:"reason"`
			Code    string   `json:"code"`
			Refused []string `json:"refused"`
		}
		if err := json.Unmarshal(answer.Body.Bytes(), &refusal); err != nil {
			t.Fatalf("%s: decode %s: %v", row.name, answer.Body.String(), err)
		}
		if answer.Code != row.status || refusal.Reason != row.reason || refusal.Code != row.code {
			t.Fatalf("%s: status %d, body %s; want status %d, reason %q, code %q",
				row.name, answer.Code, answer.Body.String(), row.status, row.reason, row.code)
		}
		if row.reason == "topic_not_in_project" && !slices.Equal(refusal.Refused, []string{row.topic}) {
			t.Fatalf("%s: refused %v, want only %s", row.name, refusal.Refused, row.topic)
		}
		exchanges = append(exchanges, map[string]any{
			"name": row.name, "method": http.MethodPost, "path": path, "request": body,
			"grant": map[string]any{
				"active": row.grant.Active, "session": row.grant.Session,
				"project_scope": row.grant.ProjectScope, "projects": row.grant.Projects,
			},
			"status": answer.Code, "headers": answer.Header().Clone(),
			"answer": json.RawMessage(answer.Body.Bytes()), "bytes": answer.Body.String(),
		})
	}
	onecopyWrite(t, map[string]any{
		"stream_id": onecopyStreamID(t, rig.harness.client.JS()), "edge_projects": projects, "exchanges": exchanges,
	})
}

func TestOnecopyConsume(t *testing.T) {
	t.Parallel()
	target := onecopyEnv(t, "ONECOPY_TARGET")
	conn := testnats.Connect(t, onecopyEnv(t, "ONECOPY_NATS_URL"))
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(natsgo.MaxWait(30 * time.Second))
	if err != nil {
		t.Fatal(err)
	}
	streamID := onecopyStreamID(t, js)
	name, ok := bus.SessionConsumerName(target)
	if !ok {
		t.Fatalf("%s names no consumer", target)
	}
	before, err := js.ConsumerInfo(bus.Stream, name)
	if err != nil {
		t.Fatal(err)
	}
	state := onecopyConsumerState(before)
	if state.Delivered.Consumer != 0 || state.AckFloor.Consumer != 0 || state.NumPending != 1 || state.NumAckPending != 0 ||
		len(state.FilterSubjects) != 4 ||
		!slices.Contains(state.FilterSubjects, "notifications.agent."+target) ||
		!slices.Contains(state.FilterSubjects, "notifications.agent.*."+target) ||
		!slices.Contains(state.FilterSubjects, "notifications.dispatch.issue.PRIV-1.comment.created") ||
		!slices.Contains(state.FilterSubjects, "notifications.dispatch.issue.PRIV.PRIV-1.comment.created") {
		t.Fatalf("the granted consumer changed before its first pull: %+v", state)
	}
	pull, err := js.PullSubscribe("", name, natsgo.Bind(bus.Stream, name))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = pull.Unsubscribe() }()
	messages, err := pull.Fetch(1, natsgo.Context(testnats.Context(t)))
	if err != nil || len(messages) != 1 {
		t.Fatalf("fetch the retained message: %d messages, %v", len(messages), err)
	}
	message := messages[0]
	meta, err := message.Metadata()
	if err != nil {
		t.Fatal(err)
	}
	if message.Subject != "notifications.agent."+target || meta.Sequence.Consumer != 1 || meta.Sequence.Stream == 0 || meta.NumDelivered != 1 {
		t.Fatalf("unexpected retained delivery: subject %s, metadata %+v", message.Subject, meta)
	}
	if err := message.AckSync(natsgo.Context(testnats.Context(t))); err != nil {
		t.Fatalf("acknowledge the retained message: %v", err)
	}
	after, err := js.ConsumerInfo(bus.Stream, name)
	if err != nil {
		t.Fatal(err)
	}
	advanced := onecopyConsumerState(after)
	want := onecopyPosition{Consumer: 1, Stream: meta.Sequence.Stream}
	if advanced.Delivered != want || advanced.AckFloor != want || advanced.NumPending != 0 || advanced.NumAckPending != 0 ||
		!slices.Equal(state.FilterSubjects, advanced.FilterSubjects) || onecopyStreamID(t, js) != streamID {
		t.Fatalf("the acknowledgement did not preserve the stream and advance its consumer: before %+v, after %+v", state, advanced)
	}
	onecopyWrite(t, map[string]any{
		"stream_id": streamID, "consumer_before": state, "consumer_after": advanced,
		"message": map[string]any{
			"sequence": meta.Sequence.Stream, "consumer_sequence": meta.Sequence.Consumer,
			"num_delivered": meta.NumDelivered, "subject": message.Subject, "headers": message.Header, "data": string(message.Data),
		},
	})
}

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
	consumers := []onecopyConsumer{}
	for each := range js.Consumers(bus.Stream) {
		consumers = append(consumers, onecopyConsumerState(each))
	}
	slices.SortFunc(consumers, func(a, b onecopyConsumer) int { return strings.Compare(a.Name, b.Name) })
	onecopyWrite(t, map[string]any{
		"stream_id": info.Config.Metadata[bus.StreamIDMetadataKey],
		"messages":  messages,
		"consumers": consumers,
	})
}
