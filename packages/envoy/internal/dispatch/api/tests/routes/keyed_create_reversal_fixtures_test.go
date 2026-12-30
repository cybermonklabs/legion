//go:build testhooks

package routes_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// createProofLanded has a command run make one change that alice approved, and returns the request that takes it back.
func createProofLanded(t *testing.T, tour *testserver.RouteTour, tool string, arguments map[string]any) testserver.TourRequest {
	t.Helper()
	w := testserver.CommandWitness{Db: tour.Database, Handler: tour.Handler, Server: createProofEventServer(t, tour),
		Alice: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.Header.Set(identity.UserHeader, "alice")
			tour.Handler.ServeHTTP(w, r.WithContext(t.Context()))
		})}
	path, client := w.Propose(t, "Make the one change", agentwire.PlanChange{Tool: tool, Arguments: apitest.CommandJSON(t, arguments)})
	plan := w.ReadPlan(t, path)
	apitest.RequireCommandStatus(t, "approve the change", w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true}), http.StatusOK)
	apitest.ApplyCommandRows(t, client, plan.Run, []int{0})
	return testserver.TourRequest{Path: map[string]string{"id": plan.Run}, As: testserver.TourPerson("alice")}
}

// createProofReversed is what a reversal's case knows of the issue that the run changed.
type createProofReversed struct {
	issue  apitest.TourIssue
	target string
	held   createProofDocument
}

type createProofReversalCase struct {
	variant, field string
	undone         bool
	stores         map[string]int
	setup          func(*testing.T, *createProofReversed) (*testserver.RouteTour, testserver.TourRequest)
	typed          func(*testing.T, *testserver.RouteTour, *createProofReversed)
	expect         func(*testing.T, *testserver.RouteTour, *createProofReversed) createProofEventBuilder
}

func (reversal createProofReversalCase) fixture() createProofFixture {
	reversed := &createProofReversed{}
	fixture := createProofFixture{
		Route: "PUT /api/v2/going-runs/{id}/reversal", Variant: reversal.variant, Status: http.StatusOK, Stores: reversal.stores,
		Setup: func(t *testing.T, _ *testserver.RouteTour) (*testserver.RouteTour, testserver.TourRequest) {
			return reversal.setup(t, reversed)
		},
		Names: func(*testing.T, *testserver.RouteTour, testserver.TourRequest) map[string]string {
			return map[string]string{"item": reversed.issue.Key, "target": reversed.target}
		},
		Before: func(_ *testing.T, _ *testserver.RouteTour, request testserver.TourRequest) func(*testing.T, *httptest.ResponseRecorder, []createProofRow, []createProofEvent) {
			return func(t *testing.T, first *httptest.ResponseRecorder, _ []createProofRow, _ []createProofEvent) {
				answer := apitest.DecodeBody[goingplan.Undo](t, first)
				if answer.Run != request.Path["id"] || len(answer.Lines) != 1 || len(answer.Lines[0].Fields) != 1 ||
					answer.Lines[0].Fields[0].Field != reversal.field || answer.Lines[0].Fields[0].OK != reversal.undone {
					t.Errorf("the reversal answered %+v, want the one field %s with ok=%v", answer, reversal.field, reversal.undone)
				}
			}
		},
		ExpectEvents: func(t *testing.T, tour *testserver.RouteTour, _ testserver.TourRequest) createProofEventBuilder {
			return reversal.expect(t, tour, reversed)
		},
	}
	if reversal.typed != nil {
		fixture.Typed = func(t *testing.T, tour *testserver.RouteTour) { reversal.typed(t, tour, reversed) }
	}
	return fixture
}

func createProofPatched(t *testing.T, tour *testserver.RouteTour, issue string, body map[string]any) {
	t.Helper()
	apitest.OutsidePerson("alice").Must(t, tour.Handler, http.MethodPatch, "/api/v2/issues/"+issue, body, http.StatusOK)
}

// Each of these runs took something away or changed an issue's status, so the reversal stores a row.
func reversalCreateProofFixtures() []createProofFixture {
	var fixtures []createProofFixture
	for _, reversal := range slices.Concat(givenBackReversals(), keptIssueReversals(), openedIssueReversals()) {
		fixtures = append(fixtures, reversal.fixture())
	}
	return fixtures
}

func givenBackReversals() []createProofReversalCase {
	gives := func(field string, value func(target string) map[string]any) func(*testing.T, *testserver.RouteTour, *createProofReversed) createProofEventBuilder {
		return func(_ *testing.T, _ *testserver.RouteTour, reversed *createProofReversed) createProofEventBuilder {
			return createProofEventList(createProofEventFields("issue.updated", "issue:"+reversed.issue.Key,
				apitest.WithFields(map[string]any{"key": reversed.issue.Key, "changed": []string{field}}, value(reversed.target))))
		}
	}
	return []createProofReversalCase{
		{
			variant: "gives-back-a-blocker", field: "blocked_by", undone: true, stores: map[string]int{"issue_links": 1},
			setup: func(t *testing.T, reversed *createProofReversed) (*testserver.RouteTour, testserver.TourRequest) {
				tour := createProofLiveTour(t)
				reversed.issue, reversed.target = tour.Issue(t), tour.Issue(t).Key
				createProofPatched(t, tour, reversed.issue.Key, map[string]any{"needs_add": []string{reversed.target}})
				return tour, createProofLanded(t, tour, "dispatch_issue_blocker_remove", map[string]any{"issue": reversed.issue.Key, "blocked_by": []string{reversed.target}})
			},
			expect: gives("blocked_by", func(target string) map[string]any { return map[string]any{"blocked_by": []string{target}} }),
		},
		{
			variant: "gives-back-an-external-link", field: "external_links", undone: true, stores: map[string]int{"issue_external_links": 1},
			setup: func(t *testing.T, reversed *createProofReversed) (*testserver.RouteTour, testserver.TourRequest) {
				tour := createProofLiveTour(t)
				reversed.issue, reversed.target = tour.Issue(t), "https://example.com/keyed-create/"+uuid.NewString()
				createProofPatched(t, tour, reversed.issue.Key, map[string]any{"external_links": []map[string]string{{"url": reversed.target, "kind": "url"}}})
				return tour, createProofLanded(t, tour, "dispatch_issue_update", map[string]any{"issue": reversed.issue.Key, "external_links": []any{}})
			},
			expect: gives("external_links", func(target string) map[string]any {
				return map[string]any{"external_links": []map[string]string{{"url": target, "kind": "url"}}}
			}),
		},
		{
			variant: "gives-back-a-component", field: "components", undone: true, stores: map[string]int{"issue_component_members": 1},
			setup: func(t *testing.T, reversed *createProofReversed) (*testserver.RouteTour, testserver.TourRequest) {
				tour, issue := createProofComponentTour(t)
				reversed.issue, reversed.target = issue, "keyed-import"
				createProofPatched(t, tour, issue.Key, map[string]any{"components": map[string]any{"mode": "explicit", "ids": []string{reversed.target}}})
				return tour, createProofLanded(t, tour, "dispatch_issue_update", map[string]any{"issue": issue.Key, "components": map[string]any{"mode": "inherit"}})
			},
			expect: gives("components", func(target string) map[string]any {
				return map[string]any{"components.mode": "explicit", "components.ids": []string{target}}
			}),
		},
	}
}

// The reversal of a create closes the issue. The close first settles the question that stands in its
// document, and an issue that has something newer than the run stays open.
func keptIssueReversals() []createProofReversalCase {
	var reversals []createProofReversalCase
	for _, bySession := range []bool{false, true} {
		variant, stores := "keeps-a-created-issue-over-an-unsettled-question", map[string]int{"asks": 1, "artifact_versions": 1}
		if bySession {
			variant, stores = variant+"-of-a-session", map[string]int{"asks": 1, "ask_followers": 1}
		}
		reversals = append(reversals, createProofReversalCase{
			variant: variant, field: "status", stores: stores,
			setup: func(t *testing.T, reversed *createProofReversed) (*testserver.RouteTour, testserver.TourRequest) {
				tour := createProofLiveTour(t)
				request := createProofLanded(t, tour, "dispatch_issue", map[string]any{"project": tour.Project(t), "title": "An issue that a run opened"})
				if err := tour.Database.Pool.QueryRow(t.Context(), `select effect->>'item' from going_plan_landings where run_id = $1::uuid`, request.Path["id"]).Scan(&reversed.issue.Key); err != nil {
					t.Fatal(err)
				}
				reversed.issue.Document = createProofPrimaryDocument(t, tour, reversed.issue.Key)
				return tour, request
			},
			typed: func(t *testing.T, tour *testserver.RouteTour, reversed *createProofReversed) {
				createProofUnsettledQuestion(t, tour, reversed.issue.Document, bySession)
			},
			expect: func(t *testing.T, tour *testserver.RouteTour, reversed *createProofReversed) createProofEventBuilder {
				document := createProofCaptureDocument(t, tour, reversed.issue.Document, "", "")
				return func(_ *testing.T, _ *httptest.ResponseRecorder, rows []createProofRow) []createProofExpectedEvent {
					asked := []createProofExpectedEvent{createProofBlockAskEvent(rows, document.Owner, reversed.issue.Document)}
					if bySession {
						return asked
					}
					return slices.Insert(asked, 0, createProofVersionEvent(document, false, nil))
				}
			},
		})
	}
	return reversals
}

func openedIssueReversals() []createProofReversalCase {
	reversals := []createProofReversalCase{{
		variant: "opens-a-child-under-a-closed-parent", field: "status", undone: true, stores: map[string]int{"comments": 1},
		setup: func(t *testing.T, reversed *createProofReversed) (*testserver.RouteTour, testserver.TourRequest) {
			handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
				ParentStatusRuleProjects: []string{apitest.RuleProject}, DocumentClock: clocktest.New(time.Now()),
			})
			apitest.CreateTestProject(t, handler, apitest.RuleProject)
			tour, rig := &testserver.RouteTour{Handler: handler, Database: database, Served: served}, testserver.RuleRig{Handler: handler, Database: database}
			reversed.target = rig.File(t, "Parent opened again with its child", "in_progress", "")
			reversed.issue.Key = rig.File(t, "Child that a run closed", "todo", reversed.target)
			request := createProofLanded(t, tour, "dispatch_issue_update", map[string]any{"issue": reversed.issue.Key, "status": "done"})
			apitest.SetIssueStatus(t, handler, reversed.target, "done")
			return tour, request
		},
		expect: func(t *testing.T, tour *testserver.RouteTour, reversed *createProofReversed) createProofEventBuilder {
			child, parent, revision := reversed.issue.Key, reversed.target, createProofRankRevision(t, tour, apitest.RuleProject)
			return func(t *testing.T, _ *httptest.ResponseRecorder, created []createProofRow) []createProofExpectedEvent {
				words := "Dispatch moved this issue from `done` to `in_progress` in the write that reopened " + child +
					" below it. Dispatch keeps a parent's status in line with its children's: a closed issue has no open issue below it."
				return []createProofExpectedEvent{
					createProofEventFields("issue.updated", "issue:"+child, map[string]any{"key": child, "status": "todo", "closed_at": nil}),
					createProofEventFields("child.status", "issue:"+parent, map[string]any{"child_key": child, "from": "done", "to": "todo"}),
					createProofEventFields("issue.updated", "issue:"+parent, map[string]any{"key": parent, "status": "in_progress", "closed_at": nil}),
					createProofNewCommentEvent(t, created, parent, words, model.Actor{Kind: "system", ID: "parent-status-rule"}),
					createProofRankOrderEvent(apitest.RuleProject, revision, createProofWaitingIssues(t, tour, apitest.RuleProject)),
				}
			}
		},
	}}
	for _, approved := range []bool{false, true} {
		variant, stores := "opens-an-issue-with-a-question-block", map[string]int{"artifact_versions": 1, "doc_updates": 1}
		if approved {
			variant += "-carries-the-approval"
			stores["artifact_reviews"] = 1
		}
		var ask string
		reversals = append(reversals, createProofReversalCase{
			variant: variant, field: "status", undone: true, stores: stores,
			setup: func(t *testing.T, reversed *createProofReversed) (*testserver.RouteTour, testserver.TourRequest) {
				tour := createProofLiveTour(t)
				reversed.issue = tour.Issue(t)
				createProofPatched(t, tour, reversed.issue.Key, map[string]any{"status": "todo"})
				ask = tour.QuestionBlock(t, reversed.issue)
				testserver.AwaitSettled(t, tour.Database, reversed.issue.Document)
				if approved {
					reversed.held.newest(t, tour)
					reversed.held.Approve(t, tour)
				}
				request := createProofLanded(t, tour, "dispatch_issue_update", map[string]any{"issue": reversed.issue.Key, "status": "done"})
				testserver.AwaitSettled(t, tour.Database, reversed.issue.Document)
				return tour, request
			},
			expect: func(t *testing.T, tour *testserver.RouteTour, reversed *createProofReversed) createProofEventBuilder {
				document := createProofCaptureDocument(t, tour, reversed.issue.Document, ask, "")
				issue, err := api.ServerLoadIssueForTest(tour.Served, t.Context(), tour.Database.Pool, reversed.issue.Key)
				if err != nil {
					t.Fatal(err)
				}
				expected := []createProofExpectedEvent{
					createProofEventFields("ask.opened", document.Owner, map[string]any{"id": ask, "state": "open", "block_artifact.id": reversed.issue.Document}),
					createProofEventFields("issue.updated", document.Owner, map[string]any{"key": issue.Key, "status": "todo", "closed_at": nil}),
					createProofRankOrderEvent(issue.Project, createProofRankRevision(t, tour, issue.Project), []string{issue.Key}),
					createProofVersionEvent(document, false, nil),
				}
				if approved {
					expected = slices.Insert(expected, 3, createProofCarriedEvent(&reversed.held, document.Version+1, createProofTextRestored))
				}
				return createProofEventList(expected...)
			},
		})
	}
	return reversals
}
