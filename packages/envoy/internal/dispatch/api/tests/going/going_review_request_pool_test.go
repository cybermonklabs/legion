//go:build testhooks

package going_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// storedReviewSQL is every stored row of the run $1 and of its plans, without its times.
const storedReviewSQL = `select jsonb_agg(stored.fields order by stored.place, stored.fields)::text from (
	select 1 as place, to_jsonb(r) - '{created_at,finished_at,first_step_at,first_text_at,budget_used,lease_token,lease_owner,lease_ends_at}'::text[]
		|| jsonb_build_object('leased', r.lease_token is not null) as fields from going_runs r where r.id = $1::uuid
	union all
	select 2, to_jsonb(p) from going_plans p where p.run_id = $1::uuid
	union all
	select 3, to_jsonb(n) from going_plan_rows n where n.run_id = $1::uuid
	union all
	select 4, to_jsonb(s) - '{created_at}'::text[] from going_run_steps s where s.run_id = $1::uuid
	union all
	select 5, to_jsonb(e) - '{created_at}'::text[] from going_run_events e where e.run_id = $1::uuid) stored`

// TestAPlanIsReviewedTheSameOnTheRequestPool gives the same plan to two runs, in each state of row security, and has the one reviewed on
// the request pool and the other as the tables' owner. Both answer and store the same, also where an issue that the reviewer doesn't see
// gives the plan's issue its priority, stands between it and an issue below, or makes the move that they approve a move under a P0.
func TestAPlanIsReviewedTheSameOnTheRequestPool(t *testing.T) {
	t.Parallel()
	const reviews, public, private = "PUT " + apitest.CommandBarRuns + "/{id}/plan-review", apitest.BrokerTestProject, apitest.PrivateTestProject
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	tracer := &testserver.PoolTracer{}
	w := newGoingWorld(t, testserver.TestServerOptions{
		Tracer:   tracer,
		Register: testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, api.RegisterForTest),
	})
	limited, kind := atSignIn("who becomes a limited member", limitedLogin), "full"
	testserver.SeedMember(t, w.rig.Database, w.rig.Deps, limitedLogin, kind, public)
	outsidersToken := w.mintToken(t, w.outsider, "the outsider's token without the p0 scope", public)

	underPrivate := w.rig.Issue(t, public, "Under a private parent",
		map[string]any{"parent": w.rig.Issue(t, private, "A private parent", map[string]any{"priority": 1})})
	overPrivate := w.rig.Issue(t, public, "Over a private child", nil)
	w.rig.Issue(t, public, "Below the private child",
		map[string]any{"parent": w.rig.Issue(t, private, "A private child", map[string]any{"parent": overPrivate})})
	underPrivateP0 := w.rig.Issue(t, public, "Under a private P0",
		map[string]any{"parent": w.rig.Issue(t, private, "A private P0", map[string]any{"priority": 0})})
	elsewhere := w.rig.Issue(t, public, "Another parent", nil)
	w.rig.MakePrivate(t)

	update := func(issue string, fields map[string]any) agentwire.PlanChange {
		t.Helper()
		fields["issue"] = issue
		return agentwire.PlanChange{Tool: "dispatch_issue_update", Arguments: apitest.CommandJSON(t, fields)}
	}
	setPriority := func(priority any) func() {
		return func() {
			t.Helper()
			apitest.RequireTaken(t, "set the issue's own priority",
				w.rig.AsPerson(t, http.MethodPatch, "/api/v2/issues/"+underPrivate, map[string]any{"priority": priority}), http.StatusOK)
		}
	}
	lower := update(underPrivate, map[string]any{"priority": 3})
	closeAll := update(overPrivate, map[string]any{"status": "done", "include_children": true})
	move := update(w.openIssue, map[string]any{"parent": elsewhere})
	rename := apitest.E4Rename(t, w.openIssue, planWords)
	ticked := func(values map[string]string) map[string]any {
		return map[string]any{"decision": "approve", "rows": []apitest.CommandTick{{Row: 0, Tick: true, Values: values}}}
	}
	reject := map[string]any{"decision": "reject"}

	asOwner, onRequests := routesOffTheRequestPool(t, w, reviews), tracer.HandlersOf(t, w.rig.Served, roles.Load, reviews)
	limit := func() {
		kind = "restricted"
		testserver.SeedMember(t, w.rig.Database, w.rig.Deps, limitedLogin, kind, public)
	}
	testserver.InEachRowSecurityState(t, w.rig.Database, &roles, limit, func(state testserver.RowSecurityState) {
		for _, turn := range []struct {
			name              string
			starter, reviewer goingCaller
			about             map[string]string
			change            agentwire.PlanChange
			meanwhile         func()
			review            map[string]any
			status            int
			says              string
		}{
			{name: "approves a priority that a seen parent gives today", starter: w.member, reviewer: w.member, change: lower, review: ticked(nil), status: http.StatusOK, says: `"state":"approved"`},
			{name: "approves a priority that a hidden parent gives today", starter: w.outsider, reviewer: w.outsider, change: lower, review: ticked(nil), status: http.StatusOK, says: `"state":"approved"`},
			{name: "approves a priority that a hidden parent gives today", starter: limited, reviewer: limited, change: lower, review: ticked(nil), status: http.StatusOK, says: `"state":"approved"`},
			{name: "approves a priority that somebody changed meanwhile", starter: limited, reviewer: limited, change: lower, meanwhile: setPriority(2), review: ticked(nil), status: http.StatusOK, says: `"state":"waiting"`},
			{name: "approves the close of an issue over a hidden child", starter: w.outsider, reviewer: w.outsider, change: closeAll, review: ticked(nil), status: http.StatusOK, says: `"state":"approved"`},
			{name: "approves the close of an issue over a hidden child", starter: limited, reviewer: limited, change: closeAll, review: ticked(nil), status: http.StatusOK, says: `"state":"approved"`},
			{name: "approves another title in the private project", starter: w.member, reviewer: w.member, about: map[string]string{"project": private}, change: rename,
				review: ticked(map[string]string{"title": "Another title"}), status: http.StatusOK, says: "Another title"},
			{name: "moves an issue of a token's run under a hidden P0", starter: outsidersToken, reviewer: w.outsider, change: move,
				review: ticked(map[string]string{"parent": underPrivateP0}), status: http.StatusBadRequest, says: "GOING_PLAN_REVIEW_INPUT"},
			{name: "rejects a plan", starter: limited, reviewer: limited, change: rename, review: reject, status: http.StatusOK, says: `"state":"rejected"`},
			{name: "reviews somebody else's plan", starter: w.outsider, reviewer: w.member, change: rename, review: reject, status: http.StatusNotFound, says: "GOING_RUN_NOT_FOUND"},
			{name: "reviews the plan of their person", starter: w.member, reviewer: w.agents[0], change: rename, review: reject, status: http.StatusForbidden},
			{name: "reviews a plan of a project that they left", starter: limited, reviewer: limited, about: map[string]string{"project": private}, change: rename,
				meanwhile: func() { w.takeOff(t, limitedLogin) }, review: reject, status: http.StatusNotFound, says: "GOING_RUN_NOT_FOUND"},
		} {
			what := turn.reviewer.name + " " + turn.name + " while " + state.Name
			var answered, stored [2]string
			for at, handler := range []http.Handler{asOwner, onRequests} {
				setPriority(nil)()
				if turn.about["project"] == private && turn.starter.name == limited.name {
					testserver.SeedMember(t, w.rig.Database, w.rig.Deps, limitedLogin, kind, private)
				}
				id := w.start(t, turn.starter, turn.about, "")
				proposed, err := w.client.Call(t.Context(), agentwire.CallRequest{Run: id, LeaseToken: w.claim(t, id).LeaseToken, Step: 1, Call: 1, Kind: agentwire.KindPlan,
					Proposal: &agentwire.PlanProposal{Summary: planWords, Changes: []agentwire.PlanChange{turn.change}}})
				if err != nil || proposed.Status != http.StatusOK {
					t.Fatalf("%s, propose the plan: %d %s, %v", what, proposed.Status, proposed.Body, err)
				}
				read := turn.starter.send(t, w.rig.Handler, http.MethodGet, runPath(id)+"/plan", nil)
				apitest.RequireTaken(t, what+", read the plan", read, http.StatusOK)
				shown := apitest.DecodeBody[goingplan.Plan](t, read)
				if turn.meanwhile != nil {
					turn.meanwhile()
				}
				turn.review["plan"], turn.review["version"] = shown.Number, shown.Version
				var answer *httptest.ResponseRecorder
				send := func() {
					answer = turn.reviewer.send(t, handler, http.MethodPut, runPath(id)+"/plan-review", turn.review)
				}
				if tracer.Take(); at == 1 && turn.status != http.StatusForbidden {
					state.RequireRole(t, what, send)
					tracer.RequireHandlersOnRequests(t, what)
				} else {
					send()
				}
				if answer.Code != turn.status || !strings.Contains(answer.Body.String(), turn.says) {
					t.Errorf("%s: %d %s, want %d %s", what, answer.Code, answer.Body, turn.status, turn.says)
				}
				var version struct {
					Version string `json:"version"`
				}
				if err := json.Unmarshal(answer.Body.Bytes(), &version); err != nil {
					t.Fatalf("%s: %s: %v", what, answer.Body, err)
				}
				named := []string{id, "the run", shown.Version, "the version shown"}
				if version.Version != "" {
					named = append(named, version.Version, "the version reviewed")
				}
				unnamed := strings.NewReplacer(named...)
				answered[at] = unnamed.Replace(answer.Body.String())
				var rows string
				if err := w.rig.Database.Pool.QueryRow(t.Context(), storedReviewSQL, id).Scan(&rows); err != nil {
					t.Fatalf("%s, read what is stored: %v", what, err)
				}
				stored[at] = unnamed.Replace(rows)
				if turn.status == http.StatusOK {
					apitest.RequireTaken(t, what+", stop the run", turn.starter.send(t, w.rig.Handler, http.MethodPut, runPath(id)+"/state", stopRun), http.StatusOK)
				}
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

// hookedPreviews runs then after each preview of a suggestion, before the caller gets it.
type hookedPreviews struct {
	docs.API
	then func()
}

func (p hookedPreviews) PreviewSuggestion(ctx context.Context, artifactID, quote, replacement string, occurrence *int) (before, after, token string, err error) {
	defer p.then()
	return p.API.PreviewSuggestion(ctx, artifactID, quote, replacement, occurrence)
}

// TestAReviewStoresNoPreviewThatIsOutOfDate changes something between the preview of a plan's document and the review's transaction. The
// review previews a changed document again, three times at most, and stores nothing where the plan or what its reader sees has changed.
func TestAReviewStoresNoPreviewThatIsOutOfDate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		edits     int
		once      func(t *testing.T, w testserver.CommandWitness, path string, plan goingplan.Plan)
		status    int
		says      string
		keeps     bool
		leftState string
	}{
		{name: "the document changes once", edits: 1, status: http.StatusOK, says: `"state":"waiting"`, leftState: "waiting"},
		{name: "the document changes after each preview", edits: 3, status: http.StatusBadRequest, says: "a document changed while the plan was checked", keeps: true, leftState: "waiting"},
		{name: "the plan is rejected", once: func(t *testing.T, w testserver.CommandWitness, path string, plan goingplan.Plan) {
			apitest.RequireCommandStatus(t, "reject the plan meanwhile", apitest.DispatchRequest(t, w.Alice, http.MethodPut, path+"/plan-review",
				map[string]any{"decision": "reject", "plan": plan.Number, "version": plan.Version}, ""), http.StatusOK)
		}, status: http.StatusConflict, says: "GOING_PLAN_CHANGED", leftState: "rejected"},
		{name: "the reviewer loses the project", once: func(t *testing.T, w testserver.CommandWitness, _ string, _ goingplan.Plan) {
			apitest.SeedExec(t, w.Db, "make the project private", `update projects set visibility = 'private', owner = $1 where key = $2`,
				apitest.CommandWitnessBob, apitest.CommandWitnessProject)
		}, status: http.StatusNotFound, says: "GOING_RUN_NOT_FOUND", keeps: true, leftState: "waiting"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var roles atomic.Pointer[storetest.RequestRoles]
			roles.Store(&storetest.RequestRoles{})
			tracer := &testserver.PoolTracer{}
			w := testserver.NewHeaderCommandWitnessWithOptions(t, testserver.TestServerOptions{
				Tracer:   tracer,
				Register: testserver.BesideRequests(t, roles.Load, storetest.Request, api.RegisterForTest),
			})
			f := testserver.SeedCommandDocument(t, w)
			then := func() {}
			deps := api.ServerDepsForTest(w.Server)
			deps.Docs = hookedPreviews{deps.Docs, func() { then() }}
			path, _ := w.Propose(t, "Suggest the new opening time", f.SuggestChange(t))
			plan := w.ReadPlan(t, path)

			opening, previews := "Harbour access.", 0
			then = func() {
				previews++
				if previews <= tc.edits {
					next := fmt.Sprintf("Harbour access, notice %d.", previews)
					apitest.RequireCommandStatus(t, "Bob edits the document", apitest.DispatchRequest(t, w.Bob, http.MethodPost,
						strings.ReplaceAll(goingtools.Document, "{id}", f.Artifact)+"/edits",
						map[string]any{"ops": []map[string]string{{"op": "replace", "find": opening, "with": next}}}, ""), http.StatusOK)
					opening = next
				}
				if tc.once != nil {
					tc.once(t, w, path, plan)
				}
				tracer.Take()
			}
			review := w.Review(t, path, plan, apitest.CommandTick{Row: 0, Tick: true})
			afterWait := tracer.Take()
			then = func() {}
			if review.Code != tc.status || !strings.Contains(review.Body.String(), tc.says) {
				t.Fatalf("the review: %d %s, want %d %s", review.Code, review.Body, tc.status, tc.says)
			}
			reads := strings.Join(strings.Fields(access.VisibleProjectsSQL), " ")
			goesOn := slices.IndexFunc(afterWait, func(sent testserver.PoolStatement) bool { return sent.OnRequests })
			if goesOn < 0 || !slices.ContainsFunc(afterWait[:goesOn], func(sent testserver.PoolStatement) bool { return sent.SQL == reads }) {
				t.Errorf("after the last preview the review goes on without reading its caller again: %.300q", afterWait)
			}
			var state, version string
			if err := w.Db.Pool.QueryRow(t.Context(), `select state, version from going_plans where run_id = $1::uuid`, plan.Run).Scan(&state, &version); err != nil {
				t.Fatal(err)
			}
			if state != tc.leftState || (version == plan.Version) != tc.keeps {
				t.Errorf("the review leaves the plan %s at %s, want it %s, at the version before, %s: %t", state, version, tc.leftState, plan.Version, tc.keeps)
			}
			if tc.status != http.StatusOK {
				return
			}
			fresh := w.ReadPlan(t, path)
			var base struct{ Version int }
			if err := json.Unmarshal(fresh.Rows[0].Before, &base); err != nil || base.Version != 2 {
				t.Errorf("the plan waits with a preview of %s, %v; want one of Bob's version 2", fresh.Rows[0].Before, err)
			}
			if !strings.Contains(string(fresh.Rows[0].After), opening) {
				t.Errorf("the plan waits with the change %s, want it beside Bob's words %q", fresh.Rows[0].After, opening)
			}
			approved := w.Review(t, path, fresh, apitest.CommandTick{Row: 0, Tick: true})
			if approved.Code != http.StatusOK || !strings.Contains(approved.Body.String(), `"state":"approved"`) {
				t.Errorf("approve the preview of Bob's text: %d %s, want it approved", approved.Code, approved.Body)
			}
		})
	}
}
