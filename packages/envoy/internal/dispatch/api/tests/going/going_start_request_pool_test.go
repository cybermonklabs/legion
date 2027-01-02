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

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// storedRunSQL is every row that the start of the run $1 stores, without its ids and its times. $2 is the run that it follows.
const storedRunSQL = `select replace(replace(jsonb_agg(stored.fields order by stored.place, stored.fields)::text, $1::text, 'the run'), $2::text, 'the run before') from (
	select 1 as place, to_jsonb(r) - '{created_at}'::text[] as fields from going_runs r where r.id = $1::text::uuid
	union all
	select 2, to_jsonb(g) - '{granted_at}'::text[] from going_run_grants g where g.run_id = $1::text::uuid
	union all
	select 3, to_jsonb(n) - '{made_at,attributes}'::text[] from graph_nodes n where n.kind = 'interaction' and n.id = $1::text
	union all
	select 4, to_jsonb(t) - '{seq,at}'::text[] from graph_tuples t where t.from_kind = 'interaction' and t.from_id = $1::text) stored`

// TestARunStartsTheSameOnTheRequestPool has each asker start one run on the request pool and one as the tables' owner, in each state of
// row security. Both answer and store the same, and both refuse a project, an issue or an earlier run that the asker doesn't see, as they
// refuse a follow-up of a run that already has one, which the asker no longer sees.
func TestARunStartsTheSameOnTheRequestPool(t *testing.T) {
	t.Parallel()
	const starts, public, private = "POST " + apitest.CommandBarRuns, apitest.BrokerTestProject, apitest.PrivateTestProject
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	tracer := &testserver.PoolTracer{}
	w := newGoingWorld(t, testserver.TestServerOptions{
		Tracer:   tracer,
		Register: testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, api.RegisterForTest),
	})
	leaver, kind := atSignIn("who leaves the private project", limitedLogin), "full"
	testserver.SeedMember(t, w.rig.Database, w.rig.Deps, limitedLogin, kind, public)
	w.rig.MakePrivate(t)
	asOwner, onRequests := routesOffTheRequestPool(t, w, starts), tracer.HandlersOf(t, w.rig.Served, roles.Load, starts)

	start := func(handler http.Handler, asker goingCaller, about map[string]string, continues, key string) *httptest.ResponseRecorder {
		t.Helper()
		request := asker.request(t, http.MethodPost, apitest.CommandBarRuns, runInput(about, continues))
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		answer := httptest.NewRecorder()
		handler.ServeHTTP(answer, request)
		return answer
	}
	ended := func(asker goingCaller, about map[string]string, continues string) string {
		t.Helper()
		id := w.start(t, asker, about, continues)
		apitest.RequireTaken(t, asker.name+" stops a run", asker.send(t, w.rig.Handler, http.MethodPut, runPath(id)+"/state", stopRun), http.StatusOK)
		return id
	}
	limit := func() {
		kind = "restricted"
		testserver.SeedMember(t, w.rig.Database, w.rig.Deps, limitedLogin, kind, public)
	}
	ofPublic, ofPrivate := map[string]string{"project": public}, map[string]string{"project": private}
	onOpen, onHidden := map[string]string{"issue": w.openIssue}, map[string]string{"issue": w.hiddenIssue}
	testserver.InEachRowSecurityState(t, w.rig.Database, &roles, limit, func(state testserver.RowSecurityState) {
		for _, turn := range []struct {
			name    string
			asker   goingCaller
			about   map[string]string
			follows func() string
			status  int
			code    string
		}{
			{name: "a run about nothing", asker: w.member, status: http.StatusCreated},
			{name: "a run of the private project", asker: w.member, about: ofPrivate, status: http.StatusCreated},
			{name: "a run on the private issue", asker: w.member, about: onHidden, status: http.StatusCreated},
			{name: "a follow-up in the private project", asker: w.member, follows: func() string { return ended(w.member, ofPrivate, "") }, status: http.StatusCreated},
			{name: "a run of the private project", asker: w.hidden, about: ofPrivate, status: http.StatusCreated},
			{name: "a run of the private project", asker: w.unlisted, about: ofPrivate, status: http.StatusNotFound, code: "PROJECT_NOT_FOUND"},
			{name: "a run of the public project", asker: w.outsider, about: ofPublic, status: http.StatusCreated},
			{name: "a run on the private issue", asker: w.outsider, about: onHidden, status: http.StatusNotFound, code: "ISSUE_NOT_FOUND"},
			{name: "a run on the public issue", asker: leaver, about: onOpen, status: http.StatusCreated},
			{name: "a run of the private project", asker: leaver, about: ofPrivate, status: http.StatusNotFound, code: "PROJECT_NOT_FOUND"},
			{name: "a follow-up of a run that they no longer see", asker: leaver, follows: func() string {
				testserver.SeedMember(t, w.rig.Database, w.rig.Deps, limitedLogin, kind, private)
				id := ended(leaver, ofPrivate, "")
				w.takeOff(t, limitedLogin)
				return id
			}, status: http.StatusNotFound, code: "GOING_RUN_NOT_FOUND"},
			{name: "a second follow-up, where they no longer see the first", asker: leaver, follows: func() string {
				testserver.SeedMember(t, w.rig.Database, w.rig.Deps, limitedLogin, kind, private)
				id := ended(leaver, ofPublic, "")
				ended(leaver, ofPrivate, id)
				w.takeOff(t, limitedLogin)
				return id
			}, status: http.StatusConflict, code: "GOING_RUN_NOT_LATEST"},
		} {
			what := turn.asker.name + " starts " + turn.name + " while " + state.Name
			var answered, stored [2]string
			for at, handler := range []http.Handler{asOwner, onRequests} {
				before, key := "", uuid.NewString()
				if turn.follows != nil {
					before = turn.follows()
				}
				var answer *httptest.ResponseRecorder
				send := func() { answer = start(handler, turn.asker, turn.about, before, key) }
				if tracer.Take(); at == 0 {
					send()
				} else {
					state.RequireRole(t, what, send)
					tracer.RequireHandlersOnRequests(t, what)
				}
				if turn.code != "" {
					apitest.RequireRefused(t, answer, turn.status, turn.code)
					answered[at] = answer.Body.String()
					continue
				}
				apitest.RequireTaken(t, what, answer, turn.status)
				apitest.RequireAnswerAgain(t, what+", repeated under its key", answer, start(handler, turn.asker, turn.about, before, key))
				fields := apitest.DecodeBody[map[string]json.RawMessage](t, answer)
				id := strings.Trim(string(fields["id"]), `"`)
				delete(fields, "created_at")
				body, err := json.Marshal(fields)
				if err != nil {
					t.Fatal(err)
				}
				answered[at] = strings.ReplaceAll(string(body), id, "the run")
				if before != "" {
					answered[at] = strings.ReplaceAll(answered[at], before, "the run before")
				}
				if err := w.rig.Database.Pool.QueryRow(t.Context(), storedRunSQL, id, before).Scan(&stored[at]); err != nil {
					t.Fatalf("%s, read what is stored: %v", what, err)
				}
				apitest.RequireTaken(t, turn.asker.name+" reads and stops the run that they started while "+state.Name,
					turn.asker.send(t, w.rig.Handler, http.MethodPut, runPath(id)+"/state", stopRun), http.StatusOK)
			}
			if answered[0] != answered[1] {
				t.Errorf("%s, the request pool answers\n%s\nwant what the tables' owner answers\n%s", what, answered[1], answered[0])
			}
			if stored[0] != stored[1] {
				t.Errorf("%s, the request pool stores\n%s\nwant what the tables' owner stores\n%s", what, stored[1], stored[0])
			}
		}
	})
}
