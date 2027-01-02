//go:build testhooks

package access_test

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

type mePair struct {
	Name      string          `json:"name"`
	OldStatus int             `json:"old_status"`
	Old       json.RawMessage `json:"old"`
	NewStatus int             `json:"new_status"`
	New       json.RawMessage `json:"new"`
}

func TestScratchMePairs(t *testing.T) {
	var pairs []mePair
	ask := func(name string, get func(path string) *httptest.ResponseRecorder) {
		t.Helper()
		old, next := get("/api/v1/whoami"), get("/api/v2/me")
		pairs = append(pairs, mePair{name, old.Code, old.Body.Bytes(), next.Code, next.Body.Bytes()})
	}

	database := storetest.Open(t)
	if err := testserver.WriteCredentialClassRows(t.Context(), database); err != nil {
		t.Fatal(err)
	}
	issuer := apitest.NewServiceTokenIssuer(t)
	classes := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
		Store: database, Oidc: issuer.Verifier(t),
		Identity: identity.CookieIdentity{SigningKey: apitest.TestSigningKey, Sessions: peoplestore.NewPgSessionStore(database.Pool)},
	}, apitest.ServeDelegationForTest)
	cut := asof.CutAt(apitest.DatabaseClock(t, database).Add(-time.Hour))
	for _, class := range testserver.CredentialClasses(t, issuer, cut, classes) {
		ask("class "+class.Name, func(path string) *httptest.ResponseRecorder {
			return classes.Serve(class.Request(t, http.MethodGet, path, nil))
		})
	}

	rig := testserver.NewBrokerTokenRig(t)
	testserver.SeedProject(t, rig, apitest.BrokerTestProject, "Broker")
	testserver.SeedMember(t, rig.Database, rig.Deps, "ada@example.com", "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, "limited@example.com", "restricted", apitest.BrokerTestProject)
	for _, person := range []string{apitest.BrokerTestPerson, "Ada@Example.com", "limited@example.com"} {
		ask("person "+person, func(path string) *httptest.ResponseRecorder {
			return rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, path, nil, "", ""), person))
		})
	}
	minted := rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPost, "/api/v2/me/agent-tokens",
		map[string]any{"name": "held", "scopes": []string{model.ScopePerson}, "projects": []string{apitest.BrokerTestProject}}, "", ""), "ada@example.com"))
	if minted.Code != http.StatusCreated {
		t.Fatalf("mint: %d %s", minted.Code, minted.Body)
	}
	for name, token := range map[string]string{
		"personal token held to one project": apitest.DecodeBody[apitest.AgentTokenResponse](t, minted).Token,
		"personal token without a scope":     testserver.PersonalTokenOwnedBy(t, rig.Database, "ada@example.com"),
		"personal token person settings":     testserver.PersonalTokenOwnedBy(t, rig.Database, "Ada@Example.com", model.ScopePerson, model.ScopeSettings),
		"personal token limited member":      testserver.PersonalTokenOwnedBy(t, rig.Database, "limited@example.com", model.ScopePerson),
	} {
		ask(name, func(path string) *httptest.ResponseRecorder {
			return apitest.AgentRequest(t, rig.Handler, http.MethodGet, path, nil, token)
		})
	}

	caller := testserver.NewBrokerCaller(t)
	at := "2026-11-18T09:30:00.123456Z"
	with := func(answer ciphertoken.Introspection, change func(*ciphertoken.Introspection)) ciphertoken.Introspection {
		change(&answer)
		return answer
	}
	listed := []string{apitest.BrokerTestProject}
	for name, answer := range map[string]ciphertoken.Introspection{
		"broker owner, named project":  apitest.LiveNamedToken(caller.Jkt),
		"broker owner in mixed case":   with(apitest.LiveNamedToken(caller.Jkt), func(a *ciphertoken.Introspection) { a.Person = "Ada@Example.com" }),
		"broker owner, every project":  apitest.PersonScopedTokenAnswer(caller.Jkt),
		"broker owner, limited member": with(apitest.PersonScopedTokenAnswer(caller.Jkt), func(a *ciphertoken.Introspection) { a.Person = "limited@example.com" }),
		"broker no owner, a machine":   apitest.ServiceOnlyToken(caller.Jkt),
		"broker no owner, an account":  apitest.PersonlessAccountToken(caller.Jkt),
		"daemon":                       testserver.LiveDaemonToken(caller.Jkt),
		"job, named project":           apitest.LiveJobNamedToken(caller.Jkt),
		"job, every public project":    apitest.LiveJobPublicToken(caller.Jkt),
		"job, one public project":      apitest.LiveJobPublicToken(caller.Jkt, apitest.BrokerTestProject),
		"job's service, narrowed to reading, with a cut": with(apitest.LiveJobNamedToken(caller.Jkt), func(a *ciphertoken.Introspection) {
			a.Scope, a.ProjectScope, a.Projects, a.AsOf = cipheroauth.ScopeRead, "read-named", nil, at
		}),
		"job's service, a read entry, with a cut": with(apitest.ReadOnlyToken(caller.Jkt), func(a *ciphertoken.Introspection) {
			a.Service, a.ProjectScope, a.AsOf = apitest.BrokerTestJob, "read-none", at
		}),
		"read entry with a cut":      with(apitest.ReadOnlyToken(caller.Jkt), func(a *ciphertoken.Introspection) { a.ProjectScope, a.AsOf = "read-none", at }),
		"job's own token with a cut": with(apitest.LiveJobNamedToken(caller.Jkt), func(a *ciphertoken.Introspection) { a.AsOf = at }),
		"read-only, no owner":        apitest.ReadOnlyToken(caller.Jkt),
		"owner, one project, narrowed to reading, with a cut": with(apitest.LiveNamedToken(caller.Jkt), func(a *ciphertoken.Introspection) {
			a.Scope, a.ProjectScope, a.AsOf = cipheroauth.ScopeRead, "read-named", at
		}),
		"owner, every project, narrowed to reading, with a cut": with(apitest.PersonScopedTokenAnswer(caller.Jkt), func(a *ciphertoken.Introspection) {
			a.Scope, a.ProjectScope, a.AsOf = cipheroauth.ScopeRead, "read-person", at
		}),
		"deploys only":            apitest.DeploysOnlyToken(caller.Jkt),
		"owner, lost its project": with(apitest.LiveNamedToken(caller.Jkt), func(a *ciphertoken.Introspection) { a.Projects, a.IssuedProjects = []string{}, listed }),
		"job, lost its project":   with(apitest.LiveJobNamedToken(caller.Jkt), func(a *ciphertoken.Introspection) { a.Projects, a.IssuedProjects = []string{}, listed }),
		"owner, narrowed to reading, lost its project": with(apitest.LiveNamedToken(caller.Jkt), func(a *ciphertoken.Introspection) {
			a.Scope, a.ProjectScope, a.Projects, a.IssuedProjects = cipheroauth.ScopeRead, "read-named", []string{}, listed
		}),
	} {
		rig.Broker.Says(name, answer)
		ask(name, func(path string) *httptest.ResponseRecorder {
			return rig.Serve(caller.Presenting(t, http.MethodGet, path, name, nil))
		})
	}

	origins := []string{"https://a.example.test", "https://b.example.test", "https://old.example.test"}
	deps, err := api.NewDeps(testserver.WithDocumentService(t, api.DepsInput{
		Identity: identity.HeaderIdentity{People: apitest.UnrecordedPeople{}}, AgentTokens: apitest.SharedAgentTokens(t, "shared-key"),
		ServerURL: origins[0], ServedOrigins: origins[1:2], FormerOrigins: origins[2:], WhoamiOrigins: origins,
	}))
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	background := api.Register(mux, t.Context(), deps)
	testcleanup.Add(t, background.Wait)
	for _, kind := range []string{"user", "agent"} {
		ask("origins, "+kind, func(path string) *httptest.ResponseRecorder {
			request := httptest.NewRequest(http.MethodGet, origins[0]+path, nil)
			if kind == "user" {
				request.Header.Set("X-Dispatch-User", "alice@example.test")
			} else {
				request.Header.Set("Authorization", "Bearer shared-key")
			}
			response := httptest.NewRecorder()
			mux.ServeHTTP(response, request)
			return response
		})
	}

	encoded, err := json.MarshalIndent(pairs, "", " ")
	if err != nil {
		t.Fatal(err)
	}
	printPairs(t, "me", encoded)
	t.Fatal("red on purpose: the log is kept")
}

func printPairs(t *testing.T, name string, encoded []byte) {
	t.Helper()
	var packed bytes.Buffer
	writer := gzip.NewWriter(&packed)
	if _, err := writer.Write(encoded); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	lines := slices.Collect(slices.Chunk([]byte(base64.StdEncoding.EncodeToString(packed.Bytes())), 160))
	for index, line := range lines {
		fmt.Printf("\nPAIRS %s %d/%d %s\n", name, index+1, len(lines), line)
	}
}
