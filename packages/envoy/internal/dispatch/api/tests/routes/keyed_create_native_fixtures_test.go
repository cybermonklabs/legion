//go:build testhooks

package routes_test

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func nativeCreateProofFixtures() []createProofFixture {
	reasoningRequest := func(rig testserver.ReasoningRig, body map[string]any) (*testserver.RouteTour, testserver.TourRequest) {
		return &testserver.RouteTour{Handler: rig.Handler, Database: rig.Database}, testserver.TourRequest{
			Path: map[string]string{"key": rig.Issue},
			Body: body,
			As:   testserver.TourPerson("alice"),
		}
	}
	return []createProofFixture{
		{
			Route:   "POST /api/v1/issues/{key}/constraints",
			Variant: "standard",
			Setup: func(t *testing.T, _ *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
				rig := testserver.NewReasoningRigOn(t, testserver.TestServerOptions{TestHooks: true})
				return reasoningRequest(rig, map[string]any{"standard": "RFC 9110", "reference": "section 9.2.2"})
			},
			Status: http.StatusCreated,
			Stores: map[string]int{"graph_nodes/constraint": 1},
		},
		{
			Route:   "POST /api/v1/issues/{key}/constraints",
			Variant: "measurement",
			Setup: func(t *testing.T, _ *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
				rig := testserver.NewReasoningRig(t)
				return reasoningRequest(rig, map[string]any{
					"measurement": "p99 write latency", "value": "41 ms", "taken_where": "staging, 2026-11-15",
				})
			},
			Status: http.StatusCreated,
			Stores: map[string]int{"graph_nodes/constraint": 1},
		},
		{
			Route:   "POST /api/v1/issues/{key}/risks",
			Variant: "pre-mortem-risk-with-check",
			Setup: func(t *testing.T, _ *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
				rig := testserver.NewReasoningRigOn(t, testserver.TestServerOptions{TestHooks: true})
				lens := rig.Invoke(rig.Requirement, graphstore.LensKindPreMortem, "alice", nil)
				return reasoningRequest(rig, map[string]any{
					"lens": lens.Address, "heading": "The migration locks the table.",
					"early_warning": "Writes queue.", "prevention": "Build the index concurrently.", "prevented_by": rig.Check,
				})
			},
			Status: http.StatusCreated,
			Stores: map[string]int{"graph_nodes/risk": 1, "graph_tuples/prevented_by": 1},
		},
		{
			Route:   "POST /api/v1/issues/{key}/lenses",
			Variant: "lens-with-findings",
			Setup: func(t *testing.T, _ *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
				rig := testserver.NewReasoningRig(t)
				return reasoningRequest(rig, map[string]any{
					"on": rig.Spec, "kind": "trade-off", "verdict": "Keep one region.",
					"findings": []string{"A second region doubles the cost.", "Failover takes minutes."},
				})
			},
			Status: http.StatusCreated,
			Before: createProofBeforeLens,
			Stores: map[string]int{"graph_nodes/lens": 1, "graph_nodes/block": 2, "graph_tuples/has_kind": 1},
		},
		{
			Route:   "POST /api/v1/issues/{key}/nodes/{id}/findings",
			Variant: "finding-under-lens",
			Setup: func(t *testing.T, _ *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
				rig := testserver.NewReasoningRigOn(t, testserver.TestServerOptions{TestHooks: true})
				lens := rig.Invoke(rig.Spec, "trade-off", "alice", nil)
				tour, request := reasoningRequest(rig, map[string]any{"text": "The bill doubles too."})
				request.Path["id"] = "lens/" + lens.ID
				return tour, request
			},
			Status: http.StatusCreated,
			Stores: map[string]int{"graph_nodes/block": 1},
		},
		{
			Route:   "POST /api/v1/issues/{key}/artifacts/{slug}/premortem-convert",
			Variant: "convert-with-risks",
			Setup: func(t *testing.T, _ *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
				rig := testserver.NewPremortemRigOn(t, testserver.TestServerOptions{TestHooks: true})
				tour, request := reasoningRequest(rig.ReasoningRig, map[string]any{"prevented_by": rig.PremortemMap(), "dry_run": false})
				request.Path["slug"] = rig.Slug
				return tour, request
			},
			Status: http.StatusOK,
			Before: createProofBeforeConversion,
			Names: func(t *testing.T, tour *testserver.RouteTour, request testserver.TourRequest) map[string]string {
				var id, address string
				if err := tour.Database.Pool.QueryRow(t.Context(), `select id::text, ref_key from artifacts where issue_key = $1 and slug = $2`,
					request.Path["key"], request.Path["slug"]).Scan(&id, &address); err != nil {
					t.Fatal(err)
				}
				return map[string]string{"retired": id, "document": address}
			},
			Stores: map[string]int{"graph_nodes/lens": 1, "graph_nodes/risk": 11, "graph_tuples/has_kind": 1, "graph_tuples/prevented_by": 3, "graph_tuples/moved_to": 1, "artifact_retirements": 1},
		},
		{
			Route:   "POST /api/v1/projects/{key}/results",
			Variant: "ci-job-attestation",
			Setup: func(t *testing.T, _ *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
				rig := testserver.NewSpecResultsRigOn(t, testserver.TestServerOptions{TestHooks: true})
				return &testserver.RouteTour{Handler: rig.Handler, Database: rig.Database, Served: rig.Served}, testserver.TourRequest{
					Path: map[string]string{"key": apitest.SpecResultsProject},
					Body: apitest.PassOf(apitest.ProbeCheck),
					As:   testserver.TourCaller{Token: rig.Token(nil), Broker: rig.Caller},
				}
			},
			Change: createProofChangedObservation,
			Status: http.StatusCreated,
			Stores: map[string]int{"spec_check_results": 1},
		},
		{
			Route:   "POST /api/v2/projects/{key}/legion-outages",
			Variant: "existing-open-outage-new-obligation",
			Setup: func(t *testing.T, tour *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
				project := tour.Project(t)
				body := map[string]any{
					"action": "join", "item": 1, "effect": 1, "kind": "step",
					"subject": project + "-9/a/1/tester/1", "episode": 1, "last_error": "first obligation",
				}
				request := testserver.OutageByItsDaemon(t, tour, project, body)
				route := createProofRoute(t, tour, "POST /api/v2/projects/{key}/legion-outages")
				if first := tour.Send(t, route, request, ""); first.Code != http.StatusOK {
					t.Fatalf("open outage for second obligation: %d %s", first.Code, first.Body.String())
				}
				request.Body = map[string]any{
					"action": "join", "item": 1, "effect": 2, "kind": "step",
					"subject": project + "-9/a/1/reviewer/1", "episode": 1, "last_error": "second obligation",
				}
				return tour, request
			},
			Change: createProofChangedOutage,
			Status: http.StatusOK,
			Stores: map[string]int{"issues": 0, "comments": 1, "core_outage_items": 0, "core_outage_effects": 1},
		},
		{
			Route: "POST /api/v2/issues/{key}/notice-comments", Variant: "daemon-notice", Status: http.StatusCreated,
			Stores: map[string]int{"comments": 1},
			Setup: func(t *testing.T, tour *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
				issue := tour.Issue(t)
				project := core.LegionProjectOfForTest(issue.Key)
				return tour, testserver.TourRequest{Path: map[string]string{"key": issue.Key}, As: testserver.OutageByItsDaemon(t, tour, project, nil).As,
					Body: map[string]any{"body": "A toured notice.\n\n<!-- legion-outbox:7 -->", "actor": model.Actor{Kind: "session", ID: core.LegionDaemonSessionPrefixForTest + project}}}
			},
			Change: func(t *testing.T, request testserver.TourRequest) testserver.TourRequest {
				t.Helper()
				body := maps.Clone(request.Body.(map[string]any))
				body["body"] = "A changed toured notice.\n\n<!-- legion-outbox:7 -->"
				request.Body = body
				return request
			},
			ExpectEvents: func(_ *testing.T, _ *testserver.RouteTour, request testserver.TourRequest) createProofEventBuilder {
				return func(t *testing.T, first *httptest.ResponseRecorder, _ []createProofRow) []createProofExpectedEvent {
					answer, body := createProofAnswer(t, first), request.Body.(map[string]any)
					actor := body["actor"].(model.Actor)
					return []createProofExpectedEvent{createProofEventFields("comment.created", "issue:"+request.Path["key"], map[string]any{
						"id": createProofAnswerID(t, answer, "id"), "issue_key": request.Path["key"], "body": body["body"],
						"author.kind": actor.Kind, "author.id": actor.ID,
					})}
				}
			},
		},
	}
}

// The tour of this route writes a requirement. A check also stores which requirements it serves.
func nodeOperationCreateProofFixtures() []createProofFixture {
	const route = "POST /api/v2/issues/{key}/node-operations"
	check := func(requirement string) map[string]any {
		return map[string]any{
			"op": "create", "kind": "check", "text": "Two writes at once keep their order.", "serves": []string{requirement},
			"fields": map[string]string{"negative_control": "Without the lock the second write comes first.", "when": "before_merge"},
		}
	}
	request := func(tour *testserver.RouteTour, issue apitest.TourIssue, operation map[string]any) (*testserver.RouteTour, testserver.TourRequest) {
		return tour, testserver.TourRequest{
			Path: map[string]string{"key": issue.Key}, Body: map[string]any{"ops": []map[string]any{operation}}, As: testserver.TourPerson("alice"),
		}
	}
	return []createProofFixture{
		{
			Route: route, Variant: "check-of-a-requirement", Status: http.StatusOK, Change: createProofChangedOperation,
			Stores: map[string]int{"graph_nodes/check": 1, "graph_tuples/serves": 1},
			Setup: func(t *testing.T, tour *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
				issue := tour.Issue(t)
				return request(tour, issue, check(createProofRequirement(t, tour, issue)))
			},
		},
		{
			Route: route, Variant: "check-that-serves-another-requirement", Status: http.StatusOK, Change: createProofChangedOperation,
			Stores: map[string]int{"graph_tuples/serves": 1},
			Setup: func(t *testing.T, tour *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
				issue := tour.Issue(t)
				first, second := createProofRequirement(t, tour, issue), createProofRequirement(t, tour, issue)
				node := createProofOperation(t, tour, issue, check(first))
				return request(tour, issue, map[string]any{"op": "set", "node": node, "serves": []string{first, second}})
			},
		},
	}
}

// createProofRequirement writes a requirement under a message of alice and gives its address.
func createProofRequirement(t *testing.T, tour *testserver.RouteTour, issue apitest.TourIssue) string {
	t.Helper()
	message := apitest.DecodeBody[model.Message](t, apitest.OutsidePerson("alice").Must(t, tour.Handler, http.MethodPost,
		"/api/v1/issues/"+issue.Key+"/messages", map[string]any{"body": "Every write keeps its order."}, http.StatusCreated))
	return createProofOperation(t, tour, issue, map[string]any{
		"op": "create", "kind": "requirement", "text": "Writes keep their order.", "under": "dispatch://" + issue.Key + "/message/" + message.ID,
	})
}

// createProofOperation writes one operation on the nodes of the issue and gives the address of its node.
func createProofOperation(t *testing.T, tour *testserver.RouteTour, issue apitest.TourIssue, operation map[string]any) string {
	t.Helper()
	answer := apitest.DecodeBody[struct {
		Nodes []struct {
			Address string `json:"address"`
		} `json:"nodes"`
	}](t, apitest.OutsidePerson("alice").Must(t, tour.Handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/node-operations",
		map[string]any{"ops": []map[string]any{operation}}, http.StatusOK))
	if len(answer.Nodes) != 1 {
		t.Fatalf("one operation answered %d nodes", len(answer.Nodes))
	}
	return answer.Nodes[0].Address
}

func createProofChangedObservation(t *testing.T, request testserver.TourRequest) testserver.TourRequest {
	t.Helper()
	body := maps.Clone(request.Body.(map[string]any))
	body["observed"] = "ok  \texample.com/m/p\t0.02s"
	request.Body = body
	return request
}

func createProofChangedOperation(t *testing.T, request testserver.TourRequest) testserver.TourRequest {
	t.Helper()
	body := maps.Clone(request.Body.(map[string]any))
	operation := maps.Clone(body["ops"].([]map[string]any)[0])
	if serves, _ := operation["serves"].([]string); operation["op"] == "set" {
		operation["serves"] = serves[1:]
	} else {
		operation["text"] = "The order of two writes is the order of their commits."
	}
	body["ops"], request.Body = []map[string]any{operation}, body
	return request
}
