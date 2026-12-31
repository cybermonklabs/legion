//go:build testhooks

package routes_test

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

func TestTheV2MeSaysWhetherTheCredentialMustSignInToWrite(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	const machine, account = "a-machine-token-naming-no-person", "an-account-token-naming-no-person"
	rig.Broker.Says(machine, apitest.ServiceOnlyToken(caller.Jkt))
	rig.Broker.Says(account, apitest.PersonlessAccountToken(caller.Jkt))
	own := testserver.SeedProject(t, rig, apitest.BrokerTestProject, "Broker")

	me := func(token string) access.MeV2ForTest {
		t.Helper()
		response := rig.Serve(caller.Presenting(t, http.MethodGet, "/api/v2/me", token, nil))
		if response.Code != http.StatusOK {
			t.Fatalf("GET /api/v2/me under %s: status=%d body=%s", token, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[access.MeV2ForTest](t, response)
	}
	comment := func(token string) (int, string) {
		t.Helper()
		response := rig.Serve(caller.Presenting(t, http.MethodPost, "/api/v2/issues/"+own.Issue+"/comments", token,
			map[string]any{"body": "Written under " + token + "."}))
		if response.Code == http.StatusCreated {
			return response.Code, ""
		}
		code, _ := testserver.RefusalOf(t, response)
		return response.Code, code
	}

	if answer := me(machine); !answer.SignInRequired || answer.Person != nil || answer.Service == nil || *answer.Service != apitest.BrokerTestService {
		t.Errorf("GET /api/v2/me under a machine's token naming no person = %+v, want sign_in_required true for the service %s", answer, apitest.BrokerTestService)
	}
	if status, code := comment(machine); status != http.StatusForbidden || code != apicode.SignInRequired.Name() {
		t.Errorf("a /api/v2 comment under a machine's token naming no person answered %d %s, want 403 %s", status, code, apicode.SignInRequired.Name())
	}
	if answer := me(account); answer.SignInRequired || answer.Person != nil || answer.Service == nil || *answer.Service != apitest.BrokerTestAccount {
		t.Errorf("GET /api/v2/me under an account entry's token naming no person = %+v, want sign_in_required false for the account %s", answer, apitest.BrokerTestAccount)
	}
	if status, code := comment(account); status != http.StatusCreated {
		t.Errorf("a /api/v2 comment under an account entry's token naming no person answered %d %s, want 201, recorded under the account", status, code)
	}
	browser := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/me", nil, "alice")
	if browser.Code != http.StatusOK || apitest.DecodeBody[access.MeV2ForTest](t, browser).SignInRequired {
		t.Errorf("GET /api/v2/me for a person at a browser answered %d %s, want sign_in_required false", browser.Code, browser.Body.String())
	}
}
