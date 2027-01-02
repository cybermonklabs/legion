//go:build testhooks

package routes_test

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/legion"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

type layerRefusal struct {
	layer   string
	method  string
	pattern string
	code    string
	never   string
	request func(t *testing.T) *http.Request
}

func TestEachLayersRefusalIsAmongItsOperationsCodes(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	_, document := testserver.ReadOpenAPI(t, core.ApiV2ForTest)
	asPerson := func(request *http.Request) *http.Request {
		request.Header.Set("X-Dispatch-User", "alice")
		return request
	}
	jsonRequest := func(method, target string, body []byte) *http.Request {
		request := httptest.NewRequest(method, target, bytes.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		return request
	}
	brokerToken := func(t *testing.T, says func(jkt string) ciphertoken.Introspection) (*testserver.BrokerCaller, string) {
		t.Helper()
		caller := testserver.NewBrokerCaller(t)
		token := "layer-token-" + uuid.NewString()
		tour.BrokerTokens.Says(token, says(caller.Jkt))
		return caller, token
	}
	unreadable := func(method, target string) *http.Request {
		request := httptest.NewRequest(method, target, iotest.ErrReader(errors.New("the connection broke")))
		request.Header.Set("Content-Type", "application/json")
		return request
	}
	retitle := []byte(`{"title":"Retitled by a layer's test"}`)
	daemonWrite := func(t *testing.T, issue apitest.TourIssue, epoch string) *http.Request {
		t.Helper()
		project := tour.ProjectOf(t, issue)
		caller, token := brokerToken(t, func(jkt string) ciphertoken.Introspection { return testserver.LiveDaemonTokenOf(jkt, project) })
		request := caller.Presenting(t, http.MethodPatch, "/api/v2/issues/"+issue.Key, token, map[string]any{"title": "Retitled"})
		request.Header.Set(contracts.LegionEpochHeader, epoch)
		return request
	}

	for _, refusal := range []layerRefusal{
		{
			layer: "the read-only gate", method: http.MethodPatch, pattern: "/issues/{key}", code: "READ_ONLY_TOKEN",
			request: func(t *testing.T) *http.Request {
				caller, token := brokerToken(t, apitest.ReadOnlyToken)
				return caller.Presenting(t, http.MethodPatch, "/api/v2/issues/"+tour.Issue(t).Key, token, map[string]any{"title": "Retitled"})
			},
		},
		{
			layer: "the limited-token gate, the Legion publisher's credential on a read other than its own", method: http.MethodGet,
			pattern: "/issues/{key}", code: "READ_ONLY_TOKEN",
			request: func(t *testing.T) *http.Request {
				caller, token := brokerToken(t, func(jkt string) ciphertoken.Introspection {
					publisher := apitest.ReadOnlyToken(jkt)
					publisher.Service = "legion-full-suite-publisher"
					return publisher
				})
				return caller.Presenting(t, http.MethodGet, "/api/v2/issues/"+tour.Issue(t).Key, token, nil)
			},
		},
		{
			layer: "the limited-token gate, a results token", method: http.MethodPatch, pattern: "/issues/{key}", code: "RESULTS_ONLY_TOKEN",
			request: func(t *testing.T) *http.Request {
				caller, token := brokerToken(t, func(jkt string) ciphertoken.Introspection {
					return apitest.ResultsOnlyToken(jkt, apitest.ResultsTokenProject)
				})
				return caller.Presenting(t, http.MethodPatch, "/api/v2/issues/"+tour.Issue(t).Key, token, map[string]any{"title": "Retitled"})
			},
		},
		{
			layer: "the identity layer, a bearer that is no token", method: http.MethodGet, pattern: "/asks", code: "UNAUTHORIZED",
			request: func(*testing.T) *http.Request {
				request := httptest.NewRequest(http.MethodGet, "/api/v2/asks", nil)
				request.Header.Set("Authorization", "Bearer not-a-token")
				return request
			},
		},
		{
			layer: "the identity layer, a broker token the broker does not hold", method: http.MethodGet, pattern: "/asks",
			code: "BROKER_TOKEN_NOT_ACTIVE",
			request: func(t *testing.T) *http.Request {
				caller := testserver.NewBrokerCaller(t)
				return caller.Presenting(t, http.MethodGet, "/api/v2/asks", "a-token-nobody-issued-"+uuid.NewString(), nil)
			},
		},
		{
			layer: "the parameter check, a NUL", method: http.MethodGet, pattern: "/asks", code: "NUL_CHARACTER",
			request: func(*testing.T) *http.Request {
				return asPerson(httptest.NewRequest(http.MethodGet, "/api/v2/asks?session=a%00b", nil))
			},
		},
		{
			layer: "the parameter check, a byte that is not UTF-8", method: http.MethodGet, pattern: "/asks", code: "INVALID_UTF8",
			request: func(*testing.T) *http.Request {
				return asPerson(httptest.NewRequest(http.MethodGet, "/api/v2/asks?session=a%FFb", nil))
			},
		},
		{
			layer: "the id-prefix layer", method: http.MethodGet, pattern: "/comments/{id}", code: contracts.IDAmbiguous,
			request: func(t *testing.T) *http.Request {
				issue := tour.Issue(t)
				prefix := fmt.Sprintf("ce%06x", tour.Keys.Add(1))
				for nth := range 2 {
					apitest.SeedExec(t, tour.Database, "a comment sharing a prefix", `
						insert into comments (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, $4)
					`, apitest.ChosenID(prefix, nth+1), issue.Key, apitest.IdPrefixAuthor, fmt.Sprintf("A remark %d.", nth))
				}
				return asPerson(httptest.NewRequest(http.MethodGet, "/api/v2/comments/"+prefix, nil))
			},
		},
		{
			layer: "the login check", method: http.MethodPatch, pattern: "/issues/{key}", code: contracts.DispatchLoginChanged,
			request: func(t *testing.T) *http.Request {
				request := asPerson(jsonRequest(http.MethodPatch, "/api/v2/issues/"+tour.Issue(t).Key, retitle))
				request.Header.Set(contracts.DispatchLoginHeader, "bob")
				return request
			},
		},
		{
			layer: "the run layer, a run that does not exist", method: http.MethodPatch, pattern: "/issues/{key}",
			code: "GOING_REQUEST_NOT_FOUND",
			request: func(t *testing.T) *http.Request {
				request := asPerson(jsonRequest(http.MethodPatch, "/api/v2/issues/"+tour.Issue(t).Key, retitle))
				request.Header.Set(contracts.GoingRunHeader, uuid.NewString())
				return request
			},
		},
		{
			layer: "the sign-in check", method: http.MethodPatch, pattern: "/issues/{key}", code: contracts.DispatchSignInRequired,
			request: func(t *testing.T) *http.Request {
				caller, token := brokerToken(t, apitest.ServiceOnlyToken)
				return caller.Presenting(t, http.MethodPatch, "/api/v2/issues/"+tour.Issue(t).Key, token, map[string]any{"title": "Retitled"})
			},
		},
		{
			layer: "the project check, another project's object", method: http.MethodPatch, pattern: "/issues/{key}", code: "PROJECT_SCOPE",
			request: func(t *testing.T) *http.Request {
				issue := tour.Issue(t)
				apitest.SeedExec(t, tour.Database, "the other project made private", `
					update projects set owner = 'alice', visibility = 'private' where key = $1
				`, tour.ProjectOf(t, issue))
				caller, token := brokerToken(t, apitest.LiveNamedToken)
				return caller.Presenting(t, http.MethodPatch, "/api/v2/issues/"+issue.Key, token, map[string]any{"title": "Retitled"})
			},
		},
		{
			layer: "the project check, a deployment's write", method: http.MethodPost, pattern: "/projects", code: "PROJECT_SCOPE_DEPLOYMENT",
			request: func(t *testing.T) *http.Request {
				caller, token := brokerToken(t, apitest.LiveNamedToken)
				return caller.Presenting(t, http.MethodPost, "/api/v2/projects", token, map[string]any{"key": "LAYER", "name": "Layer"})
			},
		},
		{
			layer: "the scope gate, a token of one project on a deployment's setting", method: http.MethodPut,
			pattern: "/projects/{key}/legion/daemon", code: "OAUTH_SCOPE_REQUIRED", never: "PROJECT_SCOPE_DEPLOYMENT",
			request: func(t *testing.T) *http.Request {
				caller, token := brokerToken(t, apitest.LiveNamedToken)
				return caller.Presenting(t, http.MethodPut, "/api/v2/projects/"+apitest.BrokerTestProject+"/legion/daemon", token,
					map[string]any{"state_url": "http://legion-layer.invalid:13370"})
			},
		},
		{
			layer: "the asks of the agent list, for a session of another credential", method: http.MethodGet, pattern: "/agents",
			code: "ACTOR_SESSION_MISMATCH",
			request: func(t *testing.T) *http.Request {
				caller, token := brokerToken(t, apitest.PersonScopedTokenAnswer)
				return caller.Presenting(t, http.MethodGet, "/api/v2/agents?include=asks&session=session-someone-else", token, nil)
			},
		},
		{
			layer: "the check-in of an issue's change, a value of another kind", method: http.MethodPatch, pattern: "/issues/{key}",
			code: "INVALID_JSON",
			request: func(t *testing.T) *http.Request {
				return asPerson(jsonRequest(http.MethodPatch, "/api/v2/issues/"+tour.Issue(t).Key, []byte(`{"check_in":5}`)))
			},
		},
		{
			layer: "the session check", method: http.MethodPost, pattern: "/agents/{session_id}/artifacts", code: "SESSION_SCOPE",
			request: func(t *testing.T) *http.Request {
				caller, token := brokerToken(t, apitest.LiveNamedToken)
				return caller.Presenting(t, http.MethodPost, "/api/v2/agents/session-someone-else/artifacts", token,
					map[string]any{"name": "notes.txt", "content": "Notes."})
			},
		},
		{
			layer: "the writer check, a bearer that names no session", method: http.MethodPut, pattern: "/issues/{key}/state", code: "ACTOR_KIND",
			request: func(t *testing.T) *http.Request {
				request := jsonRequest(http.MethodPut, "/api/v2/issues/"+tour.Issue(t).Key+"/state", []byte(`{"state":"backlog"}`))
				request.Header.Set("Authorization", "Bearer agent-token")
				return request
			},
		},
		{
			layer: "the writer check, a session's token that names another", method: http.MethodPut, pattern: "/issues/{key}/state",
			code: "ACTOR_SESSION_MISMATCH",
			request: func(t *testing.T) *http.Request {
				caller, token := brokerToken(t, apitest.PersonScopedTokenAnswer)
				return caller.Presenting(t, http.MethodPut, "/api/v2/issues/"+tour.Issue(t).Key+"/state", token, map[string]any{
					"state": "backlog", "actor": map[string]string{"kind": "session", "id": "session-someone-else"},
				})
			},
		},
		{
			layer: "the Legion fence's first check, an epoch below the fence", method: http.MethodPatch, pattern: "/issues/{key}",
			code: contracts.StaleEpochCode,
			request: func(t *testing.T) *http.Request {
				issue := tour.Issue(t)
				project := tour.ProjectOf(t, issue)
				if _, err := legion.RaiseFence(t.Context(), tour.Database.Pool, project, 2, core.LegionDaemonSessionPrefixForTest+project, legion.RaiseHooks{}); err != nil {
					t.Fatalf("raise %s's fence to 2: %v", project, err)
				}
				return daemonWrite(t, issue, project+"/1")
			},
		},
		{
			layer: "the Legion fence's first check, an epoch above the fence", method: http.MethodPatch, pattern: "/issues/{key}",
			code: contracts.EpochNotRaisedCode,
			request: func(t *testing.T) *http.Request {
				issue := tour.Issue(t)
				return daemonWrite(t, issue, tour.ProjectOf(t, issue)+"/1")
			},
		},
		{
			layer: "the Legion fence's first check, a Legion-Epoch that does not parse", method: http.MethodPatch, pattern: "/issues/{key}",
			code: apicode.EpochInput.Name(),
			request: func(t *testing.T) *http.Request {
				return daemonWrite(t, tour.Issue(t), "x")
			},
		},
		{
			layer: "the raise's check of its caller", method: http.MethodPut, pattern: "/projects/{key}/legion/fence",
			code: apicode.FenceWriter.Name(),
			request: func(t *testing.T) *http.Request {
				return asPerson(jsonRequest(http.MethodPut, "/api/v2/projects/"+tour.Project(t)+"/legion/fence", []byte(`{"epoch":1}`)))
			},
		},
		{
			layer: "the raise's check of its body", method: http.MethodPut, pattern: "/projects/{key}/legion/fence",
			code: apicode.FenceInput.Name(),
			request: func(t *testing.T) *http.Request {
				project := tour.Project(t)
				caller, token := brokerToken(t, func(jkt string) ciphertoken.Introspection { return testserver.LiveDaemonTokenOf(jkt, project) })
				return caller.Presenting(t, http.MethodPut, "/api/v2/projects/"+project+"/legion/fence", token, map[string]any{"epoch": 0})
			},
		},
		{
			layer: "the as_of gate of a row that no query decoder reads", method: http.MethodGet, pattern: "/settings/delivery",
			code: apicode.AsOfNotServed.Name(),
			request: func(*testing.T) *http.Request {
				return asPerson(httptest.NewRequest(http.MethodGet, "/api/v2/settings/delivery?as_of=2026-01-01T00:00:00Z", nil))
			},
		},
		{
			layer: "the JSON body layer", method: http.MethodPatch, pattern: "/issues/{key}", code: "REQUEST_BODY_UNREADABLE",
			request: func(t *testing.T) *http.Request {
				return asPerson(unreadable(http.MethodPatch, "/api/v2/issues/"+tour.Issue(t).Key))
			},
		},
		{
			layer: "the drain, a body past the bound of a write that reads none", method: http.MethodDelete,
			pattern: "/artifacts/{id}/subscribers/{session_id}", code: "REQUEST_TOO_LARGE",
			request: func(*testing.T) *http.Request {
				return asPerson(jsonRequest(http.MethodDelete, "/api/v2/artifacts/"+uuid.NewString()+"/subscribers/session-layer",
					bytes.Repeat([]byte(" "), 3<<20)))
			},
		},
		{
			layer: "the upload layer, a multipart body it cannot read", method: http.MethodPost, pattern: "/issues/{key}/artifacts",
			code: "INVALID_BODY",
			request: func(t *testing.T) *http.Request {
				request := asPerson(httptest.NewRequest(http.MethodPost, "/api/v2/issues/"+tour.Issue(t).Key+"/artifacts", strings.NewReader("no parts")))
				request.Header.Set("Content-Type", "multipart/form-data")
				return request
			},
		},
		{
			layer: "the upload layer, a body neither multipart nor JSON", method: http.MethodPost, pattern: "/issues/{key}/artifacts",
			code: "JSON_CONTENT_TYPE",
			request: func(t *testing.T) *http.Request {
				request := asPerson(httptest.NewRequest(http.MethodPost, "/api/v2/issues/"+tour.Issue(t).Key+"/artifacts", strings.NewReader("notes")))
				request.Header.Set("Content-Type", "text/plain")
				return request
			},
		},
		{
			layer: "the keyed layer", method: http.MethodPost, pattern: "/issues/{key}/artifacts", code: "REQUEST_BODY_UNREADABLE",
			request: func(t *testing.T) *http.Request {
				request := asPerson(unreadable(http.MethodPost, "/api/v2/issues/"+tour.Issue(t).Key+"/artifacts"))
				request.Header.Set(contracts.IdempotencyKeyHeader, "layer-key-"+uuid.NewString())
				return request
			},
		},
		{
			layer: "the closed-issue check of an upload", method: http.MethodPost, pattern: "/issues/{key}/artifacts", code: "ISSUE_CLOSED",
			request: func(t *testing.T) *http.Request {
				issue := tour.Issue(t)
				if closed := apitest.DispatchRequest(t, tour.Handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"status": "done"}, "alice"); closed.Code != http.StatusOK {
					t.Fatalf("close %s: %d %s", issue.Key, closed.Code, closed.Body.String())
				}
				return asPerson(jsonRequest(http.MethodPost, "/api/v2/issues/"+issue.Key+"/artifacts", []byte(`{"name":"late.md","content":"# Late"}`)))
			},
		},
	} {
		t.Run(refusal.layer, func(t *testing.T) {
			operation, documented := document.Paths["/api/v2"+refusal.pattern][strings.ToLower(refusal.method)]
			if !documented {
				t.Fatalf("the /api/v2 document has no operation %s /api/v2%s", refusal.method, refusal.pattern)
			}
			response := httptest.NewRecorder()
			tour.Handler.ServeHTTP(response, refusal.request(t))
			code, text := testserver.RefusalOf(t, response)
			if code != refusal.code {
				t.Fatalf("%s %s answered %d %s %q, want the layer's %s", refusal.method, refusal.pattern, response.Code, code, text, refusal.code)
			}
			want := "application/json"
			if testserver.RefusesInProblems(apptest.ReadOnlyTable(), refusal.method, "/api/v2"+refusal.pattern) {
				want = apirefusal.ProblemContentType
			}
			if media := response.Header().Get("Content-Type"); media != want {
				t.Errorf("%s /api/v2%s answers %s as %q, want %s, its route's form", refusal.method, refusal.pattern, code, media, want)
			}
			if _, listed := operation.RefusalCodes[code]; !listed {
				t.Errorf("%s /api/v2%s answers %s, which its x-refusal-codes does not list", refusal.method, refusal.pattern, code)
			}
			if _, listed := operation.RefusalCodes[refusal.never]; listed {
				t.Errorf("%s /api/v2%s lists %s, which %s refuses first", refusal.method, refusal.pattern, refusal.never, refusal.layer)
			}
		})
	}
}

// Each write of the /api/v2 document lists PROJECT_SCOPE_DEPLOYMENT where a recorded caller gets it
// (testdata/caller_answers) and nowhere else. PATCH /projects/{key} names it in its own row, for the
// members of its body that belong to the deployment, which no recorded request sends.
func TestTheDeploymentsWritesListTheProjectCheckWhereACallerMeetsIt(t *testing.T) {
	t.Parallel()
	code := apicode.ProjectScopeDeployment.Name()
	_, document := testserver.ReadOpenAPI(t, core.ApiV2ForTest)
	answered := map[string]string{"PATCH /api/v2/projects/{key}": "a body with a member of the deployment"}
	for _, fragment := range readCallerAnswers(t) {
		for _, mount := range fragment.Mounts {
			for caller, answer := range mount.Answers {
				if strings.Contains(answer, code) {
					answered[mount.Method+" "+mount.Pattern] = caller
				}
			}
		}
	}
	listing := 0
	for pattern, operations := range document.Paths {
		for method, operation := range operations {
			if operation.TestHook {
				continue
			}
			route := strings.ToUpper(method) + " " + pattern
			_, listed := operation.RefusalCodes[code]
			caller, meets := answered[route]
			if listed {
				listing++
			}
			if listed != meets {
				t.Errorf("%s lists %s: %t, and a recorded caller meets it: %t (%s)", route, code, listed, meets, caller)
			}
		}
	}
	if listing < 2 {
		t.Fatalf("%d operations list %s, want the writes that a project's credential meets it on", listing, code)
	}
}
