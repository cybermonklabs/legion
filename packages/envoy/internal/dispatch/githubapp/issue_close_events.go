package githubapp

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/google/go-github/v93/github"

	"github.com/sjawhar/envoy/internal/redact"
)

// IssueEvent is the part of a GitHub issue event that identifies its action, actor and time.
type IssueEvent struct {
	Event string `json:"event"`
	Actor struct {
		Login string `json:"login"`
		Type  string `json:"type"`
	} `json:"actor"`
	CreatedAt time.Time `json:"created_at"`
}

const issueCloseEventPageLimit = 10

// NewestIssueCloseEventSince returns the newest close event at or after since that match accepts.
// The caller supplies an ordinary installation read token. The first request finds the last page;
// the search then walks backwards until it finds a match, reaches an older event or runs out of
// pages. It refuses if it would read more than ten pages in total.
func (c *Client) NewestIssueCloseEventSince(ctx context.Context, token, owner, repo string, number int, since time.Time, match func(IssueEvent) bool) (IssueEvent, bool, error) {
	if c == nil {
		return IssueEvent{}, false, ErrNoAppKey
	}
	path := RepoPath(owner, repo) + "/issues/" + strconv.Itoa(number) + "/events"
	options := restOptions{scope: c.TokenScope(token)}
	var newest IssueEvent
	var found bool
	var page []IssueEvent
	err := c.walkPagesBackward(path, "issue events", 100, issueCloseEventPageLimit, func(target string) (redact.Answer, *github.Response, error) {
		body, status, _, response, err := c.readListPage(ctx, token, target, options, nil)
		if err == nil {
			err = checkStatus(status, body)
		}
		return body, response, err
	}, func(body redact.Answer) (bool, error) {
		// JSON leaves absent fields alone when it reuses elements in a slice.
		clear(page)
		if err := body.Decode(&page); err != nil {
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
