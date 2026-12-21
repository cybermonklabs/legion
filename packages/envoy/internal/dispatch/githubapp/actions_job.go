package githubapp

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/commitid"
)

type ActionsPullRequestHead struct {
	Commit       string
	RepositoryID int64
}

// ActionsRunPullRequestHead reads the head of an attempt of the expected workflow, including forks.
func (c *Client) ActionsRunPullRequestHead(ctx context.Context, token, owner, repo, expectedWorkflow string, run, attempt int64) (ActionsPullRequestHead, error) {
	if c == nil {
		return ActionsPullRequestHead{}, ErrNoAppKey
	}
	path := RepoPath(owner, repo) + "/actions/runs/" + strconv.FormatInt(run, 10) + "/attempts/" + strconv.FormatInt(attempt, 10)
	body, _, err := c.readRepositoryJSON(ctx, token, path, owner+"/"+repo)
	if err != nil {
		return ActionsPullRequestHead{}, err
	}
	var answer struct {
		ID         int64  `json:"id"`
		RunAttempt int64  `json:"run_attempt"`
		Event      string `json:"event"`
		Path       string `json:"path"`
		HeadSHA    string `json:"head_sha"`
		HeadRepo   struct {
			ID int64 `json:"id"`
		} `json:"head_repository"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return ActionsPullRequestHead{}, fmt.Errorf("decode Actions run %d attempt %d: %w", run, attempt, err)
	}
	workflow, _, _ := strings.Cut(answer.Path, "@")
	if answer.ID != run || answer.RunAttempt != attempt || answer.Event != "pull_request" ||
		workflow != expectedWorkflow || !commitid.Valid(answer.HeadSHA) || answer.HeadRepo.ID <= 0 {
		return ActionsPullRequestHead{}, fmt.Errorf("GitHub did not confirm the head of CI pull request run %d attempt %d", run, attempt)
	}
	return ActionsPullRequestHead{Commit: answer.HeadSHA, RepositoryID: answer.HeadRepo.ID}, nil
}
