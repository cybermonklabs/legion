//go:build testhooks

package issues_test

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
)

//nolint:paralleltest // it installs a process-wide block schema.
func TestDirectSchemaRouteCensusCommitsNothingAfterTwoMoves(t *testing.T) {
	routes := map[string]bool{
		"POST /api/v2/issues/{key}/comments":                  false,
		"POST /api/v2/artifacts/{id}/comments":                false,
		"PATCH /api/v2/comments/{id}":                         false,
		"PUT /api/v2/comments/{id}/body":                      false,
		"POST /api/v2/comments/{id}/replies":                  false,
		"POST /api/v2/issues/{key}/messages":                  false,
		"POST /api/v2/agents/{session_id}/messages":           false,
		"POST /api/v2/agents/{session_id}/comments":           false,
		"POST /api/v2/comments/{id}/direct-replies":           false,
		"PATCH /api/v2/messages/{id}":                         false,
		"POST /api/v2/messages/{id}/replies":                  false,
		"POST /api/v2/broadcasts":                             false,
		"POST /api/v2/definitions":                            false,
		"POST /api/v2/issues/{key}/asks":                      false,
		"POST /api/v2/artifacts/{id}/asks":                    false,
		"PATCH /api/v2/asks/{id}":                             false,
		"PUT /api/v2/asks/{id}/state":                         false,
		"PUT /api/v2/issues/{key}/decisions/{block_id}/state": false,
		"POST /api/v2/issues/{key}/results":                   false,
		"POST /api/v2/issues/{key}/result-carries":            false,
		"POST /api/v2/issues/{key}/notice-comments":           false,
		"POST /api/v2/issues/{key}/node-operations":           false,
		"POST /api/v2/issues/{key}/parent-approvals":          false,
		"POST /api/v2/artifacts/{id}/reviews":                 false,
		"POST /api/v2/artifacts/{id}/approval-requests":       false,
		"PUT /api/v2/issues/{key}/runs/{run}/reports":         false,
		"PUT /api/v2/issues/{key}/state":                      false,
	}
	refusals := map[string]string{
		"PATCH /api/v2/asks/{id}: the reword of an answered ask":                                         "ASK_NOT_OPEN",
		"POST /api/v2/issues/{key}/asks: on a closed issue":                                              "ISSUE_CLOSED",
		"POST /api/v2/issues/{key}/asks: with two equal labels":                                          "INVALID_ASK",
		"PUT /api/v2/asks/{id}/state: the second answer of an answered ask":                              "ASK_ANSWERED",
		"POST /api/v2/artifacts/{id}/approval-requests: another summary while the human has the request": "APPROVAL_WAITS_ON_HUMAN",
	}
	notice := testserver.TourStep{
		Method: http.MethodPost, Pattern: "/issues/{key}/notice-comments", Status: http.StatusCreated,
		Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
			issue := tour.Issue(t)
			project := projectOfKey(t, issue.Key)
			request := testserver.OutageByItsDaemon(t, tour, project, map[string]any{
				"body": "A toured notice.\n\n<!-- legion-outbox:7 -->", "actor": apitest.DaemonSessionOf(project),
			})
			request.Path = map[string]string{"key": issue.Key}
			return request
		},
	}
	steps, refused := 0, 0
	for _, step := range append(testserver.TourSteps(), notice) {
		if _, held := routes[step.Route()]; !held {
			continue
		}
		if step.Route() == "PATCH /api/v2/asks/{id}" && step.Status < http.StatusBadRequest && step.Name != "a reword" {
			continue
		}
		t.Run(step.NameMethod(), func(t *testing.T) {
			pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
			tour := testserver.NewRouteTour(t)
			route := tour.StepRoute(t, step)
			tour, request := step.SetupMethod(t, tour)
			testserver.AwaitBackgroundWrites(t, tour.Served)
			testserver.AwaitSettledDocuments(t, tour.Database)
			testserver.AwaitRelayAndOutboxIdle(t, tour.Database)
			if _, err := tour.Database.Pool.Exec(t.Context(), `update agent_tokens set last_used_at = now()`); err != nil {
				t.Fatal(err)
			}
			sending := tour.Request(t, route, request, "")
			proof, carried := apitest.DpopProofOf(t, sending)
			before := apitest.DatabaseFingerprint(t, tour.Database)
			proofs, owners, sessions := apitest.DpopProofRows(t, tour.Database), apitest.SessionOwnerRows(t, tour.Database), apitest.AgentSessionRows(t, tour.Database)
			schema := pmdoc.ServedSchema()
			checks := apitest.InstallAtDirectCommit(t, pmdoctest.CalloutKindCreatableSince(t, 1), pmdoctest.CalloutKindCreatableSince(t, 2))
			response := tour.Serve(sending)
			docs.OnTransactionSchemaCheckForTest(nil)
			wantStatus, wantCode, wantChecks := http.StatusServiceUnavailable, "DOC_SERVICE_UNAVAILABLE", 2
			if step.Status >= http.StatusBadRequest {
				var held bool
				wantStatus = step.Status
				if wantCode, held = refusals[step.NameMethod()]; !held {
					t.Fatalf("no exact base refusal recorded for %s", step.NameMethod())
				}
				wantChecks = 0
			}
			if code, _ := testserver.RefusalOf(t, response); response.Code != wantStatus || code != wantCode {
				t.Fatalf("schema refusal=%d %s, want %d %s", response.Code, response.Body.String(), wantStatus, wantCode)
			}
			if *checks != wantChecks {
				t.Fatalf("the write reached %d commit checks, want %d", *checks, wantChecks)
			}
			if wantChecks == 0 && pmdoc.ServedSchema() != schema {
				t.Fatal("the existing input refusal installed a schema despite reaching no commit")
			}
			testserver.AwaitBackgroundWrites(t, tour.Served)
			testserver.AwaitRelayAndOutboxIdle(t, tour.Database)
			after := apitest.DatabaseFingerprint(t, tour.Database)
			apitest.AllowTheUseOf(tour.WriterSession(request), before, after, sessions, apitest.AgentSessionRows(t, tour.Database))
			for _, problem := range apitest.RefusedWriteProblems(before, after, proofs, apitest.DpopProofRows(t, tour.Database),
				owners, apitest.SessionOwnerRows(t, tour.Database), proof, carried, tour.ExpectedTie(request.As.Token)) {
				t.Error(problem)
			}
			if wantChecks == 0 {
				delete(refusals, step.NameMethod())
				refused++
			} else {
				routes[step.Route()] = true
				steps++
			}
		})
	}
	for route, reached := range routes {
		if !reached {
			t.Errorf("no existing route-tour step exercised %s at its schema commit", route)
		}
	}
	for name := range refusals {
		t.Errorf("no existing route-tour step exercised the preserved refusal %s", name)
	}
	t.Logf("exercised %d schema-dependent write arms across %d mounted routes and preserved %d pre-commit refusal arms", steps, len(routes), refused)
}
