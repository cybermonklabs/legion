//go:build testhooks

package routes_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/apptest/callerfixture"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// A read may answer in another form than the address whose name it has, and so may a write that keeps
// no answer. Any other write answers alike at both addresses, or the server doesn't start: both keep
// the answer under one key, and the server reads a kept answer by its members.
func TestOnlyAnAnswerThatNobodyKeepsMayTakeAnotherForm(t *testing.T) {
	t.Parallel()
	type change = func(entry *core.RouteRowForTest)
	const reads = "the server reads that answer by its members"
	another := func(entry *core.RouteRowForTest) {
		entry.Shape.Response = struct {
			Vote string `json:"vote"`
		}{}
	}
	paged := func(entry *core.RouteRowForTest) {
		list := faultPagedList().Cases["all"].Entry
		entry.Query, entry.List, entry.Orders, entry.OwnPage = list.Query, list.List, list.Orders, list.OwnPage
	}
	moved := []keyset.Order{{Name: "moved", Columns: []keyset.Column{{SQL: "made.moved_at", Type: keyset.Time}, {SQL: "made.id", Type: keyset.Text}}}}
	conflict := core.RouteAnswer{Status: http.StatusConflict, Body: core.ParentStatusConflictBody{}}
	var faults []caseFault
	for _, row := range []struct {
		name      string
		row       func() core.RouteRowForTest
		of        string
		both, old change
		words     []string
	}{
		{name: "a read with another answer", row: faultList, of: "all", old: another},
		{name: "a read with another status, other headers and answers beside it", row: faultList, of: "all", old: func(entry *core.RouteRowForTest) {
			entry.Shape.Status, entry.Shape.Nullable = http.StatusAccepted, true
			entry.Shape.Headers, entry.Shape.Also = map[string]string{"Location": "The list."}, []core.RouteAnswer{conflict}
		}},
		{name: "a list with other parameters, times and pages", row: faultList, of: "all", old: func(entry *core.RouteRowForTest) {
			entry.Query, entry.TimeFields = struct {
				Agent *string `query:"agent"`
				After *string `query:"after"`
			}{}, []string{"after"}
		}},
		{name: "a list with its pages in another order, and none of its own", row: faultPagedList, of: "all", old: func(entry *core.RouteRowForTest) {
			entry.Orders, entry.OwnPage = moved, nil
		}},
		{name: "a write with other codes of its refusals", row: faultPosts, of: "vote", old: func(entry *core.RouteRowForTest) {
			entry.Refusals = append(slices.Clone(entry.Refusals), apicode.Refusal{Condition: apicode.IssueMissing, Code: apicode.IssueNotFound})
			entry.RefusalForm = core.RefusalProblem
		}},
		{name: "a write that keeps no answer, with another one", row: faultPosts, of: "vote",
			both: func(entry *core.RouteRowForTest) { entry.NoRequestKey = true }, old: another},
		{name: "a write whose answer holds a secret, with another one", row: faultPosts, of: "vote",
			both: func(entry *core.RouteRowForTest) { entry.AnswerHoldsSecret = true }, old: another},

		{name: "a write that keeps its answer, with another one", row: faultPosts, of: "vote", old: another, words: []string{"the entry of vote", "answers in another form", reads}},
		{name: "a write that only one address keeps the answer of", row: faultPosts, of: "vote",
			old: func(entry *core.RouteRowForTest) { entry.NoRequestKey = true }, words: []string{"differs from it in NoRequestKey"}},
		{name: "a write whose answer holds a secret at one address alone", row: faultPosts, of: "vote",
			old: func(entry *core.RouteRowForTest) { entry.AnswerHoldsSecret = true }, words: []string{"differs from it in AnswerHoldsSecret"}},
		{name: "a write with an answer beside its own", row: faultPosts, of: "vote",
			old: func(entry *core.RouteRowForTest) { entry.Shape.Also = []core.RouteAnswer{conflict} }, words: []string{reads}},
		{name: "a write with a refusal whose body names issues", row: faultPosts, of: "vote",
			old: func(entry *core.RouteRowForTest) { entry.Shape.Refusals = []core.RouteAnswer{conflict} }, words: []string{reads}},
		{name: "a write with another status", row: faultPosts, of: "vote",
			old: func(entry *core.RouteRowForTest) { entry.Shape.Status = http.StatusAccepted }, words: []string{reads}},
		{name: "a write with another header", row: faultPosts, of: "vote",
			old: func(entry *core.RouteRowForTest) { entry.Shape.Headers = map[string]string{"Location": "The vote."} }, words: []string{reads}},
		{name: "a write whose answer may be null", row: faultPosts, of: "vote",
			old: func(entry *core.RouteRowForTest) { entry.Shape.Nullable = true }, words: []string{reads}},
		{name: "a body that one of the two may leave out", row: faultPosts, of: "vote",
			old: func(entry *core.RouteRowForTest) { entry.Shape.OptionalRequest = true }, words: []string{"differs from it in Shape"}},
		{name: "a write with its page in another order", row: faultPosts, of: "vote", both: paged,
			old: func(entry *core.RouteRowForTest) { entry.Orders = moved }, words: []string{"differs from it in Orders"}},
		{name: "a write with a page of its own", row: faultPosts, of: "vote", both: paged,
			old: func(entry *core.RouteRowForTest) { entry.OwnPage = nil }, words: []string{"differs from it in OwnPage"}},
		{name: "a write with other parameters", row: faultPosts, of: "vote",
			old: func(entry *core.RouteRowForTest) { entry.Query = switchedQuery{} }, words: []string{"differs from it in Query"}},
	} {
		old := row.row().Cases[row.of].Entry
		if row.both != nil {
			row.both(&old)
		}
		row.old(&old)
		faults = append(faults, caseFault{name: row.name, row: row.row, words: row.words, beside: []core.RouteRowForTest{old}, change: func(served *core.RouteRowForTest) {
			if row.both != nil {
				changeCase(served, row.of, func(stated *core.Case) { row.both(&stated.Entry) })
			}
		}})
	}
	requireCaseFaults(t, faults)
}

// Each row that the checks go over has a name of its own. An entry equal to the row of its name is
// that row; one in another form is a second row, under the address and the case that a client calls.
func TestAnEntryInAnotherFormIsARowOfItsOwn(t *testing.T) {
	t.Parallel()
	const vote, called = "POST /api/v2/issues/{key}/made-up-votes", "POST /api/v2/made-up-posts (vote)"
	served := func() core.RouteRowForTest { return faultPosts().Cases["vote"].Entry }
	refusing := func(stated *core.Case) {
		stated.Entry.Refusals = append(slices.Clone(stated.Entry.Refusals), apicode.Refusal{Condition: apicode.IssueMissing, Code: apicode.IssueNotFound})
	}
	inAnotherForm := faultPosts()
	changeCase(&inAnotherForm, "vote", refusing)
	elsewhere := faultLone()
	elsewhere.Pattern, elsewhere.Cases = "/made-up-votes", core.Cases{"note": {Entry: served(), Path: map[string]string{"key": "issue"}}}
	tried := faultPosts()
	changeDry(&tried, "note", refusing)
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
		"another form":              {status: http.StatusOK},
		"a form without its status": {said: madeUpTitled + ": no shape"},
	} {
		rows := testserver.MadeUpCases()
		readings := rows[0]
		rows[0] = func(s *core.Server) core.RouteRow {
			row := readings(s)
			changeCase(&row, "titled", func(held *core.Case) { held.Entry.Shape.Status = stated.status })
			return row
		}
		registries := testserver.RegistriesWithRows(rows...)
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
