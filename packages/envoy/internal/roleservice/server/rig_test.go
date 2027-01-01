package server

import (
	"encoding/json"
	"log/slog"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/micro"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func TestMain(m *testing.M) { os.Exit(cmdtest.Main(m)) }

const (
	sender = "ses_sender"
	person = "person:lovelace@example.com"
)

func named(projects ...string) native.CanonicalScope {
	return native.CanonicalScope{Scope: native.RoleScopeNamed, Projects: projects, OnBehalfOf: person}
}

func everyProject() native.CanonicalScope {
	return native.CanonicalScope{Scope: native.RoleScopeAll, Projects: []string{}, OnBehalfOf: person}
}

func behind(who string, scope native.CanonicalScope) native.CanonicalScope {
	scope.OnBehalfOf = who
	return scope
}

type rig struct {
	endpoint *Endpoint
	logs     *logtest.Buffer
	registry *metrics.Registry
}

func trustedHere() TrustedScopes {
	return TrustedScopes{
		{native.RoleCallerDaemon, "infra"}:        behind("daemon:infra", named("INFRA")),
		{native.RoleCallerOperator, "operator-a"}: behind("operator:operator-a", named("INFRA")),
	}
}

func newRig(t *testing.T, url string) *rig {
	t.Helper()
	return newRigWaiting(t, url, native.RolePassWait)
}

func newRigWaiting(t *testing.T, url string, wait time.Duration) *rig {
	t.Helper()
	return newRigOn(t, testnats.Connect(t, url), wait)
}

func newRigOn(t *testing.T, conn *nats.Conn, wait time.Duration) *rig {
	t.Helper()
	r := &rig{logs: &logtest.Buffer{}, registry: metrics.New()}
	logger := slog.New(slog.NewJSONHandler(r.logs, nil))
	sends := NewSends(r.registry)
	pass := NewPass(conn, logger, sends)
	require.Equal(t, native.RolePassWait, pass.wait)
	pass.wait = wait
	endpoint, err := Serve(conn, pass, trustedHere(), sends, logger)
	require.NoError(t, err)
	require.NoError(t, conn.Flush())
	r.endpoint = endpoint
	return r
}

type caller struct {
	conn    *nats.Conn
	subject string
	replies string
}

func newCaller(t *testing.T, url, kind, identity, contextID string) *caller {
	t.Helper()
	return callerOn(t, kind, identity, contextID, func(inbox nats.Option) *nats.Conn { return testnats.Connect(t, url, inbox) })
}

func callerOn(t *testing.T, kind, identity, contextID string, connect func(inbox nats.Option) *nats.Conn) *caller {
	t.Helper()
	subject, err := native.RoleSendSubject(kind, identity, contextID)
	require.NoError(t, err)
	replies, err := native.RoleServiceReplyPrefix(kind, identity, contextID)
	require.NoError(t, err)
	return &caller{conn: connect(nats.CustomInboxPrefix(replies)), subject: subject, replies: replies}
}

func sessionContext(t *testing.T, id string, scope native.CanonicalScope) string {
	t.Helper()
	contextID, err := scope.ContextID(id)
	require.NoError(t, err)
	return contextID
}

func newSession(t *testing.T, url, id string, scope native.CanonicalScope) *caller {
	t.Helper()
	return newCaller(t, url, native.RoleCallerSession, id, sessionContext(t, id, scope))
}

type answered struct {
	native.RoleSendAnswer
	code, text string
}

func (c *caller) ask(t testing.TB, body []byte) (answered, error) {
	reply, err := c.conn.RequestWithContext(testwait.Context(t), c.subject, body)
	if err != nil {
		return answered{}, err
	}
	if code := reply.Header.Get(micro.ErrorCodeHeader); code != "" {
		return answered{code: code, text: reply.Header.Get(micro.ErrorHeader)}, nil
	}
	answer, err := native.DecodeRoleSendAnswer(reply.Data)
	return answered{RoleSendAnswer: answer}, err
}

func (c *caller) send(t testing.TB, request native.RoleSendRequest) answered {
	t.Helper()
	answer, err := c.ask(t, encoded(t, request))
	require.NoError(t, err)
	return answer
}

func (c *caller) begin(t testing.TB, request native.RoleSendRequest) <-chan answered {
	t.Helper()
	body, done := encoded(t, request), make(chan answered, 1)
	go func() {
		answer, err := c.ask(t, body)
		if err != nil {
			answer.text = err.Error()
		}
		done <- answer
	}()
	return done
}

func encoded(t testing.TB, request native.RoleSendRequest) []byte {
	t.Helper()
	body, err := native.EncodeRoleSendRequest(request)
	require.NoError(t, err)
	return body
}

func envelope(t testing.TB, id string, fields map[string]any) []byte {
	t.Helper()
	whole := map[string]any{
		"event_id": "event-" + id, "source": "agent", "source_event_id": "source-" + id, "source_session": sender,
		"topic": "notifications.role.INFRA.reviewer", "dedupe_key": id, "issued_at": 1, "payload_summary": "read this", "trace_id": "trace-" + id,
	}
	for name, value := range fields {
		if value == nil {
			delete(whole, name)
		} else {
			whole[name] = value
		}
	}
	raw, err := json.Marshal(whole)
	require.NoError(t, err)
	return raw
}

func sendOf(t testing.TB, id string, scope native.CanonicalScope, fields map[string]any) native.RoleSendRequest {
	t.Helper()
	return native.RoleSendRequest{
		PublicationID: id, Role: "reviewer", Project: "INFRA", Projects: []string{"INFRA"}, Envelope: envelope(t, id, fields),
		DeliveryMode: native.RoleDeliveryOrdinary, Authority: native.RoleRequestAuthority{Scope: &scope},
	}
}

type standIn struct {
	passes chan native.RolePassRequest
	count  atomic.Int64
}

func answersWith(status int, body any) func(native.RolePassRequest) *native.RolePassAnswer {
	raw, err := json.Marshal(body)
	if err != nil {
		panic(err)
	}
	return func(native.RolePassRequest) *native.RolePassAnswer {
		return &native.RolePassAnswer{Status: status, Body: raw}
	}
}

func newStandIn(t *testing.T, url string, answer func(native.RolePassRequest) *native.RolePassAnswer) *standIn {
	t.Helper()
	return standInOn(t, testnats.Connect(t, url), answer)
}

func standInOn(t *testing.T, conn *nats.Conn, answer func(native.RolePassRequest) *native.RolePassAnswer) *standIn {
	t.Helper()
	s := &standIn{passes: make(chan native.RolePassRequest, 2*maxSends)}
	_, err := conn.QueueSubscribe(native.RolePassSubject, native.RolePassQueue, func(message *nats.Msg) {
		s.count.Add(1)
		request, err := native.DecodeRolePassRequest(message.Data)
		if err != nil {
			t.Errorf("the hand-over cannot be read: %v", err)
			return
		}
		s.passes <- request
		reply := answer(request)
		if reply == nil {
			return
		}
		body, err := native.EncodeRolePassAnswer(*reply)
		if err != nil {
			t.Errorf("the stand-in's answer cannot be written: %v", err)
			return
		}
		if err := message.Respond(body); err != nil {
			t.Errorf("the stand-in could not answer: %v", err)
		}
	})
	require.NoError(t, err)
	require.NoError(t, conn.Flush())
	return s
}
