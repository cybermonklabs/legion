package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/githubtest"
)

const (
	preparedPullRoute     = "/workflow/prepared-pull-check"
	preparedFixtureRepo   = "acme/widgets"
	preparedFixtureHead   = "d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0"
	preparedMovedHead     = "4040404040404040404040404040404040404040"
	preparedFixtureI      = "1111111111111111111111111111111111111111"
	preparedFixtureR      = "2222222222222222222222222222222222222222"
	preparedFixtureWorkR  = "3333333333333333333333333333333333333333"
	preparedChangedInput  = "6666666666666666666666666666666666666666"
	preparedInstallToken  = "ghs_prepared_installation"
	preparedContentsToken = "ghs_prepared_contents"
)

func init() { addTourSteps("prepared-pull-check", preparedPullTourSteps) }

func preparedPullTourSteps() []tourStep {
	return []tourStep{{
		Method: http.MethodPost, Pattern: "/issues/{key}" + preparedPullRoute, Status: http.StatusOK,
		Setup: func(t *testing.T, tour *routeTour) tourRequest {
			issue := tour.issue(t)
			request := outageByItsDaemon(t, tour, legionProjectOf(issue.Key), preparedPullBody(issue.Key))
			request.Path["key"] = issue.Key
			return request
		},
		Missing: []tourMissing{{Param: "key", Value: "NOPE-404", Code: apicode.IssueNotFound}},
	}}
}

func preparedPullBody(issue string) map[string]any {
	return map[string]any{
		"repository": preparedFixtureRepo, "branch": "legion/" + issue + ".d", "task": "d", "generation": 1, "attempt": 1,
		"inputs": map[string]string{"r": preparedFixtureR, "work:r": preparedFixtureWorkR, "i": preparedFixtureI},
	}
}

// preparedRepositoryID is GitHub's id of preparedFixtureRepo as servePreparedPullGitHub's repository
// read answers it and its scoped token mint names it.
const preparedRepositoryID int64 = 11

// preparedRepositoryIDOf is GitHub's id of repo in the prepared pull fake: preparedRepositoryID for
// preparedFixtureRepo, and the fixtures' id (testPullIDs) of any other repository.
func preparedRepositoryIDOf(repo string) int64 {
	if strings.EqualFold(repo, preparedFixtureRepo) {
		return preparedRepositoryID
	}
	id, _ := testPullIDs(repo, 0)
	return id
}

// servePreparedRepositoryRead answers GitHub's repository read of preparedFixtureRepo with
// preparedRepositoryID through the fake's installation and token, so a later write of it as a
// project's default repository records that id for the project, as production does
// (recordProjectRepository): only then is a pull of it credited to the project's issue.
func servePreparedRepositoryRead(rig taskWorkflowRig) {
	const repositoryPath = "/repos/" + preparedFixtureRepo
	rig.github.answer(http.MethodGet, repositoryPath+"/installation", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-tour","permissions":{"contents":"read","pull_requests":"read"}}`)
	})
	rig.github.answer(http.MethodPost, "/app/installations/77/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":%q,"expires_at":%q,"permissions":{"contents":"read","pull_requests":"read"}}`,
			preparedInstallToken, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
	})
	rig.github.answer(http.MethodGet, repositoryPath, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"id":%d,"full_name":%q,"default_branch":"main"}`, preparedRepositoryID, preparedFixtureRepo)
	})
}

func TestPreparedPullCheckRoute(t *testing.T) {
	t.Parallel()
	rig := newTaskWorkflowRig(t)
	project := legionProjectOf(rig.issue.Key)
	branch := "legion/" + rig.issue.Key + ".d"
	servePreparedRepositoryRead(rig)
	setDefaultRepository(t, rig.handler, project, preparedFixtureRepo)
	call := func(t *testing.T, body map[string]any, status int, reason string) {
		t.Helper()
		response := wantStatus(t, "check the prepared pull", rig.call(t, http.MethodPost, preparedPullRoute, rig.daemon, body), status)
		if status != http.StatusOK {
			return
		}
		answer := decodeBody[preparedPullCheckResult](t, response)
		if answer.Reason != reason || (answer.Pull != nil) != (reason == "prepared") {
			t.Errorf("prepared pull answer = %s, want reason %q and pull only on success", response.Body, reason)
		}
		if answer.Pull != nil && *answer.Pull != (preparedPull{Repository: preparedFixtureRepo, Number: 47, Branch: branch, Head: preparedFixtureHead, BaseRef: "main"}) {
			t.Fatalf("prepared pull = %+v, want acme/widgets#47 at %s on %s targeting main", answer.Pull, preparedFixtureHead, branch)
		}
	}
	call(t, preparedPullBody(rig.issue.Key), http.StatusOK, "plan_missing")
	plan := createIssueDocument(t, rig.handler, rig.issue.Key, "plan.md", "A legacy plan.")
	awaitSettled(t, rig.database, plan.ID)
	legacyPlan := func(generation int) map[string]any {
		return map[string]any{
			"source": "owner", "artifact_id": plan.ID, "version": 1, "generation": generation,
			"tasks": []map[string]any{
				{"id": "i", "steps": []string{"implementer"}},
				{"id": "r", "steps": []string{"reviewer"}, "needs": []string{"i"}},
				{"id": "d", "steps": []string{"reviewer:reviewer-2"}, "needs": []string{"r"}},
			},
		}
	}
	wantStatus(t, "record legacy plan version one", rig.call(t, http.MethodPut, "/plans/"+uuid.NewString(), rig.daemon, legacyPlan(1)), http.StatusOK)
	eventAt := time.Now().UTC().Truncate(time.Second)
	allInputs := []string{preparedFixtureI, preparedFixtureR, preparedFixtureWorkR}
	for _, tc := range []struct {
		name, reason      string
		status            int
		fields            map[string]any
		github            preparedPullGitHubCase
		compares          []string
		lists             int32
		named             int32
		stored            bool
		linkedAway        bool
		linkDuringCompare bool
		omit              string
	}{
		{name: "no_open_pull", reason: "pull_missing", github: preparedPullGitHubCase{noPull: true}, lists: 1},
		{name: "two_open_pulls_ignore_expected_number", reason: "pull_ambiguous", fields: map[string]any{"number": 47}, github: preparedPullGitHubCase{second: true}, lists: 1},
		{name: "expected_number_mismatch", reason: "pull_mismatch", fields: map[string]any{"number": 40}, lists: 1},
		{name: "closed_expected_pull_cannot_be_replaced_at_the_same_head", reason: "pull_mismatch", fields: map[string]any{"number": 47, "head": preparedFixtureHead}, github: preparedPullGitHubCase{replacement: true}, lists: 1},
		{name: "expected_head_mismatch", reason: "pull_mismatch", fields: map[string]any{"head": preparedMovedHead}, lists: 1},
		{name: "wrong_issue_repository", reason: "repository_mismatch", fields: map[string]any{"repository": "acme/other"}},
		{name: "other_issue_branch", reason: "branch_not_owned", fields: map[string]any{"branch": "legion/OTHER-1.d"}},
		{name: "other_task_branch", reason: "branch_not_owned", fields: map[string]any{"branch": "legion/" + rig.issue.Key + ".r"}},
		{name: "stale_generation", reason: "plan_mismatch", fields: map[string]any{"generation": 2}},
		{name: "missing_task", reason: "plan_mismatch", fields: map[string]any{"task": "gone"}},
		{name: "empty_inputs", status: http.StatusBadRequest, fields: map[string]any{"inputs": map[string]string{}}},
		{name: "omitted_attempt", status: http.StatusBadRequest, omit: "attempt"},
		{name: "null_attempt", status: http.StatusBadRequest, fields: map[string]any{"attempt": nil}},
		{name: "negative_attempt", status: http.StatusBadRequest, fields: map[string]any{"attempt": -1}},
		{name: "empty_expected_head", status: http.StatusBadRequest, fields: map[string]any{"head": ""}},
		{name: "null_expected_number", status: http.StatusBadRequest, fields: map[string]any{"number": nil}},
		{name: "zero_input_sha", status: http.StatusBadRequest, fields: map[string]any{"inputs": map[string]string{"r": strings.Repeat("0", 40)}}},
		{name: "fork_with_same_ref", reason: "pull_missing", github: preparedPullGitHubCase{headRepo: "acme/fork"}, lists: 1},
		{name: "wrong_base_repository", reason: "pull_unavailable", github: preparedPullGitHubCase{baseRepo: "acme/other"}, lists: 1},
		{name: "unread_list", reason: "pull_unavailable", github: preparedPullGitHubCase{listDenied: true}, lists: 1},
		{name: "incomplete_pagination", reason: "pull_unavailable", github: preparedPullGitHubCase{incomplete: true}, lists: 1},
		{name: "different_issue_attribution", reason: "pull_not_owned", linkedAway: true, lists: 1, named: 1},
		{name: "changed_supplied_input", reason: "input_missing", fields: map[string]any{"inputs": map[string]string{"i": preparedFixtureI, "r": preparedChangedInput, "work:r": preparedFixtureWorkR}}, compares: []string{preparedFixtureI, preparedChangedInput}, lists: 1, named: 1},
		{name: "missing_input_on_pull", reason: "input_missing", github: preparedPullGitHubCase{missing: preparedFixtureWorkR}, compares: allInputs, lists: 1, named: 1},
		{name: "unread_input_comparison", reason: "input_unavailable", github: preparedPullGitHubCase{denied: preparedFixtureR}, compares: allInputs[:2], lists: 1, named: 1},
		{name: "head_moves_during_comparison", reason: "pull_changed", github: preparedPullGitHubCase{move: true}, compares: allInputs, lists: 2, named: 1},
		{name: "listed_only", reason: "prepared", compares: allInputs, lists: 2, named: 2},
		{name: "zero_attempt_with_exact_expectations", reason: "prepared", fields: map[string]any{"attempt": 0, "number": 47, "head": preparedFixtureHead}, compares: allInputs, lists: 2, named: 2},
		{name: "stored_and_listed", reason: "prepared", stored: true, compares: allInputs, lists: 2, named: 2},
		{name: "stored_does_not_hide_another_open_pull", reason: "pull_ambiguous", stored: true, github: preparedPullGitHubCase{second: true}, lists: 1},
		{name: "stored_does_not_override_current_head", reason: "pull_changed", stored: true, github: preparedPullGitHubCase{head: preparedMovedHead}, lists: 1},
		{
			name: "stored_pull_loses_attribution_during_comparison", reason: "pull_not_owned",
			fields: map[string]any{"number": 47, "head": preparedFixtureHead},
			stored: true, linkDuringCompare: true, compares: allInputs, lists: 2, named: 2,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.stored {
				issue := rig.issue.Key
				if err := delivery.UpsertPullRequestHead(t.Context(), rig.database.Pool, nil, delivery.PullRequestHead{
					Repo: preparedFixtureRepo, Number: 47, HeadSHA: preparedFixtureHead, HeadRef: branch, BaseRef: "main", State: "open",
					PullRepositoryID: preparedRepositoryID, PullRequestID: testPullID(preparedRepositoryID, 47),
					IssueKey: &issue, AttributionComplete: true, AttributionSource: "branch", VerifiedHeadRepository: preparedFixtureRepo,
					EventAt: &eventAt, CheckedAt: &eventAt, URL: "https://github.com/acme/widgets/pull/47",
				}); err != nil {
					t.Fatal(err)
				}
			}
			if tc.linkedAway {
				other := rig.routeTour.issue(t)
				setDefaultRepository(t, rig.handler, legionProjectOf(other.Key), preparedFixtureRepo)
				link := func(links []map[string]string) {
					t.Helper()
					response := dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v2/issues/"+other.Key,
						map[string]any{"external_links": links}, "alice")
					wantStatus(t, "set the other issue's pull link", response, http.StatusOK)
				}
				link([]map[string]string{{"url": "https://github.com/acme/widgets/pull/47"}})
				defer link([]map[string]string{})
			}
			const pullURL = "https://github.com/acme/widgets/pull/47"
			var otherIssue string
			if tc.linkDuringCompare {
				other := rig.routeTour.issue(t)
				otherIssue = other.Key
				setDefaultRepository(t, rig.handler, legionProjectOf(otherIssue), preparedFixtureRepo)
				var checked bool
				if err := rig.database.Pool.QueryRow(t.Context(), `
					select exists (select from pull_request_heads where repo = $1 and number = 47
						and issue_key = $2 and head_ref = $3 and head_sha = $4 and base_ref = 'main'
						and state = 'open' and checked_at = $5 and event_at = $5
						and attribution_complete and attribution_rule = $6)
				`, preparedFixtureRepo, rig.issue.Key, branch, preparedFixtureHead, eventAt, delivery.AttributionRuleVersion).Scan(&checked); err != nil || !checked {
					t.Fatalf("setup needs an exact checked row for the original issue: present=%t err=%v", checked, err)
				}
				tc.github.onLastCompare = func() {
					if _, err := rig.database.Pool.Exec(t.Context(), `
						insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'github_pr')
					`, otherIssue, pullURL); err != nil {
						t.Errorf("commit the competing link before the head is marked unread: %v", err)
					}
				}
				defer func() {
					if _, err := rig.database.Pool.Exec(t.Context(), `delete from issue_external_links where issue_key = $1 and url = $2`, otherIssue, pullURL); err != nil {
						t.Errorf("remove the competing fixture link: %v", err)
					}
				}()
			}
			beforeRows := preparedPullRows(t, rig)
			beforeEvents := rig.eventCount(t, rig.issue.Key, "")
			github := servePreparedPullGitHub(t, rig, branch, eventAt, tc.github)
			body := preparedPullBody(rig.issue.Key)
			delete(body, tc.omit)
			for key, value := range tc.fields {
				body[key] = value
			}
			status := tc.status
			if status == 0 {
				status = http.StatusOK
			}
			call(t, body, status, tc.reason)
			if got := github.comparisons(); !slices.Equal(got, tc.compares) || github.lists.Load() != tc.lists || github.named.Load() != tc.named {
				t.Errorf("GitHub reads = compares %v, lists %d, named %d, want %v, %d, %d", got, github.lists.Load(), github.named.Load(), tc.compares, tc.lists, tc.named)
			}
			if tc.linkDuringCompare {
				var linkedIssue string
				if err := rig.database.Pool.QueryRow(t.Context(), `select issue_key from issue_external_links where url = $1`, pullURL).Scan(&linkedIssue); err != nil || linkedIssue != otherIssue {
					t.Errorf("committed pull link = %q (%v), want %q", linkedIssue, err, otherIssue)
				}
			}
			if rows, events := preparedPullRows(t, rig), rig.eventCount(t, rig.issue.Key, ""); rows != beforeRows || events != beforeEvents {
				t.Errorf("prepared pull check changed recorded evidence: got %s and %d issue events, want %s and %d", rows, events, beforeRows, beforeEvents)
			}
		})
	}
	for _, tc := range []struct {
		name       string
		generation int
	}{
		{name: "plan_retargeted_at_same_generation_and_version", generation: 1},
		{name: "plan_changes_during_comparison", generation: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			next := "/plans/" + uuid.NewString()
			github := servePreparedPullGitHub(t, rig, branch, eventAt, preparedPullGitHubCase{
				onLastCompare: func() {
					response := rig.call(t, http.MethodPut, next, rig.daemon, legacyPlan(tc.generation))
					if response.Code != http.StatusOK {
						t.Errorf("change the selected plan during the comparison: %d %s", response.Code, response.Body)
					}
				},
			})
			call(t, preparedPullBody(rig.issue.Key), http.StatusOK, "plan_changed")
			if got := github.comparisons(); !slices.Equal(got, allInputs) || github.lists.Load() != 2 || github.named.Load() != 2 {
				t.Errorf("plan-change control read %v, %d lists and %d named pulls, want %v, 2 lists and 2 named pulls", got, github.lists.Load(), github.named.Load(), allInputs)
			}
		})
	}
}

func TestPreparedPullCheckRequiresOwnProvedDaemon(t *testing.T) {
	t.Parallel()
	rig := newTaskWorkflowRig(t)
	foreign := outageByItsDaemon(t, rig.routeTour, rig.routeTour.project(t), nil).As
	for _, tc := range []struct {
		name   string
		caller tourCaller
		status int
	}{
		{name: "no_credential", status: http.StatusUnauthorized},
		{name: "person_bearer_cannot_act_as_daemon", caller: tourBearer(rig.personToken), status: http.StatusBadRequest},
		{name: "proved_worker", caller: rig.worker(t, "prepared-pull-worker"), status: http.StatusForbidden},
		{name: "proved_daemon_of_another_project", caller: foreign, status: http.StatusForbidden},
		{name: "proved_daemon_of_this_project", caller: rig.daemon, status: http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response := wantStatus(t, tc.name, rig.call(t, http.MethodPost, preparedPullRoute, tc.caller, preparedPullBody(rig.issue.Key)), tc.status)
			if tc.status == http.StatusBadRequest {
				if refusal := decodeBody[struct{ Code string }](t, response); refusal.Code != "ACTOR_KIND" {
					t.Fatalf("person bearer did not reach the existing actor check: %s", response.Body)
				}
			}
		})
	}
	if _, err := rig.database.Pool.Exec(t.Context(), `update projects set visibility = 'private' where key = $1`, legionProjectOf(rig.issue.Key)); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "hide a private issue from a foreign daemon", rig.call(t, http.MethodPost, preparedPullRoute, foreign, preparedPullBody(rig.issue.Key)), http.StatusNotFound)
}

func preparedPullRows(t *testing.T, rig taskWorkflowRig) string {
	t.Helper()
	var rows string
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select coalesce(jsonb_agg(to_jsonb(h) order by h.repo, h.number), '[]'::jsonb)::text
		from pull_request_heads h where lower(h.repo) = 'acme/widgets'
	`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	return rows
}

type preparedPullGitHubCase struct {
	noPull, second, move, listDenied, incomplete bool
	replacement                                  bool
	head, headRepo, baseRepo, missing, denied    string
	onLastCompare                                func()
}

type preparedPullGitHubReads struct {
	lists, named atomic.Int32
	mu           sync.Mutex
	compares     []string
}

func (r *preparedPullGitHubReads) comparisons() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.compares)
}

func servePreparedPullGitHub(t *testing.T, rig taskWorkflowRig, branch string, eventAt time.Time, tc preparedPullGitHubCase) *preparedPullGitHubReads {
	t.Helper()
	const repositoryPath = "/repos/" + preparedFixtureRepo
	reads := new(preparedPullGitHubReads)
	var moved atomic.Bool
	currentHead := func() string {
		switch {
		case moved.Load():
			return preparedMovedHead
		case tc.head != "":
			return tc.head
		default:
			return preparedFixtureHead
		}
	}
	pull := func(number int) string {
		headRepo, baseRepo := tc.headRepo, tc.baseRepo
		if headRepo == "" {
			headRepo = preparedFixtureRepo
		}
		if baseRepo == "" {
			baseRepo = preparedFixtureRepo
		}
		baseID := preparedRepositoryIDOf(baseRepo)
		return fmt.Sprintf(`{"id":%d,"number":%d,"state":"open","title":"The held work","body":"","user":{"login":"worker"},"html_url":"https://github.com/acme/widgets/pull/%d","updated_at":%q,"head":{"ref":%q,"sha":%q,"repo":{"id":%d,"full_name":%q}},"base":{"ref":"main","repo":{"id":%d,"full_name":%q}}}`,
			testPullID(baseID, number), number, number, eventAt.Format(time.RFC3339), branch, currentHead(), preparedRepositoryIDOf(headRepo), headRepo, baseID, baseRepo)
	}
	auth := func(w http.ResponseWriter, r *http.Request, token string) bool {
		if r.Header.Get("Authorization") == "Bearer "+token {
			return true
		}
		t.Errorf("GitHub %s did not use its expected credential", r.URL.Path)
		http.Error(w, "wrong proof credential", http.StatusUnauthorized)
		return false
	}
	rig.github.answer(http.MethodGet, repositoryPath+"/installation", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-tour","permissions":{"contents":"read","pull_requests":"read"}}`)
	})
	rig.github.answer(http.MethodGet, repositoryPath, func(w http.ResponseWriter, r *http.Request) {
		if auth(w, r, preparedInstallToken) {
			fmt.Fprint(w, `{"id":11,"full_name":"acme/widgets"}`)
		}
	})
	rig.github.answer(http.MethodPost, "/app/installations/77/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		var mint struct {
			RepositoryIDs []int64           `json:"repository_ids"`
			Permissions   map[string]string `json:"permissions"`
		}
		if err := json.NewDecoder(r.Body).Decode(&mint); err != nil {
			t.Errorf("decode token mint: %v", err)
			http.Error(w, "invalid token mint", http.StatusBadRequest)
			return
		}
		expires := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
		if len(mint.RepositoryIDs) == 0 {
			if len(mint.Permissions) != 2 || mint.Permissions["contents"] != "read" || mint.Permissions["pull_requests"] != "read" {
				t.Errorf("unexpected installation mint: %+v", mint)
				http.Error(w, "wrong scope", http.StatusForbidden)
				return
			}
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"token":%q,"expires_at":%q,"permissions":{"contents":"read","pull_requests":"read"}}`, preparedInstallToken, expires)
			return
		}
		if !slices.Equal(mint.RepositoryIDs, []int64{11}) || len(mint.Permissions) != 1 || mint.Permissions["contents"] != "read" {
			t.Errorf("unexpected scoped mint: %+v", mint)
			http.Error(w, "wrong scope", http.StatusForbidden)
			return
		}
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":%q,"expires_at":%q,"permissions":{"contents":"read"},"repository_selection":"selected","repositories":[{"id":11,"full_name":"acme/widgets"}]}`, preparedContentsToken, expires)
	})
	rig.github.answer(http.MethodGet, repositoryPath+"/pulls", func(w http.ResponseWriter, r *http.Request) {
		reads.lists.Add(1)
		if !auth(w, r, preparedInstallToken) {
			return
		}
		if q := r.URL.Query(); q.Get("head") != "acme:"+branch || q.Get("state") != "open" || q.Get("base") != "" {
			t.Errorf("list query = %v, want the exact open head branch with no base restriction", q)
			http.Error(w, "wrong list query", http.StatusBadRequest)
			return
		}
		if tc.listDenied {
			http.Error(w, "pulls cannot be read", http.StatusForbidden)
			return
		}
		if tc.incomplete {
			githubtest.LinkNextPage(w, r, 2)
		}
		switch {
		case tc.noPull:
			fmt.Fprint(w, `[]`)
		case tc.second:
			fmt.Fprintf(w, `[%s,%s]`, pull(47), pull(48))
		case tc.replacement:
			fmt.Fprintf(w, `[%s]`, pull(48))
		default:
			fmt.Fprintf(w, `[%s]`, pull(47))
		}
	})
	rig.github.answer(http.MethodGet, repositoryPath+"/pulls/47", func(w http.ResponseWriter, r *http.Request) {
		reads.named.Add(1)
		if auth(w, r, preparedInstallToken) {
			fmt.Fprint(w, pull(47))
		}
	})
	for _, input := range []string{preparedFixtureI, preparedFixtureR, preparedFixtureWorkR, preparedChangedInput} {
		rig.github.answer(http.MethodGet, repositoryPath+"/compare/"+preparedFixtureHead+"..."+input, func(w http.ResponseWriter, r *http.Request) {
			if !auth(w, r, preparedContentsToken) {
				return
			}
			if q := r.URL.Query(); q.Get("per_page") != "1" || q.Get("page") != "2" {
				t.Errorf("comparison must ask for the exact head without file diffs: %s", r.URL)
				http.Error(w, "wrong comparison query", http.StatusBadRequest)
				return
			}
			reads.mu.Lock()
			reads.compares = append(reads.compares, input)
			reads.mu.Unlock()
			if input == preparedFixtureWorkR {
				if tc.move {
					moved.Store(true)
				}
				if tc.onLastCompare != nil {
					tc.onLastCompare()
				}
			}
			switch {
			case tc.denied == input:
				http.Error(w, "cannot compare", http.StatusForbidden)
			case tc.missing == input || input == preparedChangedInput:
				fmt.Fprint(w, `{"status":"diverged"}`)
			default:
				fmt.Fprint(w, `{"status":"behind"}`)
			}
		})
	}
	return reads
}
