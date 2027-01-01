//go:build testhooks

package routes_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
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

type keyedSends struct {
	mu       sync.Mutex
	byServer map[*core.Server][]string
}

func (sends *keyedSends) add(s *core.Server, r *http.Request) {
	sends.mu.Lock()
	defer sends.mu.Unlock()
	sends.byServer[s] = append(sends.byServer[s], r.URL.Path+" as "+r.Pattern)
}

func (sends *keyedSends) of(tour *testserver.RouteTour) []string {
	sends.mu.Lock()
	defer sends.mu.Unlock()
	return slices.Clone(sends.byServer[tour.Served.Server])
}

func keyedPosts(pattern, suffix string, by func(*core.Server) core.CaseChoice, sends *keyedSends) func(*core.Server) core.RouteRow {
	return func(s *core.Server) core.RouteRow {
		row := faultPosts()
		row.Pattern, row.By, row.Query, row.DryRun = pattern, by(s), nil, nil
		for name, countsAside := range map[string]bool{"note": false, "vote": true} {
			changeCase(&row, name, func(held *core.Case) {
				held.Takes = []string{"kind"}
				held.Entry.Pattern += suffix
				held.Entry.Handler = func(w http.ResponseWriter, r *http.Request) {
					sends.add(s, r)
					const post = `insert into comments (issue_key, author, body) values ($1, '{"kind":"user","id":"alice"}', 'A made-up post.')`
					pool, issue := s.Deps.Store.Pool, r.PathValue("key")
					if countsAside {
						if _, err := pool.Exec(context.Background(), raiseKeyedCount, issue); err != nil {
							s.WriteHandlerError(w, r, err)
							return
						}
					}
					if err := pgx.BeginFunc(r.Context(), pool, func(tx pgx.Tx) error {
						_, err := tx.Exec(r.Context(), post, issue)
						return err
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

type keyedOtherNotePost struct {
	Kind  string `json:"kind" enum:"vote"`
	Issue string `json:"issue"`
	faultNote
}

func keyedLookUp(pick func(kind string) string) core.CaseChoice {
	return core.CaseChoice{Fields: []string{"kind"}, Names: []string{"note", "vote"},
		Pick: func(_ *http.Request, sent *core.CaseFields, viewer func() (model.Viewer, error)) (string, error) {
			if _, err := viewer(); err != nil {
				return "", err
			}
			return pick(sent.Text("kind")), nil
		}}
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
// server stores, which no step's words show, and so is a request that reaches one case on two servers of
// the walk and another on the third. Each of the three gets the same requests in the same order, and the
// one whose commit fails gets each once more.
func TestAKeyedWriteThatIsACaseLandsOnceThroughARetry(t *testing.T) {
	t.Parallel()
	const posts, lookedUp, unlike = "/made-up-posts", "/made-up-posts-looked-up", "/made-up-posts-unlike"
	const notes, votes = "POST /api/v2/issues/{key}/made-up-notes", "POST /api/v2/issues/{key}/made-up-votes"
	note, vote := map[string]any{"text": "A note."}, map[string]any{"weight": 1}
	shared := map[*testserver.RouteTour]bool{}
	sends := &keyedSends{byServer: map[*core.Server][]string{}}
	var odd atomic.Pointer[core.Server]
	unlikePosts := keyedPosts(unlike, "-unlike", func(s *core.Server) core.CaseChoice {
		return keyedLookUp(func(kind string) string {
			if odd.Load() == s {
				return "vote"
			}
			return kind
		})
	}, sends)
	rows := []func(*core.Server) core.RouteRow{
		keyedPosts(posts, "", func(*core.Server) core.CaseChoice { return core.CaseChoice{Value: "kind"} }, sends),
		keyedPosts(lookedUp, "-looked-up", func(*core.Server) core.CaseChoice {
			return keyedLookUp(func(kind string) string { return kind })
		}, sends),
		func(s *core.Server) core.RouteRow {
			row := unlikePosts(s)
			row.Body.Arms["vote"] = reflect.TypeFor[keyedOtherNotePost]()
			changeCase(&row, "vote", func(held *core.Case) { held.Entry.Body = row.Cases["note"].Entry.Body })
			return row
		},
	}
	server := callerfixture.CallerServer{Public: true}
	admitted := callerAnswer{Method: http.MethodPost, Pattern: "/api/v2" + posts, Case: "note", Hooks: callerfixture.CallerSetting(server.Hooks),
		IssueCreateScope: callerServerIssueCreateScopeSetting(server), Projects: callerServerProjectsSetting(server), Caller: "personal-person", Status: http.StatusOK}
	table := keyedTable{
		steps: []testserver.TourStep{
			keyedPostStep(posts, "note", note, shared), keyedPostStep(posts, "vote", vote, shared), keyedPostStep(lookedUp, "note", note, shared),
			keyedPostStep(unlike, "note", note, shared),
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
	odd.Store(failing.tour.Served.Server)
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
	const unlikeNote = "the tour's POST /api/v2" + unlike + ": note"
	apart := "the request of " + unlikeNote + " reached " + notes + "-unlike, " + notes + "-unlike and " + votes + "-unlike on the three servers of the walk, want one case"
	if want := map[string][]string{
		notes + "-unlike":    {apart},
		votes + "-unlike":    {apart},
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
	noted, voted := "/api/v2"+posts+" as "+notes, "/api/v2"+posts+" as "+votes
	looked, one, other := "/api/v2"+lookedUp+" as "+notes+"-looked-up", "/api/v2"+unlike+" as "+notes+"-unlike", "/api/v2"+unlike+" as "+votes+"-unlike"
	for _, side := range []struct {
		name    string
		servers *keyedServers
		callers []string
		tour    []string
	}{
		{"plain", plain, []string{noted}, []string{noted, voted, looked, looked, one, one}},
		{"twin", twin, []string{noted}, []string{noted, voted, looked, looked, one, one}},
		{"failing", failing, []string{noted, noted}, []string{noted, noted, voted, voted, looked, looked, looked, other, other}},
	} {
		if got := sends.of(side.servers.callers.Tour); !slices.Equal(got, side.callers) {
			t.Errorf("the %s server of the callers' write answers %q, want %q", side.name, got, side.callers)
		}
		if got := sends.of(side.servers.tour); !slices.Equal(got, side.tour) {
			t.Errorf("the %s server of the steps answers %q, want %q", side.name, got, side.tour)
		}
	}
}

// A case that differs from the route of its old address is a write of its own to the walk. Each of the
// two is sent to its own address, and the case also by the request under the name of the old route.
func TestTheWalkOfTheKeyedWritesSendsANewFormToItsOwnAddress(t *testing.T) {
	t.Parallel()
	const old, form = "POST /api/v2/issues/{key}/made-up-votes", "POST /api/v2/made-up-posts (vote)"
	posts, served := faultPosts(), faultPosts().Cases["vote"].Entry
	posts.Query, posts.DryRun = nil, nil
	served.Refusals = append(slices.Clone(served.Refusals), apicode.Refusal{Condition: apicode.IssueMissing, Code: apicode.IssueNotFound})
	step := func(pattern string) testserver.TourStep {
		return testserver.TourStep{Method: http.MethodPost, Pattern: pattern, Status: http.StatusOK}
	}
	toTheOld, toTheNew := step("/issues/{key}/made-up-votes"), step("/made-up-posts")
	request := callerfixture.CallerRequest(func(*testing.T, *callerfixture.CallerWorld, callerfixture.CallerMount) func(*testing.T) callerfixture.CallerBuilt {
		return nil
	})
	for _, row := range []struct {
		name          string
		steps         []testserver.TourStep
		written       map[string]callerfixture.CallerRequest
		old, intoForm []string
	}{
		{"a step to each address", []testserver.TourStep{toTheOld, toTheNew}, nil, []string{"the tour's " + toTheOld.NameMethod()}, []string{"the tour's " + toTheNew.NameMethod()}},
		{"a request under the old name", nil, map[string]callerfixture.CallerRequest{old: request}, []string{"the callerWrites request as cookie"}, []string{"the callerWrites request as cookie"}},
	} {
		table := keyedTable{served: slices.Concat(requestkit.MountRowForTest(served), requestkit.MountRowForTest(posts)), steps: row.steps, written: row.written}
		routes := table.routes(keyedWrite)
		sent, at := map[string][]string{}, map[string]bool{}
		for name, inputs := range table.inputs(t, routes) {
			for _, input := range inputs {
				sent[name] = append(sent[name], input.name)
			}
		}
		for _, route := range routes {
			at[apptest.RouteName(route)] = table.mountOf(t, route).At != nil
		}
		if !slices.Equal(sent[old], row.old) || !slices.Equal(sent[form], row.intoForm) {
			t.Errorf("%s: the old route takes %q and the new form %q, want %q and %q", row.name, sent[old], sent[form], row.old, row.intoForm)
		}
		if at[old] || !at[form] {
			t.Errorf("%s: the walk sends the old route to the case: %t, and the new form to it: %t, want the new form alone", row.name, at[old], at[form])
		}
	}
}

// Where a look-up chooses the case, the walk reads it from the transactions of the request. It stops
// where it sees none, because the landing of one case proves nothing of another.
func TestTheWalkStopsWhereItCannotTellTheCaseOfARequest(t *testing.T) {
	t.Parallel()
	tour := &testserver.RouteTour{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { core.WriteJSON(w, http.StatusOK, []string{}) })}
	call := keyedCall{tour: tour, lookedUp: "POST /api/v2/issues/{key}/made-up-notes"}
	_, reached, err := call.serve(httptest.NewRequest(http.MethodPost, "/api/v2/made-up-posts", nil), "a made-up step", nil)
	if want := "the walk cannot tell which case the request of a made-up step reached: it answered 200 "; err == nil || !strings.HasPrefix(err.Error(), want) {
		t.Errorf("a request with no transaction is for the case %q with the error %v, want an error that starts %q", reached, err, want)
	}
	if err := call.caseInItsWords("a made-up dry run"); err == nil || !strings.HasPrefix(err.Error(), "a made-up dry run writes nothing, so no transaction tells the walk which case") {
		t.Errorf("a dry run whose case is looked up gives the error %v, want one that says why no walk can read its case", err)
	}
	if err := (keyedCall{}).caseInItsWords("a made-up dry run"); err != nil {
		t.Errorf("a dry run whose words choose its case gives the error %v, want none", err)
	}
}

// The words of a step that are for the case on one server of the walk and not on another end the walk
// before a request is sent, because the three servers would then not get the same ones.
func TestTheWalkHoldsItsThreeServersToOneCase(t *testing.T) {
	t.Parallel()
	plain, twin, failing := &keyedServers{}, &keyedServers{}, &keyedServers{}
	route := core.ApiRouteForTest{RouteRow: faultEntry(http.MethodPost, "/made-up-posts", faultNote{})}
	for name, other := range map[string]*keyedServers{"the second": twin, "the third": failing} {
		input := keyedInput{name: "a made-up step", make: func(_ *testing.T, servers *keyedServers) keyedCall {
			return keyedCall{chosen: servers == other}
		}}
		if _, err := holdToOneLanding(t, route, []keyedInput{input}, plain, twin, failing, t.Errorf); err == nil || !strings.HasPrefix(err.Error(), "the words of a made-up step choose the case on one server") {
			t.Errorf("a step that is for the case on %s server alone gives the error %v, want one that says so", name, err)
		}
	}
}

// What the walk knows of a route by its name holds for the case that has that name: a restore is sent
// by the steps that are refused, and the record of an asked rewrite is found by the id of its ask, which
// the address of a case takes from the query or the body.
func TestTheWalkKeepsItsExceptionsForACase(t *testing.T) {
	t.Parallel()
	row := faultPosts()
	row.Query, row.DryRun = nil, nil
	changeCase(&row, "note", func(held *core.Case) {
		held.Entry.Pattern, held.Path = "/artifacts/{id}/restores", map[string]string{"id": "issue"}
	})
	table := keyedTable{served: requestkit.MountRowForTest(row), steps: []testserver.TourStep{
		{Method: http.MethodPost, Pattern: "/made-up-posts", Name: "refused", Status: http.StatusConflict},
		{Method: http.MethodPost, Pattern: "/made-up-posts", Name: "stored", Status: http.StatusOK},
	}}
	const restore, vote = "POST /api/v2/artifacts/{id}/restores", "POST /api/v2/issues/{key}/made-up-votes"
	routes := table.routes(keyedWrite)
	sent := map[string][]string{}
	for name, inputs := range table.inputs(t, routes) {
		for _, input := range inputs {
			sent[name] = append(sent[name], input.name)
		}
	}
	refused, stored := "the tour's POST /api/v2/made-up-posts: refused", "the tour's POST /api/v2/made-up-posts: stored"
	if want := map[string][]string{restore: {refused, stored}, vote: {stored}}; !reflect.DeepEqual(sent, want) {
		t.Errorf("the steps of the cases are %q, want the refused one for the restore alone: %q", sent, want)
	}
	at := slices.IndexFunc(routes, func(route core.ApiRouteForTest) bool { return apptest.RouteName(route) == restore })
	if at < 0 {
		t.Fatalf("the walk takes %q, want %s among them", routeNames(routes), restore)
	}
	mount := table.mountOf(t, routes[at])
	for where, request := range map[string]testserver.TourRequest{
		"query": {Query: url.Values{"issue": {"an-id"}}}, "body": {Body: map[string]any{"issue": "an-id"}}, "path": {Path: map[string]string{"issue": "an-id"}},
	} {
		if id := keyedStepID(t, mount, request); id != "an-id" {
			t.Errorf("the id in the %s of a step for a case is read as %q, want an-id", where, id)
		}
	}
}
