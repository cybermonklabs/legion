//go:build testhooks

package routes_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type walkOfACase struct {
	testing.TB
	said string
}

func (*walkOfACase) Helper() {}

func (walk *walkOfACase) Fatal(args ...any) { walk.said = fmt.Sprint(args...) }

type madeUpListQuery struct {
	IDs   []string `query:"ids,comma"`
	Issue *string  `query:"issue"`
}

func madeUpList(by core.CaseChoice) core.ApiRouteForTest {
	return requestkit.MountRowForTest(core.RouteRowForTest{
		Method: http.MethodGet, Pattern: "/_test/made-up-lists", Versions: core.OnlyV2ForAPI, Query: madeUpListQuery{}, By: by,
		Cases: core.Cases{
			"ids": {Entry: core.RouteRowForTest{Method: http.MethodGet, Pattern: "/_test/made-up-lists/batch", Versions: core.OnlyV2ForAPI,
				Query: struct {
					IDs []string `query:"ids,comma"`
				}{}}},
			"issue": {Path: map[string]string{"key": "issue"},
				Entry: core.RouteRowForTest{Method: http.MethodGet, Pattern: "/_test/issues/{key}/made-up-lists", Versions: core.OnlyV2ForAPI}},
		},
	})[0]
}

// A walk over the cases of an address asks each of them by name. A request whose words choose another
// case, or none, fails the walk, also where a function of the route's own reads the words.
func TestAWalksRequestReachesTheCaseThatTheWalkNames(t *testing.T) {
	t.Parallel()
	const address = "/api/v2/_test/made-up-lists"
	owners := []string{"ids", "issue"}
	pick := func(_ *http.Request, sent *core.CaseFields, _ func() (model.Viewer, error)) (string, error) {
		for _, owner := range owners {
			if sent.Has(owner) {
				return owner, nil
			}
		}
		return "", core.RefuseNoCase(sent, owners)
	}
	words := core.CaseChoice{Fields: owners, Names: owners, Pick: pick}
	lookUp := core.CaseChoice{Fields: owners, Names: owners, Pick: func(r *http.Request, sent *core.CaseFields, viewer func() (model.Viewer, error)) (string, error) {
		if _, err := viewer(); err != nil {
			return "", err
		}
		return pick(r, sent, viewer)
	}}
	finds := core.CaseChoice{Fields: owners, Names: owners, Finds: []string{"key"}, Pick: func(*http.Request, *core.CaseFields, func() (model.Viewer, error)) (string, error) {
		t.Error("the walk made a look-up that the row states in Finds")
		return "", nil
	}}
	for _, row := range []struct {
		name   string
		by     core.CaseChoice
		query  string
		opens  string
		closes string
	}{
		{name: "words that choose the case", by: words, query: "?issue=TEST-1"},
		{name: "words that choose none", by: words, opens: "GET " + address + " reaches no case of " + address + " (", closes: "), and the walk asks for issue"},
		{name: "words that choose another", by: words, query: "?ids=7",
			opens: "GET " + address + "?ids=7 is for the case \"ids\" of " + address, closes: ", and the walk asks for issue"},
		{name: "a parameter that chooses another", by: core.CaseChoice{Sent: owners}, query: "?ids=7",
			opens: "GET " + address + "?ids=7 is for the case \"ids\" of " + address, closes: ", and the walk asks for issue"},
		{name: "a look-up by what the caller sees", by: lookUp},
		{name: "a look-up of a value of the path", by: finds},
	} {
		t.Run(row.name, func(t *testing.T) {
			served := madeUpList(row.by)
			at := slices.IndexFunc(served.Entries, func(entry core.CaseEntry) bool { return entry.Name == "issue" })
			walk := &walkOfACase{TB: t}
			testserver.RequireCase(walk, served, served.Entries[at], testserver.Asked{Method: http.MethodGet, Target: address + row.query})
			if row.opens == "" && walk.said != "" || !strings.HasPrefix(walk.said, row.opens) || !strings.HasSuffix(walk.said, row.closes) {
				t.Errorf("the walk says %q, want it to open %q and to close %q", walk.said, row.opens, row.closes)
			}
		})
	}
}

// The address of an entry names no id where its own parameter does. A walk that asks for the entry
// with no query then names an id that nothing has, since without one the request is for no case.
func TestAWalkNamesAnIDForTheCaseThatAParameterChooses(t *testing.T) {
	t.Parallel()
	owners := []string{"ids", "issue"}
	for name, by := range map[string]core.CaseChoice{
		"the parameter that is sent": {Sent: owners},
		"a function of the route's own": {Fields: owners, Names: owners, Pick: func(_ *http.Request, sent *core.CaseFields, _ func() (model.Viewer, error)) (string, error) {
			for _, owner := range owners {
				if sent.Has(owner) {
					return owner, nil
				}
			}
			return "", core.RefuseNoCase(sent, owners)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			table := []core.ApiRouteForTest{madeUpList(by)}
			at := slices.IndexFunc(table[0].Entries, func(entry core.CaseEntry) bool { return entry.Name == "ids" })
			for query, want := range map[string]string{"": "?ids=" + apitest.RouteProbePath("{id}"), "?ids=7": "?ids=7"} {
				asked := testserver.AtPublicAddress(t, table, table[0].Entries[at].Route, "/api/v2/_test/made-up-lists/batch"+query, nil)
				if asked.Target != "/api/v2/_test/made-up-lists"+want {
					t.Errorf("the request for the entry with the query %q goes to %s, want the query %q", query, asked.Target, want)
				}
			}
		})
	}
}
