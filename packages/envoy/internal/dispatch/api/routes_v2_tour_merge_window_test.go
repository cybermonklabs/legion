//go:build testhooks

package api

import (
	"net/http"
	"net/url"
	"testing"
)

func init() { addTourSteps("merge-window", mergeWindowTourSteps) }

// mergeWindowTourSteps reads the decision journal of a day holding one decided event, so the
// tour's contract holds an event's members to the committed document.
func mergeWindowTourSteps() []tourStep {
	day := func(t *testing.T, tour *routeTour) tourRequest {
		seedExec(t, tour.database, "a decided merge window event", `insert into merge_window_events
			(repo, number, head, kind, source, source_id, event_at, decided_at, verdict, changed, holders, mergeable)
			values ('cybermonklabs/legion', 7, 'h7', 'push', 'github', 'h7', '2026-12-07T10:00:00Z', '2026-12-07T10:00:05Z',
				'held', true, '[{"number": 3, "head": "h3"}]', 'MERGEABLE')
			on conflict do nothing`)
		return tourRequest{Query: url.Values{"repo": {"cybermonklabs/legion"}, "day": {"2026-12-07"}}, As: tourPerson("alice")}
	}
	return []tourStep{
		{Method: http.MethodGet, Pattern: "/merge-window/decisions", Status: http.StatusOK, Setup: day},
	}
}
