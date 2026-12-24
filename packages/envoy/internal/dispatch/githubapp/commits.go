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

// RepositoryAnswer is the repository metadata Dispatch reads when it needs GitHub's
// current default branch, including when a repository was renamed or transferred.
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

var errStatusListCapped = errors.New("githubapp: the status list reached its page cap")

// CommitStatusList reads the commit's status list, GET /repos/{owner}/{repo}/commits/{sha}/statuses,
// newest first, following GitHub's next-page links: where want names contexts, until every one of
// them has been seen; where it names none, to the end; at most maxPages pages either way. before,
// where it is not nil, runs before each page's request. end is whether the read reached the list's
// last page; a read that stopped once it saw every wanted context, or at maxPages, did not. A page
// GitHub refuses, or one that does not decode, ends the read with its error, beside the statuses
// the pages before it held.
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
