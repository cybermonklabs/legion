//go:build testhooks

package going_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveGoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingagent"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// runLeaseTerm is goingrun's lease term, which this package cannot read.
const runLeaseTerm = 30 * time.Second

// heldDecisions stands in for the decision model. It takes each call and answers none of them,
// counts the calls it holds at once, and keeps the body of each call.
type heldDecisions struct {
	entered  chan struct{}
	inFlight atomic.Int32
	peak     atomic.Int32
	mu       sync.Mutex
	bodies   []string
}

func (h *heldDecisions) saw(words string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, body := range h.bodies {
		if strings.Contains(body, words) {
			return true
		}
	}
	return false
}

func holdDecisions(t *testing.T, served ...*api.ServerForTest) *heldDecisions {
	t.Helper()
	h := &heldDecisions{entered: make(chan struct{}, 128)}
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		h.mu.Lock()
		h.bodies = append(h.bodies, string(body))
		h.mu.Unlock()
		now := h.inFlight.Add(1)
		defer h.inFlight.Add(-1)
		for peak := h.peak.Load(); now > peak && !h.peak.CompareAndSwap(peak, now); peak = h.peak.Load() {
		}
		h.entered <- struct{}{}
		<-r.Context().Done()
	}))
	testcleanup.Add(t, provider.Close)
	for _, s := range served {
		api.ServerDepsForTest(s).Decider = core.NewDeciderForTest(core.DeciderFieldsForTest{Timeout: time.Hour, Model: agentloop.Model{ID: "jev-test", Endpoint: agentloop.Endpoint{
			Kind: agentloop.SystemOne, BaseURL: provider.URL,
			Token: func(context.Context) (string, error) { return "dispatch-test-key", nil },
		}}})
		api.ServerDepsForTest(s).ChangeWriter = apitest.ScriptedTitles("")
	}
	return h
}

// staleWire is an agent's way to its server that says each time the server refuses a request of
// the agent's for a lease that is no longer its.
type staleWire struct {
	goingagent.Wire
	stale chan struct{}
}

func (s staleWire) saw(err error) error {
	var refusal *agentwire.Error
	if errors.As(err, &refusal) && refusal.Code == apicode.AgentStaleLease.FrameName() {
		select {
		case s.stale <- struct{}{}:
		default:
		}
	}
	return err
}

func (s staleWire) Step(ctx context.Context, request agentwire.StepRequest) (agentwire.StepAnswer, error) {
	answer, err := s.Wire.Step(ctx, request)
	return answer, s.saw(err)
}

func (s staleWire) Frames(ctx context.Context, request agentwire.FramesRequest) (agentwire.FramesAnswer, error) {
	answer, err := s.Wire.Frames(ctx, request)
	return answer, s.saw(err)
}

func (s staleWire) Call(ctx context.Context, request agentwire.CallRequest) (agentwire.CallAnswer, error) {
	answer, err := s.Wire.Call(ctx, request)
	return answer, s.saw(err)
}

func (s staleWire) End(ctx context.Context, request agentwire.EndRequest) error {
	return s.saw(s.Wire.End(ctx, request))
}

func TestAStaleOwnerWritesNothing(t *testing.T) {
	t.Parallel()
	ctx, w := t.Context(), testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
	testserver.ScriptDecisions(t, w.Server, &apitest.ScriptedDecisions{Yes: []string{"op:create"}})
	prose := &apitest.HeldProse{Entered: make(chan string, 4), Release: make(chan struct{}), Titles: `{"issues":[{"title":"Test the navigation beacon"}]}`}
	api.ServerDepsForTest(w.Server).ChangeWriter = prose
	id := apitest.RunIDOf(w.Ask(t, apiMoveGoing.GoingRunInputForTest{Words: "file a beacon test for " + apitest.CommandWitnessProject, Line: "do"}))
	working, stopFirst := context.WithCancel(ctx)
	defer stopFirst()
	agent, first := testserver.AgentOf(w.Server, working)
	stale := make(chan struct{}, 1)
	agent.Instance, agent.Slots, agent.Wire = "first-owner", 1, staleWire{Wire: agent.Wire, stale: stale}
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		if err := agent.Run(working); err != nil {
			t.Errorf("the first owner's loop ended with %v", err)
		}
	}()
	testwait.Receive(t, "the first owner's prose call", prose.Entered)
	old := testserver.ReadRunLease(t, w, id)
	if old.State != "working" || old.Owner != agent.Instance || !old.Live {
		t.Fatalf("the first owner's prose call runs under %+v; want its own live lease", old)
	}

	// The prose call is held for longer than a lease term. The lease stays live only if its
	// renewal goes on beside the call: its end moves later again and again, not once.
	held, start := time.Now(), testserver.ReadRunLease(t, w, id)
	last, moves := start.Ends, 0
	for time.Since(held) < runLeaseTerm+10*time.Second {
		testwait.Span(t, time.Second, "a renewal sends no signal that a test can wait for, so the test reads the lease each second")
		lease := testserver.ReadRunLease(t, w, id)
		if !lease.Live || lease.Token != old.Token {
			t.Fatalf("%s into the held prose call the lease is %+v; want the first owner's live lease", time.Since(held).Round(time.Second), lease)
		}
		switch {
		case lease.Ends.Before(last):
			t.Fatalf("%s into the held prose call the lease ends at %s, before %s, where it ended at the last read; want each renewal to move it later",
				time.Since(held).Round(time.Second), lease.Ends, last)
		case lease.Ends.After(last):
			last, moves = lease.Ends, moves+1
		}
	}
	if moves < 2 || !last.After(start.Ends.Add(5*time.Second)) {
		t.Fatalf("in %s of the held prose call the lease end moved %d times, from %s to %s; want it moved later at least twice, as its holder renews it while the call goes on",
			runLeaseTerm+10*time.Second, moves, start.Ends, last)
	}

	// Renewal now cannot reach the database, the lease ends, and a second owner takes the run.
	blocker, err := w.Db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback(context.WithoutCancel(ctx))
	if _, err := blocker.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended('going_agent:' || $1, 0))`, "first-owner"); err != nil {
		t.Fatal(err)
	}
	testserver.EndLeases(t, w, id)
	_, second := testserver.AgentOf(w.Server, ctx)
	taken, refusal := apiMoveGoing.AgentListenerClaimForTest(second, ctx, agentwire.ClaimRequest{Instance: "second-owner"})
	if refusal != nil || taken.Run == nil || taken.Run.ID != id || taken.Run.LeaseToken == old.Token {
		t.Fatalf("the second owner takes the run: %+v, %v", taken.Run, refusal)
	}
	steps := testserver.RunCount(t, w, `select count(*) from going_run_steps where run_id = $1::uuid`, id)
	close(prose.Release)
	testwait.Receive(t, "the first owner's next request, refused for its old lease", stale)
	stopFirst()
	testwait.Receive(t, "the first owner to stop", stopped)
	if err := blocker.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	if after := testserver.RunCount(t, w, `select count(*) from going_run_steps where run_id = $1::uuid`, id); after != steps {
		t.Errorf("the first owner saved %d steps after the takeover", after-steps)
	}
	if plans := testserver.RunCount(t, w, `select count(*) from going_plans where run_id = $1::uuid`, id); plans != 0 {
		t.Errorf("the first owner saved %d plans after the takeover", plans)
	}
	if lease := testserver.ReadRunLease(t, w, id); lease.State != "working" || lease.Owner != "second-owner" || lease.Token != taken.Run.LeaseToken {
		t.Errorf("after the first owner stopped, the run is %+v; want it at work under the second owner's lease", lease)
	}

	// The same requests, sent under each lease: the old one is refused, the current one is taken.
	next := testserver.RunCount(t, w, `select coalesce(max(step), 0) + 1 from going_run_steps where run_id = $1::uuid`, id)
	step := agentwire.StepRequest{Run: id, LeaseToken: old.Token, Step: next, Kind: agentwire.StepModel, Body: json.RawMessage(`{}`), Note: "Late"}
	read := agentwire.CallRequest{Run: id, LeaseToken: old.Token, Step: next + 1, Call: 1, Kind: agentwire.KindRoute, Tool: agentwire.ToolDispatch,
		Arguments: json.RawMessage(`{"method":"GET","path":"/api/v2/me"}`)}
	if _, refusal := apiMoveGoing.AgentListenerStepForTest(first, ctx, step); refusal == nil || refusal.Code != apicode.AgentStaleLease.FrameName() {
		t.Errorf("a step under the old lease is answered %v; want %s", refusal, apicode.AgentStaleLease.FrameName())
	}
	if _, refusal := apiMoveGoing.AgentListenerCallForTest(first, ctx, read); refusal == nil || refusal.Code != apicode.AgentStaleLease.FrameName() {
		t.Errorf("a call under the old lease is answered %v; want %s", refusal, apicode.AgentStaleLease.FrameName())
	}
	step.LeaseToken, read.LeaseToken = taken.Run.LeaseToken, taken.Run.LeaseToken
	if _, refusal := apiMoveGoing.AgentListenerStepForTest(second, ctx, step); refusal != nil {
		t.Errorf("a step under the current lease is refused: %v", refusal)
	}
	if answer, refusal := apiMoveGoing.AgentListenerCallForTest(second, ctx, read); refusal != nil || answer.Status != http.StatusOK {
		t.Errorf("a call under the current lease is answered %d, %v; want 200", answer.Status, refusal)
	}
}

func TestAStoppedPlannerMakesEachChangeOnce(t *testing.T) {
	t.Parallel()
	titles := []string{"Paint the hull", "Check the anchor chain", "Replace the bilge pump", "Test the navigation beacon",
		"Inspect the life rafts", "Service the main engine", "Renew the harbour permit"}
	const stoppedAt = 3 // the change at which the first planner stops
	for _, tc := range []struct {
		point string
		made  int // the changes made when the first planner has stopped
	}{
		{"before a write", stoppedAt - 1},
		{"during a write", stoppedAt - 1},
		{"after a write's commit", stoppedAt},
	} {
		t.Run(tc.point, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
			var changes []agentwire.PlanChange
			for _, title := range titles {
				changes = append(changes, apitest.CommandCall(t, http.MethodPost, "/api/v2/issues", map[string]any{
					"project": apitest.CommandWitnessProject, "title": title}))
			}
			path, _ := w.Propose(t, "file the ship's work", changes...)
			id := apitest.RunIDOf(path)
			plan := w.ReadPlan(t, path)
			var ticks []apitest.CommandTick
			for _, row := range plan.Rows {
				ticks = append(ticks, apitest.CommandTick{Row: row.Number, Tick: true})
			}
			apitest.RequireCommandStatus(t, "approve the seven changes", w.Review(t, path, plan, ticks...), http.StatusOK)

			process, crash := context.WithCancel(t.Context())
			defer crash()
			lost := core.ErrorBodyForTest{Code: apicode.InternalError.Name(), Error: "internal server error"}
			routes, writes, stopping := testserver.GoingWritesOf(w.Server).Handler(), new(atomic.Int32), http.NewServeMux()
			stopping.HandleFunc("/", func(out http.ResponseWriter, r *http.Request) {
				if writes.Add(1) != stoppedAt {
					routes.ServeHTTP(out, r)
					return
				}
				switch tc.point {
				case "before a write":
					crash()
					core.WriteJSON(out, http.StatusInternalServerError, lost)
				case "during a write":
					routes.ServeHTTP(out, r) // waits in the issue's insert until the crash ends its request
				default:
					routes.ServeHTTP(httptest.NewRecorder(), r)
					crash()
					core.WriteJSON(out, http.StatusInternalServerError, lost)
				}
			})
			testserver.GoingWritesOf(w.Server).Put(stopping)
			const holdKey = 1588018
			var blocker interface{ Rollback(context.Context) error }
			if tc.point == "during a write" {
				apitest.SeedExec(t, w.Db, "hold the third change's insert", `create function hold_third_change() returns trigger language plpgsql as $$
					begin
						if new.title = '`+titles[stoppedAt-1]+`' then perform pg_advisory_xact_lock(`+fmt.Sprint(holdKey)+`); end if;
						return new;
					end $$;
					create trigger hold_third_change before insert on issues for each row execute function hold_third_change()`)
				held, err := w.Db.Pool.Begin(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				defer held.Rollback(context.WithoutCancel(t.Context()))
				if _, err := held.Exec(t.Context(), `select pg_advisory_xact_lock($1)`, holdKey); err != nil {
					t.Fatal(err)
				}
				blocker = held
			}

			agent, first := testserver.AgentOf(w.Server, process)
			agent.Instance, agent.RowTime = "first-owner", time.Hour
			claim, refusal := apiMoveGoing.AgentListenerClaimForTest(first, process, agentwire.ClaimRequest{Instance: agent.Instance})
			if refusal != nil || claim.Run == nil || claim.Run.ID != id {
				t.Fatalf("the first planner claims the approved run: %+v, %v", claim.Run, refusal)
			}
			stopped := make(chan struct{})
			go func() {
				defer close(stopped)
				agent.Work(process, *claim.Run)
			}()
			if blocker != nil {
				testwait.Until(t, "the third change to wait inside its transaction", func() (int, bool) {
					waiting := testserver.RunCount(t, w, `select count(*) from pg_locks where locktype = 'advisory' and not granted and objid = $1
						and database = (select oid from pg_database where datname = current_database())`, holdKey)
					return waiting, waiting == 1
				})
				crash()
			}
			testwait.Receive(t, "the first planner to stop", stopped)
			if blocker != nil {
				if err := blocker.Rollback(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			made := func() map[string]int {
				counts := map[string]int{}
				for _, issue := range w.Issues(t) {
					counts[issue.Title]++
				}
				return counts
			}
			before := made()
			for at, title := range titles {
				if want := min(1, max(0, tc.made-at)); before[title] != want {
					t.Fatalf("when the first planner stopped, %q was made %d times, want %d", title, before[title], want)
				}
			}
			if lease := testserver.ReadRunLease(t, w, id); lease.State != "working" || lease.Owner != "first-owner" {
				t.Fatalf("the stopped planner left the run %+v; want it at work under the first planner's lease", lease)
			}

			testserver.EndLeases(t, w, id)
			w.PlannerCarriesOut(t, time.Hour)
			done := w.Reaches(t, path, "done")
			w.RequireRowsDone(t, done, len(titles))
			after, keys := made(), map[string]bool{}
			for _, title := range titles {
				if after[title] != 1 {
					t.Errorf("%q was made %d times, want once", title, after[title])
				}
			}
			for _, row := range done.Plan.Rows {
				keys[row.Created] = row.Created != ""
			}
			if len(keys) != len(titles) {
				t.Errorf("the seven changes name %d made issues, want seven: %v", len(keys), keys)
			}
			if landed := testserver.RunCount(t, w, `select count(*) from going_plan_landings where run_id = $1::uuid and effect is not null`, id); landed != len(titles) {
				t.Errorf("the run kept %d written changes, want %d", landed, len(titles))
			}
		})
	}
}

func TestEachBoundOfABackgroundRun(t *testing.T) {
	t.Parallel()
	// R16's numbers. The test names them itself, so that a change of the code's constants fails it.
	const specRunPlaces, specCallSlots, testHold = 4, 16, 3 * time.Second
	started := func(t *testing.T, mux http.Handler, login string) {
		t.Helper()
		res := apitest.DispatchRequest(t, mux, http.MethodPost, apitest.CommandBarRuns, apiMoveGoing.GoingRunInputForTest{Words: "tidy the ferry work", Line: "do"}, login)
		apitest.RequireCommandStatus(t, "start a run for "+login, res, http.StatusCreated)
	}
	twoServers := func(t *testing.T, logins ...string) (http.Handler, testserver.CommandWitness, *heldDecisions, []*api.ServerForTest) {
		t.Helper()
		mux, db, _, one := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
		_, _, _, two := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: db})
		apitest.SeedPeople(t, db, logins...)
		model := holdDecisions(t, one, two)
		slow := func(_ *goingagent.Agent, a *apiMoveGoing.AgentListener) {
			(*apiMoveGoing.AgentListenerDecisionTimeForTest(a)) = time.Hour
		}
		named := func(instance string) func(*goingagent.Agent, *apiMoveGoing.AgentListener) {
			return func(agent *goingagent.Agent, _ *apiMoveGoing.AgentListener) { agent.Instance = instance }
		}
		testserver.RunPlanner(t, one, slow, named("planner-one"))
		testserver.RunPlanner(t, two, slow, named("planner-two"))
		return mux, testserver.CommandWitness{Db: db, Server: one}, model, []*api.ServerForTest{one, two}
	}
	working := func(t *testing.T, w testserver.CommandWitness, by string) map[string]int {
		t.Helper()
		rows, err := w.Db.Pool.Query(t.Context(), `select `+by+`, count(*) from going_runs
			where state = 'working' and lease_ends_at > clock_timestamp() group by 1`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		counts := map[string]int{}
		for rows.Next() {
			var key string
			var n int
			if err := rows.Scan(&key, &n); err != nil {
				t.Fatal(err)
			}
			counts[key] = n
		}
		return counts
	}
	// settle waits for the calls that the runs at work make, and then for a span with no further
	// call. Each wake sends a planner that waits for its claim back to the database at once, so
	// the span does not pass only because a planner still sleeps in its claim wait.
	settle := func(t *testing.T, model *heldDecisions, servers []*api.ServerForTest, calls int) {
		t.Helper()
		for range calls {
			testwait.Receive(t, "a run's decision call", model.entered)
		}
		for _, s := range servers {
			api.ServerGoingRunEventsForTest(s).Wake()
		}
		testwait.Quiet(t, "another decision call", model.entered, 3*time.Second,
			"a run that waits for a place makes no call, so only its absence over a span shows it waits")
	}

	t.Run("one person's runs", func(t *testing.T) {
		t.Parallel()
		const alice = "alice@bounds.example"
		mux, w, model, servers := twoServers(t, alice)
		for range 5 {
			started(t, mux, alice)
		}
		settle(t, model, servers, 3)
		if got := working(t, w, "author_login")[alice]; got != 3 {
			t.Fatalf("on two servers %d of one person's 5 runs work, want 3", got)
		}
		for range 18 {
			started(t, mux, alice)
		}
		if queued := testserver.RunCount(t, w, `select count(*) from going_runs where author_login = $1 and state = 'queued'`, alice); queued != 20 {
			t.Fatalf("the person has %d queued runs, want 20", queued)
		}
		refused := apitest.DispatchRequest(t, mux, http.MethodPost, apitest.CommandBarRuns, apiMoveGoing.GoingRunInputForTest{Words: "tidy the ferry work", Line: "do"}, alice)
		if refused.Code != http.StatusTooManyRequests || !strings.Contains(refused.Body.String(), apicode.GoingRunQueueFull.Name()) {
			t.Fatalf("the 21st queued run is answered %d %s; want 429 %s", refused.Code, refused.Body, apicode.GoingRunQueueFull.Name())
		}
	})

	t.Run("each server's runs", func(t *testing.T) {
		t.Parallel()
		var people []string
		for i := range 6 {
			people = append(people, fmt.Sprintf("person-%d@bounds.example", i))
		}
		mux, w, model, servers := twoServers(t, people...)
		for _, login := range people {
			started(t, mux, login)
			started(t, mux, login)
		}
		settle(t, model, servers, 2*specRunPlaces)
		by := working(t, w, "lease_owner")
		if len(by) != 2 {
			t.Fatalf("the runs work on %d servers, want 2: %v", len(by), by)
		}
		for owner, n := range by {
			if n != specRunPlaces {
				t.Errorf("server %s works on %d runs, want %d", owner, n, specRunPlaces)
			}
		}
	})

	t.Run("a run with no time limit", func(t *testing.T) {
		t.Parallel()
		for _, held := range []string{"a decision call", "a prose call"} {
			t.Run(held, func(t *testing.T) {
				t.Parallel()
				w := testserver.NewCommandWitness(t)
				issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
				titles := `{"issues":[{"title":"Test the navigation beacon"}]}`
				answers := apitest.ScriptedDecisions{Yes: []string{"op:create"}, Picks: map[string]string{"project:$0": apitest.CommandWitnessProject}}
				release, entered := make(chan struct{}), make(chan struct{}, 4)
				prose := &apitest.HeldProse{Entered: make(chan string, 4), Release: release, Titles: titles}
				if held == "a decision call" {
					hold := answers
					hold.Held, hold.Left, hold.Release, hold.HoldOn = entered, make(chan struct{}), release, `"op:create"`
					testserver.ScriptDecisions(t, w.Server, &hold)
					api.ServerDepsForTest(w.Server).ChangeWriter = apitest.ScriptedTitles(titles)
				} else {
					testserver.ScriptDecisions(t, w.Server, &answers)
					api.ServerDepsForTest(w.Server).ChangeWriter = prose
				}
				testserver.RunPlanner(t, w.Server, func(_ *goingagent.Agent, a *apiMoveGoing.AgentListener) {
					(*apiMoveGoing.AgentListenerDecisionTimeForTest(a)) = time.Hour
				})
				path := w.Ask(t, apiMoveGoing.GoingRunInputForTest{Words: "file a beacon test like " + issue + " for " + apitest.CommandWitnessProject, Line: "do"})
				id := apitest.RunIDOf(path)
				if held == "a decision call" {
					testwait.Receive(t, "the held decision call", entered)
				} else {
					testwait.Receive(t, "the held prose call", prose.Entered)
				}
				before := testserver.ReadRunLease(t, w, id)
				facts.Exec(t, w.Db.Pool, `update going_runs set created_at = created_at - interval '1 day' where id = $1::uuid`, id)
				testwait.Span(t, testHold, "a run that goes on working sends no signal that a test can wait for")
				testwait.Until(t, "the run's holder to renew its lease", func() (string, bool) {
					api.ServerGoingRunEventsForTest(w.Server).Wake()
					lease := testserver.ReadRunLease(t, w, id)
					return fmt.Sprintf("%+v", lease), lease.Ends.After(before.Ends)
				})
				if err := goingrun.Recover(t.Context(), api.ServerDepsForTest(w.Server).Store.Pool); err != nil {
					t.Fatal(err)
				}
				if lease := testserver.ReadRunLease(t, w, id); lease.State != "working" || !lease.Live || lease.Token != before.Token || lease.Kills != 0 {
					t.Fatalf("a run asked a day ago and held in %s for %s is %+v; want it working on its lease %s, never taken up or stopped", held, testHold, lease, before.Token)
				}
				if prose.Bounded.Load() {
					t.Fatal("the prose call of a run worked under a deadline of the run's; want no time limit on a run")
				}
				close(release)
				if plan := w.Reaches(t, path, "waiting").Plan; plan == nil || len(plan.Rows) == 0 {
					t.Fatalf("the run held in %s planned %+v once it was released; want the new issue", held, plan)
				}
			})
		}
	})

	t.Run("calls at once", func(t *testing.T) {
		t.Parallel()
		var people []string
		for i := range 7 {
			people = append(people, fmt.Sprintf("caller-%d@bounds.example", i))
		}
		mux, db, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
		apitest.SeedPeople(t, db, people...)
		model := holdDecisions(t, served)
		w := testserver.CommandWitness{Db: db, Server: served}
		planner := testserver.RunPlanner(t, served, func(agent *goingagent.Agent, a *apiMoveGoing.AgentListener) {
			(*apiMoveGoing.AgentListenerDecisionTimeForTest(a)), agent.Slots = time.Hour, 20
			apiMoveGoing.AgentListenerLeaseSlotsForTest(a).Store(20)
		})
		type begun struct{ id, login string }
		byWords := map[string]begun{}
		for _, login := range people {
			for part := range 3 {
				words := fmt.Sprintf("tidy the ferry work of %s part %d", login, part)
				res := apitest.DispatchRequest(t, mux, http.MethodPost, apitest.CommandBarRuns, apiMoveGoing.GoingRunInputForTest{Words: words, Line: "do"}, login)
				apitest.RequireCommandStatus(t, "start a run for "+login, res, http.StatusCreated)
				byWords[words] = begun{id: apitest.DecodeBody[struct{ ID string }](t, res).ID, login: login}
			}
		}
		settle(t, model, []*api.ServerForTest{served}, specCallSlots)
		if peak, slots := model.peak.Load(), len(apiMoveGoing.AgentListenerSlotsForTest(planner)); peak != specCallSlots || slots != specCallSlots {
			t.Fatalf("%d decision calls ran at once and %d call slots are in use, want %d", peak, slots, specCallSlots)
		}
		if runs := working(t, w, "lease_owner"); len(runs) != 1 || sumOf(runs) != 20 {
			t.Fatalf("the server works on %v runs, want 20 in its 20 places, 4 of them waiting for a call slot", runs)
		}

		var calling begun
		for words, run := range byWords {
			if model.saw(words) {
				calling = run
				break
			}
		}
		if calling.id == "" {
			t.Fatal("no held decision call names the words of a run, so no run can be stopped in its call")
		}
		apitest.RequireCommandStatus(t, "stop a run in its decision call",
			apitest.DispatchRequest(t, mux, http.MethodPut, apitest.CommandBarRuns+"/"+calling.id+"/state", map[string]string{"state": "stopped"}, calling.login), http.StatusOK)
		testwait.Receive(t, "the 17th decision call, once the stopped run gives its call slot back", model.entered)
		api.ServerGoingRunEventsForTest(served).Wake()
		testwait.Quiet(t, "an 18th decision call", model.entered, 3*time.Second,
			"a run that waits for a call slot makes no call, so only its absence over a span shows it waits")
		if calls, slots := model.inFlight.Load(), len(apiMoveGoing.AgentListenerSlotsForTest(planner)); calls != specCallSlots || slots != specCallSlots {
			t.Fatalf("after one of %d calls stopped, %d decision calls run and %d call slots are in use, want %d", specCallSlots, calls, slots, specCallSlots)
		}
		if ended := testserver.RunCount(t, w, `select count(*) from going_runs where state not in ('queued', 'working') and id <> $1::uuid`, calling.id); ended != 0 {
			t.Fatalf("%d runs that waited for a call slot ended, want each to wait for its slot", ended)
		}
	})

	t.Run("Continue after a bound", func(t *testing.T) {
		t.Parallel()
		const fastCalls = 6
		w := testserver.NewCommandWitness(t)
		testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
		words, yes := w.ChildrenToRaise(t, 1)
		child := yes[len(yes)-1]
		var made atomic.Int64
		testserver.ScriptDecisions(t, w.Server, &apitest.ScriptedDecisions{Yes: yes, Picks: map[string]string{"priority:*": "2"}, Seen: func([]byte) { made.Add(1) }})
		api.ServerDepsForTest(w.Server).ChangeWriter = apitest.ScriptedTitles("")
		first := w.Ask(t, apiMoveGoing.GoingRunInputForTest{Words: words, Line: "do", Level: "fast"})
		setRunCalls(t, w, apitest.RunIDOf(first), fastCalls-2)
		testserver.RunPlanner(t, w.Server)
		testserver.RequireStoppedAtBound(t, w, w.Settled(t, first), "CALL_BUDGET")
		if got := made.Load(); got != 2 {
			t.Fatalf("a fast run with 2 of its %d calls left made %d decisions, want 2", fastCalls, got)
		}
		made.Store(0)
		next := w.Ask(t, apiMoveGoing.GoingRunInputForTest{Words: words, Line: "do", Level: "fast", Continues: apitest.RunIDOf(first)})
		plan := w.Reaches(t, next, "waiting").Plan
		if plan == nil || len(plan.Rows) != 1 || plan.Rows[0].Item != child || !strings.Contains(string(plan.Rows[0].After), "2") {
			t.Fatalf("the run that Continue started planned %+v, want %s raised to priority 2", plan, child)
		}
		if used := testserver.RunUsedOf(t, w, apitest.RunIDOf(next)); used.Calls == 0 || used.Calls != int(made.Load()) {
			t.Fatalf("the run that Continue started holds %d model calls, want the %d decisions it made itself, not the %d the first run spent", used.Calls, made.Load(), fastCalls)
		}
	})
}

func sumOf(counts map[string]int) int {
	total := 0
	for _, n := range counts {
		total += n
	}
	return total
}
