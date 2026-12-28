package githubapp

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/google/go-github/v93/github"
)

type IssueEvent struct {
	Event string `json:"event"`
	Actor struct {
		Login string `json:"login"`
		Type  string `json:"type"`
	} `json:"actor"`
	CreatedAt time.Time `json:"created_at"`
}

const issueCloseEventPageLimit = 10

func (c *Client) NewestIssueCloseEventSince(ctx context.Context, token, owner, repo string, number int, since time.Time, match func(IssueEvent) bool) (IssueEvent, bool, error) {
	if c == nil {
		return IssueEvent{}, false, ErrNoAppKey
	}
	path := RepoPath(owner, repo) + "/issues/" + strconv.Itoa(number) + "/events"
	options := restOptions{scope: c.TokenScope(token)}
	var newest IssueEvent
	var found bool
	var page []IssueEvent
	err := c.walkPagesBackward(path, "issue events", 100, issueCloseEventPageLimit, func(target string) ([]byte, *github.Response, error) {
		body, status, _, response, err := c.readListPage(ctx, token, target, options, nil)
		if err == nil {
			err = checkStatus(status, body)
		}
		return body, response, err
	}, func(body []byte) (bool, error) {
		clear(page)
		if err := json.Unmarshal(body, &page); err != nil {
			return false, fmt.Errorf("decode issue events: %w", ShownErr(err))
		}
		for i := len(page) - 1; i >= 0; i-- {
			event := &page[i]
			if event.CreatedAt.Before(since) {
				return true, nil
			}
			if event.Event == "closed" && match(*event) {
				newest, found = *event, true
				return true, nil
			}
		}
		return false, nil
	})
	return newest, found, err
}
