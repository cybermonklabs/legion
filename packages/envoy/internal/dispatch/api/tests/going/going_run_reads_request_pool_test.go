//go:build testhooks

package going_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestARunIsReadAndStoppedTheSameOnTheRequestPool reads two runs with the same plan, and stops the one on the request pool and the other
// as the tables' owner, in each state of row security. The plan changes an issue whose priority comes from a parent that only the member
// sees. Both pools give the same run, plan and ending, and store the same, and both hide a run from everybody who may not see it.
func TestARunIsReadAndStoppedTheSameOnTheRequestPool(t *testing.T) {
	t.Parallel()
	const public, private = apitest.BrokerTestProject, apitest.PrivateTestProject
	routes := []string{"GET " + apitest.CommandBarRuns + "/{id}", "GET " + apitest.CommandBarRuns + "/{id}/plan", "PUT " + apitest.CommandBarRuns + "/{id}/state"}
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	tracer := &testserver.PoolTracer{}
	w := newGoingWorld(t, testserver.TestServerOptions{
		Tracer:   tracer,
		Register: testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, api.RegisterForTest),
	})
	limited, kind := atSignIn("who becomes a limited member", limitedLogin), "full"
	testserver.SeedMember(t, w.rig.Database, w.rig.Deps, limitedLogin, kind, public)
	underPrivate := w.rig.Issue(t, public, "Under a private parent",
		map[string]any{"parent": w.rig.Issue(t, private, "A private parent", map[string]any{"priority": 1})})
	w.rig.MakePrivate(t)
	asOwner, onRequests := routesOffTheRequestPool(t, w, routes...), tracer.HandlersOf(t, w.rig.Served, roles.Load, routes...)

	lower := agentwire.PlanChange{Tool: "dispatch_issue_update", Arguments: apitest.CommandJSON(t, map[string]any{"issue": underPrivate, "priority": 3})}
	propose := func(asker goingCaller, about map[string]string) string {
		t.Helper()
		id := w.start(t, asker, about, "")
		proposed, err := w.client.Call(t.Context(), agentwire.CallRequest{Run: id, LeaseToken: w.claim(t, id).LeaseToken, Step: 1, Call: 1, Kind: agentwire.KindPlan,
			Proposal: &agentwire.PlanProposal{Summary: planWords, Changes: []agentwire.PlanChange{lower}}})
		if err != nil || proposed.Status != http.StatusOK {
			t.Fatalf("%s's run proposes its plan: %d %s, %v", asker.name, proposed.Status, proposed.Body, err)
		}
		return id
	}
	land := func(asker goingCaller, id string) {
		t.Helper()
		shown := asker.send(t, w.rig.Handler, http.MethodGet, runPath(id)+"/plan", nil)
		apitest.RequireTaken(t, "read the plan to approve", shown, http.StatusOK)
		plan := apitest.DecodeBody[goingplan.Plan](t, shown)
		apitest.RequireTaken(t, asker.name+" approves the plan", asker.send(t, w.rig.Handler, http.MethodPut, runPath(id)+"/plan-review", map[string]any{
			"decision": "approve", "plan": plan.Number, "version": plan.Version, "rows": []apitest.CommandTick{{Row: 0, Tick: true}},
		}), http.StatusOK)
		apitest.ApplyCommandRows(t, w.client, id, []int{0})
	}
	limit := func() {
		kind = "restricted"
		testserver.SeedMember(t, w.rig.Database, w.rig.Deps, limitedLogin, kind, public)
	}
	testserver.InEachRowSecurityState(t, w.rig.Database, &roles, limit, func(state testserver.RowSecurityState) {
		for _, turn := range []struct {
			name          string
			asker, reader goingCaller
			about         map[string]string
			lands, leaves bool
			hidden        bool
		}{
			{name: "a run of the private project", asker: w.member, reader: w.member, about: map[string]string{"project": private}},
			{name: "a run that changed the issue", asker: w.member, reader: w.member, lands: true},
			{name: "a run under a parent that they don't see", asker: w.outsider, reader: w.outsider},
			{name: "a run under a parent that they don't see", asker: limited, reader: limited},
			{name: "a run that changed the issue", asker: limited, reader: limited, lands: true},
			{name: "a run of their token", asker: w.hidden, reader: w.hidden},
			{name: "the run of another", asker: w.member, reader: w.outsider, hidden: true},
			{name: "a run of a project that they left", asker: limited, reader: limited, about: map[string]string{"project": private}, leaves: true, hidden: true},
		} {
			what := turn.reader.name + " asks of " + turn.name + " while " + state.Name
			var stopped, stored [2]string
			for at, handler := range []http.Handler{asOwner, onRequests} {
				apitest.RequireTaken(t, "give the issue no priority of its own",
					w.rig.AsPerson(t, http.MethodPatch, "/api/v2/issues/"+underPrivate, map[string]any{"priority": nil}), http.StatusOK)
				if turn.leaves {
					testserver.SeedMember(t, w.rig.Database, w.rig.Deps, limitedLogin, kind, private)
				}
				id, key := propose(turn.asker, turn.about), uuid.NewString()
				if turn.lands {
					land(turn.asker, id)
				}
				if turn.leaves {
					w.takeOff(t, limitedLogin)
				}
				ask := func(handler http.Handler, method, path, key string, body any) *httptest.ResponseRecorder {
					t.Helper()
					request := turn.reader.request(t, method, runPath(id)+path, body)
					if body == nil {
						request.Body = http.NoBody
					} else {
						request.Header.Set(contracts.IdempotencyKeyHeader, key)
					}
					answer := httptest.NewRecorder()
					handler.ServeHTTP(answer, request)
					return answer
				}
				onPool := func(method, path, key string, body any) (answer *httptest.ResponseRecorder) {
					t.Helper()
					tracer.Take()
					if at == 0 {
						return ask(handler, method, path, key, body)
					}
					state.RequireRole(t, method+" "+path+", "+what, func() { answer = ask(handler, method, path, key, body) })
					tracer.RequireHandlersOnRequests(t, method+" "+path+", "+what)
					return answer
				}
				reads := func(when string) {
					t.Helper()
					for _, path := range []string{"", "/plan"} {
						got, want := onPool(http.MethodGet, path, "", nil), ask(asOwner, http.MethodGet, path, "", nil)
						if got.Code != want.Code || got.Body.String() != want.Body.String() || (got.Code == http.StatusNotFound) != turn.hidden {
							t.Errorf("GET %s, %s, %s: %d %s\nwant what the tables' owner answers, hidden %t: %d %s",
								path, what, when, got.Code, got.Body, turn.hidden, want.Code, want.Body)
						}
					}
				}
				reads("before its end")
				stop := onPool(http.MethodPut, "/state", key, stopRun)
				if turn.hidden {
					apitest.RequireRefused(t, stop, http.StatusNotFound, "GOING_RUN_NOT_FOUND")
				} else {
					apitest.RequireTaken(t, "stop, "+what, stop, http.StatusOK)
					apitest.RequireAnswerAgain(t, "stop, "+what+", repeated under its key", stop, ask(handler, http.MethodPut, "/state", key, stopRun))
					ended := `"state":"stopped"`
					if turn.lands {
						ended = `"undoable":true`
					}
					if !strings.Contains(stop.Body.String(), ended) {
						t.Errorf("stop, %s: %s, want %s", what, stop.Body, ended)
					}
				}
				reads("after its end")
				var version string
				stopped[at], version = withoutRun(t, stop, id)
				if turn.hidden || turn.lands {
					continue
				}
				if err := w.rig.Database.Pool.QueryRow(t.Context(), storedReviewSQL, id).Scan(&stored[at]); err != nil {
					t.Fatalf("%s, read what is stored: %v", what, err)
				}
				stored[at] = strings.NewReplacer(id, "the run", version, "the version").Replace(stored[at])
			}
			if stopped[0] != stopped[1] {
				t.Errorf("%s, the request pool answers the stop\n%s\nwant what the tables' owner answers\n%s", what, stopped[1], stopped[0])
			}
			if stored[0] != stored[1] {
				t.Errorf("%s, the request pool stores\n%s\nwant what the tables' owner stores\n%s", what, stored[1], stored[0])
			}
		}
	})
}

// withoutRun is the answer about the run id without what differs between two runs that did the same: their ids, their times and the
// version of their plan, which it gives too.
func withoutRun(t *testing.T, answer *httptest.ResponseRecorder, id string) (body, version string) {
	t.Helper()
	fields := apitest.DecodeBody[map[string]json.RawMessage](t, answer)
	for _, name := range []string{"created_at", "first_step_at", "first_text_at", "finished_at", "used"} {
		delete(fields, name)
	}
	left, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	if version = id; fields["plan"] != nil {
		version = apitest.DecodeBody[struct{ Plan goingplan.Plan }](t, answer).Plan.Version
	}
	return strings.NewReplacer(id, "the run", version, "the version").Replace(string(left)), version
}
