//go:build testhooks

package delivery_test

import (
	"net/http"
	"reflect"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestAnUnboundPersonalDeployNamesItsProvedAccount(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	minted := rig.AsPerson(t, http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{
		"name": "unbound-deployer", "scopes": []string{},
	})
	if minted.Code != http.StatusCreated {
		t.Fatalf("mint the personal token: %d %s", minted.Code, minted.Body)
	}
	token := apitest.DecodeBody[struct {
		Token string `json:"token"`
	}](t, minted).Token
	before := rig.Serve(apitest.BrokerRequest(t, http.MethodGet, "/api/v1/whoami", nil, "Bearer "+token, ""))
	written := rig.Serve(apitest.BrokerRequest(t, http.MethodPost, "/api/v2/deploys", apitest.DeployBody("worker", apitest.AfterMergeC1), "Bearer "+token, ""))
	if written.Code != http.StatusCreated {
		t.Fatalf("the unbound personal token records a deploy: %d %s", written.Code, written.Body)
	}
	listed := rig.Serve(apitest.BrokerRequest(t, http.MethodGet, "/api/v2/deploys?repo=acme/widgets", nil, "Bearer "+token, ""))
	if listed.Code != http.StatusOK {
		t.Fatalf("read the deploys: %d %s", listed.Code, listed.Body)
	}
	deploys := apitest.DecodeBody[core.PageForTest[model.Deploy]](t, listed).Items
	if len(deploys) != 1 {
		t.Fatalf("deploys = %+v, want one recorded build", deploys)
	}
	writer := deploys[0].RecordedBy
	if writer.Kind != "user" || writer.ID != apitest.BrokerTestPerson || !writer.Proven || writer.Act == nil {
		t.Fatalf("deploys must name the token's proved account and its act, got %+v", writer)
	}
	if writer.Act.TokenID == "" || writer.Act.TokenName != "unbound-deployer" || len(writer.Act.Scopes) != 0 {
		t.Fatalf("the personal token's audit provenance = %+v", writer.Act)
	}
	after := rig.Serve(apitest.BrokerRequest(t, http.MethodGet, "/api/v1/whoami", nil, "Bearer "+token, ""))
	if before.Code != http.StatusOK || after.Code != before.Code || !reflect.DeepEqual(apitest.DecodeBody[map[string]any](t, before), apitest.DecodeBody[map[string]any](t, after)) {
		t.Fatalf("the same token's identity and scopes changed: before %d %s, after %d %s", before.Code, before.Body, after.Code, after.Body)
	}
}

func TestADeployKeepsTheCredentialProvedSession(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	const token = "the-deployers-session-bound-token"
	rig.Broker.Says(token, apitest.PersonScopedTokenAnswer(caller.Jkt))
	written := rig.Serve(caller.Presenting(t, http.MethodPost, "/api/v2/deploys", token, apitest.DeployBody("worker", apitest.AfterMergeC1)))
	if written.Code != http.StatusCreated {
		t.Fatalf("the session-bound token records a deploy: %d %s", written.Code, written.Body)
	}
	writer := apitest.DecodeBody[model.Deploy](t, written).RecordedBy
	if writer.Kind != "session" || writer.ID != apitest.BrokerTestSession || writer.Owner == nil || *writer.Owner != apitest.BrokerTestPerson || !writer.Proven {
		t.Fatalf("the credential-proved session was rewritten as another writer: %+v", writer)
	}
}

func TestDeployAttributionDoesNotChangeAReadOnlyTokensScope(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	const token = "the-read-only-deployers-token"
	rig.Broker.Says(token, apitest.ReadOnlyToken(caller.Jkt))
	for range 2 {
		refused := rig.Serve(caller.Presenting(t, http.MethodPost, "/api/v2/deploys", token, apitest.DeployBody("worker", apitest.AfterMergeC1)))
		if refused.Code != http.StatusForbidden || apitest.DecodeBody[apitest.RefusalAnswer](t, refused).Code != "READ_ONLY_TOKEN" {
			t.Fatalf("the unchanged read-only token must remain refused: %d %s", refused.Code, refused.Body)
		}
	}
}
