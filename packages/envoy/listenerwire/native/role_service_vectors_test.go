//go:build natslive

package native_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

type roleCallerValue struct {
	Kind      string `json:"kind"`
	Identity  string `json:"identity"`
	ContextID string `json:"context_id"`
}

func (c roleCallerValue) caller() native.RoleServiceCaller {
	return native.RoleServiceCaller{Kind: c.Kind, Identity: c.Identity, ContextID: c.ContextID}
}

type roleServiceVectors struct {
	Accepted []struct {
		Name       string          `json:"name"`
		Codec      string          `json:"codec"`
		DecodeOnly bool            `json:"decode_only"`
		Body       json.RawMessage `json:"body"`
	} `json:"accepted"`
	Refused []struct {
		Name    string                     `json:"name"`
		From    string                     `json:"from"`
		Set     map[string]json.RawMessage `json:"set"`
		Unset   []string                   `json:"unset"`
		Refusal string                     `json:"refusal"`
	} `json:"refused"`
	Texts []struct {
		Name    string `json:"name"`
		Codec   string `json:"codec"`
		Text    string `json:"text"`
		Refusal string `json:"refusal"`
	} `json:"texts"`
	Bounds []struct {
		Codec string `json:"codec"`
		Bytes int    `json:"bytes"`
	} `json:"bounds"`
	Authorities []struct {
		Name         string                          `json:"name"`
		Caller       roleCallerValue                 `json:"caller"`
		Authority    native.RoleRequestAuthority     `json:"authority"`
		TrustedScope *native.CanonicalScope          `json:"trusted_scope"`
		Verified     *native.VerifiedDelegatedCaller `json:"verified"`
	} `json:"authorities"`
	ListenerContexts []struct {
		Identity  string                `json:"identity"`
		Ceiling   native.CanonicalScope `json:"ceiling"`
		ContextID string                `json:"context_id"`
	} `json:"listener_contexts"`
	RefusedListenerContexts []struct {
		Name              string                `json:"name"`
		Identity          string                `json:"identity"`
		Ceiling           native.CanonicalScope `json:"ceiling"`
		GeneratedProjects int                   `json:"generated_projects"`
		Refusal           string                `json:"refusal"`
	} `json:"refused_listener_contexts"`
	ServiceOnBehalfOf []struct {
		Kind       string `json:"kind"`
		Identity   string `json:"identity"`
		OnBehalfOf string `json:"on_behalf_of"`
	} `json:"service_on_behalf_of"`
	Subjects []struct {
		Caller      roleCallerValue `json:"caller"`
		Send        string          `json:"send"`
		ReplyPrefix string          `json:"reply_prefix"`
	} `json:"subjects"`
	RefusedCallers  []roleCallerValue `json:"refused_callers"`
	RefusedSubjects []string          `json:"refused_subjects"`
	Replies         []struct {
		Reply string `json:"reply"`
		Valid bool   `json:"valid"`
	} `json:"replies"`
	MaySend []struct {
		Scope   native.CanonicalScope `json:"scope"`
		MaySend bool                  `json:"may_send"`
	} `json:"may_send"`
}

func readRoleServiceVectors(t *testing.T) roleServiceVectors {
	t.Helper()
	var vectors roleServiceVectors
	readVectors(t, "role-service", &vectors)
	for i, row := range vectors.Accepted {
		var body bytes.Buffer
		require.NoError(t, json.Compact(&body, row.Body))
		vectors.Accepted[i].Body = body.Bytes()
	}
	return vectors
}

type roleCodec func([]byte) (encode func() ([]byte, error), err error)

func roleCodecOf[T any](decode func([]byte) (T, error), encode func(T) ([]byte, error)) roleCodec {
	return func(body []byte) (func() ([]byte, error), error) {
		value, err := decode(body)
		return func() ([]byte, error) { return encode(value) }, err
	}
}

var roleCodecs = map[string]roleCodec{
	"authority":    roleCodecOf(native.DecodeRoleRequestAuthority, native.EncodeRoleRequestAuthority),
	"send_request": roleCodecOf(native.DecodeRoleSendRequest, native.EncodeRoleSendRequest),
	"send_answer":  roleCodecOf(native.DecodeRoleSendAnswer, native.EncodeRoleSendAnswer),
}

func changedRecord(t *testing.T, body []byte, set map[string]json.RawMessage, unset []string) []byte {
	t.Helper()
	for path, value := range set {
		body = changedMember(t, body, strings.Split(path, "."), value)
	}
	for _, path := range unset {
		body = changedMember(t, body, strings.Split(path, "."), nil)
	}
	return body
}

func changedMember(t *testing.T, body []byte, path []string, value json.RawMessage) []byte {
	t.Helper()
	var record map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(body, &record), "%q names no object", path)
	switch {
	case len(path) > 1:
		record[path[0]] = changedMember(t, record[path[0]], path[1:], value)
	case value == nil:
		require.Contains(t, record, path[0])
		delete(record, path[0])
	default:
		record[path[0]] = value
	}
	changed, err := json.Marshal(record)
	require.NoError(t, err)
	return changed
}

func TestRoleServiceTakesEachAcceptedBodyAndWritesItAgain(t *testing.T) {
	t.Parallel()
	for _, row := range readRoleServiceVectors(t).Accepted {
		t.Run(row.Name, func(t *testing.T) {
			t.Parallel()
			encode, err := roleCodecs[row.Codec](row.Body)
			require.NoError(t, err)
			body, err := encode()
			if row.DecodeOnly {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.JSONEq(t, string(row.Body), string(body))
		})
	}
}

func TestRoleServiceRefusesEachChangedBodyForItsReason(t *testing.T) {
	t.Parallel()
	vectors := readRoleServiceVectors(t)
	accepted := map[string]struct {
		codec string
		body  json.RawMessage
	}{}
	for _, row := range vectors.Accepted {
		accepted[row.Name] = struct {
			codec string
			body  json.RawMessage
		}{row.Codec, row.Body}
	}
	for _, row := range vectors.Refused {
		t.Run(row.Name, func(t *testing.T) {
			t.Parallel()
			from, ok := accepted[row.From]
			require.True(t, ok, "no accepted body is named %q", row.From)
			_, err := roleCodecs[from.codec](changedRecord(t, from.body, row.Set, row.Unset))
			require.ErrorContains(t, err, row.Refusal)
		})
	}
	for _, row := range vectors.Texts {
		t.Run(row.Codec+" of "+row.Name, func(t *testing.T) {
			t.Parallel()
			_, err := roleCodecs[row.Codec]([]byte(row.Text))
			require.Error(t, err)
			if row.Refusal != "" {
				var fault *native.RoleAuthorityError
				require.ErrorAs(t, err, &fault)
				require.ErrorContains(t, err, row.Refusal)
			}
		})
	}
}

func TestASendWhoseAuthorityAloneIsAtFaultIsReadWithoutIt(t *testing.T) {
	t.Parallel()
	var body json.RawMessage
	for _, row := range readRoleServiceVectors(t).Accepted {
		if row.Name == "a send" {
			body = row.Body
		}
	}
	read, err := native.DecodeRoleSendRequest(body)
	require.NoError(t, err)
	read.Authority = native.RoleRequestAuthority{}

	const ceiling = `{"scope":"all","read_only":false,"approve_only":false,"projects":[],"binding_generation":0,"on_behalf_of":"listener:listener-a"}`
	for _, row := range []struct{ name, set, value, unset, refusal string }{
		{name: "missing", unset: "authority", refusal: "missing field authority"},
		{name: "no object", set: "authority", value: `"secret"`, refusal: "authority: not a JSON object"},
		{name: "without a member", unset: "authority.scope.on_behalf_of", refusal: "missing field on_behalf_of"},
		{name: "with an unknown member", set: "authority.scope.later", value: `"secret"`, refusal: "unknown field later"},
		{name: "a scope of an unknown kind", set: "authority.scope.scope", value: `"secret"`, refusal: "scope is none of named"},
		{name: "a project out of form", set: "authority.scope.projects", value: `["secret"]`, refusal: "projects holds no project key"},
		{name: "an owner out of form", set: "authority.scope.owner", value: `"a secret"`, refusal: "owner is not a session's owner"},
		{name: "an on_behalf_of with a space", set: "authority.scope.on_behalf_of", value: `"person:a secret"`, refusal: "on_behalf_of is not 1 to 512 bytes of visible ASCII"},
		{name: "an on_behalf_of of 513 bytes", set: "authority.scope.on_behalf_of", value: `"person:secret` + strings.Repeat("a", 500) + `"`, refusal: "on_behalf_of is not 1 to 512 bytes of visible ASCII"},
		{name: "a delegation of an unknown kind", set: "authority", value: `{"ceiling":` + ceiling + `,"delegated":{"kind":"secret","identity":"a","session":"","process":"","scope":` + ceiling + `}}`, refusal: "kind is none of session"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			set, unset := map[string]json.RawMessage{}, []string{}
			if row.set != "" {
				set[row.set] = json.RawMessage(row.value)
			}
			if row.unset != "" {
				unset = append(unset, row.unset)
			}
			request, err := native.DecodeRoleSendRequest(changedRecord(t, body, set, unset))
			var fault *native.RoleAuthorityError
			require.ErrorAs(t, err, &fault)
			require.ErrorContains(t, err, row.refusal)
			require.NotContains(t, err.Error(), "secret")
			require.Equal(t, read, request)

			set["envelope"] = json.RawMessage(`"{}"`)
			request, err = native.DecodeRoleSendRequest(changedRecord(t, body, set, unset))
			require.ErrorContains(t, err, "envelope is not a supported envelope")
			require.False(t, errors.As(err, &fault), "the message's own fault wins")
			require.Zero(t, request)
		})
	}
}

//nolint:paralleltest // testing.AllocsPerRun counts the allocations of the whole program and refuses a parallel test.
func TestASendIsRefusedWithoutReadingAListOfProjectsToItsEnd(t *testing.T) {
	var body []byte
	for _, row := range readRoleServiceVectors(t).Accepted {
		if row.Name == "a send" {
			body = row.Body
		}
	}
	keys := make([]string, 90_000)
	for i := range keys {
		keys[i] = fmt.Sprintf(`"P%05d"`, i)
	}
	sorted := json.RawMessage("[" + strings.Join(keys, ",") + "]")
	faulty := json.RawMessage("[" + strings.Repeat(`"",`, 200_000) + `""]`)
	for _, row := range []struct {
		name, member, refusal string
		projects              json.RawMessage
	}{
		{"projects past their bound", "projects", "projects holds more than 64 keys", sorted},
		{"projects with a fault at their start", "projects", "projects holds no project key", faulty},
		{"an authority past its bound", "authority.scope.projects", "authority is longer than 16384 bytes", sorted},
	} {
		t.Run(row.name, func(t *testing.T) {
			long := changedRecord(t, body, map[string]json.RawMessage{row.member: row.projects}, nil)
			require.Less(t, len(long), native.RoleServiceRequestMaxBytes)
			var err error
			allocations := testing.AllocsPerRun(1, func() { _, err = native.DecodeRoleSendRequest(long) })
			require.ErrorContains(t, err, row.refusal)
			require.Less(t, allocations, 1000.0)
			var fault *native.RoleAuthorityError
			require.Equal(t, row.member != "projects", errors.As(err, &fault))
		})
	}
}

func TestRoleServiceReadsNoMoreThanItsBound(t *testing.T) {
	t.Parallel()
	vectors := readRoleServiceVectors(t)
	for _, bound := range vectors.Bounds {
		for _, row := range vectors.Accepted {
			if row.Codec != bound.Codec {
				continue
			}
			padded := string(row.Body) + strings.Repeat(" ", bound.Bytes-len(row.Body))
			_, err := roleCodecs[row.Codec]([]byte(padded))
			require.NoError(t, err, row.Name)
			_, err = roleCodecs[row.Codec]([]byte(padded + " "))
			require.ErrorContains(t, err, "an encoding", row.Name)
			break
		}
	}
}

func TestRoleServiceProvesEachCallersAuthority(t *testing.T) {
	t.Parallel()
	for _, row := range readRoleServiceVectors(t).Authorities {
		t.Run(row.Name, func(t *testing.T) {
			t.Parallel()
			verified, ceiling, err := native.ValidateRoleAuthority(row.Caller.caller(), row.Authority, row.TrustedScope)
			if row.Verified == nil {
				require.Error(t, err)
				require.Zero(t, verified)
				require.Nil(t, ceiling)
				return
			}
			require.NoError(t, err)
			require.Equal(t, *row.Verified, verified)
			require.Equal(t, row.Authority.Ceiling, ceiling, "the listener's own limit goes with the call")
		})
	}
}

func TestRoleServiceListenerContexts(t *testing.T) {
	t.Parallel()
	vectors := readRoleServiceVectors(t)
	for _, row := range vectors.ListenerContexts {
		contextID, err := native.ListenerContextID(row.Identity, row.Ceiling)
		require.NoError(t, err)
		require.Equal(t, row.ContextID, contextID)
	}
	_, err := native.ListenerContextID("edge.a", vectors.ListenerContexts[0].Ceiling)
	require.Error(t, err)
	require.NotEmpty(t, vectors.RefusedListenerContexts)
	for _, row := range vectors.RefusedListenerContexts {
		for i := range row.GeneratedProjects {
			row.Ceiling.Projects = append(row.Ceiling.Projects, fmt.Sprintf("PROJ%04d", i))
		}
		_, err := native.ListenerContextID(row.Identity, row.Ceiling)
		require.ErrorContains(t, err, row.Refusal, row.Name)
	}
	contextID, err := native.ListenerContextID("listener-a", native.CanonicalScope{Scope: native.RoleScopeAll, OnBehalfOf: native.RoleServiceOnBehalfOf(native.RoleCallerListener, "listener-a")})
	require.NoError(t, err)
	require.Equal(t, vectors.ListenerContexts[1].ContextID, contextID, "nil projects are no projects")
	for _, row := range vectors.ServiceOnBehalfOf {
		require.Equal(t, row.OnBehalfOf, native.RoleServiceOnBehalfOf(row.Kind, row.Identity))
	}
}

func TestRoleServiceSubjectsAndReplies(t *testing.T) {
	t.Parallel()
	vectors := readRoleServiceVectors(t)
	for _, row := range vectors.Subjects {
		send, err := native.RoleSendSubject(row.Caller.Kind, row.Caller.Identity, row.Caller.ContextID)
		require.NoError(t, err)
		require.Equal(t, row.Send, send)
		verb, caller, ok := native.ParseRoleServiceSubject(send)
		require.True(t, ok)
		require.Equal(t, native.RoleSendVerb, verb)
		require.Equal(t, row.Caller.caller(), caller)
		prefix, err := native.RoleServiceReplyPrefix(row.Caller.Kind, row.Caller.Identity, row.Caller.ContextID)
		require.NoError(t, err)
		require.Equal(t, row.ReplyPrefix, prefix)
	}
	for _, caller := range vectors.RefusedCallers {
		_, err := native.RoleSendSubject(caller.Kind, caller.Identity, caller.ContextID)
		require.Error(t, err, caller)
		_, err = native.RoleServiceReplyPrefix(caller.Kind, caller.Identity, caller.ContextID)
		require.Error(t, err, caller)
	}
	for _, subject := range vectors.RefusedSubjects {
		_, _, ok := native.ParseRoleServiceSubject(subject)
		require.False(t, ok, subject)
	}
	for _, row := range vectors.Replies {
		require.Equal(t, row.Valid, native.ValidRoleServiceReply(row.Reply, vectors.Subjects[0].Caller.caller()), row.Reply)
	}
	for _, verb := range []string{"", "Send", "send.all", "*"} {
		_, err := native.RoleServiceSubject(verb, native.RoleCallerDispatch, "dispatch-a", "")
		require.Error(t, err, verb)
	}
}

func TestRoleServiceSendRights(t *testing.T) {
	t.Parallel()
	for _, row := range readRoleServiceVectors(t).MaySend {
		require.Equal(t, row.MaySend, row.Scope.MaySend(), "%+v", row.Scope)
	}
}

func TestAStatedEnvelopeHoldsItsOwnMembersUnderTheirExactNames(t *testing.T) {
	t.Parallel()
	const (
		rest = `"event_id":"event-a","source_event_id":"source-a","topic":"notifications.role.INFRA.controller","dedupe_key":"publish.a","issued_at":1,"payload_summary":"a <b> & c","trace_id":"trace-a"`
		own  = `"source":"agent",` + rest
	)
	for _, row := range []struct{ name, envelope, want string }{
		{"its own members alone", `{` + own + `}`, `{` + own + `}`},
		{"another spelling after its own", `{` + own + `,"Source":"dispatch"}`, `{` + own + `}`},
		{"another spelling before its own", `{"SOURCE":"dispatch",` + own + `}`, `{` + own + `}`},
		{"a member of another spelling alone", `{` + own + `,"Source_session":"ses_b"}`, `{` + own + `}`},
		{"a member twice", `{` + own + `,"source":"human"}`, `{"source":"human",` + rest + `}`},
		{"an unknown member", `{` + own + `,"later":{"source":"dispatch"}}`, `{` + own + `}`},
		{"another spelling in the sender", `{` + own + `,"sender":{"session_id":"ses_a","Session_id":"ses_b","later":1}}`, `{` + own + `,"sender":{"session_id":"ses_a"}}`},
		{"a session's own mention key", `{` + own + `,"mention_dedupe_keys":{"ses_a":"key-a","SES_A":"key-b"}}`, `{` + own + `,"mention_dedupe_keys":{"ses_a":"key-a","SES_A":"key-b"}}`},
	} {
		require.JSONEq(t, row.want, string(native.StatedEnvelope([]byte(row.envelope))), row.name)
	}
	for name, body := range map[string]string{
		"no JSON": `{`, "no object": `[]`, "null": `null`, "no source": `{` + rest + `}`,
		"a source of another spelling alone": `{"Source":"agent",` + rest + `}`,
		"an unknown source":                  `{"source":"nobody",` + rest + `}`,
		"text that is not UTF-8":             `{` + own + `,"payload":"` + "\xff" + `"}`,
	} {
		require.Nil(t, native.StatedEnvelope([]byte(body)), name)
	}
}

func TestRoleServiceEncodersRefuseTextThatIsNotUTF8(t *testing.T) {
	t.Parallel()
	scope := native.CanonicalScope{Scope: native.RoleScopeNamed, Projects: []string{"INFRA"}, OnBehalfOf: "person:alex@example.com"}
	caller := native.VerifiedDelegatedCaller{Kind: native.RoleCallerSession, Identity: "ses_a", Session: "ses_a", Process: "\xff", Scope: scope}
	_, err := native.EncodeRoleRequestAuthority(native.RoleRequestAuthority{Ceiling: &scope, Delegated: &caller})
	require.ErrorContains(t, err, "UTF-8")
	_, err = native.EncodeRoleRequestAuthority(native.RoleRequestAuthority{Scope: &native.CanonicalScope{Scope: native.RoleScopeNamed, Owner: "\xff"}})
	require.ErrorContains(t, err, "UTF-8")
	_, err = native.EncodeRoleSendAnswer(native.RoleSendAnswer{PublicationID: "\xff", Outcome: native.RoleSendOutcomeStored})
	require.ErrorContains(t, err, "UTF-8")
	_, err = native.EncodeRolePassRequest(native.RolePassRequest{PublicationID: "a", DeliveryMode: native.RoleDeliveryOrdinary, Envelope: []byte("\xff"), Caller: caller})
	require.ErrorContains(t, err, "UTF-8")
}

func TestARoleSendSubjectRefusesAMachineIDWithADot(t *testing.T) {
	t.Parallel()
	subject, err := native.RoleSendSubject(native.RoleCallerDispatch, "dispatch-a", "")
	require.NoError(t, err)
	require.Equal(t, "envoy.roles.v1.send.dispatch.dispatch-a", subject)
	_, err = native.RoleSendSubject(native.RoleCallerDispatch, "dispatch.a", "")
	require.ErrorContains(t, err, "is no role service caller")
}

func TestADispatchStatesItsScopeForEverySend(t *testing.T) {
	t.Parallel()
	scope, err := native.RoleServiceDispatchScope("dispatch-a")
	require.NoError(t, err)
	stated, err := native.EncodeTokenAnswer(scope)
	require.NoError(t, err)
	require.Equal(t, `{"scope":"all","read_only":false,"approve_only":false,"projects":[],"binding_generation":0,"on_behalf_of":"dispatch:dispatch-a"}`, string(stated))

	for name, machineID := range map[string]string{
		"empty": "", "with a dot": "dispatch.a", "with a space": "dispatch a", "a wildcard": "*",
		"outside ASCII": "dispatch-\u00e9", "past the authority's bound": strings.Repeat("d", 504),
	} {
		scope, err := native.RoleServiceDispatchScope(machineID)
		require.Error(t, err, name)
		require.Zero(t, scope, name)
	}
}
