package githubapp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/google/go-github/v93/github"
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
	target, err := url.Parse(c.base + repoPath(owner, repo) + "/issues/" + strconv.Itoa(number) + "/events")
	if err != nil {
		return IssueEvent{}, false, ShownErr(err)
	}
	q := target.Query()
	q.Set("per_page", "100")
	options := restOptions{scope: c.TokenScope(token)}
	pages := 0
	readPage := func() ([]byte, *github.Response, error) {
		if pages == issueCloseEventPageLimit {
			return nil, nil, fmt.Errorf("issue events exceed the %d-page limit", issueCloseEventPageLimit)
		}
		pages++
		target.RawQuery = q.Encode()
		body, status, _, response, err := c.readListPage(ctx, token, target.String(), options, nil)
		if err != nil {
			return nil, nil, err
		}
		if status != http.StatusOK {
			return nil, nil, &StatusError{Status: status, Body: string(body)}
		}
		return body, response, nil
	}
	body, response, err := readPage()
	if err != nil {
		return IssueEvent{}, false, err
	}
	if _, err := c.checkPageRelation(response.Header, "last"); err != nil {
		return IssueEvent{}, false, err
	}
	var firstBody []byte
	if response.LastPage != 0 {
		firstBody = body
		q.Set("page", strconv.Itoa(response.LastPage))
		body, response, err = readPage()
		if err != nil {
			return IssueEvent{}, false, err
		}
	} else if next, err := c.checkPageRelation(response.Header, "next"); err != nil {
		return IssueEvent{}, false, err
	} else if next {
		return IssueEvent{}, false, fmt.Errorf("issue events link names a next page but no last page")
	}

	var page []IssueEvent
	for {
		if err := json.Unmarshal(body, &page); err != nil {
			return IssueEvent{}, false, fmt.Errorf("decode issue events: %w", ShownErr(err))
		}
		for i := len(page) - 1; i >= 0; i-- {
			event := &page[i]
			if event.CreatedAt.Before(since) {
				return IssueEvent{}, false, nil
			}
			if event.Event == "closed" && match(*event) {
				return *event, true, nil
			}
		}
		if response == nil {
			return IssueEvent{}, false, nil
		}
		if _, err := c.checkPageRelation(response.Header, "prev"); err != nil {
			return IssueEvent{}, false, err
		}
		prev := response.PrevPage
		if prev == 0 {
			return IssueEvent{}, false, nil
		}
		if _, err := c.checkPageRelation(response.Header, "first"); err != nil {
			return IssueEvent{}, false, err
		}
		if firstBody != nil && prev == response.FirstPage {
			body, response = firstBody, nil
		} else {
			q.Set("page", strconv.Itoa(prev))
			body, response, err = readPage()
			if err != nil {
				return IssueEvent{}, false, err
			}
		}
		// JSON leaves absent fields alone when it reuses elements in a slice.
		clear(page)
	}
}
