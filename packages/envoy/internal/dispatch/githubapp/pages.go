package githubapp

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
	ctx = context.WithValue(ctx, unconditionalKey{}, nil)
	retry, _ := ctx.Value(installationReadRetryKey{}).(PageRetry)
	if retry == nil {
		return cache.get(ctx, key, installationLookupCalls, fetch)
	}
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

type pageCallSlotKey struct{}

// WithPageCallSlot acquires one slot for each page without a PageRetry wrapper.
// A PageRetry wrapper owns its attempts and must acquire their slots itself.
func WithPageCallSlot(ctx context.Context, take func(context.Context) (func(), error)) context.Context {
	return context.WithValue(ctx, pageCallSlotKey{}, take)
}

type pageWalk struct {
	perPage, maxPages int
	capped            error
	consecutive       bool
	complete          bool
	items             *int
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

func (c *Client) walkPages(path string, walk pageWalk, read func(string, int) (*github.Response, bool, error)) error {
	target, q, err := c.pageTarget(path, walk.perPage)
	if err != nil {
		return err
	}
	page := 1
	q.Set("page", "1")
	var lastPage int
	var linked bool
	for count := 1; ; count++ {
		target.RawQuery = q.Encode()
		response, stop, err := read(target.String(), count)
		if err != nil {
			return err
		}
		if stop && response == nil {
			return nil
		}
		next := response.NextPage
		var hasNext bool
		if walk.complete {
			var last int
			next, last, err = c.annotationPageLinks(response.Header)
			if err != nil {
				return err
			}
			hasNext = next != 0
			if last != 0 {
				if last < count || lastPage != 0 && last != lastPage {
					return fmt.Errorf("inconsistent last page %d on annotation page %d", last, count)
				}
				lastPage = last
			}
			if lastPage != 0 && hasNext != (count < lastPage) {
				return fmt.Errorf("next link on annotation page %d disagrees with last page %d", count, lastPage)
			}
			if *walk.items == 0 && (linked || hasNext) {
				return fmt.Errorf("linked annotation page %d is empty", count)
			}
			linked = hasNext
		} else {
			hasNext, err = c.checkPageRelation(response.Header, "next")
			if err != nil {
				return err
			}
		}
		if stop {
			return nil
		}
		switch {
		case hasNext:
			if walk.consecutive {
				if next < 2 {
					return fmt.Errorf("the next page link names no page after the first")
				}
				if next != count+1 {
					return fmt.Errorf("the Link after page %d names page %d", count, next)
				}
			}
			if next == 0 {
				return errors.New("the next page link names no page number")
			}
			page = next
		case walk.items != nil && *walk.items >= walk.perPage && replayedPage(response):
			page++
		default:
			return nil
		}
		q.Set("page", strconv.Itoa(page))
		if walk.maxPages > 0 && count == walk.maxPages {
			return walk.capped
		}
	}
}

func replayedPage(response *github.Response) bool {
	if response == nil || response.Request == nil {
		return false
	}
	call, _ := response.Request.Context().Value(restCallKey{}).(*restCall)
	return call != nil && call.replayed
}

const numberedPerPage = 100

func (c *Client) readListPage(ctx context.Context, token, target string, options restOptions, retry PageRetry) ([]byte, int, http.Header, *github.Response, error) {
	if retry == nil {
		if take, _ := ctx.Value(pageCallSlotKey{}).(func(context.Context) (func(), error)); take != nil {
			release, err := take(ctx)
			if err != nil {
				return nil, 0, nil, nil, err
			}
			defer release()
		}
	}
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

const nextLinkMaxBytes = 2048

func (c *Client) annotationPageLinks(header http.Header) (next, last int, err error) {
	for _, field := range header.Values("Link") {
		for part := range strings.SplitSeq(field, ",") {
			href, params, _ := strings.Cut(part, ";")
			target, open := strings.CutPrefix(strings.TrimSpace(href), "<")
			target, closed := strings.CutSuffix(target, ">")
			if !open || !closed || len(target) > nextLinkMaxBytes {
				return 0, 0, errors.New("invalid annotation page link")
			}
			u, err := url.Parse(target)
			if err != nil || !c.isAPIOrigin(u) || u.User != nil || u.Fragment != "" {
				return 0, 0, errors.New("invalid annotation page URL")
			}
			query, err := url.ParseQuery(u.RawQuery)
			if err != nil || len(query["page"]) != 1 {
				return 0, 0, errors.New("annotation link must name one page")
			}
			page, err := strconv.Atoi(query.Get("page"))
			if err != nil || page < 1 {
				return 0, 0, errors.New("invalid annotation page number")
			}
			switch strings.TrimSpace(params) {
			case `rel="next"`, "rel=next":
				if next != 0 {
					return 0, 0, errors.New("multiple next links on an annotation page")
				}
				next = page
			case `rel="last"`, "rel=last":
				if last != 0 {
					return 0, 0, errors.New("multiple last links on an annotation page")
				}
				last = page
			case `rel="first"`, "rel=first", `rel="prev"`, "rel=prev":
			default:
				return 0, 0, errors.New("invalid annotation page relation")
			}
		}
	}
	return next, last, nil
}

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

// WorkflowPath resolves a workflow file name or path to the path GitHub sends in workflow_run.
func (c *Client) WorkflowPath(ctx context.Context, token, owner, repo, workflow string) (string, error) {
	if c == nil {
		return "", ErrNoAppKey
	}
	target := c.base + RepoPath(owner, repo) + "/actions/workflows/" + url.PathEscape(workflow)
	body, status, _, err := c.readREST(ctx, http.MethodGet, target, token, restOptions{scope: c.TokenScope(token)})
	if err != nil {
		return "", err
	}
	if err := checkStatus(status, body); err != nil {
		return "", fmt.Errorf("GET %s: %w", ShownBody(target), err)
	}
	var answer struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return "", fmt.Errorf("decode workflow from %s: %w", ShownBody(target), ShownErr(err))
	}
	if answer.Path == "" {
		return "", fmt.Errorf("workflow from %s has no path", ShownBody(target))
	}
	return answer.Path, nil
}

// WorkflowRunsPageSize is the page size of a listing of workflow runs whose caller names no other.
const WorkflowRunsPageSize = 10

// MaxWorkflowRunsPage is the largest page a listing of workflow runs asks for. One run's object is
// about 13 KB on average and more with a long commit message, so a listing of pages larger than
// WorkflowRunsPageSize reads each page within PollResponseLimit rather than the 1 MiB bound.
const MaxWorkflowRunsPage = 50

// ListWorkflowRuns lists runs in a created window, of the runs event started where event is not
// empty and of every event where it is, perPage runs to a page (WorkflowRunsPageSize where perPage
// is not positive, and at most MaxWorkflowRunsPage). When splitAt is nonnegative and the first page
// reports more runs, it stops after that page so the caller can narrow the window without paying
// to fetch the remaining pages. before, where it is not nil, runs before each page's token is
// minted, and an error it answers ends the listing as a failed page does, with no mint for that
// page.
func (c *Client) ListWorkflowRuns(ctx context.Context, owner, repo, workflow, event string, since, until time.Time, perPage, splitAt int, before func() error, retry PageRetry, decode ActionsPageDecode) (int, error) {
	created := since.UTC().Format(time.RFC3339) + ".." + until.UTC().Format(time.RFC3339)
	path := RepoPath(owner, repo) + "/actions/workflows/" + url.PathEscape(workflow) + "/runs?created=" + url.QueryEscape(created)
	if event != "" {
		path += "&event=" + url.QueryEscape(event)
	}
	if perPage <= 0 {
		perPage = WorkflowRunsPageSize
	}
	var limit int64
	if perPage > WorkflowRunsPageSize {
		limit = PollResponseLimit
	}
	return c.listActionsPages(ctx, owner, repo, path, "workflow runs", min(perPage, MaxWorkflowRunsPage), splitAt, limit, false, before, retry, decode)
}

// ListWorkflowRunsAtHead lists the runs of workflow that event started at headSHA, and requires a
// whole listing.
func (c *Client) ListWorkflowRunsAtHead(ctx context.Context, owner, repo, workflow, event, headSHA string, retry PageRetry, decode ActionsPageDecode) error {
	path := RepoPath(owner, repo) + "/actions/workflows/" + url.PathEscape(workflow) + "/runs?event=" + url.QueryEscape(event) + "&head_sha=" + url.QueryEscape(headSHA)
	what := fmt.Sprintf("%s runs of %s/%s at %s", event, owner, repo, headSHA)
	_, err := c.listActionsPages(ctx, owner, repo, path, what, WorkflowRunsPageSize, -1, 0, true, nil, retry, decode)
	return err
}

// ListWorkflowRunJobs lists the latest attempt's jobs. A short listing is valid.
func (c *Client) ListWorkflowRunJobs(ctx context.Context, owner, repo string, runID int64, perPage int, retry PageRetry, decode ActionsPageDecode) error {
	path := RepoPath(owner, repo) + fmt.Sprintf("/actions/runs/%d/jobs?filter=latest", runID)
	what := fmt.Sprintf("jobs of %s/%s run %d", owner, repo, runID)
	_, err := c.listActionsPages(ctx, owner, repo, path, what, perPage, -1, 0, false, nil, retry, decode)
	return err
}

// ListWorkflowRunAttemptJobs lists one attempt's jobs and requires a whole listing.
func (c *Client) ListWorkflowRunAttemptJobs(ctx context.Context, owner, repo string, runID int64, attempt, perPage int, retry PageRetry, decode ActionsPageDecode) error {
	path := RepoPath(owner, repo) + fmt.Sprintf("/actions/runs/%d/attempts/%d/jobs", runID, attempt)
	what := fmt.Sprintf("jobs of %s/%s run %d attempt %d", owner, repo, runID, attempt)
	_, err := c.listActionsPages(ctx, owner, repo, path, what, perPage, -1, 0, true, nil, retry, decode)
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
	_, err := c.listActionsPages(ctx, owner, repo, path, what, perPage, -1, 0, true, nil, retry, decode)
	return err
}

// ActionsPageStatusError is a refusal of the listing itself, not of the preceding
// token lookup. Its StatusError carries GitHub's status and body.
type ActionsPageStatusError struct{ *StatusError }

func (e *ActionsPageStatusError) Unwrap() error { return e.StatusError }

func (c *Client) listActionsPages(ctx context.Context, owner, repo, path, what string, perPage, splitAt int, limit int64, whole bool, before func() error, retry PageRetry, decode ActionsPageDecode) (int, error) {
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
		body, status, _, response, err := c.readListPage(ctx, token, target, restOptions{scope: c.TokenScope(token), limit: limit}, retry)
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
	var items int
	return c.walkPages(path, pageWalk{perPage: perPage, maxPages: maxPages, items: &items}, func(target string, page int) (*github.Response, bool, error) {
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
		items = replayedItems(response, body)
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
	var items int
	return c.walkPages(path, pageWalk{perPage: commitPullsPerPage, maxPages: maxPages, capped: PageLimitError(maxPages), items: &items}, func(target string, page int) (*github.Response, bool, error) {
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
		items = replayedItems(response, body)
		return response, false, nil
	})
}

// ErrCommitPageUndecodable marks a page of commits whose body does not decode as GitHub's commit
// list or comparison: PullRequestCommits, CompareCommits and CompareCommitList wrap it beside the
// decoder's error, and its words open that error's text ("decode commits of PR #<n> page <p>: <the
// decoder's error>"). A comparison's page 1 that holds no commit of a total above 0 is one too
// (CompareCommitList), whose text says so in place of a decoder's error. The same read meets the
// same body again, so the delivery attribution counts it among the commit reads GitHub refuses for
// good.
var ErrCommitPageUndecodable = errors.New("decode commits")

// CommitsPerPage is the page size PullRequestCommits and CompareCommits ask GitHub for.
const CommitsPerPage = 100

// CommitList is the commits one read of GitHub listed, in commit order: their messages, the SHA
// of the last (Last), "" where it listed none, and the pages it read, a page that failed to read
// included but not a token mint that failed before it.
// FirstPageOnly is true only for a nonempty list whose commits all came from its first page:
// an empty continuation probe counts in Pages but cannot mix commits from another head.
type CommitList struct {
	Messages      []string
	Last          string
	Pages         int
	FirstPageOnly bool
}

type listedCommit struct {
	SHA    string `json:"sha"`
	Commit struct {
		Message string `json:"message"`
	} `json:"commit"`
}

func (l *CommitList) add(commits []listedCommit) {
	for _, commit := range commits {
		l.Messages = append(l.Messages, commit.Commit.Message)
		l.Last = commit.SHA
	}
}

// PullRequestCommits reads the commits GitHub lists for pull request number, the commits of its
// current head, at most maxPages pages of 100.
func (c *Client) PullRequestCommits(ctx context.Context, owner, repo string, number, maxPages int, limit int64, token func() (string, error), retry PageRetry) (CommitList, error) {
	return c.readCommits(ctx, RepoPath(owner, repo)+fmt.Sprintf("/pulls/%d/commits", number), fmt.Sprintf("PR #%d", number), maxPages, limit, token, retry,
		func(body []byte) ([]listedCommit, error) {
			var commits []listedCommit
			err := json.Unmarshal(body, &commits)
			return commits, err
		})
}

// CompareCommits reads the commits of head that base does not hold, GitHub's three-dot comparison
// (`GET /repos/{o}/{r}/compare/{base}...{head}`), at most maxPages pages of 100: the commits of a
// pull request whose head is head and whose base branch is base, named by the head itself, which
// a pull request's own list (PullRequestCommits) is not. GitHub pages a comparison only when asked
// for pages, and answers at most 250 commits otherwise.
func (c *Client) CompareCommits(ctx context.Context, owner, repo, base, head string, maxPages int, limit int64, token func() (string, error), retry PageRetry) (CommitList, error) {
	path := RepoPath(owner, repo) + "/compare/" + url.PathEscape(base) + "..." + url.PathEscape(head)
	return c.readCommits(ctx, path, base+"..."+head, maxPages, limit, token, retry,
		func(body []byte) ([]listedCommit, error) {
			var comparison struct {
				Commits []listedCommit `json:"commits"`
			}
			err := json.Unmarshal(body, &comparison)
			return comparison.Commits, err
		})
}

// CompareCommitList reads the commits of base...head (`GET
// /repos/{owner}/{repo}/compare/{base}...{head}`), oldest first, perPage asked to a page, each page
// within limit and under a token of its own, and answers them only whole: their messages, the SHA
// of the last and the pages read. It decodes only each page's status, total_commits and each
// commit's sha and message, never the files page 1 holds. GitHub may serve fewer commits a page
// than were asked, so the pages the walk reads are sized from the commits page 1 holds:
// ceil(total / those). Once page 1 has answered, the walk asks pages 2 to the last in turn by their
// numbers, never by GitHub's next-page links.
//
// afterFirst, where it is not nil, runs once page 1 is decoded and before any other page is asked
// for, with the total and the pages the walk will still read, and an error it answers ends the
// walk with that error.
//
// The walk answers no commit, beside the pages it read, where page 1's total passes maxCommits,
// before afterFirst, with a wrapped PageLimitError(ceil(maxCommits / perPage)), which a caller
// tests with errors.Is; where page 1 holds no commit of a total above 0, as
// ErrCommitPageUndecodable, before afterFirst; where a page's total differs from page 1's; where
// the commits its pages hold pass the total or fall short of it; on a page past limit
// (*ResponseTooLargeError); on a page that does not decode (ErrCommitPageUndecodable); and on a
// page that fails, which ends the walk before any later page is asked. The pages it counts are
// each counted once however many tries the retry made: a page that failed to read is among them,
// a token mint that failed before it is not.
func (c *Client) CompareCommitList(ctx context.Context, owner, repo, base, head string, perPage, maxCommits int, limit int64, token func() (string, error), retry PageRetry, afterFirst func(total, pagesLeft int) error) (CommitList, error) {
	if c == nil {
		return CommitList{}, ErrNoAppKey
	}
	path := RepoPath(owner, repo) + "/compare/" + url.PathEscape(base) + "..." + url.PathEscape(head)
	what := fmt.Sprintf("the comparison of %s/%s %s...%s", owner, repo, base, head)
	target, query, err := c.pageTarget(path, perPage)
	if err != nil {
		return CommitList{}, err
	}
	type comparePage struct {
		Status  string         `json:"status"`
		Total   int            `json:"total_commits"`
		Commits []listedCommit `json:"commits"`
	}
	var read CommitList
	readPage := func(page int) (comparePage, error) {
		var comparison comparePage
		current, err := token()
		if err != nil {
			return comparison, fmt.Errorf("mint installation token for %s page %d: %w", what, page, err)
		}
		read.Pages++
		query.Set("page", strconv.Itoa(page))
		target.RawQuery = query.Encode()
		body, status, _, _, err := c.readListPage(ctx, current, target.String(), restOptions{scope: c.TokenScope(current), limit: limit}, retry)
		if err == nil {
			err = checkStatus(status, body)
		}
		if err != nil {
			return comparison, fmt.Errorf("fetch %s page %d: %w", what, page, err)
		}
		if err := json.Unmarshal(body, &comparison); err != nil {
			return comparison, fmt.Errorf("%w of %s page %d: %w", ErrCommitPageUndecodable, what, page, ShownErr(err))
		}
		return comparison, nil
	}
	failed := func(err error) (CommitList, error) {
		return CommitList{Pages: read.Pages}, err
	}
	first, err := readPage(1)
	if err != nil {
		return failed(err)
	}
	total := first.Total
	if total > maxCommits {
		return failed(fmt.Errorf("%s holds %d commits, past %d: %w", what, total, maxCommits, PageLimitError((maxCommits+perPage-1)/perPage)))
	}
	pages := 1
	if total > 0 {
		if len(first.Commits) == 0 {
			return failed(fmt.Errorf("%w of %s page 1: it holds no commit of the %d GitHub counts", ErrCommitPageUndecodable, what, total))
		}
		pages = (total + len(first.Commits) - 1) / len(first.Commits)
	}
	if afterFirst != nil {
		if err := afterFirst(total, pages-1); err != nil {
			return failed(err)
		}
	}
	read.Messages = make([]string, 0, total)
	read.add(first.Commits)
	for page := 2; page <= pages; page++ {
		comparison, err := readPage(page)
		if err != nil {
			return failed(err)
		}
		if comparison.Total != total {
			return failed(fmt.Errorf("%s counts %d commits on page %d, and counted %d on page 1", what, comparison.Total, page, total))
		}
		read.add(comparison.Commits)
	}
	switch held := len(read.Messages); {
	case held > total:
		return failed(fmt.Errorf("%s lists %d commits of the %d GitHub counts (%s)", what, held, total, first.Status))
	case held < total:
		return failed(fmt.Errorf("%s ended with %d of the %d commits GitHub counts (%s)", what, held, total, first.Status))
	}
	return read, nil
}

func (c *Client) readCommits(ctx context.Context, path, what string, maxPages int, limit int64, token func() (string, error), retry PageRetry, decode func([]byte) ([]listedCommit, error)) (CommitList, error) {
	if c == nil {
		return CommitList{}, ErrNoAppKey
	}
	var list CommitList
	var items int
	err := c.walkPages(path, pageWalk{perPage: CommitsPerPage, maxPages: maxPages, items: &items}, func(target string, page int) (*github.Response, bool, error) {
		current, err := token()
		if err != nil {
			return nil, false, fmt.Errorf("mint installation token for the commits of %s page %d: %w", what, page, err)
		}
		list.Pages++
		body, status, _, response, err := c.readListPage(ctx, current, target, restOptions{scope: c.TokenScope(current), limit: limit}, retry)
		if err == nil {
			err = checkStatus(status, body)
		}
		if err != nil {
			return nil, false, fmt.Errorf("fetch commits of %s page %d: %w", what, page, err)
		}
		commits, err := decode(body)
		if err != nil {
			return nil, false, fmt.Errorf("%w of %s page %d: %w", ErrCommitPageUndecodable, what, page, ShownErr(err))
		}
		items = len(commits)
		if items > 0 {
			list.FirstPageOnly = page == 1
		}
		list.add(commits)
		return response, false, nil
	})
	return list, err
}

func replayedItems(response *github.Response, body []byte) int {
	if !replayedPage(response) {
		return 0
	}
	var items []struct{}
	if json.Unmarshal(body, &items) != nil {
		return 0
	}
	return len(items)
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
	ByRuleset   map[int64][]BranchRuleEvidence
}

// BranchRuleEvidence preserves the policy returned by GitHub before deriving the aggregate.
type BranchRuleEvidence struct {
	Type       string          `json:"type"`
	Parameters json.RawMessage `json:"parameters,omitempty"`
}

// BranchRulesetSnapshot is the version and conditions of a single repository-visible ruleset.
type BranchRulesetSnapshot struct {
	ID          int64     `json:"id"`
	Target      string    `json:"target"`
	Enforcement string    `json:"enforcement"`
	UpdatedAt   time.Time `json:"updated_at"`
	Conditions  struct {
		RefName *struct {
			Include []string `json:"include"`
			Exclude []string `json:"exclude"`
		} `json:"ref_name"`
	} `json:"conditions"`
	Rules []BranchRuleEvidence `json:"rules"`
}

// BranchRuleset reads the ruleset through the repository, including inherited rulesets GitHub
// makes visible there. It does not ask for the source organization's administration history.
func (c *Client) BranchRuleset(ctx context.Context, token, owner, repo string, id int64) (BranchRulesetSnapshot, error) {
	var result BranchRulesetSnapshot
	body, _, err := c.readRepositoryJSON(ctx, token, RepoPath(owner, repo)+"/rulesets/"+strconv.FormatInt(id, 10), owner+"/"+repo)
	if err != nil {
		return result, err
	}
	if err := json.Unmarshal(body, &result); err != nil {
		return result, fmt.Errorf("decode ruleset %d: %w", id, ShownErr(err))
	}
	if id <= 0 || result.ID != id || result.Target != "branch" || result.UpdatedAt.IsZero() || result.Rules == nil {
		return result, fmt.Errorf("ruleset %d did not answer a branch ruleset with a revision and rules", id)
	}
	return result, nil
}

// BranchRuleChecks lists required status contexts and code scanning tools, the Apps each context
// is pinned to, and whether a merge_queue rule applies, and reads the pull_request rules
// (ReviewRule). If a conditional first page returns 304 with a Link, discard its validator and
// read the first page again unconditionally before following the new listing's links.
func (c *Client) BranchRuleChecks(ctx context.Context, token, owner, repo, branch string, maxPages int, etag string, retry PageRetry, discardValidator func()) (BranchRuleResult, error) {
	if c == nil {
		return BranchRuleResult{}, ErrNoAppKey
	}
	ctx = Unconditional(ctx)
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
			BranchRuleEvidence
			RulesetID int64 `json:"ruleset_id"`
		}
		if err := json.Unmarshal(body, &rules); err != nil {
			return nil, false, fmt.Errorf("branch rules of %s: %w", branch, ShownErr(err))
		}
		if rules == nil {
			return nil, false, fmt.Errorf("branch rules of %s: expected a rules array", branch)
		}
		if page == 1 && len(rules) < pageSize && header.Get("Link") == "" {
			result.ETag = header.Get("ETag")
		}
		for _, rule := range rules {
			if rule.RulesetID > 0 {
				if result.ByRuleset == nil {
					result.ByRuleset = make(map[int64][]BranchRuleEvidence)
				}
				result.ByRuleset[rule.RulesetID] = append(result.ByRuleset[rule.RulesetID], rule.BranchRuleEvidence)
			}
			var parameters struct {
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
			if len(rule.Parameters) != 0 {
				if err := json.Unmarshal(rule.Parameters, &parameters); err != nil {
					return nil, false, fmt.Errorf("branch rules of %s: %w", branch, ShownErr(err))
				}
			}
			switch rule.Type {
			case "pull_request":
				p, reviews := parameters, &result.Reviews
				reviews.Approvals = max(reviews.Approvals, p.Approvals)
				reviews.CodeOwners = reviews.CodeOwners || p.CodeOwners
				reviews.LastPushApproval = reviews.LastPushApproval || p.LastPushApproval
				reviews.ThreadResolution = reviews.ThreadResolution || p.ThreadResolution
				for _, reviewer := range p.Reviewers {
					reviews.RequiredReviewers = reviews.RequiredReviewers || reviewer.MinimumApprovals > 0
				}
			case "required_status_checks":
				for _, check := range parameters.Checks {
					names[check.Context] = struct{}{}
					if check.Context != "" && check.IntegrationID > 0 && !slices.Contains(apps[check.Context], check.IntegrationID) {
						apps[check.Context] = append(apps[check.Context], check.IntegrationID)
					}
				}
			case "code_scanning":
				for _, tool := range parameters.Tools {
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
