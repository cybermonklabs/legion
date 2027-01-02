package githubapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/google/go-github/v93/github"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
)

func (c *Client) readRepositoryJSON(ctx context.Context, token, path, repoFull string, handled ...int) ([]byte, int, error) {
	return c.readRepositoryJSONWithin(ctx, token, path, repoFull, responseLimit, handled...)
}

func (c *Client) readRepositoryJSONWithin(ctx context.Context, token, path, repoFull string, limit int64, handled ...int) ([]byte, int, error) {
	body, status, header, err := c.ReadWithin(ctx, token, path, limit)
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
// GitHub's own caps and a full page — not measured against any repository. A page past it fails
// its read (ResponseTooLargeError) rather than being cut short. The other reads are far smaller (a
// page of 100 pull requests is well under it) and share it, since one bound is one thing to reason
// about.
const PollResponseLimit = 16 << 20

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
// The 404 whose message begins `No common ancestor between` is none: it is CommitOnBranch's answer
// "does not hold".
// GitHub answers the 404 for a commit or a comparison it does not have in a repository it can read
// and for a repository the installation cannot see, so only a caller that knows the repository
// readable may take it for an answer about the pair (delivery's attribution step). No other answer
// is it, any other 422 included. The 422 `not_available` is no failure at all but CommitOnBranch's
// answer "does not hold" (compareNotAvailable). GitHub documents 422 as "Validation failed, or the
// endpoint has been spammed", so a throttled compare carries the status of a commit it does not
// have, and only the body tells them apart.
var ErrCompareNotFound = githubreads.OfKind(githubreads.NotFound, errors.New("GitHub cannot compare the pair"))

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
// GitHub's 404 whose message begins `No common ancestor between` (measured on 2026-12-28) names two
// commits it holds with unrelated histories, so branch does not contain sha, and answers false with
// no error too.
//
// A 403 or any other 404 that is not a rate limit returns ErrRepositoryUnreadable, and that 404 returns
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
	return c.commitOnBranch(ctx, token, owner, repo, branch, sha, false)
}

// BranchComparison is GitHub's status of the three-dot compare branch...sha in owner/repo, read as
// CommitOnBranch reads it: "behind" or "identical" where branch contains sha, "ahead" where sha
// descends from branch, and "diverged" where neither holds. The answers CommitOnBranch takes for false
// with no error, `not_available` and unrelated histories, are "diverged" too. It fails as
// CommitOnBranch fails.
func (c *Client) BranchComparison(ctx context.Context, token, owner, repo, branch, sha string) (string, error) {
	return c.branchComparison(ctx, token, owner, repo, branch, sha, false)
}

func (c *Client) commitOnBranch(ctx context.Context, token, owner, repo, branch, sha string, requireMergeBase bool) (bool, error) {
	status, err := c.branchComparison(ctx, token, owner, repo, branch, sha, requireMergeBase)
	return status == "behind" || status == "identical", err
}

func (c *Client) branchComparison(ctx context.Context, token, owner, repo, branch, sha string, requireMergeBase bool) (string, error) {
	if c == nil {
		return "", ErrNoAppKey
	}
	path := RepoPath(owner, repo) +
		"/compare/" + url.PathEscape(branch) + "..." + url.PathEscape(sha) + "?per_page=1&page=2"
	body, status, header, err := c.Read(ctx, token, path)
	if err != nil {
		return "", err
	}
	if err := checkRepositoryResponseAt(status, header, body, owner+"/"+repo, c.base+path, c.limitNow()); err != nil {
		if status == http.StatusNotFound && strings.HasPrefix(responseMessage(body), "No common ancestor between ") {
			return "diverged", nil
		}
		if status == http.StatusNotFound && errors.Is(err, ErrRepositoryUnreadable) ||
			status == http.StatusUnprocessableEntity && strings.HasPrefix(responseMessage(body), "No commit found") {
			return "", fmt.Errorf("%w: %w", ErrCompareNotFound, err)
		}
		if status == http.StatusUnprocessableEntity && compareNotAvailable(body) {
			return "diverged", nil
		}
		return "", err
	}
	var comparison struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(body, &comparison); err != nil {
		return "", fmt.Errorf("decode the comparison of %s/%s %s...%s: %w", owner, repo, branch, sha, ShownErr(err))
	}
	switch comparison.Status {
	case "behind", "identical", "ahead", "diverged":
	default:
		return "", fmt.Errorf("compare %s/%s %s...%s: GitHub named no recognized comparison status", owner, repo, branch, sha)
	}
	holds := comparison.Status == "behind" || comparison.Status == "identical"
	if requireMergeBase {
		if _, err := comparisonMergeBase(body, owner, repo, branch, sha, true); err != nil {
			return "", err
		}
	}
	if c.repositoryTokens != nil {
		if id := accesslog.LogID(ctx); id != "" {
			slog.InfoContext(ctx, "dispatch: broker-backed GitHub comparison answered",
				"log_id", id, "repository", owner+"/"+repo, "base", branch, "head", sha, "holds", holds)
		}
	}
	return comparison.Status, nil
}

// MergeBase is the merge base of base and head in owner/repo, as GitHub's three-dot compare of
// base...head names it (merge_base_commit), read from the compare's second page of one commit so
// that the answer carries as few commits and files as GitHub sends. It answers an error where the
// compare fails, and where GitHub names no whole commit as the merge base.
func (c *Client) MergeBase(ctx context.Context, token, owner, repo, base, head string) (string, error) {
	return c.mergeBase(ctx, token, owner, repo, base, head, false)
}

func (c *Client) mergeBase(ctx context.Context, token, owner, repo, base, head string, exact bool) (string, error) {
	if c == nil {
		return "", ErrNoAppKey
	}
	path := RepoPath(owner, repo) + "/compare/" + url.PathEscape(base) + "..." + url.PathEscape(head) + "?per_page=1&page=2"
	body, _, err := c.readRepositoryJSON(ctx, token, path, owner+"/"+repo)
	if err != nil {
		return "", err
	}
	return comparisonMergeBase(body, owner, repo, base, head, exact)
}

func comparisonMergeBase(body []byte, owner, repo, base, head string, exact bool) (string, error) {
	var comparison struct {
		Status    string `json:"status"`
		MergeBase *struct {
			SHA string `json:"sha"`
		} `json:"merge_base_commit"`
	}
	if err := json.Unmarshal(body, &comparison); err != nil {
		return "", fmt.Errorf("decode the comparison of %s/%s %s...%s: %w", owner, repo, base, head, ShownErr(err))
	}
	if comparison.MergeBase == nil || !commitid.Valid(comparison.MergeBase.SHA) {
		return "", fmt.Errorf("the comparison of %s/%s %s...%s names no whole merge base commit", owner, repo, base, head)
	}
	sha := comparison.MergeBase.SHA
	if exact {
		valid := false
		switch comparison.Status {
		case "identical":
			valid = base == head && sha == head
		case "behind":
			valid = base != head && sha == head
		case "ahead":
			valid = base != head && sha == base
		case "diverged":
			valid = base != head && sha != base && sha != head
		}
		if !valid {
			return "", fmt.Errorf("the comparison of %s/%s %s...%s has inconsistent status and merge base", owner, repo, base, head)
		}
	}
	return sha, nil
}

func (c *Client) ProtectedMergeCandidate(ctx context.Context, token, owner, repo string, number int, base, head string) (string, error) {
	containsBase, err := c.commitOnBranch(ctx, token, owner, repo, head, base, true)
	if err != nil || containsBase {
		return head, err
	}
	merge, err := c.Ref(ctx, token, owner, repo, fmt.Sprintf("refs/pull/%d/merge", number))
	if err != nil {
		return "", err
	}
	commit, err := c.GitCommit(ctx, token, owner, repo, merge)
	if err != nil {
		return "", err
	}
	if !slices.Equal(commit.Parents, []string{base, head}) {
		return "", fmt.Errorf("the merge candidate of %s/%s#%d does not match protected base %s and pull head %s", owner, repo, number, base, head)
	}
	return merge, nil
}

func (c *Client) JoinedComponentPreserved(ctx context.Context, token, owner, repo, base, input, head string) (bool, error) {
	if err := joinedCommitInputs(base, input, head); err != nil {
		return false, err
	}
	contained, err := c.commitOnBranch(ctx, token, owner, repo, head, input, true)
	if err != nil || !contained {
		return false, err
	}
	return c.JoinedComponentContentPreserved(ctx, token, owner, repo, base, input, head)
}

func joinedCommitInputs(shas ...string) error {
	for _, sha := range shas {
		if !commitid.Valid(sha) || commitid.Zero(sha) {
			return errors.New("joined component requires whole commit SHAs")
		}
	}
	return nil
}

func (c *Client) JoinedComponentContentPreserved(ctx context.Context, token, owner, repo, base, input, head string) (bool, error) {
	if c == nil {
		return false, ErrNoAppKey
	}
	if err := joinedCommitInputs(base, input, head); err != nil {
		return false, err
	}
	mergeBase, err := c.mergeBase(ctx, token, owner, repo, base, input, true)
	if err != nil {
		return false, err
	}
	if commitid.Zero(mergeBase) {
		return false, fmt.Errorf("the comparison of %s/%s %s...%s names a zero merge base", owner, repo, base, input)
	}
	if mergeBase == input {
		return base == input, nil
	}
	if head == input {
		return true, nil
	}

	var roots [3]string
	for i, sha := range []string{mergeBase, input, head} {
		root, err := c.CommitTree(ctx, token, owner, repo, sha)
		if err != nil {
			return false, err
		}
		if commitid.Zero(root) {
			return false, fmt.Errorf("commit %s: GitHub answered a zero root tree", sha)
		}
		roots[i] = root
	}
	trees := map[string]map[string]gitTreeObject{"": nil}
	readTree := func(sha string) (map[string]gitTreeObject, error) {
		if entries, ok := trees[sha]; ok {
			return entries, nil
		}
		entries, err := c.gitTree(ctx, token, owner, repo, sha)
		if err != nil {
			return nil, err
		}
		trees[sha] = entries
		return entries, nil
	}
	return joinedTreesPreserved(readTree, roots[0], roots[1], roots[2])
}

func joinedTreesPreserved(readTree func(string) (map[string]gitTreeObject, error), base, input, head string) (bool, error) {
	if base == input || input == head {
		return true, nil
	}
	before, err := readTree(base)
	if err != nil {
		return false, err
	}
	reviewed, err := readTree(input)
	if err != nil {
		return false, err
	}
	joined, err := readTree(head)
	if err != nil {
		return false, err
	}

	names := make(map[string]struct{}, len(before)+len(reviewed))
	for name := range before {
		names[name] = struct{}{}
	}
	for name := range reviewed {
		names[name] = struct{}{}
	}
	for _, name := range slices.Sorted(maps.Keys(names)) {
		old, want, got := before[name], reviewed[name], joined[name]
		if old == want || want == got {
			continue
		}
		if old.leaf() != want.leaf() && want.leaf() != got.leaf() {
			return false, nil
		}
		preserved, err := joinedTreesPreserved(readTree, old.subtree(), want.subtree(), got.subtree())
		if err != nil || !preserved {
			return false, err
		}
	}
	return true, nil
}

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

func noCommitForSHA(body []byte) bool {
	return strings.HasPrefix(responseMessage(body), "No commit found for SHA")
}

func responseMessage(body []byte) string {
	var answer struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(body, &answer) != nil {
		return ""
	}
	return answer.Message
}

// RepositoryAnswer is the repository metadata Dispatch reads when it needs GitHub's
// current default branch, including when a repository was renamed or transferred.
type RepositoryAnswer struct {
	ID            int64  `json:"id"`
	DefaultBranch string `json:"default_branch"`
	FullName      string `json:"full_name"`
	Fork          bool   `json:"fork"`
}

// Repository is what GitHub answers of the repository (`GET /repos/{owner}/{repo}`). A 403 or 404
// is ErrRepositoryUnreadable, and an answer naming no default branch is an error: every caller
// reads the branch.
func (c *Client) Repository(ctx context.Context, token, owner, repo string) (RepositoryAnswer, error) {
	if c == nil {
		return RepositoryAnswer{}, ErrNoAppKey
	}
	path := RepoPath(owner, repo)
	body, _, err := c.readRepositoryJSON(ctx, token, path, owner+"/"+repo)
	if err != nil {
		return RepositoryAnswer{}, err
	}
	var answer RepositoryAnswer
	if err := json.Unmarshal(body, &answer); err != nil {
		return RepositoryAnswer{}, fmt.Errorf("decode %s/%s: %w", owner, repo, ShownErr(err))
	}
	if answer.DefaultBranch == "" {
		return RepositoryAnswer{}, fmt.Errorf("%s/%s: GitHub named no default branch", owner, repo)
	}
	return answer, nil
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

var errStatusListCapped = errors.New("githubapp: the status list reached its page cap")

// CommitStatusList reads the commit's status list, GET /repos/{owner}/{repo}/commits/{sha}/statuses,
// newest first, following GitHub's next-page links: where want names contexts, until every one of
// them has been seen; where it names none, to the end; at most maxPages pages either way. before,
// where it is not nil, runs before each page's request. end is whether the read reached the list's
// last page; a read that stopped once it saw every wanted context, or at maxPages, did not. A page
// GitHub refuses, or one that does not decode, ends the read with its error, beside the statuses
// the pages before it held.
func (c *Client) CommitStatusList(ctx context.Context, token, owner, repo, sha string, want map[string]bool, maxPages int, before func() error) (statuses []github.RepoStatus, end bool, err error) {
	if c == nil {
		return nil, false, ErrNoAppKey
	}
	path := RepoPath(owner, repo) + "/commits/" + url.PathEscape(sha) + "/statuses"
	repoFull := owner + "/" + repo
	unseen := maps.Clone(want)
	err = c.walkPages(path, pageWalk{perPage: objectsPerPage, maxPages: maxPages, capped: errStatusListCapped}, func(target string, _ int) (*github.Response, bool, error) {
		if before != nil {
			if err := before(); err != nil {
				return nil, false, err
			}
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

func decodeStatusList(body []byte) ([]github.RepoStatus, error) {
	var statuses []github.RepoStatus
	err := json.Unmarshal(body, &statuses)
	return statuses, err
}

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

// HeadWorkflowRun is one GitHub Actions workflow run of a head commit: its id, the id of the check
// suite it runs as, the event that started it, lower case as GitHub spells it, its workflow file,
// its attempt and when that attempt started, as GitHub gives it ("" where it gives none).
type HeadWorkflowRun struct {
	ID           int64  `json:"id"`
	CheckSuiteID int64  `json:"check_suite_id"`
	Event        string `json:"event"`
	Name         string `json:"name"`
	Path         string `json:"path"`
	RunAttempt   int    `json:"run_attempt"`
	RunStartedAt string `json:"run_started_at"`
	Status       string `json:"status"`
	UpdatedAt    string `json:"updated_at"`
}

// HeadWorkflowRuns lists GET /repos/{owner}/{repo}/actions/runs?head_sha={sha} within
// PollResponseLimit, since each run carries its repository and its head repository whole, which
// puts a full page past responseLimit. It takes of each run its id, its check suite's id, its
// event, its workflow file and its attempt with that attempt's start, status and last update. A check run and a check suite
// name no workflow event; this listing is where GitHub pairs a suite with the event that started
// its workflow. It gives each run's newest attempt alone. A token without Actions read is answered
// 403, which is ErrRepositoryUnreadable as every 403 here is.
func (c *Client) HeadWorkflowRuns(ctx context.Context, token, owner, repo, sha string, maxPages int, before func()) ([]HeadWorkflowRun, error) {
	if c == nil {
		return nil, ErrNoAppKey
	}
	path := RepoPath(owner, repo) + "/actions/runs?head_sha=" + url.QueryEscape(sha)
	repoFull := owner + "/" + repo
	var runs []HeadWorkflowRun
	err := c.walkPages(path, pageWalk{perPage: objectsPerPage, maxPages: maxPages, capped: PageLimitError(maxPages)}, func(target string, _ int) (*github.Response, bool, error) {
		if before != nil {
			before()
		}
		page, response, err := readCommitPage(ctx, c, token, target, repoFull, "workflow runs", decodeHeadWorkflowRuns, func(*HeadWorkflowRun) string { return "" })
		if err != nil {
			return nil, false, err
		}
		runs = append(runs, page...)
		return response, false, nil
	})
	if err != nil {
		return nil, err
	}
	return runs, nil
}

func decodeHeadWorkflowRuns(body []byte) ([]HeadWorkflowRun, error) {
	var answer struct {
		Runs []HeadWorkflowRun `json:"workflow_runs"`
	}
	err := json.Unmarshal(body, &answer)
	return answer.Runs, err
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
