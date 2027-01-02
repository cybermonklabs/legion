//go:build testhooks

package rest_test

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

var definitionReplyVersions = []string{"v1", "v2"}

const nobodysMessage = "5a660655-04ad-4ce0-8a9b-93dd03c412b7"

func definitionReplyPath(version, id string) string {
	if version == "v2" {
		return "/api/v2/messages/" + id + "/replies"
	}
	return "/api/v1/messages/" + id + "/reply"
}

func definitionReply(t *testing.T, version, id, body string) *http.Request {
	t.Helper()
	request := apitest.NewDispatchRequest(t, http.MethodPost, definitionReplyPath(version, id), map[string]any{
		"actor": map[string]any{"kind": "session", "id": apitest.AskWriter}, "attempt": 1, "body": body,
	}, "")
	request.Header.Set("Authorization", "Bearer agent-token")
	return request
}

// Both versions of the reply route decide on an answer to a definition's side question alike: they
// refuse the same bad inputs under the same codes, and an answer or an error report that comes after
// the side question's wait ended with no answer kept. A refused answer changes nothing.
func TestADefinitionsAnswerIsRefusedAlikeOnBothVersions(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRewriteRig(t, []string{"btw", "steer"})
	askID := rig.Ask(apitest.RewriteQuestion + " The store holds it.")
	defined, question := rig.SentSideQuestion(askID)
	refuses := func(name string, fields map[string]any, status int, code string) {
		t.Helper()
		for _, version := range definitionReplyVersions {
			payload := map[string]any{"actor": map[string]any{"kind": "session", "id": apitest.AskWriter}, "attempt": 1}
			maps.Copy(payload, fields)
			response := apitest.SessionRequest(t, rig.Handler, http.MethodPost, definitionReplyPath(version, defined.ID), payload)
			if response.Code != status || apitest.ResponseCode(t, response) != code {
				t.Errorf("%s on %s: %d %s, want %d %s", name, version, response.Code, response.Body.String(), status, code)
			}
			if stored := rig.StoredSideQuestion(defined.ID); !stored.Asks(apitest.AskWriter, question) {
				t.Errorf("%s on %s left the definition's row %v, want the side question with no answer", name, version, stored)
			}
		}
	}
	refuses("neither a body nor an error", nil, http.StatusForbidden, "REPLY_FORBIDDEN")
	refuses("a body and an error", map[string]any{"body": apitest.AgentAnswer, "error": "no turn"}, http.StatusForbidden, "REPLY_FORBIDDEN")
	refuses("an attempt below 1", map[string]any{"body": apitest.AgentAnswer, "attempt": 0}, http.StatusForbidden, "REPLY_FORBIDDEN")
	refuses("a blank body", map[string]any{"body": " \n"}, http.StatusBadRequest, "MESSAGE_INPUT")
	refuses("a quote of no block", map[string]any{"body": apitest.AgentAnswer, "quote": "store"}, http.StatusBadRequest, "INVALID_MESSAGE")
	refuses("an error that names a block", map[string]any{"error": "no turn", "in_reply_to_block": "b1"}, http.StatusBadRequest, "INVALID_MESSAGE")
	refuses("an unknown command outcome", map[string]any{"body": apitest.AgentAnswer, "command_outcome": "maybe"}, http.StatusBadRequest, "INVALID_MESSAGE")

	rig.EndSideQuestionWait(defined.ID)
	refuses("a late answer", map[string]any{"body": apitest.AgentAnswer}, http.StatusConflict, "DEFINITION_ANSWER_LATE")
	refuses("a late error report", map[string]any{"error": "no turn"}, http.StatusConflict, "DEFINITION_ANSWER_LATE")
}

func TestAnAnswerWhoseActorIsRefusedLearnsOfNoDefinition(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRewriteRig(t, []string{"btw", "steer"})
	defined, question := rig.SentSideQuestion(rig.Ask(apitest.RewriteQuestion + " The store holds it."))
	reply := func(id string) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.SessionRequest(t, rig.Handler, http.MethodPost, definitionReplyPath("v2", id), map[string]any{
			"actor": map[string]any{"kind": "user", "id": "alice"}, "attempt": 1, "body": apitest.AgentAnswer,
		})
	}
	apitest.RequireNobodysAnswer(t, "an answer whose actor is a person", reply(defined.ID), reply(nobodysMessage), defined.ID, nobodysMessage)
	if stored := rig.StoredSideQuestion(defined.ID); !stored.Asks(apitest.AskWriter, question) {
		t.Errorf("the refused answer left the definition's row %v, want the side question with no answer", stored)
	}
}

func TestADefinitionsExpiredSideQuestionClaimCannotSettleItsSuccessor(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRewriteRig(t, []string{"btw", "steer"})
	askID := rig.Ask(apitest.RewriteQuestion + " The store holds it.")
	defined, question := rig.SentSideQuestion(askID)
	rig.OweSideQuestion(defined.ID)
	ctx := t.Context()
	first, err := api.ServerClaimSideQuestionForTest(rig.Served, ctx, defined.ID)
	if err != nil || graphkit.SideQuestionClaimAtForTest(&first).IsZero() {
		t.Fatalf("the first worker claims the question: %v, %v", first, err)
	}
	if refused, err := api.ServerClaimSideQuestionForTest(rig.Served, ctx, defined.ID); err != nil || !graphkit.SideQuestionClaimAtForTest(&refused).IsZero() {
		t.Fatalf("a live claim excludes a competing worker: %v, %v", refused, err)
	}
	if _, err := rig.Database.Pool.Exec(ctx, `
		update definitions set side_question_claimed_at = now() - interval '20 seconds'
		where id = $1`, defined.ID); err != nil {
		t.Fatal(err)
	}
	successor, err := api.ServerClaimSideQuestionForTest(rig.Served, ctx, defined.ID)
	if err != nil || graphkit.SideQuestionClaimAtForTest(&successor).IsZero() || graphkit.SideQuestionClaimAtForTest(&successor).Equal((*graphkit.SideQuestionClaimAtForTest(&first))) ||
		graphkit.SideQuestionClaimWriterForTest(&successor) != apitest.AskWriter || graphkit.SideQuestionClaimQuestionForTest(&successor) != question {
		t.Fatalf("a successor claims the same question after expiry: %v, %v", successor, err)
	}
	if err := api.ServerSettleSideQuestionForTest(rig.Served, first, false); err != nil {
		t.Fatal(err)
	}
	if stored := rig.StoredSideQuestion(defined.ID); !stored.Asks(apitest.AskWriter, question) || stored.Owed {
		t.Fatalf("settling the old claim changed the successor's question: %v", stored)
	}
	if err := api.ServerSettleSideQuestionForTest(rig.Served, successor, true); err != nil {
		t.Fatal(err)
	}
	if refused, err := api.ServerClaimSideQuestionForTest(rig.Served, ctx, defined.ID); err != nil || !graphkit.SideQuestionClaimAtForTest(&refused).IsZero() {
		t.Fatalf("the successor's settlement prevents another claim: %v, %v", refused, err)
	}
}

func TestADefinitionRecoveryAndDeliverySweepSendOneSideQuestion(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRewriteRig(t, []string{"btw", "steer"})
	askID := rig.Ask(apitest.RewriteQuestion + " The store holds it.")
	defined, _ := rig.SentSideQuestion(askID)
	before := len(rig.DefinitionFrames(defined.ID))
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	if _, err := rig.Database.Pool.Exec(ctx, `
		update definitions set created_at = now() - interval '20 seconds',
		    started_at = now() - interval '20 seconds', heartbeat_at = now() - interval '20 seconds',
		    finished_at = null, question_owed = true where id = $1`, defined.ID); err != nil {
		t.Fatal(err)
	}
	hold, release := apitest.HeldReply(t)
	defer release()
	arrived := make(chan struct{}, 2)
	rig.Listener.Mu.Lock()
	rig.Listener.SendHold, rig.Listener.SendArrived = hold, arrived
	rig.Listener.Mu.Unlock()
	if err := api.ServerResumeDefinitionForTest(rig.Served, ctx, defined.ID, "alice"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-arrived:
	case <-ctx.Done():
		t.Fatal("the recovered worker never started sending")
	}
	swept := make(chan error, 1)
	go func() { swept <- api.ServerSettleOwedDeliveriesForTest(rig.Served, ctx) }()
	select {
	case err := <-swept:
		if err != nil {
			t.Fatal(err)
		}
	case <-arrived:
		release()
		if err := <-swept; err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("the sweep neither returned nor reached the listener while the worker was held")
	}
	release()
	rig.CompletedDefinition("alice", graphkit.DefinitionReadForTest{ID: defined.ID, State: graphkit.DefinitionDefiningForTest})
	if sent := len(rig.DefinitionFrames(defined.ID)) - before; sent != 1 {
		t.Fatalf("the recovered worker and sweep sent %d frames, want exactly one", sent)
	}
	if stored := rig.StoredSideQuestion(defined.ID); stored.Owed {
		t.Fatalf("the one send did not settle its claim: %v", stored)
	}
}

func TestAnOwedSideQuestionWhoseWaitEndedBeforeItsSendIsNotSent(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRewriteRig(t, []string{"btw", "steer"})
	askID := rig.Ask(apitest.RewriteQuestion + " The store holds it.")
	defined, _ := rig.SentSideQuestion(askID)
	ctx := context.Background()
	rig.OweSideQuestion(defined.ID)
	rig.EndSideQuestionWait(defined.ID)
	if err := api.ServerResumeSideQuestionForTest(rig.Served, ctx, ctx, defined.ID); err != nil {
		t.Fatalf("resume definition %s's side question: %v", defined.ID, err)
	}
	if frames := rig.DefinitionFrames(defined.ID); len(frames) != 1 {
		t.Fatalf("the listener got %d frames of the side question, want the Define's one alone: the resend sent after the wait ended", len(frames))
	}
	if stored := rig.StoredSideQuestion(defined.ID); !stored.Owed {
		t.Fatalf("the definition's row after the resend = %v, want it left owed for the next pass", stored)
	}
	if err := api.ServerSettleLapsedSideQuestionsForTest(rig.Served, ctx); err != nil {
		t.Fatalf("settle the lapsed side questions: %v", err)
	}
	if stored := rig.StoredSideQuestion(defined.ID); !stored.Cleared() || stored.Owed {
		t.Fatalf("the definition's row after the next pass = %v, want its writer and question cleared and its mark settled", stored)
	}
	if agent := rig.AgentOf(defined.ID); agent.State != graphkit.DefinitionAgentNoneForTest || agent.Session != "" || agent.Question != "" {
		t.Fatalf("the definition's agent = %+v, want no side question", agent)
	}
}

func TestAnAnswerWhoseWriteWaitedBehindAClearOfItsSideQuestionIsRefused(t *testing.T) {
	t.Parallel()
	for _, version := range definitionReplyVersions {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			testAnswerBehindAClearOfItsSideQuestion(t, version)
		})
	}
}

func testAnswerBehindAClearOfItsSideQuestion(t *testing.T, version string) {
	rig := testserver.NewRewriteRig(t, []string{"btw", "steer"})
	askID := rig.Ask(apitest.RewriteQuestion + " The store holds it.")
	defined, _ := rig.SentSideQuestion(askID)
	rig.OweSideQuestion(defined.ID)
	ctx := context.Background()
	clearing, err := rig.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the clear: %v", err)
	}
	defer clearing.Rollback(ctx)
	cleared, err := clearing.Exec(ctx,
		`update definitions set `+graphkit.SettleUnsentSideQuestionSetForTest+` where id = $1::uuid and question_owed`, defined.ID)
	if err != nil || cleared.RowsAffected() != 1 {
		t.Fatalf("clear definition %s's side question: %d rows, %v", defined.ID, cleared.RowsAffected(), err)
	}
	callHandler, callPID := testserver.OneConnectionHandler(t, (*api.ServerDepsForTest(rig.Served)))
	request := definitionReply(t, version, defined.ID, apitest.AgentAnswer)
	replied := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		callHandler.ServeHTTP(response, request)
		replied <- response
	}()
	if response, early := storetest.WaitForQueuedBehind(t, clearing, callPID, replied); early {
		t.Fatalf("the writer's answer answered %d %s before its write queued behind the clear", response.Code, response.Body.String())
	}
	if err := clearing.Commit(ctx); err != nil {
		t.Fatalf("commit the clear: %v", err)
	}
	response := apitest.AwaitResponse(t, replied)
	if response.Code != http.StatusForbidden || apitest.ResponseCode(t, response) != "REPLY_FORBIDDEN" {
		t.Fatalf("the writer's answer after the clear: %d %s, want 403 REPLY_FORBIDDEN", response.Code, response.Body.String())
	}
	if stored := rig.StoredSideQuestion(defined.ID); !stored.Cleared() || stored.Owed {
		t.Fatalf("the definition's row after the refused answer = %v, want no answer, no writer and no question", stored)
	}
	if agent := rig.AgentOf(defined.ID); agent.State != graphkit.DefinitionAgentNoneForTest || agent.Session != "" || agent.Question != "" || agent.Answer != "" {
		t.Fatalf("the definition's agent after the refused answer = %+v, want no side question", agent)
	}
}

func TestAClearWhoseWriteWaitedBehindASideQuestionSendKeepsTheSentQuestion(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRewriteRig(t, []string{"btw", "steer"})
	askID := rig.Ask(apitest.RewriteQuestion + " The store holds it.")
	defined, question := rig.SentSideQuestion(askID)
	rig.OweSideQuestion(defined.ID)
	ctx := context.Background()
	claim, err := api.ServerClaimSideQuestionForTest(rig.Served, ctx, defined.ID)
	if err != nil || graphkit.SideQuestionClaimAtForTest(&claim).IsZero() {
		t.Fatalf("claim the side question: %v, %v", claim, err)
	}
	rig.EndSideQuestionWait(defined.ID)
	if err := rig.Database.Pool.QueryRow(ctx, `
		update definitions set side_question_claimed_at = now() - interval '20 seconds'
		where id = $1 returning side_question_claimed_at`, defined.ID).Scan(&(*graphkit.SideQuestionClaimAtForTest(&claim))); err != nil {
		t.Fatal(err)
	}
	settling, err := rig.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the side question's settle: %v", err)
	}
	defer settling.Rollback(ctx)
	settled, err := settling.Exec(ctx, graphkit.SettleSentSideQuestionSQLForTest, graphkit.SideQuestionClaimIdForTest(&claim), (*graphkit.SideQuestionClaimAtForTest(&claim)))
	if err != nil || settled.RowsAffected() != 1 {
		t.Fatalf("settle definition %s's side question as sent: %d rows, %v", defined.ID, settled.RowsAffected(), err)
	}
	callStore, pid := testserver.OneConnectionStore(t, (*api.ServerDepsForTest(rig.Served)))
	deps := (*api.ServerDepsForTest(rig.Served))
	deps.Store = callStore
	callServer := testserver.DirectServer(deps)
	cleared := make(chan error, 1)
	go func() {
		cleared <- api.ServerSettleLapsedSideQuestionsForTest(callServer, ctx)
	}()
	if err, early := storetest.WaitForQueuedBehind(t, settling, pid, cleared); early {
		t.Fatalf("the clear answered %v before its write queued behind the send's settle", err)
	}
	if err := settling.Commit(ctx); err != nil {
		t.Fatalf("commit the side question's settle: %v", err)
	}
	if err := testwait.Receive(t, "the lapsed side question's clear", cleared); err != nil {
		t.Fatalf("settle the lapsed side questions: %v", err)
	}
	if stored := rig.StoredSideQuestion(defined.ID); !stored.Asks(apitest.AskWriter, question) || stored.Owed {
		t.Fatalf("the definition's row after the clear = %v, want %s's side question %q, settled, with no answer", stored, apitest.AskWriter, question)
	}
	if agent := rig.AgentOf(defined.ID); agent.State != graphkit.DefinitionAgentUnansweredForTest || agent.Session != apitest.AskWriter ||
		agent.Question != question || agent.Answer != "" {
		t.Fatalf("the definition's agent after the clear = %+v, want %s's unanswered side question %q", agent, apitest.AskWriter, question)
	}
}

func TestDefinitionSideQuestionRetriesAfterControllerDeliveryActivates(t *testing.T) {
	t.Parallel()
	const question = "What is word 1?"
	for _, tc := range []struct {
		name     string
		refusal  listenerwire.APIError
		wantOwed bool
	}{
		{
			name: "gate unavailable",
			refusal: listenerwire.APIError{
				Code:  "controller_delivery_unavailable",
				Error: `controller delivery authority is unavailable for routine Dispatch event "ev-side-question" to "notifications.agent.s1"`,
			},
			wantOwed: true,
		},
		{name: "other service unavailable", refusal: listenerwire.APIError{Error: "the listener is still starting"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var refused, delivered atomic.Int32
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == routineSendRoute {
					w.Header().Set(routineDeliveryHeader, "1")
				}
				if r.Method != http.MethodPost || r.URL.Path != routineSendRoute {
					http.NotFound(w, r)
					return
				}
				var send listenerwire.SendRequest
				if err := json.NewDecoder(r.Body).Decode(&send); err != nil {
					t.Errorf("decode the definition's send: %v", err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if send.Source != "dispatch" || send.TargetSession != "s1" || send.Message != question ||
					send.ControllerDelivery != contracts.ControllerDeliveryRoutine {
					t.Errorf("send = %+v, want the routine Dispatch side question to s1", send)
				}
				if !send.GuardAutomaticDelivery {
					refused.Add(1)
					core.WriteJSON(w, http.StatusServiceUnavailable, tc.refusal)
					return
				}
				delivered.Add(1)
				core.WriteJSON(w, http.StatusOK, map[string]string{"event_id": "ev-side-question", "recipient": "s1"})
			}))
			t.Cleanup(listener.Close)

			handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL})
			testserver.CreateTestIssue(t, handler, "WORD", "An owed side question")
			document := testserver.CreateProjectDocument(t, handler, "WORD", "Glossary", "# Glossary\n\nA word.\n").ID
			id := testserver.SweepRig{T: t, Database: database}.StrandSideQuestions(document, 1, "10 seconds")[0]
			rig := &testserver.RewriteRig{T: t, Database: database}
			ctx := t.Context()
			if err := api.ServerResumeSideQuestionForTest(served, ctx, ctx, id); err != nil {
				t.Fatalf("resume the side question before activation: %v", err)
			}
			if refused.Load() != 1 || delivered.Load() != 0 {
				t.Fatalf("before activation: %d refusals, %d delivered, want one HTTP refusal and zero sends",
					refused.Load(), delivered.Load())
			}
			stored := rig.StoredSideQuestion(id)
			if !tc.wantOwed {
				if stored.Owed || !stored.Cleared() {
					t.Fatalf("after another HTTP 503: %v, want the question and writer cleared", stored)
				}
				return
			}
			if !stored.Owed || !stored.Asks("s1", question) {
				t.Fatalf("after the gate-off HTTP 503: %v, want the same writer and question still owed", stored)
			}

			deps.ControllerDeliveryGate = true
			activated := api.NewServerForTest(core.ServerFieldsForTest{Deps: deps})
			for range 2 {
				if err := api.ServerResumeSideQuestionForTest(activated, ctx, ctx, id); err != nil {
					t.Fatalf("resume the side question after activation: %v", err)
				}
			}
			if refused.Load() != 1 || delivered.Load() != 1 {
				t.Fatalf("after activation: %d refusals, %d delivered, want one refusal and one guarded send",
					refused.Load(), delivered.Load())
			}
			if stored := rig.StoredSideQuestion(id); stored.Owed || !stored.Asks("s1", question) {
				t.Fatalf("after the guarded send: %v, want the same writer and question with the debt settled", stored)
			}
		})
	}
}
