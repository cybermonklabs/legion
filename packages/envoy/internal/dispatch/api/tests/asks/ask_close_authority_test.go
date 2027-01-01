//go:build testhooks

package asks_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

const (
	closeAuthorityAsker  = "session-0123456789abcdef"
	closeAuthorityOther  = "session-not-the-asker"
	closeAuthorityReason = "Closed without an answer."
)

func closeOnV1(kind string, actor map[string]any) map[string]any {
	body := map[string]any{"kind": kind, "reason": closeAuthorityReason}
	if actor != nil {
		body["actor"] = actor
	}
	return body
}

func closeOnV2(state string, actor map[string]any) map[string]any {
	body := map[string]any{"state": state, "reason": closeAuthorityReason}
	if actor != nil {
		body["actor"] = actor
	}
	return body
}

func TestAnotherSessionCannotCloseAnApprovalRequest(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "CLOSE", "Who closes an approval request", "A spec")
	documents := 0
	openRequest := func(t *testing.T) string {
		t.Helper()
		documents++
		document := testserver.CreateIssueDocument(t, handler, issue.Key, fmt.Sprintf("request-%d.md", documents),
			fmt.Sprintf("# Request %d\n\nA passage the person approves.\n", documents))
		return apitest.RequestApproval(t, handler, document.ID).ID
	}
	onV1 := func(askID string, body map[string]any) *httptest.ResponseRecorder {
		return apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/resolve", body)
	}
	onV2 := func(askID string, body map[string]any) *httptest.ResponseRecorder {
		return apitest.SessionRequest(t, handler, http.MethodPut, "/api/v2/asks/"+askID+"/state", body)
	}
	requireStillOpen := func(t *testing.T, askID string) {
		t.Helper()
		if ask := testserver.ReadBlockAsk(t, handler, askID); ask.State != "open" || ask.Resolution != nil {
			t.Fatalf("the request after the refused close: state=%q resolution=%#v, want open with no resolution", ask.State, ask.Resolution)
		}
		if resolved := apitest.AskEventCounts(t, handler, issue.Key, askID)["ask.resolved"]; resolved != 0 {
			t.Fatalf("the issue holds %d ask.resolved events for the request after the refused close, want none", resolved)
		}
		inbox := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/inbox?waiting_on=anyone&issue="+issue.Key, nil, "alice")
		if inbox.Code != http.StatusOK || !strings.Contains(inbox.Body.String(), `"id":"`+askID+`"`) {
			t.Fatalf("alice's Inbox after the refused close: status=%d body=%s, want it to list %s", inbox.Code, inbox.Body.String(), askID)
		}
	}
	requireClosed := func(t *testing.T, askID, kind string, by model.Actor) {
		t.Helper()
		ask := testserver.ReadBlockAsk(t, handler, askID)
		if ask.State != "resolved" || ask.Resolution == nil || ask.Resolution.Kind != kind {
			t.Fatalf("the request after the close: state=%q resolution=%#v, want resolved with kind %s", ask.State, ask.Resolution, kind)
		}
		if !ask.Resolution.Actor.SameAs(by) {
			t.Fatalf("the close is recorded as %s:%s, want %s:%s", ask.Resolution.Actor.Kind, ask.Resolution.Actor.ID, by.Kind, by.ID)
		}
	}
	other := map[string]any{"kind": "session", "id": closeAuthorityOther}
	asker := model.Actor{Kind: "session", ID: closeAuthorityAsker}

	for _, row := range []struct {
		name  string
		close func(askID string) *httptest.ResponseRecorder
	}{
		{"row 1: B resolves it on /api/v1", func(askID string) *httptest.ResponseRecorder {
			return onV1(askID, closeOnV1("resolved", other))
		}},
		{"row 2: B retracts it on /api/v1", func(askID string) *httptest.ResponseRecorder {
			return onV1(askID, closeOnV1("retracted", other))
		}},
		{"row 3: B sends state resolved on /api/v2", func(askID string) *httptest.ResponseRecorder {
			return onV2(askID, closeOnV2("resolved", other))
		}},
		{"row 4: B sends state retracted on /api/v2", func(askID string) *httptest.ResponseRecorder {
			return onV2(askID, closeOnV2("retracted", other))
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			askID := openRequest(t)
			apitest.RequireRefused(t, row.close(askID), http.StatusForbidden, apicode.NotAuthor.Name())
			requireStillOpen(t, askID)
		})
	}

	t.Run("row 6: A retracts its own request on both versions", func(t *testing.T) {
		onFirst := openRequest(t)
		apitest.RequireTaken(t, "A's retraction on /api/v1", onV1(onFirst, closeOnV1("retracted", apitest.SessionActor())), http.StatusOK)
		requireClosed(t, onFirst, "retracted", asker)
		onSecond := openRequest(t)
		apitest.RequireTaken(t, "A's retraction on /api/v2", onV2(onSecond, closeOnV2("retracted", apitest.SessionActor())), http.StatusOK)
		requireClosed(t, onSecond, "retracted", asker)
	})

	t.Run("row 7: the person and her own token resolve one each", func(t *testing.T) {
		inBrowser := openRequest(t)
		apitest.RequireTaken(t, "alice's resolve in her browser",
			apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+inBrowser+"/state", closeOnV2("resolved", nil), "alice"), http.StatusOK)
		requireClosed(t, inBrowser, "resolved", model.Actor{Kind: "user", ID: "alice"})
		token := apitest.MintPersonalToken(t, handler, "alice", apitest.ActingTokenName, []string{model.ScopePerson})
		byToken := openRequest(t)
		apitest.RequireTaken(t, "alice's token, naming B, resolving on /api/v2",
			apitest.AgentRequest(t, handler, http.MethodPut, "/api/v2/asks/"+byToken+"/state", closeOnV2("resolved", other), token.Token), http.StatusOK)
		requireClosed(t, byToken, "resolved", model.Actor{Kind: "user", ID: "alice"})
		if act := apitest.StoredAskResolution(t, database, byToken).Actor.Act; act == nil || act.Session != closeAuthorityOther {
			t.Fatalf("the close's stored act is %+v, want one naming session %s", act, closeAuthorityOther)
		}
	})

	t.Run("row 8: a token of another project on a private project answers as an ask nobody has", func(t *testing.T) {
		rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
		private := apitest.CreatedIssue(t, "file the private project's issue", rig.AsPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": apitest.PrivateTestProject, "title": "A private project's approval", "spec": "# Spec\n\nA passage.", "force": true,
		}))
		requested := map[string]string{}
		for _, version := range []string{"v1", "v2"} {
			document := testserver.CreateIssueDocument(t, rig.Handler, private.Key, "request-"+version+".md", "# Request\n\nA passage the person approves.\n")
			requested[version] = apitest.RequestApproval(t, rig.Handler, document.ID).ID
		}
		rig.MakePrivate(t)
		missing := uuid.NewString()
		resolve := func(askID string) func() *httptest.ResponseRecorder {
			return func() *httptest.ResponseRecorder {
				return rig.Send(t, apitest.ScopedToken, http.MethodPost, "/api/v1/asks/"+askID+"/resolve", closeOnV1("resolved", nil))
			}
		}
		retract := func(askID string) func() *httptest.ResponseRecorder {
			return func() *httptest.ResponseRecorder {
				return rig.Send(t, apitest.ScopedToken, http.MethodPut, "/api/v2/asks/"+askID+"/state", closeOnV2("retracted", nil))
			}
		}
		rig.RefusedAsMissing(t, []string{private.Key}, http.StatusForbidden, apicode.ProjectScope.V1Name(), requested["v1"], missing,
			resolve(requested["v1"]), resolve(missing))
		rig.RefusedAsMissing(t, []string{private.Key}, http.StatusForbidden, apicode.ProjectScope.Name(), requested["v2"], missing,
			retract(requested["v2"]), retract(missing))
		for version, askID := range requested {
			apitest.RequireAskState(t, rig.Database, "the "+version+" request after the other project's close", askID, "open")
		}
	})

	t.Run("row 8: a token of another project on a public project is the session rule's NOT_AUTHOR", func(t *testing.T) {
		rig := testserver.NewBrokerTokenRig(t)
		caller := testserver.NewBrokerCaller(t)
		const token = "a-token-naming-another-project"
		rig.Broker.Says(token, apitest.LiveNamedToken(caller.Jkt))
		if created := rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": apitest.BrokerTestProject, "name": "Broker"}); created.Code != http.StatusCreated {
			t.Fatalf("create the token's own project: status=%d body=%s", created.Code, created.Body.String())
		}
		public := apitest.CreateInteractionIssue(t, rig.Handler, "OTH", "Another project's approval", "A spec")
		for index, attempt := range []struct {
			name string
			send func(askID string) *httptest.ResponseRecorder
		}{
			{"resolve on /api/v1", func(askID string) *httptest.ResponseRecorder {
				return rig.Serve(caller.Presenting(t, http.MethodPost, "/api/v1/asks/"+askID+"/resolve", token, closeOnV1("resolved", nil)))
			}},
			{"retraction on /api/v2", func(askID string) *httptest.ResponseRecorder {
				return rig.Serve(caller.Presenting(t, http.MethodPut, "/api/v2/asks/"+askID+"/state", token, closeOnV2("retracted", nil)))
			}},
		} {
			document := testserver.CreateIssueDocument(t, rig.Handler, public.Key, fmt.Sprintf("request-%d.md", index), "# Request\n\nA passage the person approves.\n")
			askID := apitest.RequestApproval(t, rig.Handler, document.ID).ID
			apitest.RequireRefused(t, attempt.send(askID), http.StatusForbidden, apicode.NotAuthor.Name())
			apitest.RequireAskState(t, rig.Database, "the request after the other project's "+attempt.name, askID, "open")
		}
	})

	t.Run("row 9: a request A retracted is ASK_RESOLVED to B, not NOT_AUTHOR", func(t *testing.T) {
		askID := openRequest(t)
		apitest.RequireTaken(t, "A's retraction", onV2(askID, closeOnV2("retracted", apitest.SessionActor())), http.StatusOK)
		apitest.RequireRefused(t, onV1(askID, closeOnV1("resolved", other)), http.StatusConflict, apicode.AskResolved.V1Name())
		apitest.RequireRefused(t, onV2(askID, closeOnV2("retracted", other)), http.StatusConflict, apicode.AskResolved.Name())
		requireClosed(t, askID, "retracted", asker)
	})

	t.Run("row 10: B closes a question that is no approval request, as before", func(t *testing.T) {
		resolved := testserver.OpenAskAs(t, handler, issue.Key, closeAuthorityAsker, "Which transport, resolved by another session?")
		apitest.RequireTaken(t, "B's resolve of A's question on /api/v1", onV1(resolved, closeOnV1("resolved", other)), http.StatusOK)
		requireClosed(t, resolved, "resolved", model.Actor{Kind: "session", ID: closeAuthorityOther})
		retracted := testserver.OpenAskAs(t, handler, issue.Key, closeAuthorityAsker, "Which transport, retracted by another session?")
		apitest.RequireTaken(t, "B's retraction of A's question on /api/v2", onV2(retracted, closeOnV2("retracted", other)), http.StatusOK)
		requireClosed(t, retracted, "retracted", model.Actor{Kind: "session", ID: closeAuthorityOther})
	})
}
