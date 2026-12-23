package githubapp

import (
	"context"
	"encoding/json"
	"net/url"

	"github.com/google/go-github/v93/github"
)

func (c *Client) CommitCheckRuns(ctx context.Context, token, owner, repo, sha string, maxPages int, before func()) ([]github.CheckRun, error) {
	var runs []github.CheckRun
	err := c.scanCommitCheckRuns(ctx, token, owner, repo, sha, maxPages, before, func(page []github.CheckRun) { runs = append(runs, page...) })
	return runs, err
}

func (c *Client) ScanCommitCheckRuns(ctx context.Context, token, owner, repo, sha string, maxPages int, visit func([]github.CheckRun)) error {
	return c.scanCommitCheckRuns(ctx, token, owner, repo, sha, maxPages, nil, visit)
}

func (c *Client) scanCommitCheckRuns(ctx context.Context, token, owner, repo, sha string, maxPages int, before func(), visit func([]github.CheckRun)) error {
	return scanCommitObjects(ctx, c, token, owner, repo, sha, "/check-runs?filter=all", "check_runs", maxPages, before, visit,
		func(body []byte) ([]github.CheckRun, error) {
			var answer struct { Runs []github.CheckRun `json:"check_runs"` }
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
	err := scanCommitObjects(ctx, c, token, owner, repo, sha, "/check-suites", "check_suites", maxPages, before,
		func(page []github.CheckSuite) { suites = append(suites, page...) }, func(body []byte) ([]github.CheckSuite, error) {
			var answer struct { Suites []github.CheckSuite `json:"check_suites"` }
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
	err := scanCommitObjects(ctx, c, token, owner, repo, sha, "/status", "statuses", maxPages, before,
		func(page []github.RepoStatus) { statuses = append(statuses, page...) }, func(body []byte) ([]github.RepoStatus, error) {
			var answer struct { Statuses []github.RepoStatus `json:"statuses"` }
			err := json.Unmarshal(body, &answer)
			return answer.Statuses, err
		}, missingStatusMember)
	if err != nil {
		return nil, err
	}
	return statuses, nil
}

func scanCommitObjects[T any](ctx context.Context, c *Client, token, owner, repo, sha, endpoint, field string, maxPages int, before func(), visit func([]T), decode func([]byte) ([]T, error), missing func(*T) string) error {
	if c == nil {
		return ErrNoAppKey
	}
	path := RepoPath(owner, repo) + "/commits/" + url.PathEscape(sha) + endpoint
	return c.walkPages(path, pageWalk{perPage: objectsPerPage, maxPages: maxPages, capped: PageLimitError(maxPages)}, func(target string, _ int) (*github.Response, bool, error) {
		if before != nil {
			before()
		}
		page, response, err := readCommitPage(ctx, c, token, target, owner+"/"+repo, field, decode, missing)
		if err != nil {
			return response, false, err
		}
		visit(page)
		return response, false, nil
	})
}
