package native_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type roleServiceVectors struct {
	AccountWords    []string              `json:"account_words"`
	Scope           native.CanonicalScope `json:"scope"`
	Envelope        string                `json:"envelope"`
	Action          json.RawMessage       `json:"action"`
	Copy            json.RawMessage       `json:"copy"`
	ListenerContext string                `json:"listener_context"`
	Codecs          []struct {
		Name       string `json:"name"`
		Codec      string `json:"codec"`
		Body       string `json:"body"`
		Refused    bool   `json:"refused"`
		DecodeOnly bool   `json:"decode_only"`
	} `json:"codecs"`
}

func roleServiceFixture(t *testing.T) roleServiceVectors {
	t.Helper()
	var vectors roleServiceVectors
	body, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "fixtures", "envoy-native", "role-service.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(body, &vectors); err != nil {
		t.Fatal(err)
	}
	return vectors
}

func TestRoleServiceSharedVectors(t *testing.T) {
	t.Parallel()
	vectors := roleServiceFixture(t)
	for _, row := range vectors.Codecs {
		t.Run(row.Name, func(t *testing.T) {
			t.Parallel()
			var err error
			switch row.Codec {
			case "authority":
				var value native.RoleRequestAuthority
				value, err = native.DecodeRoleRequestAuthority([]byte(row.Body))
				if err == nil && !row.DecodeOnly {
					var body []byte
					body, err = native.EncodeRoleRequestAuthority(value)
					if err == nil {
						_, err = native.DecodeRoleRequestAuthority(body)
					}
				}
			case "send_answer":
				var value native.RoleSendAnswer
				value, err = native.DecodeRoleSendAnswer([]byte(row.Body))
				if err == nil && !row.DecodeOnly {
					var body []byte
					body, err = native.EncodeRoleSendAnswer(value)
					if err == nil {
						_, err = native.DecodeRoleSendAnswer(body)
					}
				}
			case "execute":
				_, err = native.DecodeRoleExecuteRequest([]byte(row.Body))
			case "completion":
				_, err = native.DecodeRoleCompletionRequest([]byte(row.Body))
			case "send_request":
				_, err = native.DecodeRoleSendRequest([]byte(row.Body))
			default:
				t.Fatalf("unknown codec %q", row.Codec)
			}
			if row.Refused && err == nil {
				t.Error("malformed wire was accepted")
			}
			if !row.Refused && err != nil {
				t.Errorf("valid wire was refused: %v", err)
			}
		})
	}
}

func TestRoleServiceActionIdentity(t *testing.T) {
	t.Parallel()
	vectors := roleServiceFixture(t)
	action, err := native.DecodeRoleExecuteRequest(vectors.Action)
	if err != nil {
		t.Fatal(err)
	}
	body, err := native.EncodeRoleExecuteRequest(action)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := native.DecodeRoleExecuteRequest(body)
	if err != nil {
		t.Fatal(err)
	}
	if !native.RoleExecuteIdentityEqual(action, decoded) {
		t.Fatal("action identity changed")
	}
	if action.Role != "INFRA.controller" || action.Target != "notifications.envoy.kept.INFRA.controller" || action.MsgID != "keep:publication-a" {
		t.Fatalf("action identity changed: %+v", action)
	}
	if action.Deadline.Sub(action.CreatedAt) != 71*time.Hour {
		t.Fatalf("deadline = %v", action.Deadline)
	}
}

func TestRoleServiceAuthority(t *testing.T) {
	t.Parallel()
	vectors := roleServiceFixture(t)
	ctx, err := native.ContextID("ses_a", vectors.Scope.Scope, false, vectors.Scope.Projects, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	caller := native.RoleServiceCaller{Kind: "session", Identity: "ses_a", ContextID: ctx}
	verified, err := native.ValidateRoleAuthority(caller, native.RoleRequestAuthority{Scope: &vectors.Scope}, nil)
	if err != nil || len(verified.Scope.Projects) != 1 || verified.Scope.Projects[0] != "INFRA" {
		t.Fatalf("verified scope = %+v, %v", verified, err)
	}
	subject, err := native.RoleSendSubject(caller.Kind, caller.Identity, caller.ContextID)
	if err != nil {
		t.Fatal(err)
	}
	verb, parsed, ok := native.ParseRoleServiceSubject(subject)
	if !ok || verb != native.RoleSendVerb || parsed != caller {
		t.Fatalf("parsed = %q %+v %v", verb, parsed, ok)
	}
	prefix, err := native.RoleServiceReplyPrefix(caller.Kind, caller.Identity, caller.ContextID)
	if err != nil {
		t.Fatal(err)
	}
	for _, reply := range []string{"", prefix, prefix + "x.reply", "_R_.managed", prefix + ".x.*"} {
		if native.ValidRoleServiceReply(reply, caller) {
			t.Errorf("foreign reply %q accepted", reply)
		}
	}
	if !native.ValidRoleServiceReply(prefix+".reply", caller) {
		t.Error("own reply refused")
	}
	if _, err := native.ValidateRoleAuthority(native.RoleServiceCaller{Kind: "dispatch", Identity: "dispatch-a"}, native.RoleRequestAuthority{Scope: &vectors.Scope}, nil); err == nil {
		t.Error("service asserted its own projects")
	}
}

func TestRoleServiceListenerCeiling(t *testing.T) {
	t.Parallel()
	vectors := roleServiceFixture(t)
	ceiling := vectors.Scope
	ceiling.Projects = []string{"INFRA", "LEGION"}
	cctx, err := native.ListenerContextID("edge-a", ceiling)
	if err != nil {
		t.Fatal(err)
	}
	if cctx != vectors.ListenerContext {
		t.Fatalf("cctx = %s, want %s", cctx, vectors.ListenerContext)
	}
	caller := native.RoleServiceCaller{Kind: "listener", Identity: "edge-a", ContextID: cctx}
	delegated := native.VerifiedDelegatedCaller{Kind: "session", Identity: "ses_a", Session: "ses_a", Scope: vectors.Scope}
	if _, err := native.ValidateRoleAuthority(caller, native.RoleRequestAuthority{Ceiling: &ceiling, Delegated: &delegated}, nil); err != nil {
		t.Fatal(err)
	}
	above := delegated
	above.Scope.Projects = []string{"OTHER"}
	if _, err := native.ValidateRoleAuthority(caller, native.RoleRequestAuthority{Ceiling: &ceiling, Delegated: &above}, nil); err == nil {
		t.Error("above-ceiling delegation accepted")
	}
	for _, word := range vectors.AccountWords {
		if _, err := native.RoleServiceReplyPrefix("listener", "edge-a", word); err == nil {
			t.Errorf("account word %q accepted as cctx", word)
		}
	}
}

func TestRoleServiceAllProjectScope(t *testing.T) {
	t.Parallel()
	scope := native.CanonicalScope{Scope: "all"}
	cctx, err := native.ListenerContextID("listener-a", scope)
	if err != nil {
		t.Fatal(err)
	}
	caller := native.RoleServiceCaller{Kind: "listener", Identity: "listener-a", ContextID: cctx}
	if _, err := native.ValidateRoleAuthority(caller, native.RoleRequestAuthority{Ceiling: &scope}, nil); err != nil {
		t.Fatal(err)
	}
}

func TestRolePublisherSourceStatus(t *testing.T) {
	t.Parallel()
	if native.RolePublisherSourceStatus("session", "dispatch") != 403 {
		t.Error("dispatch source accepted from session")
	}
	for _, source := range []string{"github", "legion-daemon"} {
		if _, ok := contracts.PublisherOf(source); !ok {
			t.Fatalf("source %q left contracts.PublisherOf", source)
		}
		if native.RolePublisherSourceStatus("session", source) != 400 {
			t.Errorf("publisher source %q accepted", source)
		}
	}
	if native.RolePublisherSourceStatus("dispatch", "dispatch") != 0 || native.RolePublisherSourceStatus("session", "agent") != 0 {
		t.Error("ordinary publisher refused")
	}
}

func TestRoleServiceReadAuthorityDoesNotGrantSend(t *testing.T) {
	t.Parallel()
	vectors := roleServiceFixture(t)
	for _, scope := range []native.CanonicalScope{
		{Scope: "named", ReadOnly: true, Projects: []string{"INFRA"}},
		{Scope: "named", ApproveOnly: true, Projects: []string{"INFRA"}},
		{Scope: "none", Projects: []string{}},
		{Scope: "results", Projects: []string{}},
	} {
		ctx, err := native.ContextID("ses_a", scope.Scope, scope.ReadOnly, scope.Projects, scope.Owner, scope.BindingGeneration)
		if err != nil {
			t.Fatal(err)
		}
		caller := native.RoleServiceCaller{Kind: "session", Identity: "ses_a", ContextID: ctx}
		verified, err := native.ValidateRoleAuthority(caller, native.RoleRequestAuthority{Scope: &scope}, nil)
		if err != nil {
			t.Fatalf("restricted read scope refused: %v", err)
		}
		if verified.Scope.MaySend() {
			t.Errorf("restricted scope grants SEND: %+v", scope)
		}
	}
	if !vectors.Scope.MaySend() {
		t.Error("ordinary writable scope cannot SEND")
	}
}
