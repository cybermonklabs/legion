//go:build testhooks

package going_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingagent"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

func plannerRead(t *testing.T, listener *core.AgentListener, run agentwire.ClaimedRun, step int, path string) agentwire.CallAnswer {
	t.Helper()
	answer, refusal := core.AgentListenerCallForTest(listener, t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken, Step: step, Call: 1,
		Kind: agentwire.KindRoute, Tool: agentwire.ToolDispatch, Arguments: apitest.ReadCall(t, path)})
	if refusal != nil || answer.Status != http.StatusOK {
		t.Fatalf("read %s: status %d, %v", path, answer.Status, refusal)
	}
	return answer
}

func plannerModelStep(t *testing.T, listener *core.AgentListener, run agentwire.ClaimedRun, step int, body string) {
	t.Helper()
	if _, refusal := core.AgentListenerStepForTest(listener, t.Context(), agentwire.StepRequest{Run: run.ID, LeaseToken: run.LeaseToken, Step: step,
		Kind: agentwire.StepModel, Body: json.RawMessage(body), Note: "Noted what was read"}); refusal != nil {
		t.Fatalf("save model step %d: %v", step, refusal)
	}
}

func TestEveryEndCodeOfTheAgentIsOneTheServerHasWordsFor(t *testing.T) {
	t.Parallel()
	if len(goingagent.EndCodes) == 0 {
		t.Fatal("the agent names no end codes, so this test checks nothing")
	}
	for _, code := range goingagent.EndCodes {
		if words, known := core.GoingEndReasonForTest(code, "standard"); !known || words == "" {
			t.Errorf("the agent may end a run with %s, but the server has no words for it (%q, known %t), so it refuses that end", code, words, known)
		}
	}
}

func TestAPlannerModelStepIsSavedWithTheSourcesTheRunReadAndNotTheAgentsBody(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable for the winter")
	listener, run := w.PlannerLease(t, w.Alice, "what is "+issue+" about")
	plannerRead(t, listener, run, 1, "/api/v2/issues/"+issue)
	plannerModelStep(t, listener, run, 1, `{"made_from":{"project":["SMUGGLED"]},"agent":"the agent's own words"}`)
	var body string
	if err := w.Db.Pool.QueryRow(t.Context(), `select body::text from going_run_steps where run_id = $1::uuid and step = 1`, run.ID).Scan(&body); err != nil {
		t.Fatal(err)
	}
	var saved map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &saved); err != nil {
		t.Fatalf("the saved step holds %s: %v", body, err)
	}
	var madeFrom map[string][]string
	if err := json.Unmarshal(saved["made_from"], &madeFrom); err != nil {
		t.Fatalf("the saved step's sources are %s: %v", saved["made_from"], err)
	}
	if _, kept := saved["agent"]; kept || strings.Contains(body, "SMUGGLED") || !slices.Contains(madeFrom["project"], apitest.CommandWitnessProject) {
		t.Fatalf("the model step is saved as %s; want the sources the run read, project %s among them, and nothing of the agent's body", body, apitest.CommandWitnessProject)
	}
}

func TestAPlannerReadSaysWhetherItsSourcesWaitToBeSaved(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	ferry := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable for the winter")
	harbour := testserver.CreateTestIssue(t, w.Alice, "HARBOUR", "Repaint the pier")
	listener, run := w.PlannerLease(t, w.Alice, "what is "+ferry+" about")
	for at, read := range []struct {
		path, before string
		unsaved      bool
	}{
		{"/api/v2/issues/" + ferry, "", true},
		{"/api/v2/issues/" + ferry, "a model step", false},
		{"/api/v2/issues/" + harbour, "", true},
		{"/api/v2/issues/" + harbour, "", true},
		{"/api/v2/issues/" + ferry, "a model step", false},
	} {
		if read.before != "" {
			plannerModelStep(t, listener, run, at+1, `{}`)
		}
		if got := plannerRead(t, listener, run, at+2, read.path).Unsaved; got != read.unsaved {
			t.Fatalf("read %d of %s, after %q, answers unsaved %t; want %t", at+1, read.path, read.before, got, read.unsaved)
		}
	}
}

func TestTheServerHonoursANamedRefusalOnlyOnTheRunsFinalTry(t *testing.T) {
	t.Parallel()
	named := &agentwire.Error{Code: apicode.AgentCallFailed.FrameName(), Message: "the edit queue is full", Reason: apicode.EditQueueFull.Name()}
	for _, tc := range []struct {
		name        string
		kills       int
		last        bool
		named       *agentwire.Error
		state, told string
	}{
		{"a try marked last on a run another stop would not end", 0, true, named, "approved", ""},
		{"a try not marked last on the run's last stop", 2, false, named, "approved", ""},
		{"a try marked last on the run's last stop", 2, true, named, "failed", "the edit queue is full"},
		{"a try marked last on the run's last stop, with no refusal named before", 2, true, nil, "failed", core.GoingRowUnwrittenWordsForTest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Original ferry work")
			path := w.ApproveClose(t, issue)
			before := w.Issues(t)
			apitest.SeedExec(t, w.Db, "count the run's stops", `update going_runs set kills = $2 where id = $1::uuid`, strings.TrimPrefix(path, apitest.CommandBarRuns+"/"), tc.kills)
			faulty := http.NewServeMux()
			faulty.HandleFunc("/", func(out http.ResponseWriter, r *http.Request) {
				core.WriteErrorForTest(out, r, apicode.InternalError, "internal server error")
			})
			testserver.GoingWritesOf(w.Server).Put(faulty)
			_, listener := testserver.AgentOf(w.Server, t.Context())
			claim, refusal := core.AgentListenerClaimForTest(listener, t.Context(), agentwire.ClaimRequest{Instance: apitest.PlannerWitness})
			if refusal != nil || claim.Run == nil || len(claim.Run.Rows) != 1 {
				t.Fatalf("claim the approved run: %+v, %v", claim.Run, refusal)
			}
			run, row := claim.Run, claim.Run.Rows[0]
			first := 1
			for _, saved := range run.History {
				first = max(first, saved.Step+1)
			}
			_, refusal = core.AgentListenerCallForTest(listener, t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken, Step: first + row.Row, Call: 1,
				Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments, Last: tc.last, Named: tc.named})
			got := w.ReadPlan(t, path).Rows[0]
			if got.State != tc.state || got.Reason != tc.told {
				t.Fatalf("after %s the change is %s %q (refusal %v), want %s %q", tc.name, got.State, got.Reason, refusal, tc.state, tc.told)
			}
			if wantRefused := tc.state == "approved"; (refusal != nil && refusal.Code == apicode.AgentCallFailed.FrameName()) != wantRefused {
				t.Fatalf("after %s the write answers %v; want a refusal the agent may try again: %t", tc.name, refusal, wantRefused)
			}
			w.Unchanged(t, before)
		})
	}
}

func TestARenewalRefusesARunWhosePersonLostSightOfASourceItRead(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable for the winter")
	vault := testserver.CreateTestIssue(t, w.Alice, "VAULT", "Harbour code "+apitest.HarbourCode+" opens the east gate")
	listener, run := w.PlannerLease(t, w.Bob, "what is "+vault+" about")
	plannerRead(t, listener, run, 1, "/api/v2/issues/"+vault)
	renew := func(wait time.Duration) agentwire.RenewAnswer {
		t.Helper()
		waiting, cancel := context.WithTimeout(t.Context(), wait)
		defer cancel()
		answer, refusal := core.AgentListenerRenewForTest(listener, waiting, agentwire.RenewRequest{Instance: "lease-witness",
			Leases: []agentwire.Lease{{Run: run.ID, LeaseToken: run.LeaseToken}}})
		if refusal != nil && waiting.Err() == nil {
			t.Fatalf("renew the lease: %v", refusal)
		}
		return answer
	}
	if answer := renew(time.Second); len(answer.Refused) != 0 || len(answer.Renewed) != 1 {
		t.Fatalf("while bob sees %s the renewal answers %+v, want the lease renewed", vault, answer)
	}
	w.SetVisibility(t, "VAULT", model.ProjectPrivate, apitest.CommandWitnessAlice)
	refused := testwait.Until(t, "the renewal to refuse the run", func() ([]agentwire.RefusedRun, bool) {
		answer := renew(core.GoingRenewWaitForTest)
		return answer.Refused, len(answer.Refused) != 0
	})
	if len(refused) != 1 || refused[0].Run != run.ID || refused[0].Error == nil ||
		refused[0].Error.Code != apicode.AgentGrantEnded.FrameName() || refused[0].Error.Reason != core.GoingGrantSourceLostForTest {
		t.Fatalf("after bob lost VAULT the renewal refuses %+v, want run %s refused %s for %s", refused, run.ID, apicode.AgentGrantEnded.FrameName(), core.GoingGrantSourceLostForTest)
	}
}

func TestARenewalAfterATakeoverRefusesARunWhosePersonLostSightOfASourceTheFirstOwnerRead(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable for the winter")
	vault := testserver.CreateTestIssue(t, w.Alice, "VAULT", "Harbour code "+apitest.HarbourCode+" opens the east gate")
	first, run := w.PlannerLease(t, w.Bob, "what is "+vault+" about")
	plannerRead(t, first, run, 1, "/api/v2/issues/"+vault)
	plannerModelStep(t, first, run, 2, `{}`)
	w.ExpireLease(t, run.ID)
	_, second := testserver.AgentOf(w.Server, t.Context())
	const owner = "second-owner"
	if _, refusal := core.AgentListenerHelloForTest(second, t.Context(), agentwire.HelloRequest{Instance: owner}); refusal != nil {
		t.Fatalf("the second owner says hello: %v", refusal)
	}
	claim, refusal := core.AgentListenerClaimForTest(second, t.Context(), agentwire.ClaimRequest{Instance: owner})
	if refusal != nil || claim.Run == nil || claim.Run.ID != run.ID || claim.Run.LeaseToken == run.LeaseToken {
		t.Fatalf("the second owner takes the run: %+v, %v", claim.Run, refusal)
	}
	taken := *claim.Run
	renew := func(wait time.Duration) agentwire.RenewAnswer {
		t.Helper()
		waiting, cancel := context.WithTimeout(t.Context(), wait)
		defer cancel()
		answer, refusal := core.AgentListenerRenewForTest(second, waiting, agentwire.RenewRequest{Instance: owner,
			Leases: []agentwire.Lease{{Run: taken.ID, LeaseToken: taken.LeaseToken}}})
		if refusal != nil && waiting.Err() == nil {
			t.Fatalf("renew the second owner's lease: %v", refusal)
		}
		return answer
	}
	if answer := renew(time.Second); len(answer.Refused) != 0 || len(answer.Renewed) != 1 {
		t.Fatalf("while bob sees %s the second owner's renewal answers %+v, want the lease renewed", vault, answer)
	}
	w.SetVisibility(t, "VAULT", model.ProjectPrivate, apitest.CommandWitnessAlice)
	refused := testwait.Until(t, "the second owner's renewal to refuse the run", func() ([]agentwire.RefusedRun, bool) {
		answer := renew(core.GoingRenewWaitForTest)
		return answer.Refused, len(answer.Refused) != 0
	})
	if len(refused) != 1 || refused[0].Run != run.ID || refused[0].Error == nil ||
		refused[0].Error.Code != apicode.AgentGrantEnded.FrameName() || refused[0].Error.Reason != core.GoingGrantSourceLostForTest {
		t.Fatalf("after bob lost VAULT, which the first owner read, the second owner's renewal refuses %+v, want run %s refused %s for %s",
			refused, run.ID, apicode.AgentGrantEnded.FrameName(), core.GoingGrantSourceLostForTest)
	}
}

func TestAReadOnAListenerThatHoldsNoLeaseOfItsRunIsRefusedAsStale(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable for the winter")
	listener, run := w.PlannerLease(t, w.Alice, "what is "+issue+" about")
	plannerRead(t, listener, run, 1, "/api/v2/issues/"+issue)
	_, unleased := testserver.AgentOf(w.Server, t.Context())
	answer, refusal := core.AgentListenerCallForTest(unleased, t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken, Step: 2, Call: 1,
		Kind: agentwire.KindRoute, Tool: agentwire.ToolDispatch, Arguments: apitest.ReadCall(t, "/api/v2/issues/"+issue)})
	if refusal == nil || refusal.Code != apicode.AgentStaleLease.FrameName() || answer.Status != 0 || len(answer.Body) != 0 {
		t.Fatalf("while the run's lease is current, a listener that holds no lease of it answers a read %d %s, %v; want %s and no answer",
			answer.Status, answer.Body, refusal, apicode.AgentStaleLease.FrameName())
	}
	plannerRead(t, listener, run, 3, "/api/v2/issues/"+issue)
}

func TestTheStopsOfARunAgreeThatTheThirdEndsIt(t *testing.T) {
	t.Parallel()
	for _, stop := range []struct {
		name string
		make func(*testing.T, testserver.CommandWitness, *core.AgentListener, agentwire.ClaimedRun)
	}{
		{"its turn given back unfinished", func(t *testing.T, _ testserver.CommandWitness, listener *core.AgentListener, run agentwire.ClaimedRun) {
			if _, refusal := core.AgentListenerEndForTest(listener, t.Context(), agentwire.EndRequest{Run: run.ID, LeaseToken: run.LeaseToken, State: agentwire.StateUnfinished}); refusal != nil {
				t.Fatalf("give the turn back: %v", refusal)
			}
		}},
		{"a claim after its lease ran out", func(t *testing.T, w testserver.CommandWitness, listener *core.AgentListener, run agentwire.ClaimedRun) {
			w.ExpireLease(t, run.ID)
			claiming, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			if _, refusal := core.AgentListenerClaimForTest(listener, claiming, agentwire.ClaimRequest{Instance: "lease-witness-again"}); refusal != nil {
				t.Fatalf("claim again: %v", refusal)
			}
		}},
		{"its agent crashed", func(t *testing.T, _ testserver.CommandWitness, listener *core.AgentListener, _ agentwire.ClaimedRun) {
			if _, err := listener.AgentExited(t.Context(), false); err != nil {
				t.Fatalf("the agent exits: %v", err)
			}
		}},
	} {
		for kills := range 3 {
			t.Run(fmt.Sprintf("%s after %d stops", stop.name, kills), func(t *testing.T) {
				t.Parallel()
				w := testserver.NewCommandWitness(t)
				listener, run := w.PlannerLease(t, w.Alice, "what changed this week")
				apitest.SeedExec(t, w.Db, "count the run's stops", `update going_runs set kills = $2 where id = $1::uuid`, run.ID, kills)
				ends, err := goingrun.ReleaseUnfinishedEnds(t.Context(), w.Db.Pool, run.ID)
				if err != nil {
					t.Fatal(err)
				}
				stop.make(t, w, listener, run)
				var state string
				if err := w.Db.Pool.QueryRow(t.Context(), `select state from going_runs where id = $1::uuid`, run.ID).Scan(&state); err != nil {
					t.Fatal(err)
				}
				if ended := goingrun.Ended(state); ended != ends || ends != (kills == 2) {
					t.Fatalf("after %d stops, %s leaves the run %s, and giving it back says it ends the run: %t; want the run ended on the third stop alone",
						kills, stop.name, state, ends)
				}
			})
		}
	}
}
