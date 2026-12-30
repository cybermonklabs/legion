package api

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const originalPullBaseCommit = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

func TestTaskPlanReadsNamedOriginalPullThroughGitHubApp(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name       string
		github     int
		headRepo   string
		wantStatus int
		wantReason string
	}{
		{name: "unprojected source branch", github: http.StatusOK, headRepo: "acme/widgets", wantStatus: http.StatusOK},
		{name: "unreadable", github: http.StatusNotFound, wantStatus: http.StatusBadRequest, wantReason: "needs the head repository"},
		{name: "timed out", github: http.StatusGatewayTimeout, wantStatus: http.StatusBadRequest, wantReason: "needs the head repository"},
		{name: "fork with the same branch", github: http.StatusOK, headRepo: "alice/widgets", wantStatus: http.StatusBadRequest, wantReason: "outside the source repository"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			rig := newTaskWorkflowRig(t)
			const repo = "acme/widgets"
			const other = 84
			project := legionProjectOf(rig.issue.Key)
			rig.serveRepositoryRead(repo)
			setDefaultRepository(t, rig.handler, project, repo)
			wantStatus(t, "link an unrelated pull request", rig.call(t, http.MethodPatch, "", tourPerson("alice"), map[string]any{
				"external_links": []map[string]string{{"url": "https://github.com/acme/widgets/pull/84"}},
			}), http.StatusOK)
			writeHead(t, rig.database, repo, other, taskWorkflowHead, "open", rig.issue.Key)
			rig.setPlan(t, map[string]any{"id": "prior", "role": "reviewer"})
			before := readOriginalPullWorkflow(t, rig)
			calls := serveOriginalPull(t, rig, test.github, test.headRepo)
			id := uuid.NewString()
			response := rig.call(t, http.MethodPut, "/plans/"+id, rig.daemon, map[string]any{
				"source": "default", "generation": 2,
				"tasks": []map[string]any{{"id": "check", "role": "reviewer", "pull_request": 73}},
			})
			wantStatus(t, "select the plan for the explicitly named original pull request", response, test.wantStatus)
			if calls.Load() == 0 {
				t.Fatal("the plan route never read the named pull request from GitHub")
			}
			after := readOriginalPullWorkflow(t, rig)
			if test.wantStatus != http.StatusOK {
				if !strings.Contains(response.Body.String(), test.wantReason) {
					t.Fatalf("binding refusal = %s, want %q", response.Body.String(), test.wantReason)
				}
				if after.Plan.ID != before.Plan.ID || len(after.PullRequests) != 0 {
					t.Fatalf("refused binding changed the plan or assigned work: %+v", after)
				}
				return
			}
			if after.Plan.ID != id || len(after.Plan.Tasks) != 1 || after.Plan.Tasks[0].PullRequest != 73 {
				t.Fatalf("selected plan = %+v, want the check on original pull request 73", after.Plan)
			}
			want := originalPullSnapshot{Repository: repo, Number: 73, Head: taskWorkflowHead,
				Base: "main", BaseCommit: originalPullBaseCommit,
				HeadRepository: repo, OriginalAuthor: "renovate[bot]", OriginalBranch: "deps/x"}
			if len(after.PullRequests) != 1 || after.PullRequests[0] != want {
				t.Fatalf("assigned pull requests = %+v, want %+v only", after.PullRequests, want)
			}
			const advanced = "cccccccccccccccccccccccccccccccccccccccc"
			seedExec(t, rig.database, "record a new head without base commit evidence as an older writer would", `
				update pull_request_heads set head_sha = $2, event_at = event_at + interval '1 second',
					verified_repository_head_sha = $2, verified_repository_event_at = event_at + interval '1 second'
				where repo = $1 and number = 73`, repo, advanced)
			moved := readOriginalPullWorkflow(t, rig)
			want.Head, want.BaseCommit = advanced, ""
			if len(moved.PullRequests) != 1 || moved.PullRequests[0] != want {
				t.Fatalf("advanced pull requests = %+v, want %+v only", moved.PullRequests, want)
			}
		})
	}
}

func TestAssignedReviewConfirmationFreezesOnlyTheObservedPullBase(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, wantBase string
	}{
		{name: "observed base", wantBase: originalPullBaseCommit},
		{name: "absent observation"},
		{name: "stale observation"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newTaskWorkflowRig(t)
			const repo = "acme/widgets"
			rig.serveRepositoryRead(repo)
			setDefaultRepository(t, rig.handler, legionProjectOf(rig.issue.Key), repo)
			seedExec(t, rig.database, "record a different repository base tip", `
				insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
				values ($1, 'main', $2, '{}', now())`, repo, strings.Repeat("d", 40))
			serveOriginalPull(t, rig, http.StatusOK, repo)
			rig.setPlan(t, map[string]any{"id": "check", "role": "reviewer", "pull_request": 73})
			switch tc.name {
			case "absent observation":
				seedExec(t, rig.database, "remove the exact base observation", `
					update pull_request_heads
					set base_sha = null, base_sha_head = null, base_sha_ref = null, base_sha_event_at = null
					where repo = $1 and number = 73`, repo)
			case "stale observation":
				seedExec(t, rig.database, "make the exact base observation stale", `
					update pull_request_heads set base_sha_event_at = event_at - interval '1 second'
					where repo = $1 and number = 73`, repo)
			}
			team := uuid.NewString()
			attempt := rig.take(t, "check", team)
			path := "/runs/" + attempt + "/launches/1"
			input := report.Binding{TeamRun: team, BindingID: uuid.NewString(),
				Session:           rig.worker(t, "session-review-base").Token,
				ReadinessRevision: rig.launchRevision(t, attempt), Revision: taskWorkflowHead}
			confirm := func() {
				t.Helper()
				result := decodeBody[report.Confirmation](t, wantStatus(t, "confirm the assigned review",
					rig.call(t, http.MethodPut, path, rig.daemon, input), http.StatusOK))
				if result.Placement == nil || result.Placement.Repository != repo || result.Placement.PullRequest != 73 ||
					result.Placement.Revision != taskWorkflowHead || result.ReviewBase != tc.wantBase {
					t.Fatalf("review confirmation = %+v at %+v, want the original placement and frozen base %q", result, result.Placement, tc.wantBase)
				}
			}
			confirm()
			seedExec(t, rig.database, "record a later base observation for the same head", `
				update pull_request_heads set base_sha = $2, base_sha_event_at = event_at
				where repo = $1 and number = 73`, repo, strings.Repeat("e", 40))
			confirm()
		})
	}
}

type originalPullSnapshot struct {
	Repository     string `json:"repository"`
	Number         int    `json:"number"`
	Head           string `json:"head"`
	Merge          string `json:"merge"`
	Base           string `json:"base"`
	BaseCommit     string `json:"base_commit"`
	HeadRepository string `json:"head_repository"`
	OriginalAuthor string `json:"original_author"`
	OriginalBranch string `json:"original_branch"`
	Protected      bool   `json:"protected"`
}

type originalPullWorkflow struct {
	Plan                   *model.PlanRecord         `json:"plan"`
	PullRequests           []originalPullSnapshot    `json:"pull_requests"`
	OpeningPullRequest     *report.ResultPullRequest `json:"opening_pull_request"`
	OpeningGitHubReference *struct {
		Repository string `json:"repository"`
		Number     int    `json:"number"`
		Kind       string `json:"kind"`
	} `json:"opening_github_reference"`
}

func readOriginalPullWorkflow(t *testing.T, rig taskWorkflowRig) originalPullWorkflow {
	t.Helper()
	return decodeBody[originalPullWorkflow](t, wantStatus(t, "read workflow pull request evidence",
		rig.call(t, http.MethodGet, "/workflow", tourPerson("alice"), nil), http.StatusOK))
}

func serveOriginalPull(t *testing.T, rig taskWorkflowRig, status int, headRepo string) *atomic.Int64 {
	t.Helper()
	return serveOriginalPullWithBody(t, rig, status, headRepo, "")
}

func serveOriginalPullWithBody(t *testing.T, rig taskWorkflowRig, status int, headRepo, body string) *atomic.Int64 {
	t.Helper()
	rig.github.answer(http.MethodGet, "/repos/acme/widgets/installation", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-tour","permissions":{"contents":"read","issues":"read","pull_requests":"read"}}`)
	})
	rig.github.answer(http.MethodPost, "/app/installations/77/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"ghs_tour","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
	})
	calls := new(atomic.Int64)
	rig.github.answer(http.MethodGet, "/repos/acme/widgets/pulls/73", func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Authorization") != "Bearer ghs_tour" {
			t.Errorf("pull request read used Authorization %q, want the fixture installation token", r.Header.Get("Authorization"))
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		tx, err := rig.database.Pool.Begin(r.Context())
		if err != nil {
			t.Errorf("open a transaction to check whether GitHub was called under the issue lock: %v", err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		locked, err := store.TryLockOwners(r.Context(), tx, store.IssueOwner(rig.issue.Key))
		rollbackErr := tx.Rollback(r.Context())
		if err != nil || rollbackErr != nil || len(locked) != 1 {
			t.Errorf("the GitHub request could not acquire the issue lock: locks=%v, probe=%v, rollback=%v", locked, err, rollbackErr)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(status)
		if status != http.StatusOK {
			fmt.Fprintf(w, `{"message":%q}`, http.StatusText(status))
			return
		}
		repositoryID, pullID := testPullIDs("acme/widgets", 73)
		headRepositoryID, _ := testPullIDs(headRepo, 73)
		fmt.Fprintf(w, `{"id":%d,"number":73,"title":"Bump dependencies","body":%q,"html_url":"https://github.com/acme/widgets/pull/73","user":{"login":"renovate[bot]"},"state":"open","created_at":"2026-12-01T00:00:00Z","updated_at":"2026-12-01T01:00:00Z","head":{"ref":"deps/x","sha":%q,"repo":{"full_name":%q,"id":%d}},"base":{"sha":%q,"ref":"main","repo":{"full_name":"acme/widgets","id":%d}}}`, pullID, body, taskWorkflowHead, headRepo, headRepositoryID, originalPullBaseCommit, repositoryID)
	})
	return calls
}

func TestUnplannedWorkflowReportsOnlyTheOpeningGitHubReference(t *testing.T) {
	t.Parallel()
	for _, imported := range []bool{false, true} {
		t.Run(fmt.Sprintf("native import=%t", imported), func(t *testing.T) {
			t.Parallel()
			rig := newTaskWorkflowRig(t)
			project := legionProjectOf(rig.issue.Key)
			setDefaultRepository(t, rig.handler, project, "acme/widgets")
			if imported {
				created := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues", map[string]any{
					"project": project, "external": "acme/widgets#73",
				}, "alice")
				rig.issue.Key = decodeBody[model.Issue](t, wantStatus(t, "import the native external reference", created, http.StatusCreated)).Key
			} else {
				wantStatus(t, "add a link indistinguishable from a native import in the current issue", rig.call(t, http.MethodPatch, "", tourPerson("alice"), map[string]any{
					"external_links": []map[string]string{{"url": "https://github.com/acme/widgets/issues/73", "kind": "github_issue"}},
				}), http.StatusOK)
			}
			got := readOriginalPullWorkflow(t, rig)
			if got.Plan != nil || len(got.PullRequests) != 0 {
				t.Fatalf("reading an unplanned issue selected a plan or assigned work: %+v", got)
			}
			ref := got.OpeningGitHubReference
			if imported {
				if ref == nil || ref.Repository != "acme/widgets" || ref.Number != 73 {
					t.Fatalf("default planner input = %+v, want original GitHub import acme/widgets#73", ref)
				}
				seedExec(t, rig.database, "reproduce a native import from before the typed creation fact", `
					update events set payload = payload - 'opening_github_reference' where issue_key = $1 and type = 'issue.created'`,
					rig.issue.Key)
				writeHead(t, rig.database, "acme/widgets", 73, taskWorkflowHead, "open", rig.issue.Key)
				seedExec(t, rig.database, "store the exact pull request's existing repository proof", `
					insert into merge_bot_pull_request_claims (repo, number, head_sha, updated_at, body_issue_key, head_in_repo)
					select repo, number, head_sha, event_at, $1, true from pull_request_heads
					where repo = 'acme/widgets' and number = 73`, rig.issue.Key)
				legacy := readOriginalPullWorkflow(t, rig)
				if p := legacy.OpeningPullRequest; p == nil || p.Repository != "acme/widgets" || p.Number != 73 {
					t.Fatalf("older import with stored pull evidence = %+v, want original acme/widgets#73", legacy)
				}
			} else if ref != nil {
				t.Fatalf("linking an existing issue created default planner input %+v", ref)
			}
		})
	}
}

func TestUnplannedWorkflowKeepsOnlyItsAttributedProtectedDelivery(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	const repo = "acme/widgets"
	setDefaultRepository(t, rig.handler, legionProjectOf(rig.issue.Key), repo)
	seedExec(t, rig.database, "record the repository's protected default branch", `
		insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, repo, taskWorkflowHead)
	other := rig.routeTour.issue(t)
	recordMerge(t, rig.database, repo, 73, rig.issue.Key, "main")
	recordMerge(t, rig.database, repo, 74, other.Key, "main")
	current := readOriginalPullWorkflow(t, rig)
	if current.Plan != nil || len(current.PullRequests) != 1 {
		t.Fatalf("unplanned workflow should have one original delivery: %+v", current)
	}
	pull := current.PullRequests[0]
	if pull.Repository != repo || pull.Number != 73 || !pull.Protected || pull.Merge == "" {
		t.Fatalf("expected protected delivery of the original pull request %s#73, got %+v", repo, pull)
	}
}

func TestLegacyImplementerCanReadItsRecordedMergeBeforeAndAfterWorkflowImport(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	const repository, branch, claim = "acme/widgets", "legion/work", "legion-example-implementer"
	const unassignedBranch = "legion/unassigned"
	setDefaultRepository(t, rig.handler, legionProjectOf(rig.issue.Key), repository)
	team := activateTaskTeam(t, rig)
	other := rig.routeTour.issue(t)
	writeHead(t, rig.database, repository, 73, headCommit, "open", rig.issue.Key)
	recordMerge(t, rig.database, repository, 74, rig.issue.Key, "integration")
	recordMerge(t, rig.database, repository, 75, other.Key, "main")
	verifyFixturePullRepository(t, rig.database, repository, 73)
	verifyFixturePullRepository(t, rig.database, repository, 74)
	reads := serveOriginalPull(t, rig, http.StatusInternalServerError, "")
	worker := rig.worker(t, "session-legacy-implementer")
	unassigned := rig.worker(t, "session-legacy-no-pull")
	type snapshot struct {
		PullRequests []originalPullSnapshot `json:"pull_requests"`
		Legacy       []struct {
			Claim      string `json:"claim"`
			Launch     int64  `json:"launch"`
			Repository string `json:"repository"`
			Number     int    `json:"number"`
			Branch     string `json:"branch"`
			Head       string `json:"head"`
		} `json:"legacy_merged_pulls"`
	}
	read := func(actor tourCaller) snapshot {
		t.Helper()
		return decodeBody[snapshot](t, wantStatus(t, "read the current workflow",
			rig.call(t, http.MethodGet, "/workflow", actor, nil), http.StatusOK))
	}
	if got := read(worker); len(got.Legacy) != 0 {
		t.Fatalf("read legacy merge evidence without the imported launch: %+v", got.Legacy)
	}
	importID, planID := uuid.NewString(), uuid.NewString()
	checkImportReceipt(t, rig.call(t, http.MethodPut, "/workflow/import", rig.daemon, map[string]any{
		"import_id": importID,
		"plan": map[string]any{"id": planID, "source": "default", "generation": 1,
			"tasks": []map[string]any{
				{"id": "build", "role": "implementer", "merges": false},
				{"id": "unassigned", "role": "implementer", "merges": false},
			}},
		"attempts": []map[string]any{
			{"id": uuid.NewString(), "task": "build", "team_run": team, "current": true,
				"launches": []map[string]any{{"number": 1, "session": worker.Token, "binding_id": uuid.NewString(),
					"agent_key": claim,
					"placement": map[string]any{"workspace": "issue", "place_key": branch,
						"repository": repository, "pull_request": 73}}}},
			{"id": uuid.NewString(), "task": "unassigned", "team_run": team, "current": true,
				"launches": []map[string]any{{"number": 2, "session": unassigned.Token, "binding_id": uuid.NewString(),
					"agent_key": "legion-unassigned-implementer",
					"placement": map[string]any{"workspace": "worktree", "place_key": unassignedBranch,
						"repository": repository}}}},
		},
	}), importID, planID, 1)
	before := read(worker)
	if len(before.Legacy) != 1 || len(before.PullRequests) != 1 || before.PullRequests[0].Number != 73 {
		t.Fatalf("expected only the assigned pull in both workflow views: %+v", before)
	}
	pending := before.Legacy[0]
	if pending.Claim != claim || pending.Launch != 1 || pending.Repository != repository ||
		pending.Number != 73 || pending.Branch != branch || pending.Head != "" {
		t.Fatalf("the assigned pull must be visible without a verified merge head: %+v", pending)
	}
	recordMerge(t, rig.database, repository, 73, rig.issue.Key, "main")
	verifyFixturePullRepository(t, rig.database, repository, 73)
	after := read(worker)
	if len(after.Legacy) != 1 || len(after.PullRequests) != 1 || after.PullRequests[0].Number != 73 {
		t.Fatalf("readback of the exact launch added unrelated delivery or omitted the merge: %+v", after)
	}
	legacy := after.Legacy[0]
	if legacy.Claim != claim || legacy.Launch != 1 || legacy.Repository != repository ||
		legacy.Number != 73 || legacy.Branch != branch || legacy.Head != headCommit {
		t.Fatalf("the launch got a different merge: %+v", legacy)
	}
	if unrelated := read(rig.worker(t, "session-another-implementer")); len(unrelated.Legacy) != 0 {
		t.Fatalf("another session got the original launch's merge: %+v", unrelated.Legacy)
	}
	recordMerge(t, rig.database, repository, 76, rig.issue.Key, "main")
	seedExec(t, rig.database, "record a single exact branch match without a launch assignment",
		`update pull_request_heads set head_ref = $3 where repo = $1 and number = $2`,
		repository, 76, unassignedBranch)
	verifyFixturePullRepository(t, rig.database, repository, 76)
	if got := read(unassigned); len(got.Legacy) != 0 || len(got.PullRequests) != 1 || got.PullRequests[0].Number != 73 {
		t.Fatalf("an unnumbered launch inherited a merge or changed native delivery: %+v", got)
	}
	if reads.Load() != 0 {
		t.Fatalf("reading the stored merge used the provider %d times", reads.Load())
	}
}

func TestOpeningPullDefaultChecksUseTheSingleBoundSubject(t *testing.T) {
	t.Parallel()
	rig := newTaskWorkflowRig(t)
	const repo = "acme/widgets"
	project := legionProjectOf(rig.issue.Key)
	rig.serveRepositoryRead(repo)
	setDefaultRepository(t, rig.handler, project, repo)
	var issueReads atomic.Int64
	rig.github.answer(http.MethodGet, "/repos/acme/widgets/issues/73", func(w http.ResponseWriter, _ *http.Request) {
		issueReads.Add(1)
		fmt.Fprint(w, `{"number":73,"repository_url":"https://api.github.com/repos/acme/widgets","pull_request":{"url":"https://api.github.com/repos/acme/widgets/pulls/73"}}`)
	})
	unread := serveOriginalPull(t, rig, http.StatusNotFound, "")
	importBody := map[string]any{"project": project, "external": "acme/widgets#73"}
	created := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues", importBody, "alice")
	rig.issue.Key = decodeBody[model.Issue](t, wantStatus(t, "import the pull request while its head is unreadable", created, http.StatusCreated)).Key
	if issueReads.Load() != 1 || unread.Load() != 1 {
		t.Fatalf("the import issued %d GitHub issue reads and %d pull request reads, want one of each", issueReads.Load(), unread.Load())
	}
	waiting := readOriginalPullWorkflow(t, rig)
	if waiting.OpeningGitHubReference == nil || waiting.OpeningGitHubReference.Kind != "" || waiting.OpeningPullRequest != nil || waiting.Plan != nil {
		t.Fatalf("unread opening pull request yielded an ordinary default or selected work: %+v", waiting)
	}
	seedExec(t, rig.database, "reproduce an import from before the typed creation fact", `
		update events set payload = payload - 'opening_github_reference' where issue_key = $1 and type = 'issue.created'`,
		rig.issue.Key)
	calls := serveOriginalPull(t, rig, http.StatusOK, repo)
	stored := readOriginalPullWorkflow(t, rig)
	if stored.OpeningPullRequest != nil || calls.Load() != 0 || issueReads.Load() != 1 || unread.Load() != 1 {
		t.Fatalf("a workflow read retried the provider or returned unrecorded evidence: %+v, issue reads=%d, pull reads=%d",
			stored, issueReads.Load(), calls.Load())
	}
	retried := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues", importBody, "alice")
	reopened := decodeBody[model.Issue](t, wantStatus(t, "resolve the original issue by retrying the authorized import", retried, http.StatusOK))
	if reopened.Key != rig.issue.Key || calls.Load() != 1 || issueReads.Load() != 2 {
		t.Fatalf("retry returned %s with %d issue reads and %d pull requests, want %s with one new read of each",
			reopened.Key, issueReads.Load(), calls.Load(), rig.issue.Key)
	}
	var typedCreation bool
	if err := rig.database.Pool.QueryRow(t.Context(), `select payload ? 'opening_github_reference' from events
		where issue_key = $1 and type = 'issue.created'`, rig.issue.Key).Scan(&typedCreation); err != nil || typedCreation {
		t.Fatalf("retry rewrote issue.created: typed=%t, err=%v", typedCreation, err)
	}
	ready := readOriginalPullWorkflow(t, rig)
	if p := ready.OpeningPullRequest; p == nil || p.Repository != repo || p.Number != 73 || ready.Plan != nil || len(ready.PullRequests) != 0 {
		t.Fatalf("unplanned workflow = %+v, want the verified opening pull request as input to the plan holder", ready)
	}
	id := uuid.NewString()
	wantStatus(t, "select the check-only default", rig.call(t, http.MethodPut, "/plans/"+id, rig.daemon, map[string]any{
		"source": "default", "generation": 1,
		"tasks": []map[string]any{
			{"id": "test", "role": "tester"},
			{"id": "review", "role": "reviewer"},
			{"id": "acceptance", "role": "acceptance", "needs": []string{"test", "review"}, "repository": repo, "pull_request": 73, "merges": true},
		},
	}), http.StatusOK)
	readCount, issueCount := calls.Load(), issueReads.Load()
	selected := readOriginalPullWorkflow(t, rig)
	if selected.Plan == nil || selected.Plan.ID != id || len(selected.PullRequests) != 1 || selected.OpeningPullRequest == nil {
		t.Fatalf("selected default = %+v, want one bound pull request shared by its checks", selected)
	}
	for _, role := range []string{"test", "review"} {
		team := uuid.NewString()
		attempt := rig.take(t, role, team)
		body := map[string]any{
			"team_run": team, "session": rig.worker(t, "session-"+role).Token,
			"binding_id": uuid.NewString(), "readiness_revision": rig.launchRevision(t, attempt),
			"repository": "acme/unrelated", "pull_request": 73,
		}
		path := "/runs/" + attempt + "/launches/1"
		wantStatus(t, "refuse checkout of a similarly numbered pull request in another repository",
			rig.call(t, http.MethodPut, path, rig.daemon, body), http.StatusConflict)
		if calls.Load() != readCount || issueReads.Load() != issueCount {
			t.Fatalf("the workflow read, take or refused %s confirmation contacted GitHub", role)
		}
		delete(body, "repository")
		delete(body, "pull_request")
		result := decodeBody[report.Confirmation](t, wantStatus(t, "confirm the default check at the bound pull request",
			rig.call(t, http.MethodPut, path, rig.daemon, body), http.StatusOK))
		repositoryID, pullID := testPullIDs(repo, 73)
		if p := result.Placement; p == nil || p.Repository != repo || p.PullRequest != 73 || p.Revision != taskWorkflowHead ||
			p.RepositoryID != repositoryID || p.PullID != pullID {
			t.Fatalf("%s placement = %+v, want %s#73 at %s with ids %d/%d", role, p, repo, taskWorkflowHead, repositoryID, pullID)
		}
		if role == "review" {
			readCount++
		}
		if calls.Load() != readCount || issueReads.Load() != issueCount {
			t.Fatalf("%s confirmation used %d issue reads and %d pull reads, want %d and %d",
				role, issueReads.Load(), calls.Load(), issueCount, readCount)
		}
	}
}

func TestOpeningPullDefaultRefusesAReplacementAtTheSameHead(t *testing.T) {
	t.Parallel()
	t.Run("shorthand", func(t *testing.T) {
		testOpeningPullDefaultRefusesAReplacement(t, "acme/widgets#73")
	})
	t.Run("explicit pull URL", func(t *testing.T) {
		testOpeningPullDefaultRefusesAReplacement(t, "https://github.com/acme/widgets/pull/73")
	})
}

func testOpeningPullDefaultRefusesAReplacement(t *testing.T, external string) {
	t.Helper()
	rig := newTaskWorkflowRig(t)
	const repo = "acme/widgets"
	const number = 73
	repositoryID, pullID := testPullIDs(repo, number)
	project := legionProjectOf(rig.issue.Key)
	rig.serveRepositoryRead(repo)
	setDefaultRepository(t, rig.handler, project, repo)
	rig.github.answer(http.MethodGet, "/repos/acme/widgets/issues/73", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"number":73,"repository_url":"https://api.github.com/repos/acme/widgets","pull_request":{"url":"https://api.github.com/repos/acme/widgets/pulls/73"}}`)
	})
	calls := serveOriginalPull(t, rig, http.StatusOK, repo)
	imported := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": project, "external": external}, "alice")
	rig.issue.Key = decodeBody[model.Issue](t, wantStatus(t, "verify and import the opening pull", imported, http.StatusCreated)).Key
	if calls.Load() != 1 {
		t.Fatalf("the original import issued %d GitHub pull reads, want one", calls.Load())
	}
	wantStatus(t, "select the check-only default", rig.call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.daemon, map[string]any{
		"source": "default", "generation": 1,
		"tasks": []map[string]any{
			{"id": "review", "role": "reviewer"},
			{"id": "acceptance", "role": "acceptance", "needs": []string{"review"}, "repository": repo, "pull_request": number, "merges": true},
		},
	}), http.StatusOK)
	assertOpening := func() {
		t.Helper()
		answer := readOriginalPullWorkflow(t, rig)
		p := answer.OpeningPullRequest
		if p == nil || p.Repository != repo || p.Number != number || p.RepositoryID != repositoryID || p.PullID != pullID {
			t.Errorf("opening pull = %+v, want original %s#%d with immutable ids %d/%d", p, repo, number, repositoryID, pullID)
		}
	}
	assertOpening()
	team := uuid.NewString()
	attempt := rig.take(t, "review", team)
	path := "/runs/" + attempt + "/launches/1"
	body := map[string]any{
		"team_run": team, "session": rig.worker(t, "session-review").Token,
		"binding_id": uuid.NewString(), "readiness_revision": rig.launchRevision(t, attempt),
		"repository": repo, "pull_request": number, "revision": taskWorkflowHead,
	}
	for _, replacement := range []struct {
		repositoryID int64
		pullID       int64
	}{{repositoryID, pullID + 1}, {repositoryID + 1, pullID}} {
		seedExec(t, rig.database, "replace one observed immutable id but keep the name, number and head", `
			update pull_request_heads set pull_repository_id = $1, pull_request_id = $2
			where repo = $3 and number = $4 and head_sha = $5`,
			replacement.repositoryID, replacement.pullID, repo, number, taskWorkflowHead)
		observed, err := workflowstore.ReadTaskPullHead(t.Context(), rig.database.Pool, repo, number)
		if err != nil || observed.Head != taskWorkflowHead ||
			observed.RepositoryID != replacement.repositoryID || observed.PullRequestID != replacement.pullID {
			t.Fatalf("replacement at the exact head = %+v, error %v, want immutable ids %d/%d",
				observed, err, replacement.repositoryID, replacement.pullID)
		}
		assertOpening()
		wantStatus(t, "refuse to confirm a replacement pull at the same head",
			rig.call(t, http.MethodPut, path, rig.daemon, body), http.StatusConflict)
	}
	seedExec(t, rig.database, "restore the originally imported repository and pull ids", `
		update pull_request_heads set pull_repository_id = $1, pull_request_id = $2
		where repo = $3 and number = $4`, repositoryID, pullID, repo, number)
	unavailable := serveOriginalPull(t, rig, http.StatusServiceUnavailable, repo)
	wantStatus(t, "refuse to bind while GitHub cannot verify the original opening pull",
		rig.call(t, http.MethodPut, path, rig.daemon, body), http.StatusConflict)
	var launches int
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from workflow_run_launches
		where issue_key = $1 and run_id = $2`, rig.issue.Key, attempt).Scan(&launches); err != nil || launches != 0 || unavailable.Load() != 1 {
		t.Fatalf("unproved opening launch: rows=%d, provider reads=%d, query error=%v", launches, unavailable.Load(), err)
	}
	restored := serveOriginalPull(t, rig, http.StatusOK, repo)
	confirmed := decodeBody[report.Confirmation](t, wantStatus(t, "confirm the restored opening pull",
		rig.call(t, http.MethodPut, path, rig.daemon, body), http.StatusOK))
	if p := confirmed.Placement; p == nil || p.PullID != pullID || p.RepositoryID != repositoryID || p.Revision != taskWorkflowHead || restored.Load() != 1 {
		t.Fatalf("restored launch placement = %+v, provider reads=%d, want original ids %d/%d at %s and one read",
			p, restored.Load(), repositoryID, pullID, taskWorkflowHead)
	}
	unavailable = serveOriginalPull(t, rig, http.StatusServiceUnavailable, repo)
	replayed := decodeBody[report.Confirmation](t, wantStatus(t, "replay the same bound opening while GitHub is unavailable",
		rig.call(t, http.MethodPut, path, rig.daemon, body), http.StatusOK))
	if p := replayed.Placement; p == nil || *p != *confirmed.Placement || unavailable.Load() != 0 {
		t.Fatalf("opening launch replay changed placement to %+v or read GitHub %d times", p, unavailable.Load())
	}
}

func TestTaskWorkflowReadsTheReportedPullInItsOwnRepository(t *testing.T) {
	t.Parallel()
	rig := newTaskWorkflowRig(t)
	const originalRepo = "acme/widgets"
	const reportRepo = "acme/build"
	rig.serveRepositoryRead(originalRepo)
	rig.serveTaskPullIdentity(reportRepo, 73)
	setDefaultRepository(t, rig.handler, legionProjectOf(rig.issue.Key), originalRepo)
	wantStatus(t, "link both pull requests to the issue", rig.call(t, http.MethodPatch, "", tourPerson("alice"), map[string]any{
		"external_links": []map[string]string{
			{"url": "https://github.com/acme/widgets/pull/73"},
			{"url": "https://github.com/acme/build/pull/73"},
		},
	}), http.StatusOK)
	writeHead(t, rig.database, originalRepo, 73, taskWorkflowHead, "open", rig.issue.Key)
	writeHead(t, rig.database, reportRepo, 73, taskWorkflowHead, "open", rig.issue.Key)
	rig.setPlan(t, map[string]any{"id": "work", "role": "implementer", "repository": reportRepo})
	if got := readOriginalPullWorkflow(t, rig).PullRequests; len(got) != 0 {
		t.Fatalf("the links alone assigned pull requests: %+v", got)
	}
	team := uuid.NewString()
	attempt := rig.take(t, "work", team)
	worker := rig.worker(t, "session-implementer")
	binding := rig.confirm(t, attempt, team, worker)
	wantStatus(t, "report the task's pull request in the second repository", rig.submit(t, attempt, binding, worker, report.Facts{
		Summary: "Prepared the change", Verdict: "pass", Commit: taskWorkflowHead, Body: "{}",
		PullRequest: &report.ResultPullRequest{Repository: reportRepo, Number: 73},
	}), http.StatusOK)
	got := readOriginalPullWorkflow(t, rig).PullRequests
	if len(got) != 1 || got[0].Repository != reportRepo || got[0].Number != 73 || got[0].Head != taskWorkflowHead {
		t.Fatalf("task workflow exposes %+v, want only the reported pull request in %s", got, reportRepo)
	}
	seedExec(t, rig.database, "record the second repository's protected base",
		`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at) values ($1, 'main', $2, '{}', now())`,
		reportRepo, strings.Repeat("c", 40))
	seedExec(t, rig.database, "record the reported pull request merged from a fork", `
		update pull_request_heads set state = 'merged', merge_commit_sha = $2,
			verified_head_repository = 'a-fork/build', verified_repository_head_sha = head_sha,
			verified_repository_event_at = event_at
		where repo = $1 and number = 73`, reportRepo, strings.Repeat("c", 40))
	got = readOriginalPullWorkflow(t, rig).PullRequests
	if len(got) != 1 || got[0].Protected {
		t.Fatalf("reported fork-head pull request counted as protected delivery: %+v", got)
	}
	seedExec(t, rig.database, "record exact evidence of the head being in the source repository",
		`update pull_request_heads set verified_head_repository = repo where repo = $1 and number = 73`, reportRepo)
	got = readOriginalPullWorkflow(t, rig).PullRequests
	if len(got) != 1 || !got[0].Protected {
		t.Fatalf("same-repository protected merge was lost: %+v", got)
	}
}

func TestBoundOriginalPullKeepsItsCanonicalIssueOnAttributionRefresh(t *testing.T) {
	t.Parallel()
	rig := newTaskWorkflowRig(t)
	const repo = "acme/widgets"
	rig.serveRepositoryRead(repo)
	setDefaultRepository(t, rig.handler, legionProjectOf(rig.issue.Key), repo)
	writeHead(t, rig.database, repo, 73, taskWorkflowHead, "open", "")
	seedExec(t, rig.database, "seed exact repository evidence without any issue attribution", `
		with original as (
			update pull_request_heads set event_at = to_timestamp(1)
			where repo = $1 and number = 73 returning repo, number, head_sha, event_at
		)
		insert into merge_bot_pull_request_claims (repo, number, head_sha, updated_at, body_issue_key, head_in_repo)
		select repo, number, head_sha, event_at, '', true from original`,
		repo)
	readIssue := func() string {
		t.Helper()
		var key string
		if err := rig.database.Pool.QueryRow(t.Context(), `select coalesce(issue_key, '') from pull_request_heads
			where repo = $1 and number = 73`, repo).Scan(&key); err != nil {
			t.Fatalf("read the canonical issue of %s#73: %v", repo, err)
		}
		return key
	}
	if got := readIssue(); got != "" {
		t.Fatalf("the fixture already attributes the pull to %s", got)
	}
	rig.setPlan(t, map[string]any{"id": "review", "role": "reviewer", "repository": repo, "pull_request": 73})
	if got := readIssue(); got != rig.issue.Key {
		t.Fatalf("binding left the canonical pull attributed to %q, want %s", got, rig.issue.Key)
	}

	other := rig.routeTour.issue(t)
	setDefaultRepository(t, rig.handler, legionProjectOf(other.Key), repo)
	wantStatus(t, "link the bound pull from another issue", dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v2/issues/"+other.Key,
		map[string]any{"external_links": []map[string]string{{"url": "https://github.com/acme/widgets/pull/73"}}}, "alice"), http.StatusOK)
	calls := serveOriginalPull(t, rig, http.StatusOK, repo)
	if err := rig.served.deps.Attributor.RefreshPullRequestHead(t.Context(), rig.database.Pool, rig.served.deps.GitHub,
		rig.served.deps.Events, nil, repo, 73, time.Now()); err != nil {
		t.Fatalf("refresh the original pull through delivery: %v", err)
	}
	if got := readIssue(); calls.Load() != 1 || got != rig.issue.Key {
		t.Fatalf("the refreshed pull has issue %q after %d reads, want original issue %s after one read", got, calls.Load(), rig.issue.Key)
	}
}

func TestRejectedTaskPlanDoesNotAttributeTheObservedOriginalPull(t *testing.T) {
	t.Parallel()
	rig := newTaskWorkflowRig(t)
	const repo = "acme/widgets"
	setDefaultRepository(t, rig.handler, legionProjectOf(rig.issue.Key), repo)
	rig.setPlan(t, map[string]any{"id": "prior", "role": "reviewer"})
	prior := readOriginalPullWorkflow(t, rig)
	calls := serveOriginalPullWithBody(t, rig, http.StatusOK, repo, "Dispatch: "+rig.issue.Key)
	response := wantStatus(t, "refuse a change to the fixed plan group", rig.call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.daemon,
		map[string]any{
			"source": "default", "generation": 2, "plan_group": "default",
			"tasks": []map[string]any{{"id": "review", "role": "reviewer", "repository": repo, "pull_request": 73}},
		}), http.StatusBadRequest)
	if calls.Load() != 1 {
		t.Fatalf("refusal did not follow one observed GitHub read: reads=%d, body=%s", calls.Load(), response.Body)
	}
	var stored, bound, moved bool
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select exists(select from pull_request_heads where repo = $1 and number = 73),
		       exists(select from workflow_task_pull_requests where repo = $1 and number = 73),
		       exists(select from events where issue_key = $2 and type = 'issue.pull_request_attribution_changed')`,
		repo, rig.issue.Key).Scan(&stored, &bound, &moved); err != nil || stored || bound || moved {
		t.Fatalf("refused plan left a stored head=%t binding=%t attribution event=%t err=%v", stored, bound, moved, err)
	}
	if selected := readOriginalPullWorkflow(t, rig); selected.Plan.ID != prior.Plan.ID {
		t.Fatalf("refused plan changed the selected version from %s to %s", prior.Plan.ID, selected.Plan.ID)
	}
}

func TestDuplicateTaskPullRefusalNamesOnlyAVisibleBoundTask(t *testing.T) {
	t.Parallel()
	rig := newTaskWorkflowRig(t)
	const repo = "acme/widgets"
	project := legionProjectOf(rig.issue.Key)
	rig.serveRepositoryRead(repo)
	setDefaultRepository(t, rig.handler, project, repo)
	serveOriginalPull(t, rig, http.StatusOK, repo)
	rig.setPlan(t, map[string]any{"id": "original-review", "role": "reviewer", "repository": repo, "pull_request": 73})
	duplicate := func(owner taskWorkflowRig) string {
		t.Helper()
		return wantStatus(t, "refuse a second binding", owner.call(t, http.MethodPut, "/plans/"+uuid.NewString(), owner.daemon,
			map[string]any{
				"source": "default", "generation": 2,
				"tasks": []map[string]any{{"id": "replacement-review", "role": "reviewer", "repository": repo, "pull_request": 73}},
			}), http.StatusBadRequest).Body.String()
	}
	if body := duplicate(rig); !strings.Contains(body, "original-review") || !strings.Contains(body, rig.issue.Key) {
		t.Fatalf("duplicate refusal must name the visible bound task: %s", body)
	}
	other := rig.routeTour.issue(t)
	otherDaemon := outageByItsDaemon(t, rig.routeTour, legionProjectOf(other.Key), nil).As
	otherRig := taskWorkflowRig{routeTour: rig.routeTour, issue: other, daemon: otherDaemon}
	seedExec(t, rig.database, "make the original task's project private",
		`update projects set visibility = 'private' where key = $1`, project)
	if body := duplicate(otherRig); strings.Contains(body, "original-review") || strings.Contains(body, rig.issue.Key) {
		t.Fatalf("duplicate refusal exposed the private task or issue: %s", body)
	}
}

// Plan selection binds a pull request only with GitHub's ids of it (R34): a stored head holding
// none is read again, and a read that gives none leaves no binding and names why. The ids bind
// only under the repository id the issue's project recorded from GitHub's repository read when
// its default repository was written (ruling (a)); control: a project that recorded none binds
// nothing, though the read gives the ids.
func TestTaskPlanBindsAPullRequestOnlyWithGitHubsIDs(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name       string
		github     int
		unrecorded bool
		wantStatus int
		wantReason string
	}{
		{name: "the read gives the ids", github: http.StatusOK, wantStatus: http.StatusOK},
		{name: "the read fails", github: http.StatusNotFound, wantStatus: http.StatusBadRequest, wantReason: "needs GitHub's ids"},
		{name: "the project recorded no repository id", github: http.StatusOK, unrecorded: true, wantStatus: http.StatusBadRequest, wantReason: "recorded no GitHub repository id"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			rig := newTaskWorkflowRig(t)
			const repo = "acme/widgets"
			if !test.unrecorded {
				rig.serveRepositoryRead(repo)
			}
			setDefaultRepository(t, rig.handler, legionProjectOf(rig.issue.Key), repo)
			var recorded bool
			if err := rig.database.Pool.QueryRow(t.Context(), `select exists (select from project_repository_ids
				where project = $1 and repo = $2 and repository_id is not null)`, legionProjectOf(rig.issue.Key), repo).Scan(&recorded); err != nil {
				t.Fatal(err)
			}
			if recorded == test.unrecorded {
				t.Fatalf("the default repository write recorded a repository id = %t, want %t", recorded, !test.unrecorded)
			}
			at := time.Date(2026, 12, 1, 0, 30, 0, 0, time.UTC)
			seedExec(t, rig.database, "store a read head of the pull request holding no GitHub ids", `
				insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, event_at, checked_at,
					verified_head_repository, verified_repository_head_sha, verified_repository_event_at)
				values ($1, 73, $2, 'deps/x', 'main', 'open', $3, $3, $1, $2, $3)`, repo, taskWorkflowHead, at)
			rig.setPlan(t, map[string]any{"id": "prior", "role": "reviewer"})
			before := readOriginalPullWorkflow(t, rig)
			calls := serveOriginalPull(t, rig, test.github, repo)
			response := rig.call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.daemon, map[string]any{
				"source": "default", "generation": 2,
				"tasks": []map[string]any{{"id": "check", "role": "reviewer", "pull_request": 73}},
			})
			wantStatus(t, "select a plan naming a pull request whose stored head holds no ids", response, test.wantStatus)
			if calls.Load() == 0 {
				t.Fatal("plan selection bound a stored head holding no GitHub ids without reading them")
			}
			after := readOriginalPullWorkflow(t, rig)
			if test.wantStatus != http.StatusOK {
				if !strings.Contains(response.Body.String(), test.wantReason) || after.Plan.ID != before.Plan.ID || len(after.PullRequests) != 0 {
					t.Fatalf("a read without ids or a project without a recorded repository id bound the pull request or hid why (want %q): %s, %+v", test.wantReason, response.Body.String(), after)
				}
				return
			}
			var repositoryID, pullID int64
			if err := rig.database.Pool.QueryRow(t.Context(), `select coalesce(pull_repository_id, 0), coalesce(pull_request_id, 0)
				from pull_request_heads where repo = $1 and number = 73`, repo).Scan(&repositoryID, &pullID); err != nil {
				t.Fatal(err)
			}
			if wantRepository, wantPull := testPullIDs(repo, 73); repositoryID != wantRepository || pullID != wantPull {
				t.Fatalf("bound head holds ids %d/%d, want GitHub's %d/%d", repositoryID, pullID, wantRepository, wantPull)
			}
		})
	}
}

func TestAPlanThatBindsAPullRequestHoldsNoIssueWhileItWaitsForTheRepository(t *testing.T) {
	t.Parallel()
	rig := newTaskWorkflowRig(t)
	const repo = "acme/widgets"
	rig.serveRepositoryRead(repo)
	setDefaultRepository(t, rig.handler, legionProjectOf(rig.issue.Key), repo)
	serveOriginalPull(t, rig, http.StatusOK, repo)

	branchWriter, err := rig.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { _ = branchWriter.Rollback(context.Background()) })
	if _, err := branchWriter.Exec(t.Context(), `
		select pg_advisory_xact_lock(hashtextextended('dispatch.repository-default-branch:' || lower($1), 0))`, repo); err != nil {
		t.Fatalf("hold the repository as the write of its default branch does: %v", err)
	}
	request := rig.requestFor(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.daemon, map[string]any{
		"source": "default", "generation": 1,
		"tasks": []map[string]any{{"id": "check", "role": "reviewer", "pull_request": 73}},
	})
	handler, pid := oneConnectionHandler(t, rig.served.deps)
	answers := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answer := httptest.NewRecorder()
		handler.ServeHTTP(answer, request)
		answers <- answer
	}()
	if early, answered := storetest.WaitForQueuedBehind(t, branchWriter, pid, answers); answered {
		t.Fatalf("the plan's write did not wait for the repository: %d %s", early.Code, early.Body)
	}
	var headFree bool
	if err := branchWriter.QueryRow(t.Context(), `select pg_try_advisory_xact_lock(`+refs.PullRequestHeadLockKey+`) from (values ($2::bigint)) pr(number)`,
		repo, 73).Scan(&headFree); err != nil || !headFree {
		t.Fatalf("the pull request's lock is free while the plan's write waits = %t, %v; want true", headFree, err)
	}
	if err := store.LockOwner(t.Context(), branchWriter, store.IssueOwner(rig.issue.Key)); err != nil {
		t.Fatalf("take the plan's issue in the default branch's write, while the plan's write waits: %v", err)
	}
	if err := branchWriter.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "save the plan once the default branch is written", awaitResponse(t, answers), http.StatusOK)
}

func TestAPlanReservesTheCommitReadBeforeLockingItsIssue(t *testing.T) {
	t.Parallel()
	rig := newTaskWorkflowRig(t)
	ctx := t.Context()
	const repo = "acme/widgets"
	rig.serveRepositoryRead(repo)
	setDefaultRepository(t, rig.handler, legionProjectOf(rig.issue.Key), repo)
	originalReads := serveOriginalPull(t, rig, http.StatusOK, repo)

	commitWriter, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = commitWriter.Rollback(context.Background()) }()
	if _, err := commitWriter.Exec(ctx, `
		select pg_advisory_xact_lock(hashtextextended('dispatch.commit-pull-read:' || lower($1) || ':' || lower($2), 0))
	`, repo, taskWorkflowHead); err != nil {
		t.Fatalf("reserve the commit pull read: %v", err)
	}
	request := rig.requestFor(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.daemon, map[string]any{
		"source": "default", "generation": 1,
		"tasks": []map[string]any{{"id": "check", "role": "reviewer", "pull_request": 73}},
	})
	handler, pid := oneConnectionHandler(t, rig.served.deps)
	answers := make(chan *httptest.ResponseRecorder, 1)
	done := make(chan struct{})
	t.Cleanup(func() { testwait.ReceiveInCleanup(t, "the plan handler to exit", done) })
	go func() {
		defer close(done)
		answer := httptest.NewRecorder()
		handler.ServeHTTP(answer, request.WithContext(ctx))
		answers <- answer
	}()
	if early, answered := storetest.WaitForQueuedBehind(t, commitWriter, pid, answers); answered {
		t.Fatalf("the plan did not wait for the commit pull read: %d %s", early.Code, early.Body)
	}
	if originalReads.Load() == 0 {
		t.Fatal("the plan did not read the unknown original pull from GitHub")
	}
	if acquired, err := store.TryLockOwners(ctx, commitWriter, store.IssueOwner(rig.issue.Key)); err != nil || len(acquired) != 1 {
		t.Fatalf("the plan's issue must remain free while it waits for the commit read: acquired %v, error %v", acquired, err)
	}
	if err := commitWriter.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "save the plan once the commit read is released", awaitResponse(t, answers), http.StatusOK)
}

func TestPlanBindingAndParentPullRekeyAtTheSameHeadBothCommit(t *testing.T) {
	t.Parallel()
	rig := newTaskWorkflowRig(t)
	ctx := t.Context()
	const (
		fork         = "acme/widgets"
		parent       = "acme/parent"
		parentCase   = "Acme/Parent"
		originalPull = 73
		parentPull   = 84
		planBlock    = ":::plan_task{#check}\nReview the dependency update.\n:::\n"
	)
	rig.serveRepositoryRead(fork)
	setDefaultRepository(t, rig.handler, legionProjectOf(rig.issue.Key), fork)
	originalReads := serveOriginalPull(t, rig, http.StatusOK, fork)

	plan := createIssueDocument(t, rig.handler, rig.issue.Key, "plan.md", planBlock)
	planID := uuid.NewString()
	planPath := "/plans/" + planID
	planInput := func(version int, task map[string]any) map[string]any {
		return map[string]any{
			"source": "owner", "generation": 1, "artifact_id": plan.ID, "version": version,
			"tasks": []map[string]any{task},
		}
	}
	awaitSettled(t, rig.database, plan.ID)
	wantStatus(t, "select the original task graph", rig.call(t, http.MethodPut, planPath, rig.daemon,
		planInput(1, map[string]any{"id": "check", "role": "reviewer"})), http.StatusOK)
	draft := uploadDocument(t, rig.handler, "/api/v1/issues/"+rig.issue.Key, "plan.md", planBlock+"\nReview notes go here.\n")
	if draft.Artifact.ID != plan.ID || draft.Version.Number != 2 {
		t.Fatalf("upload returned %+v, want version 2 of plan document %s", draft, plan.ID)
	}
	awaitSettled(t, rig.database, plan.ID)

	seedExec(t, rig.database, "seed the original pull head without GitHub IDs", `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, event_at,
			verified_head_repository, verified_repository_head_sha, verified_repository_event_at)
		values ($1, $2, $3, 'deps/x', 'main', 'open', to_timestamp(1), $1, $3, to_timestamp(1))`,
		fork, originalPull, taskWorkflowHead)
	seedExec(t, rig.database, "seed the answered read both writers invalidate", `
		insert into commit_pull_reads (repo, sha, not_before, answered)
		values ($1, $2, now() + interval '1 hour', true)`, fork, taskWorkflowHead)

	parentURL := fmt.Sprintf("https://github.com/%s/pull/%d", parent, parentPull)
	spellings := []string{parent, parentCase}
	seedExec(t, rig.database, "seed both spellings of the separate parent pull", `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, event_at, url)
		select spelling, $2, $3, 'deps/rekey', 'main', 'open', to_timestamp(1), $4
		from unnest($1::text[]) spelling`, spellings, parentPull, taskWorkflowHead, parentURL)
	var dropped string
	if err := rig.database.Pool.QueryRow(ctx, `
		select repo from pull_request_heads where lower(repo) = $1 and number = $2 order by repo desc limit 1`,
		parent, parentPull).Scan(&dropped); err != nil {
		t.Fatalf("read the spelling the rekey drops: %v", err)
	}
	seedExec(t, rig.database, "credit the dropped spelling to the plan's issue", `
		update pull_request_heads set issue_key = $3, attribution_source = 'branch'
		where repo = $1 and number = $2`, dropped, parentPull, rig.issue.Key)
	parentID, parentPullID := testPullIDs(parent, parentPull)
	forkID, originalPullID := testPullIDs(fork, originalPull)
	for _, spelling := range spellings {
		rig.serveRepositoryRead(spelling)
		path := fmt.Sprintf("/repos/%s/pulls/%d", spelling, parentPull)
		rig.github.answer(http.MethodGet, path, func(w http.ResponseWriter, _ *http.Request) {
			WriteJSON(w, http.StatusOK, map[string]any{
				"id": parentPullID, "number": parentPull, "title": "Parent pull", "html_url": parentURL,
				"state": "open", "updated_at": time.Now().UTC(),
				"head": map[string]any{"ref": "deps/rekey", "sha": taskWorkflowHead,
					"repo": map[string]any{"id": forkID, "full_name": fork}},
				"base": map[string]any{"ref": "main", "repo": map[string]any{"id": parentID, "full_name": parent}},
			})
		})
		rig.github.answer(http.MethodGet, path+"/commits", func(w http.ResponseWriter, _ *http.Request) {
			WriteJSON(w, http.StatusOK, []any{})
		})
	}

	planConfig := rig.database.Pool.Config()
	planConfig.ConnConfig.RuntimeParams["lock_timeout"] = "10s"
	planConfig.ConnConfig.RuntimeParams["statement_timeout"] = "0"
	rekeyConfig := rig.database.Pool.Config()
	rekeyConfig.ConnConfig.RuntimeParams["lock_timeout"] = "5s"
	rekeyConfig.ConnConfig.RuntimeParams["statement_timeout"] = "0"
	var planSQLState atomic.Value
	planDeps := rig.served.deps
	planDeps.Logger = slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{
		ReplaceAttr: func(_ []string, attr slog.Attr) slog.Attr {
			if attr.Key == "sqlstate" {
				planSQLState.Store(attr.Value.String())
			}
			return attr
		},
	}))
	_, planHandler, planPID := oneConnectionServerOn(t, planDeps, planConfig)
	rekeyStore, rekeyPID := oneConnectionStoreOn(t, rekeyConfig)
	request := rig.requestFor(t, http.MethodPut, planPath, rig.daemon,
		planInput(2, map[string]any{"id": "check", "role": "reviewer", "pull_request": originalPull}))

	blocker, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = blocker.Rollback(context.Background()) }()
	if err := blocker.QueryRow(ctx, `select repo from pull_request_heads where repo = $1 and number = $2 for update`,
		fork, originalPull).Scan(nil); err != nil {
		t.Fatalf("hold the plan's original head row: %v", err)
	}
	planAnswer := make(chan *httptest.ResponseRecorder, 1)
	planDone := make(chan struct{})
	t.Cleanup(func() { testwait.ReceiveInCleanup(t, "the plan handler to exit", planDone) })
	go func() {
		defer close(planDone)
		answer := httptest.NewRecorder()
		planHandler.ServeHTTP(answer, request.WithContext(ctx))
		planAnswer <- answer
	}()
	if early, answered := storetest.WaitForQueuedBehind(t, blocker, planPID, planAnswer); answered {
		t.Fatalf("plan backend %d answered before waiting for its head row: %d %s", planPID, early.Code, early.Body)
	}
	if originalReads.Load() == 0 {
		t.Fatal("plan selection did not read the unidentified original pull from GitHub")
	}
	if taken, err := store.TryLockOwners(ctx, blocker, store.IssueOwner(rig.issue.Key)); err != nil || len(taken) != 0 {
		t.Fatalf("plan backend %d must already hold issue %s while waiting for its head row, probe acquired %v with error %v",
			planPID, rig.issue.Key, taken, err)
	}
	var sharedEvidence bool
	if err := blocker.QueryRow(ctx, `
		select exists (select from pg_locks where pid = $1 and locktype = 'advisory' and objsubid = 2
			and classid = hashtext('dispatch-delivery-evidence-deployment')::oid and objid = 0
			and mode = 'ShareLock' and granted)`, planPID).Scan(&sharedEvidence); err != nil || !sharedEvidence {
		t.Fatalf("plan backend %d must hold shared delivery evidence for an unchanged graph, held=%t error=%v",
			planPID, sharedEvidence, err)
	}

	rekeyAnswer := make(chan error, 1)
	rekeyDone := make(chan struct{})
	t.Cleanup(func() { testwait.ReceiveInCleanup(t, "the parent rekey to exit", rekeyDone) })
	go func() {
		defer close(rekeyDone)
		deps := rig.served.deps
		rekeyAnswer <- deps.Attributor.RefreshPullRequestHead(ctx, rekeyStore.Pool, deps.GitHub, deps.Events,
			nil, dropped, parentPull, time.Now())
	}()
	if early, answered := storetest.WaitForQueuedBehindBackend(t, rig.database, planPID, rekeyPID, rekeyAnswer); answered {
		t.Fatalf("parent rekey backend %d answered before waiting behind plan backend %d: %v", rekeyPID, planPID, early)
	}
	var rekeyWaitsForAdvisory bool
	if err := blocker.QueryRow(ctx, `
		with expected as (
			select hashtextextended('dispatch.commit-pull-read:' || lower($2) || ':' || lower($3), 0) as key
		)
		select exists (
			select from pg_locks, expected where pid = $1 and locktype = 'advisory' and not granted
			and objsubid = 1 and classid = ((key >> 32) & 4294967295)::oid and objid = (key & 4294967295)::oid
		)`, rekeyPID, fork, taskWorkflowHead).Scan(&rekeyWaitsForAdvisory); err != nil {
		t.Fatalf("read the rekey backend's waiting lock: %v", err)
	}
	if err := blocker.Rollback(ctx); err != nil {
		t.Fatalf("release the plan's original head row: %v", err)
	}
	answer := awaitResponse(t, planAnswer)
	rekeyErr := testwait.Receive(t, "the parent rekey after releasing the plan's head row", rekeyAnswer)
	planCode, _ := planSQLState.Load().(string)
	rekeyCode := ""
	if databaseErr := store.ReadSQLState(rekeyErr).PgError(); databaseErr != nil {
		rekeyCode = databaseErr.Code
	}
	for _, code := range []string{planCode, rekeyCode} {
		if code == pgerrcode.DeadlockDetected || code == pgerrcode.LockNotAvailable {
			t.Fatalf("plan binding and parent rekey could not both commit at the shared head: plan HTTP %d SQLSTATE %q, parent rekey SQLSTATE %q (%v)",
				answer.Code, planCode, rekeyCode, rekeyErr)
		}
	}
	selected := decodeBody[model.PlanRecord](t, wantStatus(t, "save the plan binding after releasing its head row", answer, http.StatusOK))
	if selected.ID != planID || selected.Version == nil || *selected.Version != 2 {
		t.Fatalf("plan write answered %+v, want version 2 of %s", selected, planID)
	}
	if rekeyErr != nil {
		t.Fatalf("refresh the parent pull after releasing the plan's head row: %v", rekeyErr)
	}
	if !rekeyWaitsForAdvisory {
		t.Fatalf("parent rekey backend %d did not wait for the commit's advisory lock", rekeyPID)
	}
	var boundIssue, boundTask string
	var boundRepoID, boundPullID int64
	if err := rig.database.Pool.QueryRow(ctx, `
		select p.issue_key, s.task_id, p.original_repository_id, p.original_pull_request_id
		from workflow_task_pull_requests p
		join workflow_task_slots s on s.issue_key = p.issue_key and s.task_key = p.task_key
		where p.repo = $1 and p.number = $2`, fork, originalPull).
		Scan(&boundIssue, &boundTask, &boundRepoID, &boundPullID); err != nil {
		t.Fatalf("read the selected plan's binding of %s#%d: %v", fork, originalPull, err)
	}
	if boundIssue != rig.issue.Key || boundTask != "check" || boundRepoID != forkID || boundPullID != originalPullID {
		t.Fatalf("binding = %s/%s with IDs %d/%d, want %s/check with IDs %d/%d",
			boundIssue, boundTask, boundRepoID, boundPullID, rig.issue.Key, forkID, originalPullID)
	}
	var parentRows int
	var surviving, parentHeadRepo string
	if err := rig.database.Pool.QueryRow(ctx, `
		select count(*), coalesce(min(repo), ''), coalesce(min(head_repo), '')
		from pull_request_heads where lower(repo) = $1 and number = $2`, parent, parentPull).
		Scan(&parentRows, &surviving, &parentHeadRepo); err != nil || parentRows != 1 ||
		surviving == dropped || parentHeadRepo != fork {
		t.Fatalf("parent rekey left %d rows, repo %q, head repo %q, error %v, want only the surviving spelling with head repo %q",
			parentRows, surviving, parentHeadRepo, err, fork)
	}
}
