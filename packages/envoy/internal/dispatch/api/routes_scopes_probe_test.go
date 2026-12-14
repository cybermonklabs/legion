package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// These are the independently specified writing scopes, not model.Scopes minus a word. In
// particular, read would change the credential's class, and stored person would restore a
// deliberately missing resource through the expansion trigger.
func scopeProbeWords() []string {
	return []string{"inbox", "asks", "messages", "people", "subscribers", "documents", "comments", "credentials", "claims", "results", "approve", "p0"}
}

func otherScopeProbeWords(missing string) []string {
	return slices.DeleteFunc(scopeProbeWords(), func(scope string) bool { return scope == missing })
}

type scopedProbe struct {
	request tourRequest
	status  int
	result  func(*testing.T, *httptest.ResponseRecorder)
}

func probeStatus(t *testing.T, response *httptest.ResponseRecorder, status int) {
	t.Helper()
	if status < 200 || status >= 300 || response.Code != status {
		t.Fatalf("answered %d %s, want successful status %d", response.Code, response.Body.String(), status)
	}
	if status == http.StatusNoContent {
		if response.Body.Len() != 0 {
			t.Fatalf("204 carries a body: %s", response.Body.String())
		}
		return
	}
	if !json.Valid(response.Body.Bytes()) {
		t.Fatalf("successful answer is not JSON: %s", response.Body.String())
	}
}

func probeContains(values ...string) func(*testing.T, *httptest.ResponseRecorder) {
	return func(t *testing.T, response *httptest.ResponseRecorder) {
		t.Helper()
		for _, value := range values {
			if !strings.Contains(response.Body.String(), value) {
				t.Errorf("answer %s does not contain the fixture's %q", response.Body.String(), value)
			}
		}
	}
}

func newScopeRouteTour(t *testing.T) (*routeTour, string) {
	t.Helper()
	tour := newRouteTour(t)
	installScopeBrokerState(t, tour)
	issuer := newServiceTokenIssuer(t)
	// credentialOf and serviceTokenActor read this dependency at request time. Set it before
	// any probe and leave it immutable, while reusing the tour's existing composed fixtures.
	tour.served.deps.OIDC = issuer.verifier(t)
	service := issuer.mint(t, serviceTokenAudience)
	issue := tour.issue(t)
	control := agentRequest(t, tour.handler, http.MethodGet, "/api/v1/issues/"+issue.Key, nil, service)
	probeStatus(t, control, http.StatusOK)
	probeContains(issue.Key)(t, control)
	return tour, service
}

func scopeBrokerCalls(tour *routeTour) map[string]int {
	tour.secrets.mu.Lock()
	defer tour.secrets.mu.Unlock()
	return maps.Clone(tour.secrets.calls)
}

func scopeDomainFingerprint(t *testing.T, tour *routeTour) map[string]string {
	t.Helper()
	fingerprint := databaseFingerprint(t, tour.database)
	for _, table := range []string{"agent_tokens", "agent_read_tokens"} {
		var digest string
		if err := tour.database.Pool.QueryRow(t.Context(), `select count(*) || ':' ||
			coalesce(md5(string_agg((to_jsonb(t) - 'last_used_at')::text, ',' order by (to_jsonb(t) - 'last_used_at')::text)), '')
			from `+table+` t`).Scan(&digest); err != nil {
			t.Fatal(err)
		}
		fingerprint[table] = digest
	}
	return fingerprint
}

// A refused request must leave both Dispatch's records and every downstream fixture alone.
// Token authentication may update last_used_at, but not the token's scopes or revocation.
func scopeRefusalSnapshot(t *testing.T, tour *routeTour) (map[string]string, map[string]int, int, int) {
	t.Helper()
	awaitBackgroundWrites(t, tour.served)
	return scopeDomainFingerprint(t, tour), scopeBrokerCalls(tour), len(tour.listener.unsubscribeCalls()), len(tour.rewriteModel.Requests())
}

func scopeRefusalUnchanged(t *testing.T, tour *routeTour, before map[string]string, broker map[string]int, unsubscribes, modelCalls int) {
	t.Helper()
	awaitBackgroundWrites(t, tour.served)
	assertUnchanged(t, "a refused scope probe", before, scopeDomainFingerprint(t, tour))
	if !maps.Equal(broker, scopeBrokerCalls(tour)) {
		t.Error("a refused scope probe called the credential broker")
	}
	if len(tour.listener.unsubscribeCalls()) != unsubscribes || len(tour.rewriteModel.Requests()) != modelCalls {
		t.Error("a refused scope probe reached the listener or model")
	}
}

func testScopedRouteAdmission(t *testing.T) {
	t.Helper()
	tour, service := newScopeRouteTour(t)
	routes := map[string]apiRoute{}
	for _, route := range tour.served.routes() {
		routes[route.Method+" "+route.Pattern] = route
	}
	policy, steps := scopedRouteExpectations(), tourSteps()
	for _, name := range slices.Sorted(maps.Keys(policy)) {
		scope := policy[name]
		t.Run(name, func(t *testing.T) {
			route, mounted := routes[name]
			if !mounted {
				t.Fatalf("the scoped route %s is not mounted with test hooks enabled", name)
			}
			if strings.HasSuffix(route.Pattern, "/stream/history") {
				testScopeHistoryAdmission(t, route, tour.served.deps.OIDC, service)
				return
			}
			holder := personalTokenHolding(t, tour.database, scope)
			complement := personalTokenHolding(t, tour.database, otherScopeProbeWords(scope)...)
			for _, caller := range []struct{ name, token string }{
				{"every-other-scope", complement}, {"shared", "agent-token"}, {"verified-service-account", service},
			} {
				t.Run(caller.name, func(t *testing.T) {
					fixture := scopeRouteFixture(t, tour, steps, route)
					fixture.request.As = tourBearer(caller.token)
					before, broker, unsubscribes, modelCalls := scopeRefusalSnapshot(t, tour)
					assertScopeRefused(t, caller.name, tour.send(t, route, fixture.request, ""), scope)
					scopeRefusalUnchanged(t, tour, before, broker, unsubscribes, modelCalls)
				})
			}
			for _, caller := range []struct {
				name string
				as   tourCaller
			}{
				{"one-scope", tourBearer(holder)}, {"browser", tourPerson("alice")},
				{"all-writing-scopes-and-p0", tourBearer(personalTokenHolding(t, tour.database, scopeProbeWords()...))},
			} {
				t.Run(caller.name, func(t *testing.T) {
					fixture := scopeRouteFixture(t, tour, steps, route)
					fixture.request.As = caller.as
					response := tour.send(t, route, fixture.request, "")
					probeStatus(t, response, fixture.status)
					fixture.result(t, response)
				})
			}
			t.Run("anonymous", func(t *testing.T) {
				fixture := scopeRouteFixture(t, tour, steps, route)
				fixture.request.As = tourCaller{}
				before, broker, unsubscribes, modelCalls := scopeRefusalSnapshot(t, tour)
				if response := tour.send(t, route, fixture.request, ""); response.Code != http.StatusUnauthorized {
					t.Fatalf("anonymous scoped request: %d %s, want 401", response.Code, response.Body.String())
				}
				scopeRefusalUnchanged(t, tour, before, broker, unsubscribes, modelCalls)
			})
		})
	}
}

// Reuse the route tour's real domain setup and successful status. Only v1 wire differences and
// cases whose legacy token/broker fixtures cannot prove the new policy are supplied here.
func scopeTourFixture(t *testing.T, tour *routeTour, steps []tourStep, method, pattern string) scopedProbe {
	t.Helper()
	for _, step := range steps {
		if step.Method == method && step.Pattern == pattern && step.Name == "" {
			request := step.Setup(t, tour)
			var result func(*testing.T, *httptest.ResponseRecorder)
			switch method + " " + pattern {
			case "DELETE /artifacts/{id}":
				result = func(t *testing.T, _ *httptest.ResponseRecorder) {
					var exists bool
					if err := tour.database.Pool.QueryRow(t.Context(), `select exists (select from artifacts where id = $1)`, request.Path["id"]).Scan(&exists); err != nil || exists {
						t.Fatalf("the admitted deletion left its artifact: exists=%v, error=%v", exists, err)
					}
				}
			case "POST /artifacts/{id}/rebuilds":
				result = probeContains(`"source_version":1`)
			case "POST /artifacts/{id}/reviews":
				result = probeContains(`"state":"approved"`)
			case "GET /agents/{session_id}/artifacts":
				result = probeContains("tour-report.txt")
			case "GET /agents/{session_id}/messages":
				result = probeContains("Where does the tour go next?")
			case "POST /agents/{session_id}/messages":
				result = probeContains(request.Body.(map[string]any)["body"].(string))
			case "GET /broadcasts":
				result = probeContains("The tour is passing through.")
			case "POST /broadcasts":
				result = probeContains(request.Body.(map[string]any)["body"].(string))
			case "GET /broadcasts/{id}":
				result = probeContains(request.Path["id"], "The tour is passing through.")
			case "POST /agents/{session_id}/interrupts":
				result = probeContains(`"outcome":"nothing_to_stop"`)
			case "POST /asks/{id}/rewrites":
				result = func(t *testing.T, response *httptest.ResponseRecorder) {
					answer := decodeBody[askRewriteAnswer](t, response)
					if answer.AskID != request.Path["id"] || !answer.Started || answer.Rewrite.State != model.RewriteRewriting {
						t.Fatalf("accepted Rewrite = %+v", answer)
					}
					var recorded bool
					if err := tour.database.Pool.QueryRow(t.Context(), `select exists (select from ask_rewrites where ask_id = $1)`, answer.AskID).Scan(&recorded); err != nil || !recorded {
						t.Fatalf("accepted Rewrite has no real run: %v", err)
					}
				}
			case "POST /definitions", "GET /definitions/{id}":
				result = func(t *testing.T, response *httptest.ResponseRecorder) {
					answer := decodeBody[definitionRead](t, response)
					if answer.ID == "" || answer.Person != "alice" || (method == http.MethodGet && answer.ID != request.Path["id"]) {
						t.Fatalf("definition = %+v", answer)
					}
					var exists bool
					if err := tour.database.Pool.QueryRow(t.Context(), `select exists (select from definitions where id = $1 and person = 'alice')`, answer.ID).Scan(&exists); err != nil || !exists {
						t.Fatalf("definition has no matching stored record: %v", err)
					}
					probeContains("tour")(t, response)
				}
			case "GET /me/definitions":
				var id string
				if err := tour.database.Pool.QueryRow(t.Context(), `select id::text from definitions where person = 'alice' order by created_at desc, id desc limit 1`).Scan(&id); err != nil {
					t.Fatal(err)
				}
				result = probeContains(id, "tour")
			default:
				t.Fatalf("the admission fixture for %s %s has no result assertion", method, pattern)
			}
			return scopedProbe{request: request, status: step.Status, result: result}
		}
	}
	t.Fatalf("no existing successful route-tour fixture for %s %s", method, pattern)
	return scopedProbe{}
}

func scopeRouteFixture(t *testing.T, tour *routeTour, steps []tourStep, route apiRoute) scopedProbe {
	t.Helper()
	name := route.Method + " " + route.Pattern
	pattern := strings.TrimPrefix(strings.TrimPrefix(route.Pattern, "/api/v1"), "/api/v2")
	request := tourRequest{}
	status := http.StatusOK
	var result func(*testing.T, *httptest.ResponseRecorder)
	switch name {
	case "GET /api/v2/me/marks":
		key := tour.pinIssue(t)
		request.Query = url.Values{"kind": {"issue"}, "id": {key}}
		result = probeContains(key, `"pinned":true`)
	case "PATCH /api/v2/me/marks", "GET /api/v2/me/marks/{kind}/{id}", "PATCH /api/v2/me/marks/{kind}/{id}":
		key := tour.issue(t).Key
		request.Path = map[string]string{"kind": "issue", "id": key}
		request.Body = map[string]any{"pinned": true}
		if route.Pattern == "/api/v2/me/marks" {
			request.Body = map[string]any{"items": []map[string]any{{"kind": "issue", "id": key, "pinned": true}}}
		}
		if route.Method == http.MethodGet {
			probeStatus(t, dispatchRequest(t, tour.handler, http.MethodPut, "/api/v1/me/issues/"+key+"/state", map[string]any{"pinned": true}, "alice"), http.StatusOK)
			request.Body = nil
		}
		result = probeContains(`"pinned":true`)
		if route.Pattern == "/api/v2/me/marks" {
			// The bulk write answers only its count; the mark it wrote is read back.
			result = func(t *testing.T, response *httptest.ResponseRecorder) {
				probeContains(`"updated":1`)(t, response)
				read := dispatchRequest(t, tour.handler, http.MethodGet, "/api/v2/me/marks/issue/"+key, nil, "alice")
				probeStatus(t, read, http.StatusOK)
				probeContains(`"pinned":true`)(t, read)
			}
		}
	case "POST /api/v1/agents/{session_id}/stream/_test/publish", "POST /api/v2/_test/agents/{session_id}/stream/publish":
		request.Path = map[string]string{"session_id": plannerSessionID}
		request.Query = url.Values{"as": {"replay"}}
		request.Body = map[string]any{"v": 1}
		result = func(t *testing.T, _ *httptest.ResponseRecorder) {
			frame, err := tour.agentStream.Replay(t.Context(), plannerSessionID)
			if err != nil || string(frame) != `{"v":1}` {
				t.Fatalf("published replay = %s, %v, want the sent frame", frame, err)
			}
		}
	case "POST /api/v1/me/agent-tokens", "POST /api/v2/me/agent-tokens":
		request.Body = map[string]any{"name": "scoped admission", "scopes": []string{}}
		status = http.StatusCreated
		result = func(t *testing.T, response *httptest.ResponseRecorder) {
			probeContains(`"name":"scoped admission"`, `dsp_`)(t, response)
			requireNoAnsweredScopes(t, response)
		}
	case "PATCH /api/v1/me/agent-tokens/{id}", "PATCH /api/v2/me/agent-tokens/{id}",
		"DELETE /api/v1/me/agent-tokens/{id}", "DELETE /api/v2/me/agent-tokens/{id}":
		request.Path = map[string]string{"id": scopeTokenTarget(t, tour)}
		if route.Method == http.MethodPatch {
			request.Body = map[string]any{"scopes": []string{}}
		}
		if route.Method == http.MethodDelete {
			status = http.StatusNoContent
		}
		id := request.Path["id"]
		result = func(t *testing.T, response *httptest.ResponseRecorder) {
			var revoked bool
			var scopes []string
			if err := tour.database.Pool.QueryRow(t.Context(), `select revoked_at is not null, scopes from agent_tokens where id = $1`, id).Scan(&revoked, &scopes); err != nil {
				t.Fatal(err)
			}
			if revoked != (route.Method == http.MethodDelete) || len(scopes) != 0 {
				t.Fatalf("token after %s: revoked=%v scopes=%v", route.Method, revoked, scopes)
			}
			if route.Method == http.MethodPatch {
				probeContains(id)(t, response)
				requireNoAnsweredScopes(t, response)
			}
		}
	case "GET /api/v1/me/agent-tokens", "GET /api/v2/me/agent-tokens":
		id := scopeTokenTarget(t, tour)
		result = probeContains(id)
	case "GET /api/v1/credential-requests", "GET /api/v2/credential-requests",
		"GET /api/v1/credential-grants", "GET /api/v2/credential-grants",
		"GET /api/v1/machine-logins", "GET /api/v2/machine-logins",
		"GET /api/v1/signins", "GET /api/v2/me/signins",
		"GET /api/v1/credentials/capabilities", "GET /api/v2/settings/credential-broker":
		return scopeCredentialListFixture(t, tour, name)
	case "POST /api/v1/credential-requests/{id}/approve", "POST /api/v1/credential-requests/{id}/deny", "POST /api/v1/credential-requests/{id}/dismiss":
		state := map[string]string{"approve": "approved", "deny": "denied", "dismiss": "dismissed"}[pattern[strings.LastIndex(pattern, "/")+1:]]
		return scopeCredentialDecisionFixture(t, tour, state)
	case "POST /api/v1/credential-requests/machine-lookup", "POST /api/v2/machine-login-lookups":
		record := "scope-record-" + uuid.NewString()
		tour.secrets.answer(http.MethodPost, "/v1/machine-logins/lookup", http.StatusOK, tourLoginRecord(record, "pending"))
		request.Body = map[string]any{"code": "ABCD-1234"}
		result = probeContains(record, `"state":"pending"`)
	case "POST /api/v1/credential-grants/{id}/revoke", "DELETE /api/v2/credential-grants/{id}",
		"POST /api/v1/machine-logins/{id}/revoke", "DELETE /api/v2/machine-logins/{id}",
		"POST /api/v1/signins/{id}/revoke", "DELETE /api/v2/me/signins/{id}":
		return scopeCredentialRevokeFixture(t, tour, route)
	case "POST /api/v1/artifacts/{id}/rebuild":
		request.Path = map[string]string{"id": tour.unloadableDocument(t)}
		request.Body = map[string]any{}
		result = probeContains(`"source_version":1`)
	case "POST /api/v1/artifacts/{id}/versions/{number}/reviews":
		issue := tour.issue(t)
		request.Path = map[string]string{"id": issue.Document, "number": strconv.Itoa(tour.latestVersion(t, issue.Document))}
		request.Body = map[string]any{"state": "approved"}
		status = http.StatusCreated
		result = probeContains(`"state":"approved"`)
	case "POST /api/v1/artifacts/{id}/blocks/{block_id}/keep", "PUT /api/v2/issues/{key}/decisions/{block_id}/state":
		issue := tour.issue(t)
		document := sessionRequest(t, tour.handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
			"name": "choices.md", "actor": sessionActor(), "content": ":::decision{#scope-keep}\nKeep this decision.\n:::\n",
		})
		probeStatus(t, document, http.StatusCreated)
		id := decodeBody[artifactUploadResponse](t, document).Artifact.ID
		awaitSettled(t, tour.database, id)
		decision := decisionAtBlock(t, readIssueDecisions(t, tour.handler, issue.Key), "scope-keep")
		if decision.Kept != nil || !decision.WaitingReview {
			t.Fatal("Keep fixture is not awaiting its first review")
		}
		request.Path = map[string]string{"id": id, "key": issue.Key, "block_id": decision.BlockID}
		request.Body = map[string]any{"state": "kept", "text_sha256": decision.TextSHA256}
		result = func(t *testing.T, response *httptest.ResponseRecorder) {
			keep := decodeBody[model.DecisionKeep](t, response)
			after := decisionAtBlock(t, readIssueDecisions(t, tour.handler, issue.Key), decision.BlockID)
			if keep.BlockID != decision.BlockID || keep.KeptBy != "alice" || after.Kept == nil || after.WaitingReview {
				t.Fatalf("Keep answered %+v, decision after it %+v", keep, after)
			}
		}
	case "POST /api/v1/asks/{id}/answer", "POST /api/v1/asks/{id}/decline", "PUT /api/v1/asks/{id}/asked-of":
		id := tour.ask(t, tour.issue(t))
		request.Path = map[string]string{"id": id}
		switch route.Method + " " + pattern {
		case "POST /asks/{id}/answer":
			request.Body = map[string]any{"text": "The scoped answer.", "expected_edited_at": nil}
			result = func(t *testing.T, _ *httptest.ResponseRecorder) {
				ask := readBlockAsk(t, tour.handler, id)
				if ask.State != "answered" || ask.Answer == nil || ask.Answer.Text == nil || *ask.Answer.Text != "The scoped answer." {
					t.Fatalf("answered ask = %+v", ask)
				}
			}
		case "POST /asks/{id}/decline":
			request.Body = map[string]any{"note": "Decide this in the session."}
			result = func(t *testing.T, _ *httptest.ResponseRecorder) {
				if ask := readBlockAsk(t, tour.handler, id); ask.Resolution == nil || ask.Resolution.Kind != "declined" {
					t.Fatalf("declined ask = %+v", ask)
				}
			}
		default:
			request.Body = map[string]any{"asked_of": "bob"}
			result = probeContains(`"asked_of":"bob"`)
		}
	case "GET /api/v1/settings/project-default-assignees":
		key := tour.project(t)
		probeStatus(t, dispatchRequest(t, tour.handler, http.MethodPut, "/api/v1/projects/"+key+"/default-assignee", map[string]any{"assignee": "bob"}, "alice"), http.StatusOK)
		result = probeContains(key, "bob")
	case "PUT /api/v1/projects/{key}/default-assignee":
		request.Path = map[string]string{"key": tour.project(t)}
		request.Body = map[string]any{"assignee": "bob"}
		result = probeContains("bob")
	case "DELETE /api/v1/projects/{key}/proven-sessions":
		key := tour.project(t)
		probeStatus(t, dispatchRequest(t, tour.handler, http.MethodPut, "/api/v1/projects/"+key+"/proven-sessions", nil, "alice"), http.StatusOK)
		request.Path = map[string]string{"key": key}
		result = probeContains(`"proven_sessions":false`)
	case "DELETE /api/v1/projects/{key}/spec-sources/{owner}/{repo}":
		// The spec-source fixture uses the existing App-readable repository fake, not the
		// similarly named architecture-source route of the tour.
		return scopeSpecSourceDeleteFixture(t, tour)
	case "GET /api/v1/people/{login}/nodes", "GET /api/v2/nodes":
		id := tour.comment(t, tour.issue(t))
		request.Path = map[string]string{"login": "alice"}
		if route.Version == apiV2 {
			request.Query = url.Values{"person": {"alice"}}
		}
		result = probeContains(id)
	case "GET /api/v1/inbox":
		issue := tour.issue(t)
		assignIssue(t, tour.handler, issue.Key, "alice")
		id := tour.ask(t, issue)
		request.Query = url.Values{"project": {tour.projectOf(t, issue)}}
		result = probeContains(id)
	case "GET /api/v1/me/answers", "GET /api/v2/me/answers":
		id := tour.ask(t, tour.issue(t))
		probeStatus(t, dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/asks/"+id+"/answer", map[string]any{"text": "An actual answer."}, "alice"), http.StatusOK)
		result = probeContains(id)
	case "GET /api/v1/me/replies", "GET /api/v2/me/threads":
		id := seedUnreadThread(t, tour.handler, "/api/v1/issues/"+tour.issue(t).Key+"/comments", "An actual reply thread.")
		if route.Version == apiV2 {
			request.Query = url.Values{"kind": {"reply"}}
		}
		result = probeContains(id)
	case "GET /api/v1/me/reviews":
		issue := tour.issue(t)
		probeStatus(t, dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/artifacts/"+issue.Document+"/reviews", map[string]any{"state": "approved"}, "alice"), http.StatusCreated)
		result = probeContains(issue.Document)
	case "GET /api/v1/me/state":
		key := tour.pinIssue(t)
		result = probeContains(key, `"pinned":true`)
	case "PUT /api/v1/me/issues/{key}/state":
		key := tour.issue(t).Key
		request.Path = map[string]string{"key": key}
		request.Body = map[string]any{"pinned": true, "last_read_seq": 1}
		result = probeContains(`"pinned":true`, `"last_read_seq":1`)
	case "GET /api/v1/me/agents/state", "PUT /api/v1/me/agents/{session_id}/state":
		cutoff := databaseNow(t, tour.database.Pool).UTC().Add(-time.Minute).Truncate(time.Millisecond).Format(time.RFC3339Nano)
		request.Path = map[string]string{"session_id": tourRecipient}
		request.Body = map[string]any{"cleared_before": cutoff}
		if route.Method == http.MethodGet {
			probeStatus(t, dispatchRequest(t, tour.handler, http.MethodPut, "/api/v1/me/agents/"+tourRecipient+"/state", request.Body, "alice"), http.StatusOK)
			request.Body = nil
		}
		result = probeContains(cutoff)
	case "GET /api/v1/me/documents/{id}/read", "PUT /api/v1/me/documents/{id}/read":
		id := tour.issue(t).Document
		request.Path = map[string]string{"id": id}
		request.Body = map[string]any{"version": 1}
		if route.Method == http.MethodGet {
			probeStatus(t, dispatchRequest(t, tour.handler, http.MethodPut, "/api/v1/me/documents/"+id+"/read", request.Body, "alice"), http.StatusOK)
			request.Body = nil
		}
		result = probeContains(`"version":1`)
	case "PUT /api/v1/me/asks/{id}/snooze", "DELETE /api/v1/me/asks/{id}/snooze":
		id := tour.ask(t, tour.issue(t))
		request.Path = map[string]string{"id": id}
		request.Body = map[string]any{"snoozed_until": time.Now().UTC().Add(time.Hour).Format(time.RFC3339)}
		if route.Method == http.MethodDelete {
			probeStatus(t, dispatchRequest(t, tour.handler, http.MethodPut, "/api/v1/me/asks/"+id+"/snooze", request.Body, "alice"), http.StatusOK)
			status = http.StatusNoContent
		}
		result = func(t *testing.T, _ *httptest.ResponseRecorder) {
			read := dispatchRequest(t, tour.handler, http.MethodGet, "/api/v2/me/marks/ask/"+id, nil, "alice")
			probeStatus(t, read, http.StatusOK)
			mark := decodeBody[markV2](t, read)
			if (mark.SnoozedUntil == nil) != (route.Method == http.MethodDelete) {
				t.Fatalf("snooze after %s = %v", route.Method, mark.SnoozedUntil)
			}
		}
	case "GET /api/v1/me/asks/waiting-count", "GET /api/v2/me/asks/waiting-count",
		"GET /api/v1/projects/{key}/asks/waiting-count", "GET /api/v2/projects/{key}/asks/waiting-count":
		issue := tour.issue(t)
		assignIssue(t, tour.handler, issue.Key, "alice")
		tour.ask(t, issue)
		perProject := strings.HasPrefix(pattern, "/projects/")
		if perProject {
			request.Path = map[string]string{"key": tour.projectOf(t, issue)}
		}
		result = func(t *testing.T, response *httptest.ResponseRecorder) {
			count := decodeBody[asksWaitingCount](t, response).Count
			// Earlier probes leave their asks in other projects, so only the project's count is exact.
			if perProject && count != 1 || count < 1 {
				t.Fatalf("the admitted waiting count = %d, want the ask waiting on alice", count)
			}
		}
	case "GET /api/v1/me/asks/by-session", "GET /api/v2/me/asks/by-session":
		issue := tour.issue(t)
		tour.ask(t, issue)
		result = probeContains(tourSession, issue.Key)
	case "PUT /api/v1/me/threads/{id}/read", "POST /api/v1/me/inbox/read", "POST /api/v1/me/inbox/dismiss",
		"POST /api/v1/me/inbox/read-by-type", "POST /api/v1/me/inbox/dismiss-by-type":
		id := seedUnreadThread(t, tour.handler, "/api/v1/issues/"+tour.issue(t).Key+"/comments", "A thread the admission probe changes.")
		cutoff := databaseNow(t, tour.database.Pool).UTC().Format(time.RFC3339Nano)
		request.Path = map[string]string{"id": id}
		request.Body = map[string]any{"read_through": cutoff}
		switch pattern {
		case "/me/threads/{id}/read":
			status = http.StatusNoContent
			result = func(t *testing.T, _ *httptest.ResponseRecorder) {
				if _, unread := threadMark(t, tour.database, "alice", id); unread {
					t.Fatal("the admitted thread read left its thread unread")
				}
			}
		case "/me/inbox/read":
			result = func(t *testing.T, response *httptest.ResponseRecorder) {
				if markedBy(t, response) < 1 {
					t.Fatal("the admitted mark-all changed no real unread thread")
				}
			}
		case "/me/inbox/dismiss":
			request.Body = dismissBody(t, tour.database, "alice", []string{inboxDismissReplyPrefix + id})
			result = func(t *testing.T, response *httptest.ResponseRecorder) {
				if dismissedBy(t, response) != 1 {
					t.Fatal("the admitted dismissal did not dismiss its real thread")
				}
			}
		case "/me/inbox/read-by-type":
			request.Body = map[string]any{"read_through": cutoff, "type": []string{"comment"}}
			result = func(t *testing.T, response *httptest.ResponseRecorder) {
				if markedBy(t, response) < 1 {
					t.Fatal("the admitted mark-all by type changed no real unread comment thread")
				}
			}
		case "/me/inbox/dismiss-by-type":
			request.Body = map[string]any{"dismiss_through": cutoff, "type": []string{"comment"}}
			result = func(t *testing.T, response *httptest.ResponseRecorder) {
				if dismissedBy(t, response) < 1 {
					t.Fatal("the admitted dismissal by type dismissed no real comment thread")
				}
			}
		}
	default:
		return scopeTourFixture(t, tour, steps, route.Method, pattern)
	}
	return scopedProbe{request: request, status: status, result: result}
}

// requireNoAnsweredScopes holds a token answer to an empty scope set, however the empty list is
// encoded.
func requireNoAnsweredScopes(t *testing.T, response *httptest.ResponseRecorder) {
	t.Helper()
	answer := decodeBody[struct {
		Scopes []string `json:"scopes"`
	}](t, response)
	if len(answer.Scopes) != 0 {
		t.Fatalf("the token answer holds scopes %v, want none", answer.Scopes)
	}
}

// A token being read, changed or revoked is a real stored target too. Seed it directly rather
// than depending on the mint operation whose authority these probes are meant to test.
func scopeTokenTarget(t *testing.T, tour *routeTour) string {
	t.Helper()
	token := personalTokenHolding(t, tour.database)
	hash := sha256.Sum256([]byte(token))
	var id string
	if err := tour.database.Pool.QueryRow(t.Context(), `select id::text from agent_tokens where token_hash = $1`, hash[:]).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func scopeCredentialListFixture(t *testing.T, tour *routeTour, name string) scopedProbe {
	t.Helper()
	id := "scope-broker-" + uuid.NewString()
	var result func(*testing.T, *httptest.ResponseRecorder)
	switch {
	case strings.Contains(name, "/credential-requests"):
		tour.secrets.answer(http.MethodGet, "/v1/pending", http.StatusOK, map[string]any{"pending": []any{map[string]any{
			"record_id": id, "kind": "launcher_credential", "identifiers": []string{"scope-host"}, "session": map[string]any{},
		}}})
		result = probeContains(id)
	case strings.Contains(name, "/credential-grants"):
		tour.secrets.answer(http.MethodGet, "/v1/grants", http.StatusOK, map[string]any{"grants": []any{map[string]any{
			"grant_id": id, "granted": "approval", "names": []string{"SCOPE_SECRET"}, "approver": "alice",
		}}})
		result = probeContains(id)
	case strings.Contains(name, "/machine-logins"):
		tour.secrets.answer(http.MethodGet, "/v1/launcher-credentials", http.StatusOK, wire.LauncherCredentialsResponse{Credentials: tourMachineLogins("alice")})
		result = probeContains("alice")
	case strings.Contains(name, "signins"):
		tour.secrets.answer(http.MethodGet, "/v1/person-signins", http.StatusOK, map[string]any{"signins": []any{map[string]any{
			"signin_id": id, "machine": "scope-host", "thumbprint": "abc", "created_at": "2026-11-01T00:00:00Z", "last_used_at": "2026-11-02T00:00:00Z", "approve": false,
		}}})
		result = probeContains(id)
	default:
		tour.secrets.answer(http.MethodGet, "/.well-known/oauth-authorization-server", http.StatusOK, map[string]any{
			"grant_types_supported": []string{"urn:ietf:params:oauth:grant-type:device_code"}, "scopes_supported": []string{"machine", "dispatch"},
		})
		result = probeContains(`"machine_code_page":true`, `"dispatch_sign_in":true`)
	}
	request := tourRequest{}
	if strings.Contains(name, "/api/v1/credential-requests") || strings.Contains(name, "/api/v1/credential-grants") {
		request.Query = url.Values{"approver": {"me"}}
	}
	return scopedProbe{request: request, status: http.StatusOK, result: result}
}

// The lookup changes only when the explicit decision endpoint is called. Both lookups therefore
// return a real matching record, and the admitted response proves the post-decision state.
func scopeCredentialDecisionFixture(t *testing.T, tour *routeTour, state string) scopedProbe {
	t.Helper()
	id := "scope-record-" + uuid.NewString()
	action := map[string]string{"approved": "approve", "denied": "deny", "dismissed": "dismiss"}[state]
	path := "/v1/credential-requests/" + id + "/" + action
	body := map[string]any{"state": state, "code": "ABCD-1234"}
	tour.secrets.answer(http.MethodPost, "/v1/machine-logins/lookup", http.StatusOK, tourLoginRecord(id, "pending"))
	if state == "dismissed" {
		body = map[string]any{"state": state}
		expired := tourLoginRecord(id, "expired")
		expired.ExpiresAt = time.Now().UTC().Add(-time.Hour)
		expired.RequestedAt = expired.ExpiresAt.Add(-time.Hour)
		tour.secrets.answer(http.MethodPost, "/v1/machine-logins/lookup", http.StatusOK, expired)
		tour.secrets.answer(http.MethodPost, path, http.StatusOK, map[string]any{"record_id": id, "dismissed_by": "alice", "dismissed_at": time.Now().UTC().Format(time.RFC3339Nano)})
	} else {
		tour.secrets.answer(http.MethodPost, path, http.StatusOK, map[string]any{"record_id": id, "state": state, "credential_id": "scope-credential-" + id})
	}
	return scopedProbe{
		request: tourRequest{Path: map[string]string{"id": id}, Body: body}, status: http.StatusOK,
		result: func(t *testing.T, response *httptest.ResponseRecorder) {
			if tour.secrets.callsTo(http.MethodPost, path) == 0 {
				t.Fatal("the admitted decision reached no matching broker record")
			}
			if state == "dismissed" {
				probeContains(id, `"dismissed_by":"alice"`)(t, response)
			} else {
				probeContains(id, `"state":"`+state+`"`)(t, response)
			}
		},
	}
}

func scopeCredentialRevokeFixture(t *testing.T, tour *routeTour, route apiRoute) scopedProbe {
	t.Helper()
	id := "scope-revoke-" + uuid.NewString()
	brokerPath, listPath, member := "/v1/grants/"+id+"/revoke-by-approver", "/v1/grants", "grants"
	status := http.StatusOK
	var record any = map[string]any{"grant_id": id, "approver": "alice", "granted": "approval", "names": []string{"SCOPE_SECRET"}}
	if strings.Contains(route.Pattern, "machine-logins") {
		brokerPath, listPath, member = "/v1/launcher-credentials/"+id+"/revoke-by-approver", "/v1/launcher-credentials", "credentials"
		login := tourMachineLogins("alice")[0]
		login.CredentialID = id
		record = login
	}
	if strings.Contains(route.Pattern, "signins") {
		brokerPath, listPath, member = "/v1/person-signins/"+id+"/revoke", "/v1/person-signins", "signins"
		record = map[string]any{"signin_id": id, "machine": "scope-host", "thumbprint": "abc",
			"created_at": "2026-11-01T00:00:00Z", "last_used_at": "2026-11-02T00:00:00Z", "approve": false}
	} else if route.Version == apiV2 {
		status = http.StatusNoContent
	}
	tour.secrets.answer(http.MethodGet, listPath, http.StatusOK, map[string]any{member: []any{record}})
	tour.secrets.answer(http.MethodPost, brokerPath, http.StatusOK, map[string]any{"state": "revoked", "tokens_ended": 1})
	return scopedProbe{
		request: tourRequest{Path: map[string]string{"id": id}}, status: status,
		result: func(t *testing.T, response *httptest.ResponseRecorder) {
			if tour.secrets.callsTo(http.MethodPost, brokerPath) == 0 {
				t.Fatal("the admitted revoke reached no broker record")
			}
			tour.secrets.mu.Lock()
			listed := tour.secrets.answers[http.MethodGet+" "+listPath].Body
			tour.secrets.mu.Unlock()
			if strings.Contains(listed, id) {
				t.Fatal("the revoked record is still in the broker's fixture list")
			}
			if status != http.StatusNoContent {
				if strings.Contains(route.Pattern, "signins") && route.Version == apiV2 {
					probeContains(`"tokens_ended":1`)(t, response)
				} else {
					probeContains(`"state":"revoked"`)(t, response)
				}
			}
		},
	}
}

func scopeSpecSourceDeleteFixture(t *testing.T, tour *routeTour) scopedProbe {
	t.Helper()
	key, repo := tour.project(t), tour.architectureRepo(t)
	owner, name, _ := strings.Cut(repo, "/")
	path := specSourcePath(key, repo)
	probeStatus(t, dispatchRequest(t, tour.handler, http.MethodPut, path, map[string]any{"branch": "main"}, "alice"), http.StatusOK)
	return scopedProbe{request: tourRequest{Path: map[string]string{"key": key, "owner": owner, "repo": name}}, status: http.StatusNoContent,
		result: func(t *testing.T, _ *httptest.ResponseRecorder) {
			if sources := listSpecSources(t, tour.handler, key); len(sources) != 0 {
				t.Fatalf("deleted spec source is still listed: %+v", sources)
			}
		},
	}
}

func scopeMountedRoute(t *testing.T, tour *routeTour, method, pattern string) apiRoute {
	t.Helper()
	for _, route := range tour.served.routes() {
		if route.Method == method && route.Pattern == pattern {
			return route
		}
	}
	t.Fatalf("%s %s is not mounted", method, pattern)
	return apiRoute{}
}

func exerciseScopeHandler(t *testing.T, tour *routeTour, service string, route apiRoute, fixture scopedProbe, scope string, refusalStatus int, code, names string) {
	t.Helper()
	for _, token := range []string{
		personalTokenHolding(t, tour.database, otherScopeProbeWords(scope)...), "agent-token", service,
	} {
		fixture.request.As = tourBearer(token)
		before, broker, unsubscribes, modelCalls := scopeRefusalSnapshot(t, tour)
		refused := tour.send(t, route, fixture.request, "")
		if code == "OAUTH_SCOPE_REQUIRED" {
			assertScopeRefused(t, route.Pattern, refused, scope)
		} else {
			requireRefused(t, refused, refusalStatus, code)
			if _, text := refusalOf(t, refused); names != "" && !strings.Contains(text, names) {
				t.Errorf("refusal %q does not name %q", text, names)
			}
		}
		scopeRefusalUnchanged(t, tour, before, broker, unsubscribes, modelCalls)
	}
	fixture.request.As = tourBearer(personalTokenHolding(t, tour.database, scope))
	admitted := tour.send(t, route, fixture.request, "")
	probeStatus(t, admitted, fixture.status)
	fixture.result(t, admitted)
}

func testScopeHandlerChecks(t *testing.T) {
	t.Helper()
	tour, service := newScopeRouteTour(t)
	other := map[string]any{"kind": "session", "id": closeAuthorityOther}
	for _, version := range []string{"/api/v1", "/api/v2"} {
		t.Run("check/reword/"+version, func(t *testing.T) {
			id := tour.ask(t, tour.issue(t))
			exerciseScopeHandler(t, tour, service, scopeMountedRoute(t, tour, http.MethodPatch, version+"/asks/{id}"),
				scopedProbe{request: tourRequest{Path: map[string]string{"id": id}, Body: map[string]any{
					"question": "Which direction is now correct?", "actor": other,
				}}, status: http.StatusOK, result: func(t *testing.T, _ *httptest.ResponseRecorder) {
					if ask := readBlockAsk(t, tour.handler, id); ask.Question != "Which direction is now correct?" {
						t.Fatalf("reworded ask = %+v", ask)
					}
				}}, "asks", http.StatusForbidden, "NOT_AUTHOR", "asks")
		})
		for _, kind := range []string{"resolved", "retracted"} {
			t.Run("check/close-other-approval/"+version+"/"+kind, func(t *testing.T) {
				issue := tour.issue(t)
				document := createIssueDocument(t, tour.handler, issue.Key, "close-"+uuid.NewString()+".md", "# Request\n\nA real approval request.\n")
				id := requestApproval(t, tour.handler, document.ID).ID
				awaitSettled(t, tour.database, document.ID)
				method, pattern, body := http.MethodPost, version+"/asks/{id}/resolve", closeOnV1(kind, other)
				if version == "/api/v2" {
					method, pattern, body = http.MethodPut, version+"/asks/{id}/state", closeOnV2(kind, other)
				}
				exerciseScopeHandler(t, tour, service, scopeMountedRoute(t, tour, method, pattern),
					scopedProbe{request: tourRequest{Path: map[string]string{"id": id}, Body: body}, status: http.StatusOK,
						result: func(t *testing.T, _ *httptest.ResponseRecorder) {
							ask := readBlockAsk(t, tour.handler, id)
							if ask.State != "resolved" || ask.Resolution == nil || ask.Resolution.Kind != kind || ask.Resolution.Actor.ID != closeAuthorityOther {
								t.Fatalf("closed approval request = %+v", ask)
							}
						}}, "asks", http.StatusForbidden, "NOT_AUTHOR", "")
			})
		}
		for _, following := range []bool{true, false} {
			check, method, status := "follow", http.MethodPut, http.StatusNoContent
			if version == "/api/v2" {
				status = http.StatusOK
			}
			if !following {
				check, method, status = "unfollow", http.MethodDelete, http.StatusNoContent
			}
			t.Run("check/"+check+"/"+version, func(t *testing.T) {
				id := tour.ask(t, tour.issue(t))
				const follower = "session-scope-follower"
				if !following {
					probeStatus(t, sessionRequest(t, tour.handler, http.MethodPut, "/api/v1/asks/"+id+"/followers/"+follower,
						map[string]any{"actor": map[string]any{"kind": "session", "id": follower}}), http.StatusNoContent)
				}
				exerciseScopeHandler(t, tour, service, scopeMountedRoute(t, tour, method, version+"/asks/{id}/followers/{session_id}"),
					scopedProbe{request: tourRequest{Path: map[string]string{"id": id, "session_id": follower}, Body: map[string]any{"actor": other}},
						status: status, result: func(t *testing.T, _ *httptest.ResponseRecorder) {
							if got := readAskFollowers(t, tour.handler, id); slices.Contains(got, follower) != following {
								t.Fatalf("followers = %v, want %s present=%v", got, follower, following)
							}
						}}, "asks", http.StatusForbidden, "FOLLOWER_FORBIDDEN", "asks")
			})
		}
		t.Run("check/conversation-read/"+version, func(t *testing.T) {
			id := tour.directMessage(t)
			var issue *string
			if err := tour.database.Pool.QueryRow(t.Context(), `select issue_key from messages where id = $1`, id).Scan(&issue); err != nil || issue != nil {
				t.Fatalf("direct-conversation fixture has issue %v, error %v", issue, err)
			}
			exerciseScopeHandler(t, tour, service, scopeMountedRoute(t, tour, http.MethodGet, version+"/messages/{id}"),
				scopedProbe{request: tourRequest{Path: map[string]string{"id": id}}, status: http.StatusOK,
					result: probeContains(id, "Where does the tour go next?")}, "messages", http.StatusBadRequest, "SESSION_REQUIRED", "session")
		})
		for _, post := range []struct{ resource, scope string }{{"comments", "comments"}, {"messages", "messages"}} {
			for _, method := range []string{http.MethodPatch, http.MethodDelete} {
				t.Run("check/correction-"+strings.TrimSuffix(post.resource, "s")+"/"+version+"/"+method, func(t *testing.T) {
					issue := tour.issue(t)
					makePost := func(login string) string {
						if post.resource == "comments" {
							return createThreadComment(t, tour.handler, issue.Key, map[string]any{"body": "Browser-authored comment."}, login).ID
						}
						return createIssueMessage(t, tour.handler, issue.Key, map[string]any{"body": "Browser-authored issue message."}, login).ID
					}
					id := makePost("alice")
					body := map[string]any{}
					if method == http.MethodPatch {
						body["body"] = "Corrected by the author's token."
					}
					exerciseScopeHandler(t, tour, service, scopeMountedRoute(t, tour, method, version+"/"+post.resource+"/{id}"),
						scopedProbe{request: tourRequest{Path: map[string]string{"id": id}, Body: body}, status: http.StatusOK,
							result: func(t *testing.T, response *httptest.ResponseRecorder) {
								corrected := decodeBody[struct {
									ID        string     `json:"id"`
									Body      string     `json:"body"`
									EditedAt  *time.Time `json:"edited_at"`
									DeletedAt *time.Time `json:"deleted_at"`
								}](t, response)
								if corrected.ID != id || (method == http.MethodPatch && (corrected.Body != body["body"] || corrected.EditedAt == nil)) ||
									(method == http.MethodDelete && (corrected.Body != "" || corrected.DeletedAt == nil)) {
									t.Fatalf("correction answer = %+v", corrected)
								}
							}}, post.scope, http.StatusBadRequest, "ACTOR_KIND", "actor")
					stranger := makePost("bob")
					refused := agentRequest(t, tour.handler, method, version+"/"+post.resource+"/"+stranger, body,
						personalTokenHolding(t, tour.database, post.scope))
					requireRefused(t, refused, http.StatusForbidden, "NOT_AUTHOR")
					var storedBody string
					table := post.resource
					if err := tour.database.Pool.QueryRow(t.Context(), `select body from `+table+` where id = $1`, stranger).Scan(&storedBody); err != nil || !strings.HasPrefix(storedBody, "Browser-authored") {
						t.Fatalf("stranger's post after refusal = %q, %v", storedBody, err)
					}
				})
			}
		}
		for _, resource := range []string{"issues", "artifacts"} {
			t.Run("check/subscriber-removal/"+version+"/"+resource, func(t *testing.T) {
				fixture := scopeSubscriptionFixture(t, tour, resource, false)
				pattern := version + "/issues/{key}/subscribers/{session_id}"
				if resource == "artifacts" {
					pattern = version + "/artifacts/{id}/subscribers/{session_id}"
				}
				exerciseScopeHandler(t, tour, service, scopeMountedRoute(t, tour, http.MethodDelete, pattern),
					fixture, "subscribers", http.StatusForbidden, "OAUTH_SCOPE_REQUIRED", "subscribers")
			})
		}
	}
	t.Run("check/retract-result", func(t *testing.T) {
		issue := tour.issue(t)
		uploadDocument(t, tour.handler, "/api/v1/issues/"+issue.Key, "verification.md", twoChecks)
		result := recordResultAsSession(t, tour.handler, issue.Key, "session-scope-recorder", resultBody("k1", "pass", headCommit, nil))
		claimIssueFor(t, tour.database, issue.Key, "session-scope-claimant")
		exerciseScopeHandler(t, tour, service, scopeMountedRoute(t, tour, http.MethodPost, "/api/v1/results/{id}/retract"),
			scopedProbe{request: tourRequest{Path: map[string]string{"id": result.ID}, Body: map[string]any{
				"reason": "The run used the wrong inputs.", "actor": other,
			}}, status: http.StatusCreated, result: func(t *testing.T, response *httptest.ResponseRecorder) {
				retraction, exists := storedRetraction(t, tour.database, result.ID)
				if !exists || retraction.ResultID != result.ID || retraction.Reason != "The run used the wrong inputs." {
					t.Fatalf("stored retraction = %+v, exists=%v", retraction, exists)
				}
				probeContains(result.ID)(t, response)
			}}, "results", http.StatusForbidden, "RETRACTION_FORBIDDEN", issue.Key)
	})
	t.Run("check/pinned-list", func(t *testing.T) {
		key := tour.pinIssue(t)
		exerciseScopeHandler(t, tour, service, scopeMountedRoute(t, tour, http.MethodGet, "/api/v1/issues"),
			scopedProbe{request: tourRequest{Query: url.Values{"pinned": {"true"}}}, status: http.StatusOK,
				result: probeContains(key)}, "inbox", http.StatusForbidden, "OAUTH_SCOPE_REQUIRED", "inbox")
	})
	testScopeClaimChecks(t)
	testScopeSourceBranchCheck(t)
	testScopeLiveView(t)
}

func scopeSubscriptionFixture(t *testing.T, tour *routeTour, resource string, own bool) scopedProbe {
	t.Helper()
	path := map[string]string{}
	var session string
	if resource == "issues" {
		key := tour.issue(t).Key
		path["key"], session = key, tour.subscribeToIssue(t, key)
	} else {
		id := tour.document(t)
		path["id"], session = id, tour.subscribeToDocument(t, id)
	}
	path["session_id"] = session
	actor := closeAuthorityOther
	if own {
		actor = session
	}
	tour.listener.mu.Lock()
	seeded := slices.Clone(tour.listener.interests[session])
	tour.listener.mu.Unlock()
	if len(seeded) == 0 {
		t.Fatal("subscription removal fixture has no actual topics")
	}
	return scopedProbe{request: tourRequest{Path: path, Body: map[string]any{"actor": map[string]any{"kind": "session", "id": actor}}},
		status: http.StatusNoContent, result: func(t *testing.T, _ *httptest.ResponseRecorder) {
			tour.listener.mu.Lock()
			remaining := slices.Clone(tour.listener.interests[session])
			tour.listener.mu.Unlock()
			if len(remaining) != 0 {
				t.Fatalf("removed subscription still holds %v", remaining)
			}
			calls := tour.listener.unsubscribeCalls()
			if len(calls) == 0 || calls[len(calls)-1].sessionID != session || !slices.Equal(calls[len(calls)-1].topics, seeded) {
				t.Fatalf("removal called listener with %v, want %s's %v", calls, session, seeded)
			}
		}}
}

func testScopeClaimChecks(t *testing.T) {
	t.Helper()
	for _, operation := range []string{"force-claim", "release-claim"} {
		for _, version := range []string{"/api/v1", "/api/v2"} {
			t.Run("check/"+operation+"/"+version, func(t *testing.T) {
				issuer := newServiceTokenIssuer(t)
				live := &liveRegistry{}
				live.set("session-scope-holder", "session-scope-taker")
				handler, database, _ := claimHandlerOn(t, live, testServerOptions{oidc: issuer.verifier(t)})
				key := claimIssueKey(t, handler, "todo")
				target := version + "/issues/" + key + "/claim"
				probeStatus(t, sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/claim",
					map[string]any{"actor": claimActorBody("session-scope-holder", "holder")}), http.StatusOK)
				method, body := http.MethodDelete, map[string]any{"actor": claimActorBody("session-scope-taker", "taker")}
				if operation == "force-claim" {
					method, body["force"] = http.MethodPost, true
					if version == "/api/v2" {
						method = http.MethodPut
					}
				}
				for _, token := range []string{personalTokenHolding(t, database, otherScopeProbeWords("claims")...), "agent-token", issuer.mint(t, serviceTokenAudience)} {
					refused := agentRequest(t, handler, method, target, body, token)
					if operation == "force-claim" {
						assertScopeRefused(t, operation, refused, "claims")
					} else {
						requireRefused(t, refused, http.StatusConflict, "ISSUE_CLAIMED")
						probeContains("session-scope-holder")(t, refused)
					}
					current := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key, nil, "alice")
					if claim := decodeBody[claimedIssue](t, current).Claim; claim == nil || claim.Actor.ID != "session-scope-holder" {
						t.Fatalf("refused override changed the live holder: %s", current.Body.String())
					}
				}
				admitted := agentRequest(t, handler, method, target, body, personalTokenHolding(t, database, "claims"))
				probeStatus(t, admitted, http.StatusOK)
				claim := decodeBody[claimedIssue](t, admitted).Claim
				if operation == "release-claim" {
					if claim != nil || releasedHolder(t, handler, key) != "session-scope-holder" {
						t.Fatalf("release did not clear and record the original holder: %s", admitted.Body.String())
					}
				} else if claim == nil || claim.Actor.ID != "session-scope-taker" {
					t.Fatalf("force did not transfer the claim: %s", admitted.Body.String())
				}
			})
		}
	}
}

func testScopeSourceBranchCheck(t *testing.T) {
	t.Helper()
	t.Run("check/spec-source-branch", func(t *testing.T) {
		issuer := newServiceTokenIssuer(t)
		options := architectureAppOptions(t, specSourceFake("acme/app"))
		options.oidc = issuer.verifier(t)
		handler, database, _, _ := newRegisteredTestServer(t, options)
		createReferenceAPIProject(t, handler, "CORE")
		path := specSourcePath("CORE", "acme/app")
		noScope := personalTokenHolding(t, database)
		for _, what := range []string{"creation", "same-branch-save"} {
			t.Run(what, func(t *testing.T) {
				saved := agentRequest(t, handler, http.MethodPut, path, map[string]any{"branch": "main", "actor": sessionActor()}, noScope)
				probeStatus(t, saved, http.StatusOK)
				if source := decodeBody[specSourceRead](t, saved); source.Branch != "main" || source.Repo != "acme/app" {
					t.Fatalf("source = %+v", source)
				}
			})
		}
		for _, token := range []string{personalTokenHolding(t, database, otherScopeProbeWords("people")...), "agent-token", issuer.mint(t, serviceTokenAudience)} {
			before := specSourceEvents(t, database)
			refused := agentRequest(t, handler, http.MethodPut, path, map[string]any{"branch": "release", "actor": sessionActor()}, token)
			assertScopeRefused(t, "a spec source's branch move", refused, "people")
			probeContains("acme/app")(t, refused)
			if sources := specSourceStrings(listSpecSources(t, handler, "CORE")); !slices.Equal(sources, []string{"acme/app@main"}) ||
				!slices.Equal(before, specSourceEvents(t, database)) {
				t.Fatalf("refused branch move changed the source or its events: %v", sources)
			}
		}
		moved := agentRequest(t, handler, http.MethodPut, path, map[string]any{"branch": "release", "actor": sessionActor()}, personalTokenHolding(t, database, "people"))
		probeStatus(t, moved, http.StatusOK)
		if sources := specSourceStrings(listSpecSources(t, handler, "CORE")); !slices.Equal(sources, []string{"acme/app@release"}) {
			t.Fatalf("admitted branch move left %v", sources)
		}
	})
}

func testScopeLiveView(t *testing.T) {
	t.Helper()
	t.Run("check/live-view", func(t *testing.T) {
		issuer := newServiceTokenIssuer(t)
		source := agentstream.NewMemory()
		const replay = `{"v":1,"kind":"replay-body"}`
		source.SetReplay(plannerSessionID, agentstream.Frame(replay))
		rig := newLiveSocketRig(t, testServerOptions{
			oidc: issuer.verifier(t), agentStream: source,
			liveSocketClock: clocktest.Held(), liveSocketPingClock: clocktest.Held(),
		}, nil)
		for _, token := range []string{personalTokenHolding(t, rig.database, otherScopeProbeWords("messages")...), "agent-token", issuer.mint(t, serviceTokenAudience)} {
			client := rig.dial(t, withBearer(token))
			client.subscribeAgent(t, "refused", reviewerSessionID)
			refusal := client.refusal(t, "refused", apicode.OAuthScopeRequired.V1Name())
			if !strings.Contains(refusal.Message, "messages") || source.Watches(reviewerSessionID) != 0 || source.Viewers(reviewerSessionID) != 0 {
				t.Fatalf("refused view reached the relay or named the wrong scope: %+v", refusal)
			}
		}
		client := rig.dial(t, withBearer(personalTokenHolding(t, rig.database, "messages")))
		client.subscribeAgent(t, "admitted", plannerSessionID)
		if got := client.agentFrame(t, "admitted", "responder"); got != `{"v":1,"responding":true}` {
			t.Fatalf("responder = %s", got)
		}
		if got := client.agentFrame(t, "admitted", "replay"); got != replay {
			t.Fatalf("replay = %s, want %s", got, replay)
		}
		const live = `{"v":1,"kind":"message","seq":1}`
		source.Publish(plannerSessionID, agentstream.Frame(live))
		if got := client.agentFrame(t, "admitted", "frame"); got != live {
			t.Fatalf("live frame = %s, want %s", got, live)
		}
	})
}

func testFreedRouteAdmission(t *testing.T) {
	t.Helper()
	tour := newRouteTour(t)
	for _, version := range []string{"/api/v1", "/api/v2"} {
		for _, resource := range []string{"issues", "artifacts"} {
			pattern := version + "/issues/{key}/subscribers"
			if resource == "artifacts" {
				pattern = version + "/artifacts/{id}/subscribers"
			}
			t.Run("freed/GET "+pattern, func(t *testing.T) {
				fixture := scopeSubscriptionFixture(t, tour, resource, true)
				response := tour.send(t, scopeMountedRoute(t, tour, http.MethodGet, pattern),
					tourRequest{Path: fixture.request.Path, As: tourBearer(personalTokenHolding(t, tour.database))}, "")
				probeStatus(t, response, http.StatusOK)
				probeContains(fixture.request.Path["session_id"])(t, response)
			})
			t.Run("freed/DELETE "+pattern+"/{session_id}", func(t *testing.T) {
				// A new actual subscription is seeded for every successful removal.
				fixture := scopeSubscriptionFixture(t, tour, resource, true)
				fixture.request.As = tourBearer(personalTokenHolding(t, tour.database))
				response := tour.send(t, scopeMountedRoute(t, tour, http.MethodDelete, pattern+"/{session_id}"), fixture.request, "")
				probeStatus(t, response, fixture.status)
				fixture.result(t, response)
			})
		}
		t.Run("freed/PATCH "+version+"/artifacts/{id}", func(t *testing.T) {
			document := tour.issueDocument(t, tour.issue(t).Key, "Before.md", "# Notes\n\nA real document.\n")
			response := agentRequest(t, tour.handler, http.MethodPatch, version+"/artifacts/"+document.ID,
				map[string]any{"name": "After.md", "actor": sessionActor()}, personalTokenHolding(t, tour.database))
			probeStatus(t, response, http.StatusOK)
			probeContains(document.ID, "After.md")(t, response)
			var name string
			if err := tour.database.Pool.QueryRow(t.Context(), `select name from artifacts where id = $1`, document.ID).Scan(&name); err != nil || name != "After.md" {
				t.Fatalf("renamed document = %q, %v", name, err)
			}
		})
		for _, state := range []string{"accepted", "rejected", "open"} {
			t.Run("freed/comment-"+state+"/"+version, func(t *testing.T) {
				issue := tour.issue(t)
				id := ""
				if state == "open" {
					id = tour.resolvedComment(t, issue)
				} else {
					id = tour.suggestion(t, issue, state == "accepted")
				}
				method, path := http.MethodPut, version+"/comments/"+id+"/state"
				body := map[string]any{"state": state, "actor": sessionActor()}
				if version == "/api/v1" {
					method = http.MethodPost
					path = version + "/comments/" + id + "/" + map[string]string{"accepted": "accept", "rejected": "reject", "open": "reopen"}[state]
				}
				response := agentRequest(t, tour.handler, method, path, body, personalTokenHolding(t, tour.database))
				probeStatus(t, response, http.StatusOK)
				probeContains(id)(t, response)
				comment := decodeBody[model.Comment](t, response)
				if comment.Resolved != (state != "open") ||
					(state != "open" && (comment.Suggestion == nil || comment.Suggestion.Accepted == nil || *comment.Suggestion.Accepted != (state == "accepted"))) {
					t.Fatalf("comment after %s = %+v", state, comment)
				}
				if state == "accepted" && !strings.Contains(agentText(t, tour.handler, issue.Document), "A paragraph") {
					t.Fatal("accepted suggestion did not update the real document")
				}
			})
		}
		for _, pattern := range []string{"/users", "/known-sessions"} {
			if version == "/api/v1" && pattern == "/known-sessions" {
				pattern = "/agents/known"
			}
			t.Run("freed/GET "+version+pattern, func(t *testing.T) {
				tour.comment(t, tour.issue(t))
				target := version + pattern
				if strings.HasSuffix(pattern, "known") || pattern == "/known-sessions" {
					tour.directMessage(t)
					target += "?id=" + tourRecipient
				}
				response := agentRequest(t, tour.handler, http.MethodGet, target, nil, personalTokenHolding(t, tour.database))
				probeStatus(t, response, http.StatusOK)
				if pattern == "/users" {
					probeContains("alice")(t, response)
				} else {
					probeContains(tourRecipient)(t, response)
				}
			})
		}
	}
}

// Install this once, before the tour sends any broker request. Its handler stays immutable;
// fixtures change only newTourSecretsBroker's synchronized answers. Decisions update the
// matching lookup record, and revokes remove an actual row from the configured list.
func installScopeBrokerState(t *testing.T, tour *routeTour) {
	t.Helper()
	broker := tour.secrets
	previous := broker.server.Config.Handler
	broker.server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		listPath, member, idField, identityField := "", "", "", "approver"
		id, action := "", ""
		if rest, found := strings.CutPrefix(r.URL.Path, "/v1/credential-requests/"); found {
			id, action, _ = strings.Cut(rest, "/")
		}
		for _, revoke := range []struct{ prefix, suffix, list, member, field, identity string }{
			{"/v1/grants/", "/revoke-by-approver", "/v1/grants", "grants", "grant_id", "approver"},
			{"/v1/launcher-credentials/", "/revoke-by-approver", "/v1/launcher-credentials", "credentials", "credential_id", "approver"},
			{"/v1/person-signins/", "/revoke", "/v1/person-signins", "signins", "signin_id", "person"},
		} {
			if rest, found := strings.CutPrefix(r.URL.Path, revoke.prefix); found && strings.HasSuffix(rest, revoke.suffix) {
				id, action = strings.TrimSuffix(rest, revoke.suffix), "revoke"
				listPath, member, idField, identityField = revoke.list, revoke.member, revoke.field, revoke.identity
			}
		}
		if r.Method != http.MethodPost || action == "" {
			previous.ServeHTTP(w, r)
			return
		}
		var input map[string]any
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil || input[identityField] != "alice" {
			t.Errorf("broker mutation %s has no valid alice identity: input=%v error=%v", r.URL.Path, input, err)
			WriteJSON(w, http.StatusBadRequest, map[string]string{"code": "INVALID_DECISION", "error": "the fixture requires alice"})
			return
		}
		broker.mu.Lock()
		_, configured := broker.answers[r.Method+" "+r.URL.Path]
		lookup := broker.answers[http.MethodPost+" /v1/machine-logins/lookup"]
		listed := broker.answers[http.MethodGet+" "+listPath]
		broker.mu.Unlock()
		if !configured {
			t.Errorf("broker mutation names no configured record: %s", r.URL.Path)
			WriteJSON(w, http.StatusNotFound, map[string]string{"code": "NOT_FOUND", "error": "no fixture record"})
			return
		}
		if action == "revoke" {
			var list map[string][]map[string]any
			if err := json.Unmarshal([]byte(listed.Body), &list); err != nil {
				t.Errorf("read broker fixture list %s: %v", listPath, err)
				WriteJSON(w, http.StatusInternalServerError, map[string]string{"error": "invalid fixture list"})
				return
			}
			found := false
			list[member] = slices.DeleteFunc(list[member], func(row map[string]any) bool {
				match := row[idField] == id
				found = found || match
				return match
			})
			if !found {
				t.Errorf("revoke target %s is absent from %s", id, listPath)
				WriteJSON(w, http.StatusNotFound, map[string]string{"code": "NOT_FOUND", "error": "no fixture record"})
				return
			}
			broker.answer(http.MethodGet, listPath, http.StatusOK, list)
		} else {
			var record wire.RecordResponse
			if err := json.Unmarshal([]byte(lookup.Body), &record); err != nil || record.RecordID != id ||
				(action != "dismiss" && (record.State != "pending" || input["code"] != "ABCD-1234")) ||
				(action == "dismiss" && (record.State != "expired" || record.ExpiresAt.After(time.Now()))) {
				t.Errorf("decision %s has no valid matching record: %+v, error=%v", r.URL.Path, record, err)
				WriteJSON(w, http.StatusConflict, map[string]string{"code": "RECORD_TERMINAL", "error": "invalid fixture precondition"})
				return
			}
			record.State = map[string]string{"approve": "approved", "deny": "denied", "dismiss": "dismissed"}[action]
			broker.answer(http.MethodPost, "/v1/machine-logins/lookup", http.StatusOK, record)
		}
		previous.ServeHTTP(w, r)
	})
}

func testScopeHistoryAdmission(t *testing.T, route apiRoute, verifier ServiceTokenVerifier, service string) {
	t.Helper()
	// The relay may answer on another goroutine than the request's, so the count is atomic.
	var calls atomic.Int32
	source := &historyTestSource{Memory: agentstream.NewMemory(), history: func(_ context.Context, session, cursor string) (agentstream.Frame, error) {
		calls.Add(1)
		if session != plannerSessionID || cursor != "probe" {
			t.Errorf("history requested %s at %q, want the fixture session at probe", session, cursor)
		}
		return agentstream.Frame(agentHistoryEmptyPage), nil
	}}
	handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{oidc: verifier, agentStream: source})
	target := strings.ReplaceAll(route.Pattern, "{session_id}", plannerSessionID) + "?before=probe"
	for _, caller := range []struct{ name, token string }{
		{"every-other-scope", personalTokenHolding(t, database, otherScopeProbeWords("messages")...)},
		{"shared", "agent-token"}, {"verified-service-account", service},
	} {
		t.Run(caller.name, func(t *testing.T) {
			assertScopeRefused(t, "history "+caller.name, tokenRequest(t, handler, http.MethodGet, target, nil, caller.token, ""), "messages")
			if calls.Load() != 0 || source.Watches(plannerSessionID) != 0 || source.Viewers(plannerSessionID) != 0 {
				t.Fatal("a refused history request reached the relay")
			}
		})
	}
	t.Run("anonymous", func(t *testing.T) {
		response := tokenRequest(t, handler, http.MethodGet, target, nil, "", "")
		if response.Code != http.StatusUnauthorized || calls.Load() != 0 {
			t.Fatalf("anonymous history: %d %s, relay calls=%d", response.Code, response.Body.String(), calls.Load())
		}
	})
	for _, caller := range []struct {
		name  string
		token string
	}{
		{"one-scope", personalTokenHolding(t, database, "messages")},
		{"all-writing-scopes-and-p0", personalTokenHolding(t, database, scopeProbeWords()...)},
	} {
		t.Run(caller.name, func(t *testing.T) {
			before := calls.Load()
			requireHistoryPage(t, tokenRequest(t, handler, http.MethodGet, target, nil, caller.token, ""), agentHistoryEmptyPage)
			if calls.Load() <= before || source.Watches(plannerSessionID) != 0 || source.Viewers(plannerSessionID) != 0 {
				t.Fatal("admitted history did not request its page without attaching a viewer")
			}
		})
	}
	t.Run("browser", func(t *testing.T) {
		before := calls.Load()
		requireHistoryPage(t, dispatchRequest(t, handler, http.MethodGet, target, nil, "alice"), agentHistoryEmptyPage)
		if calls.Load() <= before {
			t.Fatal("browser history did not request its page")
		}
	})
}
