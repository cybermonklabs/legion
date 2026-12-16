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
	"net/http"
	"net/url"
	"slices"
	"strconv"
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

// CheckRunPage is one page of a commit's check runs as GitHub lists them, and whether the page was
// full, so a caller knows another page may follow.
type CheckRunPage struct {
	Runs []github.CheckRun
	Full bool
}

// CheckSuitePage is one page of a commit's check suites as GitHub lists them, and whether the page
// was full, so a caller knows another page may follow.
type CheckSuitePage struct {
	Suites []github.CheckSuite
	Full   bool
}

// CommitCheckRuns reads page page (1-based) of GET
// /repos/{owner}/{repo}/commits/{sha}/check-runs?filter=all&per_page=100, unconditionally and
// within PollResponseLimit. filter=all, not GitHub's default latest, because a run Envoy's
// listener never recorded may be an earlier attempt of a check that has since run again. A run
// with no id, no name or no status fails the page (readCommitPage): every caller takes a run by
// its id and its name and judges it by its status.
func (c *Client) CommitCheckRuns(ctx context.Context, token, owner, repo, sha string, page int) (CheckRunPage, error) {
	if c == nil {
		return CheckRunPage{}, ErrNoAppKey
	}
	path := RepoPath(owner, repo) + "/commits/" + url.PathEscape(sha) +
		"/check-runs?filter=all&per_page=" + strconv.Itoa(objectsPerPage) + "&page=" + strconv.Itoa(pageNumber(page))
	runs, err := readCommitPage(ctx, c, token, path, owner+"/"+repo, "check_runs",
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
	if err != nil {
		return CheckRunPage{}, err
	}
	return CheckRunPage{Runs: runs, Full: len(runs) == objectsPerPage}, nil
}

// CommitCheckSuites reads page page (1-based) of GET
// /repos/{owner}/{repo}/commits/{sha}/check-suites?per_page=100, unconditionally and within
// PollResponseLimit. A suite with no id, no status or no head_sha fails the page (readCommitPage):
// every caller takes a suite by its id, judges it by its status and records it at its head.
func (c *Client) CommitCheckSuites(ctx context.Context, token, owner, repo, sha string, page int) (CheckSuitePage, error) {
	if c == nil {
		return CheckSuitePage{}, ErrNoAppKey
	}
	path := RepoPath(owner, repo) + "/commits/" + url.PathEscape(sha) +
		"/check-suites?per_page=" + strconv.Itoa(objectsPerPage) + "&page=" + strconv.Itoa(pageNumber(page))
	suites, err := readCommitPage(ctx, c, token, path, owner+"/"+repo, "check_suites",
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
			case suite.GetHeadSHA() == "":
				return "head_sha"
			}
			return ""
		})
	if err != nil {
		return CheckSuitePage{}, err
	}
	return CheckSuitePage{Suites: suites, Full: len(suites) == objectsPerPage}, nil
}

// StatusPage is one page of a commit's statuses as GitHub lists them, and whether the page was
// full, so a caller knows another page may follow.
type StatusPage struct {
	Statuses []github.RepoStatus
	Full     bool
}

// CommitStatusList reads page page (1-based) of GET
// /repos/{owner}/{repo}/commits/{sha}/statuses?per_page=100, unconditionally and within
// PollResponseLimit: every status of every context of the commit, newest first, each with the
// account that created it (creator, which GitHub answers null where it names none). The combined
// GET .../commits/{sha}/status lists only the newest status of each context and names no creator,
// so it cannot say who set a status. A status with no context, no state or no created_at fails the
// page (readCommitPage): every caller takes a status by its context and keeps the newest of each by
// its created_at, so a listing with one it cannot place is no whole listing. A token without
// Commit statuses is answered 403, which is ErrRepositoryUnreadable as every 403 here is.
func (c *Client) CommitStatusList(ctx context.Context, token, owner, repo, sha string, page int) (StatusPage, error) {
	if c == nil {
		return StatusPage{}, ErrNoAppKey
	}
	path := RepoPath(owner, repo) + "/commits/" + url.PathEscape(sha) +
		"/statuses?per_page=" + strconv.Itoa(objectsPerPage) + "&page=" + strconv.Itoa(pageNumber(page))
	statuses, err := readCommitPage(ctx, c, token, path, owner+"/"+repo, "statuses",
		func(body []byte) ([]github.RepoStatus, error) {
			var statuses []github.RepoStatus
			err := json.Unmarshal(body, &statuses)
			return statuses, err
		}, func(status *github.RepoStatus) string {
			switch {
			case status.GetContext() == "":
				return "context"
			case status.GetState() == "":
				return "state"
			case status.GetCreatedAt().IsZero():
				return "created_at"
			}
			return ""
		})
	if err != nil {
		return StatusPage{}, err
	}
	return StatusPage{Statuses: statuses, Full: len(statuses) == objectsPerPage}, nil
}

// WorkflowRunPage is one page of a head commit's GitHub Actions workflow runs, and whether the
// page was full, so a caller knows another page may follow.
type WorkflowRunPage struct {
	Runs []HeadWorkflowRun
	Full bool
}

// HeadWorkflowRun is one GitHub Actions workflow run of a head commit: its id, the id of the check
// suite it runs as, and the event that started it, lower case as GitHub spells it.
type HeadWorkflowRun struct {
	ID           int64  `json:"id"`
	CheckSuiteID int64  `json:"check_suite_id"`
	Event        string `json:"event"`
}

// HeadWorkflowRuns reads page page (1-based) of GET
// /repos/{owner}/{repo}/actions/runs?head_sha={sha}&per_page=100, unconditionally and within
// PollResponseLimit, since each run carries its repository and its head repository whole, which
// puts a full page past responseLimit. It takes of each run its id, its check suite's id and its
// event. A check run and a check suite name no workflow event; this listing is where GitHub pairs
// a suite with the event that started its workflow. A token without Actions read is answered 403,
// which is ErrRepositoryUnreadable as every 403 here is.
func (c *Client) HeadWorkflowRuns(ctx context.Context, token, owner, repo, sha string, page int) (WorkflowRunPage, error) {
	if c == nil {
		return WorkflowRunPage{}, ErrNoAppKey
	}
	repoFull := owner + "/" + repo
	path := RepoPath(owner, repo) + "/actions/runs?head_sha=" + url.QueryEscape(sha) +
		"&per_page=" + strconv.Itoa(objectsPerPage) + "&page=" + strconv.Itoa(pageNumber(page))
	body, _, _, err := c.readConditionalRepositoryJSON(ctx, token, path, repoFull, "")
	if err != nil {
		return WorkflowRunPage{}, err
	}
	var answer struct {
		WorkflowRuns []HeadWorkflowRun `json:"workflow_runs"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return WorkflowRunPage{}, fmt.Errorf("decode the workflow runs of %s: %w", repoFull, ShownErr(err))
	}
	return WorkflowRunPage{Runs: answer.WorkflowRuns, Full: len(answer.WorkflowRuns) == objectsPerPage}, nil
}

// readCommitPage reads one page of a commit's check runs, check suites or statuses at path, the
// page's whole API path. decode takes the items out of what GitHub answers, {"total_count":n,
// "<field>":[…]} for checks and a bare array for statuses; the caller writes it, so a listing nobody
// wrote a decode for cannot be read, and field only names the listing in an error. missing names a
// member an item lacks that every caller reads, "" where it lacks none: an item missing one fails
// the page, as a page that does not decode does.
func readCommitPage[Item any](ctx context.Context, c *Client, token, path, repoFull, field string, decode func([]byte) ([]Item, error), missing func(*Item) string) ([]Item, error) {
	body, _, _, err := c.readConditionalRepositoryJSON(ctx, token, path, repoFull, "")
	if err != nil {
		return nil, err
	}
	items, err := decode(body)
	if err != nil {
		return nil, fmt.Errorf("decode the %s of %s: %w", field, repoFull, ShownErr(err))
	}
	for i := range items {
		if member := missing(&items[i]); member != "" {
			return nil, fmt.Errorf("decode the %s of %s: item %d is missing %s", field, repoFull, i+1, member)
		}
	}
	return items, nil
}
