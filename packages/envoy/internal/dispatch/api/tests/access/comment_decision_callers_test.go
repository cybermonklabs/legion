//go:build testhooks

package access_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

// TestEachCallerDecidesTheSuggestionsThatTheySeeAndNoOther sends a decision as each kind of caller, to a suggestion of an open
// project, to one of a private project and to none. Each gets the status and the code of the older address. A
// session that names another one is refused.
func TestEachCallerDecidesTheSuggestionsThatTheySeeAndNoOther(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Register: apptest.RegisterModules})
	apitest.SeedSnapshotReader(t, rig.Database)
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.AccessRestricted, "restricted", apitest.BrokerTestProject)
	nobody := testserver.NewBrokerCaller(t)
	rig.Broker.Says("a-token-of-nobody", apitest.PersonlessAccountToken(nobody.Jkt))
	issues := map[string]string{
		"open":    rig.Issue(t, apitest.BrokerTestProject, "Paint the quay", nil),
		"private": rig.Issue(t, apitest.PrivateTestProject, "Paint the cellar", nil),
	}
	rig.MakePrivate(t)
	testserver.AwaitBackgroundWrites(t, rig.Served)
	suggestion := func(project string) string {
		return testserver.CreatedID(t, rig.AsPerson(t, http.MethodPost, "/api/v2/issues/"+issues[project]+"/comments", map[string]any{
			"body": "Which colour?", "suggestion": map[string]any{"replace_with": "Blue."},
		}))
	}
	held := func(id string) string {
		var stored string
		if err := rig.Database.Pool.QueryRow(context.Background(), `
			select concat_ws(' ', resolved, resolved_at, suggestion->>'accepted') from comments where id = $1::uuid
		`, id).Scan(&stored); err != nil {
			t.Fatalf("read comment %s: %v", id, err)
		}
		return stored
	}

	type sender func(method, path string, body any) *httptest.ResponseRecorder
	person := func(login string) sender {
		return func(method, path string, body any) *httptest.ResponseRecorder {
			return rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, method, path, body, "", ""), login))
		}
	}
	session := func(token string) sender {
		return func(method, path string, body any) *httptest.ResponseRecorder {
			return rig.Send(t, token, method, path, body)
		}
	}
	for _, caller := range []struct {
		name string
		send sender
		sees []string
	}{
		{"the author, a person of the private project",
			func(method, path string, body any) *httptest.ResponseRecorder {
				return rig.AsPerson(t, method, path, body)
			}, []string{"open", "private"}},
		{"a person who does not see the private project", person(apitest.SnapshotReader), []string{"open"}},
		{"a restricted member of the open project", person(apitest.AccessRestricted), []string{"open"}},
		{"a session with a token of the open project", session(apitest.ScopedToken), []string{"open"}},
		{"a session with a token of the private project", session(apitest.NamingToken), []string{"open", "private"}},
		{"a session of a service account, which names no person",
			func(method, path string, body any) *httptest.ResponseRecorder {
				return rig.Serve(nobody.Presenting(t, method, path, "a-token-of-nobody", body))
			}, []string{"open"}},
		{"nobody, without a credential",
			func(method, path string, body any) *httptest.ResponseRecorder {
				return rig.Serve(apitest.BrokerRequest(t, method, path, body, "", ""))
			}, nil},
	} {
		t.Run(caller.name, func(t *testing.T) {
			decide := func(id, decision string) *httptest.ResponseRecorder {
				return caller.send(http.MethodPut, "/api/v2/comments/"+id+"/decision", map[string]any{"decision": decision})
			}
			for _, project := range []string{"open", "private"} {
				id, sees := suggestion(project), slices.Contains(caller.sees, project)
				before := held(id)
				answer := decide(id, "rejected")
				after := held(id)
				if taken := answer.Code == http.StatusOK; taken != sees || taken != (after != before) {
					t.Errorf("the %s suggestion: %d %s, and it went from %q to %q", project, answer.Code, answer.Body, before, after)
				}
				old := caller.send(http.MethodPut, "/api/v2/comments/"+suggestion(project)+"/state", map[string]any{"state": "rejected"})
				code, _ := testserver.RefusalOf(t, answer)
				was, _ := testserver.RefusalOf(t, old)
				if answer.Code != old.Code || code != was {
					t.Errorf("the %s suggestion: %d %s, and the older address answers %d %s", project, answer.Code, code, old.Code, was)
				}
				if !sees {
					for _, decision := range []string{"rejected", "postponed"} {
						missing := uuid.NewString()
						hidden, absent := decide(id, decision), decide(missing, decision)
						if said := strings.ReplaceAll(absent.Body.String(), missing, id); hidden.Code != absent.Code || hidden.Body.String() != said || hidden.Code < 400 {
							t.Errorf("%s for the %s suggestion, which the caller does not see: %d %s, want what an id of no comment gets, %d %s", decision, project, hidden.Code, hidden.Body, absent.Code, said)
						}
					}
				}
			}
		})
	}

	direct, absent := uuid.NewString(), uuid.NewString()
	apitest.SeedSession(t, rig.Database, "an-agent-of-the-private-project", apitest.PrivateTestProject)
	apitest.SeedExec(t, rig.Database, "a text to that agent", `
		insert into comments (id, direct_session_id, author, body)
		values ($1::uuid, 'an-agent-of-the-private-project', '{"kind":"user","id":"alice"}', 'Ready?')`, direct)
	decision := map[string]any{"decision": "rejected"}
	if answer := rig.AsPerson(t, http.MethodPut, "/api/v2/comments/"+direct+"/decision", decision); answer.Code != http.StatusBadRequest {
		t.Errorf("a decision on a text to an agent, from a person who sees the agent: %d %s, want 400", answer.Code, answer.Body)
	}
	hidden := person(apitest.SnapshotReader)(http.MethodPut, "/api/v2/comments/"+direct+"/decision", decision)
	missing := person(apitest.SnapshotReader)(http.MethodPut, "/api/v2/comments/"+absent+"/decision", decision)
	if said := strings.ReplaceAll(missing.Body.String(), absent, direct); hidden.Code != http.StatusNotFound || hidden.Body.String() != said {
		t.Errorf("a decision on a text to an agent that the caller does not see: %d %s, want what an id of no comment gets, %d %s", hidden.Code, hidden.Body, missing.Code, said)
	}

	id := suggestion("open")
	before, body := held(id), map[string]any{"decision": "rejected", "actor": map[string]any{"kind": "session", "id": uuid.NewString()}}
	answer := rig.Send(t, apitest.ScopedToken, http.MethodPut, "/api/v2/comments/"+id+"/decision", body)
	if code, _ := testserver.RefusalOf(t, answer); answer.Code != http.StatusForbidden || code != "ACTOR_SESSION_MISMATCH" {
		t.Errorf("a session that names another: %d %s, want 403 ACTOR_SESSION_MISMATCH", answer.Code, answer.Body)
	}
	if after := held(id); after != before {
		t.Errorf("the refused decision moved the suggestion from %q to %q", before, after)
	}
}
