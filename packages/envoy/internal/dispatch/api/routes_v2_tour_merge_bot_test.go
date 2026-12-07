package api

import (
	"net/http"
	"net/url"
	"testing"
)

func init() { addTourSteps("merge-bot", mergeBotTourSteps) }

// mergeBotTourSteps are the route tour's steps of the merge bot's two reads of a repository's day:
// groups answered 501 NOT_BUILT while it is not built, and shadow 404 FEATURE_OFF, since the tour's
// server holds no merge bot records (Deps.MergeBot nil).
func mergeBotTourSteps() []tourStep {
	day := func(*testing.T, *routeTour) tourRequest {
		return tourRequest{Query: url.Values{"repo": {"cybermonklabs/legion"}, "day": {"2026-12-07"}}, As: tourPerson("alice")}
	}
	return []tourStep{
		{Method: http.MethodGet, Pattern: "/merge-bot/groups", Status: http.StatusNotImplemented, Setup: day},
		{Method: http.MethodGet, Pattern: "/merge-bot/shadow", Status: http.StatusNotFound, Setup: day},
	}
}
