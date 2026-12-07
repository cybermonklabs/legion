package api

import (
	"net/http"
	"net/url"
	"testing"
)

func init() { addTourSteps("merge-bot", mergeBotTourSteps) }

// mergeBotTourSteps are the route tour's steps of the merge bot's two reads of a repository's day:
// the groups, answered 200 (an empty list, the tour recording none), and the shadow read, answered
// 501 NOT_BUILT while it is not built.
func mergeBotTourSteps() []tourStep {
	day := func(*testing.T, *routeTour) tourRequest {
		return tourRequest{Query: url.Values{"repo": {"cybermonklabs/legion"}, "day": {"2026-12-07"}}, As: tourPerson("alice")}
	}
	return []tourStep{
		{Method: http.MethodGet, Pattern: "/merge-bot/groups", Status: http.StatusOK, Setup: day},
		{Method: http.MethodGet, Pattern: "/merge-bot/shadow", Status: http.StatusNotImplemented, Setup: day},
	}
}
