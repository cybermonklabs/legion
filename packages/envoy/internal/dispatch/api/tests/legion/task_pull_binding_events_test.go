//go:build testhooks

package legion_test

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/metrics"
)

// A plan that binds a pull request also stores events of that pull request: which issue lost it,
// which one gained it, and its end where it is no longer open. The server publishes and counts each
// once and names it in the answer, and in the answer of a repeated plan that cancels a task. A plan
// refused at its commit announces nothing.
func TestAPlanThatBindsAPullRequestAnnouncesEachEventItStores(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	recorded, moved, ended := model.PlanRecorded.Type(), model.IssuePullRequestAttributionChanged.Type(), model.PullRequestFinalized.Type()
	repositoryID, pullID := apitest.TestPullIDs(repo, 73)
	for _, tc := range []struct {
		name            string
		closed, another bool
		cancels         bool
		refused         bool
		want            map[string]int64
	}{
		{name: "no issue holds it", want: map[string]int64{recorded: 1, moved: 1}},
		{
			name:    "the plan's issue holds another pull request of its number",
			another: true, want: map[string]int64{recorded: 1, moved: 2},
		},
		{name: "it is closed", closed: true, want: map[string]int64{recorded: 1, moved: 1, ended: 1}},
		{name: "the plan also cancels a task", cancels: true, want: map[string]int64{recorded: 1, moved: 1}},
		{name: "the plan is refused at its commit", refused: true, want: map[string]int64{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			rig.ServeRepositoryRead(repo)
			testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), repo)
			testserver.ServeOriginalPull(t, rig, http.StatusOK, repo)
			if tc.closed || tc.another {
				apitest.SeedExec(t, rig.Database, "store a pull request of this name and number", `
					insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, event_at, checked_at,
						verified_head_repository, verified_repository_head_sha, verified_repository_event_at)
					values ($1, 73, $2, 'deps/x', 'main', 'open', $3, $3, $1, $2, $3)`,
					repo, apitest.TaskWorkflowHead, time.Date(2026, 12, 1, 0, 30, 0, 0, time.UTC))
			}
			if tc.closed {
				apitest.SeedExec(t, rig.Database, "close it", `
					update pull_request_heads set state = 'closed', pull_repository_id = $1, pull_request_id = $2 where number = 73`,
					repositoryID, pullID)
			}
			if tc.another {
				apitest.SeedExec(t, rig.Database, "make it another pull request, credited to the plan's issue", `
					update pull_request_heads set pull_request_id = $1, issue_key = $2, attribution_source = 'branch' where number = 73`,
					pullID+1, rig.Issue.Key)
			}
			planID := uuid.NewString()
			plan := map[string]any{
				"source": "default", "generation": 1,
				"tasks": []map[string]any{{"id": "check", "role": "reviewer", "pull_request": 73}},
			}
			if tc.cancels {
				rig.SetPlan(t, map[string]any{"id": "obsolete", "role": "implementer"})
				plan["generation"] = 2
				plan["cancellations"] = []map[string]string{{"task": "obsolete", "reason": "The bound pull request replaces it."}}
			}
			if tc.refused {
				apitest.RefuseEventsAtCommit(t, rig.Database, planID)
			}
			broker, registry := api.ServerDepsForTest(rig.Served).Events, metrics.New()
			broker.Count(registry)
			stream, unsubscribe := broker.Subscribe()
			defer unsubscribe()
			before := apitest.EventTypeRows(t, rig.Database)
			var last int64
			if err := rig.Database.Pool.QueryRow(t.Context(), `select coalesce(max(id), 0) from events`).Scan(&last); err != nil {
				t.Fatal(err)
			}

			answer := rig.Call(t, http.MethodPut, "/plans/"+planID, rig.Daemon, plan)

			if tc.refused != (answer.Code >= http.StatusInternalServerError) || !tc.refused && answer.Code != http.StatusOK {
				t.Fatalf("the plan answered %d %s", answer.Code, answer.Body)
			}
			announced := map[string]int64{}
			for more := true; more; {
				select {
				case event := <-stream:
					announced[event.Type]++
				default:
					more = false
				}
			}
			stored := apitest.GainedSince(before, apitest.EventTypeRows(t, rig.Database))
			counted := apitest.CommittedCounts(t, registry)
			if !maps.Equal(stored, tc.want) || !maps.Equal(announced, tc.want) || !maps.Equal(counted, tc.want) {
				t.Errorf("stored %v, announced %v and counted %v; want %v each", stored, announced, counted, tc.want)
			}
			if tc.refused {
				return
			}
			rows, err := rig.Database.Pool.Query(t.Context(), `select id from events where id > $1 order by id`, last)
			if err != nil {
				t.Fatal(err)
			}
			ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
			if err != nil {
				t.Fatal(err)
			}
			namesEach := func(what string, answer *httptest.ResponseRecorder) {
				t.Helper()
				named := apitest.DecodeBody[struct {
					Recipients model.WriteRecipients `json:"write_recipients"`
				}](t, apitest.WantStatus(t, what, answer, http.StatusOK)).Recipients.EventIDs
				if slices.Sort(named); !slices.Equal(named, ids) {
					t.Errorf("%s: the answer names the events %v, want %v", what, named, ids)
				}
			}
			namesEach("select the plan", answer)
			if tc.cancels {
				namesEach("repeat the plan", rig.Call(t, http.MethodPut, "/plans/"+planID, rig.Daemon, plan))
				if again := apitest.CommittedCounts(t, registry); !maps.Equal(again, tc.want) {
					t.Errorf("the repeated plan left the counts %v, want %v", again, tc.want)
				}
			}
		})
	}
}
