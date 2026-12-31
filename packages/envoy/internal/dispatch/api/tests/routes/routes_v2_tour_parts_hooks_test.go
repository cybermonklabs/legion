//go:build testhooks

package routes_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// A tourPart is one part of the route tour, and its two cases: tour walks its steps
// (v2RouteTour), and refusals sends its refusals (v2RouteTourRefusalsAreListedOnTheirOperations).
// A part holds the steps whose route's first segment under /api/v2 segments names. The one part
// whose segments is nil holds every step whose segment no other part names. The deal reads only a
// route's pattern: no reading of time or of the steps' order.
type tourPart struct {
	tour, refusals func(*testing.T)
	segments       []string
}

func tourParts() []tourPart {
	return []tourPart{
		{TestV2RouteTourPart1, TestV2RouteTourRefusalsAreListedOnTheirOperationsPart1, []string{"issues"}},
		{TestV2RouteTourPart2, TestV2RouteTourRefusalsAreListedOnTheirOperationsPart2, []string{"projects", "issues"}}, // INFRA-9347 plant: issues doubled
		{TestV2RouteTourPart3, TestV2RouteTourRefusalsAreListedOnTheirOperationsPart3, []string{"artifacts"}},
		{TestV2RouteTourPart4, TestV2RouteTourRefusalsAreListedOnTheirOperationsPart4, []string{"me"}},
		{TestV2RouteTourPart5, TestV2RouteTourRefusalsAreListedOnTheirOperationsPart5, []string{"agents", "asks", "comments", "messages"}},
		{TestV2RouteTourPart6, TestV2RouteTourRefusalsAreListedOnTheirOperationsPart6, []string{
			"broadcasts", "credential-requests", "definitions", "events", "going-requests", "going-runs", "merge-bot",
			"priorities", "repositories", "search-records", "search-results", "session-moves", "settings",
		}},
		{TestV2RouteTourPart7, TestV2RouteTourRefusalsAreListedOnTheirOperationsPart7, nil},
	}
}

// tourSegment is the first segment of pattern under /api/v2: "issues" for /api/v2/issues/{key} and
// for a step's /issues/{key}.
func tourSegment(pattern string) string {
	segment, _, _ := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(pattern, "/api/v2"), "/"), "/")
	return segment
}

// holds reports whether part, of parts, holds a route of pattern.
func (part tourPart) holds(parts []tourPart, pattern string) bool {
	segment := tourSegment(pattern)
	if part.segments != nil {
		return slices.Contains(part.segments, segment)
	}
	return !slices.ContainsFunc(parts, func(other tourPart) bool { return slices.Contains(other.segments, segment) })
}

// steps is the steps of the route tour that part, of parts, holds, in the tour's order.
func (part tourPart) steps(parts []tourPart) []testserver.TourStep {
	return slices.DeleteFunc(testserver.TourSteps(), func(step testserver.TourStep) bool { return !part.holds(parts, step.Pattern) })
}

// inPart is the class of the composed routes that part, of parts, holds, judged on each route's
// own pattern.
func (part tourPart) inPart(parts []tourPart) func(core.ApiRouteForTest) bool {
	return func(route core.ApiRouteForTest) bool { return part.holds(parts, route.Pattern) }
}

// tourPartOf answers the parts of the route tour and the one whose case t is, after it holds the
// parts to holding each step once (requireTourParts).
func tourPartOf(t *testing.T) ([]tourPart, tourPart) {
	t.Helper()
	parts := tourParts()
	requireTourParts(t, parts)
	at := slices.IndexFunc(parts, func(part tourPart) bool {
		return apitest.TestName(part.tour) == t.Name() || apitest.TestName(part.refusals) == t.Name()
	})
	if at < 0 {
		t.Fatalf("tourParts lists no part whose case is %s, so nothing says which steps it walks", t.Name())
	}
	return parts, parts[at]
}

// requireTourParts fails naming each step of the route tour that the parts hold other than once,
// each part that holds no step, and each segment a part names that no step's route has.
func requireTourParts(t *testing.T, parts []tourPart) {
	t.Helper()
	steps := testserver.TourSteps()
	if len(steps) == 0 {
		t.Fatal("UNKNOWN: the route tour lists no step, so the parts hold nothing to judge")
	}
	called := map[string]bool{}
	for _, step := range steps {
		called[tourSegment(step.Pattern)] = true
	}
	for index, part := range parts {
		for _, segment := range part.segments {
			if !called[segment] {
				t.Errorf("part %d of the route tour names /api/v2/%s, which no step's route has", index+1, segment)
			}
		}
		if len(part.steps(parts)) == 0 {
			t.Errorf("part %d of the route tour holds no step", index+1)
		}
	}
	for _, step := range steps {
		held := 0
		for _, part := range parts {
			if part.holds(parts, step.Pattern) {
				held++
			}
		}
		if held != 1 {
			t.Errorf("the parts of the route tour hold the step %s %d times, want once", step.NameMethod(), held)
		}
	}
}
