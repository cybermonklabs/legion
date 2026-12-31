//go:build testhooks

package graph_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

type conversationAbility struct{ read, write, settle bool }

func TestTheConversationReadSaysWhoMayWriteAsTheWriteItselfAnswers(t *testing.T) {
	t.Parallel()
	issuer := apitest.NewServiceTokenIssuer(t)
	rig := testserver.NewCapabilityServingRig(t, testserver.TestServerOptions{
		Store: storetest.OpenFilled(t, testserver.CapabilityFixture(t)), Oidc: issuer.Verifier(t),
	}, true, apitest.ServeDelegationForTest)
	classes := testserver.CredentialClasses(t, issuer, asof.CutAt(apitest.DatabaseClock(t, rig.Database).Add(-time.Hour)), rig)
	send := func(class apitest.CredentialClass, method, path string, body map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		if actor := class.Actor(); actor != nil && body != nil {
			body["actor"] = actor
		}
		return rig.Serve(class.Request(t, method, path, body))
	}
	browser := apitest.CredentialClassNamed(t, classes, "browser")
	write := func(class apitest.CredentialClass, issue string, op map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		return send(class, http.MethodPost, "/api/v2/issues/"+issue+"/node-operations", map[string]any{"ops": []map[string]any{op}})
	}
	open, private, closed := apitest.CapabilityOwnP0, apitest.CapabilityPrivateIssue, apitest.CapabilityPriorityTwo
	sources := map[string]string{}
	proposals := map[string]map[string]nodeOperationAnswer{}
	for _, issue := range []string{open, private, closed} {
		said := send(browser, http.MethodPost, "/api/v1/issues/"+issue+"/messages", map[string]any{"body": "Every write keeps its order."})
		if said.Code != http.StatusCreated {
			t.Fatalf("the browser writes the source on %s: status=%d body=%s", issue, said.Code, said.Body.String())
		}
		sources[issue] = "dispatch://" + issue + "/message/" + apitest.DecodeBody[struct {
			ID string `json:"id"`
		}](t, said).ID
		proposals[issue] = map[string]nodeOperationAnswer{}
		for _, class := range classes {
			made := write(browser, issue, map[string]any{"op": "create", "kind": "requirement", "text": "Writes keep their order.", "under": sources[issue]})
			if made.Code != http.StatusOK {
				t.Fatalf("the browser writes a requirement on %s: status=%d body=%s", issue, made.Code, made.Body.String())
			}
			proposed := write(browser, issue, nodeOp("unsettle", apitest.DecodeBody[nodeOperationsAnswer](t, made).Nodes[0]))
			if proposed.Code != http.StatusOK {
				t.Fatalf("the browser makes it a proposal on %s: status=%d body=%s", issue, proposed.Code, proposed.Body.String())
			}
			node := apitest.DecodeBody[nodeOperationsAnswer](t, proposed).Nodes[0]
			if node.State != graphstore.StateProposed {
				t.Fatalf("the browser's unsettle leaves a %s requirement on %s, want a proposal", node.State, issue)
			}
			proposals[issue][class.Name] = node
		}
	}
	apitest.SeedExec(t, rig.Database, "close the issue", `update issues set status = 'done', closed_at = statement_timestamp() where key = $1`, closed)

	got := map[string]map[string]conversationAbility{}
	for _, issue := range []string{open, private, closed} {
		got[issue] = map[string]conversationAbility{}
		for _, class := range classes {
			name := class.Name + " on " + issue
			read := send(class, http.MethodGet, "/api/v2/issues/"+issue+"/tree?view=conversation", nil)
			created := write(class, issue, map[string]any{"op": "create", "kind": "requirement", "text": "A reload keeps the order.", "under": sources[issue]})
			settled := write(class, issue, nodeOp("settle", proposals[issue][class.Name]))
			wrote, settles := created.Code == http.StatusOK, settled.Code == http.StatusOK
			if read.Code != http.StatusOK {
				if wrote || settles {
					t.Errorf("%s: the read answers %d, and the write %d and the settle %d, want both refused", name, read.Code, created.Code, settled.Code)
				}
				got[issue][class.Name] = conversationAbility{}
				continue
			}
			page := apitest.DecodeBody[displaymodel.IssueTreeRead](t, read)
			if page.MayWrite == nil || page.MaySettle == nil {
				t.Fatalf("%s: may_write %v may_settle %v, want both", name, page.MayWrite, page.MaySettle)
			}
			if *page.MayWrite != wrote {
				t.Errorf("%s: may_write %v, and the write answers %d %s", name, *page.MayWrite, created.Code, created.Body.String())
			}
			if *page.MaySettle != settles {
				t.Errorf("%s: may_settle %v, and the settle answers %d %s", name, *page.MaySettle, settled.Code, settled.Body.String())
			}
			got[issue][class.Name] = conversationAbility{true, *page.MayWrite, *page.MaySettle}
		}
	}

	for issue, want := range map[string]map[string]conversationAbility{
		open: {
			"browser":          {true, true, true},
			"person-broker":    {true, true, false},
			"shared-agent":     {true, true, false},
			"box-sign-in":      {true, true, true},
			"read-only-broker": {true, false, false},
			"service-broker":   {true, false, false},
		},
		private: {"browser": {true, true, true}, "project-scoped": {}},
		closed:  {"browser": {true, false, false}, "person-broker": {true, false, false}},
	} {
		for class, ability := range want {
			if got[issue][class] != ability {
				t.Errorf("%s on %s: %+v, want %+v", class, issue, got[issue][class], ability)
			}
		}
	}
}
