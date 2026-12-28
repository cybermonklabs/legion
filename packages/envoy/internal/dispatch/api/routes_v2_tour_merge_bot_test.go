//go:build testhooks

package api

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/sjawhar/envoy/internal/testcleanup"
)

func init() { addTourSteps("merge-bot", mergeBotTourSteps) }

func mergeBotTourSteps() []tourStep {
	day := func(*testing.T, *routeTour) tourRequest {
		return tourRequest{Query: url.Values{"repo": {"cybermonklabs/legion"}, "day": {"2026-12-07"}}, As: tourPerson("alice")}
	}
	shadow := func(t *testing.T, tour *routeTour) tourRequest {
		previous := tour.served.deps.MergeWindowRepos
		tour.served.deps.MergeWindowRepos = []string{"cybermonklabs/legion"}
		testcleanup.Add(t, func() { tour.served.deps.MergeWindowRepos = previous })
		return day(t, tour)
	}
	unserved := func(t *testing.T, tour *routeTour) tourRequest {
		request := shadow(t, tour)
		request.Query.Set("repo", "another/repo")
		return request
	}
	return []tourStep{
		{Method: http.MethodGet, Pattern: "/merge-bot/groups", Status: http.StatusOK, Setup: day},
		{Method: http.MethodGet, Pattern: "/merge-bot/staging", Status: http.StatusOK, Setup: day},
		{Method: http.MethodGet, Pattern: "/merge-bot/target-reports", Status: http.StatusOK, Setup: func(*testing.T, *routeTour) tourRequest {
			return tourRequest{Query: url.Values{"repo": {"cybermonklabs/legion"}, "commit": {"0123456789abcdef0123456789abcdef01234567"}}, As: tourPerson("alice")}
		}},
		{Method: http.MethodGet, Pattern: "/merge-bot/tree-checks", Status: http.StatusOK, Setup: day},
		{Method: http.MethodGet, Pattern: "/merge-bot/journal", Status: http.StatusOK, Setup: day},
		{Method: http.MethodGet, Pattern: "/merge-bot/shadow", Name: "configured repository", Status: http.StatusBadGateway, Setup: shadow},
		{Method: http.MethodGet, Pattern: "/merge-bot/shadow", Name: "unserved repository", Status: http.StatusNotFound, Setup: unserved},
	}
}
