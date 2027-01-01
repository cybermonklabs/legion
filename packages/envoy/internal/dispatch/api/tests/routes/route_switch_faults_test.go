//go:build testhooks

package routes_test

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/apptest/callerfixture"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type faultNote struct {
	Text string `json:"text"`
}

type faultVote struct {
	Weight int `json:"weight"`
}

type faultNotePost struct {
	Kind  string `json:"kind" enum:"note"`
	Issue string `json:"issue"`
	faultNote
}

type faultVotePost struct {
	Kind  string `json:"kind" enum:"vote"`
	Issue string `json:"issue"`
	faultVote
}

func faultEntry(method, pattern string, body any) core.RouteRowForTest {
	row := testserver.MadeUpRow()
	row.Method, row.Pattern, row.Versions, row.List = method, pattern, routing.OnlyV2, routing.ListBounds{}
	if body != nil {
		row.Body = routing.RequestBody{Kind: routing.BodyJSON, Type: body}
	}
	row.Scope, row.ProjectOf = routing.ScopeProject, routing.ProjectPathIssue
	return row
}

func faultPosts() core.RouteRowForTest {
	ofIssue := map[string]string{"key": "issue"}
	tried := faultEntry(http.MethodPost, "/issues/{key}/made-up-notes/dry-run", faultNote{})
	tried.Kind, tried.Scope = routing.KindComputation, routing.ScopeNoWrite
	return core.RouteRowForTest{
		Method: http.MethodPost, Pattern: "/made-up-posts", Versions: routing.OnlyV2,
		Query: switchedQuery{}, Shape: testserver.MadeUpRow().Shape,
		Body: routing.RequestBody{Kind: routing.BodyKindUnion, Arms: map[string]reflect.Type{
			"note": reflect.TypeFor[faultNotePost](), "vote": reflect.TypeFor[faultVotePost](),
		}},
		By: core.CaseChoice{Value: "kind"},
		Cases: core.Cases{
			"note": {Entry: faultEntry(http.MethodPost, "/issues/{key}/made-up-notes", faultNote{}), Path: ofIssue},
			"vote": {Entry: faultEntry(http.MethodPost, "/issues/{key}/made-up-votes", faultVote{}), Path: ofIssue},
		},
		DryRun: core.Cases{"note": {Entry: tried, Path: ofIssue}},
	}
}

type faultListQuery struct {
	Issue *string  `query:"issue"`
	Agent *string  `query:"agent"`
	IDs   []string `query:"ids"`
}

type faultAgentsQuery struct {
	Agent *string  `query:"agent"`
	IDs   []string `query:"ids"`
}

func faultList() core.RouteRowForTest {
	all := faultEntry(http.MethodGet, "/made-up-list", nil)
	all.Query, all.Sight = faultAgentsQuery{}, routing.SightFiltered
	return core.RouteRowForTest{
		Method: http.MethodGet, Pattern: "/made-up-things", Versions: routing.OnlyV2,
		Query: faultListQuery{}, Shape: testserver.MadeUpRow().Shape, By: core.CaseChoice{Sent: []string{"issue"}, None: "all"},
		Cases: core.Cases{
			"all":   {Entry: all},
			"issue": {Entry: faultEntry(http.MethodGet, "/issues/{key}/made-up-list", nil), Path: map[string]string{"key": "issue"}},
		},
	}
}

type faultPageQuery struct {
	core.PageQueryForTest
	PageToken *string `query:"page_token"`
}

type faultPagedListQuery struct {
	faultPageQuery
	Issue *string `query:"issue"`
}

func faultPagedList() core.RouteRowForTest {
	row := faultList()
	row.Query, row.List = faultPagedListQuery{}, testserver.MadeUpRow().List
	for name := range row.Cases {
		changeCase(&row, name, func(stated *core.Case) {
			stated.Entry.Query, stated.Entry.List = faultPageQuery{}, row.List
			stated.Entry.Orders = []keyset.Order{{Name: "of_" + name, Columns: []keyset.Column{{SQL: "made.id", Type: keyset.Text}}}}
			stated.Entry.OwnPage = func(query url.Values) bool { return query.Has("offset") }
		})
	}
	return row
}

type faultOpen struct {
	State string `json:"state" enum:"open"`
}

type faultAnswered struct {
	State string `json:"state" enum:"answered"`
	Text  string `json:"text"`
}

func faultStates() core.RouteRowForTest {
	entry := faultEntry(http.MethodPut, "/issues/{key}/made-up-state", nil)
	entry.Body = routing.RequestBody{Kind: routing.BodyStateUnion, Arms: map[string]reflect.Type{
		"open": reflect.TypeFor[faultOpen](), "answered": reflect.TypeFor[faultAnswered](),
	}}
	return core.RouteRowForTest{
		Method: http.MethodPut, Pattern: "/made-up-state", Versions: routing.OnlyV2,
		Shape: testserver.MadeUpRow().Shape,
		Body: routing.RequestBody{Kind: routing.BodyStateUnion, Arms: map[string]reflect.Type{
			"open": reflect.TypeFor[struct {
				Issue string `json:"issue"`
				faultOpen
			}](),
			"answered": reflect.TypeFor[struct {
				Issue string `json:"issue"`
				faultAnswered
			}](),
		}},
		Cases: core.Cases{"state": {Entry: entry, Path: map[string]string{"key": "issue"}}},
	}
}

func changeCase(row *core.RouteRowForTest, name string, change func(*core.Case)) {
	stated := row.Cases[name]
	change(&stated)
	row.Cases[name] = stated
}

func faultLone() core.RouteRowForTest {
	row := faultPosts()
	row.Body = routing.RequestBody{Kind: routing.BodyJSON, Type: struct {
		Issue string `json:"issue"`
		faultNote
	}{}}
	row.By, row.Query, row.DryRun = core.CaseChoice{}, nil, nil
	row.Cases = core.Cases{"note": row.Cases["note"]}
	return row
}

type caseFault struct {
	name   string
	row    func() core.RouteRowForTest
	change func(*core.RouteRowForTest)
	beside []core.RouteRowForTest
	words  []string
}

func requireCaseFaults(t *testing.T, stated []caseFault) {
	t.Helper()
	for _, fault := range stated {
		row := fault.row()
		if fault.change != nil {
			fault.change(&row)
		}
		var routes []core.ApiRoute
		for _, mounted := range append(slices.Clone(fault.beside), row) {
			routes = append(routes, requestkit.MountRowForTest(mounted)...)
		}
		faults := api.ServerCaseFaultsForTest(&api.ServerForTest{}, routes)
		switch {
		case len(fault.words) == 0 && len(faults) > 0:
			t.Errorf("%s: the server doesn't start: %s", fault.name, strings.Join(faults, "; "))
		case len(fault.words) > 0 && !slices.ContainsFunc(faults, func(said string) bool {
			return !slices.ContainsFunc(fault.words, func(word string) bool { return !strings.Contains(said, word) })
		}):
			t.Errorf("%s: no fault says %q: %q", fault.name, fault.words, faults)
		}
	}
}

// A route with cases that would serve a request by no rule, by two or by another one than its
// writer meant stops the server, and the words name the case and what to state.
func TestTheServerStartsWithNoRouteWhoseCasesAreInDoubt(t *testing.T) {
	t.Parallel()
	old := func() []core.RouteRowForTest {
		row := faultPosts().Cases["note"].Entry
		row.AuthorizeBeforeRun = func(http.ResponseWriter, *http.Request) bool { return true }
		return []core.RouteRowForTest{row}
	}
	requireCaseFaults(t, []caseFault{
		{name: "the writes as they are", row: faultPosts},
		{name: "the reads as they are", row: faultList},
		{name: "a list paged in another order for each case", row: faultPagedList},
		{name: "an entry equal to the row of its old address", row: faultPosts, beside: []core.RouteRowForTest{faultPosts().Cases["vote"].Entry}},
		{name: "an entry whose old address takes a list in its query", row: faultList, beside: []core.RouteRowForTest{faultList().Cases["all"].Entry}},
		{name: "an entry whose old address takes a body of several kinds", row: faultStates, beside: []core.RouteRowForTest{faultStates().Cases["state"].Entry}},
		{name: "an entry whose body has another kind than that of its old address", row: faultStates, beside: func() []core.RouteRowForTest {
			row := faultStates().Cases["state"].Entry
			row.Body.Arms["answered"] = reflect.TypeFor[faultOpen]()
			return []core.RouteRowForTest{row}
		}(), words: []string{"the entry of state", "differs from it in Body"}},
		{name: "a route that leaves its request undecoded", row: faultPosts, change: func(row *core.RouteRowForTest) { row.Undecoded = true }, words: []string{"it states Cases and Undecoded"}},
		{name: "a dry run without a case", row: faultList, change: func(row *core.RouteRowForTest) {
			*row = faultPosts()
			row.By = core.CaseChoice{Sent: []string{"issue"}, None: "none"}
			row.Body = routing.RequestBody{Kind: routing.BodyJSON, Type: struct {
				Issue *string `json:"issue"`
				faultNote
			}{}}
			row.Cases = core.Cases{"issue": row.Cases["note"]}
			row.DryRun = core.Cases{"none": {Entry: faultEntry(http.MethodPost, "/made-up-notes/dry-run", faultNote{})}}
			changeDry(row, "none", func(stated *core.Case) { stated.Entry.Kind = routing.KindComputation })
		}},

		{name: "an entry with a weaker caller than its old address", row: faultPosts, change: func(row *core.RouteRowForTest) {
			changeCase(row, "vote", func(stated *core.Case) { stated.Entry.Caller = routing.Caller{Kind: routing.CallerPerson} })
		}, beside: []core.RouteRowForTest{faultPosts().Cases["vote"].Entry}, words: []string{"the entry of vote", "differs from it in Caller"}},
		{name: "an entry without the check before its run", row: faultPosts, beside: old(), words: []string{"the entry of note", "AuthorizeBeforeRun"}},
		{name: "an entry with a wider sight than its old address", row: faultList, beside: func() []core.RouteRowForTest {
			row := faultList().Cases["all"].Entry
			row.Sight = routing.SightOpenOnly
			return []core.RouteRowForTest{row}
		}(), words: []string{"the entry of all", "differs from it in Sight"}},
		{name: "a right beside the cases", row: faultPosts, change: func(row *core.RouteRowForTest) {
			row.Caller = routing.Caller{Kind: routing.CallerPerson}
		}, words: []string{"states Cases and Caller", "would hold nobody"}},
		{name: "a case of a field that its entry never gets", row: faultList, change: func(row *core.RouteRowForTest) {
			row.By = core.CaseChoice{Sent: []string{"issue", "agent"}, None: "all"}
			row.Cases["agent"] = core.Case{Entry: faultEntry(http.MethodGet, "/made-up-agents-list", nil)}
		}, words: []string{"its case agent", "the entry of agent never gets it"}},
		{name: "a field of the choice that no case takes", row: faultPosts, change: func(row *core.RouteRowForTest) {
			row.By = picks([]string{"kind", "colour"}, "note", "vote")
			row.Body = routing.RequestBody{Kind: routing.BodyKindUnion, Arms: map[string]reflect.Type{
				"note": reflect.TypeFor[faultNotePost](), "vote": reflect.TypeFor[struct {
					Colour string `json:"colour"`
					faultVotePost
				}](),
			}}
		}, words: []string{"its By reads colour, which no case takes"}},
		{name: "a single issue in the query of a case without a path for it", row: faultList, change: func(row *core.RouteRowForTest) {
			row.By = core.CaseChoice{}
			row.Cases = core.Cases{"all": row.Cases["all"]}
			changeCase(row, "all", func(stated *core.Case) { stated.Entry.Query = faultListQuery{} })
		}, words: []string{"reads issue from the query", "no rule refuses a hidden one"}},
		{name: "a filter by an agent without a sight for it", row: faultList, change: func(row *core.RouteRowForTest) {
			changeCase(row, "all", func(stated *core.Case) { stated.Entry.Sight = routing.SightUntilPrivate })
		}, words: []string{"reads agent from the query"}},
		{name: "a filter by an agent that restricted members don't read", row: faultList, change: func(row *core.RouteRowForTest) {
			changeCase(row, "all", func(stated *core.Case) { stated.Entry.Sight = routing.SightOpenOnly })
		}},
		{name: "a filter by the person asked without a sight for it", row: faultList, change: func(row *core.RouteRowForTest) {
			row.Query = struct {
				AskedOf string `query:"asked_of"`
				faultListQuery
			}{}
			changeCase(row, "all", func(stated *core.Case) {
				stated.Entry.Query, stated.Entry.Sight = struct {
					AskedOf string `query:"asked_of"`
				}{}, routing.SightUntilPrivate
			})
		}, words: []string{"the entry of all reads asked_of from the query"}},
		{name: "ids in the query without a sight for them", row: faultList, change: func(row *core.RouteRowForTest) {
			changeCase(row, "all", func(stated *core.Case) {
				stated.Entry.Query, stated.Entry.Sight = struct {
					IDs []string `query:"ids"`
				}{}, routing.SightUntilPrivate
			})
		}, words: []string{"the entry of all reads ids from the query"}},
		{name: "ids and an agent that narrow what the path of the entry names", row: faultList, change: func(row *core.RouteRowForTest) {
			changeCase(row, "issue", func(stated *core.Case) {
				stated.Entry.Query, stated.Entry.Sight = faultAgentsQuery{}, routing.SightPath
			})
		}},
		{name: "a route at the old address too", row: faultPosts, change: func(row *core.RouteRowForTest) { row.Versions = 0 },
			words: []string{"it states Cases and is served at /api/v1"}},
		{name: "an entry that only Dispatch's own programs reach", row: faultPosts, change: func(row *core.RouteRowForTest) {
			changeCase(row, "vote", func(stated *core.Case) { stated.Entry.Versions = routing.OnlyInternal })
		}, words: []string{"the case vote: its entry POST /issues/{key}/made-up-votes is served under /api/internal alone"}},
		{name: "a route for a method that no check of an entry knows", row: faultPosts, change: func(row *core.RouteRowForTest) {
			row.Method = http.MethodHead
		}, words: []string{"its method is HEAD, and a route with cases is a GET, POST, PUT, PATCH or DELETE"}},
		{name: "an issue in the body of a case without a path for it", row: faultPosts, change: func(row *core.RouteRowForTest) {
			row.DryRun = nil
			row.Query = nil
			changeCase(row, "vote", func(stated *core.Case) {
				stated.Entry.Pattern, stated.Path = "/made-up-votes", nil
				stated.Entry.Body.Type = struct {
					Issue string `json:"issue"`
					faultVote
				}{}
			})
		}, words: []string{"the entry of vote reads issue from the body"}},
		{name: "a dry run that writes", row: faultPosts, change: func(row *core.RouteRowForTest) {
			changeDry(row, "note", func(stated *core.Case) { stated.Entry.Kind = routing.KindCollection })
		}, words: []string{"the dry run of note is no computation"}},
		{name: "a dry run that reads less than its case", row: faultPosts, change: func(row *core.RouteRowForTest) {
			changeDry(row, "note", func(stated *core.Case) { stated.Entry.Body.Type = struct{}{} })
		}, words: []string{"the dry run of note does not read the member text"}},
		{name: "a dry run that no request is for", row: faultPosts, change: func(row *core.RouteRowForTest) {
			row.DryRun["poll"] = row.DryRun["note"]
			delete(row.DryRun, "note")
		}, words: []string{"no request is for its case poll"}},
		{name: "a choice that reads the session of the caller", row: faultPosts, change: func(row *core.RouteRowForTest) {
			row.By = picks([]string{"kind", "session"}, "note", "vote")
			row.Body = routing.RequestBody{Kind: routing.BodyKindUnion, Arms: map[string]reflect.Type{
				"note": reflect.TypeFor[faultNotePost](), "vote": reflect.TypeFor[struct {
					Session string `json:"session"`
					faultVotePost
				}](),
			}}
		}, words: []string{"its switch reads session"}},
		{name: "two cases with one entry", row: faultPosts, change: func(row *core.RouteRowForTest) {
			row.Cases["vote"] = core.Case{Entry: row.Cases["note"].Entry, Path: row.Cases["note"].Path}
		}, words: []string{"the case note and the case vote have the same entry"}},
		{name: "a kind without a case", row: faultPosts, change: func(row *core.RouteRowForTest) { delete(row.Cases, "vote") },
			words: []string{"it takes kind vote, which has no case"}},
	})
}

// A route with cases may stand at or below the address of one thing, which each of its entries
// reads from the path, and states no thing of its own there.
func TestTheServerStartsWithCasesBelowTheAddressOfAThing(t *testing.T) {
	t.Parallel()
	for _, address := range []string{"/issues/{key}", "/projects/{key}", "/artifacts/{id}", "/asks/{id}", "/comments/{id}", "/messages/{id}", "/results/{id}"} {
		for _, below := range []string{"", "/made-up-votes"} {
			entry := faultEntry(http.MethodPost, address+below+"/made-up-entry", faultVote{})
			entry.ProjectOf = routing.ProjectPathNone
			row := core.RouteRowForTest{
				Method: http.MethodPost, Pattern: address + below, Versions: routing.OnlyV2,
				Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: faultVote{}},
				Shape: entry.Shape, Cases: core.Cases{"vote": {Entry: entry}},
			}
			for _, route := range requestkit.MountRowForTest(row) {
				if faults := api.ServerCaseFaultsForTest(&api.ServerForTest{}, []core.ApiRoute{route}); len(faults) > 0 {
					t.Errorf("the server doesn't start: %s", strings.Join(faults, "; "))
				}
				if of := route.Entries[0].Route.ProjectOf; of == routing.ProjectPathNone {
					t.Errorf("the entry of %s reads no thing from its path", route.Pattern)
				}
			}
			row.ProjectOf = routing.ProjectPathIssue
			if faults := api.ServerCaseFaultsForTest(&api.ServerForTest{}, requestkit.MountRowForTest(row)); !strings.Contains(strings.Join(faults, "; "), "states Cases and ProjectOf") {
				t.Errorf("%s states ProjectOf beside its cases, and the server starts: %q", row.Pattern, faults)
			}
		}
	}
}

func changeDry(row *core.RouteRowForTest, name string, change func(*core.Case)) {
	stated := row.DryRun[name]
	change(&stated)
	row.DryRun[name] = stated
}

func composedServer(t *testing.T) *api.ServerForTest {
	t.Helper()
	lifetime, end := context.WithCancel(context.Background())
	t.Cleanup(end)
	return apptest.RegisterModules(&routing.RecordingMux{}, lifetime, core.Deps{Docs: callerfixture.CallerDocumentService{}})
}

// A route with cases made of rows that the server serves, whose old addresses stay, starts.
func TestTheServerStartsWithARouteMadeOfServedRows(t *testing.T) {
	t.Parallel()
	served := composedServer(t)
	routes := append(slices.Clone(testserver.ServedRoutes(served)), requestkit.MountRowForTest(switchedResultsRow(t, served))...)
	if faults := api.ServerCaseFaultsForTest(served, routes); len(faults) > 0 {
		t.Errorf("the server doesn't start: %s", strings.Join(faults, "; "))
	}
}

// The composition of the modules takes a route with cases, and the index that the command prints
// names it.
func TestTheCompositionTakesARouteWithCases(t *testing.T) {
	t.Parallel()
	route := core.Route{ModuleForAPI: "scratch", Route: requestkit.MountRowForTest(switchedResultsRow(t, composedServer(t)))[0]}
	server := apptest.New(t, apptest.WithoutTestHooks(), apptest.WithModule(app.Module{
		Name: "scratch", Bindings: func(core.Deps) []core.Route { return []core.Route{route} },
	}))
	composed := make([]core.Route, len(server.Composed))
	for index, held := range server.Composed {
		composed[index] = held.Route
	}
	var index strings.Builder
	if err := api.WriteRouteIndexOf(&index, 2, composed); err != nil || !strings.Contains(index.String(), route.Pattern()) {
		t.Errorf("the index of the API does not name %s: %v", route.Pattern(), err)
	}
}

// The start holds the grants of each case to the rules for the limited tokens, as it holds those of
// a route. The address of a case states none, so a start that judged the addresses alone would take
// any grant.
func TestTheServerStartsWithNoCaseThatGrantsALimitedTokenTooMuch(t *testing.T) {
	t.Parallel()
	for _, stated := range []struct {
		name, said string
		change     func(entry *core.RouteRowForTest)
	}{
		{name: "no grant", change: func(*core.RouteRowForTest) {}},
		{name: "states of an approve-only token without the grant",
			said:   "POST /api/v2/issues/{key}/made-up-notes limits what an approve-only token may do there and does not state ApproveOnly",
			change: func(entry *core.RouteRowForTest) { entry.ApproveStates = []string{"open"} }},
		{name: "a state of a delegation-only token without the operation",
			said:   "POST /api/v2/issues/{key}/made-up-notes names no text answer operation",
			change: func(entry *core.RouteRowForTest) { entry.DelegationState = "open" }},
	} {
		t.Run(stated.name, func(t *testing.T) {
			t.Parallel()
			row := faultPosts()
			changeCase(&row, "note", func(held *core.Case) { stated.change(&held.Entry) })
			registries := testserver.RegistriesWithRows(func(*core.Server) core.RouteRow { return row })
			var said string
			func() {
				defer func() {
					if refused := recover(); refused != nil {
						said = fmt.Sprint(refused)
					}
				}()
				api.RegistryRoutesForTest(core.Deps{}, registries, core.ModuleAPI)
			}()
			if stated.said == "" && said != "" || !strings.Contains(said, stated.said) {
				t.Errorf("the start said %q, want %q", said, stated.said)
			}
		})
	}
}
