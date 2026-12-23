package githubapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/google/go-github/v93/github"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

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

const PollResponseLimit = 16 << 20

const objectsPerPage = 100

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

var ErrCompareNotFound = errors.New("GitHub cannot compare the pair")

func (c *Client) CommitOnBranch(ctx context.Context, token, owner, repo, branch, sha string) (bool, error) {
	if c == nil {
		return false, ErrNoAppKey
	}
	path := RepoPath(owner, repo) +
		"/compare/" + url.PathEscape(branch) + "..." + url.PathEscape(sha) + "?per_page=1&page=2"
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
	holds := comparison.Status == "behind" || comparison.Status == "identical"
	if c.repositoryTokens != nil {
		if id := accesslog.LogID(ctx); id != "" {
			slog.InfoContext(ctx, "dispatch: broker-backed GitHub comparison answered",
				"log_id", id, "repository", owner+"/"+repo, "base", branch, "head", sha, "holds", holds)
		}
	}
	return holds, nil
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

type RepositoryAnswer struct {
	DefaultBranch string `json:"default_branch"`
	FullName      string `json:"full_name"`
	Fork          bool   `json:"fork"`
}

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

func RepoPath(owner, repo string) string {
	return "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo)
}

type PageLimitError int

func (limit PageLimitError) Error() string {
	return fmt.Sprintf("the listing did not end within %d pages", int(limit))
}

func (c *Client) CommitCheckRuns(ctx context.Context, token, owner, repo, sha string, maxPages int, before func()) ([]github.CheckRun, error) {
	var runs []github.CheckRun
	if err := c.scanCommitCheckRuns(ctx, token, owner, repo, sha, maxPages, before, appendPage(&runs)); err != nil {
		return nil, err
	}
	return runs, nil
}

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

func (c *Client) CommitStatuses(ctx context.Context, token, owner, repo, sha string, maxPages int, before func()) ([]github.RepoStatus, error) {
	var statuses []github.RepoStatus
	err := scanCommitObjects(ctx, c, token, owner, repo, sha, "/status", "statuses", maxPages, before, appendPage(&statuses),
		func(body []byte) ([]github.RepoStatus, error) {
			var answer struct {
				Statuses []github.RepoStatus `json:"statuses"`
			}
			err := json.Unmarshal(body, &answer)
			return answer.Statuses, err
		}, func(status *github.RepoStatus) string {
			switch {
			case status.GetID() <= 0:
				return "id"
			case status.GetContext() == "":
				return "context"
			case status.GetState() == "":
				return "state"
			}
			return ""
		})
	if err != nil {
		return nil, err
	}
	return statuses, nil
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
	if c == nil {
		return ErrNoAppKey
	}
	path := RepoPath(owner, repo) + "/commits/" + url.PathEscape(sha) + endpoint
	repoFull := owner + "/" + repo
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
