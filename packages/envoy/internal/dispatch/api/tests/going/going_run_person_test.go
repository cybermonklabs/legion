//go:build testhooks

package going_test

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/going/question"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveGoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAQuestionReadsThroughAnyHandlerOfTheReads(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable for the winter")
	run := w.Claimed(t, w.Bob, "what is FERRY-1 about")
	reads, served := (*api.ServerAgentReadsForTest(w.Server)), 0
	(*api.ServerAgentReadsForTest(w.Server)) = http.HandlerFunc(func(res http.ResponseWriter, r *http.Request) {
		served++
		reads.ServeHTTP(res, r)
	})
	read, err := run.Get(t.Context(), "Read FERRY-1", "/api/v2/issues/FERRY-1")
	if err != nil || read.Status != http.StatusOK || served != 1 {
		t.Errorf("a read through a wrapped handler answers %d, %v after %d calls, want 200 after 1", read.Status, err, served)
	}
	if none, err := run.Get(t.Context(), "Read nothing", "/api/v2/no-such-route"); err != nil || none.Unread == "" || len(none.Body) != 0 || served != 1 {
		t.Errorf("a read of no route answers %+v, %v after %d calls, want a read the server refused, no call of a handler, and the run going on", none, err, served)
	}
}

func TestARunWhosePersonSignedOutReadsAndSaysNothingMore(t *testing.T) {
	t.Parallel()
	ctx, w := t.Context(), testserver.NewCommandWitness(t)
	testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable for the winter")
	run := w.Claimed(t, w.Bob, "what is FERRY-1 about")
	if _, err := run.Get(ctx, "Read FERRY-1", "/api/v2/issues/FERRY-1"); err != nil {
		t.Fatalf("read while bob is signed in: %v", err)
	}
	if err := run.Show(ctx, question.FrameText, map[string]string{"text": "The winter"}); err != nil {
		t.Fatalf("say while bob is signed in: %v", err)
	}
	kept := func() (steps, events int) {
		t.Helper()
		if err := w.Db.Pool.QueryRow(ctx, `select (select count(*) from going_run_steps where run_id = $1::uuid),
			(select count(*) from going_run_events where run_id = $1::uuid)`, run.RunField.ID).Scan(&steps, &events); err != nil {
			t.Fatal(err)
		}
		return steps, events
	}
	steps, events := kept()
	if err := peoplestore.NewPgSessionStore(w.Db.Pool).RevokeSessions(ctx, apitest.CommandWitnessBob); err != nil {
		t.Fatal(err)
	}
	for name, use := range map[string]func() error{
		"a read":    func() error { _, err := run.Get(ctx, "Read FERRY-1", "/api/v2/issues/FERRY-1"); return err },
		"more text": func() error { return run.Show(ctx, question.FrameText, map[string]string{"text": " timetable"}) },
	} {
		var refusal *agentwire.Error
		if err := use(); !errors.As(err, &refusal) || refusal.Code != apicode.AgentGrantEnded.FrameName() {
			t.Errorf("%s after bob signed out answers %v, want %s", name, err, apicode.AgentGrantEnded.FrameName())
		}
	}
	if s, e := kept(); s != steps || e != events {
		t.Errorf("after bob signed out the run keeps %d steps and %d events, want the %d and %d of before", s, e, steps, events)
	}
}

func TestAnAnswerBeingWrittenEndsSoonAfterItsPersonMayNotHaveIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, ends string
		lose       func(*testing.T, testserver.CommandWitness)
	}{
		{"the person signs out", "stopped SESSION_ENDED", func(t *testing.T, w testserver.CommandWitness) {
			if err := peoplestore.NewPgSessionStore(w.Db.Pool).RevokeSessions(t.Context(), apitest.CommandWitnessBob); err != nil {
				t.Fatal(err)
			}
		}},
		{"the person loses a project it read", "stopped " + apiMoveGoing.GoingGrantSourceLostForTest, func(t *testing.T, w testserver.CommandWitness) {
			w.SetVisibility(t, "VAULT", model.ProjectPrivate, apitest.CommandWitnessAlice)
		}},
		{"the person's sign-in passes its expiry", "stopped " + apiMoveGoing.GoingGrantSignInExpiredForTest, func(t *testing.T, w testserver.CommandWitness) {
			endNow(t, w, "the run's sign-in passes its expiry", `update going_run_grants set expires_at = clock_timestamp()
				where login = $1 and kind = $2`, apitest.CommandWitnessBob, core.GoingGrantSignIn)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := testserver.NewCommandWitness(t)
			testserver.CreateTestIssue(t, w.Alice, apitest.CommandWitnessProject, "Ferry timetable for the winter")
			testserver.CreateTestIssue(t, w.Alice, "VAULT", "Harbour code "+apitest.HarbourCode+" opens the east gate")
			writer := writerThatWaits{entered: make(chan struct{}, 1), left: make(chan error, 1)}
			testserver.StartChangePlanner(t, w.Server, &apitest.ScriptedDecisions{}, "", testserver.AgentWrites(writer))
			run := testserver.StartBarRun(t, w.Bob, apiMoveGoing.GoingRunInputForTest{Words: "what is VAULT-1 about", Line: "ask"})
			testwait.Receive(t, "the answer to be asked for", writer.entered)
			closed := w.Follow(t, w.Bob, run)
			lost := time.Now()
			tc.lose(t, w)
			testwait.Receive(t, "the model call to be given up", writer.left)
			calls := time.Since(lost)
			var ends string
			testwait.Until(t, "the run to end", func() (string, bool) {
				if err := w.Db.Pool.QueryRow(t.Context(), `select state || ' ' || coalesce(split_part(stop_reason, ':', 1), '') from going_runs where id = $1::uuid`, run).Scan(&ends); err != nil {
					t.Fatal(err)
				}
				return ends, strings.HasPrefix(ends, "stopped")
			})
			took := time.Since(lost)
			api.ServerGoingRunEventsForTest(w.Server).NotifyRunChanged(run)
			apitest.RequireCommandStatus(t, "follow the run", testwait.Receive(t, "the stream to end", closed), http.StatusOK)
			t.Logf("the model call ended after %s, the run after %s, the stream after %s", calls, took, time.Since(lost))
			if ends != tc.ends {
				t.Errorf("the run ends %q, want %q", ends, tc.ends)
			}
			if took > 10*time.Second {
				t.Errorf("the run ended %s after its person might not have it, want at most 10 s", took)
			}
		})
	}
}

func TestAStreamEndsSoonAfterItsReaderSignsOut(t *testing.T) {
	t.Parallel()
	w := testserver.NewCommandWitness(t)
	run := testserver.StartBarRun(t, w.Bob, apiMoveGoing.GoingRunInputForTest{Words: "what is FERRY-1 about", Line: "ask"})
	closed := w.Follow(t, w.Bob, run)
	lost := time.Now()
	if err := peoplestore.NewPgSessionStore(w.Db.Pool).RevokeSessions(t.Context(), apitest.CommandWitnessBob); err != nil {
		t.Fatal(err)
	}
	apitest.RequireCommandStatus(t, "follow the run", testwait.Receive(t, "the stream to end", closed), http.StatusOK)
	if took := time.Since(lost); took > 10*time.Second {
		t.Errorf("the stream ended %s after its reader signed out, want at most 10 s", took)
	}
}
