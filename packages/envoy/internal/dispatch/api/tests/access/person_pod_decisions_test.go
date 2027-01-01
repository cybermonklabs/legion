//go:build testhooks

package access_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
)

func TestPersonPodCannotMakeItsPersonsDecision(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, method, version, suffix string
		approval, repeat              bool
		body                          map[string]any
	}{
		{"an answer on /api/v1", http.MethodPost, "v1", "/answer", false, false, map[string]any{"selected": []string{"Yes"}, "expected_edited_at": nil}},
		{"an answer on /api/v2", http.MethodPut, "v2", "/state", false, false, map[string]any{"state": "answered", "selected": []string{"Yes"}, "expected_edited_at": nil}},
		{"a decline on /api/v1", http.MethodPost, "v1", "/decline", false, false, map[string]any{"note": "Not mine to say."}},
		{"a decline on /api/v2", http.MethodPut, "v2", "/state", false, false, map[string]any{"state": "declined", "reason": "Not mine to say."}},
		{"an approval on /api/v1", http.MethodPost, "v1", "/answer", true, false, map[string]any{"selected": []string{docs.ApprovalOptionApprove}, "expected_edited_at": nil}},
		{"an approval on /api/v2", http.MethodPut, "v2", "/state", true, false, map[string]any{"state": "answered", "selected": []string{docs.ApprovalOptionApprove}, "expected_edited_at": nil}},
		{"a retraction of another session's approval request on /api/v1", http.MethodPost, "v1", "/resolve", true, false, map[string]any{"kind": "retracted", "reason": "Not needed."}},
		{"a retraction of another session's approval request on /api/v2", http.MethodPut, "v2", "/state", true, false, map[string]any{"state": "retracted", "reason": "Not needed."}},
		{"a repeat of the person's answer on /api/v2", http.MethodPut, "v2", "/state", false, true, map[string]any{"state": "answered", "selected": []string{"Yes"}, "expected_edited_at": nil}},
		{"a repeat of the person's decline on /api/v2", http.MethodPut, "v2", "/state", false, true, map[string]any{"state": "declined", "reason": "Not mine to say."}},
		{"a hand-on to another person on /api/v1", http.MethodPut, "v1", "/asked-of", false, false, map[string]any{"asked_of": "bob"}},
		{"a hand-on to another person on /api/v2", http.MethodPatch, "v2", "", false, false, map[string]any{"asked_of": "bob"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewBrokerTokenRig(t)
			caller := testserver.NewBrokerCaller(t)
			own := apitest.PersonScopedTokenAnswer(caller.Jkt)
			if c.approval {
				own = apitest.SignInApproveAnswer(caller.Jkt)
			}
			pod := own
			pod.PersonPod = true
			rig.Broker.Says("pod-token", pod)
			rig.Broker.Says("person-token", own)
			issue := apitest.CreateInteractionIssue(t, rig.Handler, "BRK", "A decision of the person's", "A spec")
			apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v1/me/state", nil, "bob")
			ask := ""
			if c.approval {
				ask = testserver.OpenApprovalAsk(t, rig.Handler, issue.PrimaryArtifactID)
			} else {
				ask = testserver.OpenAskAs(t, rig.Handler, issue.Key, "session-asking", "Which option?")
			}
			path := "/api/" + c.version + "/asks/" + ask + c.suffix
			stateOf := func() string {
				var state string
				if err := rig.Database.Pool.QueryRow(context.Background(),
					`select state || ' asked of ' || coalesce(asked_of, 'nobody') from asks where id = $1`, ask).Scan(&state); err != nil {
					t.Fatalf("read the ask's state: %v", err)
				}
				return state
			}
			person := func(when string) {
				if allowed := rig.Serve(caller.Presenting(t, c.method, path, "person-token", c.body)); allowed.Code != http.StatusOK {
					t.Fatalf("%s under the person's own token %s = %d %s; want 200", c.name, when, allowed.Code, allowed.Body.String())
				}
			}
			if c.repeat {
				person("first")
			}
			before := stateOf()
			denied := rig.Serve(caller.Presenting(t, c.method, path, "pod-token", c.body))
			if denied.Code != http.StatusForbidden || apitest.DecodeBody[apitest.RefusalAnswer](t, denied).Code != apicode.PersonPodToken.V1Name() {
				t.Fatalf("%s under the pod's token = %d %s; want 403 %s", c.name, denied.Code, denied.Body.String(), apicode.PersonPodToken.V1Name())
			}
			if after := stateOf(); after != before {
				t.Fatalf("the ask after the refused %s is %q, want it as it was, %q", c.name, after, before)
			}
			if !c.repeat {
				person("after the refusal")
			}
		})
	}
}

func TestPersonPodKeepsItsSessionsOwnCloses(t *testing.T) {
	t.Parallel()
	const (
		ownApproval   = "its own approval request"
		ownQuestion   = "its own question"
		otherQuestion = "another session's question"
	)
	for _, c := range []struct {
		name, opened, method, path string
		body                       map[string]any
	}{
		{"retract its own approval request on /api/v1", ownApproval, http.MethodPost, "/api/v1/asks/%s/resolve", map[string]any{"kind": "retracted", "reason": "Not needed."}},
		{"retract its own approval request on /api/v2", ownApproval, http.MethodPut, "/api/v2/asks/%s/state", map[string]any{"state": "retracted", "reason": "Not needed."}},
		{"resolve its own approval request on /api/v1", ownApproval, http.MethodPost, "/api/v1/asks/%s/resolve", map[string]any{"kind": "resolved", "reason": "Settled elsewhere."}},
		{"retract its own question on /api/v1", ownQuestion, http.MethodPost, "/api/v1/asks/%s/resolve", map[string]any{"kind": "retracted", "reason": "Not needed."}},
		{"retract its own question on /api/v2", ownQuestion, http.MethodPut, "/api/v2/asks/%s/state", map[string]any{"state": "retracted", "reason": "Not needed."}},
		{"resolve another session's question on /api/v1", otherQuestion, http.MethodPost, "/api/v1/asks/%s/resolve", map[string]any{"kind": "resolved", "reason": "Settled elsewhere."}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewBrokerTokenRig(t)
			caller := testserver.NewBrokerCaller(t)
			pod := apitest.PersonScopedTokenAnswer(caller.Jkt)
			if c.opened == ownApproval {
				pod = apitest.SignInApproveAnswer(caller.Jkt)
			}
			pod.PersonPod = true
			rig.Broker.Says("pod-token", pod)
			issue := apitest.CreateInteractionIssue(t, rig.Handler, "BRK", "An ask the pod may close", "A spec")
			ask := ""
			switch c.opened {
			case ownApproval:
				requested := rig.Serve(caller.Presenting(t, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/approval-requests", "pod-token", map[string]any{}))
				if requested.Code != http.StatusCreated {
					t.Fatalf("the pod's own session requests approval = %d %s; want 201", requested.Code, requested.Body.String())
				}
				ask = apitest.DecodeBody[struct {
					Ask struct {
						ID string `json:"id"`
					} `json:"ask"`
				}](t, requested).Ask.ID
			case ownQuestion:
				opened := rig.Serve(caller.Presenting(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", "pod-token", map[string]any{
					"question": "Which option?",
					"options":  []map[string]string{{"label": "Yes"}, {"label": "No"}},
				}))
				if opened.Code != http.StatusCreated {
					t.Fatalf("the pod's own session asks a question = %d %s; want 201", opened.Code, opened.Body.String())
				}
				ask = apitest.DecodeBody[struct {
					ID string `json:"id"`
				}](t, opened).ID
			default:
				ask = testserver.OpenAskAs(t, rig.Handler, issue.Key, "session-asking", "Which option?")
			}
			closed := rig.Serve(caller.Presenting(t, c.method, fmt.Sprintf(c.path, ask), "pod-token", c.body))
			if closed.Code != http.StatusOK {
				t.Fatalf("the pod's %s = %d %s; want 200", c.name, closed.Code, closed.Body.String())
			}
			var state string
			if err := rig.Database.Pool.QueryRow(context.Background(), `select state from asks where id = $1`, ask).Scan(&state); err != nil || state != "resolved" {
				t.Fatalf("%s after the pod's close is %q (%v), want resolved", c.opened, state, err)
			}
		})
	}
}
