//go:build testhooks

package routes_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/apptest/callerfixture"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// An entry may answer in another form than the address whose name it has. What one of the two hides in
// a kept answer, the other hides too, or the server doesn't start: both keep it under one key.
func TestAnEntryMayAnswerInAnotherFormThatHidesTheSame(t *testing.T) {
	t.Parallel()
	answers := func(here, there any) caseFault {
		served := faultPosts().Cases["vote"].Entry
		served.Shape.Response = there
		return caseFault{row: faultPosts, change: func(row *core.RouteRowForTest) {
			changeCase(row, "vote", func(stated *core.Case) { stated.Entry.Shape.Response = here })
		}, beside: []core.RouteRowForTest{served}}
	}
	named := func(name string, fault caseFault, words ...string) caseFault {
		fault.name, fault.words = name, words
		return fault
	}
	conflict := core.RouteAnswer{Status: http.StatusConflict, Body: core.ParentStatusConflictBody{}}
	list := faultList().Cases["all"].Entry
	requireCaseFaults(t, []caseFault{
		named("another answer", answers(struct {
			Vote string `json:"vote"`
		}{}, []string{})),
		named("another status, other refusals and headers", caseFault{row: faultPosts, change: func(row *core.RouteRowForTest) {
			changeCase(row, "vote", func(stated *core.Case) {
				stated.Entry.Shape.Status, stated.Entry.Shape.Nullable = http.StatusCreated, true
				stated.Entry.Shape.Headers = map[string]string{"Location": "The vote."}
				stated.Entry.Refusals = []apicode.Refusal{{Condition: apicode.IssueMissing, Code: apicode.IssueNotFound}}
			})
		}, beside: []core.RouteRowForTest{faultPosts().Cases["vote"].Entry}}),
		named("two answers that hide the same", answers(core.ClaimAnswer{}, model.Issue{})),
		named("a list with other parameters and pages", caseFault{row: faultList, change: func(row *core.RouteRowForTest) {
			changeCase(row, "all", func(stated *core.Case) { stated.Entry.Query = faultAgentsQuery{} })
		}, beside: []core.RouteRowForTest{func() core.RouteRowForTest {
			list.Query = struct {
				Agent *string `query:"agent"`
				After *string `query:"after"`
			}{}
			return list
		}()}}),

		named("a plan that hides issues, and an answer that hides nothing", answers(model.PlanRecord{}, []string{}),
			"the entry of vote", "this one cuts a plan, and that one nothing"),
		named("an issue that hides others, and an answer that hides nothing", answers([]string{}, model.Issue{}),
			"this one cuts nothing, and that one the issues that an issue names"),
		named("a refusal that names issues", caseFault{row: faultPosts, change: func(row *core.RouteRowForTest) {
			changeCase(row, "vote", func(stated *core.Case) { stated.Entry.Shape.Also = []core.RouteAnswer{conflict} })
		}, beside: []core.RouteRowForTest{faultPosts().Cases["vote"].Entry}}, "this one cuts the issues that a 409 names, and that one nothing"),
		named("an answer about a delivery", answers(struct {
			Mention model.Mention `json:"mention"`
		}{}, []string{}), "the entry of vote", "answers other deliveries"),
		named("a body that one of the two may leave out", caseFault{row: faultPosts, change: func(row *core.RouteRowForTest) {
			changeCase(row, "vote", func(stated *core.Case) { stated.Entry.Shape.OptionalRequest = true })
		}, beside: []core.RouteRowForTest{faultPosts().Cases["vote"].Entry}}, "differs from it in Shape"),
		named("a write with other parameters", caseFault{row: faultPosts, change: func(row *core.RouteRowForTest) {
			changeCase(row, "vote", func(stated *core.Case) { stated.Entry.Query = switchedQuery{} })
		}, beside: []core.RouteRowForTest{faultPosts().Cases["vote"].Entry}}, "differs from it in Query"),
	})
}

// Each row that the checks go over has a name of its own. An entry equal to the row of its name is
// that row; one in another form is a second row, under the address and the case that a client calls.
func TestAnEntryInAnotherFormIsARowOfItsOwn(t *testing.T) {
	t.Parallel()
	const vote, called = "POST /api/v2/issues/{key}/made-up-votes", "POST /api/v2/made-up-posts (vote)"
	served := func() core.RouteRowForTest { return faultPosts().Cases["vote"].Entry }
	created := func(stated *core.Case) { stated.Entry.Shape.Status = http.StatusAccepted }
	inAnotherForm := faultPosts()
	changeCase(&inAnotherForm, "vote", created)
	elsewhere := faultLone()
	elsewhere.Pattern, elsewhere.Cases = "/made-up-votes", core.Cases{"note": {Entry: served(), Path: map[string]string{"key": "issue"}}}
	tried := faultPosts()
	changeDry(&tried, "note", created)
	for name, stated := range map[string]struct {
		rows []core.RouteRowForTest
		want []string
	}{
		"an entry without an old address":   {rows: []core.RouteRowForTest{faultPosts()}, want: []string{vote}},
		"an entry equal to its old address": {rows: []core.RouteRowForTest{served(), faultPosts()}, want: []string{vote}},
		"an entry in another form":          {rows: []core.RouteRowForTest{served(), inAnotherForm}, want: []string{vote, called}},
		"two addresses and no old one":      {rows: []core.RouteRowForTest{elsewhere, inAnotherForm}, want: []string{vote, called}},
		"a dry run in another form": {rows: []core.RouteRowForTest{tried.DryRun["note"].Entry, faultPosts(), tried},
			want: []string{vote, "POST /api/v2/made-up-posts (note, dry run)"}},
	} {
		var routes []core.ApiRoute
		for _, row := range stated.rows {
			routes = append(routes, requestkit.MountRowForTest(row)...)
		}
		var names []string
		for _, route := range core.RoutesAndEntries(routes) {
			names = append(names, route.TableName())
		}
		if sorted := slices.Sorted(slices.Values(names)); len(slices.Compact(sorted)) != len(names) {
			t.Errorf("%s: two rows have one name: %q", name, names)
		}
		names = slices.DeleteFunc(names, func(held string) bool { return held != vote && !strings.Contains(held, "(") })
		if !slices.Equal(names, stated.want) {
			t.Errorf("%s: the rows are %q, want %q", name, names, stated.want)
		}
	}
}

// The start reads the form of an entry while its old address still serves another one.
func TestTheServerStartsWithNoFaultInTheFormOfACaseWhoseOldAddressStays(t *testing.T) {
	t.Parallel()
	for name, stated := range map[string]struct {
		status int
		said   string
	}{
		"another form":              {status: http.StatusAccepted},
		"a form without its status": {said: "POST /api/v2/made-up-posts (note): no shape"},
	} {
		row := faultPosts()
		held := func(stated *core.Case) { stated.Entry.Sight = core.SightPathForAPI }
		changeCase(&row, "note", held)
		changeCase(&row, "vote", held)
		changeDry(&row, "note", held)
		old := row.Cases["note"].Entry
		changeCase(&row, "note", func(held *core.Case) { held.Entry.Shape.Status = stated.status })
		registries := testserver.RegistriesWithRows(
			func(*core.Server) core.RouteRow { return old },
			func(*core.Server) core.RouteRow { return row })
		said := ""
		func() {
			defer func() {
				if refused := recover(); refused != nil {
					said = fmt.Sprint(refused)
				}
			}()
			app.MountTableForTest(registries)(&routing.RecordingMux{}, t.Context(), core.Deps{Docs: callerfixture.CallerDocumentService{}})
		}()
		if stated.said == "" && said != "" || !strings.Contains(said, stated.said) {
			t.Errorf("%s: the start said %q, want %q", name, said, stated.said)
		}
	}
}

// A write that is repeated under its Idempotency-Key at the other address gets the answer as it was
// first given, in the form of the address that wrote, less what its reader may not see.
func TestARepeatAtTheOtherAddressHidesTheSameInEachForm(t *testing.T) {
	t.Parallel()
	rig, parent, child := openChildOfAHiddenParent(t)
	entry := testserver.ServedRow(t, rig.Served, http.MethodPatch, "/issues/{key}")
	patch := entry.Handler
	entry.Shape.Response = model.Issue{}
	entry.Handler = func(w http.ResponseWriter, r *http.Request) {
		answer := httptest.NewRecorder()
		patch(answer, r)
		var issue map[string]any
		if err := json.Unmarshal(answer.Body.Bytes(), &issue); err != nil || answer.Code != http.StatusOK {
			t.Errorf("the change answered %d %s", answer.Code, answer.Body.String())
		}
		core.WriteJSON(w, answer.Code, map[string]any{"key": issue["key"], "title": issue["title"], "parent": issue["parent"]})
	}
	rig.Handler = testserver.BesideRows(rig.Served, rig.Handler, core.RouteRowForTest{
		Method: http.MethodPatch, Pattern: "/made-up-issues/{key}", Versions: core.OnlyV2ForAPI,
		Query: entry.Query, Body: entry.Body, Shape: entry.Shape, NoSession: entry.NoSession, Refusals: entry.Refusals,
		Cases: core.Cases{"issue": {Entry: entry}},
	})
	testserver.MakeProjectPrivate(t, rig.Database, rig.Deps, repeatsHidden)
	changing := func(projects ...string) func(address, key string, body map[string]any) *httptest.ResponseRecorder {
		caller, token := testserver.NewBrokerCaller(t), "token-"+uuid.NewString()
		says := apitest.PersonScopedTokenAnswer(caller.Jkt)
		says.Session, says.Projects = "ses-"+uuid.NewString(), projects
		rig.Broker.Says(token, says)
		return func(address, key string, body map[string]any) *httptest.ResponseRecorder {
			request := caller.Presenting(t, http.MethodPatch, address, token, body)
			request.Header.Set(contracts.IdempotencyKeyHeader, key)
			return rig.Serve(request)
		}
	}
	member, other := changing(repeatsHidden, repeatsOpen), changing(repeatsOpen)
	addresses := []string{"/api/v2/issues/" + child, "/api/v2/made-up-issues/" + child}
	for at, address := range addresses {
		key, body := uuid.NewString(), map[string]any{"title": "Title " + address}
		first := member(address, key, body)
		requireWritten(t, address, first, http.StatusOK)
		if said := strings.Contains(first.Body.String(), `"status"`); !strings.Contains(first.Body.String(), parent) || said != (at == 0) {
			t.Fatalf("%s answered %s, want the parent and the form of its own", address, first.Body.String())
		}
		for _, again := range addresses {
			if kept := member(again, key, body); !isKeptAnswer(kept, http.StatusOK) || kept.Body.String() != first.Body.String() {
				t.Errorf("a repeat of %s at %s: %d %s, want the first answer %s", address, again, kept.Code, kept.Body.String(), first.Body.String())
			}
			kept := other(again, key, body)
			if !isKeptAnswer(kept, http.StatusOK) || strings.Contains(kept.Body.String(), parent) || !strings.Contains(kept.Body.String(), `"parent":null`) {
				t.Errorf("an agent with a token for another project repeats %s at %s: %d %s, want the answer without the parent", address, again, kept.Code, kept.Body.String())
			}
		}
	}
}
