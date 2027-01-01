//go:build testhooks

package routes_test

import (
	"context"
	"maps"
	"net/http"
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
	row.Method, row.Pattern, row.Versions, row.List = method, pattern, core.OnlyV2ForAPI, core.ListBoundsForTest{}
	if body != nil {
		row.Body = core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: body}
	}
	row.Scope, row.ProjectOf = core.ScopeProjectForAPI, core.ProjectPathIssueForAPI
	return row
}

func faultPosts() core.RouteRowForTest {
	ofIssue := map[string]string{"key": "issue"}
	tried := faultEntry(http.MethodPost, "/issues/{key}/made-up-notes/dry-run", faultNote{})
	tried.Kind, tried.Scope = core.KindComputationForAPI, core.ScopeNoWriteForAPI
	return core.RouteRowForTest{
		Method: http.MethodPost, Pattern: "/made-up-posts", Versions: core.OnlyV2ForAPI,
		Query: switchedQuery{},
		Body: core.RequestBodyForAPI{Kind: core.BodyKindUnionForAPI, Arms: map[string]reflect.Type{
			"note": reflect.TypeFor[faultNotePost](), "vote": reflect.TypeFor[faultVotePost](),
		}},
		By: core.CaseBy("kind"),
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
	all.Query, all.Sight = faultAgentsQuery{}, core.SightFilteredForAPI
	return core.RouteRowForTest{
		Method: http.MethodGet, Pattern: "/made-up-things", Versions: core.OnlyV2ForAPI,
		Query: faultListQuery{}, By: core.CaseBySentOr("all", "issue"),
		Cases: core.Cases{
			"all":   {Entry: all},
			"issue": {Entry: faultEntry(http.MethodGet, "/issues/{key}/made-up-list", nil), Path: map[string]string{"key": "issue"}},
		},
	}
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
	entry.Body = core.RequestBodyForAPI{Kind: core.BodyKindUnionForAPI, Arms: map[string]reflect.Type{
		"open": reflect.TypeFor[faultOpen](), "answered": reflect.TypeFor[faultAnswered](),
	}}
	return core.RouteRowForTest{
		Method: http.MethodPut, Pattern: "/made-up-state", Versions: core.OnlyV2ForAPI,
		Body: core.RequestBodyForAPI{Kind: core.BodyKindUnionForAPI, Arms: map[string]reflect.Type{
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

// A route with cases that would serve a request by no rule, by two or by another one than its
// writer meant stops the server, and the words name the case and what to state.
func TestTheServerStartsWithNoRouteWhoseCasesAreInDoubt(t *testing.T) {
	t.Parallel()
	old := func() []core.RouteRowForTest {
		row := faultPosts().Cases["note"].Entry
		row.AuthorizeBeforeRun = func(http.ResponseWriter, *http.Request) bool { return true }
		return []core.RouteRowForTest{row}
	}
	for _, fault := range []struct {
		name   string
		row    func() core.RouteRowForTest
		change func(*core.RouteRowForTest)
		beside []core.RouteRowForTest
		words  []string
	}{
		{name: "the writes as they are", row: faultPosts},
		{name: "the reads as they are", row: faultList},
		{name: "an entry equal to the row of its old address", row: faultPosts, beside: []core.RouteRowForTest{faultPosts().Cases["vote"].Entry}},
		{name: "an entry whose old address takes a list in its query", row: faultList, beside: []core.RouteRowForTest{faultList().Cases["all"].Entry}},
		{name: "an entry whose old address takes a body of several kinds", row: faultStates, beside: []core.RouteRowForTest{faultStates().Cases["state"].Entry}},
		{name: "an entry whose body has another kind than that of its old address", row: faultStates, beside: func() []core.RouteRowForTest {
			row := faultStates().Cases["state"].Entry
			row.Body.Arms["answered"] = reflect.TypeFor[faultOpen]()
			return []core.RouteRowForTest{row}
		}(), words: []string{"the entry of state", "differs from it in Body"}},
		{name: "a dry run without a case", row: faultList, change: func(row *core.RouteRowForTest) {
			*row = faultPosts()
			row.By = core.CaseBySentOr("none", "issue")
			row.Body = core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: struct {
				Issue *string `json:"issue"`
				faultNote
			}{}}
			row.Cases = core.Cases{"issue": row.Cases["note"]}
			row.DryRun = core.Cases{"none": {Entry: faultEntry(http.MethodPost, "/made-up-notes/dry-run", faultNote{})}}
			changeDry(row, "none", func(stated *core.Case) { stated.Entry.Kind = core.KindComputationForAPI })
		}},

		{name: "an entry with a weaker caller than its old address", row: faultPosts, change: func(row *core.RouteRowForTest) {
			changeCase(row, "vote", func(stated *core.Case) { stated.Entry.Caller = core.CallerRuleForTest{Kind: core.CallerPersonForTest} })
		}, beside: []core.RouteRowForTest{faultPosts().Cases["vote"].Entry}, words: []string{"the entry of vote", "differs from it in Caller"}},
		{name: "an entry without the check before its run", row: faultPosts, beside: old(), words: []string{"the entry of note", "AuthorizeBeforeRun"}},
		{name: "an entry with a wider sight than its old address", row: faultList, beside: func() []core.RouteRowForTest {
			row := faultList().Cases["all"].Entry
			row.Sight = core.SightOpenOnlyForAPI
			return []core.RouteRowForTest{row}
		}(), words: []string{"the entry of all", "differs from it in Sight"}},
		{name: "a right beside the cases", row: faultPosts, change: func(row *core.RouteRowForTest) {
			row.Caller = core.CallerRuleForTest{Kind: core.CallerPersonForTest}
		}, words: []string{"states Cases and Caller", "would hold nobody"}},
		{name: "a case of a field that its entry never gets", row: faultList, change: func(row *core.RouteRowForTest) {
			row.By = core.CaseBySentOr("all", "issue", "agent")
			changeCase(row, "issue", func(*core.Case) {})
			row.Cases["agent"] = core.Case{Entry: faultEntry(http.MethodGet, "/made-up-agents-list", nil)}
		}, words: []string{"its case agent", "the entry never gets it"}},
		{name: "a field of the choice that no case takes", row: faultPosts, change: func(row *core.RouteRowForTest) {
			row.By.Fields = append(slices.Clone(row.By.Fields), "colour")
			row.Body = core.RequestBodyForAPI{Kind: core.BodyKindUnionForAPI, Arms: map[string]reflect.Type{
				"note": reflect.TypeFor[faultNotePost](), "vote": reflect.TypeFor[struct {
					Colour string `json:"colour"`
					faultVotePost
				}](),
			}}
		}, words: []string{"its By reads colour, which no case takes"}},
		{name: "a field without its right beside one that has it", row: faultPosts, change: func(row *core.RouteRowForTest) {
			row.Method = http.MethodPatch
			row.DryRun = nil
			row.Query = nil
			for _, name := range []string{"note", "vote"} {
				changeCase(row, name, func(stated *core.Case) { stated.Entry.Method = http.MethodPatch })
			}
			changeCase(row, "note", func(stated *core.Case) {
				stated.Entry.Body.Type = struct {
					Pinned bool `json:"pinned"`
					faultNote
				}{}
				stated.Entry.Authorities = core.AnyoneChanges("text")
			})
			row.Body.Arms = maps.Clone(row.Body.Arms)
			row.Body.Arms["note"] = reflect.TypeFor[struct {
				Pinned bool `json:"pinned"`
				faultNotePost
			}]()
		}, words: []string{"PATCH /api/v2/issues/{key}/made-up-notes", "not who may change pinned"}},
		{name: "a single issue in the query of a case without a path for it", row: faultList, change: func(row *core.RouteRowForTest) {
			row.By = core.CaseChoice{}
			row.Cases = core.Cases{"all": row.Cases["all"]}
			changeCase(row, "all", func(stated *core.Case) { stated.Entry.Query = faultListQuery{} })
		}, words: []string{"reads issue from the query", "no rule refuses a hidden one"}},
		{name: "a filter by an agent without a sight for it", row: faultList, change: func(row *core.RouteRowForTest) {
			changeCase(row, "all", func(stated *core.Case) { stated.Entry.Sight = core.SightUntilPrivateForAPI })
		}, words: []string{"reads agent from the query"}},
		{name: "a filter by an agent that restricted members don't read", row: faultList, change: func(row *core.RouteRowForTest) {
			changeCase(row, "all", func(stated *core.Case) { stated.Entry.Sight = core.SightOpenOnlyForAPI })
		}},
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
			changeDry(row, "note", func(stated *core.Case) { stated.Entry.Kind = core.KindCollectionForAPI })
		}, words: []string{"the dry run of note is no computation"}},
		{name: "a dry run that reads less than its case", row: faultPosts, change: func(row *core.RouteRowForTest) {
			changeDry(row, "note", func(stated *core.Case) { stated.Entry.Body.Type = struct{}{} })
		}, words: []string{"the dry run of note does not read the member text"}},
		{name: "a dry run that no request is for", row: faultPosts, change: func(row *core.RouteRowForTest) {
			row.DryRun["poll"] = row.DryRun["note"]
			delete(row.DryRun, "note")
		}, words: []string{"its DryRun states poll"}},
		{name: "a choice that reads the session of the caller", row: faultList, change: func(row *core.RouteRowForTest) {
			row.By = core.CaseBySentOr("all", "issue", "session")
			row.Query = struct {
				Session *string `query:"session"`
				faultListQuery
			}{}
			row.Cases["session"] = core.Case{Entry: faultEntry(http.MethodGet, "/made-up-session-list", nil), Takes: []string{"session"}}
		}, words: []string{"its switch reads session"}},
		{name: "two cases with one entry", row: faultPosts, change: func(row *core.RouteRowForTest) {
			row.Cases["vote"] = core.Case{Entry: row.Cases["note"].Entry, Path: row.Cases["note"].Path}
		}, words: []string{"the case note and the case vote have the same entry"}},
		{name: "a kind without a case", row: faultPosts, change: func(row *core.RouteRowForTest) { delete(row.Cases, "vote") },
			words: []string{"it takes kind vote, which has no case"}},
	} {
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

// A route with cases may stand at or below the address of one thing, which each of its entries
// reads from the path, and states no thing of its own there.
func TestTheServerStartsWithCasesBelowTheAddressOfAThing(t *testing.T) {
	t.Parallel()
	for _, address := range []string{"/issues/{key}", "/projects/{key}", "/artifacts/{id}", "/asks/{id}", "/comments/{id}", "/messages/{id}", "/results/{id}"} {
		for _, below := range []string{"", "/made-up-votes"} {
			entry := faultEntry(http.MethodPost, address+below+"/made-up-entry", faultVote{})
			entry.ProjectOf = core.ProjectPathNoneForAPI
			row := core.RouteRowForTest{
				Method: http.MethodPost, Pattern: address + below, Versions: core.OnlyV2ForAPI,
				Body:  core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: faultVote{}},
				Cases: core.Cases{"vote": {Entry: entry}},
			}
			for _, route := range requestkit.MountRowForTest(row) {
				if faults := api.ServerCaseFaultsForTest(&api.ServerForTest{}, []core.ApiRoute{route}); len(faults) > 0 {
					t.Errorf("the server doesn't start: %s", strings.Join(faults, "; "))
				}
				if of := route.Entries[0].Route.ProjectOf; of == core.ProjectPathNoneForAPI {
					t.Errorf("the entry of %s reads no thing from its path", route.Pattern)
				}
			}
			row.ProjectOf = core.ProjectPathIssueForAPI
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
	return apptest.RegisterModules(&routing.RecordingMux{}, lifetime, core.Deps{Docs: callerDocumentService{}})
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
