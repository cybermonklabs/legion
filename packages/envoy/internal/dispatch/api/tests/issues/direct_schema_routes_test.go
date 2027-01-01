//go:build testhooks

package issues_test

import (
	"maps"
	"net/http"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
)

// The census has two parts because one test of all its rows comes to the cap of 60 s that a test has.
//
//nolint:paralleltest // pmdoctest.UseBlockSchema, which runDirectSchemaPart calls, sets the schema of the whole process.
func TestDirectSchemaRouteCensusAnswersAfterTwoInstallsAsWithNonePart1(t *testing.T) {
	runDirectSchemaPart(t)
}

//nolint:paralleltest // pmdoctest.UseBlockSchema, which runDirectSchemaPart calls, sets the schema of the whole process.
func TestDirectSchemaRouteCensusAnswersAfterTwoInstallsAsWithNonePart2(t *testing.T) {
	runDirectSchemaPart(t)
}

func TestTheDirectSchemaRouteCensusPartsHoldEveryRow(t *testing.T) {
	t.Parallel()
	want, ran := map[string]int{}, map[string]int{}
	for _, step := range directSchemaSteps() {
		want[step.NameMethod()]++
	}
	committing, refused := map[string]bool{}, map[string]bool{}
	for _, part := range directSchemaParts() {
		for _, step := range part {
			ran[step.NameMethod()]++
			if step.Status >= http.StatusBadRequest {
				refused[step.NameMethod()] = true
			} else {
				committing[step.Route()] = true
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(want)) {
		if ran[name] != want[name] {
			t.Errorf("the parts run the row %s %d times, want %d", name, ran[name], want[name])
		}
	}
	for _, route := range directSchemaRoutes {
		if !committing[route] {
			t.Errorf("no row of the parts takes %s to its schema commit", route)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(directSchemaRefusals)) {
		if !refused[name] {
			t.Errorf("no row of the parts sends the preserved refusal %s", name)
		}
	}
}

var directSchemaRoutes = []string{
	"POST /api/v2/issues/{key}/comments",
	"POST /api/v2/artifacts/{id}/comments",
	"PATCH /api/v2/comments/{id}",
	"PUT /api/v2/comments/{id}/body",
	"POST /api/v2/comments/{id}/replies",
	"POST /api/v2/issues/{key}/messages",
	"POST /api/v2/agents/{session_id}/messages",
	"PATCH /api/v2/messages/{id}",
	"POST /api/v2/messages/{id}/replies",
	"POST /api/v2/broadcasts",
	"POST /api/v2/definitions",
	"POST /api/v2/issues/{key}/asks",
	"POST /api/v2/artifacts/{id}/asks",
	"PATCH /api/v2/asks/{id}",
	"PUT /api/v2/asks/{id}/state",
	"PUT /api/v2/issues/{key}/decisions/{block_id}/state",
	"POST /api/v2/issues/{key}/results",
	"POST /api/v2/issues/{key}/result-carries",
	"POST /api/v2/issues/{key}/notice-comments",
	"POST /api/v2/issues/{key}/node-operations",
	"POST /api/v2/issues/{key}/parent-approvals",
	"POST /api/v2/artifacts/{id}/reviews",
	"POST /api/v2/artifacts/{id}/approval-requests",
	"PUT /api/v2/issues/{key}/runs/{run}/reports",
	"PUT /api/v2/issues/{key}/state",
}

var directSchemaRefusals = map[string]string{
	"PATCH /api/v2/asks/{id}: the reword of an answered ask":                                         "ASK_NOT_OPEN",
	"POST /api/v2/issues/{key}/asks: on a closed issue":                                              "ISSUE_CLOSED",
	"POST /api/v2/issues/{key}/asks: with two equal labels":                                          "INVALID_ASK",
	"PUT /api/v2/asks/{id}/state: the second answer of an answered ask":                              "ASK_ANSWERED",
	"POST /api/v2/artifacts/{id}/approval-requests: another summary while the human has the request": "APPROVAL_WAITS_ON_HUMAN",
}

// directSchemaParts is the rows of each part, by the name of the test that sends them.
func directSchemaParts() map[string][]testserver.TourStep {
	steps := directSchemaSteps()
	middle := len(steps) / 2
	return map[string][]testserver.TourStep{
		"TestDirectSchemaRouteCensusAnswersAfterTwoInstallsAsWithNonePart1": steps[:middle],
		"TestDirectSchemaRouteCensusAnswersAfterTwoInstallsAsWithNonePart2": steps[middle:],
	}
}

func directSchemaSteps() []testserver.TourStep {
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
	var steps []testserver.TourStep
	for _, step := range append(testserver.TourSteps(), notice) {
		if !slices.Contains(directSchemaRoutes, step.Route()) {
			continue
		}
		if step.Route() == "PATCH /api/v2/asks/{id}" && step.Status < http.StatusBadRequest && step.Name != "a reword" {
			continue
		}
		steps = append(steps, step)
	}
	return steps
}

func runDirectSchemaPart(t *testing.T) {
	t.Helper()
	steps, named := directSchemaParts()[t.Name()]
	if !named {
		t.Fatalf("directSchemaParts names no rows for %s", t.Name())
	}
	for _, step := range steps {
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
			if step.Status < http.StatusBadRequest {
				if response.Code != step.Status {
					t.Fatalf("the write two installs overtook answered %d %s, want %d", response.Code, response.Body.String(), step.Status)
				}
				if got := checks.Load(); got < 3 {
					t.Fatalf("the write reached %d commit checks, want a third attempt after its second install", got)
				}
				return
			}
			wantCode, held := directSchemaRefusals[step.NameMethod()]
			if !held {
				t.Fatalf("no refusal is recorded for %s", step.NameMethod())
			}
			if code, _ := testserver.RefusalOf(t, response); response.Code != step.Status || code != wantCode {
				t.Fatalf("refusal=%d %s, want %d %s", response.Code, response.Body.String(), step.Status, wantCode)
			}
			if got := checks.Load(); got != 0 || pmdoc.ServedSchema() != schema {
				t.Fatalf("the refused input reached %d commit checks, schema moved=%t; want no commit", got, pmdoc.ServedSchema() != schema)
			}
			testserver.AwaitBackgroundWrites(t, tour.Served)
			testserver.AwaitRelayAndOutboxIdle(t, tour.Database)
			after := apitest.DatabaseFingerprint(t, tour.Database)
			apitest.AllowTheUseOf(tour.WriterSession(request), before, after, sessions, apitest.AgentSessionRows(t, tour.Database))
			for _, problem := range apitest.RefusedWriteProblems(before, after, proofs, apitest.DpopProofRows(t, tour.Database),
				owners, apitest.SessionOwnerRows(t, tour.Database), proof, carried, tour.ExpectedTie(request.As.Token)) {
				t.Error(problem)
			}
		})
	}
}

//nolint:paralleltest // it installs a process-wide block schema.
func TestDocumentStepRoutesAnswerAfterFourInstallsAsWithNone(t *testing.T) {
	reached := map[string]bool{
		"POST /api/v2/issues":                           false,
		"POST /api/v2/issues/{key}/parent-approvals":    false,
		"POST /api/v2/artifacts/{id}/approval-requests": false,
	}
	for _, step := range testserver.TourSteps() {
		if _, held := reached[step.Route()]; !held || step.Status != http.StatusCreated {
			continue
		}
		t.Run(step.NameMethod(), func(t *testing.T) {
			pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
			tour := testserver.NewRouteTour(t)
			route := tour.StepRoute(t, step)
			tour, request := step.SetupMethod(t, tour)
			testserver.AwaitBackgroundWrites(t, tour.Served)
			testserver.AwaitSettledDocuments(t, tour.Database)
			first, second := pmdoctest.CalloutKindCreatableSince(t, 1), pmdoctest.CalloutKindCreatableSince(t, 2)
			checks := apitest.InstallAtDocumentCheck(t, tour.Docs, first, second, first, second)
			response := tour.Serve(tour.Request(t, route, request, ""))
			tour.Docs.OnWriteSchemaCheckForTest(nil)
			if response.Code != step.Status {
				t.Fatalf("the write four installs overtook answered %d %s, want %d", response.Code, response.Body.String(), step.Status)
			}
			if got := checks.Load(); got < 5 {
				t.Fatalf("the write's document steps made %d schema checks, want one after the fourth install", got)
			}
			reached[step.Route()] = true
		})
	}
	for route, held := range reached {
		if !held {
			t.Errorf("no route-tour step reached a document step of %s", route)
		}
	}
}
