//go:build testhooks

package asks_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var askCloses = []struct {
	name, method, path string
	body               map[string]any
}{
	{"resolves it", http.MethodPost, "/api/v1/asks/%s/resolve", map[string]any{"kind": "resolved", "reason": "Settled in the call."}},
	{"retracts it", http.MethodPost, "/api/v1/asks/%s/resolve", map[string]any{"kind": "retracted", "reason": "Settled in the call."}},
	{"resolves it on /api/v2", http.MethodPut, "/api/v2/asks/%s/state", map[string]any{"state": "resolved", "reason": "Settled in the call."}},
	{"retracts it on /api/v2", http.MethodPut, "/api/v2/asks/%s/state", map[string]any{"state": "retracted", "reason": "Settled in the call."}},
}

func requireCloser(t *testing.T, rig *testserver.LegionStatusRig, what, ask string, want model.Actor, session string) {
	t.Helper()
	resolution := apitest.StoredAskResolution(t, rig.Database, ask).Actor
	for whose, actor := range map[string]model.Actor{"ask.resolved event": apitest.LatestAskEventActor(t, rig.Database, ask, "ask.resolved"), "stored resolution": resolution} {
		if actor.Kind != want.Kind || actor.ID != want.ID {
			t.Errorf("%s: the %s names %s:%s, want %s:%s", what, whose, actor.Kind, actor.ID, want.Kind, want.ID)
		}
	}
	if want.Kind != "user" {
		return
	}
	switch act := resolution.Act; {
	case session == "" && act != nil:
		t.Errorf("%s: the stored resolution's act names %+v, want none", what, *act)
	case session != "" && (act == nil || act.Session != session):
		t.Errorf("%s: the stored resolution's act is %+v, want one naming session %s", what, act, session)
	}
}

func TestACloseOfAnotherSessionsAskIsRecordedAsTheCredentialsPerson(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLegionStatusRig(t)
	actsFor := map[string]string{apitest.LegionBrowserSignIn: "", "a personal token holding person": apitest.SessionActor()["id"].(string), apitest.LegionPersonScopedToken: apitest.BrokerTestSession}
	for _, credential := range rig.Credentials {
		if credential.Verdict == apitest.LegionRefusedFirst && credential.Status != http.StatusUnauthorized {
			continue
		}
		t.Run(credential.Name, func(t *testing.T) {
			key := rig.Issue(t, nil, "", "")
			session, person := actsFor[credential.Name]
			for _, write := range askCloses {
				ask := testserver.OpenAskAs(t, rig.Handler, key, "session-asking", "Which transport, when "+credential.Name+" "+write.name+"?")
				response := credential.Send(t, write.method, fmt.Sprintf(write.path, ask), write.body)
				if credential.Verdict == apitest.LegionRefusedFirst {
					apitest.RequireRefused(t, response, credential.Status, credential.Code)
					continue
				}
				apitest.RequireTaken(t, credential.Name+" "+write.name, response, http.StatusOK)
				if person {
					requireCloser(t, rig, credential.Name+" "+write.name, ask, model.Actor{Kind: "user", ID: apitest.BrokerTestPerson}, session)
					continue
				}
				if actor := apitest.LatestAskEventActor(t, rig.Database, ask, "ask.resolved"); actor.Kind != "session" {
					t.Errorf("%s %s: the ask.resolved event names %s:%s, want the session it acts for", credential.Name, write.name, actor.Kind, actor.ID)
				}
			}
		})
	}
}

func TestACloseStaysTheSessionsWhereItIsNoPersonsActOnAnothersAsk(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLegionStatusRig(t)
	token := rig.Credential(t, apitest.LegionPersonScopedToken)
	personal := rig.Credential(t, "a personal token holding person")
	caller := testserver.NewBrokerCaller(t)
	pod := apitest.PersonScopedTokenAnswer(caller.Jkt)
	pod.PersonPod = true
	rig.Broker.Says("a-person-pod-token", pod)
	podSends := func(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder {
		return rig.Serve(caller.Presenting(t, method, path, "a-person-pod-token", body))
	}
	key := rig.Issue(t, nil, "", "")
	openWith := func(t *testing.T, send func(*testing.T, string, string, map[string]any) *httptest.ResponseRecorder, question string) string {
		t.Helper()
		opened := send(t, http.MethodPost, "/api/v2/issues/"+key+"/asks", map[string]any{"question": question, "options": []map[string]string{{"label": "Yes"}, {"label": "No"}}})
		apitest.RequireTaken(t, "open "+question, opened, http.StatusCreated)
		return apitest.DecodeBody[struct {
			ID string `json:"id"`
		}](t, opened).ID
	}
	for _, write := range askCloses {
		t.Run("a person-scoped broker token's session "+write.name+", its own question", func(t *testing.T) {
			ask := openWith(t, token.Send, "Which transport, its own, when it "+write.name+"?")
			apitest.RequireTaken(t, write.name, token.Send(t, write.method, fmt.Sprintf(write.path, ask), write.body), http.StatusOK)
			requireCloser(t, rig, write.name, ask, model.Actor{Kind: "session", ID: apitest.BrokerTestSession}, "")
		})
		t.Run("a personal token's session "+write.name+", its own question", func(t *testing.T) {
			ask := openWith(t, personal.Send, "Which transport, the personal token's own, when it "+write.name+"?")
			apitest.RequireTaken(t, write.name, personal.Send(t, write.method, fmt.Sprintf(write.path, ask), write.body), http.StatusOK)
			requireCloser(t, rig, write.name, ask, model.Actor{Kind: "session", ID: apitest.SessionActor()["id"].(string)}, "")
		})
		t.Run("a person's pod's token "+write.name+", another session's question", func(t *testing.T) {
			ask := testserver.OpenAskAs(t, rig.Handler, key, "session-asking", "Which transport, for the pod, when it "+write.name+"?")
			apitest.RequireTaken(t, write.name, podSends(t, write.method, fmt.Sprintf(write.path, ask), write.body), http.StatusOK)
			requireCloser(t, rig, write.name, ask, model.Actor{Kind: "session", ID: apitest.BrokerTestSession}, "")
		})
	}
	t.Run("a body naming another session than the token proved", func(t *testing.T) {
		ask := testserver.OpenAskAs(t, rig.Handler, key, "session-asking", "Which transport, under another session's name?")
		named := map[string]any{"state": "resolved", "reason": "Settled in the call.", "actor": map[string]any{"kind": "session", "id": "session-someone-else"}}
		refused := token.Send(t, http.MethodPut, "/api/v2/asks/"+ask+"/state", named)
		if refused.Code != http.StatusForbidden || apitest.DecodeBody[apitest.RefusalAnswer](t, refused).Code != apicode.ActorSessionMismatch.Name() {
			t.Fatalf("the close naming another session = %d %s; want 403 %s", refused.Code, refused.Body.String(), apicode.ActorSessionMismatch.Name())
		}
		apitest.RequireAskState(t, rig.Database, "after the refused close", ask, "open")
	})
	t.Run("the person's token closes a question the person opened at their browser", func(t *testing.T) {
		browser := rig.Credential(t, apitest.LegionBrowserSignIn)
		ask := openWith(t, browser.Send, "Which transport, the person's own?")
		apitest.RequireTaken(t, "the close", token.Send(t, http.MethodPut, "/api/v2/asks/"+ask+"/state", closeOnV2("resolved", nil)), http.StatusOK)
		requireCloser(t, rig, "the person's own question", ask, model.Actor{Kind: "user", ID: apitest.BrokerTestPerson}, apitest.BrokerTestSession)
	})
	t.Run("the person's token repeats its close of another session's question on /api/v2", func(t *testing.T) {
		ask := testserver.OpenAskAs(t, rig.Handler, key, "session-asking", "Which transport, closed twice?")
		path, body := "/api/v2/asks/"+ask+"/state", closeOnV2("resolved", nil)
		apitest.RequireTaken(t, "the close", token.Send(t, http.MethodPut, path, body), http.StatusOK)
		apitest.RequireTaken(t, "the repeat", token.Send(t, http.MethodPut, path, body), http.StatusOK)
		requireCloser(t, rig, "the repeated close", ask, model.Actor{Kind: "user", ID: apitest.BrokerTestPerson}, apitest.BrokerTestSession)
		if resolved := apitest.AskEventCounts(t, rig.Handler, key, ask)["ask.resolved"]; resolved != 1 {
			t.Fatalf("the ask holds %d ask.resolved events after the repeat, want 1", resolved)
		}
	})
	t.Run("the person's token closes another session's approval request", func(t *testing.T) {
		issue := apitest.CreateInteractionIssue(t, rig.Handler, "PSC", "An approval request the person withdraws", "A spec")
		ask := testserver.OpenApprovalAsk(t, rig.Handler, issue.PrimaryArtifactID)
		apitest.RequireTaken(t, "the retract", token.Send(t, http.MethodPut, "/api/v2/asks/"+ask+"/state", closeOnV2("retracted", nil)), http.StatusOK)
		requireCloser(t, rig, "another session's approval request", ask, model.Actor{Kind: "user", ID: apitest.BrokerTestPerson}, apitest.BrokerTestSession)
	})
}

func TestAskResolutionKeepsVersionAndActorValidationOrder(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLegionStatusRig(t)
	const missing = "00000000-0000-4000-8000-000000000145"
	path := "/api/v1/asks/" + missing + "/resolve"
	for _, caller := range []struct {
		name       string
		inputFirst bool
	}{
		{name: apitest.LegionBrowserSignIn, inputFirst: true},
		{name: apitest.LegionSharedToken, inputFirst: true},
		{name: "a personal token holding person"},
		{name: apitest.LegionPersonScopedToken},
	} {
		t.Run(caller.name, func(t *testing.T) {
			credential := rig.Credential(t, caller.name)
			for _, input := range []struct {
				name, kind, reason, message string
			}{
				{name: "invalid kind", kind: " answered ", reason: "Settled in the call.",
					message: `resolution kind must be "retracted" or "resolved", not "answered"`},
				{name: "blank resolved reason", kind: "resolved", reason: " \r\n\t ",
					message: "resolution requires a kind and reason"},
				{name: "blank retracted reason", kind: "retracted", reason: " \r\n\t ",
					message: "resolution requires a kind and reason"},
			} {
				t.Run(input.name, func(t *testing.T) {
					status, code, message := http.StatusNotFound, "NOT_FOUND", "not found"
					if caller.inputFirst {
						status, code, message = http.StatusBadRequest, "INVALID_RESOLUTION", input.message
					}
					answer := credential.Send(t, http.MethodPost, path, map[string]any{"kind": input.kind, "reason": input.reason})
					apitest.RequireRefused(t, answer, status, code)
					if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, answer); refusal.Error != message {
						t.Errorf("the resolution refusal = %q, want %q", refusal.Error, message)
					}
				})
			}
			t.Run("valid resolution", func(t *testing.T) {
				answer := credential.Send(t, http.MethodPost, path, askCloses[0].body)
				apitest.RequireRefused(t, answer, http.StatusNotFound, "NOT_FOUND")
				if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, answer); refusal.Error != "not found" {
					t.Errorf("the resolution refusal = %q, want %q", refusal.Error, "not found")
				}
			})
			t.Run("v2 blank reason", func(t *testing.T) {
				answer := credential.Send(t, http.MethodPut, "/api/v2/asks/"+missing+"/state", map[string]any{"state": "resolved", "reason": " \r\n\t "})
				apitest.RequireRefused(t, answer, http.StatusNotFound, "ASK_NOT_FOUND")
				if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, answer); refusal.Error != "no ask has the id "+missing {
					t.Errorf("the resolution refusal = %q, want %q", refusal.Error, "no ask has the id "+missing)
				}
			})
		})
	}
}

func TestAPodsRewordOfAnotherSessionsAskStaysItsSessions(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLegionStatusRig(t)
	token := rig.Credential(t, apitest.LegionPersonScopedToken)
	caller := testserver.NewBrokerCaller(t)
	pod := apitest.PersonScopedTokenAnswer(caller.Jkt)
	pod.PersonPod = true
	rig.Broker.Says("a-person-pod-token", pod)
	key := rig.Issue(t, nil, "", "")
	for _, route := range []struct {
		name, prefix string
	}{{"/api/v1", "/api/v1"}, {"/api/v2", "/api/v2"}} {
		for _, writer := range []struct {
			name string
			send func(*testing.T, string, string, map[string]any) *httptest.ResponseRecorder
			want model.Actor
		}{
			{"a person's pod's token", func(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder {
				return rig.Serve(caller.Presenting(t, method, path, "a-person-pod-token", body))
			}, model.Actor{Kind: "session", ID: apitest.BrokerTestSession}},
			{"the person's own token", token.Send, model.Actor{Kind: "user", ID: apitest.BrokerTestPerson}},
		} {
			t.Run(writer.name+" on "+route.name, func(t *testing.T) {
				ask := testserver.OpenAskAs(t, rig.Handler, key, "session-asking", "Which transport, reworded by "+writer.name+" on "+route.name+"?")
				apitest.RequireTaken(t, "the reword", writer.send(t, http.MethodPatch, route.prefix+"/asks/"+ask, map[string]any{"question": "Which transport, reworded?"}), http.StatusOK)
				if actor := apitest.LatestAskEventActor(t, rig.Database, ask, "ask.edited"); actor.Kind != writer.want.Kind || actor.ID != writer.want.ID {
					t.Errorf("the reword by %s on %s is an ask.edited by %s:%s, want %s:%s", writer.name, route.name, actor.Kind, actor.ID, writer.want.Kind, writer.want.ID)
				}
			})
		}
	}
}
