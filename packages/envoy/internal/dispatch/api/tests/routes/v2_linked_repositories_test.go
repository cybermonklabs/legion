//go:build testhooks

package routes_test

import (
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	githubwire "github.com/cybermonklabs/legion/packages/envoy/dispatchwire/github"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp/ratelimit/ratelimittest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func TestV2RecordsAndReadsAResultAtALinkedRepositorysCommit(t *testing.T) {
	t.Parallel()
	const linkedCommit = "9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d"
	linked := &apitest.LinkedGitHub{
		Held:  map[string][]string{"acme/widgets": {apitest.HeadCommit}, "acme/tools": {linkedCommit}},
		Pulls: map[string]string{"acme/tools#7": "open"},
		Heads: map[string]int{},
	}
	handler, database := testserver.LinkedRepositoriesGitHub(t, linked)
	issue := testserver.IssueInRepository(t, handler, "RELV", "acme/widgets", "A linked result on /api/v2").Key
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", apitest.TwoChecks)
	apitest.LinkPullRequests(t, handler, issue, "https://github.com/acme/tools/pull/7")
	apitest.WriteHead(t, database, "acme/widgets", 5, apitest.HeadCommit, "open", issue)
	body := apitest.ResultBody("k1", "pass", linkedCommit, nil)

	dry := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue+"/results/dry-run", body, "alice")
	if dry.Code != http.StatusOK {
		t.Fatalf("the /api/v2 dry run at the linked commit: status=%d body=%s, want 200", dry.Code, dry.Body.String())
	}
	recorded := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue+"/results", body, "alice")
	if recorded.Code != http.StatusCreated {
		t.Fatalf("the /api/v2 record at the linked commit: status=%d body=%s, want 201", recorded.Code, recorded.Body.String())
	}
	result := apitest.DecodeBody[apitest.RecordedResult](t, recorded).Result
	if repo := apitest.StoredCommitRepo(t, database, result); repo == nil || *repo != "acme/tools" {
		t.Fatalf("the /api/v2 record stored commit_repo %v, want acme/tools", repo)
	}

	linked.Mu.Lock()
	linked.Heads["acme/tools@"+linkedCommit] = 7
	linked.Mu.Unlock()
	read := testserver.ReadChecksV2(t, handler, issue)
	stands := apitest.StandsAt(t, read, "k1", result.ID, "a before_merge result at the linked pull request's head, read through /api/v2",
		model.CommitAtBasis, false)
	if basis := stands.Basis; basis == nil || basis.Kind != model.CheckBasisPullRequest || basis.Repo != "acme/tools" ||
		basis.PullRequest == nil || *basis.PullRequest != 7 || basis.Commit != linkedCommit {
		t.Fatalf("that result stands at %+v, want acme/tools#7 at %s", basis, linkedCommit)
	}
	compared := apitest.CheckOf(t, read, "k1").ComparedWith
	if len(compared) != 2 {
		t.Fatalf("k1 compares with %+v on /api/v2, want the issue's own #5 and the linked acme/tools#7", compared)
	}
	for _, basis := range compared {
		if want := map[int]string{5: "", 7: "acme/tools"}[*basis.PullRequest]; basis.Repo != want {
			t.Errorf("k1 compares with %+v on /api/v2, want #%d to name the repository %q", basis, *basis.PullRequest, want)
		}
	}
}

func TestV2RefusesAResultWhoseLinkedReadDidNotAnswer(t *testing.T) {
	t.Parallel()
	const linkedCommit = "9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9e"
	wait := strconv.Itoa(int(apitest.RateLimitWait / time.Second))
	scope := githubapp.InstallationScope(77)
	for _, row := range []struct {
		name          string
		github        func(*apitest.LinkedGitHub)
		status        int
		dryRetryAfter string
		heldLimit     bool
		lacks         []string
	}{
		{"a linked read GitHub answered 500", func(linked *apitest.LinkedGitHub) { linked.Erroring = []string{"acme/tools"} },
			http.StatusBadGateway, "", false, []string{"status 500", "Server Error"}},
		{"a linked read GitHub rate-limited", func(linked *apitest.LinkedGitHub) { linked.RateLimited = []string{"acme/tools"} },
			http.StatusBadGateway, wait, true, []string{"API rate limit exceeded", "installation ID 77"}},
		{"a linked read GitHub answered", func(*apitest.LinkedGitHub) {}, http.StatusCreated, "", false, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			linked := &apitest.LinkedGitHub{
				Held:  map[string][]string{"acme/widgets": {apitest.HeadCommit}, "acme/tools": {linkedCommit}},
				Pulls: map[string]string{"acme/tools#7": "open"},
			}
			row.github(linked)
			handler, database := testserver.LinkedRepositoriesGitHub(t, linked)
			issue := testserver.IssueInRepository(t, handler, "RELU", "acme/widgets", "An unanswered linked read on /api/v2").Key
			apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", apitest.TwoChecks)
			apitest.LinkPullRequests(t, handler, issue, "https://github.com/acme/tools/pull/7")
			body := apitest.ResultBody("k1", "pass", linkedCommit, nil)

			wholeSecondsUp := func(wait time.Duration) int { return int(math.Ceil(wait.Seconds())) }
			t0 := testserver.DatabaseNow(t, database.Pool)
			dry := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue+"/results/dry-run", body, "alice")
			beforeRecord := linked.Requests()
			recorded := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue+"/results", body, "alice")
			t1, afterRecord := testserver.DatabaseNow(t, database.Pool), linked.Requests()
			if row.heldLimit {
				if added := afterRecord[len(beforeRecord):]; len(added) > 0 {
					t.Errorf("the /api/v2 record sent GitHub %q, want no request: the limit Dispatch holds refuses the record, which must send GitHub nothing", added)
				}
				if recordedWait := ratelimittest.RecordedWait(t, database, scope); recordedWait != apitest.RateLimitWait {
					t.Errorf("the limit Dispatch holds on %s was recorded with a wait of %v where GitHub named %v", scope, recordedWait, apitest.RateLimitWait)
				}
			}
			if recorded.Code != row.status {
				t.Fatalf("the /api/v2 record: status=%d body=%s, want %d", recorded.Code, recorded.Body.String(), row.status)
			}
			if row.status == http.StatusCreated {
				if dry.Code != http.StatusOK {
					t.Fatalf("the /api/v2 dry run: status=%d body=%s, want 200 where the record is taken", dry.Code, dry.Body.String())
				}
				return
			}
			if dry.Code != row.status {
				t.Fatalf("the /api/v2 dry run: status=%d body=%s, want the record's %d", dry.Code, dry.Body.String(), row.status)
			}
			dryCode, _ := testserver.RefusalOf(t, dry)
			code, _ := testserver.RefusalOf(t, recorded)
			if dryCode != "GITHUB_UNREADABLE" || code != "GITHUB_UNREADABLE" {
				t.Errorf("the dry run refused %s and the record %s, want both GITHUB_UNREADABLE", dryCode, code)
			}
			for _, answer := range []struct {
				name     string
				response *httptest.ResponseRecorder
				held     bool
			}{{"dry run", dry, false}, {"record", recorded, row.heldLimit}} {
				header := answer.response.Header().Get("Retry-After")
				if answer.held {
					least, most := wholeSecondsUp(apitest.RateLimitWait-t1.Sub(t0)), int(apitest.RateLimitWait/time.Second)
					if seconds, err := strconv.Atoi(header); err != nil || seconds < least || seconds > most {
						t.Errorf("the /api/v2 %s carries Retry-After %q, want whole seconds from %d to %d: GitHub's wait less the time the database's clock moved from before the dry run to after the record, rounded up, and GitHub's wait",
							answer.name, header, least, most)
					}
				} else if header != row.dryRetryAfter {
					t.Errorf("the /api/v2 %s carries Retry-After %q, want %q", answer.name, header, row.dryRetryAfter)
				}
				for _, banned := range row.lacks {
					if strings.Contains(answer.response.Body.String(), banned) {
						t.Errorf("the /api/v2 %s reads %s, want none of GitHub's words %q", answer.name, answer.response.Body.String(), banned)
					}
				}
			}
			if rows := apitest.ResultRowsOn(t, database, issue); rows != 0 {
				t.Errorf("the refused /api/v2 record left %d check_results rows, want none", rows)
			}
		})
	}
}

func TestV2RepositoryPathsAreHeldToTheNamesGitHubAllows(t *testing.T) {
	t.Parallel()
	var asked atomic.Int32
	handler := testserver.AppInstallationServer(t, func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
	})
	for _, path := range []string{"acme/...git", "acme/.git", "acme/.git.git", "acme/...git.git"} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/repositories/"+path+"/app-installation", nil, "alice")
		if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusBadRequest || code != "INVALID_REPOSITORY" {
			t.Errorf("GET /api/v2/repositories/%s/app-installation: status=%d body=%s, want 400 INVALID_REPOSITORY",
				path, response.Code, response.Body.String())
		}
	}
	if requests := asked.Load(); requests != 0 {
		t.Fatalf("the refused paths sent GitHub %d requests, want none", requests)
	}

	read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/repositories/acme/tools/app-installation", nil, "alice")
	if read.Code != http.StatusOK || apitest.DecodeBody[githubwire.AppInstallationResponse](t, read).Installed || asked.Load() == 0 {
		t.Fatalf("GET /api/v2/repositories/acme/tools/app-installation: status=%d body=%s after %d GitHub requests, want 200 not installed, GitHub asked",
			read.Code, read.Body.String(), asked.Load())
	}
}

func TestV2CommentMentionsAreHeldToTheRulesTheCommentToolQuotes(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := testserver.CreateTestIssue(t, handler, "MENV", "Mentions on /api/v2")
	eleven := make([]map[string]any, 11)
	for index := range eleven {
		eleven[index] = map[string]any{"target": fmt.Sprintf("session:s%d", index)}
	}
	for _, row := range []struct {
		name     string
		mentions []map[string]any
	}{
		{"a target of another form", []map[string]any{{"target": "architect"}}},
		{"a target named twice", []map[string]any{{"target": "role:architect"}, {"target": "role:architect"}}},
		{"an eleventh target", eleven},
	} {
		body := map[string]any{"body": "Over to you.", "mentions": row.mentions}
		v1 := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", body, "alice")
		v2 := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue+"/comments", body, "alice")
		v1Code, _ := testserver.RefusalOf(t, v1)
		v2Code, _ := testserver.RefusalOf(t, v2)
		if v1.Code != http.StatusBadRequest || v2.Code != http.StatusBadRequest || v1Code != "MENTION_INPUT" || v2Code != "MENTION_INPUT" {
			t.Errorf("%s: /api/v1 %d %s, /api/v2 %d %s, want both 400 MENTION_INPUT",
				row.name, v1.Code, v1Code, v2.Code, v2Code)
		}
	}
	listed := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issue+"/comments", nil, "alice")
	if listed.Code != http.StatusOK || apitest.DecodeBody[core.PageForTest[map[string]any]](t, listed).Total != 0 {
		t.Fatalf("GET /api/v2/issues/%s/comments: status=%d body=%s, want no comment written", issue, listed.Code, listed.Body.String())
	}
}
