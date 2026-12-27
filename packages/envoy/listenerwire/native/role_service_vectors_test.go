//go:build natslive

package native_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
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
		Name  string `json:"name"`
		Codec string `json:"codec"`
		Text  string `json:"text"`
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
	Sources []struct {
		Kind   string `json:"kind"`
		Source string `json:"source"`
		Status int    `json:"status"`
	} `json:"sources"`
}

func readRoleServiceVectors(t *testing.T) roleServiceVectors {
	t.Helper()
	var vectors roleServiceVectors
	readVectors(t, "role-service", &vectors)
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
	var record map[string]any
	require.NoError(t, json.Unmarshal(body, &record))
	parent := func(path string) (map[string]any, string) {
		tokens := strings.Split(path, ".")
		at := record
		for _, token := range tokens[:len(tokens)-1] {
			child, ok := at[token].(map[string]any)
			require.True(t, ok, "%s names no object", path)
			at = child
		}
		return at, tokens[len(tokens)-1]
	}
	for path, value := range set {
		at, key := parent(path)
		at[key] = value
	}
	for _, path := range unset {
		at, key := parent(path)
		require.Contains(t, at, key)
		delete(at, key)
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
			verified, err := native.ValidateRoleAuthority(row.Caller.caller(), row.Authority, row.TrustedScope)
			if row.Verified == nil {
				require.Error(t, err)
				require.Zero(t, verified)
				return
			}
			require.NoError(t, err)
			require.Equal(t, *row.Verified, verified)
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
	contextID, err := native.ListenerContextID("listener-a", native.CanonicalScope{Scope: native.RoleScopeAll})
	require.NoError(t, err)
	require.Equal(t, vectors.ListenerContexts[1].ContextID, contextID, "nil projects are no projects")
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

func TestRoleServiceSendRightsAndSources(t *testing.T) {
	t.Parallel()
	vectors := readRoleServiceVectors(t)
	for _, row := range vectors.MaySend {
		require.Equal(t, row.MaySend, row.Scope.MaySend(), "%+v", row.Scope)
	}
	for _, row := range vectors.Sources {
		require.Equal(t, row.Status, native.RolePublisherSourceStatus(row.Kind, row.Source), "%s from %s", row.Source, row.Kind)
	}
	for _, source := range []string{"dispatch", "github", "legion-daemon"} {
		_, reserved := contracts.PublisherOf(source)
		require.True(t, reserved, source)
	}
}

func TestRoleServiceEncodersRefuseTextThatIsNotUTF8(t *testing.T) {
	t.Parallel()
	scope := native.CanonicalScope{Scope: native.RoleScopeNamed, Projects: []string{"INFRA"}}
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
