package api

import (
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/githubtest"
)

func TestTaskCutoverResultPullRequestIsIndependentOfLaunchPlacement(t *testing.T) {
	const (
		repo         = "acme/widgets"
		pull         = 70
		repositoryID = int64(31)
		pullID       = int64(310070)
	)
	mergeCommit := strings.Repeat("c", 40)
	for _, tc := range []struct {
		name       string
		pullHead   string
		base       string
		attributed bool
		named      bool
		delivered  bool
	}{
		{name: "exact attributed output", pullHead: taskWorkflowHead, attributed: true, named: true, delivered: true},
		{name: "exact output against another base", pullHead: taskWorkflowHead, base: "integration", attributed: true, named: true},
		{name: "different head", pullHead: strings.Repeat("e", 40), attributed: true, named: true},
		{name: "linked pull request without attribution", pullHead: taskWorkflowHead, named: true},
		{name: "report without a pull request", pullHead: taskWorkflowHead, attributed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newTaskWorkflowRig(t)
			setDefaultRepository(t, rig.handler, legionProjectOf(rig.issue.Key), repo)
			if _, err := rig.database.Pool.Exec(t.Context(), `
				insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
				values ($1, 'main', $2, '{}', now())
				on conflict (repo) do update set default_branch = excluded.default_branch
			`, repo, strings.Repeat("b", 40)); err != nil {
				t.Fatal(err)
			}
			rig.setPlan(t, map[string]any{"id": "source", "role": "implementer"},
				map[string]any{"id": "dependent", "role": "implementer", "needs": []string{"source"}})
			team := uuid.NewString()
			attempt := rig.take(t, "source", team)
			worker := rig.worker(t, "session-0123456789abcdef")
			binding := rig.confirm(t, attempt, team, worker)
			url := "https://github.com/acme/widgets/pull/70"
			if !tc.attributed {
				wantStatus(t, "link a pull request without claiming its work", rig.call(t, http.MethodPatch, "", tourPerson("alice"),
					map[string]any{"external_links": []map[string]string{{"url": url}}}), http.StatusOK)
			}
			base := tc.base
			if base == "" {
				base = "main"
			}
			read := func(state string) {
				t.Helper()
				now := time.Now().UTC()
				head := delivery.PullRequestHead{
					Repo: repo, Number: pull, HeadSHA: tc.pullHead, HeadRef: "legion/work", BaseRef: base,
					PullRepositoryID: repositoryID, PullRequestID: pullID,
					State: state, AttributionComplete: true, AttributionSource: "none", URL: url,
					EventAt: &now, CheckedAt: &now,
				}
				if tc.attributed {
					head.IssueKey, head.AttributionSource = &rig.issue.Key, "title"
					head.VerifiedHeadRepository = repo
				}
				if state == "merged" {
					head.MergeCommitSHA, head.MergedAt = mergeCommit, &now
				}
				if err := delivery.UpsertPullRequestHead(t.Context(), rig.database.Pool, nil, head); err != nil {
					t.Fatalf("record the stored pull request in state %s: %v", state, err)
				}
			}
			read("open")
			body := map[string]any{
				"launch": 1, "binding_id": binding, "summary": "Finished the source task",
				"commit": taskWorkflowHead, "body": "{}",
			}
			if tc.named {
				body["pull_request"] = map[string]any{"repository": repo, "number": pull, "repository_id": repositoryID, "pull_id": pullID}
			}
			response := rig.serve(rig.reportRequest(t, attempt, worker, body, uuid.NewString()))
			var receipt report.Receipt
			if tc.base != "" {
				receipt = decodeBody[report.Receipt](t, wantStatus(t, "accept work on a pull request against another base", response, http.StatusOK))
				if receipt.Status != report.Accepted || !receipt.ForLaunch(rig.issue.Key, attempt, 1, worker.Token) ||
					receipt.Commit != taskWorkflowHead || receipt.PullRequest == nil ||
					receipt.PullRequest.Repository != repo || receipt.PullRequest.Number != pull ||
					receipt.PullRequest.RepositoryID != repositoryID || receipt.PullRequest.PullID != pullID {
					t.Fatalf("result receipt = %+v, want the accepted receipt for pull %s#%d (ID %d) at %s on attempt %s",
						receipt, repo, pull, pullID, taskWorkflowHead, attempt)
				}
			} else if tc.delivered || !tc.named {
				wantStatus(t, "record an exact authored result", response, http.StatusOK)
			} else if response.Code != http.StatusOK && response.Code != http.StatusConflict {
				t.Fatalf("report with unusable pull request evidence = %d %s", response.Code, response.Body.String())
			}
			assertDelivery := func(want bool, state, merge string) {
				t.Helper()
				read := decodeBody[report.IssueWorkflowSnapshot](t, wantStatus(t, "read task delivery evidence",
					rig.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK))
				if read.TaskWorkflow == nil {
					t.Fatal("the issue response has no task workflow")
				}
				if receipt.ID != "" {
					index := slices.IndexFunc(read.PullRequests, func(observed report.TaskPull) bool {
						return observed.Repository == repo && observed.Number == pull
					})
					if index < 0 {
						t.Fatalf("workflow omitted the observed %s pull request %s#%d", state, repo, pull)
					}
					observed := read.PullRequests[index]
					if observed.RepositoryID != repositoryID || observed.PullID != pullID ||
						observed.Head != tc.pullHead || observed.Base != base || observed.State != state || observed.Merge != merge {
						t.Fatalf("stored pull %s#%d = %+v, want %s at %s into %s with merge %q and IDs %d/%d",
							repo, pull, observed, state, tc.pullHead, base, merge, repositoryID, pullID)
					}
				}
				for _, got := range read.Attempts {
					if got.ID != attempt {
						continue
					}
					if receipt.ID != "" {
						saved := got.Report
						if saved == nil || saved.ID != receipt.ID || saved.Status != receipt.Status ||
							!saved.ForLaunch(rig.issue.Key, attempt, 1, worker.Token) || saved.Commit != taskWorkflowHead ||
							saved.PullRequest == nil || *saved.PullRequest != *receipt.PullRequest {
							t.Fatalf("attempt %s at delivered=%t has report %+v, want the accepted receipt %+v", attempt, want, saved, receipt)
						}
					}
					if got.Delivered != want {
						t.Fatalf("attempt %s delivered = %t, want %t", attempt, got.Delivered, want)
					}
					launch := got.LatestLaunch()
					if len(got.Launches) != 1 || launch.Number != 1 || launch.Session != worker.Token || launch.Placement == nil {
						t.Fatalf("attempt %s has launches %+v, want the original launch for %s with a saved placement",
							attempt, got.Launches, worker.Token)
					}
					place := *launch.Placement
					if receipt.ID != "" && place.RepositoryID != receipt.PullRequest.RepositoryID {
						t.Fatalf("the launch repository identity = %d, want %d from the accepted report",
							place.RepositoryID, receipt.PullRequest.RepositoryID)
					}
					place.RepositoryID = 0
					wantPlacement := report.Placement{Workspace: "issue", PlaceKey: rig.issue.Key, Repository: repo}
					if place != wantPlacement {
						t.Fatalf("attempt %s has placement %+v, want %+v apart from the learned repository ID",
							attempt, launch.Placement, wantPlacement)
					}
					return
				}
				t.Fatalf("attempt %s absent from its issue workflow", attempt)
			}
			assertDelivery(false, "open", "")
			read("merged")
			assertDelivery(tc.delivered, "merged", mergeCommit)
		})
	}
}

func TestAResultPullAttributedAfterAcceptanceReleasesItsDependent(t *testing.T) {
	const repo, number, repositoryID = "acme/widgets", 70, int64(31)
	pullID := testPullID(repositoryID, number)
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
			rig := newTaskWorkflowRig(t)
			f := taskSettlementFixture{taskWorkflowRig: rig, team: uuid.NewString()}
			// GitHub's repository read answers the id the case's pull reads carry, so the default
			// repository's write records it for the project as production does.
			rig.serveRepositoryRead(repo)
			f.github.answer(http.MethodGet, "/repos/"+repo, func(w http.ResponseWriter, _ *http.Request) {
				WriteJSON(w, http.StatusOK, map[string]any{"id": repositoryID, "full_name": repo, "default_branch": "main"})
			})
			setDefaultRepository(t, f.handler, legionProjectOf(f.issue.Key), repo)
			if tc.unidentified {
				f.github.answer(http.MethodGet, "/repos/"+repo, func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusServiceUnavailable)
				})
			}
			seedExec(t, f.database, "record the protected default branch", `insert into merge_window_repositories
				(repo, default_branch, base_sha, required_checks, read_at) values ($1, 'main', 'base', '{}', now())`, repo)
			f.setPlan(t, map[string]any{"id": "source", "role": "implementer", "merges": true},
				map[string]any{"id": "dependent", "role": "implementer", "needs": []string{"source"}})
			attempt := f.take(t, "source", f.team)
			worker := f.worker(t, "session-0123456789abcdef")
			binding := f.confirm(t, attempt, f.team, worker)

			url := fmt.Sprintf("https://github.com/%s/pull/%d", repo, number)
			now := time.Now().UTC()
			answer := func(status int, body any) http.HandlerFunc {
				return func(w http.ResponseWriter, _ *http.Request) { WriteJSON(w, status, body) }
			}
			f.github.answer(http.MethodGet, "/repos/"+repo+"/installation", answer(http.StatusOK,
				map[string]any{"id": tourInstallation, "app_slug": "dispatch-tour", "permissions": map[string]string{"pull_requests": "read"}}))
			f.github.answer(http.MethodPost, fmt.Sprintf("/app/installations/%d/access_tokens", tourInstallation), answer(http.StatusCreated,
				map[string]any{"token": "ghs_tour", "expires_at": now.Add(time.Hour).Format(time.RFC3339)}))
			var reads atomic.Int32
			var providerDown atomic.Bool
			providerDown.Store(tc.outage || tc.cached)
			f.github.answer(http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d", repo, number), func(w http.ResponseWriter, _ *http.Request) {
				reads.Add(1)
				if providerDown.Load() {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				id := repositoryID
				if tc.replaced {
					id++
				}
				WriteJSON(w, http.StatusOK, map[string]any{
					"id": testPullID(id, number), "number": number, "state": "open", "html_url": url, "title": f.issue.Key + ": source",
					"created_at": now, "updated_at": now,
					"base": map[string]any{"ref": "main", "repo": map[string]any{"id": id, "full_name": repo}},
					"head": map[string]any{"ref": "legion/work", "sha": taskWorkflowHead, "repo": map[string]any{"id": id, "full_name": repo}},
				})
			})
			var observed bool
			if err := f.database.Pool.QueryRow(t.Context(), `select exists (select from pull_request_heads where repo = $1 and number = $2)`,
				repo, number).Scan(&observed); err != nil || observed {
				t.Fatalf("the pull must exist at GitHub before Dispatch has observed it: observed=%t err=%v", observed, err)
			}
			if tc.cached {
				if err := delivery.UpsertPullRequestHead(t.Context(), f.database.Pool, f.served.deps.Events, delivery.PullRequestHead{
					Repo: repo, Number: number, PullRepositoryID: repositoryID, PullRequestID: pullID,
					HeadSHA: taskWorkflowHead, HeadRef: "legion/work", BaseRef: "main", State: "open",
					URL: url, EventAt: &now, CheckedAt: &now,
				}); err != nil {
					t.Fatal(err)
				}
			}
			facts := report.Facts{
				Summary: "Finished the source task", Commit: taskWorkflowHead, Body: "{}",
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
				requireRefused(t, f.submit(t, attempt, binding, worker, facts), status, code)
				if taskAttemptIn(t, f.workflow(t), attempt).Report != nil {
					t.Fatal("unproved identity left an accepted receipt")
				}
				if tc.unidentified {
					writeKnownMergeOnBase(t, f.database, repo, number, taskWorkflowHead, f.issue.Key, "main", strings.Repeat("d", 40))
					seedExec(t, f.database, "an earlier release recorded the merge without GitHub IDs", `update pull_request_heads
						set pull_repository_id = null, pull_request_id = null where repo = $1 and number = $2`, repo, number)
					requireRefused(t, f.submit(t, attempt, binding, worker, facts), http.StatusServiceUnavailable, "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE")
					if taskAttemptIn(t, f.workflow(t), attempt).Report != nil {
						t.Fatal("a later attributed row gave an unidentified submission a receipt")
					}
					return
				}
				if tc.replaced {
					return
				}
				if tc.stopped {
					wantStatus(t, "retire the original launch while GitHub is unavailable",
						f.call(t, http.MethodDelete, "/runs/"+attempt+"/launches/1?cancel=true", f.daemon, nil), http.StatusOK)
					history := decodeBody[report.Receipt](t, wantStatus(t, "replay a stopped launch as history",
						f.submit(t, attempt, binding, worker, facts), http.StatusOK))
					if history.Status != report.Historical || !reflect.DeepEqual(history.Facts, facts) {
						t.Fatalf("the stopped launch's pending report returned %+v", history)
					}
					return
				}
				providerDown.Store(false)
			}
			receipt := f.reportFor(t, attempt, binding, worker, facts)
			var checked bool
			var savedRepo, savedPull int64
			if err := f.database.Pool.QueryRow(t.Context(), `select pull_identity_checked,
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
				workflow := f.workflow(t)
				source := taskAttemptIn(t, workflow, attempt)
				ready := taskSlotIn(t, workflow, "dependent").Ready
				if source.Report == nil || source.Report.ID != receipt.ID || source.Delivered != want || ready != want {
					t.Fatalf("receipt %s: source delivered=%t and dependent ready=%t, want both %t",
						receipt.ID, source.Delivered, ready, want)
				}
			}
			requireDelivery(false)
			recordMerge := func(repository string, id int64) {
				t.Helper()
				now := time.Now().UTC()
				if err := delivery.UpsertPullRequestHead(t.Context(), f.database.Pool, f.served.deps.Events, delivery.PullRequestHead{
					Repo: repository, Number: number, PullRepositoryID: id, PullRequestID: testPullID(id, number),
					HeadSHA: taskWorkflowHead, HeadRef: "legion/work", BaseRef: "main", State: "merged",
					VerifiedHeadRepository: repository,
					IssueKey:               &f.issue.Key, AttributionSource: "title", AttributionComplete: true, URL: url,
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
				writeKnownMergeOnBase(t, f.database, alternate, number, taskWorkflowHead, f.issue.Key, "main", strings.Repeat("d", 40))
			}
			wantPulls := 1
			if tc.ambiguous {
				wantPulls = 2
			}
			if got := len(f.workflow(t).PullRequests); got != wantPulls {
				t.Fatalf("workflow sees %d attributed pulls, want %d", got, wantPulls)
			}
			readsBeforeReplay := reads.Load()
			if tc.cached && readsBeforeReplay != 0 {
				t.Fatalf("a uniquely observed pair still made %d provider reads", readsBeforeReplay)
			}
			providerDown.Store(true)
			if replay := f.reportFor(t, attempt, binding, worker, facts); !reflect.DeepEqual(replay, receipt) {
				t.Fatalf("report replay returned %+v, want original receipt %+v", replay, receipt)
			}
			if reads.Load() != readsBeforeReplay {
				t.Fatal("receipt replay read GitHub")
			}
			requireDelivery(tc.wantDelivered)
			if tc.wantDelivered {
				path := "/tasks/dependent/take"
				input := takeTaskBody(f.team, uuid.NewString(), f.revision(t, "dependent"))
				grant := decodeBody[taskTakeResult](t, wantStatus(t, "take the released dependent",
					f.call(t, http.MethodPost, path, f.daemon, input), http.StatusOK))
				recordMerge(repo, observedRepositoryID)
				f.reportFor(t, attempt, binding, worker, facts)
				repeated := decodeBody[taskTakeResult](t, wantStatus(t, "replay that take after duplicate delivery",
					f.call(t, http.MethodPost, path, f.daemon, input), http.StatusOK))
				if repeated != grant {
					t.Fatalf("take replay granted %+v, want %+v", repeated, grant)
				}
				wantStatus(t, "the dependent cannot be taken again with a new request",
					f.call(t, http.MethodPost, path, f.daemon, takeTaskBody(f.team, uuid.NewString(), f.revision(t, "dependent"))), http.StatusConflict)
				snapshot := f.workflow(t)
				if len(snapshot.Attempts) != 2 || taskSlotIn(t, snapshot, "dependent").Ready {
					t.Fatalf("replaying %s released the dependent more than once: %+v", receipt.ID, snapshot.Attempts)
				}
			}
		})
	}
}

func TestAVerifiedCloseUsesConsistentObservationsOfTheReportedPull(t *testing.T) {
	const repo, renamed, number = "acme/widgets", "acme/widgets-renamed", 70
	repositoryID, pullID := testPullIDs(repo, number)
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
		return observation{state: "closed", head: taskWorkflowHead, eventAt: at, repositoryID: repositoryID, pullID: pullID}
	}
	merged := func(eventAt, mergedAt *time.Time, head, commit string) observation {
		return observation{state: "merged", head: head, merge: commit, eventAt: eventAt, mergedAt: mergedAt,
			repositoryID: repositoryID, pullID: pullID}
	}
	landed := merged(&middle, &middle, taskWorkflowHead, merge)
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
		{name: "undated merge beside dated closure", rows: [2]observation{closed(&middle), merged(nil, nil, taskWorkflowHead, merge)}},
		{name: "both undated", rows: [2]observation{closed(nil), merged(nil, nil, taskWorkflowHead, merge)}},
		{name: "merge update missing but merge time known", rows: [2]observation{closed(&before), merged(nil, &middle, taskWorkflowHead, merge)}, delivered: true},
		{name: "fallback closed before merge", rows: [2]observation{closed(&before), merged(&middle, nil, taskWorkflowHead, merge)}, delivered: true},
		{name: "fallback closed after merge", rows: [2]observation{closed(&after), merged(&middle, nil, taskWorkflowHead, merge)}},
		{name: "fallback equal seconds", rows: [2]observation{closed(&middle), merged(&middle, nil, taskWorkflowHead, merge)}, delivered: true},
		{name: "fallback undated closure", rows: [2]observation{closed(nil), merged(&middle, nil, taskWorkflowHead, merge)}},
		{name: "edit after merge cannot hide closure", rows: [2]observation{closed(&after), merged(&edited, &middle, taskWorkflowHead, merge)}},
		{name: "older closed pull reopens and merges", rows: [2]observation{closed(&before), merged(&edited, &middle, taskWorkflowHead, merge)}, delivered: true},
		{name: "genuine rename", rows: [2]observation{
			{state: "open", head: taskWorkflowHead, eventAt: &before, repositoryID: repositoryID, pullID: pullID}, landed}, delivered: true},
		{name: "rename with an older open head", rows: [2]observation{
			{state: "open", head: otherHead, eventAt: &before, repositoryID: repositoryID, pullID: pullID}, landed}, delivered: true},
		{name: "matching merged observations", rows: [2]observation{landed, landed}, delivered: true},
		{name: "merged observations need no ordering without a closure", rows: [2]observation{
			merged(nil, nil, taskWorkflowHead, merge), merged(nil, nil, taskWorkflowHead, merge)}, delivered: true},
		{name: "different merge commits", rows: [2]observation{landed, merged(&after, &middle, taskWorkflowHead, strings.Repeat("d", 40))}},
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
				wantDelivered := tc.delivered || (input.attributedFirst && tc.checkedDelivers)
				rig := newTaskWorkflowRig(t)
				f := taskSettlementFixture{taskWorkflowRig: rig, team: uuid.NewString()}
				f.serveTaskPullIdentity(repo, number)
				setDefaultRepository(t, f.handler, legionProjectOf(f.issue.Key), repo)
				seedExec(t, f.database, "record the protected default branches", `insert into merge_window_repositories
					(repo, default_branch, base_sha, required_checks, read_at)
					values ($1, 'main', 'base', '{}', now()), ($2, 'main', 'base', '{}', now())`, repo, renamed)
				f.setPlan(t, map[string]any{"id": "source", "role": "implementer", "merges": true},
					map[string]any{"id": "dependent", "role": "implementer", "merges": false, "needs": []string{"source"}})
				attempt := f.take(t, "source", f.team)
				worker := f.worker(t, "session-0123456789abcdef")
				binding := f.confirm(t, attempt, f.team, worker)
				record := func(name string, row observation, legacySpelling bool) {
					t.Helper()
					checkedAt := time.Now().UTC()
					if legacySpelling {
						seedExec(t, f.database, "restore a separately stored repository spelling", `insert into pull_request_heads
							(repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source, attribution_rule,
							 attribution_complete, event_at, checked_at, merge_commit_sha, merged_at, pull_repository_id, pull_request_id,
							 verified_head_repository, verified_repository_head_sha, verified_repository_event_at)
							values ($1, $2, $3, 'legion/work', 'main', $4, $5, 'title', $6, true, $7, $8, $9, $10, $11, $12, $1, $3, $7)`,
							name, number, row.head, row.state, f.issue.Key, delivery.AttributionRuleVersion,
							row.eventAt, checkedAt, row.merge, row.mergedAt, row.repositoryID, row.pullID)
					} else if err := delivery.UpsertPullRequestHead(t.Context(), f.database.Pool, f.served.deps.Events, delivery.PullRequestHead{
						Repo: name, Number: number, HeadSHA: row.head, HeadRef: "legion/work", BaseRef: "main", State: row.state,
						IssueKey: &f.issue.Key, AttributionSource: "title", AttributionComplete: true,
						EventAt: row.eventAt, CheckedAt: &checkedAt, MergeCommitSHA: row.merge, MergedAt: row.mergedAt,
						PullRepositoryID: row.repositoryID, PullRequestID: row.pullID, VerifiedHeadRepository: name,
					}); err != nil {
						t.Fatalf("record the pull observation for %s#%d: %v", name, number, err)
					}
					if row.eventAt == nil && row.state == "merged" {
						seedExec(t, f.database, "restore the undated observation's recorded GitHub head repository", `
							insert into pull_request_window_facts (repo, number, head_sha, cross_repository)
							values ($1, $2, $3, false)
							on conflict (repo, number) do update set cross_repository = excluded.cross_repository
							where pull_request_window_facts.head_sha = excluded.head_sha and pull_request_window_facts.event_at is null`,
							strings.ToLower(name), number, row.head)
					}
				}
				if input.attributedFirst {
					record(repo, observation{state: "open", head: taskWorkflowHead, eventAt: &before, repositoryID: repositoryID, pullID: pullID}, false)
				}
				receipt := f.reportFor(t, attempt, binding, worker, report.Facts{
					Summary: "Finished the source task", Commit: taskWorkflowHead, Body: "{}",
					PullRequest: &report.ResultPullRequest{Repository: repo, Number: number, RepositoryID: repositoryID, PullID: pullID},
				})
				var checked bool
				var savedRepositoryID, savedPullID int64
				if err := f.database.Pool.QueryRow(t.Context(), `select pull_identity_checked,
					coalesce(pull_repository_id, 0), coalesce(pull_request_id, 0)
					from workflow_run_reports where id = $1`, receipt.ID).Scan(&checked, &savedRepositoryID, &savedPullID); err != nil {
					t.Fatal(err)
				}
				if checked != input.attributedFirst || savedRepositoryID != repositoryID || savedPullID != pullID {
					t.Fatalf("receipt identity checked=%t, IDs=(%d,%d); want checked=%t, IDs=(%d,%d)",
						checked, savedRepositoryID, savedPullID, input.attributedFirst, repositoryID, pullID)
				}
				if input.attributedFirst {
					seedExec(t, f.database, "replace the acceptance observation with the final evidence", `delete from pull_request_heads where repo = $1 and number = $2`, repo, number)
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
				workflow := f.workflow(t)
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
				if err := f.database.Pool.QueryRow(t.Context(), `select least($1::text, $2::text)`, names[0], names[1]).Scan(&firstName); err != nil {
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
				source := taskAttemptIn(t, workflow, attempt)
				ready := taskSlotIn(t, workflow, "dependent").Ready
				path := "/tasks/dependent/take"
				input := takeTaskBody(f.team, uuid.NewString(), f.revision(t, "dependent"))
				take := f.call(t, http.MethodPost, path, f.daemon, input)
				if take.Code == http.StatusOK {
					grant := decodeBody[taskTakeResult](t, take)
					if grant.Attempt == "" || grant.TeamRun != f.team {
						t.Fatalf("take returned invalid grant %+v", grant)
					}
					replay := f.call(t, http.MethodPost, path, f.daemon, input)
					if repeated := decodeBody[taskTakeResult](t, wantStatus(t, "replay the dependent take", replay, http.StatusOK)); repeated != grant {
						t.Fatalf("take replay returned %+v, want %+v", repeated, grant)
					}
					fresh := f.call(t, http.MethodPost, path, f.daemon, takeTaskBody(f.team, uuid.NewString(), f.revision(t, "dependent")))
					wantStatus(t, "take the dependent under a fresh request", fresh, http.StatusConflict)
					if got := len(f.workflow(t).Attempts); got != 2 {
						t.Fatalf("workflow has %d attempts, want the source and exactly one dependent", got)
					}
					t.Logf("dependent take=%d, replay=%d (same grant), fresh take=%d", take.Code, replay.Code, fresh.Code)
				}
				close := closeRig{routeTour: f.routeTour, issue: f.issue.Key, daemon: f.daemon}
				response := close.close(t, f.daemon, uuid.NewString(), close.revision(t))
				t.Logf("identity checked=%t, delivered=%t, dependent ready=%t, take=%d, verified close=%d",
					checked, source.Delivered, ready, take.Code, response.Code)
				if source.Report == nil || source.Report.ID != receipt.ID || source.Delivered != wantDelivered || ready != wantDelivered {
					t.Errorf("receipt %s: delivered=%t dependent ready=%t, want both %t", receipt.ID, source.Delivered, ready, wantDelivered)
				}
				if wantDelivered {
					wantClosed(t, response, closeOutcomeClosed)
					wantStatus(t, "take the released dependent", take, http.StatusOK)
					if close.status(t) != "done" || close.events(t, "issue.closed") != 1 {
						t.Fatal("verified close did not close the issue exactly once")
					}
				} else {
					wantCloseRefused(t, response, apicode.CloseDeliveryMissing, "source")
					wantStatus(t, "take the blocked dependent", take, http.StatusConflict)
					if close.status(t) == "done" || close.events(t, "issue.closed") != 0 || len(f.workflow(t).Attempts) != 1 {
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
			f := newTaskSettlementFixture(t, map[string]any{"id": "source", "role": "implementer", "merges": true},
				map[string]any{"id": "dependent", "role": "implementer", "needs": []string{"source"}})
			setDefaultRepository(t, f.handler, legionProjectOf(f.issue.Key), settlementRepo)
			seedExec(t, f.database, "record the protected default branch", `insert into merge_window_repositories
				(repo, default_branch, base_sha, required_checks, read_at) values ($1, 'main', 'base', '{}', now())`, settlementRepo)
			if tc.provider {
				seedExec(t, f.database, "Dispatch has no pull observation at launch", `delete from pull_request_heads
					where repo = $1 and number = $2`, settlementRepo, settlementPull)
			} else if !tc.anchor {
				seedExec(t, f.database, "the launch cannot see either immutable ID", `update pull_request_heads
					set pull_repository_id = null, pull_request_id = null where repo = $1 and number = $2`, settlementRepo, settlementPull)
			} else if !tc.anchored {
				seedExec(t, f.database, "the launch knows the repository but not its pull ID", `update pull_request_heads
					set pull_request_id = null where repo = $1 and number = $2`, settlementRepo, settlementPull)
			}
			if tc.staleAtLaunch {
				writeKnownMergeOnBase(t, f.database, settlementRepo, settlementPull, taskWorkflowHead, f.issue.Key, "main", strings.Repeat("c", 40))
			}
			repoPath := "/repos/" + settlementRepo
			repositoryID, pullID := testPullIDs(settlementRepo, settlementPull)
			var metadataReads atomic.Int32
			f.github.answer(http.MethodGet, repoPath, func(w http.ResponseWriter, _ *http.Request) {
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
				WriteJSON(w, http.StatusOK, map[string]any{"id": currentID, "full_name": settlementRepo, "default_branch": "main"})
			})
			pullPath := fmt.Sprintf("%s/pulls/%d", repoPath, settlementPull)
			servePullAs := func(id int64) {
				f.github.answer(http.MethodGet, pullPath, func(w http.ResponseWriter, _ *http.Request) {
					WriteJSON(w, http.StatusOK, map[string]any{"id": testPullID(id, settlementPull), "number": settlementPull,
						"base": map[string]any{"repo": map[string]any{"id": id, "full_name": settlementRepo}}})
				})
			}
			switch {
			case tc.staleAtLaunch, tc.conflictingReads:
				servePullAs(repositoryID + 1)
			case !tc.anchored:
				f.github.answer(http.MethodGet, pullPath, http.NotFound)
			}
			attempt := f.take(t, "source", f.team)
			worker := f.worker(t, "session-0123456789abcdef")
			var binding string
			if tc.noPullAtLaunch {
				binding = f.confirm(t, attempt, f.team, worker)
			} else {
				binding = f.confirmAt(t, attempt, worker, taskWorkflowHead)
			}
			if metadataReads.Load() == 0 {
				t.Fatal("the launch did not request repository metadata from GitHub")
			}
			var placement report.Placement
			err := f.database.Pool.QueryRow(t.Context(), `select placement from workflow_run_launches
				where issue_key = $1 and run_id = $2 and launch = 1`, f.issue.Key, attempt).Scan(&placement)
			if err != nil {
				t.Fatalf("read confirmed launch placement: %v", err)
			}
			wantRepoID, wantPullID := repositoryID, pullID
			if !tc.anchor || tc.conflictingReads {
				wantRepoID = 0
			}
			if !tc.anchored {
				wantPullID = 0
			}
			if tc.staleAtLaunch {
				wantRepoID++
				wantPullID = testPullID(wantRepoID, settlementPull)
			}
			if placement.RepositoryID != wantRepoID || placement.PullID != wantPullID {
				t.Fatalf("stored launch identity = (%d, %d), want (%d, %d)",
					placement.RepositoryID, placement.PullID, wantRepoID, wantPullID)
			}
			writeKnownMergeOnBase(t, f.database, settlementRepo, settlementPull, taskWorkflowHead, f.issue.Key, "main", strings.Repeat("c", 40))
			if !tc.staleAtLaunch && !tc.conflictingReads {
				servePullAs(repositoryID)
			}
			if tc.replaceRepository {
				replacement := repositoryID + 1
				replacementPull := testPullID(replacement, settlementPull)
				if !tc.keepStaleRow {
					seedExec(t, f.database, "the same name now points to a different pull with identical Git objects", `update pull_request_heads
						set pull_repository_id = $3, pull_request_id = $4 where repo = $1 and number = $2`,
						settlementRepo, settlementPull, replacement, replacementPull)
				}
				servePullAs(replacement)
			}
			if tc.renamed {
				const renamedRepo = "acme/widgets-renamed"
				renamedPath := fmt.Sprintf("/repos/%s/pulls/%d", renamedRepo, settlementPull)
				f.github.answer(http.MethodGet, pullPath, func(w http.ResponseWriter, r *http.Request) {
					http.Redirect(w, r, githubtest.URL(r, renamedPath), http.StatusMovedPermanently)
				})
				f.github.answer(http.MethodGet, renamedPath, func(w http.ResponseWriter, _ *http.Request) {
					WriteJSON(w, http.StatusOK, map[string]any{"id": pullID, "number": settlementPull,
						"base": map[string]any{"repo": map[string]any{"id": repositoryID, "full_name": renamedRepo}}})
				})
				seedExec(t, f.database, "GitHub moved the original pull and kept its identity",
					`update pull_request_heads set repo = $3 where repo = $1 and number = $2`, settlementRepo, settlementPull, renamedRepo)
				seedExec(t, f.database, "record the renamed repository's protected default branch", `insert into merge_window_repositories
					(repo, default_branch, base_sha, required_checks, read_at) values ($1, 'main', 'base', '{}', now())`, renamedRepo)
				verifyFixturePullRepository(t, f.database, renamedRepo, settlementPull)
			} else {
				verifyFixturePullRepository(t, f.database, settlementRepo, settlementPull)
			}
			facts := report.Facts{Summary: "Finished the source task", Commit: taskWorkflowHead, Body: "{}"}
			if tc.legacyNamed {
				facts.PullRequest = &report.ResultPullRequest{Repository: settlementRepo, Number: settlementPull}
			}
			if tc.launchOutage || tc.replaceRepository || tc.conflictingReads {
				// GitHub naming a different pull, or two repositories at once, is a conflict; an answer nobody
				// can read waits.
				status, code := http.StatusServiceUnavailable, "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE"
				if tc.replaceRepository || tc.conflictingReads {
					status, code = http.StatusConflict, "RUN_REPORT_CONFLICT"
				}
				requireRefused(t, f.submit(t, attempt, binding, worker, facts), status, code)
				w := f.workflow(t)
				if taskAttemptIn(t, w, attempt).Report != nil || taskSlotIn(t, w, "dependent").Ready {
					t.Fatal("an unproved launch identity left a receipt or released the dependent")
				}
				return
			}
			receipt := f.reportFor(t, attempt, binding, worker, facts)
			snapshot := f.workflow(t)
			if tc.staleAtLaunch {
				if taskAttemptIn(t, snapshot, attempt).Delivered || taskSlotIn(t, snapshot, "dependent").Ready {
					t.Fatal("the previous repository's merge delivered the current repository's receipt")
				}
				var gotRepo, gotPull int64
				if err := f.database.Pool.QueryRow(t.Context(), `select pull_repository_id, pull_request_id
					from workflow_run_reports where id = $1`, receipt.ID).Scan(&gotRepo, &gotPull); err != nil {
					t.Fatal(err)
				}
				if gotRepo != wantRepoID || gotPull != wantPullID {
					t.Fatalf("receipt identity = (%d, %d), want (%d, %d)", gotRepo, gotPull, wantRepoID, wantPullID)
				}
				return
			}
			if !taskAttemptIn(t, snapshot, attempt).Delivered || !taskSlotIn(t, snapshot, "dependent").Ready {
				t.Fatalf("original pull did not deliver receipt %s", receipt.ID)
			}
			f.take(t, "dependent", f.team)
			if replay := f.reportFor(t, attempt, binding, worker, facts); !reflect.DeepEqual(receipt, replay) {
				t.Fatalf("replay returned %+v, want %+v", replay, receipt)
			}
			snapshot = f.workflow(t)
			if len(snapshot.Attempts) != 2 || taskSlotIn(t, snapshot, "dependent").Ready {
				t.Fatal("replaying the placement report released the dependent again")
			}
		})
	}
}
