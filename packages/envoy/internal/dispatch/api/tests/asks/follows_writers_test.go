//go:build testhooks

package asks_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchops/follows"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// An agent follows and stops for itself, and a person for an agent that is not another person's. To end a subscription an
// agent has to be proven. What is refused is stored neither as a change nor under its key.
func TestWhoMayChangeWhatAnAgentFollows(t *testing.T) {
	t.Parallel()
	const itself, other, personal, anothers = "session-follower", "session-other", "session-person", "session-of-carol"
	envoyURL, listener := testserver.NewFakeListener(t, nil, nil)
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{EnvoyURL: envoyURL, Register: apptest.RegisterModules})
	issue := apitest.CreateInteractionIssue(t, rig.Handler, apitest.BrokerTestProject, "Who follows for whom", "# Spec")
	apitest.SeedExec(t, rig.Database, "tie an agent to carol", `insert into session_owners (session_id, login) values ($1, 'carol')`, anothers)
	caller := testserver.NewBrokerCaller(t)
	own, person := apitest.LiveNamedToken(caller.Jkt), apitest.PersonScopedTokenAnswer(caller.Jkt)
	own.Session, person.Session = itself, personal
	rig.Broker.Says("itself", own)
	rig.Broker.Says("person", person)
	token := testserver.PersonalTokenHolding(t, rig.Database, model.ScopePerson)
	presented := map[string]func(target string, body map[string]any) *http.Request{
		"itself": func(target string, body map[string]any) *http.Request {
			return caller.Presenting(t, http.MethodPut, target, "itself", body)
		},
		"person": func(target string, body map[string]any) *http.Request {
			return caller.Presenting(t, http.MethodPut, target, "person", body)
		},
		"alice's token": func(target string, body map[string]any) *http.Request {
			return apitest.BrokerRequest(t, http.MethodPut, target, body, "Bearer "+token, "")
		},
		"shared": func(target string, body map[string]any) *http.Request {
			return apitest.BrokerRequest(t, http.MethodPut, target, body, "Bearer agent-token", "")
		},
		"alice": func(target string, body map[string]any) *http.Request {
			return apitest.NewDispatchRequest(t, http.MethodPut, target, body, "alice")
		},
	}
	for _, tc := range []struct {
		by, path, named string
		ask, stop       string
	}{
		{"itself", itself, "", "", ""},
		{"itself", itself, itself, "", ""},
		{"itself", "%20" + itself + "%20", "", "", ""},
		{"itself", itself, other, "ACTOR_SESSION_MISMATCH", "ACTOR_SESSION_MISMATCH"},
		{"itself", other, "", "ACTOR_SESSION_MISMATCH", "ACTOR_SESSION_MISMATCH"},
		{"person", other, personal, "", ""},
		{"alice's token", other, "", "", ""},
		{"alice's token", anothers, "", "ACTOR_SESSION_MISMATCH", "ACTOR_SESSION_MISMATCH"},
		{"alice", anothers, "", "", ""},
		{"shared", itself, itself, "", "OAUTH_SCOPE_REQUIRED"},
		{"shared", itself, other, "ACTOR_SESSION_MISMATCH", "OAUTH_SCOPE_REQUIRED"},
		{"shared", itself, "", "ACTOR_KIND", "OAUTH_SCOPE_REQUIRED"},
	} {
		for kind, code := range map[string]string{"ask": tc.ask, "issue": tc.stop} {
			t.Run(tc.by+" for "+tc.path+" as "+tc.named+", "+kind, func(t *testing.T) {
				agent := strings.Trim(tc.path, "%20")
				body := map[string]any{"kind": "ask", "state": "following"}
				status, node := http.StatusOK, issue.Key
				if kind == "issue" {
					body, status = map[string]any{"kind": "issue", "state": "stopped"}, http.StatusAccepted
					listener.Mu.Lock()
					listener.Interests[agent] = []string{contracts.LegacyDispatchIssueSubject(issue.Key, ">")}
					listener.Mu.Unlock()
				} else {
					node = testserver.OpenAskAs(t, rig.Handler, issue.Key, "session-asker", "Ship it?")
				}
				if tc.named != "" {
					body["actor"] = map[string]string{"kind": "session", "id": tc.named}
				}
				changes := func() int64 {
					return apitest.CountRows(t, rig.Database, `select count(*) from events where type in ('ask.follower_added', 'subscription.remove_requested')`)
				}
				before, key := changes(), uuid.NewString()
				request := presented[tc.by]("/api/v2/follows/"+tc.path+"/"+node, body)
				request.Header.Set(contracts.IdempotencyKeyHeader, key)
				response := rig.Serve(request)
				keys := apitest.CountRows(t, rig.Database, `select count(*) from request_keys where idempotency_key = $1`, key)
				if code == "" {
					if response.Code != status || apitest.DecodeBody[follows.FollowAnswer](t, response).Agent != agent || changes() != before+1 || keys != 1 {
						t.Errorf("status=%d body=%s with %d changes and %d keys, want %d for %s, one change and one key", response.Code, response.Body.String(), changes()-before, keys, status, agent)
					}
					return
				}
				requireRefusedFollow(t, response, code)
				if changes() != before || keys != 0 && agent != anothers {
					t.Errorf("the refusal left %d changes and %d keys, want none", changes()-before, keys)
				}
			})
		}
	}
}

func requireRefusedFollow(t *testing.T, response *httptest.ResponseRecorder, code string) {
	t.Helper()
	status := http.StatusForbidden
	if code == "ACTOR_KIND" {
		status = http.StatusBadRequest
	}
	if said, _ := testserver.RefusalOf(t, response); response.Code != status || said != code {
		t.Errorf("status=%d body=%s, want %d %s", response.Code, response.Body.String(), status, code)
	}
	if challenge, want := response.Header().Get("WWW-Authenticate"), core.InsufficientScopeChallengeForTest(model.ScopePerson); (challenge == want) != (code == "OAUTH_SCOPE_REQUIRED") {
		t.Errorf("%s with the challenge %q", code, challenge)
	}
}
