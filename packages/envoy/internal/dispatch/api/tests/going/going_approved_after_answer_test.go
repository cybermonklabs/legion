//go:build testhooks

package going_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestAnApprovedChangeIsMadeWhateverTheAnswerBeforeItRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, words string
		meanwhile   func(*testing.T, testserver.CommandWitness, string)
		approved    func(*testing.T, testserver.CommandWitness)
	}{
		{name: "it read only what was there", words: "why is FERRY-1 still open, and close it"},
		{name: "it read a word that only looks like an issue", words: "why does FERRY-1 break UTF-8 names, and close it"},
		{name: "it read a project that the person lost after the approval", words: "why does FERRY-1 wait for VAULT-1, and close FERRY-1",
			approved: func(t *testing.T, w testserver.CommandWitness) {
				w.SetVisibility(t, "VAULT", model.ProjectPrivate, apitest.CommandWitnessBob)
			}},
		{name: "it read more than 2 MiB", words: "why is FERRY-1 still open, and close it",
			meanwhile: func(t *testing.T, w testserver.CommandWitness, run string) { w.GrowSavedReads(t, run) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry ramp sticks in frost")
			testserver.CreateTestIssue(t, w.Alice, "VAULT", "Harbour gate waits for its key")
			writer := &apitest.RecordedWriter{Answer: "[" + issue + "](1) waits for a spare part."}
			testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{Yes: []string{"asks", "op:status"}, Picks: map[string]string{"status:" + issue: "done"}},
				"", func(a *core.AgentListener) { api.ServerDepsForTest(api.AgentListenerSForTest(a)).ChangeWriter = writer })
			path := w.Ask(t, api.GoingRunInputForTest{Words: tc.words, Line: "do"})
			w.Reaches(t, path, "waiting")
			if w.Replies(t, path) == "" {
				t.Fatal("the run waits for its approval with no answer before it")
			}
			if tc.meanwhile != nil {
				tc.meanwhile(t, w, strings.TrimPrefix(path, apitest.CommandBarRuns+"/"))
			}
			hold := w.HoldWrites(t, path)
			w.Approve(t, path)
			if tc.approved != nil {
				tc.approved(t, w)
			}
			hold.Release()
			end := w.EndOf(t, path)
			var status string
			if err := w.Db.Pool.QueryRow(t.Context(), `select status from issues where key = $1`, issue).Scan(&status); err != nil {
				t.Fatal(err)
			}
			if end != "done" || status != "done" {
				t.Fatalf("after the approval the run ends %q and %s is %q, want both done", end, issue, status)
			}
		})
	}
}

func TestAnAnswerCutByARestartIsGivenWhateverItHadRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, key string
		grow      bool
	}{
		{name: "an issue", key: "FERRY-1"},
		{name: "nothing, for the issue was not there", key: "FERRY-999"},
		{name: "more than 2 MiB", key: "FERRY-1", grow: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, w := t.Context(), testserver.NewCommandWitness(t)
			issue := testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry ramp sticks in frost")
			path := w.Ask(t, api.GoingRunInputForTest{Words: "how is " + issue + " going", Line: "ask"})
			run := strings.TrimPrefix(path, apitest.CommandBarRuns+"/")
			planner := core.ServerChangePlannerForTest(w.Server.Server, ctx)
			claim, refusal := core.AgentListenerClaimForTest(planner, ctx, agentwire.ClaimRequest{Instance: "before-restart"})
			if refusal != nil || claim.Run == nil {
				t.Fatalf("claim the run: %+v, %v", claim, refusal)
			}
			if _, err := (*core.NewQuestionWorkForTest(core.QuestionWorkFieldsForTest{ChangeWork: core.NewChangeWorkForTest(core.ChangeWorkFieldsForTest{A: planner, Run: *claim.Run})})).Get(ctx, "Read "+tc.key, "/api/v2/issues/"+tc.key); err != nil {
				t.Fatal(err)
			}
			if tc.grow {
				w.GrowSavedReads(t, run)
			}
			var saved int
			if err := w.Db.Pool.QueryRow(ctx, `select max(step) from going_run_steps where run_id = $1::uuid`, run).Scan(&saved); err != nil {
				t.Fatal(err)
			}
			w.ExpireLease(t, run)
			writer := &apitest.RecordedWriter{Answer: "[" + issue + "](1) waits for a spare part."}
			testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{}, "", func(a *core.AgentListener) { api.ServerDepsForTest(api.AgentListenerSForTest(a)).ChangeWriter = writer })
			if end := w.EndOf(t, path); end != "done" {
				t.Fatalf("the run ends %q after the restart, want done", end)
			}
			if got, want := w.Replies(t, path), "["+issue+"](dispatch://"+issue+") waits for a spare part."; got != want {
				t.Fatalf("the run replied %q after the restart, want %q", got, want)
			}
			var read, replied int
			if err := w.Db.Pool.QueryRow(ctx, `select count(*) filter (where kind = 'tool'), count(*) filter (where note = 'Replied')
				from going_run_steps where run_id = $1::uuid and step > $2`, run, saved).Scan(&read, &replied); err != nil {
				t.Fatal(err)
			}
			if read == 0 || replied != 1 {
				t.Fatalf("after the restart the run saved %d reads and %d replies behind its step %d, want its reads and one reply", read, replied, saved)
			}
		})
	}
}

func TestAgentSocketTakesOverARunWhoseSavedReadFoundNothing(t *testing.T) {
	t.Parallel()
	mux, db, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	testserver.CreateTestIssue(t, mux, apitest.CommandWitnessProject, "Ferry ramp sticks in frost")
	listener, err := api.ServerListenAgentAtItsDirectoryForTest(served, "")
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
	ctx := t.Context()
	client := agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}
	run := apitest.StartCommandBarRun(t, mux, "alice")
	claim, err := client.Claim(ctx, agentwire.ClaimRequest{Instance: "first"})
	if err != nil || claim.Run == nil || claim.Run.ID != run {
		t.Fatalf("claim = %+v, %v", claim, err)
	}
	for number, key := range []string{"FERRY-1", "UTF-8"} {
		arguments := json.RawMessage(`{"path":"/api/v2/issues/` + key + `"}`)
		read, err := client.Call(ctx, agentwire.CallRequest{Run: run, LeaseToken: claim.Run.LeaseToken, Step: number + 1, Call: 1,
			Kind: agentwire.KindRoute, Tool: core.QuestionReadToolForTest, Arguments: arguments})
		if want := map[string]int{"FERRY-1": http.StatusOK, "UTF-8": http.StatusNotFound}[key]; err != nil || read.Status != want {
			t.Fatalf("read %s = status %d, %v; want %d", key, read.Status, err, want)
		}
		body, err := agentwire.SavedResultBody(core.QuestionReadToolForTest, arguments, number+1, 1, read.Status, read.Body, read.Cut)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := client.Step(ctx, agentwire.StepRequest{Run: run, LeaseToken: claim.Run.LeaseToken, Step: number + 1,
			Kind: agentwire.StepTool, Body: body, Note: "Read " + key}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Pool.Exec(ctx, `update going_runs set lease_ends_at = now() - interval '1 second' where id = $1`, run); err != nil {
		t.Fatal(err)
	}
	claim, err = client.Claim(ctx, agentwire.ClaimRequest{Instance: "second"})
	if err != nil || claim.Run == nil || len(claim.Run.History) != 2 {
		t.Fatalf("the takeover of a run whose second read found nothing = %+v, %v; want the run with its two steps", claim, err)
	}
}
