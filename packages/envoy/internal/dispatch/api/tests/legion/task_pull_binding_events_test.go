//go:build testhooks

package legion_test

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

// A plan that binds a pull request also stores events of that pull request: which issue lost it,
// which one gained it, and its end where it is no longer open. The server publishes and counts each
// once and names it in the answer. The same plan again announces nothing more, and one that cancels a
// task names the first answer's events. A plan refused at its commit announces nothing.
func TestAPlanThatBindsAPullRequestAnnouncesEachEventItStores(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	recorded, moved, ended := model.PlanRecorded.Type(), model.IssuePullRequestAttributionChanged.Type(), model.PullRequestFinalized.Type()
	_, pullID := apitest.TestPullIDs(repo, 73)
	for _, tc := range []struct {
		name    string
		another bool
		closed  []int
		cancels bool
		refused bool
		want    map[string]int64
	}{
		{name: "no issue holds it", want: map[string]int64{recorded: 1, moved: 1}},
		{
			name:    "the plan's issue holds another pull request of its number",
			another: true, want: map[string]int64{recorded: 1, moved: 2},
		},
		{name: "it is closed", closed: []int{73}, want: map[string]int64{recorded: 1, moved: 1, ended: 1}},
		{name: "the plan binds two closed ones", closed: []int{73, 74}, want: map[string]int64{recorded: 1, moved: 2, ended: 2}},
		{name: "the plan also cancels a task", cancels: true, want: map[string]int64{recorded: 1, moved: 1}},
		{name: "the plan is refused at its commit", refused: true, want: map[string]int64{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			rig.ServeRepositoryRead(repo)
			testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), repo)
			testserver.ServeOriginalPull(t, rig, http.StatusOK, repo)
			tasks := []map[string]any{{"id": "check", "role": "reviewer", "pull_request": 73}}
			if tc.another {
				storeOpenHead(t, rig.Database, repo, 73)
				apitest.SeedExec(t, rig.Database, "make it another pull request, credited to the plan's issue", `
					update pull_request_heads set pull_request_id = $1, issue_key = $2, attribution_source = 'branch' where number = 73`,
					pullID+1, rig.Issue.Key)
			}
			for i, number := range tc.closed {
				storeClosedHead(t, rig.Database, repo, number)
				if i > 0 {
					tasks = append(tasks, map[string]any{"id": fmt.Sprintf("check-%d", number), "role": "reviewer", "pull_request": number})
				}
			}
			planID := uuid.NewString()
			plan := map[string]any{"source": "default", "generation": 1, "tasks": tasks}
			if tc.cancels {
				rig.SetPlan(t, map[string]any{"id": "obsolete", "role": "implementer"})
				plan["generation"] = 2
				plan["cancellations"] = []map[string]string{{"task": "obsolete", "reason": "The bound pull request replaces it."}}
			}
			if tc.refused {
				apitest.RefuseEventsAtCommit(t, rig.Database, planID)
			}
			stored, repeat := wantPlanEvents(t, rig, tc.want, func() *httptest.ResponseRecorder {
				return rig.Call(t, http.MethodPut, "/plans/"+planID, rig.Daemon, plan)
			})
			if tc.cancels {
				if named := slices.Sorted(slices.Values(apitest.NamedEventIDs(t, repeat))); !slices.Equal(named, stored) {
					t.Errorf("the repeated plan names the events %v, want %v", named, stored)
				}
			}
		})
	}
}

// A plan that drops a task another issue waits for is committed with the notice to that issue's
// architect. The events of the pull request it binds are announced with the notice.
//
//nolint:paralleltest // The staged writer setting is process-wide.
func TestAPlanThatDropsAnAwaitedTaskAnnouncesItsPullRequestsEvents(t *testing.T) {
	apitest.UseQualifiedPlanWriter(t)
	const repo = "acme/widgets"
	tour := testserver.NewRouteTour(t)
	apitest.ActivateQualifiedNeedFixture(t, tour.Database)
	producer := testserver.NewDependencyPlanIssue(t, tour, "target", "independent")
	consumer := testserver.NewDependencyPlanIssue(t, tour, "wait")
	producer.ServeRepositoryRead(repo)
	testserver.SetDefaultRepository(t, producer.Handler, core.LegionProjectOfForTest(producer.Issue.Key), repo)
	storeClosedHead(t, tour.Database, repo, 73)
	apitest.WantStatus(t, "wait for the task", tour.Serve(consumer.Selection(t, uuid.NewString(), 2,
		apitest.GraphTask("wait", producer.Need("target")))), http.StatusOK)
	kept := apitest.GraphTask("independent")
	kept["pull_request"] = 73
	planID := uuid.NewString()

	wantPlanEvents(t, producer.TaskWorkflowRig, map[string]int64{
		model.PlanRecorded.Type(): 1, model.CommentCreated.Type(): 1,
		model.IssuePullRequestAttributionChanged.Type(): 1, model.PullRequestFinalized.Type(): 1,
	}, func() *httptest.ResponseRecorder {
		return tour.Serve(producer.Selection(t, planID, 2, kept))
	})
}

// A plan that binds a merged pull request finishes the issues that the merge delivered, so it also
// stores a notice for each of the two issues that waited on one of them. The plan stores a third, as
// every plan does for an issue that waits on its own issue. Each notice is announced once.
func TestAPlanThatBindsAMergeAnnouncesTheIssuesItFrees(t *testing.T) {
	t.Parallel()
	repo := apitest.ProtectedDeliveryRepo
	rig := testserver.NewTaskWorkflowRig(t)
	apitest.EnablePlannedBlockerDelivery(t, rig.Database)
	rig.ServeRepositoryRead(repo)
	testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), repo)
	joined := testserver.NewRule7Issue(t, rig, "Merged into the bound pull request")
	for _, blocker := range []string{joined, rig.Issue.Key} {
		waiter := testserver.NewRule7Issue(t, rig, "Waits on "+blocker)
		apitest.SeedExec(t, rig.Database, "start the waiting issue", `update issues set status = 'todo' where key = $1`, waiter)
		apitest.SeedExec(t, rig.Database, "block it", `insert into issue_links (issue_key, kind, target_key) values ($1, 'blocked_by', $2)`, waiter, blocker)
	}
	now := time.Now().UTC()
	merged := func(number int, mergeCommit string) delivery.PullRequestHead {
		return apitest.WithTestPullIDs(delivery.PullRequestHead{
			Repo: repo, Number: number, HeadSHA: apitest.DeliveryHeadSHA(number), HeadRef: fmt.Sprintf("work-%d", number), BaseRef: "main",
			State: "merged", MergeCommitSHA: mergeCommit, MergedAt: &now, AttributionSource: "none",
			VerifiedHeadRepository: repo, EventAt: &now, CheckedAt: &now,
		})
	}
	bound := merged(73, strings.Repeat("9b", 20))
	source := merged(74, bound.HeadSHA)
	source.IssueKey, source.AttributionSource, source.AttributionComplete = &joined, "title", true
	for _, head := range []delivery.PullRequestHead{bound, source} {
		if err := delivery.UpsertPullRequestHead(t.Context(), rig.Database.Pool, rig.Served.Deps.Events, head); err != nil {
			t.Fatal(err)
		}
	}
	planID := uuid.NewString()

	wantPlanEvents(t, rig, map[string]int64{
		model.PlanRecorded.Type(): 1, model.IssuePullRequestAttributionChanged.Type(): 1,
		model.PullRequestFinalized.Type(): 1, model.IssueEligibilityChangedEventType: 3,
	}, func() *httptest.ResponseRecorder {
		return rig.Call(t, http.MethodPut, "/plans/"+planID, rig.Daemon, map[string]any{
			"source": "default", "generation": 1,
			"tasks": []map[string]any{{"id": "verify", "role": "reviewer", "repository": repo, "pull_request": 73}},
		})
	})
}

func storeOpenHead(t *testing.T, database *store.Store, repo string, number int) {
	t.Helper()
	apitest.SeedExec(t, database, "store a pull request of this name and number", `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, event_at, checked_at,
			verified_head_repository, verified_repository_head_sha, verified_repository_event_at)
		values ($1, $2, $3, 'deps/x', 'main', 'open', $4, $4, $1, $3, $4)`,
		repo, number, apitest.TaskWorkflowHead, time.Date(2026, 12, 1, 0, 30, 0, 0, time.UTC))
}

func storeClosedHead(t *testing.T, database *store.Store, repo string, number int) {
	t.Helper()
	storeOpenHead(t, database, repo, number)
	repositoryID, pullID := apitest.TestPullIDs(repo, number)
	apitest.SeedExec(t, database, "close it", `
		update pull_request_heads set state = 'closed', pull_repository_id = $1, pull_request_id = $2 where number = $3`,
		repositoryID, pullID, number)
}

func wantPlanEvents(t *testing.T, rig testserver.TaskWorkflowRig, want map[string]int64, send func() *httptest.ResponseRecorder) (stored []int64, repeat *httptest.ResponseRecorder) {
	t.Helper()
	broker, registry := api.ServerDepsForTest(rig.Served).Events, metrics.New()
	broker.Count(registry)
	stream, unsubscribe := broker.Subscribe()
	t.Cleanup(unsubscribe)
	before, last := apitest.EventTypeRows(t, rig.Database), apitest.LastEventID(t, rig.Database)
	announced := map[string]int64{}
	require := func(when string) {
		t.Helper()
		for _, eventType := range apitest.AnnouncedTypes(t, stream) {
			announced[eventType]++
		}
		gained, counted := apitest.GainedSince(before, apitest.EventTypeRows(t, rig.Database)), apitest.CommittedCounts(t, registry)
		if !maps.Equal(gained, want) || !maps.Equal(announced, want) || !maps.Equal(counted, want) {
			t.Errorf("%s: stored %v, announced %v and counted %v; want %v each", when, gained, announced, counted, want)
		}
	}

	answer := send()
	if len(want) == 0 {
		if answer.Code < http.StatusInternalServerError {
			t.Fatalf("the plan refused at its commit answered %d %s, want a server error", answer.Code, answer.Body)
		}
		require("after the refused plan")
		return nil, nil
	}
	apitest.WantStatus(t, "select the plan", answer, http.StatusOK)
	require("after the plan")
	rows, err := rig.Database.Pool.Query(t.Context(), `select id from events where id > $1 order by id`, last)
	if err != nil {
		t.Fatal(err)
	}
	if stored, err = pgx.CollectRows(rows, pgx.RowTo[int64]); err != nil {
		t.Fatal(err)
	}
	if named := slices.Sorted(slices.Values(apitest.NamedEventIDs(t, answer))); !slices.Equal(named, stored) {
		t.Errorf("the answer names the events %v, want %v", named, stored)
	}

	repeat = apitest.WantStatus(t, "send the same plan again", send(), http.StatusOK)
	require("after the same plan again")
	return stored, repeat
}
