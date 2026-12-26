//go:build testhooks

package api

import (
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func init() { addTourSteps("misc", miscTourSteps) }

func miscTourSteps() []tourStep {
	alice := tourPerson("alice")
	asAlice := func(query url.Values) func(*testing.T, *routeTour) tourRequest {
		return func(*testing.T, *routeTour) tourRequest { return tourRequest{Query: query, As: alice} }
	}
	groupMissing := []tourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.SessionGroupNotFound}}
	onGroup := func(body any) func(*testing.T, *routeTour) tourRequest {
		return func(t *testing.T, tour *routeTour) tourRequest {
			return tourRequest{Path: map[string]string{"id": tour.sessionGroup(t)}, Body: body, As: alice}
		}
	}
	window := func() (string, string) {
		return time.Now().Add(-time.Hour).UTC().Format(time.RFC3339), time.Now().Add(time.Minute).UTC().Format(time.RFC3339)
	}
	return []tourStep{
		{
			Method: http.MethodGet, Pattern: "/agents", Status: http.StatusOK,
			Setup: asAlice(url.Values{"limit": {"5"}}),
		},
		{
			Method: http.MethodGet, Pattern: "/agents/pods", Status: http.StatusOK,
			Setup: asAlice(url.Values{"id": {tourRecipient}}),
		},
		{
			Method: http.MethodGet, Pattern: "/agents/states", Status: http.StatusOK,
			Setup: asAlice(url.Values{"id": {tourRecipient}, "role": {"tour-role"}}),
		},
		{
			Method: http.MethodGet, Pattern: "/agents/{session_id}/answers", Status: http.StatusOK,
			Setup: func(*testing.T, *routeTour) tourRequest {
				from, to := window()
				return tourRequest{
					Path:  map[string]string{"session_id": tourRecipient},
					Query: url.Values{"from": {from}, "to": {to}, "max_chars": {"1000"}, "limit": {"10"}},
					As:    alice,
				}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/agents/{session_id}/stream/history", Status: http.StatusOK,
			Setup: func(_ *testing.T, tour *routeTour) tourRequest {
				tour.agentStream.SetHistory(plannerSessionID, "probe", agentstream.Frame(agentHistoryEmptyPage))
				return tourRequest{
					Path: map[string]string{"session_id": plannerSessionID}, Query: url.Values{"before": {"probe"}}, As: alice,
				}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/known-sessions", Status: http.StatusOK,
			Setup: asAlice(url.Values{"id": {tourRecipient, "session-nobody-recorded"}}),
		},
		{
			Method: http.MethodGet, Pattern: "/block-links", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				spec := "dispatch://" + tour.issue(t).Key + "/spec"
				return tourRequest{Query: url.Values{"from": {spec}, "to": {spec}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/reference-targets", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := "dispatch://" + tour.issue(t).Key
				return tourRequest{Query: url.Values{"ref": {issue, "dispatch://NOPE-1"}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/block-schema", Status: http.StatusOK,
			Setup: func(*testing.T, *routeTour) tourRequest { return tourRequest{} },
		},
		{
			Method: http.MethodGet, Pattern: "/openapi", Status: http.StatusOK,
			Setup: func(*testing.T, *routeTour) tourRequest { return tourRequest{} },
		},
		{
			Method: http.MethodGet, Pattern: "/search-results", Status: http.StatusOK,
			Setup: asAlice(url.Values{"q": {"toured issue"}}),
		},
		{
			Method: http.MethodGet, Pattern: "/search-results", Name: "narrowed to two kinds", Status: http.StatusOK,
			Setup: asAlice(url.Values{"q": {"toured issue"}, "kind": {"issue", "document"}}),
		},
		{
			Method: http.MethodGet, Pattern: "/search-results", Name: "several projects within a window", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				from, to := window()
				return tourRequest{Query: url.Values{
					"q": {"toured issue"}, "project": {tour.project(t), tour.project(t)}, "from": {from}, "to": {to},
				}, As: alice}
			},
		},
		{
			Method: http.MethodPost, Pattern: "/search-records/{id}/opened-hits", Status: http.StatusCreated,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				search, hit := tour.searchRecord(t)
				return tourRequest{
					Path: map[string]string{"id": search},
					Body: map[string]any{"kind": hit.Kind, "id": hit.ID, "rank": 1},
					As:   alice,
				}
			},
			Missing: []tourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.SearchRecordNotFound}},
		},
		{
			Method: http.MethodGet, Pattern: "/search-records", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				tour.searchRecord(t)
				from, to := window()
				return tourRequest{Query: url.Values{"from": {from}, "to": {to}, "real_callers": {"true"}, "limit": {"10"}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/search-records", Name: "the newest page below a position", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				tour.searchRecord(t)
				before := time.Now().Add(time.Minute).UTC().Format(time.RFC3339Nano) + "," + uuid.NewString()
				from, to := window()
				return tourRequest{Query: url.Values{"from": {from}, "to": {to}, "before": {before}, "source": {"/api/v2/search-results"}, "limit": {"2"}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/nodes", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				tour.comment(t, tour.issue(t))
				return tourRequest{Query: url.Values{"person": {"alice"}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/search-coverage", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				if _, err := embedqueue.Coverage(t.Context(), tour.database, ""); errors.Is(err, embedqueue.ErrCoverageNotFilled) {
					fillCoverageCounts(t, tour.database)
				}
				return tourRequest{As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/legion/admission-blocks", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				project := tour.project(t)
				nameLegionDaemon(t, tour.handler, project, "http://legion-tour.example:13370")
				seedLegionObservation(t, tour.database, project, legion.AdmissionKey, legion.FieldAdmission, `{"cap":2}`,
					time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC))
				return tourRequest{As: alice}
			},
		},
		{
			Method: http.MethodPost, Pattern: "/delivery-rank", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				first, second := tour.project(t), tour.project(t)
				lower := seedLegionIssue(t, tour.database, first, 1, "Issue lower on the board", "b", nil, "")
				higher := seedLegionIssue(t, tour.database, second, 1, "Issue higher on the board", "a", nil, "")
				return tourRequest{Body: deliveryRankOrderRequest{Issues: []string{lower, higher}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/going-actions", Status: http.StatusOK,
			Setup: asAlice(nil),
		},
		{
			Method: http.MethodGet, Pattern: "/going-actions", Name: "a page of it", Status: http.StatusOK,
			Setup: asAlice(url.Values{"limit": {"2"}, "offset": {"1"}}),
		},
		{
			Method: http.MethodPost, Pattern: "/going-requests", Status: http.StatusCreated,
			Setup: func(*testing.T, *routeTour) tourRequest {
				return tourRequest{Body: map[string]any{"words": "Which way does the tour go?"}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/going-requests/{id}/stream", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{Path: map[string]string{"id": tour.goingRequest(t)}, As: alice}
			},
			Missing: []tourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.GoingRequestNotFound}},
		},
		{
			Method: http.MethodPut, Pattern: "/going-requests/{id}/cancellation", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{Path: map[string]string{"id": tour.goingRequest(t)}, Body: map[string]string{"reason": "stopped"}, As: alice}
			},
			Missing: []tourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.GoingRequestNotFound}},
		},
		{
			Method: http.MethodPost, Pattern: "/going-runs", Status: http.StatusCreated,
			Setup: func(_ *testing.T, tour *routeTour) tourRequest {
				return tourRequest{Body: map[string]string{"words": "Which way does the tour go?"}, As: tourBearer(tour.personToken)}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/going-runs/{id}", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{Path: map[string]string{"id": tour.goingRun(t)}, As: tourBearer(tour.personToken)}
			},
			Missing: []tourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.GoingRunNotFound}},
		},
		{
			Method: http.MethodGet, Pattern: "/going-runs/{id}/plan", Status: http.StatusNotFound,
			Name: "the owner's run has no plan",
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				request := tourRequest{Path: map[string]string{"id": tour.goingRun(t)}, As: tourBearer(tour.personToken)}
				request.Body = map[string]string{"state": "stopped"}
				stop := tour.send(t, tour.requireMounted(t, http.MethodPut, "/going-runs/{id}/state"), request, "")
				if stop.Code != http.StatusOK {
					t.Fatalf("end tour run: status=%d body=%s", stop.Code, stop.Body)
				}
				request.Body = nil
				return request
			},
			Missing: []tourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.GoingRunNotFound}},
		},
		{
			Method: http.MethodPut, Pattern: "/going-runs/{id}/plan-review", Status: http.StatusOK,
			SetupIsolated: commandTourRun(false),
			Missing:       []tourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.GoingRunNotFound}},
		},
		{
			Method: http.MethodPut, Pattern: "/going-runs/{id}/reversal", Status: http.StatusOK,
			SetupIsolated: commandTourRun(true),
			Missing:       []tourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.GoingRunNotFound}},
		},
		{
			Method: http.MethodGet, Pattern: "/going-runs/{id}/events", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				request := tourRequest{Path: map[string]string{"id": tour.goingRun(t)}, As: tourBearer(tour.personToken)}
				request.Body = map[string]string{"state": "stopped"}
				stop := tour.send(t, tour.requireMounted(t, http.MethodPut, "/going-runs/{id}/state"), request, "")
				if stop.Code != http.StatusOK {
					t.Fatalf("end tour run: status=%d body=%s", stop.Code, stop.Body)
				}
				request.Body = nil
				return request
			},
			Missing: []tourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.GoingRunNotFound}},
		},
		{
			Method: http.MethodPut, Pattern: "/going-runs/{id}/state", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{
					Path: map[string]string{"id": tour.goingRun(t)},
					Body: map[string]string{"state": "stopped"},
					As:   tourBearer(tour.personToken),
				}
			},
			Missing: []tourMissing{{Param: "id", Value: uuid.NewString(), Code: apicode.GoingRunNotFound}},
		},
		{
			Method: http.MethodGet, Pattern: "/limit-set", Status: http.StatusOK,
			Setup: asAlice(nil),
		},
		{
			Method: http.MethodPost, Pattern: "/deploys", Status: http.StatusCreated,
			Setup: func(*testing.T, *routeTour) tourRequest {
				return tourRequest{Body: map[string]any{
					"repo": "acme/widgets", "program": "tour-" + uuid.NewString()[:8], "commit": tourDeployCommit,
				}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/deploys", Status: http.StatusOK,
			Setup: asAlice(url.Values{"repo": {"acme/widgets"}, "limit": {"5"}}),
		},
		{
			Method: http.MethodGet, Pattern: "/users", Status: http.StatusOK,
			Setup: asAlice(url.Values{"limit": {"5"}}),
		},
		{
			Method: http.MethodGet, Pattern: "/dashboard-builds", Status: http.StatusOK,
			Setup: asAlice(nil),
		},
		{
			Method: http.MethodGet, Pattern: "/source-maps/{file}", Status: http.StatusOK,
			Setup: func(*testing.T, *routeTour) tourRequest {
				return tourRequest{Path: map[string]string{"file": tourSourceMap}, As: alice}
			},
			Missing: []tourMissing{{Param: "file", Value: "index-unstored.js.map", Code: apicode.SourceMapNotFound}},
		},
		{
			Method: http.MethodGet, Pattern: "/request-keys/{key}/received", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				key := "tour-" + uuid.NewString()
				body, stop := tour.served.receiving.start(model.CanonicalLogin("alice"), key,
					io.NopCloser(strings.NewReader("arriving")), int64(len("arriving")))
				testcleanup.Add(t, stop)
				if _, err := io.CopyN(io.Discard, body, 3); err != nil {
					t.Fatal(err)
				}
				return tourRequest{Path: map[string]string{"key": key}, As: alice}
			},
		},
		{
			Method: http.MethodPost, Pattern: "/session-groups", Status: http.StatusCreated,
			Setup: func(*testing.T, *routeTour) tourRequest {
				return tourRequest{Body: map[string]any{
					"name": "tour group " + uuid.NewString(), "sessions": []string{"session-tour-" + uuid.NewString()},
				}, As: alice}
			},
		},
		{
			Method: http.MethodDelete, Pattern: "/session-groups/{id}", Status: http.StatusNoContent,
			Setup: onGroup(nil), Missing: groupMissing,
		},
		{
			Method: http.MethodPatch, Pattern: "/session-groups/{id}", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return onGroup(map[string]any{"name": "tour group " + uuid.NewString()})(t, tour)
			},
			Missing: groupMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/deploy-runs/{id}", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{Path: map[string]string{"id": tour.deployRun(t)}, As: alice}
			},
			Missing: []tourMissing{{Param: "id", Value: "999999", Code: apicode.DeployRunNotFound}},
		},
		{
			Method: http.MethodPost, Pattern: "/markdown-round-trips", Status: http.StatusOK,
			Setup: func(*testing.T, *routeTour) tourRequest {
				return tourRequest{Body: map[string]any{"markdown": "1. one\n1. two\n"}, As: alice}
			},
		},
		{
			Method: http.MethodPost, Pattern: "/markdown-file-round-trips", Status: http.StatusOK,
			Setup: func(*testing.T, *routeTour) tourRequest {
				return tourRequest{Body: map[string]any{"file": []byte("1. one\n1. two\n")}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/ci-verification", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				project, _, _ := strings.Cut(issue.Key, "-")
				setDefaultRepository(t, tour.handler, project, "acme/widgets")
				return tourRequest{Query: url.Values{
					"issue": {issue.Key}, "owner": {"acme"}, "repo": {"widgets"}, "number": {"17"},
					"sha": {"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
				}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/ci-reconcile-passes", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				endedCIPass(t, tour.database, uuid.NewString(), time.Minute, "complete")
				return tourRequest{Query: url.Values{"limit": {"5"}}, As: alice}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/covered-repositories", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				seedExec(t, tour.database, "a merged head of the tour", `
					insert into pull_request_heads (repo, number, head_sha, state)
					values ('acme/toured', 1, '0123456789abcdef0123456789abcdef01234567', 'merged')
					on conflict do nothing
				`)
				caller := newBrokerCaller(t)
				token := "a-tour-token-for-a-service-" + uuid.NewString()
				tour.brokerSays(token, personlessAccountToken(caller.jkt))
				return tourRequest{Query: url.Values{"limit": {"5"}}, As: tourCaller{Token: token, Broker: caller}}
			},
		},
		{
			Method: http.MethodGet, Pattern: "/access/projects/{key}/repositories", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{
					Path: map[string]string{"key": tour.project(t)},
					As:   tourBearer(tour.serviceTokens.mintAs(t, projectRepositoryReader)),
				}
			},
			Missing: []tourMissing{{Param: "key", Value: "NOPE", Code: apicode.ProjectNotFound}},
		},
		{
			Method: http.MethodGet, Pattern: "/projects/{key}/exclusion-roster", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				createTestProject(t, tour.handler, tourExclusionProject)
				caller := newBrokerCaller(t)
				token := "a-tour-roster-token-" + uuid.NewString()
				answer := readOnlyToken(caller.jkt)
				answer.Service, answer.Session = tourExclusionService, tourExclusionService
				tour.brokerTokens.Says(token, answer)
				return tourRequest{Path: map[string]string{"key": tourExclusionProject}, As: tourCaller{Token: token, Broker: caller}}
			},
			Missing: []tourMissing{{Param: "key", Value: "NOROSTER", Code: apicode.ProjectNotFound}},
		},
	}
}

func (tour *routeTour) goingRequest(t *testing.T) string {
	t.Helper()
	created := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v2/going-requests",
		map[string]any{"words": "Where does the tour end?"}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("ask a question: %d %s", created.Code, created.Body.String())
	}
	awaitBackgroundWrites(t, tour.served)
	return decodeBody[goingRequest](t, created).ID
}

func (tour *routeTour) goingRun(t *testing.T) string {
	t.Helper()
	created := tour.send(t, tour.requireMounted(t, http.MethodPost, "/going-runs"), tourRequest{
		Body: map[string]string{"words": "Where does the tour end?"},
		As:   tourBearer(tour.personToken),
	}, "")
	if created.Code != http.StatusCreated {
		t.Fatalf("create tour run: %d %s", created.Code, created.Body.String())
	}
	return decodeBody[struct{ ID string }](t, created).ID
}

func commandTourRun(ended bool) func(*testing.T) (*routeTour, tourRequest) {
	return func(t *testing.T) (*routeTour, tourRequest) {
		t.Helper()
		w := newCommandWitness(t)
		issue := createTestIssue(t, w.alice, commandWitnessProject, "Original tour title")
		path, client := w.propose(t, "Rename the issue on the tour", e4Rename(t, issue, "Approved tour title"))
		plan := w.readPlan(t, path)
		ticked := true
		request := tourRequest{
			Path: map[string]string{"id": plan.Run},
			As:   tourCaller{Cookie: w.aliceCookie},
			Body: goingReviewInput{Decision: "approve", Plan: plan.Number, Version: plan.Version,
				Rows: []goingplan.Tick{{Row: 0, Tick: &ticked}}},
		}
		if ended {
			approved := w.review(t, path, plan, commandTick{Row: 0, Tick: true})
			requireCommandStatus(t, "approve the tour's plan before reversal", approved, http.StatusOK)
			applyCommandRows(t, client, plan.Run, []int{0})
			request.Body = nil
		}
		return &routeTour{handler: w.handler, database: w.db, served: w.server, routes: tourRouteIndex(w.server)}, request
	}
}

func testCommandSignInReplays(t *testing.T) {
	for _, tc := range []struct {
		name, pattern string
		ended         bool
	}{
		{"plan-review", "/going-runs/{id}/plan-review", false},
		{"reversal", "/going-runs/{id}/reversal", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, tokenFirst := range []bool{true, false} {
				order := "signed-in-first"
				if tokenFirst {
					order = "token-first"
				}
				t.Run(order, func(t *testing.T) {
					tour, signed := commandTourRun(tc.ended)(t)
					route := tour.requireMounted(t, http.MethodPut, tc.pattern)
					token := refusalCommandPersonalToken(t, tour, signed)
					key := uuid.NewString()
					refuseToken := func() {
						t.Helper()
						response := tour.send(t, route, token, key)
						if code, _ := refusalOf(t, response); response.Code != http.StatusForbidden ||
							code != apicode.OAuthScopeRequired.Name() || replayed(response) {
							t.Fatalf("personal token: status=%d body=%s replayed=%v, want a fresh 403 %s",
								response.Code, response.Body.String(), replayed(response), apicode.OAuthScopeRequired.Name())
						}
					}
					if tokenFirst {
						refuseToken()
						var claimed bool
						if err := tour.database.Pool.QueryRow(t.Context(), `select exists (
							select 1 from request_keys where idempotency_key = $1
						)`, key).Scan(&claimed); err != nil || claimed {
							t.Fatalf("a token refusal must leave the key unclaimed: claimed=%v, err=%v", claimed, err)
						}
					}
					first := tour.send(t, route, signed, key)
					if first.Code != http.StatusOK || replayed(first) {
						t.Fatalf("signed-in write: status=%d body=%s replayed=%v, want a fresh 200",
							first.Code, first.Body.String(), replayed(first))
					}
					events := tour.eventCount(t, "", "")
					if !tokenFirst {
						refuseToken()
					}
					if tc.ended && !tokenFirst {
						sending := tour.request(t, route, signed, key)
						sending.Body = io.NopCloser(strings.NewReader(""))
						bad := tour.serve(sending)
						if code, _ := refusalOf(t, bad); bad.Code != http.StatusBadRequest ||
							code != apicode.GoingPlanReviewInput.Name() || replayed(bad) {
							t.Fatalf("reversal with an empty supplied reader: status=%d body=%s replayed=%v, want a fresh 400 %s",
								bad.Code, bad.Body.String(), replayed(bad), apicode.GoingPlanReviewInput.Name())
						}
					}
					again := tour.send(t, route, signed, key)
					if again.Code != first.Code || !replayed(again) || again.Body.String() != first.Body.String() {
						t.Fatalf("signed-in replay: status=%d body=%s replayed=%v, want first 200 body %s replayed",
							again.Code, again.Body.String(), replayed(again), first.Body.String())
					}
					if after := tour.eventCount(t, "", ""); after != events {
						t.Fatalf("refusals and signed-in replay appended %d events, want none", after-events)
					}
				})
			}
		})
	}
}
func (tour *routeTour) sessionGroup(t *testing.T) string {
	t.Helper()
	created := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/delivery/session-groups", map[string]any{
		"name": "tour group " + uuid.NewString(), "sessions": []string{"session-tour-" + uuid.NewString()},
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create a session group: %d %s", created.Code, created.Body.String())
	}
	return decodeBody[delivery.SessionGroup](t, created).ID
}

func (tour *routeTour) searchRecord(t *testing.T) (string, displaymodel.SearchResult) {
	t.Helper()
	tour.issue(t)
	response := dispatchRequest(t, tour.handler, http.MethodGet, "/api/v2/search-results?q=toured+issue", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("search the toured issues: %d %s", response.Code, response.Body.String())
	}
	answer := decodeBody[searchResultsV2](t, response)
	if answer.SearchID == "" || len(answer.Items) == 0 {
		t.Fatalf("the search of the toured issues answered search_id %q and %d hits, want an id and a hit", answer.SearchID, len(answer.Items))
	}
	awaitBackgroundWrites(t, tour.served)
	return answer.SearchID, answer.Items[0]
}

func (tour *routeTour) deployRun(t *testing.T) string {
	t.Helper()
	ctx := t.Context()
	if _, err := delivery.PutSettings(ctx, tour.database.Pool, delivery.DeliverySettings{
		DeployRepo: "acme/widgets", DeployWorkflowPath: ".github/workflows/deploy.yml",
		ProductionJobNames: []string{"release"}, PRChecksWorkflowPath: ".github/workflows/pr-checks.yml",
		PopulationAuthors: []string{"octocat"},
	}, model.Actor{Kind: "system", ID: "tour"}); err != nil {
		t.Fatalf("configure delivery: %v", err)
	}
	start := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	if err := delivery.UpsertRun(ctx, tour.database.Pool, delivery.DeliveryRun{
		Repo: "acme/widgets", RunID: tourDeployRun, Kind: delivery.DeliveryRunKindDeploy, HeadSHA: "abc",
		HeadCommitAt: start, StartedAt: start, URL: "https://github.com/acme/widgets/actions/runs/7",
		HeadBranch: new("main"), Event: new("push"),
	}); err != nil {
		t.Fatalf("record a deploy run: %v", err)
	}
	if err := delivery.UpsertRunJobs(ctx, tour.database.Pool, "acme/widgets", tourDeployRun, nil, []delivery.DeliveryRunJob{{
		Repo: "acme/widgets", RunID: tourDeployRun, Name: "release", StartedAt: new(start),
		CompletedAt: new(start.Add(time.Minute)), Conclusion: new(delivery.DeliveryJobConclusionSuccess),
	}}, delivery.ListedAfterEnd(nil)); err != nil {
		t.Fatalf("record the run's job: %v", err)
	}
	return "7"
}
