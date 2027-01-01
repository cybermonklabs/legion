package threadpage

import (
	"fmt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

// PositionField names the two parts of a thread's position in a log of an issue's threads.
const PositionField = "last_activity_at,id"

// LogQuery is what the query of every log of an issue's threads takes.
type LogQuery struct {
	routing.PageQuery
	After  *string `query:"after"`
	Before *string `query:"before"`
	Author *string `query:"author"`
}

// Page reads the page of the log that the query asks for.
func (q LogQuery) Page() (Page, error) {
	page := Page{Limit: q.Limit, Offset: q.Offset}
	for _, position := range []struct {
		name string
		raw  *string
		into **Position
	}{{"after", q.After, &page.After}, {"before", q.Before, &page.Before}} {
		if position.raw == nil {
			continue
		}
		read, ok := parsePosition(*position.raw)
		if !ok {
			return Page{}, apicode.Refuse(apicode.PositionInvalid,
				"%s reads a thread's %s, a UTC time with six fractional digits and Z, a comma and a lower-case UUID; %q is none",
				position.name, PositionField, *position.raw)
		}
		*position.into = read
	}
	if q.Author != nil {
		if *q.Author == "" {
			return Page{}, apicode.Refuse(apicode.InvalidQuery, "author must be %s", fixedValues["author"])
		}
		page.Author = *q.Author
	}
	return page, nil
}

// RequireReached refuses a page whose after is above the newest thread of the log. selected is what
// the page selected, and newest selects the first thread of the log with no filter.
func (p Page) RequireReached(selected Selected, newest func(Page) (Selected, error)) error {
	if p.After == nil || selected.Total > 0 {
		return nil
	}
	first, err := newest(Page{Limit: 1})
	if err != nil {
		return fmt.Errorf("read the newest thread of the issue: %w", err)
	}
	if len(first.Positions) == 0 || p.After.newerThan(first.Positions[0]) {
		return apicode.Refuse(apicode.PositionInvalid,
			"after is %q, above this log's last %s: no thread of the issue stands at or above it", p.After.Cursor(), PositionField)
	}
	return nil
}
