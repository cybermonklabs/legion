//go:build testhooks

package routes_test

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type createProofFixture struct {
	Route           string
	Variant         string
	Setup           func(*testing.T, *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest)
	Typed           func(*testing.T, *testserver.RouteTour)
	SetupBroker     func(*testing.T) (*testserver.RouteTour, testserver.TourRequest, *pgxpool.Pool)
	EventAbsence    string
	ExpectEvents    func(*testing.T, *testserver.RouteTour, testserver.TourRequest) createProofEventBuilder
	Names           func(*testing.T, *testserver.RouteTour, testserver.TourRequest) map[string]string
	Settle          func(*testing.T, *testserver.RouteTour, testserver.TourRequest, *httptest.ResponseRecorder)
	Change          func(*testing.T, testserver.TourRequest) testserver.TourRequest
	Status          int
	Stores          map[string]int
	NoCreation      string
	Excluded        string
	Arm             string
	ReplayMoves     []string
	Acknowledgement func(*testing.T, *httptest.ResponseRecorder)
	Before          func(*testing.T, *testserver.RouteTour, testserver.TourRequest) func(*testing.T, *httptest.ResponseRecorder, []createProofRow, []createProofEvent)
	Replay          func(*testing.T, *store.Store, *httptest.ResponseRecorder, *httptest.ResponseRecorder)
}

var createProofTourTables = map[string]map[string]int{
	"POST /agents/{session_id}/artifacts":                                   {"artifacts": 1, "artifact_versions": 1},
	"POST /agents/{session_id}/messages":                                    {"messages": 1, "message_deliveries": 1, "delivery_intents": 1},
	"POST /artifacts/{id}/approval-requests":                                {"asks": 1},
	"POST /artifacts/{id}/asks":                                             {"asks": 1},
	"POST /artifacts/{id}/comments":                                         {"comments": 1},
	"POST /artifacts/{id}/edits":                                            {"artifact_versions": 1, "doc_updates": 1},
	"POST /artifacts/{id}/plan-reviews":                                     {"artifact_reviews": 1},
	"POST /artifacts/{id}/rebuilds":                                         {"doc_updates": 1},
	"POST /artifacts/{id}/reviews":                                          {"artifact_reviews": 1},
	"POST /artifacts/{id}/versions":                                         {"artifact_versions": 1},
	"POST /issues/{key}/artifacts":                                          {"artifacts": 1, "artifact_versions": 1, "doc_updates": 1},
	"POST /projects/{key}/artifacts":                                        {"artifacts": 1, "artifact_versions": 1, "doc_updates": 1},
	"POST /issues":                                                          {"issues": 1, "artifacts": 1, "artifact_versions": 1, "doc_updates": 1},
	"POST /issues/{key}/asks":                                               {"asks": 1},
	"POST /issues/{key}/comments":                                           {"comments": 1},
	"POST /issues/{key}/messages":                                           {"messages": 1, "message_deliveries": 1, "delivery_intents": 1},
	"POST /comments/{id}/replies":                                           {"comments": 1},
	"POST /messages/{id}/replies":                                           {"messages": 1},
	"POST /comments/{id}/deliveries":                                        {"comment_deliveries": 1, "delivery_intents": 1},
	"POST /messages/{id}/deliveries":                                        {"message_deliveries": 1, "delivery_intents": 1},
	"POST /broadcasts":                                                      {"broadcasts": 1, "messages": 1, "message_deliveries": 1, "delivery_intents": 1},
	"POST /issues/{key}/handoffs":                                           {"handoffs": 1},
	"POST /issues/{key}/parent-approvals":                                   {"artifact_reviews": 1},
	"POST /projects/{key}/legion-outages":                                   {"issues": 1, "artifacts": 1, "artifact_versions": 1, "doc_updates": 1, "comments": 1, "core_outage_items": 1, "core_outage_effects": 1},
	"POST /issues/{key}/node-operations":                                    {"graph_nodes/requirement": 1},
	"POST /issues/{key}/lenses":                                             {"graph_nodes/lens": 1, "graph_tuples/has_kind": 1},
	"POST /issues/{key}/role-failures":                                      {"events": 1},
	"POST /issues/{key}/results":                                            {"check_results": 1},
	"POST /issues/{key}/result-carries":                                     {"check_results": 1},
	"POST /me/agent-tokens":                                                 {"agent_tokens": 1},
	"POST /priorities":                                                      {"priority_nodes": 1},
	"POST /projects":                                                        {"projects": 1},
	"POST /deploys":                                                         {"deploys": 1},
	"POST /going-requests":                                                  {"going_requests": 1},
	"POST /going-runs":                                                      {"going_runs": 1, "going_run_grants": 1},
	"POST /definitions":                                                     {"definitions": 1, "word_questions": 1},
	"POST /asks/{id}/rewrites":                                              {"ask_rewrites": 1},
	"POST /asks/{id}/instructed-rewrites":                                   {"ask_rewrites": 1},
	"POST /me/push-subscriptions":                                           {"push_subscriptions": 1},
	"POST /search-records/{id}/opened-hits":                                 {"search_opened_hits": 1},
	"PUT /projects/{key}/architecture-sources/{owner}/{repo}":               {"architecture_sources": 1},
	"PUT /projects/{key}/spec-sources/{owner}/{repo}":                       {"spec_sources": 1},
	"PUT /issues/{key}/plans/{id}":                                          {"workflow_nodes": 1},
	"PUT /issues/{key}/attestations/{generation}/{task}/{attester}/{place}": {"workflow_nodes": 2},
	"PUT /issues/{key}/pull-request-attestations/{generation}/{task}/{attester}/{place}/{owner}/{repo}/{number}": {"workflow_nodes": 2},
	"POST /issues/{key}/constraints":                  {"graph_nodes/constraint": 1},
	"POST /issues/{key}/risks":                        {"graph_nodes/risk": 1},
	"POST /issues/{key}/nodes/{id}/findings":          {"graph_nodes/block": 1},
	"POST /issues/{key}/nodes/{id}/pointers":          {"graph_tuples/triggered_by": 1},
	"POST /projects/{key}/spec-check-results":         {"spec_check_results": 1},
	"PUT /results/{id}/supersession":                  {"check_result_supersessions": 1},
	"PUT /projects/{key}/legion/fence":                {"legion_fences": 1},
	"DELETE /issues/{key}/subscribers/{session_id}":   {"events": 1},
	"DELETE /artifacts/{id}/subscribers/{session_id}": {"events": 1},
}

var createProofStepStores = map[string]map[string]int{
	"POST /issues/{key}/artifacts: a file":                             {"artifacts": 1, "artifact_versions": 1},
	"POST /artifacts/{id}/edits: a question block written":             {"artifact_versions": 1, "doc_updates": 1, "asks": 1},
	"POST /artifacts/{id}/edits: a question block reworded":            {"artifact_versions": 1, "doc_updates": 1, "asks": 0},
	"POST /artifacts/{id}/edits: an answered question block taken out": {"artifact_versions": 1, "doc_updates": 1, "asks": 0},
	"POST /artifacts/{id}/edits: " + createProofPutBackVariant:         {"artifact_versions": 2, "doc_updates": 2, "asks": 0},
}

var createProofNonCreatingSteps = map[string]string{
	"POST /artifacts/{id}/approval-requests: a hand-back":         "requestApproval edits the open approval ask in place, so the step stores no second ask",
	"POST /issues/{key}/role-failures: a failure the issue holds": "recordRoleFailure answers the event that the issue already holds, so the step stores no second one",
}

func createProofTourName(route core.ApiRouteForTest) string {
	method, pattern := route.Method, strings.TrimPrefix(strings.TrimPrefix(route.Pattern, "/api/v1"), "/api/v2")
	if route.Version == core.ApiV1ForTest && route.Successor.Pattern != "" {
		method, pattern = route.Successor.Method, route.Successor.Pattern
	}
	return method + " " + pattern
}

func createProofFixtures(routes []core.ApiRouteForTest) []createProofFixture {
	var fixtures []createProofFixture
	for _, route := range routes {
		if !usecases.KeyedMethodForTest(route) {
			continue
		}
		name := createProofTourName(route)
		if route.Pattern == "/api/v1/artifacts/{id}/versions/{number}/reviews" ||
			strings.Contains(route.Pattern, "/artifacts/{slug}/") {
			continue
		}
		stores, creates := createProofTourTables[name]
		if !creates {
			continue
		}
		for _, step := range testserver.TourSteps() {
			if step.Method+" "+step.Pattern != name || step.Status < 200 || step.Status >= 300 ||
				createProofNonCreatingSteps[name+": "+step.Name] != "" {
				continue
			}
			fixture := createProofFixture{
				Route: route.Method + " " + route.Pattern, Variant: step.Name, Status: step.Status,
				Stores: maps.Clone(stores), ReplayMoves: slices.Clone(step.ReplayMoves),
			}
			if step := createProofStepStores[name+": "+step.Name]; step != nil {
				fixture.Stores = maps.Clone(step)
			}
			switch name {
			case "POST /agents/{session_id}/messages", "POST /issues/{key}/messages":
				fixture.ReplayMoves = append(fixture.ReplayMoves, "deliveries.*.session_id", "deliveries.*.envelope_id", "deliveries.*.state")
				fixture.Replay = createProofMessageReplay
			case "POST /broadcasts":
				fixture.Replay = createProofBroadcastReplay
			case "POST /artifacts/{id}/approval-requests":
				fixture.Acknowledgement = createProofFreshApprovalAck
			case "POST /projects/{key}/legion-outages":
				fixture.Change = createProofChangedOutage
			case "POST /issues/{key}/node-operations":
				fixture.Change = createProofChangedOperation
			case "POST /issues/{key}/nodes/{id}/pointers":
				fixture.Names, fixture.Change = createProofPointerNames, createProofRetractedPointer
			case "POST /projects/{key}/spec-check-results":
				fixture.Change = createProofChangedObservation
			case "PUT /projects/{key}/legion/fence":
				fixture.Change = func(_ *testing.T, request testserver.TourRequest) testserver.TourRequest {
					request.Body = map[string]any{"epoch": 2}
					return request
				}
			case "PUT /issues/{key}/attestations/{generation}/{task}/{attester}/{place}",
				"PUT /issues/{key}/pull-request-attestations/{generation}/{task}/{attester}/{place}/{owner}/{repo}/{number}":
				fixture.Names = createProofAttestationNames
			case "POST /issues/{key}/handoffs":
				fixture.Change = func(t *testing.T, request testserver.TourRequest) testserver.TourRequest {
					t.Helper()
					body := maps.Clone(request.Body.(map[string]any))
					body["body"] = `{"plan":"another valid keyed handoff"}`
					request.Body = body
					return request
				}
			}
			if fixture.Variant == "" {
				fixture.Variant = "create"
			}
			fixture.Setup = func(t *testing.T, tour *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
				tour, request := step.SetupMethod(t, tour)
				if route.Pattern == "/api/v1/issues/{key}/handoffs/{phase}" {
					request.Path["phase"] = "plan"
				}
				if name == "POST /issues" && step.Name == "an import of a reference already imported" {
					project, repo := tour.Repository(t)
					request.Body = map[string]any{"project": project, "external": repo + "#7", "title": "A newly imported keyed issue"}
				}
				if name == "POST /me/push-subscriptions" {
					request.Body = apitest.PushTestBody(apitest.PushTestEndpoint+"/"+uuid.NewString(), "Phone")
				}
				return tour, request
			}
			if name == "POST /issues" && step.Name == "an import of a reference already imported" {
				fixture.Variant, fixture.Status = "first-external-import", http.StatusCreated
				fixture.Stores["issue_external_links"] = 1
			}
			fixtures = append(fixtures, fixture)
		}
	}
	fixtures = append(fixtures, nativeCreateProofFixtures()...)
	fixtures = append(fixtures, nodeOperationCreateProofFixtures()...)
	fixtures = append(fixtures, workflowCreateProofFixtures()...)
	fixtures = append(fixtures, runReportCreateProofFixtures()...)
	fixtures = append(fixtures, taskCreateProofFixtures()...)
	fixtures = append(fixtures, additionalCreateProofFixtures(routes)...)
	fixtures = append(fixtures, correctionCreateProofFixtures()...)
	fixtures = append(fixtures, closingCreateProofFixtures()...)
	fixtures = append(fixtures, relationCreateProofFixtures()...)
	fixtures = append(fixtures, conversationCreateProofFixtures()...)
	fixtures = append(fixtures, documentCreateProofFixtures()...)
	fixtures = append(fixtures, liveTextCreateProofFixtures()...)
	fixtures = append(fixtures, effectCreateProofFixtures()...)
	fixtures = append(fixtures, importCreateProofFixtures()...)
	fixtures = append(fixtures, statusCreateProofFixtures()...)
	fixtures = append(fixtures, brokerCreateProofFixtures()...)
	fixtures = append(fixtures, reachedCreateProofFixtures()...)
	fixtures = append(fixtures, reversalCreateProofFixtures()...)
	fixtures = append(fixtures, approvedCreateProofFixtures(fixtures)...)
	for index := range fixtures {
		fixture := &fixtures[index]
		createProofEventContract(fixture)
	}
	slices.SortFunc(fixtures, func(a, b createProofFixture) int {
		return strings.Compare(a.Route+"/"+a.Variant, b.Route+"/"+b.Variant)
	})
	return fixtures
}

func additionalCreateProofFixtures(routes []core.ApiRouteForTest) []createProofFixture {
	var fixtures []createProofFixture
	for _, route := range routes {
		name := route.Method + " " + route.Pattern
		switch name {
		case "POST /api/v1/issues/{key}/artifacts/{slug}/edits", "POST /api/v1/projects/{key}/artifacts/{slug}/edits",
			"POST /api/v1/issues/{key}/artifacts/{slug}/versions", "POST /api/v1/projects/{key}/artifacts/{slug}/versions":
			call := postCalls[name]
			stores, status := map[string]int{"artifact_versions": 1}, http.StatusCreated
			if strings.HasSuffix(route.Pattern, "/edits") {
				status = http.StatusOK
				stores["asks"], stores["doc_updates"] = 1, 1
			}
			fixtures = append(fixtures, createProofFixture{Route: name, Variant: "legacy-slug-create", Status: status,
				Stores: stores,
				Setup: func(t *testing.T, tour *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
					if !call.succeeds || call.body == nil {
						t.Fatalf("%s has no successful postCalls fixture", name)
					}
					issue := tour.Issue(t)
					key, slug := issue.Key, "spec"
					if strings.Contains(route.Pattern, "/projects/") {
						key = tour.Project(t)
						document := testserver.CreateProjectDocument(t, tour.Handler, key, "Keyed slug.md", "# Notes\n\nA keyed slug fixture.\n")
						testserver.AwaitSettled(t, tour.Database, document.ID)
						slug = document.Slug
					}
					return tour, testserver.TourRequest{Path: map[string]string{"key": key, "slug": slug}, Body: call.body, As: testserver.TourPerson("alice")}
				},
			})
		case "POST /api/v1/artifacts/{id}/versions/{number}/reviews":
			fixtures = append(fixtures, createProofFixture{Route: name, Variant: "review-exact-version", Status: http.StatusCreated,
				Stores: map[string]int{"artifact_reviews": 1},
				Setup: func(t *testing.T, tour *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
					issue := tour.Issue(t)
					return tour, testserver.TourRequest{Path: map[string]string{"id": issue.Document, "number": strconv.Itoa(apitest.LatestVersion(t, tour.Database, issue.Document).Number)}, Body: map[string]any{"state": "approved"}, As: testserver.TourPerson("alice")}
				},
			})
		}
		if name == "POST /api/v1/me/agent-tokens" || name == "POST /api/v2/me/agent-tokens" {
			fixtures = append(fixtures, createProofFixture{Route: name, Variant: "read-only-token", Status: http.StatusCreated,
				Stores: map[string]int{"agent_read_tokens": 1},
				Setup: func(t *testing.T, tour *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
					return tour, testserver.TourRequest{Body: map[string]any{"name": "keyed read token " + uuid.NewString(), "scopes": []string{model.ScopeRead}}, As: testserver.TourPerson("alice")}
				},
			})
		}
		if name == "POST /api/v1/issues" || name == "POST /api/v2/issues" {
			fixtures = append(fixtures, createProofFixture{Route: name, Variant: "issue-with-primary-document", Status: http.StatusCreated,
				Stores: map[string]int{"issues": 1, "artifacts": 1, "artifact_versions": 1, "doc_updates": 1},
				Setup: func(t *testing.T, tour *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
					body := maps.Clone(postCalls["POST /api/v1/issues"].body.(map[string]any))
					body["project"], body["title"] = tour.Project(t), "Keyed issue "+uuid.NewString()
					return tour, testserver.TourRequest{Body: body, As: testserver.TourPerson("alice")}
				},
			})
		}
		if name == "POST /api/v1/artifacts/{id}/rebuild" || name == "POST /api/v2/artifacts/{id}/rebuilds" {
			fixtures = append(fixtures, createProofFixture{Route: name, Variant: "rebuild-with-replacement-markdown", Status: http.StatusOK,
				Stores: map[string]int{"doc_updates": 1, "artifact_versions": 1},
				Setup: func(t *testing.T, tour *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
					return tour, testserver.TourRequest{Path: map[string]string{"id": tour.UnloadableDocument(t)}, Body: map[string]any{"markdown": "# Rebuilt\n\nA different complete document.\n"}, As: testserver.TourPerson("alice")}
				},
			})
		}
	}
	return fixtures
}
