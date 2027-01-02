//go:build testhooks

package artifacts_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/nodes"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func decisionAtBlock(t *testing.T, view nodes.IssueDecisionsForTest, block string) displaymodel.Decision {
	t.Helper()
	blocks := make([]string, 0, len(view.Decisions))
	for _, decision := range view.Decisions {
		if decision.BlockID == block {
			return decision
		}
		blocks = append(blocks, decision.BlockID)
	}
	t.Fatalf("no decision at block %q; the view holds %v", block, blocks)
	return displaymodel.Decision{}
}

func TestAnApproveOnlyTokenKeepsADecisionOnBothVersions(t *testing.T) {
	t.Parallel()
	rig := testserver.NewApproveOnlyRig(t, testserver.TestServerOptions{})
	apitest.CreateReferenceAPIProject(t, rig.Handler, "KEP")
	issue := apitest.CreateSpecIssue(t, rig.Handler, "KEP", "A spec to decide about.\n")
	uploaded := apitest.SessionRequest(t, rig.Handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/artifacts", map[string]any{
		"name": "choices.md", "actor": apitest.SessionActor(),
		"content": ":::decision{#keep-v1}\nKeep the v1 decision, for the first reason.\n:::\n\n" +
			":::decision{#keep-v2}\nKeep the v2 decision, for the second reason.\n:::\n",
	})
	apitest.RequireAgentWrite(t, "the agent's decisions", uploaded, http.StatusCreated)
	decisions := apitest.DecodeBody[documents.ArtifactUploadResponseForTest](t, uploaded).Artifact
	for _, version := range []struct {
		testserver.ApproveOnlyVersion
		block string
	}{
		{testserver.ApproveV1, "keep-v1"},
		{testserver.ApproveV2, "keep-v2"},
	} {
		t.Run(version.Prefix, func(t *testing.T) {
			decision := decisionAtBlock(t, testserver.ReadIssueDecisions(t, rig.Handler, issue.Key), version.block)
			if decision.Kept != nil || !decision.WaitingReview {
				t.Fatalf("the decision before the keep = %#v; want it waiting for review and kept by nobody", decision)
			}
			var kept *http.Request
			if version.Prefix == testserver.ApproveV1.Prefix {
				kept = rig.Caller.Presenting(t, http.MethodPost, version.Prefix+"/artifacts/"+decisions.ID+"/blocks/"+decision.BlockID+"/keep", rig.ApproveOnly,
					map[string]any{"text_sha256": decision.TextSHA256})
			} else {
				kept = rig.Caller.Presenting(t, http.MethodPut, version.Prefix+"/issues/"+issue.Key+"/decisions/"+decision.BlockID+"/state", rig.ApproveOnly,
					map[string]any{"state": "kept", "text_sha256": decision.TextSHA256})
			}
			response := rig.Serve(kept)
			if response.Code != http.StatusOK {
				t.Fatalf("the approve-only token's keep = %d %s; want 200", response.Code, response.Body.String())
			}
			if keep := apitest.DecodeBody[model.DecisionKeep](t, response); keep.BlockID != decision.BlockID || keep.KeptBy != apitest.BrokerTestPerson {
				t.Fatalf("the keep = %#v; want %s kept by %s", keep, decision.BlockID, apitest.BrokerTestPerson)
			}
			after := decisionAtBlock(t, testserver.ReadIssueDecisions(t, rig.Handler, issue.Key), version.block)
			if after.Kept == nil || after.WaitingReview {
				t.Fatalf("the decision after the keep = %#v; want it kept and waiting for no review", after)
			}
		})
	}
}

func TestAnApproveOnlyTokenDecidesACredentialRequestAndDismissesNone(t *testing.T) {
	t.Parallel()
	broker := apitest.NewFakeBrokerRig(t)
	rig := testserver.NewApproveOnlyRig(t, testserver.TestServerOptions{AgentSecretsURL: broker.Server.URL})
	const record = "rec1"
	broker.BodyByRoute["POST /v1/machine-logins/lookup"] = `{"record_id":"` + record + `","state":"pending"}`
	verbs := map[string]string{"approved": "approve", "denied": "deny"}
	for _, version := range testserver.ApproveOnlyVersions {
		t.Run(version.Prefix, func(t *testing.T) {
			v1 := version.Prefix == testserver.ApproveV1.Prefix
			states := []string{"approved", "denied"}
			if v1 {
				states = []string{"approved"}
			}
			send := func(state string) *http.Request {
				if v1 {
					return rig.Caller.Presenting(t, http.MethodPost, version.Prefix+"/credential-requests/"+record+"/approve", rig.ApproveOnly, map[string]any{"code": "123456"})
				}
				return rig.Caller.Presenting(t, http.MethodPut, version.Prefix+"/credential-requests/"+record+"/state", rig.ApproveOnly, map[string]any{"state": state, "code": "123456"})
			}
			for _, state := range states {
				before := broker.Calls
				response := rig.Serve(send(state))
				if refusedAsApproveOnly(response) {
					t.Errorf("the approve-only token's %s of a credential request = %d %s; want it past the approve-only checks", state, response.Code, response.Body.String())
				}
				if broker.Calls == before {
					t.Errorf("the approve-only token's %s of a credential request asked the broker nothing: %d %s", state, response.Code, response.Body.String())
				}
				var decisions []string
				for _, relay := range broker.RelaysSince(before) {
					if relay.Route == "POST /v1/credential-requests/"+record+"/"+verbs[state] {
						decisions = append(decisions, relay.Body)
					}
				}
				if len(decisions) != 1 || !strings.Contains(decisions[0], `"approver":"`+apitest.BrokerTestPerson+`"`) {
					t.Errorf("the %s sent the broker the decisions %q; want one, with the token's person %s as the approver", state, decisions, apitest.BrokerTestPerson)
				}
			}
			if v1 {
				return
			}
			before := broker.Calls
			dismissed := rig.Serve(send("dismissed"))
			if !refusedAsApproveOnly(dismissed) {
				t.Errorf("the approve-only token's dismissal of a credential request = %d %s; want 403 %s", dismissed.Code, dismissed.Body.String(), contracts.DispatchApproveOnlyToken)
			}
			if broker.Calls != before {
				t.Errorf("the refused dismissal asked the broker %d times; want none", broker.Calls-before)
			}
		})
	}
}
