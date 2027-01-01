//go:build testhooks

package documents_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/cipheroauth"
	"github.com/cybermonklabs/legion/packages/envoy/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func expectSameCallersAsConversationRead(t *testing.T, rig *testserver.BrokerTokenRig, what, session, route string) {
	t.Helper()
	caller := testserver.NewBrokerCaller(t)

	broker := func(name string, says ciphertoken.Introspection) string {
		token := "a-broker-token-" + name
		rig.Broker.Says(token, says)
		return token
	}
	personScoped := apitest.LiveNamedToken(caller.Jkt)
	personScoped.ProjectScope, personScoped.Projects = cipheroauth.ProjectScopePerson, nil
	brokerTokens := map[string]string{
		"a broker token for a person":        broker("person", personScoped),
		"a broker token for one project":     broker("project", apitest.LiveNamedToken(caller.Jkt)),
		"a broker token for a service":       broker("service", apitest.ServiceOnlyToken(caller.Jkt)),
		"a broker token for a machine login": broker("machine", apitest.MachineLoginToken(caller.Jkt)),
	}
	bearers := map[string]string{
		"the deployment's shared token":             "agent-token",
		"a person's token holding the person scope": testserver.PersonalTokenHolding(t, rig.Database, model.ScopePerson),
		"a person's token holding no scope":         testserver.PersonalTokenHolding(t, rig.Database),
	}

	conversation := "/api/v1/agents/" + session + "/messages"
	type answer struct {
		status int
		code   string
	}
	answerOf := func(response *httptest.ResponseRecorder) answer {
		if response.Code == http.StatusOK {
			return answer{status: http.StatusOK}
		}
		refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, response)
		if refusal.Code == "ACTOR_SESSION_MISMATCH" &&
			(!strings.Contains(refusal.Error, "/api/v1/whoami") || strings.Contains(refusal.Error, apitest.BrokerTestSession)) {
			t.Fatalf("refusal = %+v, want a pointer to whoami without naming %s", refusal, apitest.BrokerTestSession)
		}
		return answer{status: response.Code, code: refusal.Code}
	}
	plain := func(path string, set func(*http.Request)) answer {
		request := httptest.NewRequest(http.MethodGet, path, nil)
		set(request)
		return answerOf(rig.Serve(request))
	}

	answers := map[string][2]answer{}
	answers["no credential"] = [2]answer{
		plain(conversation, func(*http.Request) {}), plain(route, func(*http.Request) {}),
	}
	browser := func(request *http.Request) { request.Header.Set("X-Dispatch-User", "alice") }
	answers["a person's browser"] = [2]answer{plain(conversation, browser), plain(route, browser)}
	for name, token := range bearers {
		bearer := func(request *http.Request) { request.Header.Set("Authorization", "Bearer "+token) }
		answers[name] = [2]answer{plain(conversation, bearer), plain(route, bearer)}
	}
	for name, token := range brokerTokens {
		answers[name] = [2]answer{
			answerOf(rig.Serve(caller.Presenting(t, http.MethodGet, conversation, token, nil))),
			answerOf(rig.Serve(caller.Presenting(t, http.MethodGet, route, token, nil))),
		}
	}
	another := "?session=s-another"
	if strings.Contains(route, "?") {
		another = "&session=s-another"
	}
	mismatched := "a broker token for a person, naming another session"
	answers[mismatched] = [2]answer{
		answerOf(rig.Serve(caller.Presenting(t, http.MethodGet, conversation+"?session=s-another",
			brokerTokens["a broker token for a person"], nil))),
		answerOf(rig.Serve(caller.Presenting(t, http.MethodGet, route+another,
			brokerTokens["a broker token for a person"], nil))),
	}
	if refused := (answer{status: http.StatusForbidden, code: "ACTOR_SESSION_MISMATCH"}); answers[mismatched][1] != refused {
		t.Errorf("%s: %s answers %+v, want %+v", mismatched, what, answers[mismatched][1], refused)
	}

	admitted := 0
	for name, pair := range answers {
		if pair[0] != pair[1] {
			t.Errorf("%s: the conversation read answers %+v and %s %+v, want the same", name, pair[0], what, pair[1])
		}
		if pair[0].status == http.StatusOK {
			admitted++
		}
	}
	if admitted == 0 || admitted == len(answers) {
		t.Fatalf("the conversation read admits %d of %d callers, want some admitted and some refused: %+v",
			admitted, len(answers), answers)
	}
}
