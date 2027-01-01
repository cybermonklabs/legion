//go:build testhooks

package routes_test

import (
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	apiusecases "github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type faultUpload struct {
	Name *string `json:"name"`
}

type faultTarget struct {
	Issue   *string `query:"issue"`
	Project *string `query:"project"`
}

func faultUploads() core.RouteRowForTest {
	row := core.RouteRowForTest{
		Method: http.MethodPost, Pattern: "/made-up-files", Versions: core.OnlyV2ForAPI,
		Query: faultTarget{}, Shape: testserver.MadeUpRow().Shape, By: core.CaseChoice{Sent: []string{"issue", "project"}},
		Body:  core.RequestBodyForAPI{Kind: core.BodyUploadForAPI, Type: faultUpload{}},
		Cases: core.Cases{},
	}
	for name, pattern := range map[string]string{"issue": "/issues/{key}/made-up-files", "project": "/projects/{key}/made-up-files"} {
		entry := faultEntry(http.MethodPost, pattern, nil)
		entry.Body, entry.ProjectOf = row.Body, core.ProjectPathNoneForAPI
		row.Cases[name] = core.Case{Entry: entry, Path: map[string]string{"key": name}}
	}
	return row
}

func picks(fields []string, names ...string) core.CaseChoice {
	return core.CaseChoice{Fields: fields, Names: names,
		Pick: func(*http.Request, *core.CaseFields, func() (model.Viewer, error)) (string, error) {
			return names[0], nil
		}}
}

func readsWords(fields []string, names ...string) core.CaseChoice {
	return core.CaseChoice{Fields: fields, Names: names, Words: func(*core.CaseFields) (string, error) { return names[0], nil }}
}

func ofEntry(name string, change func(*core.RouteRow)) func(*core.RouteRowForTest) {
	return func(row *core.RouteRowForTest) {
		changeCase(row, name, func(stated *core.Case) { change(&stated.Entry) })
	}
}

// The route answers for each of its entries: what it states of a request is what the chosen entry
// reads, and a field that only one of the two knows stops the server.
func TestTheServerStartsWithNoRouteWhoseEntriesReadAnotherRequest(t *testing.T) {
	t.Parallel()
	arm := func(name string, typ reflect.Type) func(*core.RouteRowForTest) {
		return func(row *core.RouteRowForTest) { row.Body.Arms[name] = typ }
	}
	type colouredVote struct {
		Colour string `json:"colour"`
		faultVote
	}
	type colouredVotePost struct {
		Colour string `json:"colour"`
		faultVotePost
	}
	requireCaseFaults(t, []caseFault{
		{name: "the uploads as they are", row: faultUploads},

		{name: "a choice without cases", row: faultPosts, change: func(row *core.RouteRowForTest) { row.Cases, row.DryRun = nil, nil },
			words: []string{"it states By or DryRun, and no Cases"}},
		{name: "two cases and no choice", row: faultPosts, change: func(row *core.RouteRowForTest) { row.By = core.CaseChoice{} },
			words: []string{"it states no By, and 2 cases to choose from: note, vote"}},
		{name: "a choice by a field that lists no values", row: faultPosts, change: func(row *core.RouteRowForTest) { row.By = core.CaseChoice{Value: "issue"} },
			words: []string{"its By reads the case from issue, whose field states no enum"}},
		{name: "a choice that names one field twice", row: faultUploads, change: func(row *core.RouteRowForTest) {
			row.By = core.CaseChoice{Sent: []string{"issue", "project", "issue"}}
		}, words: []string{"its By states issue twice in Sent"}},
		{name: "a choice by a value and by what is sent", row: faultPosts, change: func(row *core.RouteRowForTest) { row.By = core.CaseChoice{Value: "kind", Sent: []string{"issue"}} },
			words: []string{"its By states both Value and Sent"}},
		{name: "a pick that never reads the value beside it", row: faultPosts, change: func(row *core.RouteRowForTest) {
			row.By = picks([]string{"kind"}, "note", "vote")
			row.By.Value = "kind"
		}, words: []string{"its By states a Pick or Words of its own beside Value or Sent"}},
		{name: "fields that no pick reads", row: faultPosts, change: func(row *core.RouteRowForTest) { row.By = core.CaseChoice{Value: "kind", Fields: []string{"colour"}} },
			words: []string{"its By states Fields, Names or Finds, and no Pick"}},
		{name: "a choice that looks up and reads words alone", row: faultList, change: func(row *core.RouteRowForTest) {
			row.By = picks([]string{"issue"}, "all", "issue")
			row.By.Words = readsWords([]string{"issue"}, "all", "issue").Words
		}, words: []string{"its By states both Pick and Words"}},
		{name: "a choice by words alone that finds a value", row: faultList, change: func(row *core.RouteRowForTest) {
			row.By = readsWords([]string{"issue"}, "all", "issue")
			row.By.Finds = []string{"issue"}
		}, words: []string{"its By states Finds beside Words"}},
		{name: "a case for a request that sends nothing, and no field to send", row: faultPosts, change: func(row *core.RouteRowForTest) { row.By = core.CaseChoice{Value: "kind", None: "note"} },
			words: []string{"its By states None without Sent"}},
		{name: "a case that no value names", row: faultPosts, change: func(row *core.RouteRowForTest) {
			row.Cases["poll"] = core.Case{Entry: faultEntry(http.MethodPost, "/issues/{key}/made-up-polls", faultNote{}), Path: map[string]string{"key": "issue"}}
		}, words: []string{"no request is for its case poll"}},
		{name: "a try alone that the choice never answers", row: faultPosts, change: func(row *core.RouteRowForTest) {
			row.By = picks([]string{"kind"}, "note", "vote")
			row.DryRun["poll"] = row.DryRun["note"]
			delete(row.DryRun, "note")
		}, words: []string{"no request is for its case poll"}},
		{name: "a try alone for a field that it never gets", row: faultPosts, change: func(row *core.RouteRowForTest) {
			row.By = core.CaseChoice{Sent: []string{"issue", "project"}}
			row.Body = core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: struct {
				Issue   *string `json:"issue"`
				Project *string `json:"project"`
				faultNote
			}{}}
			row.Cases, row.DryRun = core.Cases{"issue": row.Cases["note"]}, core.Cases{"project": row.DryRun["note"]}
			changeDry(row, "project", func(stated *core.Case) { stated.Entry.Pattern, stated.Path = "/made-up-notes/dry-run", nil })
		}, words: []string{"its case project is for a request that sends that field", "the dry run of project never gets it"}},
		{name: "a try for a field that its write gets and it never gets", row: faultPosts, change: func(row *core.RouteRowForTest) {
			row.By = core.CaseChoice{Sent: []string{"project"}}
			row.Body = core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: struct {
				Project *string `json:"project"`
				faultNote
			}{}}
			row.Cases, row.DryRun = core.Cases{"project": row.Cases["note"]}, core.Cases{"project": row.DryRun["note"]}
			changeCase(row, "project", func(stated *core.Case) { stated.Path = map[string]string{"key": "project"} })
			changeDry(row, "project", func(stated *core.Case) { stated.Entry.Pattern, stated.Path = "/made-up-notes/dry-run", nil })
		}, words: []string{"its case project is for a request that sends that field", "the dry run of project never gets it"}},
		{name: "a body that only the entry may leave out", row: faultLone, change: ofEntry("note", func(entry *core.RouteRow) { entry.Body.Optional = true }),
			words: []string{"Body.Optional"}},
		{name: "a look-up between a past and a present answer", row: faultList, change: func(row *core.RouteRowForTest) {
			row.By = picks([]string{"issue"}, "all", "issue")
			changeCase(row, "issue", func(stated *core.Case) { stated.Entry.Read.AsOf = core.AsOfAnswersForAPI })
		}, words: []string{"its By looks a thing up", "the entry of issue answers at a past time and the entry of all does not"}},
		{name: "a choice by words alone between a past and a present answer", row: faultList, change: func(row *core.RouteRowForTest) {
			row.By = readsWords([]string{"issue"}, "all", "issue")
			changeCase(row, "issue", func(stated *core.Case) { stated.Entry.Read.AsOf = core.AsOfAnswersForAPI })
		}},

		{name: "a query that no decoder reads", row: faultList, change: func(row *core.RouteRowForTest) {
			row.Query = struct {
				faultListQuery
				Since func() `query:"since"`
			}{}
		}, words: []string{"its Query:"}},
		{name: "a route without a shape", row: faultPosts, change: func(row *core.RouteRowForTest) { row.Shape = core.RouteShape{} },
			words: []string{"no shape"}},
		{name: "a limit of the body beside the cases", row: faultPosts, change: func(row *core.RouteRowForTest) {
			row.BodyLimit = core.BodyLimitOf(300, core.ErrJSONTooLarge)
		}, words: []string{"it states Cases and BodyLimit"}},
		{name: "an entry with bounds of a list that the route has not", row: faultList, change: ofEntry("all", func(entry *core.RouteRow) { entry.List = testserver.MadeUpRow().List }),
			words: []string{"the case all: its entry and the route differ in List"}},
		{name: "an entry whose answers have no ETag", row: faultList, change: ofEntry("all", func(entry *core.RouteRow) { entry.Shape.NoETag = "its answer changes with each read" }),
			words: []string{"the case all: its entry and the route differ in Shape.NoETag"}},
		{name: "a route without an ETag whose entries all have one", row: faultList, change: func(row *core.RouteRowForTest) { row.Shape.NoETag = "its answer changes with each read" },
			words: []string{"it states Shape.NoETag, and no entry of it does"}},
		{name: "an entry that takes no session", row: faultList, change: ofEntry("all", func(entry *core.RouteRow) { entry.NoSession = true }),
			words: []string{"the case all: its entry and the route differ in NoSession"}},

		{name: "an entry without a method", row: faultPosts, change: ofEntry("vote", func(entry *core.RouteRow) { entry.Method = "" }),
			words: []string{"the case vote: its entry has no name"}},
		{name: "an entry without a pattern", row: faultPosts, change: ofEntry("vote", func(entry *core.RouteRow) { entry.Pattern = "" }),
			words: []string{"the case vote: its entry has no name"}},
		{name: "an entry with cases of its own", row: faultPosts, change: ofEntry("vote", func(entry *core.RouteRow) { entry.Cases = faultPosts().Cases }),
			words: []string{"its entry states Cases of its own"}},
		{name: "a read behind a write", row: faultPosts, change: ofEntry("vote", func(entry *core.RouteRow) { entry.Method, entry.Body = http.MethodGet, core.RequestBodyForAPI{} }),
			words: []string{"are not both reads or both writes"}},
		{name: "a write behind a read", row: faultList, change: ofEntry("issue", func(entry *core.RouteRow) { entry.Method = http.MethodPost }),
			words: []string{"are not both reads or both writes"}},
		{name: "a path value that the entry has no place for", row: faultPosts, change: func(row *core.RouteRowForTest) {
			changeCase(row, "vote", func(stated *core.Case) { stated.Path = map[string]string{"key": "issue", "id": "issue"} })
		}, words: []string{"its Path states {id}"}},
		{name: "a path value that no field gives", row: faultPosts, change: func(row *core.RouteRowForTest) {
			changeCase(row, "vote", func(stated *core.Case) { stated.Path = nil })
		}, words: []string{"its entry reads {key}, and neither its Path nor the route's own pattern gives it a value"}},
		{name: "a field taken that the choice does not read", row: faultPosts, change: func(row *core.RouteRowForTest) {
			changeCase(row, "vote", func(stated *core.Case) { stated.Takes = []string{"colour"} })
		}, words: []string{"its Takes states colour"}},
		{name: "a case and its own try with one entry", row: faultPosts, change: func(row *core.RouteRowForTest) {
			changeCase(row, "note", func(stated *core.Case) { *stated = row.DryRun["note"] })
		}, words: []string{"the case note and the dry run of note have the same entry"}},

		{name: "a try that the route says nothing of", row: faultPosts, change: func(row *core.RouteRowForTest) { row.DryRun = nil },
			words: []string{"it takes dry_run and states no DryRun"}},
		{name: "a try that no request can ask for", row: faultPosts, change: func(row *core.RouteRowForTest) { row.Query = nil },
			words: []string{"it states DryRun, and its Query does not state dry_run"}},
		{name: "a try of a case that tries itself", row: faultPosts, change: ofEntry("note", func(entry *core.RouteRow) { entry.Query = switchedQuery{} }),
			words: []string{"the entry of note takes dry_run itself"}},

		{name: "a form field that one upload takes", row: faultUploads, change: ofEntry("project", func(entry *core.RouteRow) { entry.Body.Type = struct{}{} }),
			words: []string{"its upload takes the form field name and the entry of project does not"}},
		{name: "a target in the form of an upload", row: faultUploads, change: func(row *core.RouteRowForTest) {
			row.By, row.Query = core.CaseChoice{}, nil
			delete(row.Cases, "project")
			row.Body.Type = struct {
				Issue string `json:"issue"`
				faultUpload
			}{}
		}, words: []string{"its switch reads issue from a body that is no JSON"}},
		{name: "a target in the query and, in another spelling, in the form of an upload", row: faultUploads, change: func(row *core.RouteRowForTest) {
			row.Body.Type = struct {
				Issue string `json:"Issue"`
				faultUpload
			}{}
			for name := range row.Cases {
				changeCase(row, name, func(stated *core.Case) { stated.Entry.Body = row.Body })
			}
		}, words: []string{"its upload takes the form field issue, which its switch reads from the query"}},
		{name: "a target that the route states nowhere", row: faultPosts, change: func(row *core.RouteRowForTest) {
			changeCase(row, "vote", func(stated *core.Case) { stated.Path = map[string]string{"key": "target"} })
		}, words: []string{"its switch reads target, which neither its pattern nor its Query nor its Body states"}},
		{name: "a member that only the entry states", row: faultPosts, change: ofEntry("vote", func(entry *core.RouteRow) { entry.Body.Type = colouredVote{} }),
			words: []string{"the entry of vote reads the member colour, which its Body does not state"}},
		{name: "a member that only the route states", row: faultPosts, change: arm("vote", reflect.TypeFor[colouredVotePost]()),
			words: []string{"its Body states colour, which neither its switch nor an entry reads"}},
		{name: "a parameter that only the entry states", row: faultList, change: func(row *core.RouteRowForTest) {
			row.Query = struct {
				Issue *string `query:"issue"`
				Agent *string `query:"agent"`
			}{}
		}, words: []string{"the entry of all reads the parameter ids, which its Query does not state"}},
		{name: "a parameter that only the route states", row: faultList, change: func(row *core.RouteRowForTest) {
			row.Query = struct {
				Colour *string `query:"colour"`
				faultListQuery
			}{}
		}, words: []string{"its Query states colour, which neither its switch nor an entry reads"}},
		{name: "a target that is a number for one kind alone", row: faultPosts, change: arm("vote", reflect.TypeFor[struct {
			Kind  string `json:"kind" enum:"vote"`
			Issue int64  `json:"issue"`
			faultVote
		}]()), words: []string{"its switch reads issue, which its Body states as a whole number for one kind and not for another"}},
	})
}

// The checks that hold every route of the table hold an entry too, whether its name is an old
// address, the address of the route itself or no address at all.
func TestAnEntryIsJudgedAsAnyOtherRoute(t *testing.T) {
	t.Parallel()
	wrong := func(pattern string) core.RouteRowForTest {
		row := faultEntry(http.MethodPatch, pattern, struct {
			Pinned *bool `json:"pinned"`
			faultNote
		}{})
		row.Authorities = routing.AnyoneChanges("text")
		return row
	}
	behind := func(entry core.RouteRowForTest) core.RouteRowForTest {
		return core.RouteRowForTest{
			Method: http.MethodPatch, Pattern: "/issues/{key}/made-up-notes", Versions: core.OnlyV2ForAPI, Shape: entry.Shape, Body: entry.Body,
			Cases: core.Cases{"note": {Entry: entry}},
		}
	}
	for name, rows := range map[string][]core.RouteRowForTest{
		"a route without cases":                 {wrong("/issues/{key}/made-up-notes")},
		"an entry without an address":           {behind(wrong("/issues/{key}/made-up-entry"))},
		"an entry at the address of its route":  {behind(wrong("/issues/{key}/made-up-notes"))},
		"an entry whose old address is there":   {wrong("/issues/{key}/made-up-entry"), behind(wrong("/issues/{key}/made-up-entry"))},
		"an entry below the address of a thing": {behind(wrong("/issues/{key}"))},
	} {
		var routes []core.ApiRoute
		for _, row := range rows {
			routes = append(routes, requestkit.MountRowForTest(row)...)
		}
		faults := apiusecases.UndecodableRoutes(core.RoutesAndEntries(routes))
		if len(faults) != 1 || !slices.ContainsFunc(faults, func(fault string) bool { return strings.Contains(fault, "not who may change pinned") }) {
			t.Errorf("%s: the faults are %q, want the one of the field without its right", name, faults)
		}
	}
}
