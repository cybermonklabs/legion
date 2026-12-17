package githubapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// pollRequest is one request the conditional reads sent, as the stand-in GitHub saw it: sent
// says whether an If-None-Match header was there at all, which is not the same as an empty one.
type pollRequest struct {
	method      string
	path        string
	query       string
	ifNoneMatch string
	sent        bool
}

// pollGitHub is a GitHub API stand-in that records every request the conditional reads send and
// answers each from the handler the test gave it.
type pollGitHub struct {
	mu       sync.Mutex
	requests []pollRequest
	answer   http.HandlerFunc
}

func startPollGitHub(t *testing.T, answer http.HandlerFunc) (*Client, *pollGitHub) {
	t.Helper()
	fake := &pollGitHub{answer: answer}
	client := branchServer(t, func(w http.ResponseWriter, r *http.Request) {
		values, sent := r.Header["If-None-Match"]
		fake.mu.Lock()
		fake.requests = append(fake.requests, pollRequest{
			method:      r.Method,
			path:        r.URL.Path,
			query:       r.URL.RawQuery,
			ifNoneMatch: strings.Join(values, ","),
			sent:        sent,
		})
		fake.mu.Unlock()
		fake.answer(w, r)
	})
	return client, fake
}

// last is the request GitHub was sent most recently.
func (f *pollGitHub) last(t *testing.T) pollRequest {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.requests) == 0 {
		t.Fatal("GitHub was sent no request")
	}
	return f.requests[len(f.requests)-1]
}

// checkObjects is a page of check objects as GitHub answers it, under the key its endpoint
// carries them under.
func checkObjects(field string, objects []map[string]any) string {
	body, err := json.Marshal(map[string]any{"total_count": len(objects), field: objects})
	if err != nil {
		panic(err)
	}
	return string(body)
}

// manyObjects is a page of exactly n check objects, enough of each for the page to be decoded.
func manyObjects(n int) []map[string]any {
	objects := make([]map[string]any, n)
	for i := range objects {
		objects[i] = map[string]any{"id": float64(i + 1), "name": "check-" + strconv.Itoa(i+1), "status": "completed"}
	}
	return objects
}

// A conditional read sends the caller's ETag as If-None-Match and hands GitHub's 304 back as
// that status, with no body and no error; the same read with no ETag sends no such header, so
// GitHub answers the whole thing.
func TestReadConditionalWithinSendsTheETagAndReadsA304(t *testing.T) {
	client, fake := startPollGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"v1"`)
		if r.Header.Get("If-None-Match") == `"v1"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		fmt.Fprint(w, `{"full_name":"acme/web"}`)
	})
	ctx := context.Background()

	body, status, header, err := client.ReadConditionalWithin(ctx, "installation-token", "/repos/acme/web", `"v1"`, PollResponseLimit)
	if err != nil {
		t.Fatalf("conditional read with the ETag: %v", err)
	}
	if status != http.StatusNotModified || len(body) != 0 {
		t.Fatalf("conditional read with the ETag: status=%d body=%q, want 304 and no body", status, body)
	}
	if got := header.Get("ETag"); got != `"v1"` {
		t.Fatalf("the 304's ETag = %q, want %q", got, `"v1"`)
	}
	if sent := fake.last(t); !sent.sent || sent.ifNoneMatch != `"v1"` {
		t.Fatalf("If-None-Match sent = %q (present=%v), want %q", sent.ifNoneMatch, sent.sent, `"v1"`)
	}

	body, status, _, err = client.ReadConditionalWithin(ctx, "installation-token", "/repos/acme/web", "", PollResponseLimit)
	if err != nil || status != http.StatusOK || string(body) != `{"full_name":"acme/web"}` {
		t.Fatalf("unconditional read: status=%d body=%q err=%v, want GitHub's whole 200", status, body, err)
	}
	if sent := fake.last(t); sent.sent {
		t.Fatalf("an empty ETag sent If-None-Match: %q", sent.ifNoneMatch)
	}
}

// The listing asks for all attempts (not just GitHub's default latest) and
// reads typed runs unconditionally. The raw read above still supports ETags.
func TestCommitCheckRunsReadsEveryAttemptUnconditionally(t *testing.T) {
	client, fake := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, checkObjects("check_runs", []map[string]any{
			{"id": 11, "name": "unit", "status": "completed", "conclusion": "success"},
			{"id": 12, "name": "lint", "status": "completed", "conclusion": "failure"},
		}))
	})
	runs, err := client.CommitCheckRuns(t.Context(), "installation-token", "acme", "web", "c0ffee", 100, nil)
	if err != nil {
		t.Fatalf("CommitCheckRuns: %v", err)
	}
	sent := fake.last(t)
	if sent.path != "/repos/acme/web/commits/c0ffee/check-runs" || sent.query != "filter=all&page=1&per_page=100" || sent.sent {
		t.Fatalf("CommitCheckRuns request = %+v, want filter=all, 100 a page, page 1 and no ETag", sent)
	}
	if len(runs) != 2 || runs[1].GetName() != "lint" || runs[1].GetConclusion() != "failure" {
		t.Fatalf("CommitCheckRuns = %+v, want two typed runs including failed lint", runs)
	}
}

func TestCommitCheckRunsAFullPageWithoutALinkIsLast(t *testing.T) {
	client, fake := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, checkObjects("check_runs", manyObjects(objectsPerPage)))
	})
	runs, err := client.CommitCheckRuns(t.Context(), "installation-token", "acme", "web", "c0ffee", 100, nil)
	if err != nil {
		t.Fatalf("CommitCheckRuns: %v", err)
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if len(runs) != objectsPerPage || len(fake.requests) != 1 {
		t.Fatalf("got %d runs over %d requests, want %d runs in one page without Link", len(runs), len(fake.requests), objectsPerPage)
	}
}

func TestCommitCheckSuitesReadsTheListingUnconditionally(t *testing.T) {
	client, fake := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, checkObjects("check_suites", []map[string]any{
			{"id": 21, "status": "completed", "conclusion": "success", "head_sha": "c0ffee", "app": map[string]any{"slug": "github-actions"}},
		}))
	})
	suites, err := client.CommitCheckSuites(t.Context(), "installation-token", "acme", "web", "c0ffee", 100, nil)
	if err != nil {
		t.Fatalf("CommitCheckSuites: %v", err)
	}
	sent := fake.last(t)
	if sent.path != "/repos/acme/web/commits/c0ffee/check-suites" || sent.query != "page=1&per_page=100" || sent.sent {
		t.Fatalf("CommitCheckSuites request = %+v, want 100 a page, page 1 and no ETag", sent)
	}
	if len(suites) != 1 || suites[0].GetID() != 21 || suites[0].App.GetSlug() != "github-actions" {
		t.Fatalf("CommitCheckSuites = %+v, want one typed suite with id 21 and the App slug", suites)
	}
}

// simpleUser is GitHub's simple-user object, the creator a status listing names, with each field
// GitHub's REST reference gives it.
func simpleUser(login string, id int64) map[string]any {
	api := "https://api.github.com/users/" + login
	return map[string]any{
		"login": login, "id": id, "node_id": "MDQ6VXNlcjE=",
		"avatar_url": "https://github.com/images/error/octocat_happy.gif", "gravatar_id": "",
		"url": api, "html_url": "https://github.com/" + login,
		"followers_url": api + "/followers", "following_url": api + "/following{/other_user}",
		"gists_url": api + "/gists{/gist_id}", "starred_url": api + "/starred{/owner}{/repo}",
		"subscriptions_url": api + "/subscriptions", "organizations_url": api + "/orgs",
		"repos_url": api + "/repos", "events_url": api + "/events{/privacy}",
		"received_events_url": api + "/received_events", "type": "User", "site_admin": false,
	}
}

// listedStatus is one status of acme/widgets@c0ffee as GET .../commits/{ref}/statuses lists it,
// with each field GitHub's REST reference gives it. A nil creator is GitHub's null.
func listedStatus(id int64, context, state, createdAt string, creator map[string]any) map[string]any {
	return map[string]any{
		"url": "https://api.github.com/repos/acme/widgets/statuses/c0ffee", "avatar_url": "https://github.com/images/error/hubot_happy.gif",
		"id": id, "node_id": "MDY6U3RhdHVz" + strconv.FormatInt(id, 10), "state": state, "description": "Build has completed",
		"target_url": "https://ci.example.com/acme/widgets/" + strconv.FormatInt(id, 10), "context": context,
		"created_at": createdAt, "updated_at": createdAt, "creator": creator,
	}
}

// minimalRepository is acme/widgets as GitHub's minimal-repository object names it inside a
// workflow run.
func minimalRepository() map[string]any {
	api := "https://api.github.com/repos/acme/widgets"
	return map[string]any{
		"id": int64(1296269), "node_id": "MDEwOlJlcG9zaXRvcnkxMjk2MjY5", "name": "widgets", "full_name": "acme/widgets",
		"owner": simpleUser("acme", 2), "private": false, "html_url": "https://github.com/acme/widgets", "description": nil,
		"fork": false, "url": api, "archive_url": api + "/{archive_format}{/ref}", "assignees_url": api + "/assignees{/user}",
		"blobs_url": api + "/git/blobs{/sha}", "branches_url": api + "/branches{/branch}",
		"collaborators_url": api + "/collaborators{/collaborator}", "comments_url": api + "/comments{/number}",
		"commits_url": api + "/commits{/sha}", "compare_url": api + "/compare/{base}...{head}",
		"contents_url": api + "/contents/{+path}", "contributors_url": api + "/contributors",
		"deployments_url": api + "/deployments", "downloads_url": api + "/downloads", "events_url": api + "/events",
		"forks_url": api + "/forks", "git_commits_url": api + "/git/commits{/sha}", "git_refs_url": api + "/git/refs{/sha}",
		"git_tags_url": api + "/git/tags{/sha}", "issue_comment_url": api + "/issues/comments{/number}",
		"issue_events_url": api + "/issues/events{/number}", "issues_url": api + "/issues{/number}",
		"keys_url": api + "/keys{/key_id}", "labels_url": api + "/labels{/name}", "languages_url": api + "/languages",
		"merges_url": api + "/merges", "milestones_url": api + "/milestones{/number}",
		"notifications_url": api + "/notifications{?since,all,participating}", "pulls_url": api + "/pulls{/number}",
		"releases_url": api + "/releases{/id}", "stargazers_url": api + "/stargazers", "statuses_url": api + "/statuses/{sha}",
		"subscribers_url": api + "/subscribers", "subscription_url": api + "/subscription", "tags_url": api + "/tags",
		"teams_url": api + "/teams", "trees_url": api + "/git/trees{/sha}", "hooks_url": api + "/hooks",
	}
}

// workflowRun is one run of acme/widgets@c0ffee as GET /repos/{owner}/{repo}/actions/runs lists it,
// with each field GitHub's REST reference gives a workflow run.
func workflowRun(id, suiteID int64, event string) map[string]any {
	api := "https://api.github.com/repos/acme/widgets"
	run := api + "/actions/runs/" + strconv.FormatInt(id, 10)
	return map[string]any{
		"id": id, "name": "CI", "node_id": "WFR_kwLOBr", "check_suite_id": suiteID, "check_suite_node_id": "CS_kwDOBr",
		"head_branch": "feature", "head_sha": "c0ffee", "path": ".github/workflows/ci.yaml", "display_title": "Add a widget",
		"run_number": 562, "run_attempt": 1, "referenced_workflows": []any{}, "event": event, "status": "completed",
		"conclusion": "success", "workflow_id": 159038, "url": run, "html_url": "https://github.com/acme/widgets/actions/runs/" + strconv.FormatInt(id, 10),
		"pull_requests": []any{map[string]any{
			"id": int64(934), "number": 7, "url": api + "/pulls/7",
			"head": map[string]any{"ref": "feature", "sha": "c0ffee", "repo": map[string]any{"id": int64(1296269), "url": api, "name": "widgets"}},
			"base": map[string]any{"ref": "main", "sha": "f00d", "repo": map[string]any{"id": int64(1296269), "url": api, "name": "widgets"}},
		}},
		"created_at": "2026-11-17T05:00:00Z", "updated_at": "2026-11-17T05:04:00Z", "run_started_at": "2026-11-17T05:00:00Z",
		"actor": simpleUser("octocat", 1), "triggering_actor": simpleUser("octocat", 1),
		"jobs_url": run + "/jobs", "logs_url": run + "/logs", "check_suite_url": api + "/check-suites/" + strconv.FormatInt(suiteID, 10),
		"artifacts_url": run + "/artifacts", "cancel_url": run + "/cancel", "rerun_url": run + "/rerun",
		"previous_attempt_url": nil, "workflow_url": api + "/actions/workflows/159038",
		"head_commit": map[string]any{
			"id": "c0ffee", "tree_id": "d23f6eedb1e1b9610bbc754ddb5197bfe7271223", "message": "Add a widget",
			"timestamp": "2026-11-17T04:59:00Z",
			"author":    map[string]any{"name": "The Octocat", "email": "octocat@example.com"},
			"committer": map[string]any{"name": "GitHub", "email": "noreply@example.com"},
		},
		"repository": minimalRepository(), "head_repository": minimalRepository(),
	}
}

// workflowRuns is a page of runs as GitHub answers the listing: total_count is the whole list's.
func workflowRuns(runs []map[string]any) string {
	return checkObjects("workflow_runs", runs)
}

// encoded is v as GitHub's JSON answer.
func encoded(v any) string {
	body, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return string(body)
}

// CommitStatusList reads the commit's statuses, not the combined state, a hundred to a page and
// with no ETag: every status GitHub lists, newest first and in any state, each with the account
// that created it. A creator GitHub answers null decodes as none, its login empty and its id 0.
func TestCommitStatusListReadsTheStatusesWithTheirCreators(t *testing.T) {
	t.Parallel()
	unsigned := listedStatus(1, "ci/build", "pending", "2026-11-17T05:00:00Z", nil)
	unsigned["target_url"], unsigned["description"] = nil, nil
	client, fake := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, encoded([]map[string]any{
			listedStatus(2, "ci/build", "failure", "2026-11-17T05:01:00Z", simpleUser("widgets-ci", 9001)),
			unsigned,
		}))
	})

	statuses, err := client.CommitStatusList(t.Context(), "installation-token", "acme", "widgets", "c0ffee", 100, nil)
	if err != nil {
		t.Fatalf("CommitStatusList: %v", err)
	}
	sent := fake.last(t)
	if sent.method != http.MethodGet || sent.path != "/repos/acme/widgets/commits/c0ffee/statuses" || sent.query != "page=1&per_page=100" || sent.sent {
		t.Fatalf("CommitStatusList request = %+v, want GET of the commit's statuses, 100 a page, page 1 and no ETag", sent)
	}
	if len(statuses) != 2 {
		t.Fatalf("CommitStatusList = %+v, want two statuses", statuses)
	}
	newest, older := statuses[0], statuses[1]
	if newest.GetID() != 2 || newest.GetContext() != "ci/build" || newest.GetState() != "failure" ||
		!newest.GetCreatedAt().Time.Equal(time.Date(2026, 11, 17, 5, 1, 0, 0, time.UTC)) ||
		newest.GetTargetURL() != "https://ci.example.com/acme/widgets/2" || newest.GetDescription() != "Build has completed" {
		t.Fatalf("the newest status decoded as %v, want GitHub's own status 2", newest)
	}
	if creator := newest.GetCreator(); creator.GetLogin() != "widgets-ci" || creator.GetID() != 9001 {
		t.Fatalf("the newest status's creator = %q (%d), want widgets-ci (9001)", creator.GetLogin(), creator.GetID())
	}
	if older.GetID() != 1 || older.GetState() != "pending" || older.TargetURL != nil || older.GetDescription() != "" {
		t.Fatalf("the older status decoded as %v, want GitHub's pending status 1 with no link and no description", older)
	}
	if older.Creator != nil || older.GetCreator().GetLogin() != "" || older.GetCreator().GetID() != 0 {
		t.Fatalf("a null creator decoded as %v, want none", older.Creator)
	}
}

// HeadWorkflowRuns lists the GitHub Actions runs of one head commit, a hundred to a page and with
// no ETag, and takes of each run its id, its check suite's id and the event that started it.
func TestHeadWorkflowRunsReadsTheHeadsRuns(t *testing.T) {
	t.Parallel()
	client, fake := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, workflowRuns([]map[string]any{
			workflowRun(30433642, 42, "pull_request"),
			workflowRun(30433643, 43, "merge_group"),
		}))
	})

	runs, err := client.HeadWorkflowRuns(t.Context(), "installation-token", "acme", "widgets", "c0ffee", 100, nil)
	if err != nil {
		t.Fatalf("HeadWorkflowRuns: %v", err)
	}
	sent := fake.last(t)
	if sent.method != http.MethodGet || sent.path != "/repos/acme/widgets/actions/runs" || sent.query != "head_sha=c0ffee&page=1&per_page=100" || sent.sent {
		t.Fatalf("HeadWorkflowRuns request = %+v, want GET of the repository's runs at head c0ffee, 100 a page, page 1 and no ETag", sent)
	}
	want := []HeadWorkflowRun{{ID: 30433642, CheckSuiteID: 42, Event: "pull_request"}, {ID: 30433643, CheckSuiteID: 43, Event: "merge_group"}}
	if !reflect.DeepEqual(runs, want) {
		t.Fatalf("HeadWorkflowRuns = %+v, want %+v", runs, want)
	}
}

// headReads are the two reads of a head that this package adds beside the check listings, each of
// acme/widgets@c0ffee, answering how many objects it read.
var headReads = map[string]func(context.Context, *Client) (int, error){
	"CommitStatusList": func(ctx context.Context, c *Client) (int, error) {
		statuses, err := c.CommitStatusList(ctx, "installation-token", "acme", "widgets", "c0ffee", 100, nil)
		return len(statuses), err
	},
	"HeadWorkflowRuns": func(ctx context.Context, c *Client) (int, error) {
		runs, err := c.HeadWorkflowRuns(ctx, "installation-token", "acme", "widgets", "c0ffee", 100, nil)
		return len(runs), err
	},
}

// Each read of a head answers GitHub as every repository read here does: a 403 or a 404 that is no
// rate limit is ErrRepositoryUnreadable (a token without Commit statuses or Actions read is
// answered 403), a rate-limited 403 is the *RateLimitError and not ErrRepositoryUnreadable, an
// answer past PollResponseLimit is the typed error at that bound rather than at the generic one,
// and a client with no App key reads nothing.
func TestTheHeadReadsClassifyGitHubsRefusals(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, read := range headReads {
		for _, status := range []int{http.StatusForbidden, http.StatusNotFound} {
			refusing, _ := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(status)
				fmt.Fprint(w, `{"message":"Resource not accessible by integration","documentation_url":"https://docs.github.com/rest"}`)
			})
			if _, err := read(ctx, refusing); !errors.Is(err, ErrRepositoryUnreadable) {
				t.Errorf("%s GitHub answered %d: %v, want ErrRepositoryUnreadable", name, status, err)
			}
		}

		reset := strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10)
		limited, _ := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", reset)
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"message":"API rate limit exceeded for installation ID 7."}`)
		})
		var limit *RateLimitError
		if _, err := read(ctx, limited); !errors.As(err, &limit) || errors.Is(err, ErrRepositoryUnreadable) {
			t.Errorf("%s GitHub answered a rate-limited 403: %v, want a *RateLimitError alone", name, err)
		}

		huge, _ := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, strings.Repeat("x", PollResponseLimit+1))
		})
		var tooLarge *ResponseTooLargeError
		if _, err := read(ctx, huge); !errors.As(err, &tooLarge) || tooLarge.Limit != PollResponseLimit {
			t.Errorf("%s of an answer past the bound: %v, want a *ResponseTooLargeError at %d", name, err, int64(PollResponseLimit))
		}

		var none *Client
		if _, err := read(ctx, none); !errors.Is(err, ErrNoAppKey) {
			t.Errorf("%s without a client: %v, want ErrNoAppKey", name, err)
		}
	}
}

// The polled reads are bounded by PollResponseLimit, not by responseLimit: an answer past it is
// the typed error, never a partial page.
func TestAPolledReadPastTheBoundIsTooLarge(t *testing.T) {
	client, _ := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, strings.Repeat("x", PollResponseLimit+1))
	})

	_, err := client.CommitCheckRuns(context.Background(), "installation-token", "acme", "web", "c0ffee", 100, nil)
	var tooLarge *ResponseTooLargeError
	if !errors.As(err, &tooLarge) || tooLarge.Limit != PollResponseLimit {
		t.Fatalf("a check-runs answer past the bound: %v, want a *ResponseTooLargeError at %d", err, int64(PollResponseLimit))
	}
}

// An answer of a megabyte, which responseLimit would refuse, is read whole: a head with many
// check runs is what this bound exists for.
func TestAPolledReadReadsPastTheGenericLimit(t *testing.T) {
	objects := manyObjects(10)
	for _, run := range objects {
		run["output"] = map[string]any{"text": strings.Repeat("y", 1<<17)}
	}
	client, _ := startPollGitHub(t, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, checkObjects("check_runs", objects))
	})

	runs, err := client.CommitCheckRuns(context.Background(), "installation-token", "acme", "web", "c0ffee", 100, nil)
	if err != nil {
		t.Fatalf("CommitCheckRuns of a commit with large outputs: %v", err)
	}
	if len(runs) != len(objects) {
		t.Fatalf("read %d runs, want %d", len(runs), len(objects))
	}
}

// A rate limit GitHub answers one of these reads with is the typed *RateLimitError, and is
// recorded under the token's installation in the limits every process shares, so no process asks
// GitHub again inside it.
func TestAPolledReadsRateLimitIsRecorded(t *testing.T) {
	fake := startLimitGitHub(t)
	database := storetest.Open(t)
	limits := ratelimit.New(database.Pool)
	client := fake.newClient(t, WithLimits(limits))
	ctx := context.Background()
	token, err := client.RepositoryToken(ctx, "acme", "web")
	if err != nil {
		t.Fatalf("mint a token: %v", err)
	}
	fake.limit("/repos/acme/web/commits/c0ffee/check-runs")

	_, err = client.CommitCheckRuns(ctx, token, "acme", "web", "c0ffee", 100, nil)
	var limited *RateLimitError
	if !errors.As(err, &limited) {
		t.Fatalf("a rate-limited check-runs read: %v, want a *RateLimitError", err)
	}
	if limited.Held || limited.Status != http.StatusForbidden {
		t.Fatalf("the limit = %+v, want GitHub's own 403, not one held before the request", limited)
	}
	wait, _, err := limits.Wait(ctx, InstallationScope(7))
	if err != nil {
		t.Fatalf("read the recorded limit: %v", err)
	}
	if wait <= 0 {
		t.Fatalf("the recorded limit has %s left, want GitHub's own wait", wait)
	}
}

// A call's shared rate-limit scope is its installation's when this client minted the token, and
// none when it did not: nothing then says whose budget the call spends.
func TestInstallationScopeNamesTheInstallationATokenWasMintedFor(t *testing.T) {
	if got := InstallationScope(7); got != "installation:7" {
		t.Fatalf("InstallationScope(7) = %q, want %q", got, "installation:7")
	}
	fake := startLimitGitHub(t)
	client := fake.newClient(t)
	token, err := client.RepositoryToken(context.Background(), "acme", "web")
	if err != nil {
		t.Fatalf("mint a token: %v", err)
	}
	if got := client.TokenScope(token); got != InstallationScope(7) {
		t.Fatalf("TokenScope of a minted token = %q, want %q", got, InstallationScope(7))
	}
	if got := client.TokenScope("ghs_someone_elses"); got != "" {
		t.Fatalf("TokenScope of a token this client never minted = %q, want none", got)
	}
}
