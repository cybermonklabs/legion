package githubapp

// commits.go holds this package's reads about one repository's commits: whether the repository
// holds a commit at all, and the reads a recorded check result is placed by — whether a
// commit sits on a branch, a repository's default branch, and the reads of one pull request's
// head a background pass fills Envoy's listener records in from (its check runs, its check suites,
// its commit statuses and its GitHub Actions workflow runs).
// Each answers "Dispatch cannot see this repository" through CheckRepositoryResponse, the one
// rule that says what unreadable means — delivery's own read of the pull requests GitHub names
// for a commit (github_prs.go, through readGitHubPage's bounded retry) classifies its answer by
// it too.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/google/go-github/v93/github"
)

// readRepositoryJSON performs one GET of path (an API path under the API origin) with an
// installation token, through Client.Read, and answers the body of a read of repoFull whose
// answer is JSON, classified by CheckRepositoryResponse: a status the caller names in handled
// comes back as its own status for the caller to read, any other failure as the error that rule
// names.
func (c *Client) readRepositoryJSON(ctx context.Context, token, path, repoFull string, handled ...int) ([]byte, int, error) {
	body, status, header, err := c.Read(ctx, token, path)
	if err != nil {
		return nil, status, err
	}
	if err := checkRepositoryResponseAt(status, header, body, repoFull, c.base+path, c.limitNow(), handled...); err != nil {
		return nil, status, err
	}
	return body, status, nil
}

// PollResponseLimit bounds polled GitHub reads, including each page of the check and
// status listings, in place of the generic responseLimit (1 MiB).
// A page is 100 objects, and a check run carries both an output.summary and an output.text,
// each of which GitHub caps at 65,535 characters: a full page at both caps is about 13 MB of
// text before the JSON around it. Sixteen MiB is that bound with room over it, derived from
// GitHub's own caps and a full page — not measured against any repository. A head whose answer
// is past it is no failure of the pass that reads it: the pass skips that head, counts it and
// logs it (cireconcile's headFailed). The other reads are far smaller (a page of 100 pull
// requests is well under it) and share it, since one bound is one thing to reason about.
const PollResponseLimit = 16 << 20

// objectsPerPage is GitHub's maximum page size for checks and commit statuses.
const objectsPerPage = 100

// CheckRepositoryResponse classifies one repository read's answer. A 200, or a status the caller
// names in handled and reads itself, is no error. A 403 or 404 is ErrRepositoryUnreadable — the
// installation may not read this resource, or cannot see the repository at all — which the
// results read takes as unknown, never as a commit it placed elsewhere. A rate limit behind
// either status is the *RateLimitError instead. Any other status is the error CheckResponse
// makes, named by the target as ShownBody shows it. repoFull is the `owner/repo` the error names.
// A rate limit's wait is read against time.Now; the client's own reads take it against its clock
// (checkRepositoryResponseAt, limitNow).
func CheckRepositoryResponse(status int, header http.Header, body []byte, repoFull, target string, handled ...int) error {
	return checkRepositoryResponseAt(status, header, body, repoFull, target, time.Now(), handled...)
}

// checkRepositoryResponseAt is CheckRepositoryResponse with a rate limit's wait read against now.
func checkRepositoryResponseAt(status int, header http.Header, body []byte, repoFull, target string, now time.Time, handled ...int) error {
	if status == http.StatusOK || slices.Contains(handled, status) {
		return nil
	}
	if limited := rateLimitAt(status, header, body, now); limited != nil {
		if status == http.StatusForbidden {
			return limited
		}
		return fmt.Errorf("GET %s: %w", ShownBody(target), limited)
	}
	return checkRepositoryStatus(status, body, repoFull, target)
}

func checkRepositoryStatus(status int, body []byte, repoFull, target string) error {
	if status == http.StatusForbidden || status == http.StatusNotFound {
		return fmt.Errorf("%w: %s", ErrRepositoryUnreadable, repoFull)
	}
	if err := checkStatus(status, body); err != nil {
		return fmt.Errorf("GET %s: %w", ShownBody(target), err)
	}
	return nil
}

// ErrCompareNotFound is GitHub's answer that it cannot compare the pair CommitOnBranch asks about:
// the compare's 404 that is no rate limit, always wrapped together with ErrRepositoryUnreadable,
// and its 422 whose message begins `No commit found`, wrapped together with the error any 422 is.
// GitHub answers the 404 for a commit or a comparison it does not have in a repository it can read
// and for a repository the installation cannot see, so only a caller that knows the repository
// readable may take it for an answer about the pair (delivery's attribution step). No other answer
// is it, any other 422 included. The 422 `not_available` is no failure at all but CommitOnBranch's
// answer "does not hold" (compareNotAvailable). GitHub documents 422 as "Validation failed, or the
// endpoint has been spammed", so a throttled compare carries the status of a commit it does not
// have, and only the body tells them apart.
var ErrCompareNotFound = errors.New("GitHub cannot compare the pair")

// CommitOnBranch reports whether sha is the head of branch or one of its ancestors.
// GitHub's compare endpoint returns "identical" for the head and "behind" for an ancestor.
// "ahead" and "diverged" both mean the branch does not contain sha.
//
// This request asks for page 2 with one commit per page and decodes only status.
// [GitHub's compare documentation] says the list of changed files appears only on page 1: up
// to 300 files with their patches, which can put page 1 over the client's 1 MiB limit, while
// every page carries status.
//
// GitHub's 422 whose errors name the Comparison `not_available` ("Sorry, this diff is taking too
// long to generate", internal/githubtest/testdata/compare-not-available.json) means the branch
// does not contain sha too, and answers false with no error, as "ahead" does. The compare is
// three-dot: GitHub builds its diff from the merge base of branch and sha to sha. Where branch
// contains sha, that merge base is sha itself, so the diff is empty, and an empty diff is never
// too long to generate. So GitHub answers `not_available` only where branch does not contain sha,
// and a caller stores that answer as it stores any other (delivery's commit_holds keeps it for
// good).
//
// A 403 or 404 that is not a rate limit returns ErrRepositoryUnreadable, and a 404 returns
// ErrCompareNotFound wrapped together with it, so a caller can tell the two apart while every
// test of ErrRepositoryUnreadable still holds for both. A 403 says the installation may not read
// the repository. GitHub also returns 404 for a missing commit, so a 404 proves neither that the
// branch lacks the commit nor that the App cannot read the repository. Any other 422 returns
// GitHub's status (StatusError), with ErrCompareNotFound wrapped together with it where the message
// begins `No commit found`, and alone where it begins with anything else. This read decides how
// GitHub's answer to the compare is classed: the `not_available` answer, the pair's failure it tags
// ErrCompareNotFound, and every other failure, which it leaves untagged. A caller reads that tag
// (delivery's pairFailure).
//
// [GitHub's compare documentation]: https://docs.github.com/en/rest/commits/commits#compare-two-commits
func (c *Client) CommitOnBranch(ctx context.Context, token, owner, repo, branch, sha string) (bool, error) {
	if c == nil {
		return false, ErrNoAppKey
	}
	// The three dots are the comparison's own syntax and travel unescaped; each side is escaped
	// on its own so a `/` in a branch name travels as %2F.
	path := RepoPath(owner, repo) +
		"/compare/" + url.PathEscape(branch) + "..." + url.PathEscape(sha) + "?per_page=1&page=2"
	// readRepositoryJSON's read, made in place: the body of a failed answer, which that read does not
	// return, is what tells GitHub's 422 for the pair, and its 422 `not_available`, from its other
	// 422s.
	body, status, header, err := c.Read(ctx, token, path)
	if err != nil {
		return false, err
	}
	if err := checkRepositoryResponseAt(status, header, body, owner+"/"+repo, c.base+path, c.limitNow()); err != nil {
		if status == http.StatusNotFound && errors.Is(err, ErrRepositoryUnreadable) ||
			status == http.StatusUnprocessableEntity && strings.HasPrefix(responseMessage(body), "No commit found") {
			return false, fmt.Errorf("%w: %w", ErrCompareNotFound, err)
		}
		if status == http.StatusUnprocessableEntity && compareNotAvailable(body) {
			return false, nil
		}
		return false, err
	}
	var comparison struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(body, &comparison); err != nil {
		return false, fmt.Errorf("decode the comparison of %s/%s %s...%s: %w", owner, repo, branch, sha, ShownErr(err))
	}
	return comparison.Status == "behind" || comparison.Status == "identical", nil
}

// compareNotAvailable reports whether body is GitHub's answer that it cannot build a comparison's
// diff: a JSON object whose `errors` hold one with resource `Comparison` and code `not_available`.
// GitHub sends it with a 422 and the message "Server Error: Sorry, this diff is taking too long to
// generate." (internal/githubtest/testdata/compare-not-available.json). A body that is not JSON,
// or whose errors name no such comparison, is not it.
func compareNotAvailable(body []byte) bool {
	var answer struct {
		Errors []struct {
			Resource string `json:"resource"`
			Code     string `json:"code"`
		} `json:"errors"`
	}
	if json.Unmarshal(body, &answer) != nil {
		return false
	}
	for _, refusal := range answer.Errors {
		if refusal.Resource == "Comparison" && refusal.Code == "not_available" {
			return true
		}
	}
	return false
}

// HasCommit answers whether the repository holds sha
// (`GET /repos/{owner}/{repo}/commits/{sha}`). Measured against GitHub on 2026-11-05: that
// path answers 200 for a commit a repository the caller can read holds, 422 with the message
// `No commit found for SHA: <sha>` for one it does not, and 404 Not Found for a repository
// the caller cannot see. That split is the whole mechanism of this read: a (false, nil)
// answer comes of that one 422 and of nothing else, and it is the only proof of absence
// Dispatch has.
//
// The status alone does not make the proof. GitHub documents 422 on this path as "Validation
// failed, or the endpoint has been spammed", so a throttled read carries the same status as a
// commit that is not there; the message is what tells them apart (noCommitForSHA).
//
// Every other answer is the error, which says that Dispatch cannot tell rather than that the
// commit is missing: any other 422, the 403 and the 404 CheckRepositoryResponse makes
// ErrRepositoryUnreadable of, a rate limit, a 5xx, a transport failure, and a nil client as
// ErrNoAppKey, the way CommitOnBranch answers it. The 404 is unusable on its own either way —
// it is GitHub's answer for an unreadable repository and, as CommitOnBranch's comment records,
// for a commit a readable repository does not have.
//
// A held commit's body is read for nothing, so the read asks GitHub for the smallest answer
// that path sends: `Accept: application/vnd.github.sha`, whose answer is the commit's SHA on
// one line, in place of the commit object with its message, its parents and every file's
// patch. That media type asks for the shape of a commit, and GitHub sends a failure as JSON
// under it as under any other, so the 422's message still arrives. Ref reads the same path
// that way, for the same reason; this read cannot call Ref, which folds 404 and 422 into one
// ErrNoBranch and so loses the split the classification above turns on.
func (c *Client) HasCommit(ctx context.Context, token, owner, repo, sha string) (bool, error) {
	if c == nil {
		return false, ErrNoAppKey
	}
	target := c.base + RepoPath(owner, repo) + "/commits/" + url.PathEscape(sha)
	body, status, _, err := c.readREST(ctx, http.MethodGet, target, token, restOptions{scope: c.TokenScope(token), accept: mediaTypeSHA})
	if err != nil {
		return false, err
	}
	if status == http.StatusUnprocessableEntity && noCommitForSHA(body) {
		return false, nil
	}
	if err := checkRepositoryStatus(status, body, owner+"/"+repo, target); err != nil {
		return false, err
	}
	return true, nil
}

// noCommitForSHA reports whether a body is the one GitHub sends for a commit a readable
// repository does not hold: a JSON object whose `message` begins `No commit found for SHA`,
// which GitHub follows with the SHA that was asked about. A body that is not JSON, and a
// message that begins with anything else — the validation failure and the spammed endpoint
// GitHub names for the same status — is no proof of absence.
func noCommitForSHA(body []byte) bool {
	return strings.HasPrefix(responseMessage(body), "No commit found for SHA")
}

// responseMessage is the `message` of body, the JSON object GitHub answers a refused request
// with, and "" for a body that is not JSON or names none.
func responseMessage(body []byte) string {
	var answer struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(body, &answer) != nil {
		return ""
	}
	return answer.Message
}

// DefaultBranch is the name of the repository's default branch (`GET /repos/{owner}/{repo}`,
// `default_branch` alone), the branch a default-branch result's commit must be on, and one of
// the two an after-merge result's commit may be on (the other is the base branch its issue's pull
// request merged into). A 403 or 404 is ErrRepositoryUnreadable.
func (c *Client) DefaultBranch(ctx context.Context, token, owner, repo string) (string, error) {
	if c == nil {
		return "", ErrNoAppKey
	}
	path := RepoPath(owner, repo)
	body, _, err := c.readRepositoryJSON(ctx, token, path, owner+"/"+repo)
	if err != nil {
		return "", err
	}
	var repository struct {
		DefaultBranch string `json:"default_branch"`
	}
	if err := json.Unmarshal(body, &repository); err != nil {
		return "", fmt.Errorf("decode %s/%s: %w", owner, repo, ShownErr(err))
	}
	if repository.DefaultBranch == "" {
		return "", fmt.Errorf("%s/%s: GitHub named no default branch", owner, repo)
	}
	return repository.DefaultBranch, nil
}

// RepoPath is the API path of owner/repo, each part escaped as CommitOnBranch escapes its own.
func RepoPath(owner, repo string) string {
	return "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo)
}

// PageLimitError means GitHub named a next page after the caller's final page.
type PageLimitError int

func (limit PageLimitError) Error() string {
	return fmt.Sprintf("the listing did not end within %d pages", int(limit))
}

// CommitCheckRuns lists every run of the commit, including earlier attempts
// (filter=all). before runs ahead of each page when supplied.
func (c *Client) CommitCheckRuns(ctx context.Context, token, owner, repo, sha string, maxPages int, before func()) ([]github.CheckRun, error) {
	var runs []github.CheckRun
	if err := c.scanCommitCheckRuns(ctx, token, owner, repo, sha, maxPages, before, appendPage(&runs)); err != nil {
		return nil, err
	}
	return runs, nil
}

// ScanCommitCheckRuns calls visit for each linked page of a commit's check runs.
// A caller that selects only a few runs need not keep all of the other pages.
func (c *Client) ScanCommitCheckRuns(ctx context.Context, token, owner, repo, sha string, maxPages int, visit func([]github.CheckRun)) error {
	return c.scanCommitCheckRuns(ctx, token, owner, repo, sha, maxPages, nil, visit)
}

func (c *Client) scanCommitCheckRuns(ctx context.Context, token, owner, repo, sha string, maxPages int, before func(), visit func([]github.CheckRun)) error {
	return scanCommitObjects(ctx, c, token, owner, repo, sha, "/check-runs?filter=all", "check_runs", maxPages, before, visit,
		func(body []byte) ([]github.CheckRun, error) {
			var answer struct {
				Runs []github.CheckRun `json:"check_runs"`
			}
			err := json.Unmarshal(body, &answer)
			return answer.Runs, err
		}, func(run *github.CheckRun) string {
			switch {
			case run.GetID() <= 0:
				return "id"
			case run.GetName() == "":
				return "name"
			case run.GetStatus() == "":
				return "status"
			}
			return ""
		})
}

// CommitCheckSuites lists every check suite of the commit.
func (c *Client) CommitCheckSuites(ctx context.Context, token, owner, repo, sha string, maxPages int, before func()) ([]github.CheckSuite, error) {
	var suites []github.CheckSuite
	err := scanCommitObjects(ctx, c, token, owner, repo, sha, "/check-suites", "check_suites", maxPages, before, appendPage(&suites),
		func(body []byte) ([]github.CheckSuite, error) {
			var answer struct {
				Suites []github.CheckSuite `json:"check_suites"`
			}
			err := json.Unmarshal(body, &answer)
			return answer.Suites, err
		}, func(suite *github.CheckSuite) string {
			switch {
			case suite.GetID() <= 0:
				return "id"
			case suite.GetStatus() == "":
				return "status"
			}
			return ""
		})
	if err != nil {
		return nil, err
	}
	return suites, nil
}

// CommitStatuses lists the statuses of the commit from GitHub's combined
// status endpoint. The combined state itself is not used.
func (c *Client) CommitStatuses(ctx context.Context, token, owner, repo, sha string, maxPages int, before func()) ([]github.RepoStatus, error) {
	var statuses []github.RepoStatus
	err := scanCommitObjects(ctx, c, token, owner, repo, sha, "/status", "statuses", maxPages, before, appendPage(&statuses),
		func(body []byte) ([]github.RepoStatus, error) {
			var answer struct {
				Statuses []github.RepoStatus `json:"statuses"`
			}
			err := json.Unmarshal(body, &answer)
			return answer.Statuses, err
		}, missingStatusMember)
	if err != nil {
		return nil, err
	}
	return statuses, nil
}

// HeadWorkflowRun is one GitHub Actions workflow run of a head commit: its id, the id of the check
// suite it runs as, the event that started it, lower case as GitHub spells it, its workflow file,
// its attempt and when that attempt started, as GitHub gives it ("" where it gives none).
type HeadWorkflowRun struct {
	ID           int64  `json:"id"`
	CheckSuiteID int64  `json:"check_suite_id"`
	Event        string `json:"event"`
	Path         string `json:"path"`
	RunAttempt   int    `json:"run_attempt"`
	RunStartedAt string `json:"run_started_at"`
}

// HeadWorkflowRuns lists GET /repos/{owner}/{repo}/actions/runs?head_sha={sha} within
// PollResponseLimit, since each run carries its repository and its head repository whole, which
// puts a full page past responseLimit. It takes of each run its id, its check suite's id, its
// event, its workflow file and its attempt with that attempt's start. A check run and a check suite
// name no workflow event; this listing is where GitHub pairs a suite with the event that started
// its workflow. It gives each run's newest attempt alone. A token without Actions read is answered
// 403, which is ErrRepositoryUnreadable as every 403 here is.
func (c *Client) HeadWorkflowRuns(ctx context.Context, token, owner, repo, sha string, maxPages int, before func()) ([]HeadWorkflowRun, error) {
	var runs []HeadWorkflowRun
	err := scanObjects(ctx, c, token, owner+"/"+repo, RepoPath(owner, repo)+"/actions/runs?head_sha="+url.QueryEscape(sha),
		"workflow runs", maxPages, before, appendPage(&runs),
		func(body []byte) ([]HeadWorkflowRun, error) {
			var answer struct {
				Runs []HeadWorkflowRun `json:"workflow_runs"`
			}
			err := json.Unmarshal(body, &answer)
			return answer.Runs, err
		}, func(*HeadWorkflowRun) string { return "" })
	if err != nil {
		return nil, err
	}
	return runs, nil
}

// errStatusListCapped ends CommitStatusList's walk at its page cap, which it answers as a list
// that is not complete rather than as an error.
var errStatusListCapped = errors.New("githubapp: the status list reached its page cap")

// CommitStatusList reads the commit's status list, GET /repos/{owner}/{repo}/commits/{sha}/statuses,
// newest first, each status with its creator (nil where GitHub names none), following GitHub's
// next-page links: where want names contexts, until every one of them has been seen; where it
// names none, to the end; at most maxPages pages either way. Unlike CommitStatuses, whose
// combined status carries no creator, this list names who set each status. before, where it is not
// nil, runs before each page's request. end is whether the read reached the list's last page: only
// then does the read hold each creator's newest status of each context, since a read that stopped
// once it saw every wanted context, or at maxPages, may not have reached a creator whose newest
// status is on a later page. A page GitHub refuses, or one that does not decode, ends the read with
// its error, beside the statuses the pages before it held.
func (c *Client) CommitStatusList(ctx context.Context, token, owner, repo, sha string, want map[string]bool, maxPages int, before func()) (statuses []github.RepoStatus, end bool, err error) {
	if c == nil {
		return nil, false, ErrNoAppKey
	}
	path := RepoPath(owner, repo) + "/commits/" + url.PathEscape(sha) + "/statuses"
	repoFull := owner + "/" + repo
	unseen := maps.Clone(want)
	err = c.walkPages(path, pageWalk{perPage: objectsPerPage, maxPages: maxPages, capped: errStatusListCapped}, func(target string, _ int) (*github.Response, bool, error) {
		if before != nil {
			before()
		}
		page, response, err := readCommitPage(ctx, c, token, target, repoFull, "statuses", decodeStatusList, missingStatusMember)
		if err != nil {
			return nil, false, err
		}
		statuses = append(statuses, page...)
		end = response.NextPage == 0
		for i := range page {
			delete(unseen, page[i].GetContext())
		}
		return response, len(want) > 0 && len(unseen) == 0, nil
	})
	if err != nil && !errors.Is(err, errStatusListCapped) {
		return statuses, false, err
	}
	return statuses, end && err == nil, nil
}

// decodeStatusList decodes one page of a commit's status list, a JSON array of statuses.
func decodeStatusList(body []byte) ([]github.RepoStatus, error) {
	var statuses []github.RepoStatus
	err := json.Unmarshal(body, &statuses)
	return statuses, err
}

// missingStatusMember names the first member a status needs that it lacks, "" where it has all.
func missingStatusMember(status *github.RepoStatus) string {
	switch {
	case status.GetID() <= 0:
		return "id"
	case status.GetContext() == "":
		return "context"
	case status.GetState() == "":
		return "state"
	}
	return ""
}

func appendPage[Item any](items *[]Item) func([]Item) {
	return func(page []Item) {
		if *items == nil {
			*items = page
		} else {
			*items = append(*items, page...)
		}
	}
}

func scanCommitObjects[Item any](ctx context.Context, c *Client, token, owner, repo, sha, endpoint, field string, maxPages int, before func(), visit func([]Item), decode func([]byte) ([]Item, error), missing func(*Item) string) error {
	return scanObjects(ctx, c, token, owner+"/"+repo, RepoPath(owner, repo)+"/commits/"+url.PathEscape(sha)+endpoint, field, maxPages, before, visit, decode, missing)
}

func scanObjects[Item any](ctx context.Context, c *Client, token, repoFull, path, field string, maxPages int, before func(), visit func([]Item), decode func([]byte) ([]Item, error), missing func(*Item) string) error {
	if c == nil {
		return ErrNoAppKey
	}
	return c.walkPages(path, pageWalk{perPage: objectsPerPage, maxPages: maxPages, capped: PageLimitError(maxPages)}, func(target string, _ int) (*github.Response, bool, error) {
		if before != nil {
			before()
		}
		page, response, err := readCommitPage(ctx, c, token, target, repoFull, field, decode, missing)
		if err != nil {
			return nil, false, err
		}
		visit(page)
		return response, false, nil
	})
}

func readCommitPage[Item any](ctx context.Context, c *Client, token, target, repoFull, field string, decode func([]byte) ([]Item, error), missing func(*Item) string) ([]Item, *github.Response, error) {
	body, status, _, response, err := c.readListPage(ctx, token, target, restOptions{scope: c.TokenScope(token), limit: PollResponseLimit}, nil)
	if err == nil {
		err = checkRepositoryStatus(status, body, repoFull, target)
	}
	if err != nil {
		return nil, response, err
	}
	items, err := decode(body)
	if err != nil {
		return nil, response, fmt.Errorf("decode the %s of %s: %w", field, repoFull, ShownErr(err))
	}
	for i := range items {
		if member := missing(&items[i]); member != "" {
			return nil, response, fmt.Errorf("decode the %s of %s: item %d is missing %s", field, repoFull, i+1, member)
		}
	}
	return items, response, nil
}
