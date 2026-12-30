package githubapp

import (
	"context"
	"encoding/json"
	"net/url"

	"github.com/google/go-github/v93/github"
)

// ScanCommitCheckRuns calls visit for each linked page of a commit's check runs, earlier attempts
// included (filter=all). A caller that selects only a few runs need not keep the other pages.
func (c *Client) ScanCommitCheckRuns(ctx context.Context, token, owner, repo, sha string, maxPages int, visit func([]github.CheckRun)) error {
	if c == nil {
		return ErrNoAppKey
	}
	path := RepoPath(owner, repo) + "/commits/" + url.PathEscape(sha) + "/check-runs?filter=all"
	repoFull := owner + "/" + repo
	return c.walkPages(path, pageWalk{perPage: objectsPerPage, maxPages: maxPages, capped: PageLimitError(maxPages)}, func(target string, _ int) (*github.Response, bool, error) {
		page, response, err := readCommitPage(ctx, c, token, target, repoFull, "check_runs", decodeCheckRuns, missingRunMember)
		if err != nil {
			return nil, false, err
		}
		visit(page)
		return response, false, nil
	})
}

func decodeCheckRuns(body []byte) ([]github.CheckRun, error) {
	var answer struct {
		Runs []github.CheckRun `json:"check_runs"`
	}
	err := json.Unmarshal(body, &answer)
	return answer.Runs, err
}

func missingRunMember(run *github.CheckRun) string {
	switch {
	case run.GetID() <= 0:
		return "id"
	case run.GetName() == "":
		return "name"
	case run.GetStatus() == "":
		return "status"
	}
	return ""
}
