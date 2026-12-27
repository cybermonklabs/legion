package githubapp

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"time"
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
	target, q, err := c.pageTarget(RepoPath(owner, repo)+"/issues/"+strconv.Itoa(number)+"/events", numberedPerPage)
	if err != nil {
		return IssueEvent{}, false, err
	}
	options := restOptions{scope: c.TokenScope(token)}
	type eventsPage struct {
		events   []IssueEvent
		prev     int
		replayed bool
	}
	pages := 0
	readPage := func(n int, events []IssueEvent) (eventsPage, int, error) {
		if pages == issueCloseEventPageLimit {
			return eventsPage{}, 0, fmt.Errorf("issue events exceed the %d-page limit", issueCloseEventPageLimit)
		}
		pages++
		q.Del("page")
		if n > 1 {
			q.Set("page", strconv.Itoa(n))
		}
		target.RawQuery = q.Encode()
		body, status, _, response, err := c.readListPage(ctx, token, target.String(), options, nil)
		if err == nil {
			err = checkStatus(status, body)
		}
		if err != nil {
			return eventsPage{}, 0, err
		}
		clear(events[:cap(events)])
		if err := json.Unmarshal(body, &events); err != nil {
			return eventsPage{}, 0, fmt.Errorf("decode issue events: %w", ShownErr(err))
		}
		prev, err := c.linkedPage(response.Header, "prev", response.PrevPage)
		if err != nil {
			return eventsPage{}, 0, err
		}
		byLast, err := c.linkedPage(response.Header, "last", response.LastPage)
		if err != nil {
			return eventsPage{}, 0, err
		}
		byNext, err := c.linkedPage(response.Header, "next", response.NextPage)
		if err != nil {
			return eventsPage{}, 0, err
		}
		return eventsPage{events: events, prev: prev, replayed: replayedPage(response)}, max(byLast, byNext), nil
	}

	read := map[int]eventsPage{}
	last := 1
	for {
		page, later, err := readPage(last, nil)
		if err != nil {
			return IssueEvent{}, false, err
		}
		read[last] = page
		if later <= last {
			if len(page.events) < numberedPerPage || !page.replayed {
				break
			}
			later = last + 1
		}
		last = later
	}

	var unread []IssueEvent
	for n := last; n != 0; {
		page, kept := read[n]
		if !kept {
			var err error
			if page, _, err = readPage(n, unread); err != nil {
				return IssueEvent{}, false, err
			}
			unread = page.events
		}
		for i := len(page.events) - 1; i >= 0; i-- {
			event := &page.events[i]
			if event.CreatedAt.Before(since) {
				return IssueEvent{}, false, nil
			}
			if event.Event == "closed" && match(*event) {
				return *event, true, nil
			}
		}
		if page.prev >= n {
			return IssueEvent{}, false, fmt.Errorf("the prev page link of issue events page %d names page %d", n, page.prev)
		}
		n = page.prev
	}
	return IssueEvent{}, false, nil
}
