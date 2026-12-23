package api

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

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit/ratelimittest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// readChecksV2 is GET /api/v2/issues/{issue}/checks, its page read as the /api/v1 read's checks so
// the results tests' helpers (checkOf, standsAt) read it.
func readChecksV2(t *testing.T, handler http.Handler, issue string) issueResults {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issue+"/checks", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/v2/issues/%s/checks: status=%d body=%s", issue, response.Code, response.Body.String())
	}
	return issueResults{Issue: issue, Checks: decodeBody[page[displaymodel.CheckBlock]](t, response).Items}
}

// A result at the head of a pull request the issue links in another repository is taken by POST
// /api/v2/issues/{key}/results, and its dry run answers the line first, as on /api/v1
// (TestABeforeMergeResultAtALinkedCommitIsReadThroughThatRepository): the record keeps the linked
// repository with the row, and GET /api/v2/issues/{key}/checks compares the result with the
// linked pull request's head, the basis and the compared head naming that repository as repo,
// while the issue's own pull request names none. Recorded against the issue's own repository
// alone, the commit would be 400 RESULT_COMMIT_UNKNOWN, since acme/widgets does not hold it.
func TestV2RecordsAndReadsAResultAtALinkedRepositorysCommit(t *testing.T) {
	t.Parallel()
	// linkedCommit is a commit acme/tools holds and acme/widgets does not.
	const linkedCommit = "9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d"
	linked := &linkedGitHub{
		held:  map[string][]string{"acme/widgets": {headCommit}, "acme/tools": {linkedCommit}},
		pulls: map[string]string{"acme/tools#7": "open"},
		heads: map[string]int{},
	}
	handler, database := linkedRepositoriesGitHub(t, linked)
	issue := issueInRepository(t, handler, "RELV", "acme/widgets", "A linked result on /api/v2").Key
	uploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", twoChecks)
	linkPullRequests(t, handler, issue, "https://github.com/acme/tools/pull/7")
	writeHead(t, database, "acme/widgets", 5, headCommit, "open", issue)
	body := resultBody("k1", "pass", linkedCommit, nil)

	dry := dispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue+"/results/dry-run", body, "alice")
	if dry.Code != http.StatusOK {
		t.Fatalf("the /api/v2 dry run at the linked commit: status=%d body=%s, want 200", dry.Code, dry.Body.String())
	}
	if line, want := decodeBody[resultDryRun](t, dry).Line, "pass at "+linkedCommit; !strings.Contains(line, want) {
		t.Errorf("the /api/v2 dry run's line = %q, want it to say %q", line, want)
	}
	recorded := dispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue+"/results", body, "alice")
	if recorded.Code != http.StatusCreated {
		t.Fatalf("the /api/v2 record at the linked commit: status=%d body=%s, want 201", recorded.Code, recorded.Body.String())
	}
	result := decodeBody[recordedResult](t, recorded).Result
	if repo := storedCommitRepo(t, database, result); repo == nil || *repo != "acme/tools" {
		t.Fatalf("the /api/v2 record stored commit_repo %v, want acme/tools", repo)
	}

	// acme/tools#7 opens at the result's commit, and no event tells Dispatch of it.
	linked.mu.Lock()
	linked.heads["acme/tools@"+linkedCommit] = 7
	linked.mu.Unlock()
	read := readChecksV2(t, handler, issue)
	stands := standsAt(t, read, "k1", result.ID, "a before_merge result at the linked pull request's head, read through /api/v2",
		model.CommitAtBasis, false)
	if basis := stands.Basis; basis == nil || basis.Kind != model.CheckBasisPullRequest || basis.Repo != "acme/tools" ||
		basis.PullRequest == nil || *basis.PullRequest != 7 || basis.Commit != linkedCommit {
		t.Fatalf("that result stands at %+v, want acme/tools#7 at %s", basis, linkedCommit)
	}
	compared := checkOf(t, read, "k1").ComparedWith
	if len(compared) != 2 {
		t.Fatalf("k1 compares with %+v on /api/v2, want the issue's own #5 and the linked acme/tools#7", compared)
	}
	for _, basis := range compared {
		if want := map[int]string{5: "", 7: "acme/tools"}[*basis.PullRequest]; basis.Repo != want {
			t.Errorf("k1 compares with %+v on /api/v2, want #%d to name the repository %q", basis, *basis.PullRequest, want)
		}
	}
}

// A read of a linked pull request that did not answer, where no repository is shown to hold the
// commit, refuses the /api/v2 record and its dry run alike with 502 GITHUB_UNREADABLE, and nothing
// is stored; a 500 is refused in the same words by both. The words are Dispatch's alone
// (linkedReadRefusal): none of GitHub's answer reaches them, and a rate-limited read adds the wait
// GitHub named, in the sentence as in Retry-After. A rate-limited dry run names GitHub's wait in
// Retry-After. The record after it is refused by the limit Dispatch then holds and sends GitHub
// nothing; it words the wait that limit has left, the same whole seconds as its Retry-After, which
// Dispatch reads from the database's clock, and the row's verdict does not depend on how much
// time passes while GitHub's wait has not run out. That limit must have been recorded with the
// wait GitHub named. The negative control is the same body where GitHub answers the linked read:
// the record takes it.
func TestV2RefusesAResultWhoseLinkedReadDidNotAnswer(t *testing.T) {
	t.Parallel()
	const linkedCommit = "9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9e"
	wait := strconv.Itoa(int(rateLimitWait / time.Second))
	// linkedRepositoriesGitHub answers 77 as acme/tools' installation, the scope a rate-limited read
	// of acme/tools leaves Dispatch holding a limit on.
	scope := githubapp.InstallationScope(77)
	// dryRetryAfter is the dry run's Retry-After, and the record's where heldLimit is false. Where
	// heldLimit is true, the limit the dry run left Dispatch holding refuses the record.
	for _, row := range []struct {
		name          string
		github        func(*linkedGitHub)
		status        int
		dryRetryAfter string
		heldLimit     bool
		// lacks is the words of GitHub's answer that no refusal may carry.
		lacks []string
	}{
		{"a linked read GitHub answered 500", func(linked *linkedGitHub) { linked.erroring = []string{"acme/tools"} },
			http.StatusBadGateway, "", false, []string{"status 500", "Server Error"}},
		{"a linked read GitHub rate-limited", func(linked *linkedGitHub) { linked.rateLimited = []string{"acme/tools"} },
			http.StatusBadGateway, wait, true, []string{"API rate limit exceeded", "installation ID 77"}},
		{"a linked read GitHub answered", func(*linkedGitHub) {}, http.StatusCreated, "", false, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			linked := &linkedGitHub{
				held:  map[string][]string{"acme/widgets": {headCommit}, "acme/tools": {linkedCommit}},
				pulls: map[string]string{"acme/tools#7": "open"},
			}
			row.github(linked)
			handler, database := linkedRepositoriesGitHub(t, linked)
			issue := issueInRepository(t, handler, "RELU", "acme/widgets", "An unanswered linked read on /api/v2").Key
			uploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", twoChecks)
			linkPullRequests(t, handler, issue, "https://github.com/acme/tools/pull/7")
			body := resultBody("k1", "pass", linkedCommit, nil)

			// wholeSecondsUp is a wait in the whole seconds Retry-After names, rounded up.
			wholeSecondsUp := func(wait time.Duration) int { return int(math.Ceil(wait.Seconds())) }
			// Where heldLimit is true, the dry run records the limit to end GitHub's wait after the
			// database's now(), and the record answers with the wait left at a later now(); both lie
			// from t0, before the dry run, to t1, after the record. The record's Retry-After then lies
			// from GitHub's wait less t1 - t0, rounded up, to GitHub's wait, while that wait has not
			// run out.
			t0 := databaseNow(t, database.Pool)
			dry := dispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue+"/results/dry-run", body, "alice")
			// beforeRecord and afterRecord are every request GitHub's stand-in has served, whatever
			// the repository, before the record and after it.
			beforeRecord := linked.requests()
			recorded := dispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue+"/results", body, "alice")
			t1, afterRecord := databaseNow(t, database.Pool), linked.requests()
			if row.heldLimit {
				if added := afterRecord[len(beforeRecord):]; len(added) > 0 {
					t.Errorf("the /api/v2 record sent GitHub %q, want no request: the limit Dispatch holds refuses the record, which must send GitHub nothing", added)
				}
				if recordedWait := ratelimittest.RecordedWait(t, database, scope); recordedWait != rateLimitWait {
					t.Errorf("the limit Dispatch holds on %s was recorded with a wait of %v where GitHub named %v", scope, recordedWait, rateLimitWait)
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
			dryCode, dryText := refusalOf(t, dry)
			code, text := refusalOf(t, recorded)
			if dryCode != "GITHUB_UNREADABLE" || code != "GITHUB_UNREADABLE" {
				t.Errorf("the dry run refused %s %q and the record %s %q, want both GITHUB_UNREADABLE", dryCode, dryText, code, text)
			}
			for _, answer := range []struct {
				name     string
				response *httptest.ResponseRecorder
				text     string
				held     bool
			}{{"dry run", dry, dryText, false}, {"record", recorded, text, row.heldLimit}} {
				// The sentence is linkedReadRefusal's: the repository, the commit and Dispatch's words,
				// and, where the answer carries a Retry-After, the wait GitHub named in that header's
				// whole seconds.
				want := fmt.Sprintf("GitHub could not be read for whether acme/tools, a repository the issue links a pull request in, holds commit %s. Nothing was recorded: record the result again", linkedCommit)
				if seconds, err := strconv.Atoi(answer.response.Header().Get("Retry-After")); err == nil {
					want += fmt.Sprintf(" in %s, the wait GitHub named", time.Duration(seconds)*time.Second)
				}
				if answer.text != want {
					t.Errorf("the /api/v2 %s's refusal reads %q, want %q", answer.name, answer.text, want)
				}
				for _, banned := range row.lacks {
					if strings.Contains(answer.text, banned) {
						t.Errorf("the /api/v2 %s's refusal reads %q, want none of GitHub's words %q", answer.name, answer.text, banned)
					}
				}
				header := answer.response.Header().Get("Retry-After")
				if answer.held {
					least, most := wholeSecondsUp(rateLimitWait-t1.Sub(t0)), int(rateLimitWait/time.Second)
					if seconds, err := strconv.Atoi(header); err != nil || seconds < least || seconds > most {
						t.Errorf("the /api/v2 %s carries Retry-After %q, want whole seconds from %d to %d: GitHub's wait less the time the database's clock moved from before the dry run to after the record, rounded up, and GitHub's wait",
							answer.name, header, least, most)
					}
				} else if header != row.dryRetryAfter {
					t.Errorf("the /api/v2 %s carries Retry-After %q, want %q", answer.name, header, row.dryRetryAfter)
				}
			}
			if rows := resultRowsOn(t, database, issue); rows != 0 {
				t.Errorf("the refused /api/v2 record left %d check_results rows, want none", rows)
			}
		})
	}
}

// The /api/v2 app-installation read holds the path's repository to the names GitHub allows, as its
// /api/v1 predecessor does (TestAppInstallationPathIsHeldToTheNamesGitHubAllows): `...git` and
// `.git` leave `..` or an empty name once `.git` is trimmed, and each is 400 INVALID_REPOSITORY,
// the read asking GitHub nothing. The negative control is a path GitHub allows, which the read
// asks GitHub about.
func TestV2RepositoryPathsAreHeldToTheNamesGitHubAllows(t *testing.T) {
	t.Parallel()
	var asked atomic.Int32
	handler := appInstallationServer(t, func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
	})
	for _, path := range []string{"acme/...git", "acme/.git", "acme/.git.git", "acme/...git.git"} {
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/repositories/"+path+"/app-installation", nil, "alice")
		if code, _ := refusalOf(t, response); response.Code != http.StatusBadRequest || code != "INVALID_REPOSITORY" {
			t.Errorf("GET /api/v2/repositories/%s/app-installation: status=%d body=%s, want 400 INVALID_REPOSITORY",
				path, response.Code, response.Body.String())
		}
	}
	if requests := asked.Load(); requests != 0 {
		t.Fatalf("the refused paths sent GitHub %d requests, want none", requests)
	}

	read := dispatchRequest(t, handler, http.MethodGet, "/api/v2/repositories/acme/tools/app-installation", nil, "alice")
	if read.Code != http.StatusOK || decodeBody[appInstallationResponse](t, read).Installed || asked.Load() == 0 {
		t.Fatalf("GET /api/v2/repositories/acme/tools/app-installation: status=%d body=%s after %d GitHub requests, want 200 not installed, GitHub asked",
			read.Code, read.Body.String(), asked.Load())
	}
}

// The mention rules the dispatch_comment tool quotes in Dispatch's words (the contracts'
// COMMENT_MENTION_*_RULE, validateCommentMentions) are POST /api/v2/issues/{key}/comments's own:
// a target of another form, a target named twice and an eleventh target are each 400
// MENTION_INPUT in the same words as POST /api/v1/issues/{key}/comments, and no comment is
// written by either.
func TestV2CommentMentionsAreHeldToTheRulesTheCommentToolQuotes(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createTestIssue(t, handler, "MENV", "Mentions on /api/v2")
	eleven := make([]map[string]any, 11)
	for index := range eleven {
		eleven[index] = map[string]any{"target": fmt.Sprintf("session:s%d", index)}
	}
	for _, row := range []struct {
		name     string
		mentions []map[string]any
		words    string
	}{
		{"a target of another form", []map[string]any{{"target": "architect"}}, "mention target must be role:<name>, session:<id>, or person:<login>"},
		{"a target named twice", []map[string]any{{"target": "role:architect"}, {"target": "role:architect"}}, "mentions must not repeat a target"},
		{"an eleventh target", eleven, "mentions allow at most 10 targets"},
	} {
		body := map[string]any{"body": "Over to you.", "mentions": row.mentions}
		v1 := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", body, "alice")
		v2 := dispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue+"/comments", body, "alice")
		v1Code, v1Text := refusalOf(t, v1)
		v2Code, v2Text := refusalOf(t, v2)
		if v1.Code != http.StatusBadRequest || v2.Code != http.StatusBadRequest || v1Code != "MENTION_INPUT" || v2Code != "MENTION_INPUT" ||
			!strings.Contains(v1Text, row.words) || v2Text != v1Text {
			t.Errorf("%s: /api/v1 %d %s %q, /api/v2 %d %s %q, want both 400 MENTION_INPUT saying %q",
				row.name, v1.Code, v1Code, v1Text, v2.Code, v2Code, v2Text, row.words)
		}
	}
	listed := dispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issue+"/comments", nil, "alice")
	if listed.Code != http.StatusOK || decodeBody[page[map[string]any]](t, listed).Total != 0 {
		t.Fatalf("GET /api/v2/issues/%s/comments: status=%d body=%s, want no comment written", issue, listed.Code, listed.Body.String())
	}
}
