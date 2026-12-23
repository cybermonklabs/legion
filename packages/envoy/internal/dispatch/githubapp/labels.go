package githubapp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
)

// ErrLabelAbsent is RemoveIssueLabel's answer where GitHub says the issue or pull request does not
// hold the label (404).
var ErrLabelAbsent = errors.New("the issue holds no such label")

// AddIssueLabel adds label to issue or pull request number of owner/repo with token, a token whose
// grant may write the repository's pull requests, and answers the label names GitHub says it holds
// after.
func (c *Client) AddIssueLabel(ctx context.Context, token, owner, repo string, number int, label string) ([]string, error) {
	if c == nil {
		return nil, ErrNoAppKey
	}
	answer, err := c.writeRepositoryJSON(ctx, token, http.MethodPost, issueLabelsPath(owner, repo, number), http.StatusOK,
		struct {
			Labels []string `json:"labels"`
		}{[]string{label}})
	if err != nil {
		return nil, err
	}
	return labelNames(answer)
}

// RemoveIssueLabel removes label from issue or pull request number of owner/repo with token and
// answers the label names GitHub says it holds after; ErrLabelAbsent where it held no such label.
func (c *Client) RemoveIssueLabel(ctx context.Context, token, owner, repo string, number int, label string) ([]string, error) {
	if c == nil {
		return nil, ErrNoAppKey
	}
	answer, err := c.writeRepositoryJSON(ctx, token, http.MethodDelete, issueLabelsPath(owner, repo, number)+"/"+url.PathEscape(label), http.StatusOK, nil)
	if status := (*StatusError)(nil); errors.As(err, &status) && status.Status == http.StatusNotFound {
		return nil, fmt.Errorf("%w: %w", ErrLabelAbsent, err)
	}
	if err != nil {
		return nil, err
	}
	return labelNames(answer)
}

func issueLabelsPath(owner, repo string, number int) string {
	return RepoPath(owner, repo) + "/issues/" + strconv.Itoa(number) + "/labels"
}

// labelNames is the names of the labels GitHub answered.
func labelNames(answer []byte) ([]string, error) {
	var labels []struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(answer, &labels); err != nil {
		return nil, fmt.Errorf("decode labels: %w", ShownErr(err))
	}
	names := make([]string, len(labels))
	for i, label := range labels {
		names[i] = label.Name
	}
	return names, nil
}
