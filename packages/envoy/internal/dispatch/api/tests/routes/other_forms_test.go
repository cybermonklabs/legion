//go:build testhooks

package routes_test

import (
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/apptest/callerfixture"
)

const madeUpTitled = testserver.MadeUpReadingOfMine + " (titled)"

func (walk *walkOfACase) Fatalf(format string, args ...any) { walk.said = fmt.Sprintf(format, args...) }

// The tests' own table holds, in every run, an entry that answers in another form than the old route
// of its name. Each of the two is a row of its own, under a name of its own, and is asked for at its
// own address.
func TestTheTestsTableHoldsACaseInAnotherFormThanItsOldRoute(t *testing.T) {
	t.Parallel()
	table := apptest.Table(true)
	rows := map[string]core.ApiRouteForTest{}
	for _, route := range core.RoutesAndEntries(table) {
		apitest.HoldOnce(t, rows, route.TableName(), route)
	}
	entry, old := rows[madeUpTitled], rows[testserver.MadeUpReadingOfATitle]
	if !entry.OtherForm || old.OtherForm || reflect.TypeOf(entry.Shape.Response) == reflect.TypeOf(old.Shape.Response) {
		t.Fatalf("the table holds the entry %q with the answer %T and the old route %q with %T, want both, each with its own answer",
			entry.TableName(), entry.Shape.Response, old.TableName(), old.Shape.Response)
	}
	visits := apptest.VisitsOfEntries(t, true, func(route core.ApiRouteForTest) bool {
		return route.Method+" "+route.Pattern == testserver.MadeUpReadingOfATitle
	})
	visits.Add(entry)
	visits.Add(old)
	const asked = "/api/v2/_test/issues/SEEN-1/made-up-titles"
	for _, row := range []struct {
		route core.ApiRouteForTest
		want  string
	}{{entry, "/api/v2/_test/made-up-readings?titled=SEEN-1"}, {old, asked}} {
		if sent := testserver.AtPublicAddress(t, table, row.route, asked, nil); sent.Target != row.want {
			t.Errorf("a walk asks for %s at %s, want %s", row.route.TableName(), sent.Target, row.want)
		}
	}
	addresses := map[string]bool{}
	for _, route := range testserver.AnsweringRows(table) {
		addresses[route.TableName()] = true
	}
	if !addresses[madeUpTitled] || !addresses[testserver.MadeUpReadingOfATitle] {
		t.Errorf("a walk over each address that answers finds the entry: %t, and the old route: %t, want both", addresses[madeUpTitled], addresses[testserver.MadeUpReadingOfATitle])
	}
}

func madeUpTrials() []core.ApiRouteForTest {
	entry := core.Case{Path: map[string]string{"key": "issue"}, Entry: core.RouteRowForTest{
		Method: http.MethodPost, Pattern: "/issues/{key}/made-up-trials", Versions: core.OnlyV2ForAPI,
		Shape: core.RouteShape{Status: http.StatusCreated, Response: map[string]string{}},
	}}
	tried := entry
	tried.Entry.Shape = core.RouteShape{Status: http.StatusOK, Response: []string{}}
	return requestkit.MountRowForTest(core.RouteRowForTest{
		Method: http.MethodPost, Pattern: "/made-up-trials", Versions: core.OnlyV2ForAPI,
		Query: struct {
			DryRun bool `query:"dry_run"`
		}{},
		Body: core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: struct {
			Kind  string `json:"kind"`
			Issue string `json:"issue"`
		}{}},
		By: core.CaseChoice{Value: "kind"}, Cases: core.Cases{"note": entry}, DryRun: core.Cases{"note": tried},
	})
}

// A case and its dry run may have one entry's name. A walk that holds either asks for that one.
func TestAWalkAsksForTheCaseThatItHoldsAndNotForAnotherOfThatName(t *testing.T) {
	t.Parallel()
	table := madeUpTrials()
	sent := map[string]string{}
	for _, route := range core.RoutesAndEntries(table) {
		sent[route.TableName()] = testserver.AtPublicAddress(t, table, route, "/api/v2/issues/7/made-up-trials", nil).Target
	}
	want := map[string]string{
		"POST /api/v2/issues/{key}/made-up-trials":    "/api/v2/made-up-trials",
		"POST /api/v2/made-up-trials (note, dry run)": "/api/v2/made-up-trials?dry_run=true",
	}
	if !maps.Equal(sent, want) {
		t.Errorf("the walk asks for %v, want %v", sent, want)
	}
}

// The walk of the callers and the walks over the table name an entry with one text.
func TestTheCallersWalkNamesACaseAsTheTableDoes(t *testing.T) {
	t.Parallel()
	cases := 0
	for _, route := range slices.Concat(apptest.Table(true), madeUpTrials()) {
		for _, mount := range callerfixture.CallerMountsOf(route) {
			held := mount.Route
			held.OtherForm = held.Ref.Entry
			if held.OtherForm {
				cases++
			}
			if mount.Name() != held.TableName() {
				t.Errorf("the walk of the callers names %q, and the table %q", mount.Name(), held.TableName())
			}
		}
	}
	if cases < 7 {
		t.Errorf("the table holds %d cases, want the made-up ones at least", cases)
	}
}

// A list that says how to ask, or where a text stands, serves the new form of a case by the line of
// its old route until the form has a line of its own.
func TestALineOfTheOldRouteServesTheNewFormUntilItHasItsOwn(t *testing.T) {
	t.Parallel()
	const old = testserver.MadeUpReadingOfATitle
	rows := core.RoutesAndEntries(testserver.MadeUpRoutes())
	at := slices.IndexFunc(rows, func(route core.ApiRouteForTest) bool { return route.TableName() == madeUpTitled })
	if at < 0 {
		t.Fatalf("the made-up rows hold no %s", madeUpTitled)
	}
	for _, row := range []struct {
		name  string
		lines map[string]string
		want  string
	}{
		{"the old route's line alone", map[string]string{old: "old"}, "old"},
		{"a line of each", map[string]string{old: "old", madeUpTitled: "new"}, "new"},
		{"no line", map[string]string{testserver.MadeUpReadingOfMine: "another"}, ""},
	} {
		if line, held := apitest.LineFor(row.lines, rows[at]); line != row.want || held != (row.want != "") {
			t.Errorf("%s: the new form takes %q (%t), want %q", row.name, line, held, row.want)
		}
	}
	type step struct{ route, what string }
	route := func(line *step) *string { return &line.route }
	for _, row := range []struct {
		name        string
		lines, want []step
	}{
		{"the old route's lines alone", []step{{old, "first"}, {old, "second"}}, []step{{old, "first"}, {old, "second"}, {madeUpTitled, "first"}, {madeUpTitled, "second"}}},
		{"a line of its own", []step{{old, "first"}, {madeUpTitled, "new"}}, []step{{old, "first"}, {madeUpTitled, "new"}}},
	} {
		if all := apitest.WithOtherForms(rows, row.lines, route); !slices.Equal(all, row.want) {
			t.Errorf("%s: the lines are %v, want %v", row.name, all, row.want)
		}
	}
	rights := apitest.RightsRows(testserver.MadeUpRoutes())
	if len(rights) != len(rows)-1 || slices.ContainsFunc(rights, func(route core.ApiRouteForTest) bool { return route.OtherForm }) {
		t.Errorf("the rows for a check of rights are %d of %d, want all but %s", len(rights), len(rows), madeUpTitled)
	}
}

// A walk that keeps two rows under one name would judge one of them, so it fails.
func TestAWalkWithTwoRowsUnderOneNameFails(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		named func(core.ApiRouteForTest) string
		says  string
	}{
		{"each by its name in the table", core.ApiRouteForTest.TableName, ""},
		{"each by its method and pattern", func(route core.ApiRouteForTest) string { return route.Method + " " + route.Pattern },
			"two rows come under the name " + testserver.MadeUpReadingOfATitle},
	} {
		walk, held := &walkOfACase{TB: t}, map[string]core.ApiRouteForTest{}
		for _, route := range core.RoutesAndEntries(testserver.MadeUpRoutes()) {
			apitest.HoldOnce(walk, held, row.named(route), route)
		}
		if !strings.HasPrefix(walk.said, row.says) || row.says == "" && walk.said != "" {
			t.Errorf("%s: the walk says %q, want %q", row.name, walk.said, row.says)
		}
	}
}

// What excuses an answer of the old route covers no other form of it, so a new form is driven by the
// old route's drive without them until it has a drive of its own.
func TestADriveOfTheOldRouteExcusesNoAnswerOfTheNewForm(t *testing.T) {
	t.Parallel()
	const old = testserver.MadeUpReadingOfATitle
	rows := core.RoutesAndEntries(testserver.MadeUpRoutes())
	excused := apitest.RowDrive{Target: "/asked", Volatile: []apitest.VolatileMember{{}}, Credential: &apitest.CredentialAnswer{}}
	whole := excused
	whole.Plain = &excused
	for _, row := range []struct {
		name, route string
		drives      map[string]apitest.RowDrive
		want        bool
	}{
		{"the old route", old, map[string]apitest.RowDrive{old: whole}, true},
		{"the new form by the old drive", madeUpTitled, map[string]apitest.RowDrive{old: whole}, false},
		{"the new form by its own", madeUpTitled, map[string]apitest.RowDrive{old: {}, madeUpTitled: whole}, true},
	} {
		at := slices.IndexFunc(rows, func(route core.ApiRouteForTest) bool { return route.TableName() == row.route })
		drive, held := apitest.DriveFor(row.drives, rows[at])
		if !held || drive.Plain == nil || drive.Target != whole.Target {
			t.Fatalf("%s: the drive is %+v (%t), want the one that is stated", row.name, drive, held)
		}
		for what, excuses := range map[string]bool{
			"a volatile member": len(drive.Volatile) > 0, "the credential's members": drive.Credential != nil,
			"a volatile member of the plain read": len(drive.Plain.Volatile) > 0, "the credential's members of the plain read": drive.Plain.Credential != nil,
		} {
			if excuses != row.want {
				t.Errorf("%s: the drive excuses %s: %t, want %t", row.name, what, excuses, row.want)
			}
		}
	}
}

// A line that names a case wrongly would ask for the old address, or for nothing, and pass.
func TestALineThatNamesNoRowFails(t *testing.T) {
	t.Parallel()
	const wrong = testserver.MadeUpReadingOfMine + " (title)"
	table := testserver.MadeUpRoutes()
	addresses, asked := testserver.RowAddressesOf(table), testserver.Asked{Method: http.MethodGet, Target: "/api/v2/_test/issues/SEEN-1/made-up-titles"}
	for _, row := range []struct{ name, says string }{{madeUpTitled, ""}, {wrong, wrong}} {
		sending, listing := &walkOfACase{TB: t}, &walkOfACase{TB: t}
		addresses.Asked(sending, row.name, asked)
		apitest.RequireRows(listing, core.RoutesAndEntries(table), "the list", slices.Values([]string{testserver.MadeUpReadingOfMine, row.name}))
		for what, walk := range map[string]*walkOfACase{"the line's request": sending, "the list": listing} {
			if row.says == "" && walk.said != "" || !strings.Contains(walk.said, row.says) {
				t.Errorf("%s under the name %s says %q, want %q", what, row.name, walk.said, row.says)
			}
		}
	}
}

// A read-only token's refusal names an address that none of the reads there answers it, and the case
// where the others do.
func TestTheRefusalOfAReadOnlyTokenNamesTheCaseThatRefusesIt(t *testing.T) {
	t.Parallel()
	const address = testserver.MadeUpReadingOfMine
	for _, row := range []struct{ refuse, want []string }{
		{nil, nil},
		{[]string{"mine"}, []string{address + " (mine)"}},
		{[]string{"issue", "mine"}, []string{address + " (issue)", address + " (mine)"}},
		{[]string{"issue", "mine", "titled"}, []string{address}},
	} {
		readings := testserver.MadeUpRows(&api.ServerForTest{Server: &core.Server{}})[0]
		for _, name := range row.refuse {
			changeCase(&readings, name, func(stated *core.Case) { stated.Entry.Read.RefuseReadOnly = true })
		}
		if named := api.ReadsThatRefuseReadOnlyForTest(requestkit.MountRowForTest(readings)); !slices.Equal(named, row.want) {
			t.Errorf("where %v refuse the token, the text names %q, want %q", row.refuse, named, row.want)
		}
	}
}
