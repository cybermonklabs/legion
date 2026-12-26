package api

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
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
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
		{name: "exact attributed output", pullHead: taskWorkflowHead, attributed: true, named: true, delivered: true},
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
					head.IssueKey, head.AttributionSource = &rig.issue.Key, "title"
				}
				if state == "merged" {
					head.MergeCommitSHA, head.MergedAt = strings.Repeat("c", 40), &now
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
				body["pull_request"] = map[string]any{"repository": repo, "number": pull, "repository_id": 31, "pull_id": pull}
			}
			response := rig.call(t, http.MethodPut, "/runs/"+attempt+"/report", worker, body)
			if tc.delivered || !tc.named {
				wantStatus(t, "record an exact authored result", response, http.StatusOK)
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
				read := decodeBody[struct {
					Attempts []attemptEvidence `json:"attempts"`
				}](t, wantStatus(t, "read task delivery evidence", rig.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK))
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
			setDefaultRepository(t, f.handler, legionProjectOf(f.issue.Key), repo)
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
				requireRefused(t, f.submit(t, attempt, binding, worker, facts), http.StatusServiceUnavailable, "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE")
				if taskAttemptIn(t, f.workflow(t), attempt).Report != nil {
					t.Fatal("unproved identity left an accepted receipt")
				}
				if tc.unidentified {
					writeKnownMergeOnBase(t, f.database, repo, number, taskWorkflowHead, f.issue.Key, "main", strings.Repeat("d", 40))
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
					IssueKey: &f.issue.Key, AttributionSource: "title", AttributionComplete: true, URL: url,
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
	const (
		repo    = "acme/widgets"
		renamed = "acme/widgets-renamed"
		number  = 70
	)
	merge := strings.Repeat("c", 40)
	for _, tc := range []struct {
		name, oldState, otherRepo, otherState, otherMerge string
		otherRepository                                   int64
		attributedFirst, delivered                        bool
		oldEditedAfterMerge, otherEventMissing            bool
	}{
		{name: "rename with an older open observation", oldState: "open", otherRepo: renamed, otherState: "merged", otherMerge: merge, delivered: true},
		{name: "rename after a closed pull reopens and merges", oldState: "closed", otherRepo: renamed, otherState: "merged", otherMerge: merge, delivered: true},
		{name: "different IDs at the reported name", oldState: "merged", otherRepo: "ACME/WIDGETS", otherState: "merged", otherMerge: merge, otherRepository: 32},
		{name: "different merge commits for the same IDs", oldState: "merged", otherRepo: renamed, otherState: "merged", otherMerge: strings.Repeat("d", 40)},
		{name: "merged then closed unmerged for the same IDs", oldState: "merged", otherRepo: renamed, otherState: "closed"},
		{name: "a later edit of the merged pull does not hide a closure", oldState: "merged", otherRepo: renamed, otherState: "closed", oldEditedAfterMerge: true},
		{name: "an undated closure leaves delivery pending", oldState: "merged", otherRepo: renamed, otherState: "closed", otherEventMissing: true},
		{name: "consistent merges for the same IDs", oldState: "merged", otherRepo: renamed, otherState: "merged", otherMerge: merge, delivered: true},
		{name: "identity checked at acceptance", oldState: "merged", otherRepo: renamed, otherState: "merged", otherMerge: merge, attributedFirst: true, delivered: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newTaskWorkflowRig(t)
			f := taskSettlementFixture{taskWorkflowRig: rig, team: uuid.NewString()}
			repositoryID, pullID := testPullIDs(repo, number)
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
			now := time.Now().UTC().Truncate(time.Second)
			older, newer := now.Add(-2*time.Hour), now.Add(-time.Hour)
			record := func(name string, repoID, prID int64, state, mergeSHA string, eventAt, mergedAt *time.Time) {
				t.Helper()
				observation := delivery.PullRequestHead{
					Repo: name, Number: number, PullRepositoryID: repoID, PullRequestID: prID,
					HeadSHA: taskWorkflowHead, HeadRef: "legion/work", BaseRef: "main", State: state,
					IssueKey: &f.issue.Key, AttributionSource: "title", AttributionComplete: true,
					URL: fmt.Sprintf("https://github.com/%s/pull/%d", name, number), EventAt: eventAt, CheckedAt: &now,
				}
				if state == "merged" {
					observation.MergedAt, observation.MergeCommitSHA = mergedAt, mergeSHA
				}
				if err := delivery.UpsertPullRequestHead(t.Context(), f.database.Pool, f.served.deps.Events, observation); err != nil {
					t.Fatalf("record %s observation of %s#%d: %v", state, name, number, err)
				}
			}
			if tc.attributedFirst {
				before := older.Add(-time.Minute)
				record(repo, repositoryID, pullID, "open", "", &before, nil)
			}
			receipt := f.reportFor(t, attempt, binding, worker, report.Facts{
				Summary: "Finished the source task", Commit: taskWorkflowHead, Body: "{}",
				PullRequest: &report.ResultPullRequest{Repository: repo, Number: number, RepositoryID: repositoryID, PullID: pullID},
			})
			var checked bool
			if err := f.database.Pool.QueryRow(t.Context(), `select pull_identity_checked from workflow_run_reports where id = $1`, receipt.ID).Scan(&checked); err != nil {
				t.Fatal(err)
			}
			if checked != tc.attributedFirst {
				t.Fatalf("receipt identity checked=%t, want %t", checked, tc.attributedFirst)
			}
			oldEvent := &older
			if tc.oldEditedAfterMerge {
				oldEvent = &now
			}
			record(repo, repositoryID, pullID, tc.oldState, merge, oldEvent, &older)
			if tc.otherRepository != 0 {
				// The writer normalizes repository names; keep both legacy spellings in storage.
				writeKnownMergeOnBase(t, f.database, tc.otherRepo, number, taskWorkflowHead, f.issue.Key, "main", tc.otherMerge)
				seedExec(t, f.database, "store the replacement pull's immutable IDs", `update pull_request_heads
					set pull_repository_id = $3, pull_request_id = $4 where repo = $1 and number = $2`,
					tc.otherRepo, number, tc.otherRepository, testPullID(tc.otherRepository, number))
			} else {
				otherEvent := &newer
				if tc.otherEventMissing {
					otherEvent = nil
				}
				record(tc.otherRepo, repositoryID, pullID, tc.otherState, tc.otherMerge, otherEvent, &newer)
			}
			workflow := f.workflow(t)
			if len(workflow.PullRequests) != 2 {
				t.Fatalf("workflow sees %d attributed observations, want 2", len(workflow.PullRequests))
			}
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
			if source.Report == nil || source.Report.ID != receipt.ID || source.Delivered != tc.delivered || ready != tc.delivered {
				t.Errorf("receipt %s: delivered=%t dependent ready=%t, want both %t", receipt.ID, source.Delivered, ready, tc.delivered)
			}
			if tc.delivered {
				wantClosed(t, response, closeOutcomeClosed)
				wantStatus(t, "take the released dependent", take, http.StatusOK)
				if close.status(t) != "done" || close.events(t, "issue.closed") != 1 {
					t.Fatal("verified close did not close the issue exactly once")
				}
			} else {
				refusal := wantCloseRefused(t, response, apicode.CloseDeliveryMissing, "source")
				t.Logf("verified close refusal: %s", *refusal.Code)
				wantStatus(t, "take the blocked dependent", take, http.StatusConflict)
				if close.status(t) == "done" || close.events(t, "issue.closed") != 0 || len(f.workflow(t).Attempts) != 1 {
					t.Fatal("conflicting observations closed the issue or started the dependent")
				}
			}
		})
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
		{name: "no launch anchor"},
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
			}
			facts := report.Facts{Summary: "Finished the source task", Commit: taskWorkflowHead, Body: "{}"}
			if tc.legacyNamed {
				facts.PullRequest = &report.ResultPullRequest{Repository: settlementRepo, Number: settlementPull}
			}
			if !tc.anchor || tc.replaceRepository || tc.conflictingReads {
				requireRefused(t, f.submit(t, attempt, binding, worker, facts), http.StatusServiceUnavailable, "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE")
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
