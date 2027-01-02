//go:build testhooks

package workflow_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

func TestTaskCutoverResultPullRequestIsIndependentOfLaunchPlacement(t *testing.T) {
	t.Parallel()
	const (
		repo = "acme/widgets"
		pull = 70
	)
	for _, tc := range []struct {
		name       string
		pullHead   string
		attributed bool
		named      bool
		delivered  bool
	}{
		{name: "exact attributed output", pullHead: apitest.TaskWorkflowHead, attributed: true, named: true, delivered: true},
		{name: "different head", pullHead: strings.Repeat("e", 40), attributed: true, named: true},
		{name: "linked pull request without attribution", pullHead: apitest.TaskWorkflowHead, named: true},
		{name: "report without a pull request", pullHead: apitest.TaskWorkflowHead, attributed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			testserver.SetDefaultRepository(t, rig.Handler, core.LegionProjectOfForTest(rig.Issue.Key), repo)
			if _, err := rig.Database.Pool.Exec(t.Context(), `
				insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
				values ($1, 'main', $2, '{}', now())
				on conflict (repo) do update set default_branch = excluded.default_branch
			`, repo, strings.Repeat("b", 40)); err != nil {
				t.Fatal(err)
			}
			rig.SetPlan(t, map[string]any{"id": "source", "role": "implementer"},
				map[string]any{"id": "dependent", "role": "implementer", "needs": []string{"source"}})
			team := uuid.NewString()
			attempt := rig.Take(t, "source", team)
			worker := rig.Worker(t, "session-0123456789abcdef")
			binding := rig.Confirm(t, attempt, team, worker)
			rig.Github.RejectRequests(t)
			url := "https://github.com/acme/widgets/pull/70"
			if !tc.attributed {
				apitest.WantStatus(t, "link a pull request without claiming its work", rig.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"),
					map[string]any{"external_links": []map[string]string{{"url": url}}}), http.StatusOK)
			}
			read := func(state string) {
				t.Helper()
				now := time.Now().UTC()
				head := delivery.PullRequestHead{
					Repo: repo, Number: pull, HeadSHA: tc.pullHead, HeadRef: "legion/work", BaseRef: "main",
					PullRepositoryID: 31, PullRequestID: pull,
					State: state, AttributionComplete: true, AttributionSource: "none", URL: url,
					EventAt: &now, CheckedAt: &now,
				}
				if tc.attributed {
					head.IssueKey, head.AttributionSource = &rig.Issue.Key, "title"
					head.VerifiedHeadRepository = repo
				}
				if state == "merged" {
					head.MergeCommitSHA, head.MergedAt = strings.Repeat("c", 40), &now
				}
				if err := delivery.UpsertPullRequestHead(t.Context(), rig.Database.Pool, nil, head); err != nil {
					t.Fatalf("record the stored pull request in state %s: %v", state, err)
				}
			}
			read("open")
			body := map[string]any{
				"launch": 1, "binding_id": binding, "summary": "Finished the source task",
				"commit": apitest.TaskWorkflowHead, "body": "{}",
			}
			if tc.named {
				body["pull_request"] = map[string]any{"repository": repo, "number": pull, "repository_id": 31, "pull_id": pull}
			}
			response := rig.Serve(rig.ReportRequest(t, attempt, worker, body, uuid.NewString()))
			if tc.delivered || !tc.named {
				apitest.WantStatus(t, "record an exact authored result", response, http.StatusOK)
			} else if response.Code != http.StatusOK && response.Code != http.StatusConflict {
				t.Fatalf("report with unusable pull request evidence = %d %s", response.Code, response.Body.String())
			}
			assertDelivery := func(want bool) {
				t.Helper()
				type attemptEvidence struct {
					ID        string `json:"id"`
					Delivered bool   `json:"delivered"`
					Launches  []struct {
						Placement struct {
							Pull int `json:"pull_request"`
						} `json:"placement"`
					} `json:"launches"`
				}
				read := apitest.DecodeBody[struct {
					Attempts []attemptEvidence `json:"attempts"`
				}](t, apitest.WantStatus(t, "read task delivery evidence", rig.Call(t, http.MethodGet, "/workflow", testserver.TourPerson("alice"), nil), http.StatusOK))
				for _, got := range read.Attempts {
					if got.ID != attempt {
						continue
					}
					if got.Delivered != want || len(got.Launches) != 1 || got.Launches[0].Placement.Pull != 0 {
						t.Fatalf("attempt %s has %+v, want delivered=%t and the original launch still unbound to a pull request", attempt, got, want)
					}
					return
				}
				t.Fatalf("attempt %s absent from its issue workflow", attempt)
			}
			assertDelivery(false)
			read("merged")
			assertDelivery(tc.delivered)
		})
	}
}

func TestAResultPullAttributedAfterAcceptanceReleasesItsDependent(t *testing.T) {
	t.Parallel()
	const repo, number, repositoryID = "acme/widgets", 70, int64(31)
	pullID := apitest.TestPullID(repositoryID, number)
	for _, tc := range []struct {
		name         string
		unidentified bool
		stopped      bool
		cancelled    bool
		unlinked     bool
	}{
		{name: "receipt accepted before attribution"},
		{name: "receipt accepted and merged with no issue", unlinked: true},
		{name: "stop while the event is missing", stopped: true},
		{name: "cancelled in a new plan while the event is missing", cancelled: true},
		{name: "missing original identity", unidentified: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			f := testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: uuid.NewString()}
			rig.ServeRepositoryRead(repo)
			f.Github.Answer(http.MethodGet, "/repos/"+repo, func(w http.ResponseWriter, _ *http.Request) {
				core.WriteJSON(w, http.StatusOK, map[string]any{"id": repositoryID, "full_name": repo, "default_branch": "main"})
			})
			testserver.SetDefaultRepository(t, f.Handler, core.LegionProjectOfForTest(f.Issue.Key), repo)
			apitest.SeedExec(t, f.Database, "record the protected default branch", `insert into merge_window_repositories
				(repo, default_branch, base_sha, required_checks, read_at) values ($1, 'main', 'base', '{}', now())`, repo)
			f.SetPlan(t, map[string]any{"id": "source", "role": "implementer", "merges": true},
				map[string]any{"id": "dependent", "role": "implementer", "merges": false, "needs": []string{"source"}})
			attempt := f.Take(t, "source", f.Team)
			worker := f.Worker(t, "session-0123456789abcdef")
			f.Github.RejectRequests(t)
			binding := f.Confirm(t, attempt, f.Team, worker)

			url := fmt.Sprintf("https://github.com/%s/pull/%d", repo, number)
			now := time.Now().UTC()
			facts := report.Facts{
				Summary: "Finished the source task", Commit: apitest.TaskWorkflowHead, Body: "{}",
				PullRequest: &report.ResultPullRequest{Repository: repo, Number: number},
			}
			if !tc.unidentified {
				facts.PullRequest.RepositoryID, facts.PullRequest.PullID = repositoryID, pullID
			}
			if tc.unidentified || tc.stopped || tc.cancelled {
				apitest.RequireRefused(t, f.Submit(t, attempt, binding, worker, facts), http.StatusServiceUnavailable, "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE")
				if apitest.TaskAttemptIn(t, f.Workflow(t), attempt).Report != nil {
					t.Fatal("unproved identity left an accepted receipt")
				}
			}
			if tc.unidentified {
				apitest.WriteKnownMergeOnBase(t, f.Database, repo, number, apitest.TaskWorkflowHead, f.Issue.Key, "main", strings.Repeat("d", 40))
				apitest.SeedExec(t, f.Database, "an earlier release recorded the merge without GitHub IDs", `update pull_request_heads
					set pull_repository_id = null, pull_request_id = null where repo = $1 and number = $2`, repo, number)
				apitest.RequireRefused(t, f.Submit(t, attempt, binding, worker, facts), http.StatusServiceUnavailable, "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE")
				if apitest.TaskAttemptIn(t, f.Workflow(t), attempt).Report != nil {
					t.Fatal("a later attributed row gave an unidentified submission a receipt")
				}
				return
			}
			if tc.stopped || tc.cancelled {
				if tc.cancelled {
					apitest.WantStatus(t, "cancel the task in a new plan version while the pull event is missing",
						f.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), f.Daemon, map[string]any{
							"source": "default", "generation": 2,
							"tasks":         []map[string]any{{"id": "dependent", "role": "implementer"}},
							"cancellations": []map[string]string{{"task": "source", "reason": "Nobody can confirm its pull request."}},
						}), http.StatusOK)
				} else {
					apitest.WantStatus(t, "retire the launch while the pull event is missing",
						f.Call(t, http.MethodDelete, "/runs/"+attempt+"/launches/1?cancel=true", f.Daemon, nil), http.StatusOK)
				}
				history := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "replay a stopped launch as history",
					f.Submit(t, attempt, binding, worker, facts), http.StatusOK))
				if history.Status != report.Historical || !reflect.DeepEqual(history.Facts, facts) {
					t.Fatalf("the stopped launch's pending report returned %+v", history)
				}
				return
			}
			if err := delivery.UpsertPullRequestHead(t.Context(), f.Database.Pool, api.ServerDepsForTest(f.Served).Events, delivery.PullRequestHead{
				Repo: repo, Number: number, PullRepositoryID: repositoryID, PullRequestID: pullID,
				HeadSHA: apitest.TaskWorkflowHead, HeadRef: "legion/work", BaseRef: "main", State: "open",
				URL: url, EventAt: &now, CheckedAt: &now,
			}); err != nil {
				t.Fatal(err)
			}
			receipt := f.ReportFor(t, attempt, binding, worker, facts)
			var checked bool
			var savedRepo, savedPull int64
			if err := f.Database.Pool.QueryRow(t.Context(), `select pull_identity_checked,
				coalesce(pull_repository_id, 0), coalesce(pull_request_id, 0) from workflow_run_reports where id = $1`,
				receipt.ID).Scan(&checked, &savedRepo, &savedPull); err != nil {
				t.Fatal(err)
			}
			t.Logf("accepted receipt %s before attribution: identity checked=%t, repository ID=%d, pull ID=%d",
				receipt.ID, checked, savedRepo, savedPull)
			if checked || savedRepo != repositoryID || savedPull != pullID {
				t.Fatal("the receipt did not preserve its immutable IDs while attribution was pending")
			}
			requireDelivery := func(want bool) {
				t.Helper()
				workflow := f.Workflow(t)
				source := apitest.TaskAttemptIn(t, workflow, attempt)
				ready := apitest.TaskSlotIn(t, workflow, "dependent").Ready
				if source.Report == nil || source.Report.ID != receipt.ID || source.Delivered != want || ready != want {
					t.Fatalf("receipt %s: source delivered=%t and dependent ready=%t, want both %t",
						receipt.ID, source.Delivered, ready, want)
				}
			}
			requireDelivery(false)
			linked, source := &f.Issue.Key, "title"
			if tc.unlinked {
				linked, source = nil, "none"
			}
			recordMerge := func() {
				t.Helper()
				now := time.Now().UTC()
				if err := delivery.UpsertPullRequestHead(t.Context(), f.Database.Pool, api.ServerDepsForTest(f.Served).Events, delivery.PullRequestHead{
					Repo: repo, Number: number, PullRepositoryID: repositoryID, PullRequestID: pullID,
					HeadSHA: apitest.TaskWorkflowHead, HeadRef: "legion/work", BaseRef: "main", State: "merged",
					VerifiedHeadRepository: repo,
					IssueKey:               linked, AttributionSource: source, AttributionComplete: true, URL: url,
					MergedAt: &now, EventAt: &now, CheckedAt: &now, MergeCommitSHA: strings.Repeat("c", 40),
				}); err != nil {
					t.Fatal(err)
				}
			}
			recordMerge()
			if tc.unlinked {
				var key *string
				var complete bool
				if err := f.Database.Pool.QueryRow(t.Context(), `select issue_key, attribution_complete from pull_request_heads
					where repo = $1 and number = $2`, repo, number).Scan(&key, &complete); err != nil {
					t.Fatal(err)
				}
				source := apitest.TaskAttemptIn(t, f.Workflow(t), attempt)
				close := testserver.CloseRig{RouteTour: f.RouteTour, Issue: f.Issue.Key, Daemon: f.Daemon}
				answer := close.Close(t, f.Daemon, uuid.NewString(), close.Revision(t))
				t.Logf("PROBE stored issue nil=%t complete=%t delivered=%t close=%d %s", key == nil, complete, source.Delivered, answer.Code, answer.Body.String())
				return
			}
			if got := len(f.Workflow(t).PullRequests); got != 1 {
				t.Fatalf("workflow sees %d attributed pulls, want 1", got)
			}
			if replay := f.ReportFor(t, attempt, binding, worker, facts); !reflect.DeepEqual(replay, receipt) {
				t.Fatalf("report replay returned %+v, want original receipt %+v", replay, receipt)
			}
			requireDelivery(true)
			path := "/tasks/dependent/take"
			input := apitest.TakeTaskBody(f.Team, uuid.NewString(), f.Revision(t, "dependent"))
			grant := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take the released dependent",
				f.Call(t, http.MethodPost, path, f.Daemon, input), http.StatusOK))
			recordMerge()
			f.ReportFor(t, attempt, binding, worker, facts)
			repeated := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "replay that take after duplicate delivery",
				f.Call(t, http.MethodPost, path, f.Daemon, input), http.StatusOK))
			if repeated != grant {
				t.Fatalf("take replay granted %+v, want %+v", repeated, grant)
			}
			apitest.WantStatus(t, "the dependent cannot be taken again with a new request",
				f.Call(t, http.MethodPost, path, f.Daemon, apitest.TakeTaskBody(f.Team, uuid.NewString(), f.Revision(t, "dependent"))), http.StatusConflict)
			snapshot := f.Workflow(t)
			if len(snapshot.Attempts) != 2 || apitest.TaskSlotIn(t, snapshot, "dependent").Ready {
				t.Fatalf("replaying %s released the dependent more than once: %+v", receipt.ID, snapshot.Attempts)
			}
			close := testserver.CloseRig{RouteTour: f.RouteTour, Issue: f.Issue.Key, Daemon: f.Daemon}
			testserver.WantClosed(t, close.Close(t, f.Daemon, uuid.NewString(), close.Revision(t)), core.CloseOutcomeClosedForTest)
			if close.Status(t) != "done" || close.Events(t, "issue.closed") != 1 {
				t.Fatal("verified close did not credit the merge of the pull accepted before attribution")
			}
		})
	}
}

func TestAVerifiedCloseUsesConsistentObservationsOfTheReportedPull(t *testing.T) {
	t.Parallel()
	const repo, renamed, number = "acme/widgets", "acme/widgets-renamed", 70
	repositoryID, pullID := apitest.TestPullIDs(repo, number)
	merge, otherHead := strings.Repeat("c", 40), strings.Repeat("b", 40)
	middle := time.Now().UTC().Truncate(time.Second).Add(-3 * time.Hour)
	before, after := middle.Add(-time.Hour), middle.Add(time.Hour)
	edited := middle.Add(2 * time.Hour)
	type observation struct {
		state, head, merge   string
		eventAt, mergedAt    *time.Time
		repositoryID, pullID int64
	}
	closed := func(at *time.Time) observation {
		return observation{state: "closed", head: apitest.TaskWorkflowHead, eventAt: at, repositoryID: repositoryID, pullID: pullID}
	}
	merged := func(eventAt, mergedAt *time.Time, head, commit string) observation {
		return observation{state: "merged", head: head, merge: commit, eventAt: eventAt, mergedAt: mergedAt,
			repositoryID: repositoryID, pullID: pullID}
	}
	landed := merged(&middle, &middle, apitest.TaskWorkflowHead, merge)
	for _, tc := range []struct {
		name      string
		rows      [2]observation
		delivered bool
	}{
		{name: "closed before merge", rows: [2]observation{closed(&before), landed}, delivered: true},
		{name: "closed after merge", rows: [2]observation{closed(&after), landed}},
		{name: "equal seconds", rows: [2]observation{closed(&middle), landed}, delivered: true},
		{name: "undated closure", rows: [2]observation{closed(nil), landed}},
		{name: "undated merge beside dated closure", rows: [2]observation{closed(&middle), merged(nil, nil, apitest.TaskWorkflowHead, merge)}},
		{name: "both undated", rows: [2]observation{closed(nil), merged(nil, nil, apitest.TaskWorkflowHead, merge)}},
		{name: "merge update missing but merge time known", rows: [2]observation{closed(&before), merged(nil, &middle, apitest.TaskWorkflowHead, merge)}, delivered: true},
		{name: "fallback closed before merge", rows: [2]observation{closed(&before), merged(&middle, nil, apitest.TaskWorkflowHead, merge)}, delivered: true},
		{name: "fallback closed after merge", rows: [2]observation{closed(&after), merged(&middle, nil, apitest.TaskWorkflowHead, merge)}},
		{name: "fallback equal seconds", rows: [2]observation{closed(&middle), merged(&middle, nil, apitest.TaskWorkflowHead, merge)}, delivered: true},
		{name: "fallback undated closure", rows: [2]observation{closed(nil), merged(&middle, nil, apitest.TaskWorkflowHead, merge)}},
		{name: "edit after merge cannot hide closure", rows: [2]observation{closed(&after), merged(&edited, &middle, apitest.TaskWorkflowHead, merge)}},
		{name: "older closed pull reopens and merges", rows: [2]observation{closed(&before), merged(&edited, &middle, apitest.TaskWorkflowHead, merge)}, delivered: true},
		{name: "genuine rename", rows: [2]observation{
			{state: "open", head: apitest.TaskWorkflowHead, eventAt: &before, repositoryID: repositoryID, pullID: pullID}, landed}, delivered: true},
		{name: "rename with an older open head", rows: [2]observation{
			{state: "open", head: otherHead, eventAt: &before, repositoryID: repositoryID, pullID: pullID}, landed}, delivered: true},
		{name: "matching merged observations", rows: [2]observation{landed, landed}, delivered: true},
		{name: "merged observations need no ordering without a closure", rows: [2]observation{
			merged(nil, nil, apitest.TaskWorkflowHead, merge), merged(nil, nil, apitest.TaskWorkflowHead, merge)}, delivered: true},
		{name: "different merge commits", rows: [2]observation{landed, merged(&after, &middle, apitest.TaskWorkflowHead, strings.Repeat("d", 40))}},
		{name: "stale reported head beside different current head", rows: [2]observation{landed, merged(&after, &middle, otherHead, merge)}},
		{name: "neither incompatible head is the reported commit", rows: [2]observation{
			merged(&middle, &middle, otherHead, merge), merged(&after, &middle, strings.Repeat("e", 40), merge)}},
	} {
		for _, input := range []struct {
			name     string
			reversed bool
		}{
			{name: "after_attribution/original_order"},
			{name: "after_attribution/reversed_order", reversed: true},
		} {
			t.Run(tc.name+"/"+input.name, func(t *testing.T) {
				t.Parallel()
				rig := testserver.NewTaskWorkflowRig(t)
				f := testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: uuid.NewString()}
				f.ServeTaskPullIdentity(repo, number)
				testserver.SetDefaultRepository(t, f.Handler, core.LegionProjectOfForTest(f.Issue.Key), repo)
				apitest.SeedExec(t, f.Database, "record the protected default branches", `insert into merge_window_repositories
					(repo, default_branch, base_sha, required_checks, read_at)
					values ($1, 'main', 'base', '{}', now()), ($2, 'main', 'base', '{}', now())`, repo, renamed)
				f.SetPlan(t, map[string]any{"id": "source", "role": "implementer", "merges": true},
					map[string]any{"id": "dependent", "role": "implementer", "merges": false, "needs": []string{"source"}})
				attempt := f.Take(t, "source", f.Team)
				f.Github.RejectRequests(t)
				worker := f.Worker(t, "session-0123456789abcdef")
				binding := f.Confirm(t, attempt, f.Team, worker)
				record := func(name string, row observation) {
					t.Helper()
					checkedAt := time.Now().UTC()
					if err := delivery.UpsertPullRequestHead(t.Context(), f.Database.Pool, api.ServerDepsForTest(f.Served).Events, delivery.PullRequestHead{
						Repo: name, Number: number, HeadSHA: row.head, HeadRef: "legion/work", BaseRef: "main", State: row.state,
						IssueKey: &f.Issue.Key, AttributionSource: "title", AttributionComplete: true,
						EventAt: row.eventAt, CheckedAt: &checkedAt, MergeCommitSHA: row.merge, MergedAt: row.mergedAt,
						PullRepositoryID: row.repositoryID, PullRequestID: row.pullID, VerifiedHeadRepository: name,
					}); err != nil {
						t.Fatalf("record the pull observation for %s#%d: %v", name, number, err)
					}
					if row.eventAt == nil && row.state == "merged" {
						apitest.SeedExec(t, f.Database, "restore the undated observation's recorded GitHub head repository", `
							insert into pull_request_window_facts
								(repo, number, head_sha, cross_repository, verified_cross_repository, verified_pull_repository_id,
								 verified_pull_request_id, verified_repository_head_sha, verified_repository_received_at)
							values ($1, $2, $3, false, false, $4, $5, $3, clock_timestamp())
							on conflict (repo, number) do update set cross_repository = excluded.cross_repository,
								verified_cross_repository = excluded.verified_cross_repository,
								verified_pull_repository_id = excluded.verified_pull_repository_id,
								verified_pull_request_id = excluded.verified_pull_request_id,
								verified_repository_head_sha = excluded.verified_repository_head_sha,
								verified_repository_event_at = excluded.verified_repository_event_at,
								verified_repository_received_at = excluded.verified_repository_received_at
							where pull_request_window_facts.head_sha = excluded.head_sha and pull_request_window_facts.event_at is null`,
							strings.ToLower(name), number, row.head, row.repositoryID, row.pullID)
					}
				}
				record(repo, observation{state: "open", head: apitest.TaskWorkflowHead, eventAt: &before, repositoryID: repositoryID, pullID: pullID})
				receipt := f.ReportFor(t, attempt, binding, worker, report.Facts{
					Summary: "Finished the source task", Commit: apitest.TaskWorkflowHead, Body: "{}",
					PullRequest: &report.ResultPullRequest{Repository: repo, Number: number, RepositoryID: repositoryID, PullID: pullID},
				})
				var checked bool
				var savedRepositoryID, savedPullID int64
				if err := f.Database.Pool.QueryRow(t.Context(), `select pull_identity_checked,
					coalesce(pull_repository_id, 0), coalesce(pull_request_id, 0)
					from workflow_run_reports where id = $1`, receipt.ID).Scan(&checked, &savedRepositoryID, &savedPullID); err != nil {
					t.Fatal(err)
				}
				if !checked || savedRepositoryID != repositoryID || savedPullID != pullID {
					t.Fatalf("receipt identity checked=%t, IDs=(%d,%d); want checked with IDs=(%d,%d)",
						checked, savedRepositoryID, savedPullID, repositoryID, pullID)
				}
				apitest.SeedExec(t, f.Database, "replace the acceptance observation with the final evidence", `delete from pull_request_heads where repo = $1 and number = $2`, repo, number)
				names := [2]string{repo, renamed}
				if input.reversed {
					// The reader sorts by repository, so exchange the names to reverse its row order.
					names[0], names[1] = names[1], names[0]
				}
				for i, row := range tc.rows {
					record(names[i], row)
				}
				workflow := f.Workflow(t)
				if len(workflow.PullRequests) != 2 {
					t.Fatalf("workflow sees %d attributed observations, want 2", len(workflow.PullRequests))
				}
				for _, pull := range workflow.PullRequests {
					if pull.Protected != (pull.State == "merged") {
						t.Fatalf("pull %s in state %s has protected=%t before observation agreement is judged", pull.Repository, pull.State, pull.Protected)
					}
				}
				var firstName string
				if err := f.Database.Pool.QueryRow(t.Context(), `select least($1::text, $2::text)`, names[0], names[1]).Scan(&firstName); err != nil {
					t.Fatal(err)
				}
				firstRow := tc.rows[0]
				if firstName == names[1] {
					firstRow = tc.rows[1]
				}
				if got := workflow.PullRequests[0]; got.Repository != firstName || got.State != firstRow.state || got.Head != firstRow.head {
					t.Fatalf("reader did not see the expected first observation: %+v, want %s %s %s",
						got, firstName, firstRow.state, firstRow.head)
				}
				t.Logf("reader order: %s %s %s; %s %s %s", workflow.PullRequests[0].Repository,
					workflow.PullRequests[0].State, workflow.PullRequests[0].Head, workflow.PullRequests[1].Repository,
					workflow.PullRequests[1].State, workflow.PullRequests[1].Head)
				source := apitest.TaskAttemptIn(t, workflow, attempt)
				ready := apitest.TaskSlotIn(t, workflow, "dependent").Ready
				path := "/tasks/dependent/take"
				input := apitest.TakeTaskBody(f.Team, uuid.NewString(), f.Revision(t, "dependent"))
				take := f.Call(t, http.MethodPost, path, f.Daemon, input)
				if take.Code == http.StatusOK {
					grant := apitest.DecodeBody[apitest.TaskTakeResult](t, take)
					if grant.Attempt == "" || grant.TeamRun != f.Team {
						t.Fatalf("take returned invalid grant %+v", grant)
					}
				}
				close := testserver.CloseRig{RouteTour: f.RouteTour, Issue: f.Issue.Key, Daemon: f.Daemon}
				response := close.Close(t, f.Daemon, uuid.NewString(), close.Revision(t))
				t.Logf("identity checked=%t, delivered=%t, dependent ready=%t, take=%d, verified close=%d",
					checked, source.Delivered, ready, take.Code, response.Code)
				if source.Report == nil || source.Report.ID != receipt.ID || source.Delivered != tc.delivered || ready != tc.delivered {
					t.Errorf("receipt %s: delivered=%t dependent ready=%t, want both %t", receipt.ID, source.Delivered, ready, tc.delivered)
				}
				if tc.delivered {
					testserver.WantClosed(t, response, core.CloseOutcomeClosedForTest)
					apitest.WantStatus(t, "take the released dependent", take, http.StatusOK)
					if close.Status(t) != "done" || close.Events(t, "issue.closed") != 1 {
						t.Fatal("verified close did not close the issue exactly once")
					}
				} else {
					testserver.WantCloseRefused(t, response, apicode.CloseDeliveryMissing, "source")
					apitest.WantStatus(t, "take the blocked dependent", take, http.StatusConflict)
					if close.Status(t) == "done" || close.Events(t, "issue.closed") != 0 || len(f.Workflow(t).Attempts) != 1 {
						t.Fatal("contradictory observations closed the issue or started the dependent")
					}
				}
			})
		}
	}
}

func TestAPlacementReportChecksTheIdentityRecordedAtLaunch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		atLaunch bool
		repoOnly bool
		noPull   bool
		replace  bool
		rename   bool
	}{
		{name: "repository-only observation leaves the launch pull ID unknown", atLaunch: true, repoOnly: true},
		{name: "pull number assigned with no IDs observed"},
		{name: "launch before a pull number is assigned", noPull: true},
		{name: "same name reused after launch", atLaunch: true, replace: true},
		{name: "original pull observed under a renamed repository", atLaunch: true, rename: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := testserver.NewTaskSettlementFixture(t, map[string]any{"id": "source", "role": "implementer", "merges": true},
				map[string]any{"id": "dependent", "role": "implementer", "needs": []string{"source"}})
			apitest.SeedExec(t, f.Database, "record the protected default branch", `insert into merge_window_repositories
				(repo, default_branch, base_sha, required_checks, read_at) values ($1, 'main', 'base', '{}', now())`, apitest.SettlementRepo)
			if !tc.atLaunch {
				apitest.SeedExec(t, f.Database, "remove the pull observation before launch", `delete from pull_request_heads
					where repo = $1 and number = $2`, apitest.SettlementRepo, apitest.SettlementPull)
			} else if tc.repoOnly {
				apitest.SeedExec(t, f.Database, "only the repository ID was observed", `update pull_request_heads
					set pull_request_id = null where repo = $1 and number = $2`, apitest.SettlementRepo, apitest.SettlementPull)
			}
			repositoryID, pullID := apitest.TestPullIDs(apitest.SettlementRepo, apitest.SettlementPull)
			f.Github.RejectRequests(t)
			attempt := f.Take(t, "source", f.Team)
			worker := f.Worker(t, "session-0123456789abcdef")
			var binding string
			if tc.noPull {
				binding = f.Confirm(t, attempt, f.Team, worker)
			} else {
				binding = f.ConfirmAt(t, attempt, worker, apitest.TaskWorkflowHead)
			}
			var placement report.Placement
			err := f.Database.Pool.QueryRow(t.Context(), `select placement from workflow_run_launches
				where issue_key = $1 and run_id = $2 and launch = 1`, f.Issue.Key, attempt).Scan(&placement)
			if err != nil {
				t.Fatalf("read confirmed launch placement: %v", err)
			}
			wantRepoID, wantPullID := repositoryID, pullID
			if !tc.atLaunch || tc.repoOnly {
				wantPullID = 0
			}
			if placement.RepositoryID != wantRepoID || placement.PullID != wantPullID {
				t.Fatalf("stored launch identity = (%d, %d), want (%d, %d)",
					placement.RepositoryID, placement.PullID, wantRepoID, wantPullID)
			}
			apitest.WriteKnownMergeOnBase(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, f.Issue.Key, "main", strings.Repeat("c", 40))
			if tc.replace {
				apitest.SeedExec(t, f.Database, "the same name now points to another repository's pull", `update pull_request_heads
					set pull_repository_id = $3, pull_request_id = $4 where repo = $1 and number = $2`,
					apitest.SettlementRepo, apitest.SettlementPull, repositoryID+1, apitest.TestPullID(repositoryID+1, apitest.SettlementPull))
			}
			if tc.rename {
				apitest.SeedExec(t, f.Database, "the pull was observed under the new repository name", `update pull_request_heads
					set repo = 'acme/widgets-renamed' where repo = $1 and number = $2`, apitest.SettlementRepo, apitest.SettlementPull)
				apitest.SeedExec(t, f.Database, "record the renamed repository's protected branch", `insert into merge_window_repositories
					(repo, default_branch, base_sha, required_checks, read_at) values ('acme/widgets-renamed', 'main', 'base', '{}', now())`)
				apitest.VerifyFixturePullRepository(t, f.Database, "acme/widgets-renamed", apitest.SettlementPull)
			} else {
				apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
			}
			facts := report.Facts{Summary: "Finished the source task", Commit: apitest.TaskWorkflowHead, Body: "{}"}
			if tc.noPull {
				facts.PullRequest = &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull}
			}
			if tc.replace {
				answer := f.Submit(t, attempt, binding, worker, facts)
				apitest.RequireRefused(t, answer, http.StatusServiceUnavailable, "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE")
				w := f.Workflow(t)
				if apitest.TaskAttemptIn(t, w, attempt).Report != nil || apitest.TaskSlotIn(t, w, "dependent").Ready {
					t.Fatal("an unproved launch identity left a receipt or released the dependent")
				}
				return
			}
			receipt := f.ReportFor(t, attempt, binding, worker, facts)
			snapshot := f.Workflow(t)
			if !apitest.TaskAttemptIn(t, snapshot, attempt).Delivered || !apitest.TaskSlotIn(t, snapshot, "dependent").Ready {
				t.Fatalf("original pull did not deliver receipt %s", receipt.ID)
			}
		})
	}
}

const (
	currentResultRepositoryID  int64 = 7001
	previousResultRepositoryID int64 = 7008
)

func newResultRepositoryReuseFixture(t *testing.T, tasks ...map[string]any) testserver.TaskSettlementFixture {
	t.Helper()
	const repo = apitest.SettlementRepo
	rig := testserver.NewTaskWorkflowRig(t)
	rig.ServeRepositoryRead(repo)
	rig.Github.Answer(http.MethodGet, "/repos/"+repo, func(w http.ResponseWriter, _ *http.Request) {
		core.WriteJSON(w, http.StatusOK, map[string]any{
			"id": currentResultRepositoryID, "full_name": repo, "default_branch": "main",
		})
	})
	project := core.LegionProjectOfForTest(rig.Issue.Key)
	testserver.SetDefaultRepository(t, rig.Handler, project, repo)
	var recordedID int64
	if err := rig.Database.Pool.QueryRow(t.Context(), `select repository_id from project_repository_ids
		where project = $1 and repo = $2`, project, repo).Scan(&recordedID); err != nil || recordedID != currentResultRepositoryID {
		t.Fatalf("project repository ID = %d, want %d: %v", recordedID, currentResultRepositoryID, err)
	}
	rig.Github.RejectRequests(t)
	rig.SetPlan(t, tasks...)
	return testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: uuid.NewString()}
}

func recordResultPullObservation(t *testing.T, f testserver.TaskSettlementFixture, head delivery.PullRequestHead) {
	t.Helper()
	if err := delivery.UpsertPullRequestHead(t.Context(), f.Database.Pool, api.ServerDepsForTest(f.Served).Events, head); err != nil {
		t.Fatalf("record pull %s#%d in repository %d: %v", head.Repo, head.Number, head.PullRepositoryID, err)
	}
}

const reusedResultPullNumber = 1

func launchBeforeCurrentResultPullEvent(t *testing.T) (testserver.TaskSettlementFixture, string, string, testserver.TourCaller) {
	t.Helper()
	const repo = apitest.SettlementRepo
	f := newResultRepositoryReuseFixture(t, map[string]any{"id": "source", "role": "implementer", "merges": true, "workspace": "issue"})
	at := time.Now().UTC().Add(-time.Minute)
	recordResultPullObservation(t, f, delivery.PullRequestHead{
		Repo: repo, Number: reusedResultPullNumber, PullRepositoryID: previousResultRepositoryID,
		PullRequestID: apitest.TestPullID(previousResultRepositoryID, reusedResultPullNumber),
		HeadSHA:       apitest.TaskWorkflowHead, HeadRef: "legion/work", BaseRef: "main", State: "open",
		AttributionSource: "none", AttributionComplete: true, EventAt: &at, CheckedAt: &at, FromEvent: true,
	})
	attempt := f.Take(t, "source", f.Team)
	worker := f.Worker(t, "session-reused-repository-without-pull")
	binding := f.Confirm(t, attempt, f.Team, worker)
	return f, attempt, binding, worker
}

func requireResultLaunchRepository(t *testing.T, f testserver.TaskSettlementFixture, attempt string, number int, revision string) {
	t.Helper()
	var placement report.Placement
	if err := f.Database.Pool.QueryRow(t.Context(), `select placement from workflow_run_launches
		where issue_key = $1 and run_id = $2 and launch = 1`, f.Issue.Key, attempt).Scan(&placement); err != nil {
		t.Fatalf("read confirmed launch placement: %v", err)
	}
	if placement.Workspace != "issue" || placement.Repository != apitest.SettlementRepo ||
		placement.RepositoryID != currentResultRepositoryID || placement.PullRequest != number ||
		placement.PullID != 0 || placement.Revision != revision {
		t.Fatalf("stored launch placement = %+v, want issue workspace with repository %s (%d), pull number %d, no pull ID and revision %q",
			placement, apitest.SettlementRepo, currentResultRepositoryID, number, revision)
	}
}

func TestAReportWithCurrentRepositoryIDsSucceedsAfterItsEvent(t *testing.T) {
	t.Parallel()
	const repo, number = apitest.SettlementRepo, reusedResultPullNumber
	f, attempt, binding, worker := launchBeforeCurrentResultPullEvent(t)
	pullID := apitest.TestPullID(currentResultRepositoryID, number)
	at := time.Now().UTC()
	recordResultPullObservation(t, f, delivery.PullRequestHead{
		Repo: repo, Number: number, PullRepositoryID: currentResultRepositoryID, PullRequestID: pullID,
		HeadSHA: apitest.TaskWorkflowHead, HeadRef: "legion/work", BaseRef: "main", State: "open",
		IssueKey: &f.Issue.Key, AttributionSource: "title", AttributionComplete: true,
		EventAt: &at, CheckedAt: &at, FromEvent: true,
	})
	facts := report.Facts{Summary: "Finished the source task", Commit: apitest.TaskWorkflowHead, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: repo, Number: number, RepositoryID: currentResultRepositoryID, PullID: pullID}}
	answer := f.Submit(t, attempt, binding, worker, facts)
	if answer.Code != http.StatusOK {
		t.Errorf("report after the current repository's event = %d %s, want 200", answer.Code, answer.Body)
	} else {
		receipt := apitest.DecodeBody[report.Receipt](t, answer)
		if receipt.ID == "" || receipt.Run != attempt || receipt.Status != report.Accepted || !reflect.DeepEqual(receipt.Facts, facts) {
			t.Errorf("report receipt = %+v, want accepted facts %+v for attempt %s", receipt, facts, attempt)
		}
	}
	requireResultLaunchRepository(t, f, attempt, 0, "")
}

func TestANameOnlyReportWaitsForTheCurrentRepositoryEvent(t *testing.T) {
	t.Parallel()
	f, attempt, binding, worker := launchBeforeCurrentResultPullEvent(t)
	facts := report.Facts{Summary: "Finished the source task", Commit: apitest.TaskWorkflowHead, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: reusedResultPullNumber}}
	answer := f.Submit(t, attempt, binding, worker, facts)
	if answer.Code != http.StatusServiceUnavailable {
		t.Errorf("name-only report before the current repository's event = %d %s, want 503", answer.Code, answer.Body)
	} else {
		apitest.RequireRefused(t, answer, http.StatusServiceUnavailable, "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE")
	}
	if count := apitest.CountRows(t, f.Database, `select count(*) from workflow_run_reports where run_id = $1`, attempt); count != 0 {
		t.Errorf("name-only report with only a previous repository's observation left %d receipts, want 0", count)
	}
	requireResultLaunchRepository(t, f, attempt, 0, "")
}

func TestAReportCanConfirmItsRepositoryAfterLaunch(t *testing.T) {
	t.Parallel()
	const repo, number = apitest.SettlementRepo, apitest.SettlementPull
	pullID := apitest.TestPullID(currentResultRepositoryID, number)
	for _, tc := range []struct {
		name       string
		launchPull bool
		reused     bool
	}{
		{name: "the launch names the pull", launchPull: true},
		{name: "the report names the pull"},
		{name: "a newer observation from another repository keeps the report pending", reused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newResultRepositoryReuseFixture(t, map[string]any{"id": "source", "role": "implementer", "merges": true, "workspace": "issue"})
			removeProjectRepositoryIdentity(t, f)
			attempt := f.Take(t, "source", f.Team)
			worker := f.Worker(t, "session-unanchored-result")
			var binding string
			var launchNumber int
			facts := report.Facts{Summary: "Finished the source task", Commit: apitest.TaskWorkflowHead, Body: "{}"}
			if tc.launchPull {
				binding = f.ConfirmAt(t, attempt, worker, apitest.TaskWorkflowHead)
				launchNumber = number
			} else {
				binding = f.Confirm(t, attempt, f.Team, worker)
				facts.PullRequest = &report.ResultPullRequest{Repository: repo, Number: number}
			}
			source := apitest.TaskAttemptIn(t, f.Workflow(t), attempt)
			launch := source.LatestLaunch()
			if launch == nil || launch.Placement == nil || launch.Placement.Workspace != "issue" ||
				launch.Placement.Repository != repo || launch.Placement.RepositoryID != 0 ||
				launch.Placement.PullID != 0 || launch.Placement.PullRequest != launchNumber {
				t.Fatalf("launch = %+v, want an issue placement naming %s with pull number %d and no IDs", launch, repo, launchNumber)
			}
			submission := report.Submission{Launch: 1, BindingID: binding, Facts: facts}
			key := uuid.NewString()
			submit := func() *httptest.ResponseRecorder {
				t.Helper()
				return f.Serve(f.ReportRequest(t, attempt, worker, submission, key))
			}
			const countReceipts = `select count(*) from workflow_run_reports where run_id = $1`
			apitest.RequireRefused(t, submit(), http.StatusServiceUnavailable, "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE")
			if got := apitest.CountRows(t, f.Database, countReceipts, attempt); got != 0 {
				t.Fatalf("report before the observation wrote %d receipts, want zero", got)
			}

			observe := func(repositoryID int64, number int, at time.Time) {
				t.Helper()
				recordResultPullObservation(t, f, delivery.PullRequestHead{
					Repo: repo, Number: number, PullRepositoryID: repositoryID, PullRequestID: apitest.TestPullID(repositoryID, number),
					HeadSHA: apitest.TaskWorkflowHead, HeadRef: "legion/work", BaseRef: "main", State: "open",
					EventAt: &at, CheckedAt: &at, FromEvent: true,
				})
			}
			at := time.Now().UTC()
			observe(currentResultRepositoryID, number, at)
			if tc.reused {
				observe(previousResultRepositoryID, number+1, at.Add(time.Second))
				apitest.RequireRefused(t, submit(), http.StatusServiceUnavailable, "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE")
				if got := apitest.CountRows(t, f.Database, countReceipts, attempt); got != 0 {
					t.Fatalf("report after repository name reuse wrote %d receipts, want zero", got)
				}
				return
			}
			receipt := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "retry after the observation with the same key", submit(), http.StatusOK))
			if receipt.ID == "" || receipt.Status != report.Accepted {
				t.Fatalf("report receipt = %+v, want acceptance", receipt)
			}
			var storedRepo, storedPull int64
			var checked bool
			if err := f.Database.Pool.QueryRow(t.Context(), `select pull_repository_id, pull_request_id, pull_identity_checked
				from workflow_run_reports where id = $1`, receipt.ID).Scan(&storedRepo, &storedPull, &checked); err != nil ||
				storedRepo != currentResultRepositoryID || storedPull != pullID || checked {
				t.Fatalf("stored receipt identity = (%d, %d), checked = %t, want (%d, %d) before attribution: %v",
					storedRepo, storedPull, checked, currentResultRepositoryID, pullID, err)
			}
		})
	}
}

func TestARepositoryNameReusedBeforeLaunchCannotDeliverFromThePreviousRepository(t *testing.T) {
	t.Parallel()
	const repo, number, head = apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead
	const otherNumber = number - 1
	pullID := apitest.TestPullID(currentResultRepositoryID, number)
	f := newResultRepositoryReuseFixture(t, map[string]any{"id": "source", "role": "implementer", "merges": true},
		map[string]any{"id": "dependent", "role": "implementer", "needs": []string{"source"}})
	apitest.SeedExec(t, f.Database, "record the protected default branch", `insert into merge_window_repositories
		(repo, default_branch, base_sha, required_checks, read_at) values ($1, 'main', 'base', '{}', now())`, repo)
	earlier := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
	recordMerge := func(repositoryID int64, at time.Time) {
		t.Helper()
		recordResultPullObservation(t, f, delivery.PullRequestHead{
			Repo: repo, Number: number, HeadSHA: head, HeadRef: "legion/work", BaseRef: "main", State: "merged",
			PullRepositoryID: repositoryID, PullRequestID: apitest.TestPullID(repositoryID, number),
			VerifiedHeadRepository: repo, IssueKey: &f.Issue.Key, AttributionSource: "title", AttributionComplete: true,
			MergedAt: &at, EventAt: &at, CheckedAt: &at, MergeCommitSHA: strings.Repeat("c", 40), FromEvent: true,
		})
	}
	recordMerge(previousResultRepositoryID, earlier)
	otherAt := earlier.Add(time.Second)
	recordResultPullObservation(t, f, delivery.PullRequestHead{
		Repo: repo, Number: otherNumber, HeadSHA: head, HeadRef: "legion/other", BaseRef: "main", State: "open",
		PullRepositoryID: currentResultRepositoryID, PullRequestID: apitest.TestPullID(currentResultRepositoryID, otherNumber),
		AttributionSource: "none", AttributionComplete: true, EventAt: &otherAt, CheckedAt: &otherAt, FromEvent: true,
	})

	attempt := f.Take(t, "source", f.Team)
	worker := f.Worker(t, "session-before-launch-name-reuse")
	binding := f.ConfirmAt(t, attempt, worker, head)
	requireResultLaunchRepository(t, f, attempt, number, head)
	submission := report.Submission{Launch: 1, BindingID: binding, Facts: report.Facts{
		Summary: "Finished the source task", Commit: head, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: repo, Number: number, RepositoryID: currentResultRepositoryID, PullID: pullID},
	}}
	key := uuid.NewString()
	first := f.Serve(f.ReportRequest(t, attempt, worker, submission, key))
	t.Logf("worker report with only the previous repository's directly recorded observation returned HTTP %d for key %s", first.Code, key)
	if first.Code != http.StatusServiceUnavailable {
		t.Errorf("report with only the previous repository's observation = %d %s, want 503", first.Code, first.Body)
	} else {
		apitest.RequireRefused(t, first, http.StatusServiceUnavailable, "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE")
		reason := apitest.DecodeBody[apitest.RefusalAnswer](t, first).Error
		if !strings.Contains(reason, "different repository") || !strings.Contains(reason, "pull_request webhook") {
			t.Errorf("pending report does not explain the stale observation and the event it needs: %s", reason)
		}
	}
	pending := f.Workflow(t)
	if apitest.TaskAttemptIn(t, pending, attempt).Report != nil || apitest.TaskSlotIn(t, pending, "dependent").Ready {
		t.Fatal("the previous repository's pull left a receipt or released the dependent")
	}

	recordMerge(currentResultRepositoryID, earlier.Add(2*time.Second))
	answer := f.Serve(f.ReportRequest(t, attempt, worker, submission, key))
	t.Logf("worker report after the matching observation returned HTTP %d for the same key %s", answer.Code, key)
	receipt := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "retry with the same key after the current repository's event", answer, http.StatusOK))
	if receipt.ID == "" || receipt.Run != attempt || receipt.Status != report.Accepted {
		t.Fatalf("retry receipt = %+v, want acceptance for attempt %s", receipt, attempt)
	}
	var savedRepositoryID, savedPullID int64
	if err := f.Database.Pool.QueryRow(t.Context(), `select pull_repository_id, pull_request_id
		from workflow_run_reports where id = $1`, receipt.ID).Scan(&savedRepositoryID, &savedPullID); err != nil {
		t.Fatal(err)
	}
	if savedRepositoryID != currentResultRepositoryID || savedPullID != pullID {
		t.Fatalf("receipt IDs = (%d, %d), want (%d, %d)", savedRepositoryID, savedPullID, currentResultRepositoryID, pullID)
	}

	requireDelivery := func(want bool) {
		t.Helper()
		workflow := f.Workflow(t)
		source := apitest.TaskAttemptIn(t, workflow, attempt)
		dependent := apitest.TaskSlotIn(t, workflow, "dependent")
		if source.Report == nil || source.Report.ID != receipt.ID || source.Delivered != want || dependent.Ready != want {
			t.Fatalf("for accepted receipt %s, delivered = %t and dependent ready = %t, want both %t",
				receipt.ID, source.Delivered, dependent.Ready, want)
		}
	}
	requireDelivery(true)
	recordMerge(previousResultRepositoryID, earlier.Add(3*time.Second))
	requireDelivery(false)
}

func TestAReportUsesOnlyObservationsOfItsFixedRepository(t *testing.T) {
	t.Parallel()
	const repo, renamed, number = apitest.SettlementRepo, "acme/widgets-renamed", apitest.SettlementPull
	const exactPullID, roundedPullID int64 = 9007199254740993, 9007199254740992
	repositoryID, pullID := apitest.TestPullIDs(repo, number)
	for _, tc := range []struct {
		name                     string
		namedRepositoryID        int64
		namedPullID              int64
		wrongPullID              int64
		onlyLaunchRepositoryID   bool
		omitRenamed              bool
		renamedAttributedToIssue bool
		wantStatus               int
	}{
		{name: "attributed renamed observation supplies the IDs", namedRepositoryID: repositoryID, renamedAttributedToIssue: true},
		{name: "partial attribution cannot attach an unattributed renamed observation", namedPullID: pullID},
		{name: "different repository ID under the old name is ignored", namedRepositoryID: repositoryID + 1},
		{name: "different pull ID without a repository ID is ignored", namedPullID: pullID + 1, onlyLaunchRepositoryID: true},
		{name: "pull ID without a repository ID cannot confirm the bound pull", namedPullID: pullID + 1, omitRenamed: true, wantStatus: http.StatusServiceUnavailable},
		{name: "different pull ID in the fixed repository is a conflict", namedPullID: exactPullID, wrongPullID: roundedPullID, onlyLaunchRepositoryID: true, omitRenamed: true, wantStatus: http.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := testserver.NewTaskSettlementFixture(t, map[string]any{"id": "source", "role": "implementer", "merges": true})
			if tc.onlyLaunchRepositoryID {
				apitest.SeedExec(t, f.Database, "record only the launch repository ID", `update pull_request_heads
					set pull_request_id = null where repo = $1 and number = $2`, repo, number)
				apitest.WriteHead(t, f.Database, repo, number+1, apitest.TaskWorkflowHead, "open", "")
			}
			f.Github.RejectRequests(t)
			attempt := f.Take(t, "source", f.Team)
			worker := f.Worker(t, "session-renamed-repository")
			binding := f.ConfirmAt(t, attempt, worker, apitest.TaskWorkflowHead)
			if !tc.omitRenamed {
				at := time.Now().UTC()
				head := delivery.PullRequestHead{
					Repo: renamed, Number: number, PullRepositoryID: repositoryID, PullRequestID: pullID,
					HeadSHA: apitest.TaskWorkflowHead, HeadRef: "legion/work", BaseRef: "main", State: "open", FromEvent: true,
					VerifiedHeadRepository: renamed, EventAt: &at,
				}
				if tc.renamedAttributedToIssue {
					head.IssueKey, head.AttributionSource, head.AttributionComplete = &f.Issue.Key, "title", true
				}
				if err := delivery.UpsertPullRequestHead(t.Context(), f.Database.Pool, api.ServerDepsForTest(f.Served).Events, head); err != nil {
					t.Fatal(err)
				}
			}
			if tc.wrongPullID > 0 {
				at := time.Now().UTC()
				recordResultPullObservation(t, f, delivery.PullRequestHead{
					Repo: repo, Number: number, PullRepositoryID: repositoryID, PullRequestID: tc.namedPullID,
					HeadSHA: apitest.TaskWorkflowHead, HeadRef: "legion/work", BaseRef: "main", State: "open",
					VerifiedHeadRepository: repo, IssueKey: &f.Issue.Key, AttributionSource: "title", AttributionComplete: true,
					EventAt: &at, CheckedAt: &at, FromEvent: true,
				})
			} else {
				apitest.SeedExec(t, f.Database, "record IDs under the old name", `update pull_request_heads
					set pull_repository_id = nullif($3::bigint, 0), pull_request_id = nullif($4::bigint, 0),
					issue_key = case when $5 then null else issue_key end, attribution_complete = not $5
					where repo = $1 and number = $2`, repo, number, tc.namedRepositoryID, tc.namedPullID, tc.renamedAttributedToIssue)
			}
			facts := report.Facts{Summary: "Finished the source task", Commit: apitest.TaskWorkflowHead, Body: "{}",
				PullRequest: &report.ResultPullRequest{Repository: repo, Number: number}}
			if tc.wrongPullID > 0 {
				facts.PullRequest.RepositoryID, facts.PullRequest.PullID = repositoryID, tc.wrongPullID
			}
			answer := f.Submit(t, attempt, binding, worker, facts)
			wantPullID, wantAttributed := pullID, tc.renamedAttributedToIssue
			switch tc.wantStatus {
			case http.StatusConflict:
				apitest.RequireRefused(t, answer, http.StatusConflict, "RUN_REPORT_CONFLICT")
			case http.StatusServiceUnavailable:
				apitest.RequireRefused(t, answer, http.StatusServiceUnavailable, "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE")
			}
			if tc.wantStatus != 0 {
				if got := apitest.CountRows(t, f.Database, `select count(*) from workflow_run_reports where run_id = $1`, attempt); got != 0 {
					t.Fatalf("a report with unconfirmed identity left %d receipts", got)
				}
				if tc.wrongPullID == 0 {
					return
				}
				wantPullID, wantAttributed = tc.namedPullID, true
				facts.PullRequest.PullID = wantPullID
				answer = f.Submit(t, attempt, binding, worker, facts)
			}
			receipt := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "accept the exact observed pull", answer, http.StatusOK))
			if tc.wrongPullID > 0 && (receipt.PullRequest == nil || receipt.PullRequest.PullID != wantPullID) {
				t.Fatalf("receipt pull = %+v, want exact pull ID %d", receipt.PullRequest, wantPullID)
			}
			var savedRepo, savedPull int64
			var checked bool
			if err := f.Database.Pool.QueryRow(t.Context(), `select pull_repository_id, pull_request_id, pull_identity_checked
				from workflow_run_reports where id = $1`, receipt.ID).Scan(&savedRepo, &savedPull, &checked); err != nil {
				t.Fatal(err)
			}
			if savedRepo != repositoryID || savedPull != wantPullID || checked != wantAttributed {
				t.Fatalf("receipt identity = (%d, %d), attributed = %t, want (%d, %d), attributed = %t",
					savedRepo, savedPull, checked, repositoryID, wantPullID, wantAttributed)
			}
			if tc.wrongPullID > 0 {
				t.Logf("stored the exact pull ID %d on the accepted receipt", savedPull)
			}
		})
	}
}
