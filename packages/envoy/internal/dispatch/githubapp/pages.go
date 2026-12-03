package githubapp

import (
	"bytes"
	"context"
	"encoding/json"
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
// retry policy, without minting a new token on each retry of the same page.
type PageRetry func(context.Context, func(context.Context) ([]byte, int, http.Header, error)) ([]byte, int, http.Header, error)

// walkPages keeps the original request path and filters. GitHub's Link may use a
// repository number instead of its name; only the SDK's page number or cursor is needed.
// A zero cap is unlimited; a nil capped error takes the pages read up to the cap.
func (c *Client) walkPages(path string, perPage, cap int, capped error, cursor bool, read func(string, int) (*github.Response, bool, error)) error {
	target, err := url.Parse(c.base + path)
	if err != nil {
		return ShownErr(err)
	}
	q := target.Query()
	q.Set("per_page", strconv.Itoa(perPage))
	if !cursor {
		q.Set("page", "1")
	}
	for count := 1; ; count++ {
		target.RawQuery = q.Encode()
		response, stop, err := read(target.String(), count)
		if err != nil {
			return err
		}
		if err := checkPageLinks(response.Header, c.base, c.isAPIOrigin); err != nil {
			return err
		}
		if stop {
			return nil
		}
		if cursor {
			if response.Cursor == "" {
				return nil
			}
			q.Set("cursor", response.Cursor)
		} else {
			if response.NextPage == 0 {
				return nil
			}
			q.Set("page", strconv.Itoa(response.NextPage))
		}
		if cap > 0 && count == cap {
			return capped
		}
	}
}

// readListPage returns the last attempt's SDK response along with the bounded body.
// Retry sees the same raw status and headers as Client.Read; other callers receive
// a rate limit classified against the client's clock.
func (c *Client) readListPage(ctx context.Context, token, target string, options restOptions, retry PageRetry) ([]byte, int, http.Header, *github.Response, error) {
	var response *github.Response
	ask := func(ctx context.Context) ([]byte, int, http.Header, error) {
		response = nil
		sdk, call, err := c.newRESTRequest(ctx, http.MethodGet, target, token, options, nil)
		if err != nil {
			return nil, 0, nil, err
		}
		defer call.close()
		var body bytes.Buffer
		response, err = sdk.Do(call.request, &body)
		if response == nil {
			return call.result(nil, body.Bytes(), err)
		}
		return call.result(response.Response, body.Bytes(), err)
	}
	if retry == nil {
		retry = func(ctx context.Context, ask func(context.Context) ([]byte, int, http.Header, error)) ([]byte, int, http.Header, error) {
			return ask(ctx)
		}
	}
	body, status, header, err := retry(ctx, ask)
	return body, status, header, response, err
}

// nextLinkMaxBytes bounds a next-page target before the helper uses its page number or cursor.
const nextLinkMaxBytes = 2048

// checkPageLinks checks the next targets. go-github parses the page values, but
// does not check where the link points and silently ignores malformed URLs.
func checkPageLinks(header http.Header, base string, onOrigin func(*url.URL) bool) error {
	for _, value := range header.Values("Link") {
		for part := range strings.SplitSeq(value, ",") {
			href, params, _ := strings.Cut(part, ";")
			for param := range strings.SplitSeq(params, ";") {
				if strings.TrimSpace(param) != `rel="next"` {
					continue
				}
				target := strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(href), "<"), ">")
				if len(target) > nextLinkMaxBytes {
					return fmt.Errorf("next page link %q is longer than %d bytes", ShownBody(target), nextLinkMaxBytes)
				}
				parsed, err := url.Parse(target)
				if err != nil {
					return fmt.Errorf("parse next page link %q: %w", ShownBody(target), ShownErr(err))
				}
				if !onOrigin(parsed) {
					return fmt.Errorf("next page link %q leaves the API origin %s", ShownBody(target), base)
				}
				break
			}
		}
	}
	return nil
}

// ActionsPageDecode keeps the items a caller reads and returns the page's count
// and GitHub's total_count.
type ActionsPageDecode func([]byte) (count, total int, err error)

// ListWorkflowRuns lists runs in a created window. When splitAt is nonnegative and
// the first page reports more runs, it stops after that page so the caller can
// narrow the window without paying to fetch the remaining pages.
func (c *Client) ListWorkflowRuns(ctx context.Context, owner, repo, workflow string, since, until time.Time, splitAt int, retry PageRetry, decode ActionsPageDecode) (int, error) {
	created := since.UTC().Format(time.RFC3339) + ".." + until.UTC().Format(time.RFC3339)
	path := repoPath(owner, repo) + "/actions/workflows/" + url.PathEscape(workflow) + "/runs?created=" + url.QueryEscape(created)
	// A run can hold a 65,536-character head commit message. The largest of 300
	// runs measured on GitHub was 79,943 bytes, so ten fit in the 1 MiB bound.
	return c.listActionsPages(ctx, owner, repo, path, "workflow runs", 10, splitAt, false, retry, decode)
}

// ListWorkflowRunJobs lists the latest attempt's jobs. A short listing is valid.
func (c *Client) ListWorkflowRunJobs(ctx context.Context, owner, repo string, runID int64, perPage int, retry PageRetry, decode ActionsPageDecode) (int, error) {
	path := repoPath(owner, repo) + fmt.Sprintf("/actions/runs/%d/jobs?filter=latest", runID)
	what := fmt.Sprintf("jobs of %s/%s run %d", owner, repo, runID)
	return c.listActionsPages(ctx, owner, repo, path, what, perPage, -1, false, retry, decode)
}

// ListWorkflowRunAttemptJobs lists one attempt's jobs and requires a whole listing.
func (c *Client) ListWorkflowRunAttemptJobs(ctx context.Context, owner, repo string, runID int64, attempt, perPage int, retry PageRetry, decode ActionsPageDecode) (int, error) {
	path := repoPath(owner, repo) + fmt.Sprintf("/actions/runs/%d/attempts/%d/jobs", runID, attempt)
	what := fmt.Sprintf("jobs of %s/%s run %d attempt %d", owner, repo, runID, attempt)
	return c.listActionsPages(ctx, owner, repo, path, what, perPage, -1, true, retry, decode)
}

// ListWorkflowRunArtifacts lists a run's artifacts (optionally filtered by name)
// and requires a whole listing.
func (c *Client) ListWorkflowRunArtifacts(ctx context.Context, owner, repo string, runID int64, name string, perPage int, retry PageRetry, decode ActionsPageDecode) (int, error) {
	path := repoPath(owner, repo) + fmt.Sprintf("/actions/runs/%d/artifacts", runID)
	what := fmt.Sprintf("artifacts of %s/%s run %d", owner, repo, runID)
	if name != "" {
		path += "?name=" + url.QueryEscape(name)
		what += fmt.Sprintf(" named %q", name)
	}
	return c.listActionsPages(ctx, owner, repo, path, what, perPage, -1, true, retry, decode)
}

// ActionsPageStatusError is a refusal of the listing itself, not of the preceding
// token lookup. Its StatusError carries GitHub's status and body.
type ActionsPageStatusError struct{ *StatusError }

func (e *ActionsPageStatusError) Unwrap() error { return e.StatusError }

func (c *Client) listActionsPages(ctx context.Context, owner, repo, path, what string, perPage, splitAt int, whole bool, retry PageRetry, decode ActionsPageDecode) (int, error) {
	if c == nil {
		return 0, ErrNoAppKey
	}
	var listed, total, lastPage int
	err := c.walkPages(path, perPage, 0, nil, false, func(target string, page int) (*github.Response, bool, error) {
		lastPage = page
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
		return response, page == 1 && splitAt >= 0 && total > splitAt, nil
	})
	if err == nil && whole && listed < total {
		err = fmt.Errorf("list %s (page %d): the listing ended with %d of the %d items GitHub counts listed", what, lastPage, listed, total)
	}
	return total, err
}

// PullRequestCommitMessages reads messages in commit order. The request count
// includes a page that failed to read, but not a token mint that failed before it.
func (c *Client) PullRequestCommitMessages(ctx context.Context, owner, repo string, number, maxPages int, limit int64, token func() (string, error), retry PageRetry) ([]string, int, error) {
	if c == nil {
		return nil, 0, ErrNoAppKey
	}
	path := repoPath(owner, repo) + fmt.Sprintf("/pulls/%d/commits", number)
	var messages []string
	var read int
	err := c.walkPages(path, 100, maxPages, nil, false, func(target string, page int) (*github.Response, bool, error) {
		current, err := token()
		if err != nil {
			return nil, false, fmt.Errorf("mint installation token for %s/%s PR #%d commits page %d: %w", owner, repo, number, page, err)
		}
		read++
		body, status, header, response, err := c.readListPage(ctx, current, target, restOptions{scope: c.TokenScope(current), limit: limit}, retry)
		if err == nil {
			err = checkResponseAt(status, header, body, c.limitNow())
		}
		if err != nil {
			return nil, false, fmt.Errorf("fetch commits of PR #%d page %d: %w", number, page, err)
		}
		var commits []struct {
			Commit struct {
				Message string `json:"message"`
			} `json:"commit"`
		}
		if err := json.Unmarshal(body, &commits); err != nil {
			return nil, false, fmt.Errorf("decode commits of PR #%d page %d: %w", number, page, ShownErr(err))
		}
		for _, commit := range commits {
			messages = append(messages, commit.Commit.Message)
		}
		return response, false, nil
	})
	return messages, read, err
}

// BranchRuleChecks lists the branch's required status contexts and code scanning tools.
func (c *Client) BranchRuleChecks(ctx context.Context, token, owner, repo, branch string, maxPages int) ([]string, error) {
	if c == nil {
		return nil, ErrNoAppKey
	}
	path := repoPath(owner, repo) + "/rules/branches/" + url.PathEscape(branch)
	names := make(map[string]struct{})
	capped := fmt.Errorf("branch rules of %s: more than %d pages", branch, maxPages)
	err := c.walkPages(path, 100, maxPages, capped, false, func(target string, _ int) (*github.Response, bool, error) {
		body, status, header, response, err := c.readListPage(ctx, token, target, restOptions{scope: c.TokenScope(token)}, nil)
		if err == nil {
			err = checkResponseAt(status, header, body, c.limitNow())
		}
		if err != nil {
			return nil, false, fmt.Errorf("branch rules of %s: %w", branch, err)
		}
		var rules []struct {
			Type       string `json:"type"`
			Parameters struct {
				Checks []struct {
					Context string `json:"context"`
				} `json:"required_status_checks"`
				Tools []struct {
					Tool string `json:"tool"`
				} `json:"code_scanning_tools"`
			}
		}
		if err := json.Unmarshal(body, &rules); err != nil {
			return nil, false, fmt.Errorf("branch rules of %s: %w", branch, ShownErr(err))
		}
		for _, rule := range rules {
			switch rule.Type {
			case "required_status_checks":
				for _, check := range rule.Parameters.Checks {
					names[check.Context] = struct{}{}
				}
			case "code_scanning":
				for _, tool := range rule.Parameters.Tools {
					names[tool.Tool] = struct{}{}
				}
			}
		}
		return response, false, nil
	})
	if err != nil {
		return nil, err
	}
	delete(names, "")
	required := make([]string, 0, len(names))
	for name := range names {
		required = append(required, name)
	}
	slices.Sort(required)
	return required, nil
}
