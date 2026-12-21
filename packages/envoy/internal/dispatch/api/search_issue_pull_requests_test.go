package api

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The search table reads an issue's external link as a pull request by the pattern delivery reads
// the pull requests an issue links by, so an issue is found by every pull request the results read
// takes for its link and by no other: the function that makes an issue's lines
// (search_items_issue_lines, migration 20261220191941) matches each link against the very text of
// refs.PullRequestURLPattern.
//
// Negative control: a function whose pattern drops the case of the scheme and the host fails.
func TestTheSearchTableReadsAPullRequestLinkAsDeliveryDoes(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	var source string
	if err := database.Pool.QueryRow(context.Background(),
		`select prosrc from pg_proc where oid = 'public.search_items_issue_lines(text)'::regprocedure`).Scan(&source); err != nil {
		t.Fatalf("read search_items_issue_lines' source: %v", err)
	}
	if !strings.Contains(source, "'"+refs.PullRequestURLPattern+"'") {
		t.Fatalf("search_items_issue_lines matches no link by refs.PullRequestURLPattern %q:\n%s", refs.PullRequestURLPattern, source)
	}
}

// Two questions people asked Dispatch's search, each answered by a pull request that an issue
// links (the pull request's title as GitHub holds it), which found nothing while an issue's row
// held only its key, its title and its spec.
const (
	issuePullRequestsProject = "RLINK"
	issuePullRequestsRepo    = "acme/legion"
)

// issuePullRequestsCase is one of the two questions: the issue that links the pull request whose
// title answers it, and a comment that holds fewer of the question's words than that title. The
// comment is about as long as the issue's text (its key, title, the pull request's line and the
// line's slash words), so BM25's length normalization, which favours a short text, weighs the two
// alike and the order says which holds more of the question's words. A one-line comment holding
// two of the words (`The web build is slow on this branch.`) outranks the budgets issue, whose
// text holds three: the issue is a hit, below it.
type issuePullRequestsCase struct {
	question, issueTitle, distractor string
	number                           int
	pullRequestTitle                 string
}

var issuePullRequestsCases = []issuePullRequestsCase{
	{
		question:   "Which pull request made the going answer loop run on agentloop?",
		issueTitle: "Move the envoy replies onto the shared runner",
		distractor: "The answer came back after the loop ended, and the replies on the shared queue waited for the next tick " +
			"of the worker before they reached anyone.",
		number:           10240,
		pullRequestTitle: "feat(envoy): the going answer loop runs on agentloop (INFRA-1588 S2)",
	},
	{
		question:   "Which pull request added the per-route JavaScript byte budgets to the Dispatch web build?",
		issueTitle: "Keep the bundle small",
		distractor: "The web build broke when the deploy job ran out of disk on the runner last night, so the bundle check " +
			"never ran and nobody saw the size.",
		number:           10140,
		pullRequestTitle: "each route's, the entry chunk's and the lazily loaded JavaScript held to committed budgets",
	},
}

// issuePullRequestsFixture is the project: for each case an issue with its distractor comment and
// the head row of its pull request, which the issue links where linked is set.
type issuePullRequestsFixture struct {
	handler http.Handler
	// issues and distractors are each case's issue key and comment id, in issuePullRequestsCases'
	// order.
	issues, distractors []string
}

// seedIssuePullRequests writes the fixture. Each issue's title and the comments hold none of the
// words its pull request's title shares with the question beyond the distractor's own, so the issue
// is found by its link's line or not at all.
func seedIssuePullRequests(t *testing.T, linked bool) issuePullRequestsFixture {
	t.Helper()
	handler, database := newTestHandlerWithStore(t)
	f := issuePullRequestsFixture{handler: handler}
	for at, c := range issuePullRequestsCases {
		var key string
		if at == 0 {
			key = createInteractionIssue(t, handler, issuePullRequestsProject, c.issueTitle, "").Key
		} else {
			created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
				"project": issuePullRequestsProject, "title": c.issueTitle, "force": true,
			}, "alice")
			if created.Code != http.StatusCreated {
				t.Fatalf("create the issue %q: status=%d body=%s", c.issueTitle, created.Code, created.Body.String())
			}
			key = decodeBody[struct {
				Key string `json:"key"`
			}](t, created).Key
		}
		f.issues = append(f.issues, key)
		pullRequestURL := fmt.Sprintf("https://github.com/%s/pull/%d", issuePullRequestsRepo, c.number)
		seedExec(t, database, "the head of "+pullRequestURL, `
			insert into pull_request_heads (repo, number, head_sha, state, title, url)
			values ($1, $2, $3, 'merged', $4, $5)`,
			issuePullRequestsRepo, c.number, fmt.Sprintf("%040d", c.number), c.pullRequestTitle, pullRequestURL)
		if linked {
			if response := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{
				"external_links": []map[string]string{{"url": pullRequestURL}},
			}, "alice"); response.Code != http.StatusOK {
				t.Fatalf("link %s to %s: status=%d body=%s", pullRequestURL, key, response.Code, response.Body.String())
			}
		}
		commented := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/comments",
			map[string]any{"body": c.distractor}, "bob")
		if commented.Code != http.StatusCreated {
			t.Fatalf("comment on %s: status=%d body=%s", key, commented.Code, commented.Body.String())
		}
		f.distractors = append(f.distractors, decodeBody[struct {
			ID string `json:"id"`
		}](t, commented).ID)
	}
	return f
}

// search answers q in the fixture's project, of every kind, with keywords_only set to mode.
func (f issuePullRequestsFixture) search(t *testing.T, q, mode string) displaymodel.SearchResponse {
	t.Helper()
	return searchResponse(t, f.handler, url.Values{"q": {q}, "project": {issuePullRequestsProject}, "keywords_only": {mode}}.Encode())
}

// issuePullRequestsPlaces is the place of each result of body by its kind and id.
func issuePullRequestsPlaces(body displaymodel.SearchResponse) map[string]int {
	places := map[string]int{}
	for place, result := range body.Results {
		places[result.Kind+" "+result.ID] = place
	}
	return places
}

// The card's two questions find the issue that links the pull request answering each, through the
// search route and the bm25 read of search_items, with keywords only and without: the issue's row
// holds the line `acme/legion#<number> <title>` of the pull request its external link names, so the
// question's words in that title are the issue's words, and the issue ranks above a comment that
// holds fewer of them.
//
// Negative control: at 8a97005a, whose issue row holds only the key, the title and the spec, both
// questions answer the distractor comment and no issue; seen failing so.
func TestAnIssueIsFoundByTheTitleOfThePullRequestItLinks(t *testing.T) {
	t.Parallel()
	f := seedIssuePullRequests(t, true)
	for _, mode := range []string{"true", "false"} {
		for at, c := range issuePullRequestsCases {
			body := f.search(t, c.question, mode)
			places := issuePullRequestsPlaces(body)
			issue, found := places["issue "+f.issues[at]]
			distractor, read := places["comment "+f.distractors[at]]
			if !found || !read || issue > distractor {
				t.Errorf("keywords_only=%s: q=%q answers %v; want the issue %s, and ahead of the comment %s that holds fewer of its words",
					mode, c.question, slashWordsResultIDs(body), f.issues[at], f.distractors[at])
			}
		}
	}
}

// The same fixture without the links finds no issue for either question, though it finds the
// distractor comment: the issue is found by its link's line and by nothing else of its own.
//
// Negative control: with the links seeded (seedIssuePullRequests(t, true)) each question answers
// its issue, failing both rows; seen failing so at this change's head.
func TestAnIssueWithoutTheLinkIsNotFoundByThePullRequestsTitle(t *testing.T) {
	t.Parallel()
	f := seedIssuePullRequests(t, false)
	for _, mode := range []string{"true", "false"} {
		for at, c := range issuePullRequestsCases {
			body := f.search(t, c.question, mode)
			places := issuePullRequestsPlaces(body)
			_, read := places["comment "+f.distractors[at]]
			if slices.ContainsFunc(body.Results, func(result displaymodel.SearchResult) bool { return result.Kind == "issue" }) || !read {
				t.Errorf("keywords_only=%s: q=%q answers %v; want no issue, and the comment %s", mode, c.question, slashWordsResultIDs(body),
					f.distractors[at])
			}
		}
	}
}
