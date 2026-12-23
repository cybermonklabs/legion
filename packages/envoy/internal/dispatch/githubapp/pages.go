package githubapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/go-github/v93/github"
)

// PageRetry wraps one page request. Delivery uses it to keep its own retry clock and
// retry policy with a fixed token. CancelClient resolves its read token inside each
// attempt, so the hook's context covers token mints as well as the page request.
type PageRetry func(context.Context, func(context.Context) ([]byte, int, http.Header, error)) ([]byte, int, http.Header, error)

type installationReadRetryKey struct{}

// WithInstallationReadRetry lets the caller retry the GETs used to resolve an
// installation and its grant. Token creation is not a read and stays single-attempt.
func WithInstallationReadRetry(ctx context.Context, retry PageRetry) context.Context {
	return context.WithValue(ctx, installationReadRetryKey{}, retry)
}

func readInstallation[K comparable, V any](ctx context.Context, cache *ttlCache[K, V], key K, fetch func(context.Context) (V, error)) (V, error) {
	retry, _ := ctx.Value(installationReadRetryKey{}).(PageRetry)
	if retry == nil {
		return cache.get(ctx, key, installationLookupCalls, fetch)
	}
	// Retry outside the shared fetch so each try gets a fresh request budget and a
	// caller in backoff doesn't keep other callers waiting on the cache's singleflight.
	var result V
	var failure error
	retry(ctx, func(asked context.Context) ([]byte, int, http.Header, error) {
		result, failure = cache.get(asked, key, installationLookupCalls, fetch)
		if failure == nil {
			return nil, 0, nil, nil
		}
		if status, ok := errors.AsType[*StatusError](failure); ok {
			return nil, status.Status, nil, nil
		}
		return nil, 0, nil, failure
	})
	return result, failure
}

type pageWalk struct {
	perPage, maxPages int
	capped            error
	consecutive       bool // Cancellation refuses a next link that skips or repeats a page.
}

func (c *Client) pageTarget(path string, perPage int) (*url.URL, url.Values, error) {
	target, err := url.Parse(c.base + path)
	if err != nil {
		return nil, nil, ShownErr(err)
	}
	q := target.Query()
	q.Set("per_page", strconv.Itoa(perPage))
	return target, q, nil
}

// walkPages keeps the original request path and filters. GitHub's Link may use a
// repository number instead of its name; only the SDK's page number is needed.
// A zero cap is unlimited; a nil capped error takes the pages read up to the cap.
// A callback may stop without an SDK response when it handles a terminal status itself.
func (c *Client) walkPages(path string, walk pageWalk, read func(string, int) (*github.Response, bool, error)) error {
	target, q, err := c.pageTarget(path, walk.perPage)
	if err != nil {
		return err
	}
	q.Set("page", "1")
	for count := 1; ; count++ {
		target.RawQuery = q.Encode()
		response, stop, err := read(target.String(), count)
		if err != nil {
			return err
		}
		if stop && response == nil {
			return nil
		}
		hasNext, err := c.checkPageRelation(response.Header, "next")
		if err != nil {
			return err
		}
		if stop || !hasNext {
			return nil
		}
		if walk.consecutive {
			if response.NextPage < 2 {
				return fmt.Errorf("the next page link names no page after the first")
			}
			if response.NextPage != count+1 {
				return fmt.Errorf("the Link after page %d names page %d", count, response.NextPage)
			}
		}
		if response.NextPage == 0 {
			return errors.New("the next page link names no page number")
		}
		q.Set("page", strconv.Itoa(response.NextPage))
		if walk.maxPages > 0 && count == walk.maxPages {
			return walk.capped
		}
	}
}

// walkPagesBackward starts at the last page, saving the first response so reaching
// it needs no extra request. The cap counts requests, including the first.
func (c *Client) walkPagesBackward(path, what string, perPage, maxPages int, read func(string) ([]byte, *github.Response, error), visit func([]byte) (bool, error)) error {
	target, q, err := c.pageTarget(path, perPage)
	if err != nil {
		return err
	}
	target.RawQuery = q.Encode()
	firstBody, response, err := read(target.String())
	if err != nil {
		return err
	}
	page, err := c.linkedPage(response.Header, "last", response.LastPage)
	if err != nil {
		return err
	}
	if page == 0 {
		next, err := c.checkPageRelation(response.Header, "next")
		if err != nil {
			return err
		}
		if next {
			return fmt.Errorf("%s link names a next page but no last page", what)
		}
		_, err = visit(firstBody)
		return err
	}
	for fetched := 1; fetched < maxPages; fetched++ {
		q.Set("page", strconv.Itoa(page))
		target.RawQuery = q.Encode()
		body, response, err := read(target.String())
		if err != nil {
			return err
		}
		stop, err := visit(body)
		if stop || err != nil {
			return err
		}
		page, err = c.linkedPage(response.Header, "prev", response.PrevPage)
		if err != nil {
			return err
		}
		if page == 0 {
			return nil
		}
		first, err := c.linkedPage(response.Header, "first", response.FirstPage)
		if err != nil {
			return err
		}
		if page == first {
			_, err := visit(firstBody)
			return err
		}
	}
	return fmt.Errorf("%s exceed the %d-page limit", what, maxPages)
}

func (c *Client) readListPage(ctx context.Context, token, target string, options restOptions, retry PageRetry) ([]byte, int, http.Header, *github.Response, error) {
	var response *github.Response
	ask := func(ctx context.Context) ([]byte, int, http.Header, error) {
		body, status, header, last, err := c.readRESTResponse(ctx, http.MethodGet, target, token, options, nil)
		response = last
		return body, status, header, err
	}
	if retry == nil {
		retry = func(ctx context.Context, ask func(context.Context) ([]byte, int, http.Header, error)) ([]byte, int, http.Header, error) {
			return ask(ctx)
		}
	}
	body, status, header, err := retry(ctx, ask)
	return body, status, header, response, err
}

// ReadListPages visits each bounded HTTP 200 body, following GitHub's next-page links.
// If before is non-nil, it runs before each page request. Returning true from visit
// stops the listing.
func (c *Client) ReadListPages(ctx context.Context, token, path string, perPage, maxPages int, limit int64, before func() error, visit func([]byte) (bool, error)) error {
	if c == nil {
		return ErrNoAppKey
	}
	return c.walkPages(path, pageWalk{perPage: perPage, maxPages: maxPages, capped: PageLimitError(maxPages)}, func(target string, _ int) (*github.Response, bool, error) {
		if before != nil {
			if err := before(); err != nil {
				return nil, false, err
			}
		}
		body, status, _, response, err := c.readListPage(ctx, token, target, restOptions{scope: c.TokenScope(token), limit: limit, raw: true}, nil)
		if err != nil {
			return nil, false, err
		}
		if err := checkStatus(status, body); err != nil {
			return nil, false, err
		}
		stop, err := visit(body)
		return response, stop, err
	})
}

// nextLinkMaxBytes bounds each page-link target before the helper uses its page number or cursor.
const nextLinkMaxBytes = 2048

// checkPageRelation checks the link's size and origin. go-github parses the page
// values, but does not check where the link points and silently ignores malformed URLs.
func (c *Client) checkPageRelation(header http.Header, relation string) (bool, error) {
	rel := `rel="` + relation + `"`
	var found bool
	for _, value := range header.Values("Link") {
		for part := range strings.SplitSeq(value, ",") {
			href, params, _ := strings.Cut(part, ";")
			for param := range strings.SplitSeq(params, ";") {
				if strings.TrimSpace(param) != rel {
					continue
				}
				target := strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(href), "<"), ">")
				if len(target) > nextLinkMaxBytes {
					return false, fmt.Errorf("%s page link %q is longer than %d bytes", relation, ShownBody(target), nextLinkMaxBytes)
				}
				parsed, err := url.Parse(target)
				if err != nil {
					return false, fmt.Errorf("parse %s page link %q: %w", relation, ShownBody(target), ShownErr(err))
				}
				if !c.isAPIOrigin(parsed) {
					return false, fmt.Errorf("%s page link %q leaves the API origin %s", relation, ShownBody(target), c.base)
				}
				found = true
				break
			}
		}
	}
	return found, nil
}

// linkedPage is page, the page go-github read from the Link header's relation, or 0 where the
// header names no such relation. go-github reads only the first Link header and only a numeric
// page, so a relation it read no page from is an error: the listing cannot follow it.
func (c *Client) linkedPage(header http.Header, relation string, page int) (int, error) {
	found, err := c.checkPageRelation(header, relation)
	if err != nil || !found {
		return 0, err
	}
	if page == 0 {
		return 0, fmt.Errorf("the %s page link names no page number", relation)
	}
	return page, nil
}

// ActionsPageDecode keeps the items a caller reads and returns the page's count
// and GitHub's total_count.
type ActionsPageDecode func([]byte) (count, total int, err error)

// A run can hold a 65,536-character head commit message. The largest of 300
// runs measured on GitHub was 79,943 bytes, so ten fit in the 1 MiB bound.
const workflowRunsPageSize = 10

// ListWorkflowRuns lists runs in a created window, of the runs event started where event is not
// empty and of every event where it is. When splitAt is nonnegative and the first page reports
// more runs, it stops after that page so the caller can narrow the window without paying to fetch
// the remaining pages. before, where it is not nil, runs before each page's token is minted, and
// an error it answers ends the listing as a failed page does, with no mint for that page.
func (c *Client) ListWorkflowRuns(ctx context.Context, owner, repo, workflow, event string, since, until time.Time, splitAt int, before func() error, retry PageRetry, decode ActionsPageDecode) (int, error) {
	created := since.UTC().Format(time.RFC3339) + ".." + until.UTC().Format(time.RFC3339)
	path := RepoPath(owner, repo) + "/actions/workflows/" + url.PathEscape(workflow) + "/runs?created=" + url.QueryEscape(created)
	if event != "" {
		path += "&event=" + url.QueryEscape(event)
	}
	return c.listActionsPages(ctx, owner, repo, path, "workflow runs", workflowRunsPageSize, splitAt, false, before, retry, decode)
}

// ListWorkflowRunsAtHead lists the runs of workflow that event started at headSHA, and requires a
// whole listing.
func (c *Client) ListWorkflowRunsAtHead(ctx context.Context, owner, repo, workflow, event, headSHA string, retry PageRetry, decode ActionsPageDecode) error {
	path := RepoPath(owner, repo) + "/actions/workflows/" + url.PathEscape(workflow) + "/runs?event=" + url.QueryEscape(event) + "&head_sha=" + url.QueryEscape(headSHA)
	what := fmt.Sprintf("%s runs of %s/%s at %s", event, owner, repo, headSHA)
	_, err := c.listActionsPages(ctx, owner, repo, path, what, workflowRunsPageSize, -1, true, nil, retry, decode)
	return err
}

// ListWorkflowRunJobs lists the latest attempt's jobs. A short listing is valid.
func (c *Client) ListWorkflowRunJobs(ctx context.Context, owner, repo string, runID int64, perPage int, retry PageRetry, decode ActionsPageDecode) error {
	path := RepoPath(owner, repo) + fmt.Sprintf("/actions/runs/%d/jobs?filter=latest", runID)
	what := fmt.Sprintf("jobs of %s/%s run %d", owner, repo, runID)
	_, err := c.listActionsPages(ctx, owner, repo, path, what, perPage, -1, false, nil, retry, decode)
	return err
}

// ListWorkflowRunAttemptJobs lists one attempt's jobs and requires a whole listing.
func (c *Client) ListWorkflowRunAttemptJobs(ctx context.Context, owner, repo string, runID int64, attempt, perPage int, retry PageRetry, decode ActionsPageDecode) error {
	path := RepoPath(owner, repo) + fmt.Sprintf("/actions/runs/%d/attempts/%d/jobs", runID, attempt)
	what := fmt.Sprintf("jobs of %s/%s run %d attempt %d", owner, repo, runID, attempt)
	_, err := c.listActionsPages(ctx, owner, repo, path, what, perPage, -1, true, nil, retry, decode)
	return err
}

// ListWorkflowRunArtifacts lists a run's artifacts (optionally filtered by name)
// and requires a whole listing.
func (c *Client) ListWorkflowRunArtifacts(ctx context.Context, owner, repo string, runID int64, name string, perPage int, retry PageRetry, decode ActionsPageDecode) error {
	path := RepoPath(owner, repo) + fmt.Sprintf("/actions/runs/%d/artifacts", runID)
	what := fmt.Sprintf("artifacts of %s/%s run %d", owner, repo, runID)
	if name != "" {
		path += "?name=" + url.QueryEscape(name)
		what += fmt.Sprintf(" named %q", name)
	}
	_, err := c.listActionsPages(ctx, owner, repo, path, what, perPage, -1, true, nil, retry, decode)
	return err
}

// ActionsPageStatusError is a refusal of the listing itself, not of the preceding
// token lookup. Its StatusError carries GitHub's status and body.
type ActionsPageStatusError struct{ *StatusError }

func (e *ActionsPageStatusError) Unwrap() error { return e.StatusError }

func (c *Client) listActionsPages(ctx context.Context, owner, repo, path, what string, perPage, splitAt int, whole bool, before func() error, retry PageRetry, decode ActionsPageDecode) (int, error) {
	if c == nil {
		return 0, ErrNoAppKey
	}
	var listed, total, lastPage int
	err := c.walkPages(path, pageWalk{perPage: perPage}, func(target string, page int) (*github.Response, bool, error) {
		lastPage = page
		if before != nil {
			if err := before(); err != nil {
				return nil, false, fmt.Errorf("list %s (page %d): %w", what, page, err)
			}
		}
		token, err := c.RepositoryToken(ctx, owner, repo)
		if err != nil {
			return nil, false, fmt.Errorf("mint installation token for %s (page %d): %w", what, page, err)
		}
		body, status, _, response, err := c.readListPage(ctx, token, target, restOptions{scope: c.TokenScope(token)}, retry)
		if err == nil && status != http.StatusOK {
			err = &ActionsPageStatusError{&StatusError{Status: status, Body: string(body)}}
		}
		if err != nil {
			return nil, false, fmt.Errorf("list %s (page %d): %w", what, page, err)
		}
		count, pageTotal, err := decode(body)
		if err != nil {
			return nil, false, fmt.Errorf("decode %s (page %d): %w", what, page, ShownErr(err))
		}
		if whole && page > 1 && pageTotal != total {
			return nil, false, fmt.Errorf("list %s (page %d): GitHub counts %d items, and counted %d on page 1", what, page, pageTotal, total)
		}
		if page == 1 {
			total = pageTotal
		}
		listed += count
		split := page == 1 && splitAt >= 0 && total > splitAt
		// GitHub's count and an empty page end the listing too: a Link that repeats a page or
		// goes back would never end it.
		return response, split || count == 0 || listed >= pageTotal, nil
	})
	if err == nil && whole && listed < total {
		err = fmt.Errorf("list %s (page %d): the listing ended with %d of the %d items GitHub counts listed", what, lastPage, listed, total)
	}
	return total, err
}

// PullRequestFilesResponseLimit bounds each page of a pull request's files. A page of files with
// their patches passes the 1 MiB bound of a single read for large changes, so a page is read
// within PollResponseLimit, the bound of the other large listings.
const PullRequestFilesResponseLimit = PollResponseLimit

// PullRequestFilesPageTooLargeError reports a page of a pull request's files that GitHub answered
// with success and whose body passed PullRequestFilesResponseLimit: the same page at the same head
// passes it again. A refusal, a failed read of another status, or a failed token request is never
// this error.
type PullRequestFilesPageTooLargeError struct {
	Page, PerPage int
	Limit         int64
}

func (e *PullRequestFilesPageTooLargeError) Error() string {
	return fmt.Sprintf("page %d of the files, %d to a page, passes the %d-byte bound", e.Page, e.PerPage, e.Limit)
}

// ListPullRequestFiles visits each page of pull request number's files, perPage to a page, each
// read within PullRequestFilesResponseLimit, following GitHub's next-page links, and reads at most
// maxPages pages. Each page asks for its own installation token, and a page GitHub refuses ends the
// listing with CheckRepositoryResponse's error. A successful page past the bound ends it with a
// *PullRequestFilesPageTooLargeError.
func (c *Client) ListPullRequestFiles(ctx context.Context, owner, repo string, number, perPage, maxPages int, retry PageRetry, visit func([]byte) error) error {
	if c == nil {
		return ErrNoAppKey
	}
	path := RepoPath(owner, repo) + fmt.Sprintf("/pulls/%d/files", number)
	return c.walkPages(path, pageWalk{perPage: perPage, maxPages: maxPages}, func(target string, page int) (*github.Response, bool, error) {
		token, err := c.RepositoryToken(ctx, owner, repo)
		if err != nil {
			return nil, false, fmt.Errorf("mint installation token for the files of %s/%s PR #%d (page %d): %w", owner, repo, number, page, err)
		}
		body, status, header, response, err := c.readListPage(ctx, token, target, restOptions{scope: c.TokenScope(token), limit: PullRequestFilesResponseLimit}, retry)
		var tooLarge *ResponseTooLargeError
		var otherStatus *ResponseReadError
		if errors.As(err, &tooLarge) && !errors.As(err, &otherStatus) && (status == 0 || status/100 == 2) {
			err = &PullRequestFilesPageTooLargeError{Page: page, PerPage: perPage, Limit: tooLarge.Limit}
		}
		if err == nil {
			err = CheckRepositoryResponse(status, header, body, owner+"/"+repo, target)
		}
		if err != nil {
			return nil, false, fmt.Errorf("list the files of %s/%s PR #%d (page %d): %w", owner, repo, number, page, err)
		}
		if err := visit(body); err != nil {
			return nil, false, fmt.Errorf("decode the files of %s/%s PR #%d (page %d): %w", owner, repo, number, page, ShownErr(err))
		}
		return response, false, nil
	})
}

// commitPullsPerPage is GitHub's default page size for a commit's pull requests, and
// CommitPullRequestsResponseLimit bounds each page's body in place of the generic 1 MiB
// (responseLimit). Each pull request in the list is GitHub's whole object, with its body and both
// its repositories, and a commit that many pull requests hold, such as one merged into each of
// their branches, fills every page with them: one such page of 30 has measured 1,917,258 bytes, its
// largest pull request 277,376 bytes. Thirty of that largest fit within PollResponseLimit twice
// over, where a page of 100 of them would pass it.
const (
	commitPullsPerPage              = 30
	CommitPullRequestsResponseLimit = PollResponseLimit
)

// ListCommitPullRequests visits each page of the pull requests GitHub associates with commit sha,
// each read within CommitPullRequestsResponseLimit, following GitHub's next-page links, and reads
// at most maxPages pages. Each page asks for its own installation token. GitHub's 422 for a commit
// the repository lacks ends the listing with no page visited; a page past the bound ends it with a
// *ResponseTooLargeError, and any other refusal with CheckRepositoryResponse's error.
func (c *Client) ListCommitPullRequests(ctx context.Context, owner, repo, sha string, maxPages int, retry PageRetry, visit func([]byte) error) error {
	if c == nil {
		return ErrNoAppKey
	}
	path := RepoPath(owner, repo) + "/commits/" + url.PathEscape(sha) + "/pulls"
	return c.walkPages(path, pageWalk{perPage: commitPullsPerPage, maxPages: maxPages, capped: PageLimitError(maxPages)}, func(target string, page int) (*github.Response, bool, error) {
		token, err := c.RepositoryToken(ctx, owner, repo)
		if err != nil {
			return nil, false, fmt.Errorf("mint installation token for the pull requests of %s/%s@%s (page %d): %w", owner, repo, sha, page, err)
		}
		body, status, header, response, err := c.readListPage(ctx, token, target, restOptions{scope: c.TokenScope(token), limit: CommitPullRequestsResponseLimit}, retry)
		if err == nil {
			err = CheckRepositoryResponse(status, header, body, owner+"/"+repo, target, http.StatusUnprocessableEntity)
		}
		if err != nil {
			return nil, false, fmt.Errorf("list the pull requests of %s/%s@%s (page %d): %w", owner, repo, sha, page, err)
		}
		if status == http.StatusUnprocessableEntity {
			return nil, true, nil
		}
		if err := visit(body); err != nil {
			return nil, false, fmt.Errorf("decode the pull requests of %s/%s@%s (page %d): %w", owner, repo, sha, page, ShownErr(err))
		}
		return response, false, nil
	})
}

// ErrCommitPageUndecodable marks a page of a pull request's commits, or of a comparison's, whose
// body does not decode as GitHub's answer: PullRequestCommitList and CompareCommitList wrap it beside
// the decoder's error, and its words open that error's text ("decode commits of PR #<n> page <p>:
// <the decoder's error>", or "decode commits of the comparison of <o>/<r> <base>...<head> page
// <p>: <the decoder's error>" for a comparison). A comparison's page 1 that holds no commit of a
// total above 0 is one too, whose text says so in place of a decoder's error. The same read meets
// the same body again.
var ErrCommitPageUndecodable = errors.New("decode commits")

// Commit is one commit of a pull request's history: its sha and its message.
type Commit struct {
	SHA     string
	Message string
}

// commitEntry is one commit as GitHub's pull request commit list holds it, limited to the two
// fields a history read takes.
type commitEntry struct {
	SHA    string `json:"sha"`
	Commit struct {
		Message string `json:"message"`
	} `json:"commit"`
}

// ComparedCommit is one commit of a comparison (CompareCommitList): its sha and message, its
// parents' shas and its committer's date, the date GitHub orders a comparison by.
type ComparedCommit struct {
	Commit
	Parents     []string
	CommittedAt time.Time
}

// ComparisonHead is what a comparison's page 1 says of the whole comparison: Total, its
// total_commits, which GitHub stops at 10,000 however many commits it compares; AheadBy, its
// ahead_by, which GitHub does not stop; and MergeBase, the commit it compared from.
type ComparisonHead struct {
	Total, AheadBy int
	MergeBase      string
}

// ComparisonPage is one page of a comparison as CompareCommitList decoded it: what the page says of
// the whole comparison (on a later page, only Total is read), its status and its commits.
type ComparisonPage struct {
	Head    ComparisonHead
	Status  string
	Commits []ComparedCommit
}

// ComparisonPages is where a caller of CompareCommitList keeps the pages of the comparisons it
// walked, by the comparison's base and head commits and the page's number, so a later walk asks
// GitHub only for the pages it holds none of. Its walk calls it from the goroutines that read
// pages side by side.
type ComparisonPages interface {
	// Page is page of base...head, and whether it is held.
	Page(base, head string, page int) (ComparisonPage, bool)
	// Keep holds kept as page of base...head; a page it holds already stays as it is.
	Keep(base, head string, page int, kept ComparisonPage)
	// Drop forgets every page of base...head it holds.
	Drop(base, head string)
}

// compareEntry is one commit as a comparison holds it, limited to the fields a history read takes.
type compareEntry struct {
	SHA     string `json:"sha"`
	Parents []struct {
		SHA string `json:"sha"`
	} `json:"parents"`
	Commit struct {
		Message   string `json:"message"`
		Committer struct {
			Date time.Time `json:"date"`
		} `json:"committer"`
	} `json:"commit"`
}

func appendCompared(commits []ComparedCommit, entries []compareEntry) []ComparedCommit {
	for _, entry := range entries {
		parents := make([]string, len(entry.Parents))
		for i, parent := range entry.Parents {
			parents[i] = parent.SHA
		}
		commits = append(commits, ComparedCommit{
			Commit:  Commit{SHA: entry.SHA, Message: entry.Commit.Message},
			Parents: parents, CommittedAt: entry.Commit.Committer.Date,
		})
	}
	return commits
}

func appendCommits(commits []Commit, entries []commitEntry) []Commit {
	for _, entry := range entries {
		commits = append(commits, Commit{SHA: entry.SHA, Message: entry.Commit.Message})
	}
	return commits
}

// pullRequestCommitsPerPage is the most commits GitHub lists on one page of a pull request's
// commits.
const pullRequestCommitsPerPage = 100

// PullRequestCommitList reads pull request number's commits as GitHub lists them, oldest first
// (`GET /repos/{owner}/{repo}/pulls/{number}/commits`), 100 to a page, each page within limit and
// under a token of its own, following GitHub's next-page links. GitHub's REST documentation says it
// lists 250 commits of a pull request at most, so a list of 250 may be cut: only a caller that
// holds GitHub's count of the commits can tell whether it is whole. A next page past maxPages ends
// the read with PageLimitError(maxPages) and the commits read before it. The count it answers is of
// pages, each once however many tries the retry made: it includes a page that failed to read, but
// not a token mint that failed before it.
func (c *Client) PullRequestCommitList(ctx context.Context, owner, repo string, number, maxPages int, limit int64, token func() (string, error), retry PageRetry) ([]Commit, int, error) {
	if c == nil {
		return nil, 0, ErrNoAppKey
	}
	path := RepoPath(owner, repo) + fmt.Sprintf("/pulls/%d/commits", number)
	var commits []Commit
	var read int
	err := c.walkPages(path, pageWalk{perPage: pullRequestCommitsPerPage, maxPages: maxPages, capped: PageLimitError(maxPages)}, func(target string, page int) (*github.Response, bool, error) {
		current, err := token()
		if err != nil {
			return nil, false, fmt.Errorf("mint installation token for %s/%s PR #%d commits page %d: %w", owner, repo, number, page, err)
		}
		read++
		body, status, _, response, err := c.readListPage(ctx, current, target, restOptions{scope: c.TokenScope(current), limit: limit}, retry)
		if err == nil {
			err = checkStatus(status, body)
		}
		if err != nil {
			return nil, false, fmt.Errorf("fetch commits of PR #%d page %d: %w", number, page, err)
		}
		var entries []commitEntry
		if err := json.Unmarshal(body, &entries); err != nil {
			return nil, false, fmt.Errorf("%w of PR #%d page %d: %w", ErrCommitPageUndecodable, number, page, ShownErr(err))
		}
		commits = appendCommits(commits, entries)
		return response, false, nil
	})
	return commits, read, err
}

// ErrComparisonEnds is the answer of CompareCommitList's afterFirst that asks for the comparison's
// first and last pages alone.
var ErrComparisonEnds = errors.New("the comparison's first and last pages alone")

// ErrEndsNotAtHead is a comparison whose ends CompareCommitList read do not end at its head.
var ErrEndsNotAtHead = errors.New("the comparison's ends do not end at its head")

// CompareCommitList reads the commits of base...head (`GET
// /repos/{owner}/{repo}/compare/{base}...{head}`), oldest first, perPage asked to a page, each page
// within limit and under a token of its own, and answers them only whole. It decodes only each
// page's status, total_commits, ahead_by and merge base, and each commit's sha, message, parents
// and committer date, never the files page 1 holds. GitHub may serve fewer commits a page than were
// asked, so the pages the walk reads are sized from the commits page 1 holds: ceil(total / those).
// Page 1's total fixes them, so once page 1 has answered the walk asks pages 2 to the last by their
// numbers, never by GitHub's next-page links, width of them (at least 1) under way at once, each as
// one before it ends, and lays their commits out in page order. Whole means every commit
// total_commits counts: past GitHub's 10,000-commit cap that is the first 10,000 of GitHub's walk
// of the AheadBy commits from head, and only the caller can tell, from the ComparisonHead.
//
// afterFirst, where it is not nil, runs once page 1 is decoded and before any other page is asked
// for, with what page 1 says of the comparison and the pages the walk will still read, and an error
// it answers ends the walk with that error: a caller that holds what page 1 must agree with, or a
// budget the rest must fit, decides there (a PageRetry sees only one page's raw bytes, so it
// cannot). ErrComparisonEnds is the one answer that ends no walk: the walk then reads only the last
// page, past page 1, and answers page 1's commits and the last page's, which are not the whole
// comparison and are not checked to add up to it. GitHub lists the commits its walk from head
// reached first last, so a caller that wants those, head among them, asks for the ends. They must
// end at head, and the last page must count page 1's total; else the walk fails, wrapping
// ErrEndsNotAtHead where they do not end at head.
//
// The walk fails, answering no commit, where a page's total differs from page 1's; where page 1's
// total passes maxCommits, after page 1 and before afterFirst, with a wrapped
// PageLimitError(ceil(maxCommits / perPage)), which a caller tests with errors.Is; where page 1
// holds no commit of a total above 0, as ErrCommitPageUndecodable, before afterFirst; where the
// commits its pages hold pass the total or fall short of it; on a page past limit
// (*ResponseTooLargeError); and on a page that does not decode (ErrCommitPageUndecodable). A page
// that fails ends the walk with its error; past page 1 it cuts the walk's context, which cuts the
// pages under way beside it, and the readers take no page once they see the cut
// (readPagesSideBySide). The count it answers is of pages, each once however many tries the retry
// made: it includes a page that failed to read, a cut one among them, but not a token mint that
// failed before it.
//
// kept, where it is not nil, keeps each page the walk decoded, page 1 once afterFirst accepts it or
// asks for the ends, the last page of the ends once they end at head, and a later page once its
// total is page 1's, and answers a page it holds in place of asking
// GitHub for it, counting no call: the commits of base...head are GitHub's answer for those two
// commits, so a later walk of the same comparison asks only for the pages kept holds none of. A
// walk whose pages do not add up, a later page's total that is not page 1's or commits that pass
// the total or fall short of it, drops every page kept holds of the comparison, so a later walk
// asks GitHub for them again.
func (c *Client) CompareCommitList(ctx context.Context, owner, repo, base, head string, perPage, maxCommits, width int, limit int64, token func() (string, error), retry PageRetry, afterFirst func(first ComparisonHead, pagesLeft int) error, kept ComparisonPages) ([]ComparedCommit, int, error) {
	if c == nil {
		return nil, 0, ErrNoAppKey
	}
	// The three dots are the comparison's own syntax, as CommitOnBranch writes it.
	path := RepoPath(owner, repo) + "/compare/" + url.PathEscape(base) + "..." + url.PathEscape(head)
	what := fmt.Sprintf("the comparison of %s/%s %s...%s", owner, repo, base, head)
	target, query, err := c.pageTarget(path, perPage)
	if err != nil {
		return nil, 0, err
	}
	type comparePage struct {
		Status    string `json:"status"`
		Total     int    `json:"total_commits"`
		AheadBy   int    `json:"ahead_by"`
		MergeBase struct {
			SHA string `json:"sha"`
		} `json:"merge_base_commit"`
		Commits []compareEntry `json:"commits"`
	}
	var read atomic.Int64
	readPage := func(ctx context.Context, page int) (ComparisonPage, error) {
		if kept != nil {
			if held, found := kept.Page(base, head, page); found {
				return held, nil
			}
		}
		current, err := token()
		if err != nil {
			return ComparisonPage{}, fmt.Errorf("mint installation token for %s page %d: %w", what, page, err)
		}
		read.Add(1)
		values := maps.Clone(query)
		values.Set("page", strconv.Itoa(page))
		asked := *target
		asked.RawQuery = values.Encode()
		body, code, _, _, err := c.readListPage(ctx, current, asked.String(), restOptions{scope: c.TokenScope(current), limit: limit}, retry)
		if err == nil {
			err = checkStatus(code, body)
		}
		if err != nil {
			return ComparisonPage{}, fmt.Errorf("fetch %s page %d: %w", what, page, err)
		}
		var comparison comparePage
		if err := json.Unmarshal(body, &comparison); err != nil {
			return ComparisonPage{}, fmt.Errorf("%w of %s page %d: %w", ErrCommitPageUndecodable, what, page, ShownErr(err))
		}
		return ComparisonPage{
			Head:    ComparisonHead{Total: comparison.Total, AheadBy: comparison.AheadBy, MergeBase: comparison.MergeBase.SHA},
			Status:  comparison.Status,
			Commits: appendCompared(make([]ComparedCommit, 0, len(comparison.Commits)), comparison.Commits),
		}, nil
	}
	keep := func(page int, comparison ComparisonPage) {
		if kept != nil {
			kept.Keep(base, head, page, comparison)
		}
	}
	// dropped is err, a walk whose pages do not add up, once kept holds no page of the comparison.
	dropped := func(err error) error {
		if kept != nil {
			kept.Drop(base, head)
		}
		return err
	}
	first, err := readPage(ctx, 1)
	if err != nil {
		return nil, int(read.Load()), err
	}
	total, status := first.Head.Total, first.Status
	if total > maxCommits {
		return nil, int(read.Load()), fmt.Errorf("%s holds %d commits, past %d: %w", what, total, maxCommits, PageLimitError((maxCommits+perPage-1)/perPage))
	}
	pages := 1
	if total > 0 {
		if len(first.Commits) == 0 {
			return nil, int(read.Load()), fmt.Errorf("%w of %s page 1: it holds no commit of the %d GitHub counts", ErrCommitPageUndecodable, what, total)
		}
		pages = (total + len(first.Commits) - 1) / len(first.Commits)
	}
	ends := false
	if afterFirst != nil {
		if err := afterFirst(first.Head, pages-1); err != nil {
			if !errors.Is(err, ErrComparisonEnds) {
				return nil, int(read.Load()), err
			}
			ends = true
		}
	}
	keep(1, first)
	if ends {
		commits := slices.Clone(first.Commits)
		var last ComparisonPage
		if pages > 1 {
			if last, err = readPage(ctx, pages); err != nil {
				return nil, int(read.Load()), err
			}
			if last.Head.Total != total {
				return nil, int(read.Load()), dropped(fmt.Errorf("%s counts %d commits on page %d, and counted %d on page 1", what, last.Head.Total, pages, total))
			}
			commits = append(commits, last.Commits...)
		}
		if len(commits) == 0 || commits[len(commits)-1].SHA != head {
			return nil, int(read.Load()), dropped(fmt.Errorf("%s's last page does not end at %s: %w", what, head, ErrEndsNotAtHead))
		}
		if pages > 1 {
			keep(pages, last)
		}
		return commits, int(read.Load()), nil
	}
	later := make([][]ComparedCommit, pages-1)
	err = readPagesSideBySide(ctx, 2, pages, width, func(ctx context.Context, page int) error {
		comparison, err := readPage(ctx, page)
		if err != nil {
			return err
		}
		if comparison.Head.Total != total {
			return dropped(fmt.Errorf("%s counts %d commits on page %d, and counted %d on page 1", what, comparison.Head.Total, page, total))
		}
		keep(page, comparison)
		later[page-2] = comparison.Commits
		return nil
	})
	if err != nil {
		return nil, int(read.Load()), err
	}
	held := len(first.Commits)
	for _, commits := range later {
		held += len(commits)
	}
	switch {
	case held > total:
		return nil, int(read.Load()), dropped(fmt.Errorf("%s lists %d commits of the %d GitHub counts (%s)", what, held, total, status))
	case held < total:
		return nil, int(read.Load()), dropped(fmt.Errorf("%s ended with %d of the %d commits GitHub counts (%s)", what, held, total, status))
	}
	commits := append(make([]ComparedCommit, 0, total), first.Commits...)
	for _, page := range later {
		commits = append(commits, page...)
	}
	return commits, int(read.Load()), nil
}

// readPagesSideBySide reads pages first to last through read, width of them (at least 1) under way
// at once: it asks them in ascending order, the next as soon as a read under way ends. The first
// read that fails ends the walk with its error: it cuts the reads under way through their context,
// and no reader takes a page once it sees the cut. A ctx that ends before every page was read ends
// it with the error of a read it cut, or with ctx's cause where no read under way failed.
func readPagesSideBySide(ctx context.Context, first, last, width int, read func(ctx context.Context, page int) error) error {
	walk, cut := context.WithCancel(ctx)
	defer cut()
	var next, done atomic.Int64
	next.Store(int64(first))
	var failure error
	var failed sync.Once
	var readers sync.WaitGroup
	for range min(max(width, 1), last-first+1) {
		readers.Go(func() {
			for walk.Err() == nil {
				page := int(next.Add(1) - 1)
				if page > last {
					return
				}
				if err := read(walk, page); err != nil {
					failed.Do(func() { failure = err })
					cut()
					return
				}
				done.Add(1)
			}
		})
	}
	readers.Wait()
	switch {
	case failure != nil:
		return failure
	case int(done.Load()) < last-first+1:
		return context.Cause(ctx)
	}
	return nil
}

// ReviewRule is what a branch's pull_request rules require of reviews: the most approvals any of
// them requires (required_approving_review_count), each of require_code_owner_review,
// require_last_push_approval and required_review_thread_resolution that any of them turns on, and
// RequiredReviewers where any required_reviewers entry asks at least one approval
// (minimum_approvals), since GitHub holds a pull request to every rule that applies to its base.
type ReviewRule struct {
	Approvals                                      int
	CodeOwners, LastPushApproval, ThreadResolution bool
	RequiredReviewers                              bool
}

// BranchRuleResult is a branch's required checks; by required status check, the integration_id
// of each App a rule takes it from alone (CheckApps, ascending, a check no rule pins to an App
// absent); whether a merge_queue rule applies (MergeQueue); what its pull_request rules require of
// reviews; and its validator, if a single short page supplied one. NotModified tells the caller to
// keep its cached result.
type BranchRuleResult struct {
	Reviews     ReviewRule
	Required    []string
	CheckApps   map[string][]int64
	MergeQueue  bool
	ETag        string
	NotModified bool
}

// BranchRuleChecks lists required status contexts and code scanning tools, the Apps each context
// is pinned to, and whether a merge_queue rule applies, and reads the pull_request rules
// (ReviewRule). If a conditional first page returns 304 with a Link, discard its validator and
// read the first page again unconditionally before following the new listing's links.
func (c *Client) BranchRuleChecks(ctx context.Context, token, owner, repo, branch string, maxPages int, etag string, retry PageRetry, discardValidator func()) (BranchRuleResult, error) {
	if c == nil {
		return BranchRuleResult{}, ErrNoAppKey
	}
	const pageSize = 100
	path := RepoPath(owner, repo) + "/rules/branches/" + url.PathEscape(branch)
	names := make(map[string]struct{})
	apps := make(map[string][]int64)
	var result BranchRuleResult
	capped := fmt.Errorf("branch rules of %s: more than %d pages", branch, maxPages)
	err := c.walkPages(path, pageWalk{perPage: pageSize, maxPages: maxPages, capped: capped}, func(target string, page int) (*github.Response, bool, error) {
		options := restOptions{scope: c.TokenScope(token)}
		if page == 1 {
			options.etag = etag
		}
		body, status, header, response, err := c.readListPage(ctx, token, target, options, retry)
		if err != nil {
			return nil, false, err
		}
		if status == http.StatusNotModified {
			if options.etag == "" {
				return nil, false, fmt.Errorf("branch rules of %s: 304 without a validator", branch)
			}
			if header.Get("Link") == "" {
				result.NotModified = true
				return nil, true, nil
			}
			if discardValidator != nil {
				discardValidator()
			}
			options.etag = ""
			body, status, header, response, err = c.readListPage(ctx, token, target, options, retry)
			if err != nil {
				return nil, false, err
			}
		}
		if err := checkStatus(status, body); err != nil {
			return nil, false, fmt.Errorf("branch rules of %s: %w", branch, err)
		}
		var rules []struct {
			Type       string `json:"type"`
			Parameters struct {
				Approvals        int  `json:"required_approving_review_count"`
				CodeOwners       bool `json:"require_code_owner_review"`
				LastPushApproval bool `json:"require_last_push_approval"`
				ThreadResolution bool `json:"required_review_thread_resolution"`
				Reviewers        []struct {
					MinimumApprovals int `json:"minimum_approvals"`
				} `json:"required_reviewers"`

				Checks []struct {
					Context       string `json:"context"`
					IntegrationID int64  `json:"integration_id"`
				} `json:"required_status_checks"`
				Tools []struct {
					Tool string `json:"tool"`
				} `json:"code_scanning_tools"`
			}
		}
		if err := json.Unmarshal(body, &rules); err != nil {
			return nil, false, fmt.Errorf("branch rules of %s: %w", branch, ShownErr(err))
		}
		if rules == nil {
			return nil, false, fmt.Errorf("branch rules of %s: expected a rules array", branch)
		}
		// Only a complete, short first page may be reused. A full first page
		// can gain another page without changing its validator.
		if page == 1 && len(rules) < pageSize && header.Get("Link") == "" {
			result.ETag = header.Get("ETag")
		}
		for _, rule := range rules {
			switch rule.Type {
			case "pull_request":
				p, reviews := rule.Parameters, &result.Reviews
				reviews.Approvals = max(reviews.Approvals, p.Approvals)
				reviews.CodeOwners = reviews.CodeOwners || p.CodeOwners
				reviews.LastPushApproval = reviews.LastPushApproval || p.LastPushApproval
				reviews.ThreadResolution = reviews.ThreadResolution || p.ThreadResolution
				for _, reviewer := range p.Reviewers {
					reviews.RequiredReviewers = reviews.RequiredReviewers || reviewer.MinimumApprovals > 0
				}
			case "required_status_checks":
				for _, check := range rule.Parameters.Checks {
					names[check.Context] = struct{}{}
					if check.Context != "" && check.IntegrationID > 0 && !slices.Contains(apps[check.Context], check.IntegrationID) {
						apps[check.Context] = append(apps[check.Context], check.IntegrationID)
					}
				}
			case "code_scanning":
				for _, tool := range rule.Parameters.Tools {
					names[tool.Tool] = struct{}{}
				}
			case "merge_queue":
				result.MergeQueue = true
			}
		}
		return response, false, nil
	})
	if err != nil {
		return BranchRuleResult{}, err
	}
	if result.NotModified {
		return result, nil
	}
	delete(names, "")
	result.Required = make([]string, 0, len(names))
	for name := range names {
		result.Required = append(result.Required, name)
	}
	slices.Sort(result.Required)
	for _, ids := range apps {
		slices.Sort(ids)
	}
	result.CheckApps = apps
	return result, nil
}
