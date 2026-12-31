//go:build natslive

package native_test

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/listenerwire/native"
)

const rolePassEnvelope = `{"event_id":"event-a","source":"agent","source_event_id":"source-a","topic":"notifications.role.INFRA.controller","dedupe_key":"publish.publication-a","issued_at":1, "payload_summary":"a <b> & c \u2028","trace_id":"trace-a"}`

func rolePassRequest() native.RolePassRequest {
	return native.RolePassRequest{
		PublicationID: "publish.publication-a",
		Envelope:      []byte(rolePassEnvelope),
		DeliveryMode:  native.RoleDeliveryOrdinary,
		Caller: native.VerifiedDelegatedCaller{
			Kind: native.RoleCallerSession, Identity: "ses_a", Session: "ses_a", Process: "process-a",
			Scope: native.CanonicalScope{Scope: native.RoleScopeNamed, Projects: []string{"INFRA"}, OnBehalfOf: "person:a&b@example.com"},
		},
	}
}

func TestARolePassRequestCarriesItsEnvelopeAndCallerUnchanged(t *testing.T) {
	t.Parallel()
	request := rolePassRequest()
	body, err := native.EncodeRolePassRequest(request)
	require.NoError(t, err)
	require.Contains(t, string(body), `a <b> & c`, "an envelope grows by no HTML escape")
	require.NotContains(t, string(body), `"attempt"`, "the first attempt states none")
	decoded, err := native.DecodeRolePassRequest(body)
	require.NoError(t, err)
	require.Equal(t, request, decoded)

	service := request
	service.PublicationID, service.Attempt = "outbox-7:notifications.envoy.kept.role.INFRA.controller:attempt:2", 2
	service.DeliveryMode = native.RoleDeliveryConnectedOnly
	service.Caller = native.VerifiedDelegatedCaller{Kind: native.RoleCallerDispatch, Identity: "dispatch-a", Scope: native.CanonicalScope{Scope: native.RoleScopeAll, OnBehalfOf: "dispatch:dispatch-a"}}
	body, err = native.EncodeRolePassRequest(service)
	require.NoError(t, err)
	require.Contains(t, string(body), `"attempt":2`)
	decoded, err = native.DecodeRolePassRequest(body)
	require.NoError(t, err)
	service.Caller.Scope.Projects = []string{}
	require.Equal(t, service, decoded)
}

func TestARolePassRequestIsReadAroundAnUnknownKeyAndRefusedForAWrongValue(t *testing.T) {
	t.Parallel()
	body, err := native.EncodeRolePassRequest(rolePassRequest())
	require.NoError(t, err)
	extended, err := native.DecodeRolePassRequest(changedRecord(t, body, map[string]json.RawMessage{
		"later": json.RawMessage(`{"a":1}`), "caller.later": json.RawMessage(`true`), "caller.scope.later": json.RawMessage(`[]`),
	}, nil))
	require.NoError(t, err)
	require.Equal(t, rolePassRequest(), extended)

	for _, path := range []string{
		"publication_id", "envelope", "delivery_mode", "caller", "caller.kind", "caller.identity", "caller.session", "caller.process",
		"caller.scope", "caller.scope.scope", "caller.scope.read_only", "caller.scope.approve_only", "caller.scope.projects",
		"caller.scope.binding_generation", "caller.scope.on_behalf_of",
	} {
		_, err := native.DecodeRolePassRequest(changedRecord(t, body, nil, []string{path}))
		require.ErrorContains(t, err, "missing field", path)
		_, err = native.DecodeRolePassRequest(changedRecord(t, body, map[string]json.RawMessage{path: json.RawMessage("[7]")}, nil))
		require.Error(t, err, path)
	}
	for _, row := range []struct {
		path, value, refusal string
	}{
		{"publication_id", `""`, "publication_id is empty"},
		{"envelope", `"{}"`, "envelope is not a supported envelope: malformed envelope: event_id is missing"},
		{"delivery_mode", `"now"`, "is none of"},
		{"attempt", `1`, "attempt is not a whole number from 2 to 9007199254740991"},
		{"attempt", `"2"`, "attempt is not a whole number from 2 to 9007199254740991"},
		{"attempt", `null`, "attempt is not a whole number from 2 to 9007199254740991"},
		{"caller.kind", `"listener"`, "is none of"},
		{"caller.session", `"ses_b"`, "session does not match the caller's kind and identity"},
		{"caller.scope.projects", `["LEGION","INFRA"]`, "projects is not sorted and unique"},
		{"caller.scope.owner", `""`, "owner is not a session's owner"},
		{"caller.scope.on_behalf_of", `"person:alex example"`, "on_behalf_of is not 1 to 512 bytes of visible ASCII"},
		{"protocol", `2`, "unknown protocol version 2"},
	} {
		_, err := native.DecodeRolePassRequest(changedRecord(t, body, map[string]json.RawMessage{row.path: json.RawMessage(row.value)}, nil))
		require.ErrorContains(t, err, row.refusal, row.path)
	}
	subagent := json.RawMessage(`"subagent~c2VzX2E~Worker"`)
	_, err = native.DecodeRolePassRequest(changedRecord(t, body, map[string]json.RawMessage{"caller.identity": subagent, "caller.session": subagent}, nil))
	require.ErrorContains(t, err, "session does not match the caller's kind and identity", "a task subagent as the proven caller")
	_, err = native.DecodeRolePassRequest(changedRecord(t, body, nil, []string{"protocol"}))
	require.ErrorContains(t, err, "protocol is not a protocol version")
	_, err = native.DecodeRolePassRequest([]byte("[]"))
	require.Error(t, err)

	for _, attempt := range []int{-2, 1} {
		request := rolePassRequest()
		request.Attempt = attempt
		_, err = native.EncodeRolePassRequest(request)
		require.ErrorContains(t, err, "attempt is not a whole number from 2", "attempt %d", attempt)
	}

	listener := rolePassRequest()
	listener.Caller.Kind, listener.Caller.Session = native.RoleCallerListener, ""
	_, err = native.EncodeRolePassRequest(listener)
	require.ErrorContains(t, err, "is none of")
}

func TestARolePassAnswerCarriesTheRoutesAnswer(t *testing.T) {
	t.Parallel()
	for _, answer := range []native.RolePassAnswer{
		{Status: 200, Body: json.RawMessage(`{"event_id":"event-a","holder":"ses_b"}`)},
		{Status: 429, Body: json.RawMessage(`{"reason":"sender_rate_limited"}`), RetryAfterMS: 37000},
	} {
		body, err := native.EncodeRolePassAnswer(answer)
		require.NoError(t, err)
		decoded, err := native.DecodeRolePassAnswer(body)
		require.NoError(t, err)
		require.Equal(t, answer, decoded)

		extended, err := native.DecodeRolePassAnswer(changedRecord(t, body, map[string]json.RawMessage{"later": json.RawMessage(`1`)}, nil))
		require.NoError(t, err)
		require.Equal(t, answer.Status, extended.Status)
	}

	body, err := native.EncodeRolePassAnswer(native.RolePassAnswer{Status: 503, Body: json.RawMessage(`{}`), RetryAfterMS: 1000})
	require.NoError(t, err)
	for _, path := range []string{"status", "body"} {
		_, err := native.DecodeRolePassAnswer(changedRecord(t, body, nil, []string{path}))
		require.ErrorContains(t, err, "missing field "+path)
	}
	for _, row := range []struct {
		path, value, refusal string
	}{
		{"status", `199`, "status is not a whole number from 200 to 599"},
		{"status", `600`, "status is not a whole number from 200 to 599"},
		{"status", `"200"`, "status is not a whole number from 200 to 599"},
		{"body", `null`, "not a JSON object"},
		{"body", `"stored"`, "not a JSON object"},
		{"retry_after_ms", `0`, "retry_after_ms is not a whole number from 1 to"},
		{"retry_after_ms", `null`, "retry_after_ms is not a whole number from 1 to"},
		{"protocol", `2`, "unknown protocol version 2"},
	} {
		_, err := native.DecodeRolePassAnswer(changedRecord(t, body, map[string]json.RawMessage{row.path: json.RawMessage(row.value)}, nil))
		require.ErrorContains(t, err, row.refusal, row.path)
	}
	_, err = native.EncodeRolePassAnswer(native.RolePassAnswer{Status: 200})
	require.ErrorContains(t, err, "not a JSON object")
}
