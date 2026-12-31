//go:build testhooks

package asks_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/legion"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/testwait"
)

func closeIssueAt(t *testing.T, handler http.Handler, database *store.Store, key string, closed time.Time) {
	t.Helper()
	apitest.CloseIssue(t, handler, key)
	if _, err := database.Pool.Exec(context.Background(), "update issues set closed_at = $2 where key = $1", key, closed); err != nil {
		t.Fatalf("close %s at %s: %v", key, closed, err)
	}
}

func rateRetro(t *testing.T, handler http.Handler, project, issue, id string, generation, rating int, reason string) {
	t.Helper()
	apitest.PutRatingOK(t, handler, issue, id, apitest.WithFields(apitest.RetroIdentity(apitest.DaemonSessionOf(project), generation),
		map[string]any{"rating": rating, "rating_reason": reason}))
}

func TestPlanRecordRequiresProvenDaemonSession(t *testing.T) {
	t.Parallel()
	for _, version := range apitest.CommitSetVersions {
		for _, provenSessions := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/proven_sessions=%t", strings.TrimPrefix(version, "/api/"), provenSessions), func(t *testing.T) {
				handler, database, _, _ := testserver.NewStepTestServer(t, testserver.TestServerOptions{})
				issue := testserver.CreateTestIssue(t, handler, "LEG", "Plan record proof")
				testserver.SetDaemonWriteTestProvenSessions(t, handler, "LEG", provenSessions)
				current, next := uuid.NewString(), uuid.NewString()
				path := func(id string) string { return version + "/issues/" + issue + "/plans/" + id }
				daemon := apitest.DaemonSessionOf("LEG")
				currentBody, nextBody := apitest.DefaultPlanBody(daemon, 1), apitest.DefaultPlanBody(daemon, 2)
				apitest.RequireTaken(t, "seed plan generation 1", apitest.DaemonStepRequest(t, handler, path(current), currentBody), http.StatusOK)
				newest := func(t *testing.T) *workflowstore.Plan {
					t.Helper()
					got, err := workflowstore.NewestPlan(t.Context(), database.Pool, issue)
					if err != nil || got == nil {
						t.Fatalf("read newest plan: %+v, %v", got, err)
					}
					return got
				}
				before := newest(t)
				if before.ID != current || before.Generation != 1 {
					t.Fatalf("seeded newest plan = %+v, want %s at generation 1", before, current)
				}
				t.Run("replay", func(t *testing.T) {
					events := testserver.DaemonProofIssueEvents(t, database, issue)
					testserver.ExpectStepProofRefusal(t, apitest.SessionRequest(t, handler, http.MethodPut, path(current), currentBody), "legion-daemon:LEG")
					testserver.RequireUnchangedDaemonProofIssueEvents(t, database, issue, events)
					if after := newest(t); !reflect.DeepEqual(after, before) {
						t.Errorf("shared replay changed the newest plan: before %+v, after %+v", before, after)
					}
					apitest.RequireTaken(t, "proven replay", apitest.DaemonStepRequest(t, handler, path(current), currentBody), http.StatusOK)
					if after := newest(t); !reflect.DeepEqual(after, before) {
						t.Errorf("proven replay changed the newest plan: before %+v, after %+v", before, after)
					}
				})
				t.Run("new_generation", func(t *testing.T) {
					events := testserver.DaemonProofIssueEvents(t, database, issue)
					testserver.ExpectStepProofRefusal(t, apitest.SessionRequest(t, handler, http.MethodPut, path(next), nextBody), "legion-daemon:LEG")
					testserver.RequireUnchangedDaemonProofIssueEvents(t, database, issue, events)
					if nodes := apitest.CountRows(t, database, `select count(*) from workflow_nodes where id = $1`, next); nodes != 0 {
						t.Errorf("shared write created %d nodes for plan %s, want 0", nodes, next)
					}
					if after := newest(t); !reflect.DeepEqual(after, before) {
						t.Errorf("shared write changed the newest plan: before %+v, after %+v", before, after)
					}
					apitest.RequireTaken(t, "proven generation 2 write", apitest.DaemonStepRequest(t, handler, path(next), nextBody), http.StatusOK)
					if after := newest(t); after.ID != next || after.Generation != 2 || after.Source != "default" ||
						len(after.Tasks) != 1 || after.Tasks[0].ID != "default" ||
						!slices.Equal(after.Tasks[0].Steps, apitest.DefaultStepLine) {
						t.Errorf("proven write stored %+v, want plan %s at generation 2 with the default task", after, next)
					}
				})
			})
		}
	}
}

func TestTheReadOfAProjectListsEachFinishedIssue(t *testing.T) {
	t.Parallel()
	handler, database, _, _ := testserver.NewStepTestServer(t, testserver.TestServerOptions{})
	issues := apitest.CreateListedIssues(t, handler, "LEG", 4)
	reviewed, fitted, hurried, running := issues[0], issues[1], issues[2], issues[3]
	daemon := apitest.DaemonSessionOf("LEG")
	fittedSteps := []string{"planner", "implementer", "acceptance:owner"}
	hurriedSteps := []string{"planner", "implementer", "tester"}
	fittedDocument, fittedVersion := uuid.NewString(), 2
	hurriedDocument, hurriedVersion := uuid.NewString(), 5
	reviewedPlan := model.PlanRecord{ID: uuid.NewString(), Issue: reviewed, Generation: 1, Source: "default",
		Tasks: []model.PlanTask{{ID: "default", Steps: apitest.DefaultStepLine}}}
	fittedPlan := model.PlanRecord{ID: uuid.NewString(), Issue: fitted, Generation: 1, Source: "owner",
		ArtifactID: &fittedDocument, Version: &fittedVersion, Tasks: []model.PlanTask{{ID: "default", Steps: fittedSteps}}}
	hurriedPlan := model.PlanRecord{ID: uuid.NewString(), Issue: hurried, Generation: 1, Source: "owner",
		ArtifactID: &hurriedDocument, Version: &hurriedVersion, Tasks: []model.PlanTask{{ID: "default", Steps: hurriedSteps}}}
	merged := apitest.At(50).Add(30*time.Second + 700*time.Millisecond)
	fittedClosed, hurriedClosed, reviewedClosed := apitest.At(1000), apitest.At(2000), apitest.At(3000)

	apitest.PutPlanRecordOK(t, handler, reviewed, reviewedPlan.ID, apitest.DefaultPlanBody(daemon, 1))
	runs := apitest.RecordRuns(t, handler, "LEG", reviewed,
		apitest.Run{Kind: "step", Role: "planner", Place: 1, Started: new(apitest.At(0)), Ended: new(apitest.At(5)), Result: "passed"},
		apitest.Run{Kind: "step", Role: "implementer", Place: 2, Started: new(apitest.At(5)), Ended: new(apitest.At(20)), Result: "passed"},
		apitest.Run{Kind: "step", Role: "reviewer", Place: 4, Started: new(apitest.At(20)), Ended: new(apitest.At(25)), Result: "failed"},
		apitest.Run{Kind: "step", Role: "implementer", Place: 2, Started: new(apitest.At(25)), Ended: new(apitest.At(35)), Result: "passed"},
		apitest.Run{Kind: "step", Role: "reviewer", Place: 4, Started: new(apitest.At(35)), Ended: new(apitest.At(40)), Result: "passed"},
		apitest.Run{Kind: "retro", Role: "implementer", Place: 0, Started: new(apitest.At(40)), Ended: new(apitest.At(42)), Result: "passed"},
		apitest.Run{Kind: "merge", Role: "merger", Place: 0, Started: nil, Ended: &merged, Result: "passed"},
	)
	reviewedRetro := runs[5]
	rateRetro(t, handler, "LEG", reviewed, reviewedRetro, 1, 4, "The tester found the bug.")

	apitest.PutPlanRecordOK(t, handler, fitted, fittedPlan.ID, apitest.WithFields(apitest.DefaultPlanBody(daemon, 1), map[string]any{
		"source": "owner", "artifact_id": fittedDocument, "version": fittedVersion,
		"tasks": []map[string]any{{"id": "default", "steps": fittedSteps}},
	}))
	runs = apitest.RecordRuns(t, handler, "LEG", fitted,
		apitest.Run{Kind: "step", Role: "planner", Place: 1, Started: new(apitest.At(100)), Ended: new(apitest.At(110)), Result: "passed"},
		apitest.Run{Kind: "step", Role: "implementer", Place: 2, Started: new(apitest.At(110)), Ended: new(apitest.At(130)), Result: "passed"},
		apitest.Run{Kind: "retro", Role: "implementer", Place: 0, Started: new(apitest.At(140)), Ended: new(apitest.At(141)), Result: "passed"},
		apitest.Run{Kind: "merge", Role: "merger", Place: 0, Started: nil, Ended: new(apitest.At(160)), Result: "passed"},
	)
	fittedRetro := runs[2]
	rateRetro(t, handler, "LEG", fitted, fittedRetro, 1, 5, "The plan fit the work.")

	apitest.PutPlanRecordOK(t, handler, hurried, hurriedPlan.ID, apitest.WithFields(apitest.DefaultPlanBody(daemon, 1), map[string]any{
		"source": "owner", "artifact_id": hurriedDocument, "version": hurriedVersion,
		"tasks": []map[string]any{{"id": "default", "steps": hurriedSteps}},
	}))
	runs = apitest.RecordRuns(t, handler, "LEG", hurried,
		apitest.Run{Kind: "step", Role: "planner", Place: 1, Started: new(apitest.At(300)), Ended: new(apitest.At(302)), Result: "passed"},
		apitest.Run{Kind: "step", Role: "implementer", Place: 2, Started: new(apitest.At(302)), Ended: new(apitest.At(305)), Result: "passed"},
		apitest.Run{Kind: "step", Role: "tester", Place: 3, Started: new(apitest.At(305)), Ended: new(apitest.At(310)), Result: "failed"},
		apitest.Run{Kind: "step", Role: "implementer", Place: 2, Started: new(apitest.At(310)), Ended: new(apitest.At(311)), Result: "passed"},
		apitest.Run{Kind: "step", Role: "tester", Place: 3, Started: new(apitest.At(311)), Ended: new(apitest.At(318)), Result: "failed"},
		apitest.Run{Kind: "step", Role: "implementer", Place: 2, Started: new(apitest.At(318)), Ended: new(apitest.At(319)), Result: "passed"},
		apitest.Run{Kind: "step", Role: "tester", Place: 3, Started: new(apitest.At(319)), Ended: new(apitest.At(320)), Result: "passed"},
		apitest.Run{Kind: "retro", Role: "implementer", Place: 0, Started: new(apitest.At(320)), Ended: new(apitest.At(321)), Result: "passed"},
		apitest.Run{Kind: "merge", Role: "merger", Place: 0, Started: nil, Ended: new(apitest.At(330)), Result: "passed"},
	)
	hurriedRetro := runs[7]
	rateRetro(t, handler, "LEG", hurried, hurriedRetro, 1, 2, "The tests came last and failed twice.")

	closeIssueAt(t, handler, database, fitted, fittedClosed)
	closeIssueAt(t, handler, database, hurried, hurriedClosed)
	closeIssueAt(t, handler, database, reviewed, reviewedClosed)

	apitest.PutPlanRecordOK(t, handler, running, uuid.NewString(), apitest.DefaultPlanBody(daemon, 1))
	apitest.RecordRuns(t, handler, "LEG", running, apitest.Run{Kind: "step", Role: "reviewer", Place: 4, Started: new(apitest.At(200)), Ended: new(apitest.At(205)), Result: "failed"})

	read := apitest.ReadPlans(t, handler, "LEG", "")
	listed := make([]string, len(read.Issues))
	for index, issue := range read.Issues {
		listed[index] = issue.Issue
	}
	if want := []string{reviewed, hurried, fitted}; read.Project != "LEG" || !slices.Equal(listed, want) {
		t.Fatalf("the read of %s lists %v, want %v, the newest close first", read.Project, listed, want)
	}
	for _, want := range []struct {
		issue          model.FinishedIssue
		title          string
		closed         time.Time
		plan           model.PlanRecord
		rating         int
		reason         string
		retro          string
		retroEnded     time.Time
		duration       int64
		failed         int
		started, ended time.Time
	}{
		{read.Issues[0], "LEG listed issue 0", reviewedClosed, reviewedPlan, 4, "The tester found the bug.", reviewedRetro, apitest.At(42), 3030, 1, apitest.At(0), merged},
		{read.Issues[1], "LEG listed issue 2", hurriedClosed, hurriedPlan, 2, "The tests came last and failed twice.", hurriedRetro, apitest.At(321), 1800, 2, apitest.At(300), apitest.At(330)},
		{read.Issues[2], "LEG listed issue 1", fittedClosed, fittedPlan, 5, "The plan fit the work.", fittedRetro, apitest.At(141), 3600, 0, apitest.At(100), apitest.At(160)},
	} {
		issue := want.issue
		if issue.Plan == nil || !reflect.DeepEqual(*issue.Plan, want.plan) {
			t.Fatalf("%s's plan is %s, want %s, the plan its own run wrote", issue.Issue, apitest.AsJSON(t, issue.Plan), apitest.AsJSON(t, want.plan))
		}
		if len(issue.Ratings) != 1 || issue.Ratings[0].Rating != want.rating || issue.Ratings[0].Reason != want.reason {
			t.Fatalf("%s's ratings are %s, want one, %d %q", issue.Issue, apitest.AsJSON(t, issue.Ratings), want.rating, want.reason)
		}
		if rated := issue.Ratings[0]; rated.StepID != want.retro || rated.EndedAt == nil || !rated.EndedAt.Equal(want.retroEnded) {
			t.Errorf("%s's rating is of record %s ended %v, want the retro %s ended %s", issue.Issue, rated.StepID, rated.EndedAt,
				want.retro, want.retroEnded)
		}
		if issue.Title != want.title || !issue.ClosedAt.Equal(want.closed) {
			t.Errorf("%s is listed with title %q closed %s, want %q closed %s", issue.Issue, issue.Title, issue.ClosedAt, want.title, want.closed)
		}
		if issue.DurationSeconds == nil || *issue.DurationSeconds != want.duration ||
			issue.StartedAt == nil || !issue.StartedAt.Equal(want.started) || issue.EndedAt == nil || !issue.EndedAt.Equal(want.ended) {
			seconds := "no"
			if issue.DurationSeconds != nil {
				seconds = fmt.Sprint(*issue.DurationSeconds)
			}
			t.Fatalf("%s's time is %v to %v, %s seconds, want %s to %s, %d seconds", issue.Issue, issue.StartedAt, issue.EndedAt,
				seconds, want.started, want.ended, want.duration)
		}
		if issue.FailedSteps != want.failed {
			t.Fatalf("%s counts %d failed steps, want %d", issue.Issue, issue.FailedSteps, want.failed)
		}
	}
}

func TestARatingBelongsToARetroRecordAlone(t *testing.T) {
	t.Parallel()
	handler, database, _, _ := testserver.NewStepTestServer(t, testserver.TestServerOptions{})
	issue := testserver.CreateTestIssue(t, handler, "LEG", "A run of steps")
	daemon := apitest.DaemonSessionOf("LEG")
	rating := map[string]any{"rating": 3, "rating_reason": "The plan was late."}

	for _, version := range apitest.CommitSetVersions {
		for _, paired := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/shared rating on a proven retro/paired=%t", version, paired), func(t *testing.T) {
				issue := apitest.RequireCreatedIssue(t, apitest.CreateIssueRequest(t, handler, map[string]any{
					"project": "LEG", "title": "Retro with a shared rating", "force": true,
				})).Key
				id := uuid.NewString()
				start := apitest.RetroIdentity(daemon, 1)
				wantTuples := int64(0)
				if paired {
					start["repo"], start["pull_request"] = "acme/widgets", 12
					wantTuples = 2
				}
				apitest.PutStepOK(t, handler, issue, id, start)
				before := testserver.StoredStep(t, database, issue, id)
				if !before.MadeBy.Proven || before.Rating != nil {
					t.Fatalf("control must be an unrated run from a proven maker: %+v", before)
				}
				tuples := func() int64 {
					return apitest.CountRows(t, database, `select count(*) from workflow_tuples where from_id = $1 and kind in ('repo', 'pull_request')`, id)
				}
				if got := tuples(); got != wantTuples {
					t.Fatalf("control starts with %d pull-request tuples, want %d", got, wantTuples)
				}
				path := version + "/issues/" + issue + "/steps/" + id + "/rating"
				testserver.RequireStepWrite(t, apitest.SessionRequest(t, handler, http.MethodPut, path, apitest.WithFields(map[string]any{"actor": daemon}, rating)))
				read := testserver.StoredStep(t, database, issue, id)
				if read.Rating == nil || read.Rating.Rating != 3 || read.Rating.Reason != "The plan was late." ||
					!reflect.DeepEqual(read.PullRequest, before.PullRequest) || tuples() != wantTuples {
					t.Errorf("rating without pull-request fields changed something other than the score and reason: %s", apitest.AsJSON(t, read))
				}
			})
		}
	}

	t.Run("shared ratings race the proven maker's pull request", func(t *testing.T) {
		rig := testserver.NewBrokerTokenRig(t)
		apitest.CreateAdviceProject(t, rig.Handler, "LEG")
		issue := testserver.CreateAdviceIssue(t, rig.Handler, "LEG", "Ratings queued behind a proven writer", nil).Key
		id := uuid.NewString()
		ctx := t.Context()
		tx, err := rig.Database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(context.Background())
		_, _, err = workflowstore.PutStep(ctx, tx, workflowstore.StepWrite{
			ID: id, Issue: issue, Task: new("default"), Place: new(0), Generation: new(int64(1)),
			Kind: new(workflowstore.StepKindRetro), Role: new("implementer"),
			PullRequest: &workflowstore.StepPullRequest{Repo: "acme/widgets", Number: 12},
		}, model.Actor{Kind: "session", ID: "legion-daemon:LEG", Proven: true}, apitest.At(0))
		if err != nil {
			t.Fatal(err)
		}
		input, err := json.Marshal(apitest.WithFields(apitest.RetroIdentity(daemon, 1), apitest.WithFields(rating, map[string]any{
			"repo": "acme/widgets", "pull_request": 99,
		})))
		if err != nil {
			t.Fatal(err)
		}
		const writers = 16
		replies := make(chan *httptest.ResponseRecorder, writers)
		for range writers {
			go func() {
				path := "/api/v1/issues/" + issue + "/steps/" + id + "/rating"
				req := httptest.NewRequestWithContext(ctx, http.MethodPut, path, bytes.NewReader(input))
				req.Header.Set("Authorization", "Bearer agent-token")
				req.Header.Set("Content-Type", "application/json")
				replies <- rig.Serve(req)
			}()
		}
		testwait.Until(t, "a shared-token rating to wait for the maker's transaction", func() (int, bool) {
			select {
			case early := <-replies:
				t.Fatalf("a rating returned before reading the locked maker: %d %s", early.Code, early.Body.String())
			default:
			}
			waiters, err := storetest.LockWaiters(ctx, tx)
			if err != nil {
				t.Fatal(err)
			}
			return waiters, waiters > 0
		})
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		for range writers {
			testserver.ExpectStepProofRefusal(t, <-replies, "legion-daemon:LEG")
		}
		stored := testserver.StoredStep(t, rig.Database, issue, id)
		testserver.AssertProofTestPullRequest(t, stored)
		if stored.Rating != nil || !stored.MadeBy.Proven {
			t.Fatalf("a refused rating changed the proven maker's run: %s", apitest.AsJSON(t, stored))
		}
	})

	step := apitest.PutRating(t, handler, issue, uuid.NewString(), apitest.WithFields(apitest.StepIdentity(daemon), rating))
	apitest.ExpectRefusal(t, "a rating of a step", step, http.StatusBadRequest, contracts.StepInputCode, "rating")
	merge := apitest.PutRating(t, handler, issue, uuid.NewString(), apitest.WithFields(apitest.RetroIdentity(daemon, 1), apitest.WithFields(rating, map[string]any{"kind": "merge"})))
	apitest.ExpectRefusal(t, "a rating of a merge", merge, http.StatusBadRequest, contracts.StepInputCode, "rating")
	held := uuid.NewString()
	apitest.PutStepOK(t, handler, issue, held, apitest.ImplementerStart(daemon))
	asRetro := apitest.PutRating(t, handler, issue, held, apitest.WithFields(apitest.RetroIdentity(daemon, 1), rating))
	apitest.ExpectRefusal(t, "a rating of a record held as a step", asRetro, http.StatusBadRequest, contracts.StepInputCode, "rating")

	unrated := uuid.NewString()
	written := apitest.PutStepOK(t, handler, issue, unrated, apitest.WithFields(apitest.RetroIdentity(daemon, 1), apitest.WithFields(rating, map[string]any{"started_at": apitest.StepStart})))
	if written.Rating != nil || written.RatingReason != nil {
		t.Fatalf("the step write answers rating %v %v, want none: a rating has a route of its own", written.Rating, written.RatingReason)
	}

	retro := uuid.NewString()
	rated := apitest.PutRatingOK(t, handler, issue, retro, apitest.WithFields(apitest.RetroIdentity(daemon, 1), rating))
	if rated.Kind != "retro" || rated.Rating == nil || *rated.Rating != 3 || rated.RatingReason == nil || *rated.RatingReason != "The plan was late." {
		t.Fatalf("the rating answers %s, want the retro rated 3 with its reason", apitest.AsJSON(t, rated))
	}
	for _, record := range apitest.StepsOf(t, handler, issue) {
		switch record.ID {
		case retro:
			if record.Rating == nil || *record.Rating != 3 || record.RatingReason == nil || *record.RatingReason != "The plan was late." {
				t.Fatalf("the read lists the retro as %s, want its rating and reason", apitest.AsJSON(t, record))
			}
		default:
			if record.Rating != nil || record.RatingReason != nil {
				t.Fatalf("the read lists %s with a rating, want only the rated retro to carry one", apitest.AsJSON(t, record))
			}
		}
	}

	for _, version := range apitest.CommitSetVersions {
		t.Run(version, func(t *testing.T) {
			rig := testserver.NewBrokerTokenRig(t)
			apitest.CreateAdviceProject(t, rig.Handler, "LEG")
			apitest.CreateAdviceProject(t, rig.Handler, apitest.BrokerTestProject)
			maker := testserver.DaemonStepSender(t, rig, "LEG")
			other := testserver.DaemonStepSender(t, rig, apitest.BrokerTestProject)
			rating := apitest.WithFields(apitest.RetroIdentity(daemon, 1), rating)
			pair := map[string]any{"repo": "acme/widgets", "pull_request": 12}

			newOffLegionIssue := func(t *testing.T) (issue, assigneeRun string) {
				t.Helper()
				issue = testserver.CreateAdviceIssue(t, rig.Handler, "LEG", t.Name(), nil).Key
				if _, err := rig.Database.Pool.Exec(t.Context(), `update issues set assignee = 'alice' where key = $1`, issue); err != nil {
					t.Fatalf("set assignee on %s: %v", issue, err)
				}
				apitest.RequireTaken(t, "write the rated issue's plan", maker(t, "/api/v1/issues/"+issue+"/plans/"+uuid.NewString(), apitest.DefaultPlanBody(daemon, 1)), http.StatusOK)
				assigneeRun = uuid.NewString()
				path := version + "/issues/" + issue + "/steps/" + assigneeRun
				testserver.RequireStepWrite(t, apitest.DispatchRequest(t, rig.Handler, http.MethodPut, path, apitest.AcceptanceBody(), "alice"))
				testserver.RequireStepWrite(t, apitest.DispatchRequest(t, rig.Handler, http.MethodPut, path+"/commit-set", map[string]any{"end_commit": apitest.HeadX}, "alice"))
				assertLegionPR(t, rig.Database, issue, false)
				assertAssigneeAcceptance(t, rig.Database, issue, assigneeRun)
				if t.Failed() {
					t.FailNow()
				}
				return issue, assigneeRun
			}

			t.Run("unproven retro does not classify", func(t *testing.T) {
				issue, assigneeRun := newOffLegionIssue(t)
				id := uuid.NewString()
				path := version + "/issues/" + issue + "/steps/" + id + "/rating"
				testserver.RequireStepWrite(t, apitest.SessionRequest(t, rig.Handler, http.MethodPut, path, apitest.WithFields(rating, pair)))
				run := testserver.StoredStep(t, rig.Database, issue, id)
				if run.Kind != "retro" || run.MadeBy.ID != "legion-daemon:LEG" || run.MadeBy.Kind != "session" || run.MadeBy.Proven {
					t.Errorf("rating made the wrong kind or maker: %s", apitest.AsJSON(t, run))
				}
				testserver.AssertProofTestPullRequest(t, run)
				assertLegionPR(t, rig.Database, issue, false)
				assertAssigneeAcceptance(t, rig.Database, issue, assigneeRun)
			})

			for _, writer := range []string{"shared bearer", "assignee", "another proven daemon"} {
				t.Run("proven retro/"+writer, func(t *testing.T) {
					issue, assigneeRun := newOffLegionIssue(t)
					id := uuid.NewString()
					path := version + "/issues/" + issue + "/steps/" + id
					testserver.RequireStepWrite(t, maker(t, path, apitest.RetroIdentity(daemon, 1)))
					before := testserver.StoredStep(t, rig.Database, issue, id)
					if !before.MadeBy.Proven || before.MadeBy.ID != "legion-daemon:LEG" || before.PullRequest != nil {
						t.Fatalf("retro must start with proof and no pull request: %s", apitest.AsJSON(t, before))
					}
					body := apitest.WithFields(rating, pair)
					switch writer {
					case "shared bearer":
						refused := apitest.SessionRequest(t, rig.Handler, http.MethodPut, path+"/rating", body)
						testserver.ExpectStepProofRefusal(t, refused, "legion-daemon:LEG")
					case "assignee":
						refused := apitest.DispatchRequest(t, rig.Handler, http.MethodPut, path+"/rating", body, "alice")
						apitest.ExpectRefusal(t, "the assignee cannot write a retro rating", refused, http.StatusForbidden, contracts.StepWriterCode, "only a Legion daemon writes", issue)
					case "another proven daemon":
						refused := other(t, path+"/rating", apitest.WithFields(body, map[string]any{"actor": apitest.DaemonSessionOf(apitest.BrokerTestProject)}))
						testserver.ExpectStepProofRefusal(t, refused, "legion-daemon:LEG")
					}
					if after := testserver.StoredStep(t, rig.Database, issue, id); !reflect.DeepEqual(after, before) {
						t.Errorf("refused rating changed the run: before=%s after=%s", apitest.AsJSON(t, before), apitest.AsJSON(t, after))
					}
					assertLegionPR(t, rig.Database, issue, false)
					assertAssigneeAcceptance(t, rig.Database, issue, assigneeRun)

					testserver.RequireStepWrite(t, maker(t, path+"/rating", body))
					attached := testserver.StoredStep(t, rig.Database, issue, id)
					testserver.AssertProofTestPullRequest(t, attached)
					if writer == "shared bearer" {
						testserver.RequireStepWrite(t, apitest.SessionRequest(t, rig.Handler, http.MethodPut, path+"/rating", body))
						if after := testserver.StoredStep(t, rig.Database, issue, id); !reflect.DeepEqual(after, attached) {
							t.Errorf("rating replay changed the attached run: before=%s after=%s", apitest.AsJSON(t, attached), apitest.AsJSON(t, after))
						}
						for _, pairChange := range []map[string]any{
							{"repo": "acme/other", "pull_request": 12},
							{"repo": "acme/widgets", "pull_request": 99},
						} {
							conflict := apitest.WithFields(rating, pairChange)
							refused := apitest.SessionRequest(t, rig.Handler, http.MethodPut, path+"/rating", conflict)
							testserver.ExpectStepProofRefusal(t, refused, "legion-daemon:LEG")
							testserver.RequireStepWrite(t, maker(t, path+"/rating", conflict))
							if after := testserver.StoredStep(t, rig.Database, issue, id); !reflect.DeepEqual(after, attached) {
								t.Errorf("a conflicting pair changed the write-once pull request: before=%s after=%s", apitest.AsJSON(t, attached), apitest.AsJSON(t, after))
							}
						}
					}
					assertLegionPR(t, rig.Database, issue, true)
					got, found, err := workflowstore.AcceptanceForPR(t.Context(), rig.Database.Pool, issue, "acme/widgets", 12, ratingTestHeadBranch)
					if err != nil || found {
						t.Errorf("a proven retro must classify but cannot supply acceptance: found=%t run=%q err=%v", found, got.ID, err)
					}
				})
			}
		})
	}
}

const ratingTestHeadBranch = "feature/rating"

func assertLegionPR(t *testing.T, database *store.Store, issue string, want bool) {
	t.Helper()
	got, err := workflowstore.IsLegionPR(t.Context(), database.Pool, issue, "acme/widgets", 12, ratingTestHeadBranch)
	if err != nil || got != want {
		t.Errorf("Legion classification of acme/widgets#12 on %s = %t, err=%v; want %t", issue, got, err, want)
	}
}

func assertAssigneeAcceptance(t *testing.T, database *store.Store, issue, wantID string) {
	t.Helper()
	got, found, err := workflowstore.AcceptanceForPR(t.Context(), database.Pool, issue, "acme/widgets", 12, ratingTestHeadBranch)
	commit, accepted := workflowstore.AcceptedCommit(got)
	if err != nil || !found || !accepted || got.ID != wantID || commit != apitest.HeadX || got.MadeBy.Kind != "user" || got.MadeBy.ID != "alice" {
		t.Errorf("acceptance of acme/widgets#12 on %s = %q at %q by %+v (found=%t accepted=%t err=%v); want Alice's run %q at %s",
			issue, got.ID, commit, got.MadeBy, found, accepted, err, wantID, apitest.HeadX)
	}
}

func TestARatingWriteRefusesItsBadValues(t *testing.T) {
	t.Parallel()
	handler := testserver.NewStepTestHandler(t)
	issue := testserver.CreateTestIssue(t, handler, "LEG", "A run of steps")
	retro := apitest.RetroIdentity(apitest.DaemonSessionOf("LEG"), 1)
	noReason := apitest.WithFields(retro, map[string]any{"rating": 3})
	noRating := apitest.WithFields(retro, map[string]any{"rating_reason": "Why."})
	const routesOwn = "rating is required: the rating route writes a retro's rating, 1 to 5, with its rating_reason"

	for _, row := range []struct {
		name    string
		body    map[string]any
		refusal string
	}{
		{"a rating of 0", apitest.WithFields(retro, map[string]any{"rating": 0, "rating_reason": "Why."}), "rating 0 is no rating"},
		{"a rating of 6", apitest.WithFields(retro, map[string]any{"rating": 6, "rating_reason": "Why."}), "rating 6 is no rating"},
		{"no rating", noRating, routesOwn},
		{"neither a rating nor a reason", retro, routesOwn},
		{"no reason", noReason, "rating_reason is left out or blank: a rating carries one sentence of why"},
		{"a blank reason", apitest.WithFields(retro, map[string]any{"rating": 3, "rating_reason": " \n "}), "rating_reason is left out or blank: a rating carries one sentence of why"},
		{"a reason of 2,001 code points", apitest.WithFields(retro, map[string]any{"rating": 3, "rating_reason": strings.Repeat("é", 2001)}), "rating_reason holds 2001 characters"},
	} {
		t.Run(row.name, func(t *testing.T) {
			apitest.ExpectRefusal(t, row.name, apitest.PutRating(t, handler, issue, uuid.NewString(), row.body), http.StatusBadRequest, contracts.StepInputCode, row.refusal)
		})
	}
	if steps := apitest.StepsOf(t, handler, issue); len(steps) != 0 {
		t.Fatalf("the refused ratings left %d records, want none", len(steps))
	}
	fromAgent := apitest.PutRating(t, handler, issue, uuid.NewString(), apitest.WithFields(apitest.RetroIdentity(map[string]any{"kind": "session", "id": "ses_agent"}, 1), map[string]any{"rating_reason": "Why."}))
	apitest.ExpectRefusal(t, "no rating from an agent's session", fromAgent, http.StatusForbidden, contracts.StepWriterCode, "legion-daemon:LEG", issue)
	missing := apitest.PutRating(t, handler, "LEG-999", uuid.NewString(), noReason)
	apitest.ExpectRefusal(t, "a rating with no reason of LEG-999", missing, http.StatusNotFound, "ISSUE_NOT_FOUND", "LEG-999")
	if written := apitest.PutStepOK(t, handler, issue, uuid.NewString(), retro); written.Kind != "retro" || written.Rating != nil {
		t.Fatalf("the step route answers %s for the retro's identity alone, want the retro with no rating", apitest.AsJSON(t, written))
	}
	longest := apitest.PutRatingOK(t, handler, issue, uuid.NewString(), apitest.WithFields(retro, map[string]any{"rating": 1, "rating_reason": strings.Repeat("é", 2000)}))
	if longest.RatingReason == nil || len([]rune(*longest.RatingReason)) != 2000 {
		t.Fatalf("a reason of 2,000 code points answers %s, want it whole", apitest.AsJSON(t, longest))
	}
}

func TestARatingReasonHoldingANulIsRefused(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := testserver.CreateTestIssue(t, handler, "LEG", "A run of steps")
	retro := apitest.RetroIdentity(apitest.DaemonSessionOf("LEG"), 1)
	id := uuid.NewString()

	refused := apitest.PutRating(t, handler, issue, id, apitest.WithFields(retro, map[string]any{"rating": 3, "rating_reason": "The plan\x00 was late."}))
	apitest.ExpectRefusal(t, "a reason holding a NUL", refused, http.StatusBadRequest, "NUL_CHARACTER",
		"rating_reason holds a NUL character (U+0000) at character 9, which Dispatch cannot store")
	if steps := apitest.StepsOf(t, handler, issue); len(steps) != 0 {
		t.Fatalf("the refused rating left %d records, want none", len(steps))
	}
	if rated := apitest.PutRatingOK(t, handler, issue, id, apitest.WithFields(retro, map[string]any{"rating": 3, "rating_reason": "The plan was late."})); rated.RatingReason == nil || *rated.RatingReason != "The plan was late." {
		t.Fatalf("the rating with no NUL answers %s, want its reason", apitest.AsJSON(t, rated))
	}
}

func TestARepeatedMemberHidesNoNulFromAPlanOrARating(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Settle: time.Hour})
	handler, database, served := rig.Handler, rig.Database, rig.Served
	proven := testserver.DaemonStepSender(t, rig, "LEG")
	issue := testserver.CreateTestIssue(t, handler, "LEG", "A run of steps")
	testserver.AwaitBackgroundWrites(t, served)
	daemon := `{"kind":"session","id":"legion-daemon:LEG"`
	for _, route := range []struct {
		name, target, fields string
	}{
		{"plan", "/api/v1/issues/" + issue + "/plans/%s",
			`"generation":1,"source":"default","tasks":[{"id":"default","steps":["planner"]}]`},
		{"rating", "/api/v1/issues/" + issue + "/steps/%s/rating",
			`"task":"default","step":0,"kind":"retro","role":"implementer","generation":1,"rating":3,"rating_reason":"The plan fit."`},
	} {
		for _, actor := range []struct {
			name  string
			actor string
		}{
			{"a repeated actor", daemon + `,"origin":{"cwd":"%s"}},"actor":` + daemon + `}`},
			{"a repeated cwd set to null", daemon + `,"origin":{"cwd":"%s","cwd":null}}`},
		} {
			t.Run(route.name+": "+actor.name, func(t *testing.T) {
				body := func(cwd string) json.RawMessage {
					return json.RawMessage(`{"actor":` + fmt.Sprintf(actor.actor, cwd) + `,` + route.fields + `}`)
				}
				target := fmt.Sprintf(route.target, uuid.NewString())
				before := apitest.DatabaseFingerprint(t, database)
				refused := apitest.SessionRequest(t, handler, http.MethodPut, target, body(`a\u0000b`))
				apitest.AssertRefusal(t, "PUT "+target, refused.Code, refused.Body.Bytes(), "NUL_CHARACTER", "actor.origin.cwd")
				apitest.AssertUnchanged(t, "PUT "+target, before, apitest.DatabaseFingerprint(t, database))
				var clean *httptest.ResponseRecorder
				if route.name == "plan" {
					clean = proven(t, target, body("ab"))
				} else {
					clean = apitest.SessionRequest(t, handler, http.MethodPut, target, body("ab"))
				}
				if clean.Code != http.StatusOK {
					t.Fatalf("the body with no NUL: status=%d body=%s, want 200", clean.Code, clean.Body.String())
				}
			})
		}
	}
}

func TestARatingIsWrittenOnceInEitherOrder(t *testing.T) {
	t.Parallel()
	handler := testserver.NewStepTestHandler(t)
	issue := testserver.CreateTestIssue(t, handler, "LEG", "A run of steps")
	daemon := apitest.DaemonSessionOf("LEG")
	id := uuid.NewString()

	rateRetro(t, handler, "LEG", issue, id, 1, 2, "The plan skipped the tests.")
	again := apitest.PutRatingOK(t, handler, issue, id, apitest.WithFields(apitest.RetroIdentity(daemon, 1), map[string]any{"rating": 5, "rating_reason": "Changed my mind."}))
	if again.Rating == nil || *again.Rating != 2 || *again.RatingReason != "The plan skipped the tests." {
		t.Fatalf("a second rating answers %s, want the first, 2", apitest.AsJSON(t, again))
	}
	ended := apitest.PutStepOK(t, handler, issue, id, apitest.WithFields(apitest.RetroIdentity(daemon, 1), map[string]any{"result": "passed", "ended_at": apitest.At(3)}))
	if ended.Result != "passed" || ended.Rating == nil || *ended.Rating != 2 {
		t.Fatalf("the retro's end after its rating answers %s, want the end beside the rating", apitest.AsJSON(t, ended))
	}
}

// If this test fails because it is brittle, delete it.
func TestAnIssueWithThreeRetrosHasThreeRatings(t *testing.T) {
	t.Parallel()
	handler := testserver.NewStepTestHandler(t)
	issue := testserver.CreateTestIssue(t, handler, "LEG", "A run of steps")
	daemon := apitest.DaemonSessionOf("LEG")
	document, version := uuid.NewString(), 7
	owners := model.PlanRecord{ID: "10000000-0000-4000-8000-000000000000", Issue: issue, Generation: 2, Source: "owner", ArtifactID: &document, Version: &version,
		Tasks: []model.PlanTask{
			{ID: "web", Steps: []string{"planner", "implementer"}},
			{ID: "api", Steps: []string{"implementer", "reviewer:security", "tester"}},
			{ID: "docs", Steps: []string{"writer"}},
		}}
	newest := model.PlanRecord{ID: "50000000-0000-4000-8000-000000000000", Issue: issue, Generation: 3, Source: "default",
		Tasks: []model.PlanTask{{ID: "default", Steps: apitest.DefaultStepLine}}}
	apitest.PutPlanRecordOK(t, handler, issue, "90000000-0000-4000-8000-000000000000", apitest.DefaultPlanBody(daemon, 1))
	apitest.PutPlanRecordOK(t, handler, issue, newest.ID, apitest.DefaultPlanBody(daemon, 3))
	written := apitest.PutPlanRecordOK(t, handler, issue, owners.ID, map[string]any{
		"actor": daemon, "generation": 2, "source": "owner", "artifact_id": document, "version": version,
		"tasks": []map[string]any{
			{"id": "web", "steps": []string{"planner", "implementer"}},
			{"id": "api", "steps": []string{"implementer", "reviewer:security", "tester"}},
			{"id": "docs", "steps": []string{"writer"}},
		},
	})
	if !reflect.DeepEqual(written, owners) {
		t.Fatalf("the owner's plan write answers %s, want %s", apitest.AsJSON(t, written), apitest.AsJSON(t, owners))
	}
	retros := map[int]struct {
		started time.Time
		rating  int
		reason  string
	}{
		1: {apitest.At(10), 3, "The review came late."},
		2: {apitest.At(100), 1, "The plan was late."},
		3: {apitest.At(190), 4, "Two tasks were one."},
	}
	ids := map[int]string{}
	for generation, retro := range retros {
		id := uuid.NewString()
		ids[generation] = id
		apitest.PutStepOK(t, handler, issue, id, apitest.WithFields(apitest.RetroIdentity(daemon, generation), map[string]any{"started_at": retro.started}))
		apitest.PutStepOK(t, handler, issue, id, apitest.WithFields(apitest.RetroIdentity(daemon, generation), map[string]any{"result": "passed", "ended_at": retro.started.Add(time.Minute)}))
		rateRetro(t, handler, "LEG", issue, id, generation, retro.rating, retro.reason)
	}
	apitest.CloseIssue(t, handler, issue)

	read := apitest.ReadPlans(t, handler, "LEG", "")
	if len(read.Issues) != 1 {
		t.Fatalf("the read lists %d issues, want %s", len(read.Issues), issue)
	}
	if plan := read.Issues[0].Plan; plan == nil || !reflect.DeepEqual(*plan, newest) {
		t.Fatalf("the read lists the plan %s, want the default plan of generation 3, %s", apitest.AsJSON(t, plan), apitest.AsJSON(t, newest))
	}
	want := []model.PlanRating{
		{Rating: 3, Reason: "The review came late.", StepID: ids[1], EndedAt: new(apitest.At(11))},
		{Rating: 1, Reason: "The plan was late.", StepID: ids[2], EndedAt: new(apitest.At(101))},
		{Rating: 4, Reason: "Two tasks were one.", StepID: ids[3], EndedAt: new(apitest.At(191))},
	}
	if got := planRatingsText(read.Issues[0].Ratings); !slices.Equal(got, planRatingsText(want)) {
		t.Fatalf("the ratings are\n%s\nwant each retro's own, in the order they ran\n%s",
			strings.Join(got, "\n"), strings.Join(planRatingsText(want), "\n"))
	}
}

func planRatingsText(ratings []model.PlanRating) []string {
	lines := make([]string, len(ratings))
	for index, rating := range ratings {
		ended := "no end"
		if rating.EndedAt != nil {
			ended = rating.EndedAt.UTC().Format(time.RFC3339Nano)
		}
		lines[index] = fmt.Sprintf("%d %q %s %s", rating.Rating, rating.Reason, rating.StepID, ended)
	}
	return lines
}

func TestAnUnknownStartCountsNoTime(t *testing.T) {
	t.Parallel()
	handler := testserver.NewStepTestHandler(t)
	issue := testserver.CreateTestIssue(t, handler, "LEG", "A run of steps")
	apitest.RecordRuns(t, handler, "LEG", issue,
		apitest.Run{Kind: "step", Role: "planner", Place: 1, Started: nil, Ended: new(apitest.At(5)), Result: "passed"},
		apitest.Run{Kind: "step", Role: "implementer", Place: 2, Started: new(apitest.At(10)), Ended: new(apitest.At(30)), Result: "passed"},
		apitest.Run{Kind: "merge", Role: "merger", Place: 0, Started: nil, Ended: new(apitest.At(40)), Result: "passed"},
	)
	apitest.CloseIssue(t, handler, issue)

	finished := apitest.ReadPlans(t, handler, "LEG", "").Issues
	if len(finished) != 1 {
		t.Fatalf("the read lists %d issues, want %s", len(finished), issue)
	}
	read := finished[0]
	if read.StartedAt == nil || !read.StartedAt.Equal(apitest.At(10)) || read.EndedAt == nil || !read.EndedAt.Equal(apitest.At(40)) ||
		read.DurationSeconds == nil || *read.DurationSeconds != 1800 {
		t.Fatalf("the time is %v to %v, %v seconds, want %s to %s, 1800 seconds", read.StartedAt, read.EndedAt, read.DurationSeconds, apitest.At(10), apitest.At(40))
	}
	if read.Plan != nil || len(read.Ratings) != 0 {
		t.Fatalf("the issue with no plan node lists plan %s and ratings %s, want none of either", apitest.AsJSON(t, read.Plan), apitest.AsJSON(t, read.Ratings))
	}
}

func TestAStartAfterTheLastEndCountsNoTime(t *testing.T) {
	t.Parallel()
	handler := testserver.NewStepTestHandler(t)
	issue := testserver.CreateTestIssue(t, handler, "LEG", "A run of steps")
	apitest.RecordRuns(t, handler, "LEG", issue,
		apitest.Run{Kind: "step", Role: "planner", Place: 1, Started: nil, Ended: new(apitest.At(5)), Result: "passed"},
		apitest.Run{Kind: "step", Role: "implementer", Place: 2, Started: new(apitest.At(10)), Ended: nil, Result: ""},
	)
	apitest.CloseIssue(t, handler, issue)

	finished := apitest.ReadPlans(t, handler, "LEG", "").Issues
	if len(finished) != 1 {
		t.Fatalf("the read lists %d issues, want %s", len(finished), issue)
	}
	read := finished[0]
	if read.DurationSeconds != nil {
		t.Fatalf("the issue's time is %d seconds, want no duration: its last end, %s, is before its first start, %s",
			*read.DurationSeconds, apitest.At(5), apitest.At(10))
	}
	if read.StartedAt == nil || !read.StartedAt.Equal(apitest.At(10)) || read.EndedAt == nil || !read.EndedAt.Equal(apitest.At(5)) {
		t.Fatalf("the time is %v to %v, want %s to %s, as the records hold them", read.StartedAt, read.EndedAt, apitest.At(10), apitest.At(5))
	}
}

func TestAStartAtTheLastEndCountsZeroTime(t *testing.T) {
	t.Parallel()
	handler := testserver.NewStepTestHandler(t)
	issue := testserver.CreateTestIssue(t, handler, "LEG", "A run of steps")
	apitest.RecordRuns(t, handler, "LEG", issue,
		apitest.Run{Kind: "step", Role: "planner", Place: 1, Started: nil, Ended: new(apitest.At(10)), Result: "passed"},
		apitest.Run{Kind: "step", Role: "implementer", Place: 2, Started: new(apitest.At(10)), Ended: nil, Result: ""},
	)
	apitest.CloseIssue(t, handler, issue)

	finished := apitest.ReadPlans(t, handler, "LEG", "").Issues
	if len(finished) != 1 {
		t.Fatalf("the read lists %d issues, want %s", len(finished), issue)
	}
	read := finished[0]
	if read.DurationSeconds == nil || *read.DurationSeconds != 0 {
		t.Fatalf("the issue's time is %v seconds, want 0: its last end and its first start are both %s", read.DurationSeconds, apitest.At(10))
	}
	if read.StartedAt == nil || !read.StartedAt.Equal(apitest.At(10)) || read.EndedAt == nil || !read.EndedAt.Equal(apitest.At(10)) {
		t.Fatalf("the time is %v to %v, want %s to %s, as the records hold them", read.StartedAt, read.EndedAt, apitest.At(10), apitest.At(10))
	}
}

// If this test fails because it is brittle, delete it.
func TestTheReadOfAnIssueLegionNeverRanHoldsNoTime(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := testserver.CreateTestIssue(t, handler, "LEG", "A run of steps")
	apitest.CloseIssue(t, handler, issue)

	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/projects/LEG/plans", nil, "alice")
	raw := response.Body.String()
	for _, want := range []string{`"plan":null`, `"ratings":[]`, `"started_at":null`, `"ended_at":null`, `"duration_seconds":null`, `"failed_steps":0`} {
		if !strings.Contains(raw, want) {
			t.Fatalf("the read %s does not carry %s", raw, want)
		}
	}
}

func TestTheReadOfPlansRefusesAnUnknownProjectAndABadWindow(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	testserver.CreateTestIssue(t, handler, "LEG", "A run of steps")

	missing := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/projects/NOPE/plans", nil, "alice")
	apitest.ExpectRefusal(t, "the plans of NOPE", missing, http.StatusNotFound, "PROJECT_NOT_FOUND")
	for _, query := range []string{
		"?since=yesterday", "?until=2026-13-01", "?since=2026-11-17T00:00:00Z&until=2026-11-16T00:00:00Z",
		"?since=2026-11-17T00:00:00Z&until=2026-11-17T00:00:00Z",
	} {
		refused := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/projects/LEG/plans"+query, nil, "alice")
		apitest.ExpectRefusal(t, "the plans of LEG"+query, refused, http.StatusBadRequest, "INVALID_QUERY")
	}
	if read := apitest.ReadPlans(t, handler, "LEG", "?since=2026-11-01T00:00:00Z"); read.Issues == nil || len(read.Issues) != 0 {
		t.Fatalf("the plans of a project with no finished issue are %s, want an empty list", apitest.AsJSON(t, read))
	}
}

func readPlanKeys(t *testing.T, handler http.Handler, project, query string) []string {
	t.Helper()
	keys := []string{}
	for _, finished := range apitest.ReadPlans(t, handler, project, query).Issues {
		keys = append(keys, finished.Issue)
	}
	return keys
}

func TestTheReadOfPlansKeepsASubMicrosecondBoundsMeaning(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := testserver.CreateTestIssue(t, handler, "LEG", "A run of steps")
	closeIssueAt(t, handler, database, issue, time.Date(2026, time.November, 3, 0, 0, 0, 123456000, time.UTC))
	const (
		stored = "2026-11-03T00:00:00.123456Z"
		after  = "2026-11-03T00:00:00.123456001Z"
		later  = "2026-11-03T00:00:00.123456999Z"
		before = "2026-11-03T00:00:00.123455999Z"
	)
	for _, window := range []struct {
		query string
		want  []string
	}{
		{"since=" + stored, []string{issue}},
		{"since=" + after, []string{}},
		{"until=" + stored, []string{}},
		{"until=" + after, []string{issue}},
		{"since=" + before + "&until=" + after, []string{issue}},
		{"since=" + after + "&until=" + later, []string{}},
	} {
		query := "?" + strings.ReplaceAll(window.query, ":", "%3A")
		if got := readPlanKeys(t, handler, "LEG", query); !slices.Equal(got, window.want) {
			t.Errorf("%s lists %v, want %v", query, got, window.want)
		}
	}
}

func TestFinishedPlansKeepSelectionsAndPageTheirIssues(t *testing.T) {
	t.Parallel()
	handler, database, _, _ := testserver.NewStepTestServer(t, testserver.TestServerOptions{})
	issues := apitest.CreateListedIssues(t, handler, "LEG", 2)
	old, recent := issues[0], issues[1]
	id, document := uuid.NewString(), uuid.NewString()
	actor := apitest.DaemonSessionOf("LEG")
	apitest.PutPlanRecordOK(t, handler, old, id, apitest.DefaultPlanBody(actor, 1))
	for version, steps := range [][]string{{"implementer"}, {"implementer", "reviewer"}} {
		apitest.PutPlanRecordOK(t, handler, old, id, map[string]any{
			"actor": actor, "generation": 1, "source": "owner",
			"artifact_id": document, "version": version + 1,
			"tasks": []map[string]any{{"id": "default", "steps": steps}},
		})
	}
	tag, err := database.Pool.Exec(t.Context(), `
		update workflow_tuples set at = $2 where seq = (
			select max(seq) from workflow_tuples
			where from_kind = 'plan' and from_id = $1 and kind = 'tasks' and asserted
		)`, id, apitest.At(0))
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("set the later selection's earlier clock: rows=%d err=%v", tag.RowsAffected(), err)
	}
	apitest.RecordRuns(t, handler, "LEG", old,
		apitest.Run{Kind: "step", Role: "implementer", Place: 1, Started: new(apitest.At(1)), Ended: new(apitest.At(2)), Result: "failed"},
		apitest.Run{Kind: "step", Role: "implementer", Place: 1, Started: new(apitest.At(2)), Ended: new(apitest.At(4)), Result: "passed"},
	)
	closeIssueAt(t, handler, database, old, apitest.At(10))
	closeIssueAt(t, handler, database, recent, apitest.At(11))

	type finished struct {
		Issue    string             `json:"issue"`
		Plan     *model.PlanRecord  `json:"plan"`
		Plans    []model.PlanRecord `json:"plans"`
		Attempts *int               `json:"attempts"`
		Failures *int               `json:"failures"`
	}
	first := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/projects/LEG/plans?limit=1&offset=0", nil, "alice")
	if first.Code != http.StatusOK {
		t.Fatalf("first page answered %d: %s", first.Code, first.Body.String())
	}
	page1 := apitest.DecodeBody[core.PageForTest[finished]](t, first)
	if page1.Total != 2 || len(page1.Items) != 1 || page1.Items[0].Issue != recent {
		t.Fatalf("first page is %+v, want %s of two issues", page1, recent)
	}

	second := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/projects/LEG/plans?limit=1&offset=1", nil, "alice")
	if second.Code != http.StatusOK {
		t.Fatalf("second page answered %d: %s", second.Code, second.Body.String())
	}
	page2 := apitest.DecodeBody[core.PageForTest[finished]](t, second)
	if page2.Total != 2 || page2.Offset != 1 || len(page2.Items) != 1 || page2.Items[0].Issue != old {
		t.Fatalf("second page is %+v, want %s of two issues", page2, old)
	}
	check := func(row finished) {
		t.Helper()
		if row.Plan == nil || row.Plan.Version == nil || *row.Plan.Version != 2 ||
			len(row.Plans) != 3 || row.Plans[0].Version == nil || *row.Plans[0].Version != 2 ||
			row.Plans[1].Version == nil || *row.Plans[1].Version != 1 ||
			row.Plans[2].Source != "default" || row.Plans[2].ArtifactID != nil ||
			len(row.Plans[1].Tasks) != 1 ||
			!slices.Equal(row.Plans[1].Tasks[0].Steps, []string{"implementer"}) {
			t.Fatalf("selections are %s, want owner versions 2 and 1 followed by the default", apitest.AsJSON(t, row))
		}
		if row.Attempts == nil || *row.Attempts != 2 || row.Failures == nil || *row.Failures != 1 {
			t.Fatalf("attempts and failures are %s, want 2 and 1", apitest.AsJSON(t, row))
		}
	}
	check(page2.Items[0])

	legacy := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/projects/LEG/plans", nil, "alice")
	if legacy.Code != http.StatusOK {
		t.Fatalf("v1 answered %d: %s", legacy.Code, legacy.Body.String())
	}
	legacyRead := apitest.DecodeBody[struct {
		Issues []finished `json:"issues"`
	}](t, legacy)
	if len(legacyRead.Issues) != 2 || legacyRead.Issues[1].Issue != old {
		t.Fatalf("v1 answered %+v, want two issues with %s second", legacyRead, old)
	}
	check(legacyRead.Issues[1])
}

func plannedOrRatedProject(t *testing.T) (http.Handler, []string) {
	t.Helper()
	handler, database, _, _ := testserver.NewStepTestServer(t, testserver.TestServerOptions{})
	issues := apitest.CreateListedIssues(t, handler, "LEG", 7)
	daemon := apitest.DaemonSessionOf("LEG")
	apitest.PutPlanRecordOK(t, handler, issues[1], uuid.NewString(), apitest.DefaultPlanBody(daemon, 1))
	retro := apitest.RecordRuns(t, handler, "LEG", issues[3], apitest.Run{Kind: "retro", Role: "implementer", Place: 0, Started: new(apitest.At(10)), Ended: new(apitest.At(11)), Result: "passed"})
	rateRetro(t, handler, "LEG", issues[3], retro[0], 1, 2, "The plan left the tests out.")
	apitest.PutPlanRecordOK(t, handler, issues[5], uuid.NewString(), apitest.DefaultPlanBody(daemon, 1))
	retro = apitest.RecordRuns(t, handler, "LEG", issues[5], apitest.Run{Kind: "retro", Role: "implementer", Place: 0, Started: new(apitest.At(20)), Ended: new(apitest.At(21)), Result: "passed"})
	rateRetro(t, handler, "LEG", issues[5], retro[0], 1, 5, "The plan fit the work.")
	for index, key := range issues {
		closeIssueAt(t, handler, database, key, apitest.At(1000*(index+1)))
	}
	return handler, issues
}

// If this test fails because it is brittle, delete it.
func TestTheReadOfPlansKeepsTheNewestPlannedOrRatedIssuesUpToItsLimit(t *testing.T) {
	t.Parallel()
	handler, issues := plannedOrRatedProject(t)

	read := apitest.ReadPlans(t, handler, "LEG", "?planned_or_rated=true&limit=2")
	listed := []string{}
	for _, issue := range read.Issues {
		listed = append(listed, fmt.Sprintf("%s plan %t ratings %d", issue.Issue, issue.Plan != nil, len(issue.Ratings)))
	}
	if want := []string{issues[5] + " plan true ratings 1", issues[3] + " plan false ratings 1"}; !slices.Equal(listed, want) {
		t.Fatalf("the read lists %v, want %v: the two newest with a plan or a rating", listed, want)
	}
	if read.Total == nil || *read.Total != 3 || read.FinishedTotal == nil || *read.FinishedTotal != 7 {
		t.Fatalf("the read counts total %s and finished_total %s, want 3 and 7", apitest.AsJSON(t, read.Total), apitest.AsJSON(t, read.FinishedTotal))
	}
}

func TestTheV2ReadOfPlansKeepsThePlannedOrRatedIssues(t *testing.T) {
	t.Parallel()
	handler, issues := plannedOrRatedProject(t)

	for _, read := range []struct {
		query string
		want  []string
		total int
	}{
		{"?planned_or_rated=true", []string{issues[5], issues[3], issues[1]}, 3},
		{"?planned_or_rated=true&limit=1", []string{issues[5]}, 3},
		{"?planned_or_rated=false", []string{issues[6], issues[5], issues[4], issues[3], issues[2], issues[1], issues[0]}, 7},
		{"", []string{issues[6], issues[5], issues[4], issues[3], issues[2], issues[1], issues[0]}, 7},
	} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/projects/LEG/plans"+read.query, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET /api/v2/projects/LEG/plans%s: status=%d body=%s", read.query, response.Code, response.Body.String())
		}
		listed := apitest.DecodeBody[core.PageForTest[model.FinishedIssue]](t, response)
		keys := []string{}
		for _, issue := range listed.Items {
			keys = append(keys, issue.Issue)
		}
		if !slices.Equal(keys, read.want) || listed.Total != read.total {
			t.Errorf("GET /api/v2/projects/LEG/plans%s lists %v of %d, want %v of %d", read.query, keys, listed.Total, read.want, read.total)
		}
	}
	refused := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/projects/LEG/plans?planned_or_rated=yes", nil, "alice")
	apitest.ExpectRefusal(t, "the v2 plans of LEG with planned_or_rated=yes", refused, http.StatusBadRequest, "INVALID_QUERY", "planned_or_rated")
}

func TestTheReadOfPlansRefusesALimitOutOfItsRange(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	testserver.CreateTestIssue(t, handler, "LEG", "A run of steps")

	for _, limit := range []string{"0", "-1", strconv.Itoa(legion.ProjectPlansLimitMaxForTest + 1), "many", "2.5"} {
		refused := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/projects/LEG/plans?planned_or_rated=true&limit="+limit, nil, "alice")
		apitest.ExpectRefusal(t, "the plans of LEG with limit "+limit, refused, http.StatusBadRequest, "INVALID_QUERY", "limit")
	}
	for _, limit := range []int{1, legion.ProjectPlansLimitMaxForTest} {
		apitest.ReadPlans(t, handler, "LEG", "?planned_or_rated=true&limit="+strconv.Itoa(limit))
	}
}

func TestTheReadOfPlansRefusesAPlannedOrRatedOtherThanTrueOrFalse(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	testserver.CreateTestIssue(t, handler, "LEG", "A run of steps")

	for _, value := range []string{"yes", "1", "True"} {
		refused := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/projects/LEG/plans?planned_or_rated="+value, nil, "alice")
		apitest.ExpectRefusal(t, "the plans of LEG with planned_or_rated="+value, refused, http.StatusBadRequest, "INVALID_QUERY", "planned_or_rated")
	}
	for _, value := range []string{"true", "false"} {
		apitest.ReadPlans(t, handler, "LEG", "?planned_or_rated="+value)
	}
}

// If this test fails because it is brittle, delete it.
func TestALaterVersionOfAnOwnersPlanReplacesThePlanOfItsRun(t *testing.T) {
	t.Parallel()
	handler := testserver.NewStepTestHandler(t)
	issue := testserver.CreateTestIssue(t, handler, "LEG", "A run of steps")
	id, document := uuid.NewString(), uuid.NewString()
	owner := func(version int, tasks []model.PlanTask) map[string]any {
		return map[string]any{
			"actor": apitest.DaemonSessionOf("LEG"), "generation": 1, "source": "owner",
			"artifact_id": document, "version": version, "tasks": tasks,
		}
	}
	first := []model.PlanTask{{ID: "api", Steps: []string{"implementer", "tester", "reviewer"}}}
	second := []model.PlanTask{{ID: "api", Steps: []string{"implementer", "reviewer"}}, {ID: "docs", Steps: []string{"implementer"}}}
	want := planRecordLine(&model.PlanRecord{
		ID: id, Issue: issue, Generation: 1, Source: "owner", ArtifactID: &document, Version: new(2), Tasks: second,
	})

	apitest.PutPlanRecordOK(t, handler, issue, id, owner(1, first))
	if written := apitest.PutPlanRecordOK(t, handler, issue, id, owner(2, second)); planRecordLine(&written) != want {
		t.Fatalf("version 2 of the plan answers\n%s\nwant\n%s", planRecordLine(&written), want)
	}
	if late := apitest.PutPlanRecordOK(t, handler, issue, id, owner(1, first)); planRecordLine(&late) != want {
		t.Fatalf("version 1 written after version 2 answers\n%s\nwant the plan as it stands\n%s", planRecordLine(&late), want)
	}

	apitest.CloseIssue(t, handler, issue)
	read := apitest.ReadPlans(t, handler, "LEG", "")
	if len(read.Issues) != 1 || read.Issues[0].Issue != issue {
		t.Fatalf("the read lists %d issues, want %s alone", len(read.Issues), issue)
	}
	if listed := planRecordLine(read.Issues[0].Plan); listed != want {
		t.Fatalf("the read lists %s with the plan\n%s\nwant\n%s", issue, listed, want)
	}
}

func planRecordLine(plan *model.PlanRecord) string {
	if plan == nil {
		return "no plan"
	}
	artifact, version := "null", "null"
	if plan.ArtifactID != nil {
		artifact = *plan.ArtifactID
	}
	if plan.Version != nil {
		version = strconv.Itoa(*plan.Version)
	}
	return fmt.Sprintf("%s %s gen %d %s artifact %s version %s tasks %v",
		plan.ID, plan.Issue, plan.Generation, plan.Source, artifact, version, plan.Tasks)
}

func TestAPlanWriteRefusesItsBadValues(t *testing.T) {
	t.Parallel()
	handler := testserver.NewStepTestHandler(t)
	issues := apitest.CreateListedIssues(t, handler, "LEG", 2)
	daemon := apitest.DaemonSessionOf("LEG")
	plan := apitest.DefaultPlanBody(daemon, 1)
	noSource := maps.Clone(plan)
	delete(noSource, "source")

	for _, row := range []struct {
		name  string
		body  map[string]any
		field string
	}{
		{"a source that is no source", apitest.WithFields(plan, map[string]any{"source": "mine"}), "source"},
		{"no source", noSource, "source"},
		{"no task", apitest.WithFields(plan, map[string]any{"tasks": []any{}}), "tasks"},
		{"a task with no steps", apitest.WithFields(plan, map[string]any{"tasks": []map[string]any{{"id": "default"}}}), "steps"},
		{"a task id that is no task id", apitest.WithFields(plan, map[string]any{"tasks": []map[string]any{{"id": "Default", "steps": []string{"planner"}}}}), "task"},
		{"a step that is no step", apitest.WithFields(plan, map[string]any{"tasks": []map[string]any{{"id": "default", "steps": []string{"Planner"}}}}), "steps"},
		{"a generation of 0", apitest.WithFields(plan, map[string]any{"generation": 0}), "generation"},
		{"an owner's plan with no document", apitest.WithFields(plan, map[string]any{"source": "owner", "version": 2}), "artifact_id"},
		{"an owner's plan with a document and no version", apitest.WithFields(plan, map[string]any{"source": "owner", "artifact_id": uuid.NewString()}), "version is required"},
		{"a default plan naming a version alone", apitest.WithFields(plan, map[string]any{"version": 2}), "version names"},
		{"a default plan naming a document alone", apitest.WithFields(plan, map[string]any{"artifact_id": uuid.NewString()}), "artifact_id names"},
	} {
		t.Run(row.name, func(t *testing.T) {
			response := apitest.PutPlanRecord(t, handler, issues[0], uuid.NewString(), row.body)
			apitest.ExpectRefusal(t, row.name, response, http.StatusBadRequest, contracts.PlanInputCode, row.field)
		})
	}
	over := strings.Repeat("r", 33)
	for _, step := range []string{over, over + ":owner"} {
		response := apitest.PutPlanRecord(t, handler, issues[0], uuid.NewString(),
			apitest.WithFields(plan, map[string]any{"tasks": []map[string]any{{"id": "default", "steps": []string{"planner", step}}}}))
		apitest.ExpectRefusal(t, "a step of "+step, response, http.StatusBadRequest, contracts.PlanInputCode, strconv.Quote(step), strconv.Quote(over))
	}
	request := httptest.NewRequest(http.MethodPut, "/api/v1/issues/"+issues[0]+"/plans/"+uuid.NewString(),
		bytes.NewReader([]byte(`{"actor":{"kind":"session","id":"legion-daemon:LEG"},"generation":1,"source":"default","tasks":"planner"}`)))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer agent-token")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	apitest.ExpectRefusal(t, "a tasks that is no list", response, http.StatusBadRequest, "INVALID_JSON")
	if apitest.HoldsPlan(t, handler, issues[0]) {
		t.Fatalf("the refused plans left a plan of %s, want none", issues[0])
	}

	id := uuid.NewString()
	apitest.PutPlanRecordOK(t, handler, issues[0], id, plan)
	other := apitest.PutPlanRecord(t, handler, issues[1], id, plan)
	apitest.ExpectRefusal(t, "the plan id of "+issues[0]+" on "+issues[1], other, http.StatusConflict, contracts.PlanOtherIssueCode, issues[0], issues[1])
}

// If this test fails because it is brittle, delete it.
func TestTheReadOfAProjectNamesEachIssuesVariant(t *testing.T) {
	t.Parallel()
	handler := testserver.NewStepTestHandler(t)
	drawn := testserver.CreateTestIssue(t, handler, "LEG", "An issue of an experiment")
	plain := apitest.CreateIssue(t, handler, map[string]any{"project": "LEG", "title": "Rotate the signing key"}, "alice").Key
	id := apitest.RecordRuns(t, handler, "LEG", drawn, apitest.Run{Kind: "step", Role: "implementer", Place: 2, Started: new(apitest.At(0))})[0]
	apitest.RecordRuns(t, handler, "LEG", plain, apitest.Run{Kind: "step", Role: "implementer", Place: 2, Started: new(apitest.At(0))})
	body := apitest.WithFields(apitest.StepIdentity(apitest.DaemonSessionOf("LEG")), map[string]any{"experiment": "planning", "variant": "b"})
	if written := apitest.PutExperiment(t, handler, drawn, id, body); written.Code != http.StatusOK {
		t.Fatalf("write the variant of %s: status=%d body=%s, want 200", drawn, written.Code, written.Body.String())
	}
	apitest.CloseIssue(t, handler, drawn)
	apitest.CloseIssue(t, handler, plain)

	got := map[string]string{}
	for _, issue := range apitest.ReadPlans(t, handler, "LEG", "").Issues {
		named := "null/null"
		if issue.Experiment != nil && issue.Variant != nil {
			named = *issue.Experiment + "/" + *issue.Variant
		}
		got[issue.Issue] = named
	}
	if want := map[string]string{drawn: "planning/b", plain: "null/null"}; !maps.Equal(got, want) {
		t.Fatalf("the read names the variants %v, want %v", got, want)
	}
}
