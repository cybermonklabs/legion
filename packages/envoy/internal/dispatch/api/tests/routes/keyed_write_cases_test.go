//go:build testhooks

package routes_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/apptest/callerfixture"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func routeNames(routes []core.ApiRouteForTest) []string {
	names := make([]string, len(routes))
	for at, route := range routes {
		names[at] = apptest.RouteName(route)
	}
	return names
}

// The walks of the keyed writes and of the keyed computations take each case of an address by the name
// of its entry, and not the address, which states neither what a case stores nor whether it takes a key.
func TestTheWalkOfTheKeyedWritesTakesEachCase(t *testing.T) {
	t.Parallel()
	table := keyedTable{served: append(testserver.MadeUpRoutes(), requestkit.MountRowForTest(faultPosts())...)}
	for route := range core.AnsweringRoutes(table.served) {
		route.StoresNothing = route.Kind == core.KindComputationForAPI
	}
	for _, class := range []struct {
		name string
		of   func(core.ApiRouteForTest) bool
		want []string
	}{
		{"writes", keyedWrite, []string{testserver.MadeUpWritingOfAnIssue, testserver.MadeUpWritingOfMine,
			"POST /api/v2/issues/{key}/made-up-notes", "POST /api/v2/issues/{key}/made-up-votes"}},
		{"computations", keyedComputation, []string{"POST /api/v2/issues/{key}/made-up-notes/dry-run"}},
	} {
		if names := routeNames(table.routes(class.of)); !slices.Equal(names, class.want) {
			t.Errorf("the walk of the keyed %s takes %q, want each case: %q", class.name, names, class.want)
		}
	}
}

const raiseKeyedCount = `update projects set last_seq = last_seq + 1 where key = (select project_key from issues where key = $1)`

func keyedPosts(pattern, suffix string, by core.CaseChoice, reached *sync.Map) func(*core.Server) core.RouteRow {
	return func(s *core.Server) core.RouteRow {
		row := faultPosts()
		row.Pattern, row.By, row.Query, row.DryRun = pattern, by, nil, nil
		for name, countsAside := range map[string]bool{"note": false, "vote": true} {
			changeCase(&row, name, func(held *core.Case) {
				held.Takes = []string{"kind"}
				held.Entry.Pattern += suffix
				held.Entry.Handler = func(w http.ResponseWriter, r *http.Request) {
					reached.Store(r.URL.Path+" as "+r.Pattern, true)
					const post = `insert into comments (issue_key, author, body) values ($1, '{"kind":"user","id":"alice"}', 'A made-up post.')`
					pool, issue := s.Deps.Store.Pool, r.PathValue("key")
					if countsAside {
						if _, err := pool.Exec(context.Background(), raiseKeyedCount, issue); err != nil {
							s.WriteHandlerError(w, r, err)
							return
						}
					}
					if err := pgx.BeginFunc(r.Context(), pool, func(tx pgx.Tx) error {
						if _, err := tx.Exec(r.Context(), post, issue); err != nil {
							return err
						}
						return core.HandOver(w, r, tx, core.WriteAnswer{Status: http.StatusOK, Body: []string{}})
					}); err != nil {
						s.WriteHandlerError(w, r, err)
						return
					}
					core.WriteJSON(w, http.StatusOK, []string{})
				}
			})
		}
		return row
	}
}

func keyedPostStep(pattern, kind string, body map[string]any, shared map[*testserver.RouteTour]bool) testserver.TourStep {
	return testserver.TourStep{Method: http.MethodPost, Pattern: pattern, Name: kind, Status: http.StatusOK,
		Setup: func(t *testing.T, tour *testserver.RouteTour) testserver.TourRequest {
			t.Helper()
			if !shared[tour] {
				tour.ShareCommentIssue(t)
				shared[tour] = true
			}
			issue := tour.CommentIssue(t).Key
			if _, err := tour.Database.Pool.Exec(t.Context(), raiseKeyedCount, issue); err != nil {
				t.Fatalf("raise the count of the project of %s: %v", issue, err)
			}
			sent := map[string]any{"kind": kind, "issue": issue}
			maps.Copy(sent, body)
			return testserver.TourRequest{As: testserver.TourPerson("alice"), Body: sent}
		}}
}

// A keyed write that is a case is sent to the address of its route, by the steps and the callers' write
// that are for that case, and is held there to one landing. A case whose repeat raises the count of its
// project again is reported, although the set-up of each step on a server raises that count too.
// A case that no request reaches is reported, also where the route's own function chooses by what the
// server stores, which no step's words show.
func TestAKeyedWriteThatIsACaseLandsOnceThroughARetry(t *testing.T) {
	t.Parallel()
	const posts, lookedUp = "/made-up-posts", "/made-up-posts-looked-up"
	const notes, votes = "POST /api/v2/issues/{key}/made-up-notes", "POST /api/v2/issues/{key}/made-up-votes"
	note, vote := map[string]any{"text": "A note."}, map[string]any{"weight": 1}
	shared := map[*testserver.RouteTour]bool{}
	var reached sync.Map
	rows := []func(*core.Server) core.RouteRow{
		keyedPosts(posts, "", core.CaseChoice{Value: "kind"}, &reached),
		keyedPosts(lookedUp, "-looked-up", core.CaseChoice{Fields: []string{"kind"}, Names: []string{"note", "vote"},
			Pick: func(_ *http.Request, sent *core.CaseFields, viewer func() (model.Viewer, error)) (string, error) {
				if _, err := viewer(); err != nil {
					return "", err
				}
				return sent.Text("kind"), nil
			}}, &reached),
	}
	server := callerfixture.CallerServer{Public: true}
	admitted := callerAnswer{Method: http.MethodPost, Pattern: "/api/v2" + posts, Case: "note", Hooks: callerfixture.CallerSetting(server.Hooks),
		IssueCreateScope: callerServerIssueCreateScopeSetting(server), Projects: callerServerProjectsSetting(server), Caller: "personal-person", Status: http.StatusOK}
	table := keyedTable{
		steps: []testserver.TourStep{
			keyedPostStep(posts, "note", note, shared), keyedPostStep(posts, "vote", vote, shared), keyedPostStep(lookedUp, "note", note, shared),
		},
		written: map[string]callerfixture.CallerRequest{
			notes: func(_ *testing.T, w *callerfixture.CallerWorld, mount callerfixture.CallerMount) func(*testing.T) callerfixture.CallerBuilt {
				return w.WritesBuild(mount, func(t *testing.T) callerfixture.CallerSend {
					return callerfixture.CallerSend{Method: http.MethodPost, Target: "/api/v2/issues/" + w.Tour.Issue(t).Key + "/made-up-notes", Body: note}
				})
			},
		},
		answers: map[callerRow]callerAnswer{admitted.row(): admitted},
	}
	for _, row := range rows {
		table.served = append(table.served, requestkit.MountRowForTest(row(&core.Server{}))...)
	}
	plain, twin, failing := &keyedServers{beside: rows}, &keyedServers{beside: rows}, &keyedServers{beside: rows}
	routes := table.routes(keyedWrite)
	inputs := table.inputs(t, routes, plain, twin, failing)
	sent, reported := map[string][]string{}, map[string][]string{}
	for _, route := range routes {
		name := apptest.RouteName(route)
		names, err := holdToOneLanding(t, route, inputs[name], plain, twin, failing, func(format string, args ...any) {
			reported[name] = append(reported[name], fmt.Sprintf(format, args...))
		})
		if err != nil {
			names = []string{err.Error()}
		}
		sent[name] = names
	}
	if want := map[string][]string{
		notes:                {"the callerWrites request as personal-person", "the tour's POST /api/v2" + posts + ": note"},
		votes:                {"the tour's POST /api/v2" + posts + ": vote"},
		notes + "-looked-up": {"the tour's POST /api/v2" + lookedUp + ": note"},
		votes + "-looked-up": {"no step of the tour that succeeds and no request of callerWrites sends " + votes + "-looked-up, so nothing holds it to a retry"},
	}; !reflect.DeepEqual(sent, want) {
		t.Errorf("the walk sends the cases %q, want %q", sent, want)
	}
	again := "the tour's POST /api/v2" + posts + ": vote: in the table projects one write leaves\n"
	if !slices.ContainsFunc(reported[votes], func(problem string) bool { return strings.HasPrefix(problem, again) }) {
		t.Errorf("a case whose repeat writes again is reported as %q, want a problem that starts %q", reported[votes], again)
	}
	delete(reported, votes)
	if len(reported) > 0 {
		t.Errorf("the walk reports %q of cases that land once, want nothing", reported)
	}
	answered := map[string]bool{}
	reached.Range(func(at, _ any) bool {
		answered[at.(string)] = true
		return true
	})
	if want := map[string]bool{
		"/api/v2" + posts + " as " + notes: true, "/api/v2" + posts + " as " + votes: true, "/api/v2" + lookedUp + " as " + notes + "-looked-up": true,
	}; !maps.Equal(answered, want) {
		t.Errorf("the requests of the walk are answered at %v, want %v", answered, want)
	}
}

// Where a look-up chooses the case, the walk reads it from the transactions of the request. It stops
// where it sees none, because the landing of one case proves nothing of another.
func TestTheWalkStopsWhereItCannotTellTheCaseOfARequest(t *testing.T) {
	t.Parallel()
	tour := &testserver.RouteTour{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { core.WriteJSON(w, http.StatusOK, []string{}) })}
	_, reached, err := keyedCall{tour: tour}.serveLookedUp(httptest.NewRequest(http.MethodPost, "/api/v2/made-up-posts", nil), "a made-up step")
	if want := "the walk cannot tell which case the request of a made-up step reached: it answered 200 "; err == nil || !strings.HasPrefix(err.Error(), want) {
		t.Errorf("a request with no transaction is for the case %q with the error %v, want an error that starts %q", reached, err, want)
	}
}
