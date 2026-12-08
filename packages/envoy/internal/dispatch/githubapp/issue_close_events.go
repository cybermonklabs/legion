package githubapp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"time"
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
// The caller supplies an ordinary installation read token. GitHub lists an issue's events oldest
// first and pages them by number, so the search finds the last page and then walks backwards page
// by page until it finds a match, reaches an older event or has read the first page. Each page is
// one request at that page's URL (numberedPage), conditional on the answer the client kept for it
// (ConditionalReads). A 304 is read as the kept page with the Link kept with it, since a 304
// carries none, and that Link can be out of date: a full page whose events have not changed can
// since have gained a page after it. So the search takes a page's Link as a hint, and finds the
// last page by going, from the first, to the furthest page a page's Link names by last or next,
// and from a full page (numberedPerPage) whose Link names none further, to the page after it,
// until it reads a page that is not full. A page read on the way is not read again on the walk
// back. It refuses if it would read more than ten pages in total (issueCloseEventPageLimit), the
// page read after a full one included.
func (c *Client) NewestIssueCloseEventSince(ctx context.Context, token, owner, repo string, number int, since time.Time, match func(IssueEvent) bool) (IssueEvent, bool, error) {
	if c == nil {
		return IssueEvent{}, false, ErrNoAppKey
	}
	scope, authorization := c.TokenScope(token), "Bearer "+token
	first := c.base + RepoPath(owner, repo) + "/issues/" + strconv.Itoa(number) + "/events?per_page=" + strconv.Itoa(numberedPerPage)
	pages := 0
	// readPage is the events of page n, decoded into events, whose elements it reuses, and the
	// page's Link.
	readPage := func(n int, events []IssueEvent) ([]IssueEvent, string, error) {
		if pages == issueCloseEventPageLimit {
			return nil, "", fmt.Errorf("issue events exceed the %d-page limit", issueCloseEventPageLimit)
		}
		pages++
		body, status, header, err := c.do(ctx, scope, http.MethodGet, numberedPage(first, n), authorization)
		if err != nil {
			return nil, "", err
		}
		if err := checkResponseAt(status, header, body, c.limitNow()); err != nil {
			return nil, "", err
		}
		// JSON leaves absent fields alone when it reuses elements in a slice.
		clear(events)
		if err := json.Unmarshal(body, &events); err != nil {
			return nil, "", fmt.Errorf("decode issue events: %w", ShownErr(err))
		}
		return events, header.Get("Link"), nil
	}
	// furthest is the furthest page link names by last or next, and 0 where it names neither.
	furthest := func(link string) (int, error) {
		byLast, err := linkedPage(link, c.base, "last")
		if err != nil {
			return 0, err
		}
		byNext, err := linkedPage(link, c.base, "next")
		return max(byLast, byNext), err
	}

	// read is each page read on the way to the last, by its number, for the walk back.
	read := map[int][]IssueEvent{}
	last := 1
	events, link, err := readPage(last, nil)
	for err == nil {
		read[last] = events
		var later int
		if later, err = furthest(link); err != nil {
			break
		}
		if later <= last {
			if len(events) < numberedPerPage {
				break
			}
			later = last + 1
		}
		last = later
		events, link, err = readPage(last, nil)
	}
	if err != nil {
		return IssueEvent{}, false, err
	}

	var unread []IssueEvent
	for n := last; n >= 1; n-- {
		page, kept := read[n]
		if !kept {
			if unread, _, err = readPage(n, unread); err != nil {
				return IssueEvent{}, false, err
			}
			page = unread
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
	}
	return IssueEvent{}, false, nil
}
