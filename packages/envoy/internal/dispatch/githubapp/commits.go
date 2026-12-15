package githubapp

// commits.go holds this package's reads about one repository's commits: whether the repository
// holds a commit at all, and the reads a recorded check result is placed by — whether a
// commit sits on a branch, a repository's default branch, and the reads of one head a background
// pass fills Envoy's listener records in from (its check runs, its check suites, its commit
// statuses, its workflow runs and the pull requests GitHub names for it).
// Each answers "Dispatch cannot see this repository" through CheckRepositoryResponse, the one
// rule that says what unreadable means — delivery's own read of the pull requests GitHub names
// for a commit (github_prs.go, through readGitHubPage's bounded retry) classifies its answer by
// it too.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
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

// PollResponseLimit bounds the body of polled GitHub reads, in place of the generic
// responseLimit (1 MiB), which a head with many check runs would fail at every pass, for ever.
// A page is 100 objects, and a check run carries both an output.summary and an output.text,
// each of which GitHub caps at 65,535 characters: a full page at both caps is about 13 MB of
// text before the JSON around it. Sixteen MiB is that bound with room over it, derived from
// GitHub's own caps and a full page — not measured against any repository. A head whose answer
// is past it is no failure of the pass that reads it: the pass skips that head, counts it and
// logs it (cireconcile's headFailed). The other reads are far smaller (a page of 100 pull
// requests is well under it) and share it, since one bound is one thing to reason about.
const PollResponseLimit = 16 << 20

// objectsPerPage is the page size the polled reads ask GitHub for, its own maximum: a head with
// few checks is then one request, and a page holding exactly this many says another page may
// follow.
const objectsPerPage = 100

// readConditionalRepositoryJSON is readRepositoryJSON made conditional: it sends the ETag the
// caller remembered from this path's last answer and returns the answer's own ETag beside the
// body, with 304 Not Modified handled, since the caller reads that status itself. It reads
// within PollResponseLimit rather than responseLimit.
func (c *Client) readConditionalRepositoryJSON(ctx context.Context, token, path, repoFull, etag string) ([]byte, int, string, error) {
	body, status, header, err := c.ReadConditionalWithin(ctx, token, path, etag, PollResponseLimit)
	if err != nil {
		return nil, status, "", err
	}
	if err := checkRepositoryResponseAt(status, header, body, repoFull, c.base+path, c.limitNow(), http.StatusNotModified); err != nil {
		return nil, status, "", err
	}
	// GitHub repeats the ETag on a 304; when it does not, the empty value travels to the caller,
	// which decides whether to keep the one it had.
	return body, status, header.Get("ETag"), nil
}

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
	if status == http.StatusForbidden || status == http.StatusNotFound {
		if limited := rateLimitAt(status, header, body, now); limited != nil {
			return limited
		}
		return fmt.Errorf("%w: %s", ErrRepositoryUnreadable, repoFull)
	}
	if err := checkResponseAt(status, header, body, now); err != nil {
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
// long to generate", testdata/compare-not-available.json) means the branch does not contain sha
// too, and answers false with no error, as "ahead" does. The compare is three-dot: GitHub builds
// its diff from the merge base of branch and sha to sha. Where branch contains sha, that merge base
// is sha itself, so the diff is empty, and an empty diff is never too long to generate. So GitHub
// answers `not_available` only where branch does not contain sha, and a caller stores that answer
// as it stores any other (delivery's commit_holds keeps it for good).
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

// MergeBase reads the comparison base of main and head without requesting the first page's files.
func (c *Client) MergeBase(ctx context.Context, token, owner, repo, head string) (string, error) {
	if c == nil {
		return "", ErrNoAppKey
	}
	path := RepoPath(owner, repo) + "/compare/main..." + url.PathEscape(head) + "?per_page=1&page=2"
	body, _, err := c.readRepositoryJSON(ctx, token, path, owner+"/"+repo)
	if err != nil {
		return "", err
	}
	var comparison struct {
		MergeBase struct {
			SHA string `json:"sha"`
		} `json:"merge_base_commit"`
	}
	if err := json.Unmarshal(body, &comparison); err != nil {
		return "", fmt.Errorf("decode merge base: %w", ShownErr(err))
	}
	if !commitSHA.MatchString(comparison.MergeBase.SHA) {
		return "", fmt.Errorf("GitHub answered no whole merge base for %s", head)
	}
	return comparison.MergeBase.SHA, nil
}

// compareNotAvailable reports whether body is GitHub's answer that it cannot build a comparison's
// diff: a JSON object whose `errors` hold one with resource `Comparison` and code `not_available`.
// GitHub sends it with a 422 and the message "Server Error: Sorry, this diff is taking too long to
// generate." (testdata/compare-not-available.json). A body that is not JSON, or whose errors name
// no such comparison, is not it.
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
	body, status, header, err := c.request(ctx, c.TokenScope(token), http.MethodGet, target, "Bearer "+token, mediaTypeSHA, "", nil, responseLimit)
	if err != nil {
		return false, err
	}
	if status == http.StatusUnprocessableEntity && noCommitForSHA(body) {
		return false, nil
	}
	if err := checkRepositoryResponseAt(status, header, body, owner+"/"+repo, target, c.limitNow()); err != nil {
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

// pageNumber is the page a caller asked for, counting from one: a caller that counted from zero,
// or below, asks GitHub for the first page rather than for a page GitHub does not name.
func pageNumber(page int) int {
	if page < 1 {
		return 1
	}
	return page
}

// ObjectPage is one page of a conditional read of GitHub check objects or commit statuses: the
// objects as contracts.GithubCIObservation or contracts.GithubStatusObservation takes them, the
// answer's ETag, whether GitHub answered 304 Not Modified (Objects is then empty), and whether the
// page was full, so a caller knows another page may follow.
type ObjectPage struct {
	Objects     []map[string]any
	ETag        string
	NotModified bool
	Full        bool
}

// CommitCheckRuns reads page page (1-based) of GET
// /repos/{owner}/{repo}/commits/{sha}/check-runs?filter=all&per_page=100, conditional on etag.
// filter=all, not GitHub's default latest, because a run Envoy's listener never recorded may be
// an earlier attempt of a check that has since run again.
func (c *Client) CommitCheckRuns(ctx context.Context, token, owner, repo, sha string, page int, etag string) (ObjectPage, error) {
	if c == nil {
		return ObjectPage{}, ErrNoAppKey
	}
	repoFull := owner + "/" + repo
	path := RepoPath(owner, repo) + "/commits/" + url.PathEscape(sha) +
		"/check-runs?filter=all&per_page=" + strconv.Itoa(objectsPerPage) + "&page=" + strconv.Itoa(pageNumber(page))
	return c.readObjectPage(ctx, token, path, repoFull, etag, func(body []byte) ([]map[string]any, error) {
		var answer struct {
			CheckRuns []map[string]any `json:"check_runs"`
		}
		if err := json.Unmarshal(body, &answer); err != nil {
			return nil, fmt.Errorf("decode the check_runs of %s: %w", repoFull, ShownErr(err))
		}
		return answer.CheckRuns, nil
	})
}

// CommitCheckSuites reads page page (1-based) of GET
// /repos/{owner}/{repo}/commits/{sha}/check-suites?per_page=100, conditional on etag.
func (c *Client) CommitCheckSuites(ctx context.Context, token, owner, repo, sha string, page int, etag string) (ObjectPage, error) {
	if c == nil {
		return ObjectPage{}, ErrNoAppKey
	}
	repoFull := owner + "/" + repo
	path := RepoPath(owner, repo) + "/commits/" + url.PathEscape(sha) +
		"/check-suites?per_page=" + strconv.Itoa(objectsPerPage) + "&page=" + strconv.Itoa(pageNumber(page))
	return c.readObjectPage(ctx, token, path, repoFull, etag, func(body []byte) ([]map[string]any, error) {
		var answer struct {
			CheckSuites []map[string]any `json:"check_suites"`
		}
		if err := json.Unmarshal(body, &answer); err != nil {
			return nil, fmt.Errorf("decode the check_suites of %s: %w", repoFull, ShownErr(err))
		}
		return answer.CheckSuites, nil
	})
}

// CommitStatuses reads page page (1-based) of GET
// /repos/{owner}/{repo}/commits/{sha}/statuses?per_page=100, conditional on etag: every status of
// the commit, newest first, each as GitHub lists it (its id, context, state, created_at,
// target_url, description and creator), a context posted more than once listed once for each,
// pending among them. GitHub's combined status (commits/{sha}/status) lists only each context's
// newest status and no creator, so the read takes the list. A token without Commit statuses is
// answered 403, which is ErrRepositoryUnreadable as every 403 here is.
func (c *Client) CommitStatuses(ctx context.Context, token, owner, repo, sha string, page int, etag string) (ObjectPage, error) {
	if c == nil {
		return ObjectPage{}, ErrNoAppKey
	}
	repoFull := owner + "/" + repo
	path := RepoPath(owner, repo) + "/commits/" + url.PathEscape(sha) +
		"/statuses?per_page=" + strconv.Itoa(objectsPerPage) + "&page=" + strconv.Itoa(pageNumber(page))
	return c.readObjectPage(ctx, token, path, repoFull, etag, decodeObjectList("statuses", repoFull))
}

// CommitWorkflowRuns reads page page (1-based) of GET
// /repos/{owner}/{repo}/actions/runs?head_sha={sha}&per_page=100, conditional on etag: the workflow
// runs of the commit, each as GitHub lists it, whose check_suite_id and event give the event of a
// check run's suite (contracts.GithubWorkflowRunSuiteEvent). A token without Actions is answered
// 403, which is ErrRepositoryUnreadable as every 403 here is.
func (c *Client) CommitWorkflowRuns(ctx context.Context, token, owner, repo, sha string, page int, etag string) (ObjectPage, error) {
	if c == nil {
		return ObjectPage{}, ErrNoAppKey
	}
	repoFull := owner + "/" + repo
	path := RepoPath(owner, repo) + "/actions/runs?head_sha=" + url.QueryEscape(sha) +
		"&per_page=" + strconv.Itoa(objectsPerPage) + "&page=" + strconv.Itoa(pageNumber(page))
	return c.readObjectPage(ctx, token, path, repoFull, etag, func(body []byte) ([]map[string]any, error) {
		var answer struct {
			WorkflowRuns []map[string]any `json:"workflow_runs"`
		}
		if err := json.Unmarshal(body, &answer); err != nil {
			return nil, fmt.Errorf("decode the workflow_runs of %s: %w", repoFull, ShownErr(err))
		}
		return answer.WorkflowRuns, nil
	})
}

// CommitPullRequests reads page page (1-based) of GET
// /repos/{owner}/{repo}/commits/{sha}/pulls?per_page=100, conditional on etag: the pull requests
// GitHub names for the commit, each as GitHub lists it (its number, state and merged_at among its
// fields), and none for a commit no pull request names. A token without Pull requests is answered
// 403, which is ErrRepositoryUnreadable as every 403 here is.
func (c *Client) CommitPullRequests(ctx context.Context, token, owner, repo, sha string, page int, etag string) (ObjectPage, error) {
	if c == nil {
		return ObjectPage{}, ErrNoAppKey
	}
	repoFull := owner + "/" + repo
	path := RepoPath(owner, repo) + "/commits/" + url.PathEscape(sha) +
		"/pulls?per_page=" + strconv.Itoa(objectsPerPage) + "&page=" + strconv.Itoa(pageNumber(page))
	return c.readObjectPage(ctx, token, path, repoFull, etag, decodeObjectList("pull requests", repoFull))
}

// decodeObjectList is the decode of a listing GitHub answers as a bare JSON array of objects, as
// it answers a commit's statuses and its pull requests, rather than an object holding a total and
// the array under a key.
func decodeObjectList(what, repoFull string) func([]byte) ([]map[string]any, error) {
	return func(body []byte) ([]map[string]any, error) {
		var objects []map[string]any
		if err := json.Unmarshal(body, &objects); err != nil {
			return nil, fmt.Errorf("decode the %s of %s: %w", what, repoFull, ShownErr(err))
		}
		return objects, nil
	}
}

// readObjectPage reads one page of a commit's listing: path is the page's whole API path, and
// objects decodes the answer GitHub sends -- {"total_count":n,"<key>":[…]}, or a bare array for
// the listings GitHub answers so (decodeObjectList) -- into the objects that listing carries. The
// caller passes that decode rather than the key's name, so a listing nobody has written a decode
// for cannot be asked for at all, where a name this function chose a field by could answer no
// objects and no error. Each decode takes the objects alone into maps, as the webhook's own bodies
// reach contracts.GithubCIObservation: total_count is GitHub's count of the whole list, which the
// page size and Full already say what a caller needs of. A refusal that is ErrRepositoryUnreadable
// names GitHub's own status, 403 or 404, which that error leaves out, so a caller that logs it
// names GitHub's answer.
func (c *Client) readObjectPage(ctx context.Context, token, path, repoFull, etag string, objects func([]byte) ([]map[string]any, error)) (ObjectPage, error) {
	body, status, answerETag, err := c.readConditionalRepositoryJSON(ctx, token, path, repoFull, etag)
	if err != nil {
		if status != 0 && errors.Is(err, ErrRepositoryUnreadable) {
			err = fmt.Errorf("GitHub answered %d to GET %s: %w", status, ShownBody(c.base+path), err)
		}
		return ObjectPage{}, err
	}
	if status == http.StatusNotModified {
		return ObjectPage{ETag: answerETag, NotModified: true}, nil
	}
	decoded, err := objects(body)
	if err != nil {
		return ObjectPage{}, err
	}
	return ObjectPage{Objects: decoded, ETag: answerETag, Full: len(decoded) == objectsPerPage}, nil
}
