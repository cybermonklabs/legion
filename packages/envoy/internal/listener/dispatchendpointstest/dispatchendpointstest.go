// Package dispatchendpointstest asks the endpoints for Dispatch as Dispatch does.
package dispatchendpointstest

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/programcalls"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Machine is the machine ID of the listener under test.
const Machine = "test-machine"

// Answerer answers with itself.
type Answerer func(ctx context.Context, endpoint string, request []byte) (string, any, *programcalls.DispatchRefusal)

func (answer Answerer) AnswerDispatch(ctx context.Context, endpoint string, request []byte) (string, any, *programcalls.DispatchRefusal) {
	return answer(ctx, endpoint, request)
}

// NoRoles answers every endpoint that no session holds a role.
func NoRoles(_ context.Context, _ string, request []byte) (string, any, *programcalls.DispatchRefusal) {
	const outcome = listenerwire.DispatchOutcomeRoles
	return outcome, listenerwire.SessionsRolesAnswer{
		RequestID: listenerwire.ReadDispatchRequestNames(request).RequestID, Outcome: outcome,
		Registered: []listenerwire.SessionRoles{}, Unregistered: []listenerwire.UnregisteredSession{},
	}, nil
}

// Subject is where Machine is asked at endpoint.
func Subject(t *testing.T, endpoint string) string {
	t.Helper()
	subject, err := native.DispatchEndpointSubject(endpoint, bus.ListenerSpelling(Machine))
	require.NoError(t, err)
	return subject
}

// Body is a request with fields and an ID of its own.
func Body(t *testing.T, fields map[string]any) []byte {
	t.Helper()
	body := map[string]any{"request_id": id.New()}
	for name, value := range fields {
		body[name] = value
	}
	encoded, err := json.Marshal(body)
	require.NoError(t, err)
	return encoded
}

// Answer has the fields that the answers of the endpoints share.
type Answer struct {
	RequestID    string `json:"request_id"`
	Outcome      string `json:"outcome"`
	Reason       string `json:"reason"`
	Error        string `json:"error"`
	RetryAfterMs int64  `json:"retry_after_ms"`
}

// ReadAnswer decodes answer.
func ReadAnswer(t *testing.T, answer *nats.Msg) Answer {
	t.Helper()
	var decoded Answer
	require.NoError(t, json.Unmarshal(answer.Data, &decoded), string(answer.Data))
	return decoded
}

// Ask sends a request with fields to endpoint, and checks that the answer names it.
func Ask(t *testing.T, conn *nats.Conn, endpoint string, fields map[string]any) Answer {
	t.Helper()
	request := Body(t, fields)
	answer, err := conn.RequestWithContext(testnats.Context(t), Subject(t, endpoint), request)
	require.NoError(t, err)
	decoded := ReadAnswer(t, answer)
	require.Equal(t, listenerwire.ReadDispatchRequestNames(request).RequestID, decoded.RequestID)
	return decoded
}
