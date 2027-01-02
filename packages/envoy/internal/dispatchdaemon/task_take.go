package dispatchdaemon

import (
	"context"
	"encoding/json"
	"strings"
)

const takePath = "/legion/v1/tasks/take"

// TaskTakeOptions carries the positional task and the issue from --issue.
type TaskTakeOptions struct {
	Issue, Task string
	DryRun      bool
}

// TaskTake requests a task for the caller's team. It returns the daemon's JSON, or an HTTP request preview on a dry run.
func (c Client) TaskTake(ctx context.Context, o TaskTakeOptions) (json.RawMessage, error) {
	if !issueKey.MatchString(o.Issue) || strings.TrimSpace(o.Task) == "" {
		return nil, usage("INVALID_TASK_TAKE", "use `dispatch task take TASK --issue KEY`")
	}
	body := struct {
		Issue string `json:"issue"`
		Task  string `json:"task"`
	}{o.Issue, o.Task}
	if o.DryRun {
		return preview(takePath, body)
	}
	target, err := c.daemonTarget()
	if err != nil {
		return nil, err
	}
	answer, err := c.post(ctx, target, takePath, o.Issue, body)
	if err != nil {
		return nil, err
	}
	var taken struct {
		Issue   string `json:"issue"`
		Task    string `json:"task"`
		Attempt string `json:"attempt"`
	}
	if err := json.Unmarshal(answer, &taken); err != nil || taken.Issue == "" || taken.Task == "" || taken.Attempt == "" {
		return nil, invalidAnswer(o.Issue)
	}
	return answer, nil
}
