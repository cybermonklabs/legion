package native_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

type roleControlAccepted struct {
	Name  string          `json:"name"`
	Codec string          `json:"codec"`
	Arm   string          `json:"arm"`
	Body  json.RawMessage `json:"body"`
}

type roleControlRefused struct {
	Name    string                     `json:"name"`
	From    string                     `json:"from"`
	Set     map[string]json.RawMessage `json:"set"`
	Unset   []string                   `json:"unset"`
	Refusal string                     `json:"refusal"`
}

type roleControlBound struct {
	Name    string `json:"name"`
	From    string `json:"from"`
	Member  string `json:"member"`
	Unit    string `json:"unit"`
	Count   int    `json:"count"`
	Refusal string `json:"refusal"`
}

type roleServiceVectors struct {
	AccountWords    []string              `json:"account_words"`
	Scope           native.CanonicalScope `json:"scope"`
	Envelope        string                `json:"envelope"`
	Action          json.RawMessage       `json:"action"`
	Copy            json.RawMessage       `json:"copy"`
	ListenerContext string                `json:"listener_context"`
	Control         struct {
		Accepted []roleControlAccepted `json:"accepted"`
		Refused  []roleControlRefused  `json:"refused"`
		Bounds   []roleControlBound    `json:"bounds"`
	} `json:"control"`
	Codecs []struct {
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

func roleControlReencode[T any](raw []byte, decode func([]byte) (T, error), encode func(T) ([]byte, error)) ([]byte, error) {
	value, err := decode(raw)
	if err != nil {
		return nil, err
	}
	return encode(value)
}

func roleControlCodecRun(t *testing.T, codec string, raw []byte) ([]byte, string, error) {
	t.Helper()
	switch codec {
	case "control_claim":
		out, err := roleControlReencode(raw, native.DecodeRoleControlClaimRequest, native.EncodeRoleControlClaimRequest)
		return out, "", err
	case "control_release":
		out, err := roleControlReencode(raw, native.DecodeRoleControlReleaseRequest, native.EncodeRoleControlReleaseRequest)
		return out, "", err
	case "control_answer":
		out, err := roleControlReencode(raw, native.DecodeRoleControlAnswer, native.EncodeRoleControlAnswer)
		return out, "", err
	case "execute_message":
		value, err := native.DecodeRoleExecuteMessage(raw)
		if err != nil {
			return nil, "", err
		}
		var arm string
		switch {
		case value.Send != nil && value.Control == nil:
			arm = "send"
		case value.Control != nil && value.Send == nil:
			arm = "control"
		default:
			t.Fatalf("execute message decoded with ambiguous arms: %+v", value)
		}
		out, err := native.EncodeRoleExecuteMessage(value)
		return out, arm, err
	case "completion_message":
		value, err := native.DecodeRoleCompletionMessage(raw)
		if err != nil {
			return nil, "", err
		}
		var arms []string
		if value.Send != nil {
			arms = append(arms, "send")
		}
		if value.ControlStart != nil {
			arms = append(arms, "control_start")
		}
		if value.ControlResult != nil {
			arms = append(arms, "control_result")
		}
		if value.ExecutorEnded != nil {
			arms = append(arms, "executor_ended")
		}
		if len(arms) != 1 {
			t.Fatalf("completion message decoded with arms %v", arms)
		}
		out, err := native.EncodeRoleCompletionMessage(value)
		return out, arms[0], err
	case "completion_answer":
		out, err := roleControlReencode(raw, native.DecodeRoleCompletionAnswer, native.EncodeRoleCompletionAnswer)
		return out, "", err
	default:
		t.Fatalf("unknown CONTROL codec %q", codec)
		return nil, "", nil
	}
}

func roleWireMutate(t *testing.T, base json.RawMessage, set map[string]json.RawMessage, unset []string) []byte {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(base, &fields); err != nil {
		t.Fatal(err)
	}
	for key, value := range set {
		fields[key] = value
	}
	for _, key := range unset {
		delete(fields, key)
	}
	body, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func roleJSONValue(t *testing.T, raw []byte) any {
	t.Helper()
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatalf("invalid JSON %s: %v", raw, err)
	}
	return value
}

func TestRoleServiceControlSharedVectors(t *testing.T) {
	t.Parallel()
	vectors := roleServiceFixture(t)
	byName := make(map[string]roleControlAccepted, len(vectors.Control.Accepted))
	for _, row := range vectors.Control.Accepted {
		byName[row.Name] = row
		t.Run("accept/"+row.Name, func(t *testing.T) {
			t.Parallel()
			encoded, arm, err := roleControlCodecRun(t, row.Codec, row.Body)
			if err != nil {
				t.Fatalf("valid CONTROL wire refused: %v", err)
			}
			if row.Arm != "" && arm != row.Arm {
				t.Fatalf("arm = %q, want %q", arm, row.Arm)
			}
			if !reflect.DeepEqual(roleJSONValue(t, encoded), roleJSONValue(t, row.Body)) {
				t.Fatalf("round-trip changed wire:\ngot:  %s\nwant: %s", encoded, row.Body)
			}
			extra := roleWireMutate(t, row.Body, map[string]json.RawMessage{"unexpected": json.RawMessage("true")}, nil)
			if _, _, err := roleControlCodecRun(t, row.Codec, extra); err == nil || !strings.Contains(err.Error(), "unknown field unexpected") {
				t.Fatalf("unknown field error = %v, want unknown field unexpected", err)
			}
		})
	}
	for _, row := range vectors.Control.Refused {
		t.Run("refuse/"+row.Name, func(t *testing.T) {
			t.Parallel()
			from, ok := byName[row.From]
			if !ok {
				t.Fatalf("unknown base vector %q", row.From)
			}
			mutated := roleWireMutate(t, from.Body, row.Set, row.Unset)
			_, _, err := roleControlCodecRun(t, from.Codec, mutated)
			if err == nil {
				t.Fatalf("malformed CONTROL wire accepted: %s", mutated)
			}
			if !strings.Contains(err.Error(), row.Refusal) {
				t.Fatalf("error = %q, want substring %q", err.Error(), row.Refusal)
			}
		})
	}
	for _, row := range vectors.Control.Bounds {
		t.Run("bound/"+row.Name, func(t *testing.T) {
			t.Parallel()
			from, ok := byName[row.From]
			if !ok {
				t.Fatalf("unknown base vector %q", row.From)
			}
			body := roleWireMutate(t, from.Body, map[string]json.RawMessage{
				row.Member: json.RawMessage(`"` + strings.Repeat(row.Unit, row.Count) + `"`),
			}, nil)
			encoded, _, err := roleControlCodecRun(t, from.Codec, body)
			if row.Refusal != "" {
				if err == nil || !strings.Contains(err.Error(), row.Refusal) {
					t.Fatalf("error = %v, want substring %q", err, row.Refusal)
				}
				return
			}
			if err != nil {
				t.Fatalf("wire of %d bytes at its bound refused: %v", len(body), err)
			}
			if !reflect.DeepEqual(roleJSONValue(t, encoded), roleJSONValue(t, body)) {
				t.Fatal("round-trip changed wire at its bound")
			}
		})
	}
}

func TestRoleServiceControlPreservesSendUnions(t *testing.T) {
	t.Parallel()
	vectors := roleServiceFixture(t)
	for _, row := range vectors.Control.Accepted {
		switch row.Codec {
		case "execute_message":
			if row.Arm == "send" {
				sendAction, err := native.DecodeRoleExecuteRequest(row.Body)
				if err != nil {
					t.Fatalf("%s: legacy execute refused: %v", row.Name, err)
				}
				sendBytes, err := native.EncodeRoleExecuteRequest(sendAction)
				if err != nil {
					t.Fatal(err)
				}
				unionBytes, _, err := roleControlCodecRun(t, row.Codec, row.Body)
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(unionBytes, sendBytes) {
					t.Fatalf("%s: union changed SEND bytes:\ngot:  %s\nwant: %s", row.Name, unionBytes, sendBytes)
				}
			} else if _, err := native.DecodeRoleExecuteRequest(row.Body); err == nil {
				t.Errorf("%s: SEND execute reader accepted CONTROL arm", row.Name)
			}
		case "completion_message":
			if row.Arm == "send" {
				sendComp, err := native.DecodeRoleCompletionRequest(row.Body)
				if err != nil {
					t.Fatalf("%s: legacy completion refused: %v", row.Name, err)
				}
				sendBytes, err := native.EncodeRoleCompletionRequest(sendComp)
				if err != nil {
					t.Fatal(err)
				}
				unionBytes, _, err := roleControlCodecRun(t, row.Codec, row.Body)
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(unionBytes, sendBytes) {
					t.Fatalf("%s: union changed SEND completion bytes:\ngot:  %s\nwant: %s", row.Name, unionBytes, sendBytes)
				}
			} else if _, err := native.DecodeRoleCompletionRequest(row.Body); err == nil {
				t.Errorf("%s: SEND completion reader accepted CONTROL arm", row.Name)
			}
		}
	}
}

func TestRoleServiceControlSubjects(t *testing.T) {
	t.Parallel()
	vectors := roleServiceFixture(t)
	cctx := vectors.ListenerContext
	caller := native.RoleServiceCaller{Kind: native.RoleCallerListener, Identity: "edge-a", ContextID: cctx}
	claim, err := native.RoleClaimSubject(caller.Kind, caller.Identity, caller.ContextID)
	if err != nil {
		t.Fatal(err)
	}
	release, err := native.RoleReleaseSubject(caller.Kind, caller.Identity, caller.ContextID)
	if err != nil {
		t.Fatal(err)
	}
	if claim != "envoy.roles.v1.claim.listener.edge-a."+cctx {
		t.Fatalf("claim subject = %q", claim)
	}
	if release != "envoy.roles.v1.release.listener.edge-a."+cctx {
		t.Fatalf("release subject = %q", release)
	}
	if verb, parsed, ok := native.ParseRoleServiceSubject(claim); !ok || verb != native.RoleClaimVerb || parsed != caller {
		t.Fatalf("parsed claim = %q %+v %v", verb, parsed, ok)
	}
	if verb, parsed, ok := native.ParseRoleServiceSubject(release); !ok || verb != native.RoleReleaseVerb || parsed != caller {
		t.Fatalf("parsed release = %q %+v %v", verb, parsed, ok)
	}
	if _, err := native.RoleClaimSubject(native.RoleCallerListener, "edge-a", ""); err == nil {
		t.Error("claim subject accepted missing listener context")
	}
	if _, err := native.RoleReleaseSubject(native.RoleCallerListener, "edge.a", cctx); err == nil {
		t.Error("release subject accepted multi-token identity")
	}
}

func TestRoleServiceControlOptionalOperands(t *testing.T) {
	t.Parallel()
	vectors := roleServiceFixture(t)
	bodies := make(map[string]json.RawMessage, len(vectors.Control.Accepted))
	for _, row := range vectors.Control.Accepted {
		bodies[row.Name] = row.Body
	}
	unconditional, err := native.DecodeRoleControlClaimRequest(bodies["claim"])
	if err != nil {
		t.Fatal(err)
	}
	if unconditional.IfClaimRevision != nil {
		t.Errorf("a claim with no revision condition decoded one: %d", *unconditional.IfClaimRevision)
	}
	unclaimed, err := native.DecodeRoleControlClaimRequest(bodies["soft claim of a predecessor's role at a read revision"])
	if err != nil {
		t.Fatal(err)
	}
	if unclaimed.IfClaimRevision == nil || *unclaimed.IfClaimRevision != 0 {
		t.Errorf("a claim at revision 0 lost its condition: %v", unclaimed.IfClaimRevision)
	}
	release, err := native.DecodeRoleControlReleaseRequest(bodies["release"])
	if err != nil {
		t.Fatal(err)
	}
	for _, epoch := range []uint64{0, 1} {
		release.HolderEpoch = epoch
		body, err := native.EncodeRoleControlReleaseRequest(release)
		if err != nil {
			t.Fatalf("a release that states epoch %d was refused: %v", epoch, err)
		}
		if stated := bytes.Contains(body, []byte(`"holder_epoch"`)); stated != (epoch != 0) {
			t.Errorf("a release of epoch %d states an epoch on the wire = %t", epoch, stated)
		}
		if got, err := native.DecodeRoleControlReleaseRequest(body); err != nil || got.HolderEpoch != epoch {
			t.Errorf("epoch %d decoded as %d, %v", epoch, got.HolderEpoch, err)
		}
	}
}

func TestRoleServiceControlEncoderGuards(t *testing.T) {
	t.Parallel()
	vectors := roleServiceFixture(t)
	action, err := native.DecodeRoleExecuteRequest(vectors.Action)
	if err != nil {
		t.Fatal(err)
	}
	ceiling := native.CanonicalScope{Scope: native.RoleScopeAll}
	direct := native.RoleRequestAuthority{Ceiling: &ceiling}
	var controlExec native.RoleControlExecuteRequest
	var controlResult native.RoleControlResultRequest
	for _, row := range vectors.Control.Accepted {
		if row.Name == "execute control" {
			msg, err := native.DecodeRoleExecuteMessage(row.Body)
			if err != nil {
				t.Fatal(err)
			}
			controlExec = *msg.Control
		}
		if row.Name == "control result" {
			msg, err := native.DecodeRoleCompletionMessage(row.Body)
			if err != nil {
				t.Fatal(err)
			}
			controlResult = *msg.ControlResult
		}
	}

	if _, err := native.EncodeRoleExecuteMessage(native.RoleExecuteMessage{}); err == nil {
		t.Error("empty execute union encoded")
	}
	if _, err := native.EncodeRoleExecuteMessage(native.RoleExecuteMessage{Send: &action, Control: &controlExec}); err == nil {
		t.Error("mixed execute union encoded")
	}
	if _, err := native.EncodeRoleCompletionMessage(native.RoleCompletionMessage{}); err == nil {
		t.Error("empty completion union encoded")
	}
	if _, err := native.EncodeRoleCompletionMessage(native.RoleCompletionMessage{
		Send:          &native.RoleCompletionRequest{Action: action, Outcome: native.RoleCompletionUncertain, Authority: direct},
		ExecutorEnded: &native.RoleExecutorEndedRequest{ExecutorAttempt: "connection-a", Instance: "instance-a", Authority: direct},
	}); err == nil {
		t.Error("mixed completion union encoded")
	}
	if _, err := native.EncodeRoleCompletionMessage(native.RoleCompletionMessage{
		ExecutorEnded: &native.RoleExecutorEndedRequest{ExecutorAttempt: "connection-a", Instance: "bad\xffutf8", Authority: direct},
	}); err == nil {
		t.Error("non-UTF-8 executor instance encoded")
	}

	maxResult := strings.Repeat(`"`, native.RoleServiceAnswerMaxBytes)
	controlResult.Result = maxResult
	if body, err := native.EncodeRoleCompletionMessage(native.RoleCompletionMessage{ControlResult: &controlResult}); err != nil {
		t.Fatalf("maximum-length escaped result refused on callback: %v", err)
	} else if got, err := native.DecodeRoleCompletionMessage(body); err != nil || got.ControlResult.Result != maxResult {
		t.Fatalf("callback result changed: %v", err)
	}
	answer := native.RoleControlAnswer{
		ControlID: strings.Repeat(`"`, native.RoleServiceTextMaxBytes),
		Outcome:   native.RoleControlOutcomeDone,
		Result:    maxResult,
	}
	if body, err := native.EncodeRoleControlAnswer(answer); err != nil {
		t.Fatalf("maximum-length escaped result refused on answer: %v", err)
	} else if got, err := native.DecodeRoleControlAnswer(body); err != nil || got != answer {
		t.Fatalf("answer changed: %+v, %v", got, err)
	}
	answer.Result = maxResult + `"`
	if _, err := native.EncodeRoleControlAnswer(answer); err == nil {
		t.Error("oversized CONTROL answer result encoded")
	}
}

func TestRoleServiceControlCoreParity(t *testing.T) {
	t.Parallel()
	id32 := strings.Repeat("a", 32)
	id64 := strings.Repeat("b", 64)
	ceiling := native.CanonicalScope{Scope: native.RoleScopeAll}
	direct := native.RoleRequestAuthority{Ceiling: &ceiling}
	for _, kind := range []rolelease.ControlOperationKind{
		rolelease.ControlOperationCaller,
		rolelease.ControlOperationRenewal,
		rolelease.ControlOperationReap,
		rolelease.ControlOperationTakeover,
		rolelease.ControlOperationClearingReset,
	} {
		accepted := 0
		for _, opID := range []string{id32, id64, "short"} {
			for _, clears := range []string{"", id32, id64, "short"} {
				opKey, keyErr := rolelease.FormatKey(rolelease.KeyInfo{
					Kind: rolelease.KindControlOperation, Generation: 3, Role: "INFRA.controller", OperationID: opID,
				})
				coreOK := false
				if keyErr == nil {
					_, encErr := rolelease.EncodeControlOperation(opKey, rolelease.ControlOperation{
						ID: opID, Kind: kind, Executor: "connection-a", Clears: clears,
					})
					coreOK = encErr == nil
				}
				var admissionKey string
				if kind == rolelease.ControlOperationCaller {
					admissionKey = "adm.3." + opID
				}
				_, wireErr := native.EncodeRoleCompletionMessage(native.RoleCompletionMessage{
					ControlStart: &native.RoleControlStartRequest{
						Generation: 3, Role: "INFRA.controller", Project: "INFRA",
						Kind: string(kind), OperationID: opID,
						ExecutorAttempt: "connection-a", Instance: "instance-a",
						AdmissionKey: admissionKey, Clears: clears, Authority: direct,
					},
				})
				if (wireErr == nil) != coreOK {
					t.Errorf("kind=%s opID=%dB clears=%dB: wire accepted=%t (err %v), rolelease accepted=%t",
						kind, len(opID), len(clears), wireErr == nil, wireErr, coreOK)
				}
				if coreOK {
					accepted++
				}
			}
		}
		if accepted == 0 {
			t.Errorf("kind=%s accepted no parity case", kind)
		}
	}
}
