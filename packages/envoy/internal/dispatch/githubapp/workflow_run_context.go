package githubapp

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
)

// WorkflowRunContext supplies entry-workflow facts absent from a broker result
// token. It is read at the credential's exact run attempt, never a latest run.
type WorkflowRunContext struct {
	ID      int64  `json:"id"`
	Attempt int64  `json:"run_attempt"`
	Event   string `json:"event"`
	Path    string `json:"path"`
	HeadSHA string `json:"head_sha"`
}

func (c *Client) ReadWorkflowRunContext(ctx context.Context, token, owner, repo string, run, attempt int64) (WorkflowRunContext, error) {
	path := RepoPath(owner, repo) + "/actions/runs/" + strconv.FormatInt(run, 10) + "/attempts/" + strconv.FormatInt(attempt, 10)
	body, _, err := c.readRepositoryJSON(ctx, token, path, owner+"/"+repo)
	if err != nil {
		return WorkflowRunContext{}, err
	}
	var answer WorkflowRunContext
	if err := json.Unmarshal(body, &answer); err != nil {
		return answer, fmt.Errorf("decode workflow run context: %w", ShownErr(err))
	}
	if answer.ID != run || answer.Attempt != attempt || answer.Event == "" || answer.Path == "" || !commitSHA.MatchString(answer.HeadSHA) {
		return answer, fmt.Errorf("GitHub's workflow run answer does not name the requested attempt with its entry, event and whole head")
	}
	return answer, nil
}
