//go:build testhooks

package sight_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

// An excuse was judged for one form of an answer. Under the name of a case's old route it does not
// pass what the new form shows, and under the name of the new form it does.
func TestAnExcuseOfTheOldRouteDoesNotPassWhatTheNewFormShows(t *testing.T) {
	t.Parallel()
	const old, titled = testserver.MadeUpReadingOfATitle, testserver.MadeUpReadingOfMine + " (titled)"
	answers := map[string]string{old: `{"reading":"titled"}`, titled: `{"reading":"titled","heading":"` + apitest.SightHiddenSession + `"}`}
	table := testserver.MadeUpRoutes()
	for _, row := range []struct {
		name    string
		decided []sightDecided
		want    []string
	}{
		{"no excuse", nil, []string{titled + "\theading"}},
		{"an excuse under the old name", []sightDecided{{"agent", old, "heading"}}, []string{titled + "\theading"}},
		{"an excuse under the name of the new form", []sightDecided{{"agent", titled, "heading"}}, nil},
	} {
		j := sightJudgeWithoutServer(t)
		j.decided = row.decided
		for _, route := range core.RoutesAndEntries(table) {
			answer, held := answers[sightRouteName(route)]
			if !held {
				continue
			}
			asked := testserver.AtPublicAddress(t, table, route, "/api/v2/_test/issues/SEEN-1/made-up-titles", nil)
			j.answer(route, sightOutsiderReader, apitest.SightCall{Target: asked.Target, Sent: []string{"SEEN-1"}}, sightAnswerOf(http.StatusOK, answer))
		}
		var found []string
		for leak := range j.found {
			found = append(found, leak.route+"\t"+leak.field)
		}
		if !slices.Equal(found, row.want) {
			t.Errorf("%s: the walk names %q, want %q", row.name, found, row.want)
		}
	}
}

func inANewForm(t *testing.T, name string) (table []core.ApiRouteForTest, form core.ApiRouteForTest) {
	t.Helper()
	table = apptest.Table(false)
	at := slices.IndexFunc(table, func(route core.ApiRouteForTest) bool { return route.TableName() == name })
	if at < 0 {
		t.Fatalf("the table holds no %s", name)
	}
	entry := table[at].RouteRow
	entry.Pattern = strings.TrimPrefix(entry.Pattern, "/api/v2")
	entry.Refusals = append(slices.Clone(entry.Refusals), entry.Refusals[0])
	table = append(slices.Clone(table), requestkit.MountRowForTest(testserver.OnlyACase(entry))...)
	for _, route := range core.RoutesAndEntries(table) {
		if route.OtherForm && route.Method+" "+route.Pattern == name {
			return table, route
		}
	}
	t.Fatalf("the table holds no new form of %s", name)
	return nil, core.ApiRouteForTest{}
}

// The address of a new form need not say that it lists events, or whatever its old route lists. The
// walk knows it by the entry, and asks for the kinds of the form under its own name.
func TestTheKindsOfAListAreAskedOfItsNewFormToo(t *testing.T) {
	t.Parallel()
	const old = "GET /api/v2/artifacts/{id}/events"
	table, form := inANewForm(t, old)
	if name := form.TableName(); strings.Contains(name, "/events") || !sightListsKinds(form) {
		t.Errorf("the walk asks %s for its kinds: %t, want true at an address that doesn't say what it lists", name, sightListsKinds(form))
	}
	route := table[slices.IndexFunc(table, func(route core.ApiRouteForTest) bool { return route.TableName() == old })]
	stated := map[string]string{old: "ask.opened block"}
	both := map[string]string{old: stated[old], form.TableName(): "block"}
	for _, row := range []struct {
		name  string
		kinds map[string]string
		route core.ApiRouteForTest
		got   []string
		says  string
	}{
		{"the old route, whole", stated, route, []string{"ask.opened", "block"}, ""},
		{"the old route without a kind", stated, route, []string{"block"}, "no hidden entry of the kind ask.opened"},
		{"the new form without kinds of its own", stated, form, nil, "state them in sightKinds under its own name"},
		{"the new form, whole", both, form, []string{"block"}, ""},
		{"the new form without a kind", both, form, nil, "no hidden entry of the kind block"},
		{"a list that nobody named", nil, route, []string{"block"}, "sightKinds does not name it"},
	} {
		said := strings.Join(sightKindFaults(row.kinds, row.route, row.got), "; ")
		if row.says == "" && said != "" || !strings.Contains(said, row.says) {
			t.Errorf("%s: the walk says %q, want %q", row.name, said, row.says)
		}
	}
}

// Both walks over the writes to a hidden ask take one list, which holds the new form of a route.
func TestTheWritesToAnAskHoldTheNewFormOfTheirRoute(t *testing.T) {
	t.Parallel()
	const old = "PATCH /api/v2/asks/{id}"
	table, form := inANewForm(t, old)
	writes, rows := askWrites(t, table)
	bodies := map[string]string{}
	for _, write := range writes {
		bodies[write.Route] = write.Body
	}
	if name := form.TableName(); bodies[name] == "" || bodies[name] != bodies[old] || rows[name].Pattern != form.Pattern {
		t.Errorf("the list sends %s the body %q, want that of %s, %q", name, bodies[name], old, bodies[old])
	}
}
