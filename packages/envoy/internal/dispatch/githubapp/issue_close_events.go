package githubapp

import (
	"context"
	"encoding/json"
	"fmt"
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
// first and pages them by number, so the search finds the last page and then walks back through
// the page each page's Link names by prev until it finds a match, reaches an older event or has
// read a page that names none. Each page is one request at that page's URL under the reader's own
// path, conditional on the answer the client kept for it (ConditionalReads). A 304 is read as the
// kept page with the Link kept with it, since a 304 carries none, and that Link can be out of
// date: a full page whose events have not changed can since have gained a page after it, though
// the pages before it, and so its prev, stay as they were. So the search takes a replayed page's
// Link as a hint, and finds the last page by going, from the first, to the furthest page a page's
// Link names by last or next, and from a replayed full page (numberedPerPage) whose Link names
// none further, to the page after it, until it reads a page that is neither. A page read on the
// way is not read again on the walk back. It refuses if it would read more than ten pages in
// total (issueCloseEventPageLimit), the page read after a replayed full one included.
func (c *Client) NewestIssueCloseEventSince(ctx context.Context, token, owner, repo string, number int, since time.Time, match func(IssueEvent) bool) (IssueEvent, bool, error) {
	if c == nil {
		return IssueEvent{}, false, ErrNoAppKey
	}
	target, q, err := c.pageTarget(RepoPath(owner, repo)+"/issues/"+strconv.Itoa(number)+"/events", numberedPerPage)
	if err != nil {
		return IssueEvent{}, false, err
	}
	options := restOptions{scope: c.TokenScope(token)}
	// eventsPage is one page's events, the page its Link names by prev, 0 where it names none, and
	// whether the conditional reads replayed it (replayedPage).
	type eventsPage struct {
		events   []IssueEvent
		prev     int
		replayed bool
	}
	pages := 0
	// readPage is page n, its events decoded into events, whose elements it reuses, and the
	// furthest page its Link names by last or next, 0 where it names neither. The first page's URL
	// names no page, as GitHub's own first page does.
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
		// JSON leaves absent fields alone when it reuses elements in a slice, up to its capacity.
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

	// read is each page read on the way to the last, by its number, for the walk back.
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
