//go:build testhooks

package routes_test

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
)

// A refusal of a narrow token names each route that the token may call, and of a route with cases
// the cases. The words for the routes without cases stand here letter by letter.
func TestTheWordsForANarrowTokenNameTheCasesThatItMayUse(t *testing.T) {
	t.Parallel()
	holds := core.RouteRow{ApproveOnly: true, ResultsScope: true, DeploysScope: true, PublisherReads: true}
	states := core.RouteRow{ApproveOnly: true, ApproveStates: []string{"approved", "withdrawn"}}
	plain := func(row core.RouteRow, method, pattern string) core.ApiRouteForTest {
		row.Method, row.Pattern = method, "/api/v2"+pattern
		return core.ApiRouteForTest{RouteRow: row, Version: core.ApiV2ForTest}
	}
	entry := func(row core.RouteRow, method, pattern string) core.Case {
		row.Method, row.Pattern = method, pattern
		return core.Case{Entry: row}
	}
	withCases := func(method, pattern string, by core.CaseChoice, cases, dry core.Cases) core.ApiRouteForTest {
		return requestkit.MountRowForTest(core.RouteRow{Method: method, Pattern: pattern, Versions: core.OnlyV2ForAPI, By: by, Cases: cases, DryRun: dry})[0]
	}
	refused := core.RouteRow{Read: core.ReadEntryForTest{Writes: core.ReadWritesNothingForTest, RefuseReadOnly: true}}
	introspection := plain(core.RouteRow{CallerIntrospection: true}, http.MethodPost, "/questions")

	before := []core.ApiRouteForTest{
		plain(holds, http.MethodPost, "/writes"), plain(states, http.MethodPut, "/states"),
		plain(refused, http.MethodGet, "/reads"), plain(core.RouteRow{}, http.MethodPost, "/others"), introspection,
	}
	kinds := withCases(http.MethodPost, "/kinds", core.CaseChoice{Value: "kind"},
		core.Cases{"check": entry(holds, http.MethodPost, "/a"), "carry": entry(holds, http.MethodPost, "/b"), "note": entry(core.RouteRow{}, http.MethodPost, "/c"),
			"spec": entry(core.RouteRow{}, http.MethodPost, "/d")},
		core.Cases{"check": entry(holds, http.MethodPost, "/a/dry-run"), "spec": entry(holds, http.MethodPost, "/d/dry-run")})
	after := append(before[:len(before):len(before)],
		kinds,
		withCases(http.MethodPost, "/answers", core.CaseChoice{Value: "state"},
			core.Cases{"approved": entry(states, http.MethodPost, "/e"), "refused": entry(core.RouteRow{}, http.MethodPost, "/f")}, nil),
		withCases(http.MethodPost, "/reviews", core.CaseChoice{Value: "kind"},
			core.Cases{"plan": entry(states, http.MethodPost, "/g"), "text": entry(core.RouteRow{}, http.MethodPost, "/h")}, nil),
		withCases(http.MethodGet, "/lists", core.CaseChoice{Sent: []string{"issue", "project"}},
			core.Cases{"issue": entry(refused, http.MethodGet, "/i"), "project": entry(core.RouteRow{}, http.MethodGet, "/j")}, nil),
		withCases(http.MethodPost, "/closed", core.CaseChoice{Value: "kind"}, core.Cases{"one": entry(core.RouteRow{}, http.MethodPost, "/k")}, nil),
		withCases(http.MethodPost, "/asked", core.CaseChoice{Value: "kind"},
			core.Cases{"who": entry(core.RouteRow{CallerIntrospection: true}, http.MethodPost, "/l"), "what": entry(core.RouteRow{}, http.MethodPost, "/m")}, nil))

	const (
		suffixBefore = " and the caller-introspection routes (POST /api/v2/questions): nothing ran"
		suffixAfter  = " and the caller-introspection routes (POST /api/v2/questions, POST /api/v2/asked (kind who)): nothing ran"
		publisher    = " (repo=cybermonklabs/legion, by=started)"
		ofKinds      = "POST /api/v2/kinds (kind carry or check or a dry run of spec)"
	)
	for name, row := range map[string]struct {
		words         func([]core.ApiRouteForTest) string
		before, after string
	}{
		"an approve-only token": {requestkit.ApproveOnlyRefusalFor,
			"this request's credential is an approve-only token, which may call only the routes Dispatch's approve list names (on /api/v1: ; on /api/v2: " +
				"POST /api/v2/writes, PUT /api/v2/states (state approved or withdrawn))" + suffixBefore,
			"this request's credential is an approve-only token, which may call only the routes Dispatch's approve list names (on /api/v1: ; on /api/v2: " +
				"POST /api/v2/answers (state approved), " + ofKinds + ", POST /api/v2/reviews (kind plan with state approved or withdrawn), " +
				"POST /api/v2/writes, PUT /api/v2/states (state approved or withdrawn))" + suffixAfter},
		"a results token": {api.ResultsOnlyRefusalForTest,
			"this request's credential is a results token, which may call only the routes Dispatch's results list names (POST /api/v2/writes)" + suffixBefore,
			"this request's credential is a results token, which may call only the routes Dispatch's results list names (POST /api/v2/writes, " + ofKinds + ")" + suffixAfter},
		"a deploys token": {api.DeploysOnlyRefusalForTest,
			"this request's credential is a deploys token, which may call only the routes Dispatch's deploys list names (POST /api/v2/writes)" + suffixBefore,
			"this request's credential is a deploys token, which may call only the routes Dispatch's deploys list names (POST /api/v2/writes, " + ofKinds + ")" + suffixAfter},
		"Legion's publisher": {api.LegionPublisherRefusalForForTest,
			"this credential is Legion's staging publisher token, which must be read-only and may call only POST /api/v2/writes" + publisher + suffixBefore,
			"this credential is Legion's staging publisher token, which must be read-only and may call only POST /api/v2/writes, " + ofKinds + publisher + suffixAfter},
		"a read-only token": {api.ReadOnlyRefusalForForTest,
			"this request's credential is a read-only token, which may call only the GET routes Dispatch classes as reads (all but GET /api/v2/reads)" + suffixBefore,
			"this request's credential is a read-only token, which may call only the GET routes Dispatch classes as reads (all but GET /api/v2/reads, " +
				"GET /api/v2/lists (case issue))" + suffixAfter},
	} {
		if got := row.words(before); got != row.before {
			t.Errorf("the words for %s over routes without cases are\n%s\nwant\n%s", name, got, row.before)
		}
		if got := row.words(after); got != row.after {
			t.Errorf("the words for %s over routes with cases too are\n%s\nwant\n%s", name, got, row.after)
		}
	}
}
