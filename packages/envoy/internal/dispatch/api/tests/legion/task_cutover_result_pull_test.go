//go:build testhooks

package legion_test

import (
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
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
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/githubtest"
)

func TestTaskCutoverResultPullRequestIsIndependentOfLaunchPlacement(t *testing.T) {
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
	const repo, number, repositoryID = "acme/widgets", 70, int64(31)
	pullID := apitest.TestPullID(repositoryID, number)
	for _, tc := range []struct {
		name          string
		ambiguous     bool
		reused        bool
		cached        bool
		outage        bool
		unidentified  bool
		replaced      bool
		stopped       bool
		wantDelivered bool
	}{
		{name: "exact pull", wantDelivered: true},
		{name: "unique observed pull", cached: true, wantDelivered: true},
		{name: "outage and exact retry", outage: true, wantDelivered: true},
		{name: "stop during outage", outage: true, stopped: true},
		{name: "missing original identity", unidentified: true},
		{name: "replacement returned by GitHub", replaced: true},
		{name: "ambiguous attribution", ambiguous: true},
		{name: "different repository at the same name", reused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := testserver.NewTaskWorkflowRig(t)
			f := testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: uuid.NewString()}
			// GitHub's repository read answers the id the case's pull reads carry, so the default
			// repository's write records it for the project as production does.
			rig.ServeRepositoryRead(repo)
			f.Github.Answer(http.MethodGet, "/repos/"+repo, func(w http.ResponseWriter, _ *http.Request) {
				routing.WriteJSON(w, http.StatusOK, map[string]any{"id": repositoryID, "full_name": repo, "default_branch": "main"})
			})
			testserver.SetDefaultRepository(t, f.Handler, core.LegionProjectOfForTest(f.Issue.Key), repo)
			if tc.unidentified {
				f.Github.Answer(http.MethodGet, "/repos/"+repo, func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusServiceUnavailable)
				})
			}
			apitest.SeedExec(t, f.Database, "record the protected default branch", `insert into merge_window_repositories
				(repo, default_branch, base_sha, required_checks, read_at) values ($1, 'main', 'base', '{}', now())`, repo)
			f.SetPlan(t, map[string]any{"id": "source", "role": "implementer", "merges": true},
				map[string]any{"id": "dependent", "role": "implementer", "needs": []string{"source"}})
			attempt := f.Take(t, "source", f.Team)
			worker := f.Worker(t, "session-0123456789abcdef")
			binding := f.Confirm(t, attempt, f.Team, worker)

			url := fmt.Sprintf("https://github.com/%s/pull/%d", repo, number)
			now := time.Now().UTC()
			answer := func(status int, body any) http.HandlerFunc {
				return func(w http.ResponseWriter, _ *http.Request) { routing.WriteJSON(w, status, body) }
			}
			f.Github.Answer(http.MethodGet, "/repos/"+repo+"/installation", answer(http.StatusOK,
				map[string]any{"id": apitest.TourInstallation, "app_slug": "dispatch-tour", "permissions": map[string]string{"pull_requests": "read"}}))
			f.Github.Answer(http.MethodPost, fmt.Sprintf("/app/installations/%d/access_tokens", apitest.TourInstallation), answer(http.StatusCreated,
				map[string]any{"token": "ghs_tour", "expires_at": now.Add(time.Hour).Format(time.RFC3339)}))
			var reads atomic.Int32
			var providerDown atomic.Bool
			providerDown.Store(tc.outage || tc.cached)
			f.Github.Answer(http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d", repo, number), func(w http.ResponseWriter, _ *http.Request) {
				reads.Add(1)
				if providerDown.Load() {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				id := repositoryID
				if tc.replaced {
					id++
				}
				routing.WriteJSON(w, http.StatusOK, map[string]any{
					"id": apitest.TestPullID(id, number), "number": number, "state": "open", "html_url": url, "title": f.Issue.Key + ": source",
					"created_at": now, "updated_at": now,
					"base": map[string]any{"ref": "main", "repo": map[string]any{"id": id, "full_name": repo}},
					"head": map[string]any{"ref": "legion/work", "sha": apitest.TaskWorkflowHead, "repo": map[string]any{"id": id, "full_name": repo}},
				})
			})
			var observed bool
			if err := f.Database.Pool.QueryRow(t.Context(), `select exists (select from pull_request_heads where repo = $1 and number = $2)`,
				repo, number).Scan(&observed); err != nil || observed {
				t.Fatalf("the pull must exist at GitHub before Dispatch has observed it: observed=%t err=%v", observed, err)
			}
			if tc.cached {
				if err := delivery.UpsertPullRequestHead(t.Context(), f.Database.Pool, api.ServerDepsForTest(f.Served).Events, delivery.PullRequestHead{
					Repo: repo, Number: number, PullRepositoryID: repositoryID, PullRequestID: pullID,
					HeadSHA: apitest.TaskWorkflowHead, HeadRef: "legion/work", BaseRef: "main", State: "open",
					URL: url, EventAt: &now, CheckedAt: &now,
				}); err != nil {
					t.Fatal(err)
				}
			}
			facts := report.Facts{
				Summary: "Finished the source task", Commit: apitest.TaskWorkflowHead, Body: "{}",
				PullRequest: &report.ResultPullRequest{Repository: repo, Number: number},
			}
			if !tc.unidentified {
				facts.PullRequest.RepositoryID, facts.PullRequest.PullID = repositoryID, pullID
			}
			if tc.outage || tc.unidentified || tc.replaced {
				// GitHub naming a replacement is a conflict; an answer nobody can read waits for a retry.
				status, code := http.StatusServiceUnavailable, "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE"
				if tc.replaced {
					status, code = http.StatusConflict, "RUN_REPORT_CONFLICT"
				}
				apitest.RequireRefused(t, f.Submit(t, attempt, binding, worker, facts), status, code)
				if apitest.TaskAttemptIn(t, f.Workflow(t), attempt).Report != nil {
					t.Fatal("unproved identity left an accepted receipt")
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
				if tc.replaced {
					return
				}
				if tc.stopped {
					apitest.WantStatus(t, "retire the original launch while GitHub is unavailable",
						f.Call(t, http.MethodDelete, "/runs/"+attempt+"/launches/1?cancel=true", f.Daemon, nil), http.StatusOK)
					history := apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "replay a stopped launch as history",
						f.Submit(t, attempt, binding, worker, facts), http.StatusOK))
					if history.Status != report.Historical || !reflect.DeepEqual(history.Facts, facts) {
						t.Fatalf("the stopped launch's pending report returned %+v", history)
					}
					return
				}
				providerDown.Store(false)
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
			recordMerge := func(repository string, id int64) {
				t.Helper()
				now := time.Now().UTC()
				if err := delivery.UpsertPullRequestHead(t.Context(), f.Database.Pool, api.ServerDepsForTest(f.Served).Events, delivery.PullRequestHead{
					Repo: repository, Number: number, PullRepositoryID: id, PullRequestID: apitest.TestPullID(id, number),
					HeadSHA: apitest.TaskWorkflowHead, HeadRef: "legion/work", BaseRef: "main", State: "merged",
					VerifiedHeadRepository: repository,
					IssueKey:               &f.Issue.Key, AttributionSource: "title", AttributionComplete: true, URL: url,
					MergedAt: &now, EventAt: &now, CheckedAt: &now, MergeCommitSHA: strings.Repeat("c", 40),
				}); err != nil {
					t.Fatal(err)
				}
			}
			observedRepositoryID := repositoryID
			if tc.reused {
				observedRepositoryID++
			}
			recordMerge(repo, observedRepositoryID)
			if tc.ambiguous {
				// Use the same name and number with different provider IDs to model duplicate attribution.
				alternate := strings.ToUpper(repo)
				apitest.WriteKnownMergeOnBase(t, f.Database, alternate, number, apitest.TaskWorkflowHead, f.Issue.Key, "main", strings.Repeat("d", 40))
			}
			wantPulls := 1
			if tc.ambiguous {
				wantPulls = 2
			}
			if got := len(f.Workflow(t).PullRequests); got != wantPulls {
				t.Fatalf("workflow sees %d attributed pulls, want %d", got, wantPulls)
			}
			readsBeforeReplay := reads.Load()
			if tc.cached && readsBeforeReplay != 0 {
				t.Fatalf("a uniquely observed pair still made %d provider reads", readsBeforeReplay)
			}
			providerDown.Store(true)
			if replay := f.ReportFor(t, attempt, binding, worker, facts); !reflect.DeepEqual(replay, receipt) {
				t.Fatalf("report replay returned %+v, want original receipt %+v", replay, receipt)
			}
			if reads.Load() != readsBeforeReplay {
				t.Fatal("receipt replay read GitHub")
			}
			requireDelivery(tc.wantDelivered)
			if tc.wantDelivered {
				path := "/tasks/dependent/take"
				input := apitest.TakeTaskBody(f.Team, uuid.NewString(), f.Revision(t, "dependent"))
				grant := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "take the released dependent",
					f.Call(t, http.MethodPost, path, f.Daemon, input), http.StatusOK))
				recordMerge(repo, observedRepositoryID)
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
	replacementRepository, replacementPull := landed, landed
	replacementRepository.repositoryID++
	replacementPull.pullID++
	// The head also identifies the replacement row in the API's observation order.
	replacementRepository.head, replacementPull.head = otherHead, otherHead
	for _, tc := range []struct {
		name                      string
		rows                      [2]observation
		sameName, checkedDelivers bool
		delivered                 bool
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
		{name: "different repository ID at reported name", rows: [2]observation{landed, replacementRepository}, sameName: true, checkedDelivers: true},
		{name: "different pull ID at reported name", rows: [2]observation{landed, replacementPull}, sameName: true, checkedDelivers: true},
		{name: "same pull under two spellings of the reported name", rows: [2]observation{landed, landed}, sameName: true, delivered: true},
	} {
		for _, input := range []struct {
			name                      string
			attributedFirst, reversed bool
		}{
			{name: "before_attribution/original_order"},
			{name: "before_attribution/reversed_order", reversed: true},
			{name: "after_attribution/original_order", attributedFirst: true},
			{name: "after_attribution/reversed_order", attributedFirst: true, reversed: true},
		} {
			t.Run(tc.name+"/"+input.name, func(t *testing.T) {
				t.Parallel()
				wantDelivered := tc.delivered || (input.attributedFirst && tc.checkedDelivers)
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
				worker := f.Worker(t, "session-0123456789abcdef")
				binding := f.Confirm(t, attempt, f.Team, worker)
				record := func(name string, row observation, legacySpelling bool) {
					t.Helper()
					checkedAt := time.Now().UTC()
					if legacySpelling {
						apitest.SeedExec(t, f.Database, "restore a separately stored repository spelling", `insert into pull_request_heads
							(repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source, attribution_rule,
							 attribution_complete, event_at, checked_at, merge_commit_sha, merged_at, pull_repository_id, pull_request_id,
							 verified_head_repository, verified_repository_head_sha, verified_repository_event_at)
							values ($1, $2, $3, 'legion/work', 'main', $4, $5, 'title', $6, true, $7, $8, $9, $10, $11, $12, $1, $3, $7)`,
							name, number, row.head, row.state, f.Issue.Key, delivery.AttributionRuleVersion,
							row.eventAt, checkedAt, row.merge, row.mergedAt, row.repositoryID, row.pullID)
					} else if err := delivery.UpsertPullRequestHead(t.Context(), f.Database.Pool, api.ServerDepsForTest(f.Served).Events, delivery.PullRequestHead{
						Repo: name, Number: number, HeadSHA: row.head, HeadRef: "legion/work", BaseRef: "main", State: row.state,
						IssueKey: &f.Issue.Key, AttributionSource: "title", AttributionComplete: true,
						EventAt: row.eventAt, CheckedAt: &checkedAt, MergeCommitSHA: row.merge, MergedAt: row.mergedAt,
						PullRepositoryID: row.repositoryID, PullRequestID: row.pullID, VerifiedHeadRepository: name,
					}); err != nil {
						t.Fatalf("record the pull observation for %s#%d: %v", name, number, err)
					}
					if row.eventAt == nil && row.state == "merged" {
						apitest.SeedExec(t, f.Database, "restore the undated observation's recorded GitHub head repository", `
							insert into pull_request_window_facts (repo, number, head_sha, cross_repository)
							values ($1, $2, $3, false)
							on conflict (repo, number) do update set cross_repository = excluded.cross_repository
							where pull_request_window_facts.head_sha = excluded.head_sha and pull_request_window_facts.event_at is null`,
							strings.ToLower(name), number, row.head)
					}
				}
				if input.attributedFirst {
					record(repo, observation{state: "open", head: apitest.TaskWorkflowHead, eventAt: &before, repositoryID: repositoryID, pullID: pullID}, false)
				}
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
				if checked != input.attributedFirst || savedRepositoryID != repositoryID || savedPullID != pullID {
					t.Fatalf("receipt identity checked=%t, IDs=(%d,%d); want checked=%t, IDs=(%d,%d)",
						checked, savedRepositoryID, savedPullID, input.attributedFirst, repositoryID, pullID)
				}
				if input.attributedFirst {
					apitest.SeedExec(t, f.Database, "replace the acceptance observation with the final evidence", `delete from pull_request_heads where repo = $1 and number = $2`, repo, number)
				}
				names := [2]string{repo, renamed}
				if tc.sameName {
					names[1] = strings.ToUpper(repo)
				}
				if input.reversed {
					// The reader sorts by repository, so exchange the names to reverse its row order.
					names[0], names[1] = names[1], names[0]
				}
				for i, row := range tc.rows {
					record(names[i], row, tc.sameName)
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
				// Case spellings can sort differently under different database collations.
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
					replay := f.Call(t, http.MethodPost, path, f.Daemon, input)
					if repeated := apitest.DecodeBody[apitest.TaskTakeResult](t, apitest.WantStatus(t, "replay the dependent take", replay, http.StatusOK)); repeated != grant {
						t.Fatalf("take replay returned %+v, want %+v", repeated, grant)
					}
					fresh := f.Call(t, http.MethodPost, path, f.Daemon, apitest.TakeTaskBody(f.Team, uuid.NewString(), f.Revision(t, "dependent")))
					apitest.WantStatus(t, "take the dependent under a fresh request", fresh, http.StatusConflict)
					if got := len(f.Workflow(t).Attempts); got != 2 {
						t.Fatalf("workflow has %d attempts, want the source and exactly one dependent", got)
					}
					t.Logf("dependent take=%d, replay=%d (same grant), fresh take=%d", take.Code, replay.Code, fresh.Code)
				}
				close := testserver.CloseRig{RouteTour: f.RouteTour, Issue: f.Issue.Key, Daemon: f.Daemon}
				response := close.Close(t, f.Daemon, uuid.NewString(), close.Revision(t))
				t.Logf("identity checked=%t, delivered=%t, dependent ready=%t, take=%d, verified close=%d",
					checked, source.Delivered, ready, take.Code, response.Code)
				if source.Report == nil || source.Report.ID != receipt.ID || source.Delivered != wantDelivered || ready != wantDelivered {
					t.Errorf("receipt %s: delivered=%t dependent ready=%t, want both %t", receipt.ID, source.Delivered, ready, wantDelivered)
				}
				if wantDelivered {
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

func TestAPlacementReportUsesOnlyTheIdentityRecordedAtLaunch(t *testing.T) {
	for _, tc := range []struct {
		name              string
		anchor, anchored  bool
		replaceRepository bool
		legacyNamed       bool
		provider          bool
		noPullAtLaunch    bool
		launchOutage      bool
		staleAtLaunch     bool
		conflictingReads  bool
		keepStaleRow      bool
		renamed           bool
	}{
		{name: "matching pull and repository", anchor: true, anchored: true},
		{name: "only repository known at launch", anchor: true},
		{name: "GitHub supplies the repository ID at launch", anchor: true, provider: true},
		{name: "launch before pull creation", anchor: true, provider: true, noPullAtLaunch: true, legacyNamed: true},
		{name: "GitHub outage does not block launch", provider: true, launchOutage: true, noPullAtLaunch: true, legacyNamed: true},
		{name: "same name reused after launch", anchor: true, anchored: true, replaceRepository: true},
		{name: "same name reused after launch with a stale pull row", anchor: true, anchored: true, replaceRepository: true, keepStaleRow: true},
		{name: "same name reused before launch", anchor: true, staleAtLaunch: true},
		{name: "GitHub repository and pull reads disagree", anchor: true, conflictingReads: true},
		{name: "the original repository was renamed", anchor: true, anchored: true, legacyNamed: true, renamed: true},
		{name: "no launch anchor, then an attributed observation of the launch's pull"},
		{name: "older client names the anchored pull", anchor: true, anchored: true, legacyNamed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := testserver.NewTaskSettlementFixture(t, map[string]any{"id": "source", "role": "implementer", "merges": true},
				map[string]any{"id": "dependent", "role": "implementer", "needs": []string{"source"}})
			testserver.SetDefaultRepository(t, f.Handler, core.LegionProjectOfForTest(f.Issue.Key), apitest.SettlementRepo)
			apitest.SeedExec(t, f.Database, "record the protected default branch", `insert into merge_window_repositories
				(repo, default_branch, base_sha, required_checks, read_at) values ($1, 'main', 'base', '{}', now())`, apitest.SettlementRepo)
			if tc.provider {
				apitest.SeedExec(t, f.Database, "Dispatch has no pull observation at launch", `delete from pull_request_heads
					where repo = $1 and number = $2`, apitest.SettlementRepo, apitest.SettlementPull)
			} else if !tc.anchor {
				apitest.SeedExec(t, f.Database, "the launch cannot see either immutable ID", `update pull_request_heads
					set pull_repository_id = null, pull_request_id = null where repo = $1 and number = $2`, apitest.SettlementRepo, apitest.SettlementPull)
			} else if !tc.anchored {
				apitest.SeedExec(t, f.Database, "the launch knows the repository but not its pull ID", `update pull_request_heads
					set pull_request_id = null where repo = $1 and number = $2`, apitest.SettlementRepo, apitest.SettlementPull)
			}
			if tc.staleAtLaunch {
				apitest.WriteKnownMergeOnBase(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, f.Issue.Key, "main", strings.Repeat("c", 40))
			}
			repoPath := "/repos/" + apitest.SettlementRepo
			repositoryID, pullID := apitest.TestPullIDs(apitest.SettlementRepo, apitest.SettlementPull)
			var metadataReads atomic.Int32
			f.Github.Answer(http.MethodGet, repoPath, func(w http.ResponseWriter, _ *http.Request) {
				metadataReads.Add(1)
				if tc.launchOutage {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				if !tc.anchor {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				currentID := repositoryID
				if tc.staleAtLaunch {
					currentID++
				}
				routing.WriteJSON(w, http.StatusOK, map[string]any{"id": currentID, "full_name": apitest.SettlementRepo, "default_branch": "main"})
			})
			pullPath := fmt.Sprintf("%s/pulls/%d", repoPath, apitest.SettlementPull)
			servePullAs := func(id int64) {
				f.Github.Answer(http.MethodGet, pullPath, func(w http.ResponseWriter, _ *http.Request) {
					routing.WriteJSON(w, http.StatusOK, map[string]any{"id": apitest.TestPullID(id, apitest.SettlementPull), "number": apitest.SettlementPull,
						"base": map[string]any{"repo": map[string]any{"id": id, "full_name": apitest.SettlementRepo}}})
				})
			}
			switch {
			case tc.staleAtLaunch, tc.conflictingReads:
				servePullAs(repositoryID + 1)
			case !tc.anchored:
				f.Github.Answer(http.MethodGet, pullPath, http.NotFound)
			}
			attempt := f.Take(t, "source", f.Team)
			worker := f.Worker(t, "session-0123456789abcdef")
			if tc.conflictingReads {
				refused, _ := f.LaunchAt(t, attempt, worker, apitest.TaskWorkflowHead)
				apitest.RequireRefused(t, refused, http.StatusServiceUnavailable, "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE")
				if launches := len(apitest.TaskAttemptIn(t, f.Workflow(t), attempt).Launches); launches != 0 {
					t.Fatalf("contradictory answers left %d launches, want none", launches)
				}
				f.Github.Answer(http.MethodGet, pullPath, http.NotFound)
			}
			var binding string
			if tc.noPullAtLaunch {
				binding = f.Confirm(t, attempt, f.Team, worker)
			} else {
				binding = f.ConfirmAt(t, attempt, worker, apitest.TaskWorkflowHead)
			}
			if metadataReads.Load() == 0 {
				t.Fatal("the launch did not request repository metadata from GitHub")
			}
			var placement report.Placement
			err := f.Database.Pool.QueryRow(t.Context(), `select placement from workflow_run_launches
				where issue_key = $1 and run_id = $2 and launch = 1`, f.Issue.Key, attempt).Scan(&placement)
			if err != nil {
				t.Fatalf("read confirmed launch placement: %v", err)
			}
			wantRepoID, wantPullID := repositoryID, pullID
			if !tc.anchor {
				wantRepoID = 0
			}
			if !tc.anchored {
				wantPullID = 0
			}
			if tc.staleAtLaunch {
				wantRepoID++
				wantPullID = apitest.TestPullID(wantRepoID, apitest.SettlementPull)
			}
			if placement.RepositoryID != wantRepoID || placement.PullID != wantPullID {
				t.Fatalf("stored launch identity = (%d, %d), want (%d, %d)",
					placement.RepositoryID, placement.PullID, wantRepoID, wantPullID)
			}
			apitest.WriteKnownMergeOnBase(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, f.Issue.Key, "main", strings.Repeat("c", 40))
			if tc.conflictingReads {
				servePullAs(repositoryID + 1)
			} else if !tc.staleAtLaunch {
				servePullAs(repositoryID)
			}
			if tc.replaceRepository {
				replacement := repositoryID + 1
				replacementPull := apitest.TestPullID(replacement, apitest.SettlementPull)
				if !tc.keepStaleRow {
					apitest.SeedExec(t, f.Database, "the same name now points to a different pull with identical Git objects", `update pull_request_heads
						set pull_repository_id = $3, pull_request_id = $4 where repo = $1 and number = $2`,
						apitest.SettlementRepo, apitest.SettlementPull, replacement, replacementPull)
				}
				servePullAs(replacement)
			}
			if tc.renamed {
				const renamedRepo = "acme/widgets-renamed"
				renamedPath := fmt.Sprintf("/repos/%s/pulls/%d", renamedRepo, apitest.SettlementPull)
				f.Github.Answer(http.MethodGet, pullPath, func(w http.ResponseWriter, r *http.Request) {
					http.Redirect(w, r, githubtest.URL(r, renamedPath), http.StatusMovedPermanently)
				})
				f.Github.Answer(http.MethodGet, renamedPath, func(w http.ResponseWriter, _ *http.Request) {
					routing.WriteJSON(w, http.StatusOK, map[string]any{"id": pullID, "number": apitest.SettlementPull,
						"base": map[string]any{"repo": map[string]any{"id": repositoryID, "full_name": renamedRepo}}})
				})
				apitest.SeedExec(t, f.Database, "GitHub moved the original pull and kept its identity",
					`update pull_request_heads set repo = $3 where repo = $1 and number = $2`, apitest.SettlementRepo, apitest.SettlementPull, renamedRepo)
				apitest.SeedExec(t, f.Database, "record the renamed repository's protected default branch", `insert into merge_window_repositories
					(repo, default_branch, base_sha, required_checks, read_at) values ($1, 'main', 'base', '{}', now())`, renamedRepo)
				apitest.VerifyFixturePullRepository(t, f.Database, renamedRepo, apitest.SettlementPull)
			} else {
				apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
			}
			facts := report.Facts{Summary: "Finished the source task", Commit: apitest.TaskWorkflowHead, Body: "{}"}
			if tc.legacyNamed {
				facts.PullRequest = &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull}
			}
			if tc.launchOutage || tc.replaceRepository || tc.conflictingReads {
				// GitHub naming a different pull, or two repositories at once, is a conflict; an answer nobody
				// can read waits.
				status, code := http.StatusServiceUnavailable, "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE"
				if tc.replaceRepository || tc.conflictingReads {
					status, code = http.StatusConflict, "RUN_REPORT_CONFLICT"
				}
				apitest.RequireRefused(t, f.Submit(t, attempt, binding, worker, facts), status, code)
				w := f.Workflow(t)
				if apitest.TaskAttemptIn(t, w, attempt).Report != nil || apitest.TaskSlotIn(t, w, "dependent").Ready {
					t.Fatal("an unproved launch identity left a receipt or released the dependent")
				}
				return
			}
			receipt := f.ReportFor(t, attempt, binding, worker, facts)
			snapshot := f.Workflow(t)
			if tc.staleAtLaunch {
				if apitest.TaskAttemptIn(t, snapshot, attempt).Delivered || apitest.TaskSlotIn(t, snapshot, "dependent").Ready {
					t.Fatal("the previous repository's merge delivered the current repository's receipt")
				}
				var gotRepo, gotPull int64
				if err := f.Database.Pool.QueryRow(t.Context(), `select pull_repository_id, pull_request_id
					from workflow_run_reports where id = $1`, receipt.ID).Scan(&gotRepo, &gotPull); err != nil {
					t.Fatal(err)
				}
				if gotRepo != wantRepoID || gotPull != wantPullID {
					t.Fatalf("receipt identity = (%d, %d), want (%d, %d)", gotRepo, gotPull, wantRepoID, wantPullID)
				}
				return
			}
			if !apitest.TaskAttemptIn(t, snapshot, attempt).Delivered || !apitest.TaskSlotIn(t, snapshot, "dependent").Ready {
				t.Fatalf("original pull did not deliver receipt %s", receipt.ID)
			}
			f.Take(t, "dependent", f.Team)
			if replay := f.ReportFor(t, attempt, binding, worker, facts); !reflect.DeepEqual(receipt, replay) {
				t.Fatalf("replay returned %+v, want %+v", replay, receipt)
			}
			snapshot = f.Workflow(t)
			if len(snapshot.Attempts) != 2 || apitest.TaskSlotIn(t, snapshot, "dependent").Ready {
				t.Fatal("replaying the placement report released the dependent again")
			}
		})
	}
}
