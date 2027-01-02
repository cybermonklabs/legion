package dispatchdaemon

import (
	"context"
	"encoding/json"
	"strings"
)

const closePath = "/legion/v1/roots/close"

// IssueCloseOptions carries the positional issue and its --reason or --reason-file input.
type IssueCloseOptions struct {
	Issue  string
	Reason Input
	DryRun bool
}

// IssueClose requests closure of an issue. It returns the daemon's JSON, or an HTTP request preview on a dry run.
func (c Client) IssueClose(ctx context.Context, o IssueCloseOptions) (json.RawMessage, error) {
	if !issueKey.MatchString(o.Issue) {
		return nil, usage("INVALID_ISSUE", "use `dispatch issue close KEY --reason TEXT`")
	}
	reason, err := readInput(o.Reason, c.Files, "--reason")
	if err != nil {
		return nil, err
	}
	if err := validateText(reason, "--reason"); err != nil {
		return nil, err
	}
	if strings.TrimSpace(string(reason)) == "" {
		return nil, usage("MISSING_REASON", "give a reason with --reason or --reason-file")
	}
	body := struct {
		Issue  string `json:"issue"`
		Reason string `json:"reason"`
	}{o.Issue, string(reason)}
	if o.DryRun {
		return preview(closePath, body)
	}
	target, err := c.daemonTarget()
	if err != nil {
		return nil, err
	}
	return c.post(ctx, target, closePath, o.Issue, body)
}
