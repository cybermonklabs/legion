//go:build testhooks

package api

import (
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testcleanup"
)

func init() { addTourSteps("merge-bot", mergeBotTourSteps) }

func mergeBotTourSteps() []tourStep {
	day := func(*testing.T, *routeTour) tourRequest {
		return tourRequest{Query: url.Values{"repo": {"cybermonklabs/legion"}, "day": {time.Now().UTC().Format(time.DateOnly)}}, As: tourPerson("alice")}
	}
	readiness := func(*testing.T, *routeTour) tourRequest {
		return tourRequest{Query: url.Values{"repo": {"cybermonklabs/legion"}, "numbers": {"1"}}, As: tourPerson("alice")}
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
		{Method: http.MethodGet, Pattern: "/merge-bot/first-readiness", Status: http.StatusOK, Setup: readiness},
		{Method: http.MethodGet, Pattern: "/merge-bot/groups", Status: http.StatusOK, Setup: day},
		{Method: http.MethodGet, Pattern: "/merge-bot/staging", Status: http.StatusOK, Setup: day},
		{Method: http.MethodGet, Pattern: "/merge-bot/tree-checks", Status: http.StatusOK, Setup: day},
		{Method: http.MethodGet, Pattern: "/merge-bot/journal", Status: http.StatusOK, Setup: day},
		{Method: http.MethodGet, Pattern: "/merge-bot/shadow", Name: "configured repository", Status: http.StatusBadGateway, Setup: shadow},
		{Method: http.MethodGet, Pattern: "/merge-bot/shadow", Name: "unserved repository", Status: http.StatusNotFound, Setup: unserved},
	}
}
