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

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

const (
	pairedPosts, pairedLinks = "/made-up-pairs", "/made-up-links"
	oldPairedNotes           = "POST /api/v2/issues/{key}/made-up-notes-paired"
	oldPairedVotes           = "POST /api/v2/issues/{key}/made-up-votes-paired"
	oldPairedLinks           = "POST /api/v2/issues/{key}/made-up-links/{other}"
)

type keyedLinkPost struct {
	Issue string `json:"issue"`
	Other string `json:"other"`
	faultNote
}

func keyedPairs(sends *keyedSends) []func(*core.Server) core.RouteRow {
	pairs := keyedPosts(pairedPosts, "-paired", func(*core.Server) core.CaseChoice { return core.CaseChoice{Value: "kind"} }, sends)
	posts := func(s *core.Server) core.RouteRow {
		row := pairs(s)
		once, aside := row.Cases["note"].Entry.Handler, row.Cases["vote"].Entry.Handler
		changeCase(&row, "vote", func(held *core.Case) {
			held.Entry.Handler = func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/v2"+pairedPosts {
					aside(w, r)
					return
				}
				once(w, r)
			}
		})
		return row
	}
	links := func(s *core.Server) core.RouteRow {
		entry := faultEntry(http.MethodPost, strings.TrimPrefix(oldPairedLinks, "POST /api/v2"), faultNote{})
		entry.Handler = func(w http.ResponseWriter, r *http.Request) {
			sends.add(s, r)
			if err := pgx.BeginFunc(r.Context(), s.Deps.Store.Pool, func(tx pgx.Tx) error {
				_, err := tx.Exec(r.Context(), `insert into comments (issue_key, author, body) values ($1, '{"kind":"user","id":"alice"}', $2)`, r.PathValue("key"), "Linked to "+r.PathValue("other"))
				return err
			}); err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			core.WriteJSON(w, http.StatusOK, []string{})
		}
		return core.RouteRow{
			Method: http.MethodPost, Pattern: pairedLinks, Versions: routing.OnlyV2, Shape: entry.Shape,
			Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: keyedLinkPost{}},
			Cases: core.Cases{"link": {Entry: entry, Path: map[string]string{"key": "other", "other": "issue"}}},
		}
	}
	entryOf := func(build func(*core.Server) core.RouteRow, name string) func(*core.Server) core.RouteRow {
		return func(s *core.Server) core.RouteRow { return build(s).Cases[name].Entry }
	}
	return []func(*core.Server) core.RouteRow{posts, links, entryOf(posts, "note"), entryOf(posts, "vote"), entryOf(links, "link")}
}

func besideStep(route string, makes func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest) testserver.TourStep {
	return testserver.TourStep{Method: http.MethodPost, Pattern: strings.TrimPrefix(route, "POST /api/v2"), Status: http.StatusOK,
		Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
			t.Helper()
			request := makes(t, tour)
			request.As = testserver.TourPerson("alice")
			return request
		}}
}

// A keyed write that is a case is walked at the address of its route and at its old address, while that
// one is served too, each by a name of its own. A write that lands twice at the new address alone is
// reported there. The step for the new address states the path of the old one, and the walk sends the
// write there again under its key. A case that reads its path from the wrong fields does not get the kept
// answer there, although each of its writes lands once.
func TestAKeyedWriteBesideItsOldAddressIsOneWriteAtBoth(t *testing.T) {
	t.Parallel()
	sends := &keyedSends{byServer: map[*core.Server][]string{}}
	rows := keyedPairs(sends)
	const notes, votes, links = "POST /api/v2" + pairedPosts + " (note)", "POST /api/v2" + pairedPosts + " (vote)", "POST /api/v2" + pairedLinks + " (link)"
	note, vote := map[string]any{"text": "A note."}, map[string]any{"weight": 1}
	old := func(body map[string]any) func(*testing.T, *testserver.RouteTour) testserver.TourRequest {
		return func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
			return testserver.TourRequest{Path: map[string]string{"key": tour.Issue(t).Key}, Body: body}
		}
	}
	paired := func(kind string, body map[string]any) testserver.TourStep {
		step := besideStep("POST /api/v2"+pairedPosts, func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
			issue := tour.Issue(t).Key
			sent := map[string]any{"kind": kind, "issue": issue}
			maps.Copy(sent, body)
			return testserver.TourRequest{OldPath: map[string]string{"key": issue}, Body: sent}
		})
		step.Name = kind
		return step
	}
	table := keyedTable{steps: []testserver.TourStep{
		besideStep(oldPairedNotes, old(note)), besideStep(oldPairedVotes, old(vote)), paired("note", note), paired("vote", vote),
		besideStep(oldPairedLinks, func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
			return testserver.TourRequest{Path: map[string]string{"key": tour.Issue(t).Key, "other": tour.Issue(t).Key}, Body: note}
		}),
		besideStep("POST /api/v2"+pairedLinks, func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
			issue, other := tour.Issue(t).Key, tour.Issue(t).Key
			return testserver.TourRequest{OldPath: map[string]string{"key": issue, "other": other}, Body: keyedLinkPost{issue, other, faultNote{"A note."}}}
		}),
	}}
	for _, row := range rows {
		table.served = append(table.served, requestkit.MountRowForTest(row(&core.Server{}))...)
	}
	plain, twin, failing := &keyedServers{beside: rows}, &keyedServers{beside: rows}, &keyedServers{beside: rows}
	routes := table.routes(keyedWrite)
	inputs := table.inputs(t, routes, plain, twin, failing)
	sent, reported := map[string]int{}, map[string][]string{}
	for _, route := range routes {
		name := apptest.RouteName(route)
		names, err := holdToOneLanding(t, route, inputs[name], plain, twin, failing, func(format string, args ...any) {
			reported[name] = append(reported[name], fmt.Sprintf(format, args...))
		})
		if err != nil {
			t.Errorf("%s: %v", name, err)
		}
		sent[name] = len(names)
	}
	if want := map[string]int{oldPairedNotes: 1, oldPairedVotes: 1, oldPairedLinks: 1, notes: 1, votes: 1, links: 1}; !reflect.DeepEqual(sent, want) {
		t.Errorf("the walk holds the writes %v, want each at its old address and at its new one: %v", sent, want)
	}
	for name, words := range map[string]string{votes: "in the table projects one write leaves\n", links: "answered 422 "} {
		if !slices.ContainsFunc(reported[name], func(problem string) bool { return strings.Contains(problem, words) }) {
			t.Errorf("%s is reported as %q, want a problem that says %q", name, reported[name], words)
		}
		delete(reported, name)
	}
	if len(reported) > 0 {
		t.Errorf("the walk reports %q of writes that land once and are one write at both addresses, want nothing", reported)
	}
}

// A step for a case beside its old address states the path there, and only such a step does. Where none
// is sent, the walk stops: a request that is built from the row repeats a fault of the row.
func TestTheWalkOfTheKeyedWritesAsksForTheOldPathOfACase(t *testing.T) {
	t.Parallel()
	served := []core.ApiRouteForTest{}
	for _, row := range keyedPairs(nil) {
		served = append(served, requestkit.MountRowForTest(row(&core.Server{}))...)
	}
	routes := (keyedTable{served: served}).routes(keyedWrite)
	at := slices.IndexFunc(routes, func(route core.ApiRouteForTest) bool {
		return apptest.RouteName(route) == "POST /api/v2"+pairedPosts+" (note)"
	})
	if at < 0 {
		t.Fatalf("the walk takes %q, want the case note beside its old address too", routeNames(routes))
	}
	table := keyedTable{served: served}
	beside := table.oldAddressOf(table.mountOf(t, routes[at]))
	if beside == nil || apptest.RouteName(*beside) != oldPairedNotes {
		t.Fatalf("the old address of the case note is %v, want %s", beside, oldPairedNotes)
	}
	unsent := func(*testing.T, core.ApiRouteForTest) *http.Request { return nil }
	for _, stated := range []struct {
		name  string
		call  keyedCall
		old   *core.ApiRouteForTest
		words string
	}{
		{"a step without the path of the old address", keyedCall{atOld: unsent}, beside, "a step states no OldPath, and the old address " + oldPairedNotes},
		{"a step with the path of an address that is gone", keyedCall{atOld: unsent, oldPath: map[string]string{"key": "TEST-1"}}, nil, "a step states an OldPath, and no old address"},
		{"a step for a case alone", keyedCall{atOld: unsent}, nil, ""},
		{"a request that no step sends", keyedCall{}, beside, ""},
	} {
		repeated, err := stated.call.repeatedAtOldAddress(t, keyedInput{name: "a step", old: stated.old}, t.Errorf)
		if repeated || (err == nil) != (stated.words == "") || err != nil && !strings.Contains(err.Error(), stated.words) {
			t.Errorf("%s: the walk says %v, want %q", stated.name, err, stated.words)
		}
	}
	restore := routes[at]
	restore.Pattern = "/api/v2/artifacts/{id}/restores"
	for _, held := range []struct {
		name     string
		route    core.ApiRouteForTest
		inputs   []keyedInput
		repeated bool
		words    string
	}{
		{"no repeat at the old address", routes[at], []keyedInput{{old: beside}}, false, "no step of the tour sends POST /api/v2" + pairedPosts + " (note), and its old address " + oldPairedNotes},
		{"a repeat there", routes[at], []keyedInput{{old: beside}}, true, ""},
		{"no old address", routes[at], []keyedInput{{}}, false, ""},
		{"a restore, which the walk repeats nowhere", restore, []keyedInput{{old: beside}}, false, "the walk holds a restore to its refusal and repeats it nowhere"},
		{"a restore without an old address", restore, []keyedInput{{}}, false, ""},
	} {
		if err := noRepeatAtOldAddress(held.route, held.inputs, held.repeated); (err == nil) != (held.words == "") || err != nil && !strings.Contains(err.Error(), held.words) {
			t.Errorf("%s: the walk says %v, want %q", held.name, err, held.words)
		}
	}
}
