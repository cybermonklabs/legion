package githubapp

import (
	"context"
	"encoding/json"
	"net/url"
	"strconv"

	"github.com/google/go-github/v93/github"
)

// CommitCheckRuns lists every run of the commit, including earlier attempts (filter=all).
// before runs ahead of each page when supplied.
func (c *Client) CommitCheckRuns(ctx context.Context, token, owner, repo, sha string, maxPages int, before func()) ([]github.CheckRun, error) {
	var runs []github.CheckRun
	if err := c.scanCommitCheckRuns(ctx, token, owner, repo, sha, maxPages, before, appendLegacyPage(&runs)); err != nil {
		return nil, err
	}
	return runs, nil
}

// ScanCommitCheckRuns calls visit for each linked page of a commit's check runs.
// A caller that selects only a few runs need not keep the other pages.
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

// SuiteNewestRunIDs lists the ids of check suite suite's runs of its newest attempt
// (`GET /repos/{owner}/{repo}/check-suites/{suite}/check-runs?filter=latest`, the listing
// ListSuiteCheckRuns reads for Dispatch's repair of a short suite), 100 to a page and at most
// maxPages pages, past which it fails (PageLimitError). A full page a cache replays with no Link
// pages on, as ListSuiteCheckRuns's does. before runs ahead of each page when supplied.
func (c *Client) SuiteNewestRunIDs(ctx context.Context, token, owner, repo string, suite int64, maxPages int, before func()) ([]int64, error) {
	if c == nil {
		return nil, ErrNoAppKey
	}
	path := RepoPath(owner, repo) + "/check-suites/" + strconv.FormatInt(suite, 10) + "/check-runs?filter=latest"
	repoFull := owner + "/" + repo
	field := "check runs of suite " + strconv.FormatInt(suite, 10)
	var ids []int64
	var items int
	err := c.walkPages(path, pageWalk{perPage: objectsPerPage, maxPages: maxPages, capped: PageLimitError(maxPages), items: &items}, func(target string, _ int) (*github.Response, bool, error) {
		if before != nil {
			before()
		}
		page, response, err := readCommitPage(ctx, c, token, target, repoFull, field, decodeSuiteRunIDs, func(run *suiteRunID) string {
			if run.ID <= 0 {
				return "id"
			}
			return ""
		})
		if err != nil {
			return nil, false, err
		}
		for _, run := range page {
			ids = append(ids, run.ID)
		}
		items = len(page)
		return response, false, nil
	})
	if err != nil {
		return nil, err
	}
	return ids, nil
}

type suiteRunID struct {
	ID int64 `json:"id"`
}

func decodeSuiteRunIDs(body []byte) ([]suiteRunID, error) {
	var answer struct {
		Runs []suiteRunID `json:"check_runs"`
	}
	err := json.Unmarshal(body, &answer)
	return answer.Runs, err
}

// CommitCheckSuites lists every check suite of the commit.
func (c *Client) CommitCheckSuites(ctx context.Context, token, owner, repo, sha string, maxPages int, before func()) ([]github.CheckSuite, error) {
	var suites []github.CheckSuite
	err := scanCommitObjects(ctx, c, token, owner, repo, sha, "/check-suites", "check_suites", maxPages, before,
		appendLegacyPage(&suites), func(body []byte) ([]github.CheckSuite, error) {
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

// CommitStatuses lists the statuses from the commit's combined status endpoint.
// It does not use the combined state.
func (c *Client) CommitStatuses(ctx context.Context, token, owner, repo, sha string, maxPages int, before func()) ([]github.RepoStatus, error) {
	var statuses []github.RepoStatus
	err := scanCommitObjects(ctx, c, token, owner, repo, sha, "/status", "statuses", maxPages, before,
		appendLegacyPage(&statuses), func(body []byte) ([]github.RepoStatus, error) {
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

func appendLegacyPage[T any](items *[]T) func([]T) {
	return func(page []T) {
		if *items == nil {
			*items = page
		} else {
			*items = append(*items, page...)
		}
	}
}

func scanCommitObjects[T any](ctx context.Context, c *Client, token, owner, repo, sha, endpoint, field string, maxPages int, before func(), visit func([]T), decode func([]byte) ([]T, error), missing func(*T) string) error {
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
