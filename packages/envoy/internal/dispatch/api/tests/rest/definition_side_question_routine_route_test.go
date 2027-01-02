//go:build testhooks

package rest_test

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	routineSideQuestion       = "What is word 1?"
	routineSideQuestionWriter = "s1"
	routineSendRoute          = "/v1/messages/send/routine-v1"
	routineDeliveryHeader     = "Envoy-Routine-Delivery"
)

type strandedRoutineSideQuestion struct {
	rig    *testserver.RewriteRig
	id     string
	resume func()
	sweep  func()
}

func strandRoutineSideQuestion(t *testing.T, envoyURL string) strandedRoutineSideQuestion {
	t.Helper()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: envoyURL, ControllerDeliveryGate: true})
	testserver.CreateTestIssue(t, handler, "WORD", "An owed side question")
	document := testserver.CreateProjectDocument(t, handler, "WORD", "Glossary", "# Glossary\n\nA word.\n").ID
	id := testserver.SweepRig{T: t, Database: database}.StrandSideQuestions(document, 1, "10 seconds")[0]
	ctx := t.Context()
	return strandedRoutineSideQuestion{
		rig: &testserver.RewriteRig{T: t, Handler: handler, Database: database, Served: served},
		id:  id,
		resume: func() {
			t.Helper()
			if err := api.ServerResumeSideQuestionForTest(served, ctx, ctx, id); err != nil {
				t.Fatalf("resume the side question: %v", err)
			}
		},
		sweep: func() {
			t.Helper()
			if err := api.ServerSettleOwedDeliveriesForTest(served, ctx); err != nil {
				t.Fatalf("run the delivery sweep: %v", err)
			}
		},
	}
}

func (q strandedRoutineSideQuestion) age(t *testing.T, by time.Duration) {
	t.Helper()
	if _, err := q.rig.Database.Pool.Exec(t.Context(), `update definitions set created_at = now() - $2::interval where id = $1::uuid`,
		q.id, conversationkit.IntervalOfForTest(by)); err != nil {
		t.Fatalf("make definition %s %s old: %v", q.id, by, err)
	}
}

func (q strandedRoutineSideQuestion) answer(t *testing.T, body string) (int, string, string) {
	t.Helper()
	return answerSideQuestionAs(t, q.rig.Handler, q.id, routineSideQuestionWriter, body)
}

func answerSideQuestionAs(t *testing.T, handler http.Handler, id, writer, body string) (int, string, string) {
	t.Helper()
	response := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/messages/"+id+"/replies", map[string]any{
		"actor": map[string]any{"kind": "session", "id": writer}, "attempt": 1, "body": body,
	})
	var read struct{ State, Body string }
	if response.Code == http.StatusAccepted {
		if err := json.Unmarshal(response.Body.Bytes(), &read); err != nil {
			t.Fatalf("decode the writer's answer: %v: %s", err, response.Body.String())
		}
	}
	return response.Code, read.State, response.Body.String()
}

type sideQuestionSend struct{ target, body string }

func sideQuestionSends(listener *apitest.RewriteListener, id string) []sideQuestionSend {
	listener.Mu.Lock()
	defer listener.Mu.Unlock()
	var sends []sideQuestionSend
	for _, send := range listener.Sends {
		payload, _ := send["payload"].(string)
		var frame struct {
			Event struct {
				Payload struct {
					ID   string `json:"id"`
					Body string `json:"body"`
				} `json:"payload"`
			} `json:"event"`
		}
		if json.Unmarshal([]byte(payload), &frame) == nil && frame.Event.Payload.ID == id {
			target, _ := send["target_session"].(string)
			sends = append(sends, sideQuestionSend{target: target, body: frame.Event.Payload.Body})
		}
	}
	return sends
}

func sweepSideQuestions(t *testing.T, served *api.ServerForTest, passes int) {
	t.Helper()
	for range passes {
		if err := api.ServerSettleOwedDeliveriesForTest(served, t.Context()); err != nil {
			t.Fatalf("run the delivery sweep: %v", err)
		}
	}
}

func (q strandedRoutineSideQuestion) requireSettledUnsent(t *testing.T, when string) {
	t.Helper()
	if stored := q.rig.StoredSideQuestion(q.id); stored.Owed || !stored.Cleared() {
		t.Fatalf("%s: %v, want the question settled unsent, its writer and question cleared", when, stored)
	}
}

type switchedListener struct {
	mu      sync.Mutex
	handler http.Handler
}

func (l *switchedListener) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	l.mu.Lock()
	handler := l.handler
	l.mu.Unlock()
	handler.ServeHTTP(w, r)
}

func (l *switchedListener) serve(handler http.Handler) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.handler = handler
}

func serveSwitchedListener(t *testing.T, first http.Handler) (*switchedListener, string) {
	t.Helper()
	listener := &switchedListener{handler: first}
	server := httptest.NewServer(listener)
	t.Cleanup(server.Close)
	return listener, server.URL
}

func earlierListener(refused *atomic.Int32) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		refused.Add(1)
		core.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
	})
}

func refusingRoutineListener(status int) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set(routineDeliveryHeader, "1")
		core.WriteJSON(w, status, listenerwire.APIError{Error: "the listener refuses the send"})
	})
}

func (q strandedRoutineSideQuestion) requireOwed(t *testing.T, when string) {
	t.Helper()
	if stored := q.rig.StoredSideQuestion(q.id); !stored.Owed || !stored.Asks(routineSideQuestionWriter, routineSideQuestion) {
		t.Fatalf("%s: %v, want %s's side question %q still owed", when, stored, routineSideQuestionWriter, routineSideQuestion)
	}
}

func routineRouteListener(t *testing.T, delivered *atomic.Int32) http.Handler {
	t.Helper()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == routineSendRoute {
			w.Header().Set(routineDeliveryHeader, "1")
		}
		if r.Method != http.MethodPost || r.URL.Path != routineSendRoute {
			t.Errorf("the side question used %s %s, want POST %s", r.Method, r.URL.Path, routineSendRoute)
			core.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
			return
		}
		var send listenerwire.SendRequest
		if err := json.NewDecoder(r.Body).Decode(&send); err != nil {
			t.Errorf("decode the side question's send: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if send.Source != "dispatch" || send.TargetSession != routineSideQuestionWriter || send.Message != routineSideQuestion ||
			send.ControllerDelivery != contracts.ControllerDeliveryRoutine || !send.GuardAutomaticDelivery {
			t.Errorf("send = %+v, want the guarded routine Dispatch side question to %s", send, routineSideQuestionWriter)
		}
		delivered.Add(1)
		core.WriteJSON(w, http.StatusOK, map[string]string{"event_id": "ev-side-question", "recipient": routineSideQuestionWriter})
	})
}

func heldListenerPort(t *testing.T) (string, func(http.Handler)) {
	t.Helper()
	syscall.ForkLock.RLock()
	fd, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, 0)
	if err == nil {
		syscall.CloseOnExec(fd)
	}
	syscall.ForkLock.RUnlock()
	if err != nil {
		t.Fatalf("make the socket that holds the listener's port: %v", err)
	}
	file := os.NewFile(uintptr(fd), "the listener's held port")
	t.Cleanup(func() { _ = file.Close() })
	if err := syscall.Bind(fd, &syscall.SockaddrInet4{Addr: [4]byte{127, 0, 0, 1}}); err != nil {
		t.Fatalf("bind the listener's port: %v", err)
	}
	name, err := syscall.Getsockname(fd)
	if err != nil {
		t.Fatalf("read the listener's port: %v", err)
	}
	address := net.JoinHostPort("127.0.0.1", strconv.Itoa(name.(*syscall.SockaddrInet4).Port))
	return address, func(handler http.Handler) {
		t.Helper()
		if err := syscall.Listen(fd, 128); err != nil {
			t.Fatalf("listen on the listener's port: %v", err)
		}
		listener, err := net.FileListener(file)
		if err != nil {
			t.Fatalf("take the listener's port: %v", err)
		}
		server := httptest.NewUnstartedServer(handler)
		_ = server.Listener.Close()
		server.Listener = listener
		server.Start()
		t.Cleanup(server.Close)
	}
}

func TestASideQuestionStaysOwedWhenTheListenerLacksTheRoutineRoute(t *testing.T) {
	t.Parallel()
	var unguarded, refused atomic.Int32
	earlier := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && (r.URL.Path == "/v1/messages/send" || r.URL.Path == "/v1/messages/publish"):
			unguarded.Add(1)
			core.WriteJSON(w, http.StatusOK, map[string]string{"event_id": "ev-unguarded", "recipient": routineSideQuestionWriter})
		default:
			refused.Add(1)
			core.WriteJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
		}
	}))
	t.Cleanup(earlier.Close)
	question := strandRoutineSideQuestion(t, earlier.URL)
	question.resume()
	if unguarded.Load() != 0 {
		t.Fatalf("the routine side question reached an earlier listener's send or publish route %d times, want none", unguarded.Load())
	}
	if refused.Load() != 1 {
		t.Fatalf("the earlier listener refused %d requests, want the one routine send", refused.Load())
	}
	question.requireOwed(t, "after an earlier listener's 404 on the routine route")
}

func TestASideQuestionStaysOwedWhileTheListenerRefusesConnections(t *testing.T) {
	t.Parallel()
	address, admit := heldListenerPort(t)
	question := strandRoutineSideQuestion(t, "http://"+address)
	question.resume()
	question.requireOwed(t, "while the listener refuses connections")
	var delivered atomic.Int32
	admit(routineRouteListener(t, &delivered))
	for range 2 {
		question.resume()
	}
	if delivered.Load() != 1 {
		t.Fatalf("the admitted listener took %d sends of the side question, want exactly one", delivered.Load())
	}
	if stored := question.rig.StoredSideQuestion(question.id); stored.Owed || !stored.Asks(routineSideQuestionWriter, routineSideQuestion) {
		t.Fatalf("after the admitted listener's send: %v, want the same writer and question with the debt settled", stored)
	}
}

func TestASideQuestionTheRoutineRouteCouldNotTakeStaysOwedForTheIntentDayAndWaitsFromItsSend(t *testing.T) {
	t.Parallel()
	var refused, delivered atomic.Int32
	listener, url := serveSwitchedListener(t, earlierListener(&refused))
	question := strandRoutineSideQuestion(t, url)
	question.resume()
	question.requireOwed(t, "after an earlier listener's 404 on the routine route")
	if agent := question.rig.AgentOf(question.id); agent.State != graphkit.DefinitionAgentWaiting || agent.Until == nil ||
		!agent.Until.After(time.Now().Add(model.IntentMaxRetryAge/2)) {
		t.Fatalf("within the 60 s wait, after the routine route could not take the first send, the definition's agent reads %+v, want waiting until the intent day after its creation", agent)
	}
	question.rig.EndSideQuestionWait(question.id)
	question.sweep()
	question.requireOwed(t, "after a sweep past the 60 s wait while the routine route is still missing")
	if refused.Load() != 2 {
		t.Fatalf("the earlier listener refused %d sends, want the first send and the sweep's", refused.Load())
	}
	if agent := question.rig.AgentOf(question.id); agent.State != graphkit.DefinitionAgentWaiting || agent.Until == nil ||
		!agent.Until.After(time.Now().Add(model.IntentMaxRetryAge/2)) {
		t.Fatalf("past the 60 s wait the definition's agent reads %+v, want waiting until the intent day after its creation", agent)
	}
	listener.serve(routineRouteListener(t, &delivered))
	for range 2 {
		question.sweep()
	}
	if delivered.Load() != 1 {
		t.Fatalf("the routine route took %d sends of the side question, want exactly one", delivered.Load())
	}
	if stored := question.rig.StoredSideQuestion(question.id); stored.Owed || !stored.Asks(routineSideQuestionWriter, routineSideQuestion) {
		t.Fatalf("after the routine route's send: %v, want the same writer and question with the debt settled", stored)
	}
	if agent := question.rig.AgentOf(question.id); agent.State != graphkit.DefinitionAgentWaiting || agent.Until == nil ||
		!agent.Until.After(time.Now()) || agent.Until.After(time.Now().Add(core.SideQuestionWaitForTest)) {
		t.Fatalf("after the late send the definition's agent reads %+v, want waiting until 60 s after the send", agent)
	}
	if status, state, body := question.answer(t, apitest.AgentAnswer); status != http.StatusAccepted || state != graphkit.DefinitionAgentAnswered {
		t.Fatalf("the writer's answer within 60 s of the late send: %d %s, want 202 with state answered", status, body)
	}
}

func TestARefusedSideQuestionIsSettledUnsentAtOnce(t *testing.T) {
	t.Parallel()
	t.Run("a 400 at the first send", func(t *testing.T) {
		t.Parallel()
		_, url := serveSwitchedListener(t, refusingRoutineListener(http.StatusBadRequest))
		question := strandRoutineSideQuestion(t, url)
		question.resume()
		question.requireSettledUnsent(t, "after the listener's 400")
	})
	t.Run("a 400 after an earlier listener's 404", func(t *testing.T) {
		t.Parallel()
		var refused, delivered atomic.Int32
		listener, url := serveSwitchedListener(t, earlierListener(&refused))
		question := strandRoutineSideQuestion(t, url)
		question.resume()
		question.requireOwed(t, "after an earlier listener's 404 on the routine route")
		listener.serve(refusingRoutineListener(http.StatusBadRequest))
		question.resume()
		question.requireSettledUnsent(t, "after the listener's 400 within the intent day")
		listener.serve(routineRouteListener(t, &delivered))
		question.sweep()
		if delivered.Load() != 0 {
			t.Fatalf("the routine route took %d sends of a side question that a 400 settled, want none", delivered.Load())
		}
	})
}

func TestASideQuestionUnsentForTheWholeIntentDayLapses(t *testing.T) {
	t.Parallel()
	var refused, delivered atomic.Int32
	listener, url := serveSwitchedListener(t, earlierListener(&refused))
	question := strandRoutineSideQuestion(t, url)
	question.resume()
	question.requireOwed(t, "after an earlier listener's 404 on the routine route")
	question.age(t, model.IntentMaxRetryAge+time.Second)
	question.sweep()
	question.requireSettledUnsent(t, "after a sweep past the intent day")
	if refused.Load() != 1 {
		t.Fatalf("the earlier listener refused %d sends, want only the first: the sweep sends no question past the intent day", refused.Load())
	}
	listener.serve(routineRouteListener(t, &delivered))
	question.sweep()
	if delivered.Load() != 0 {
		t.Fatalf("the routine route took %d sends of a lapsed side question, want none", delivered.Load())
	}
}

const release82LapsedSideQuestion = `(question_owed or
	(side_question_claimed_at is not null and side_question_claimed_at + $3::interval <= now()))` +
	` and (agent_answer is not null or created_at + $1::interval <= now())`

const release82SettleLapsedSideQuestions = `
			update definitions set question_owed = false, side_question_claimed_at = null,
			writer = case when agent_answer is null then null else writer end,
			agent_question = case when agent_answer is null then null else agent_question end
			where ` + release82LapsedSideQuestion + ` and id in (
				select id from definitions
				where ` + release82LapsedSideQuestion + `
				order by created_at
				limit $2
			)`

const release82ClaimSideQuestion = `
		update definitions set question_owed = false, side_question_claimed_at = clock_timestamp()
		where id = $1::uuid and agent_answer is null and created_at + $2::interval > now()
		  and (question_owed or
	(side_question_claimed_at is not null and side_question_claimed_at + $3::interval <= now()))
		returning side_question_claimed_at`

const release82SettleSentSideQuestion = `update definitions set side_question_claimed_at = null
	where id = $1::uuid and side_question_claimed_at = $2`

const release82SettleUnsentSideQuestion = `update definitions set question_owed = false, side_question_claimed_at = null,
			writer = case when agent_answer is null then null else writer end,
			agent_question = case when agent_answer is null then null else agent_question end
		where id = $1::uuid and side_question_claimed_at = $2`

func refuseAsRelease82(t *testing.T, rig *testserver.RewriteRig, id string) {
	t.Helper()
	var claimed time.Time
	if err := rig.Database.Pool.QueryRow(t.Context(), release82ClaimSideQuestion, id,
		conversationkit.IntervalOfForTest(core.SideQuestionWaitForTest), conversationkit.IntervalOfForTest(graphkit.SideQuestionClaimBound)).Scan(&claimed); err != nil {
		t.Fatalf("legion-envoy-v82.0.0's claim of the side question (b19cafb0 graphkit.(*Server).ClaimSideQuestion): %v", err)
	}
	if settled, err := rig.Database.Pool.Exec(t.Context(), release82SettleUnsentSideQuestion, id, claimed); err != nil || settled.RowsAffected() != 1 {
		t.Fatalf("legion-envoy-v82.0.0's unsent settle of a refused side question (b19cafb0 graph/graphkit/definitions.go:201-211) settled %d rows (%v), want the one",
			settled.RowsAffected(), err)
	}
}

func lapseAsRelease82(t *testing.T, question strandedRoutineSideQuestion) {
	t.Helper()
	settled, err := question.rig.Database.Pool.Exec(t.Context(), release82SettleLapsedSideQuestions,
		conversationkit.IntervalOfForTest(core.SideQuestionWaitForTest), 100, conversationkit.IntervalOfForTest(graphkit.SideQuestionClaimBound))
	if err != nil || settled.RowsAffected() != 1 {
		t.Fatalf("the lapse of legion-envoy-v82.0.0's sweep (b19cafb0 internal/dispatch/api/graph/delivery_sweep.go:103,116-123) settled %d questions (%v), want the one",
			settled.RowsAffected(), err)
	}
	question.requireSettledUnsent(t, "after legion-envoy-v82.0.0's lapse")
}

func sendAsRelease82(t *testing.T, question strandedRoutineSideQuestion) {
	t.Helper()
	var claimed time.Time
	if err := question.rig.Database.Pool.QueryRow(t.Context(), release82ClaimSideQuestion, question.id,
		conversationkit.IntervalOfForTest(core.SideQuestionWaitForTest), conversationkit.IntervalOfForTest(graphkit.SideQuestionClaimBound)).Scan(&claimed); err != nil {
		t.Fatalf("legion-envoy-v82.0.0's claim of the side question (b19cafb0 graphkit.(*Server).ClaimSideQuestion): %v", err)
	}
	if settled, err := question.rig.Database.Pool.Exec(t.Context(), release82SettleSentSideQuestion, question.id, claimed); err != nil || settled.RowsAffected() != 1 {
		t.Fatalf("legion-envoy-v82.0.0's settle of the sent side question settled %d rows (%v), want the one", settled.RowsAffected(), err)
	}
}

func TestASideQuestionThatAnOlderReleasesSweepSettledIsSentOnceWithinTheIntentDay(t *testing.T) {
	t.Parallel()
	var refused, delivered atomic.Int32
	listener, url := serveSwitchedListener(t, earlierListener(&refused))
	question := strandRoutineSideQuestion(t, url)
	question.resume()
	question.requireOwed(t, "after an earlier listener's 404 on the routine route")
	question.rig.EndSideQuestionWait(question.id)
	lapseAsRelease82(t, question)
	listener.serve(routineRouteListener(t, &delivered))
	for range 2 {
		question.sweep()
	}
	if delivered.Load() != 1 {
		t.Fatalf("the routine route took %d sends of the side question that legion-envoy-v82.0.0 settled, want exactly one", delivered.Load())
	}
	if stored := question.rig.StoredSideQuestion(question.id); stored.Owed || !stored.Asks(routineSideQuestionWriter, routineSideQuestion) {
		t.Fatalf("after the routine route's send: %v, want the writer and question back with the debt settled", stored)
	}
	if status, state, body := question.answer(t, apitest.AgentAnswer); status != http.StatusAccepted || state != graphkit.DefinitionAgentAnswered {
		t.Fatalf("the writer's answer within 60 s of the send: %d %s, want 202 with state answered", status, body)
	}
}

//nolint:paralleltest // it swaps the default logger (apitest.CaptureLog, logtest.SetDefault).
func TestASideQuestionsSendLogsItsDefinitionItsRecipientAndWhetherTheListenerKeptIt(t *testing.T) {
	for _, row := range []struct {
		answer string
		status int
		body   map[string]any
	}{
		{"delivered", http.StatusOK, map[string]any{"event_id": "ev-side-question", "recipient": routineSideQuestionWriter}},
		{"kept", http.StatusAccepted, map[string]any{
			"event_id": "ev-side-question", "recipient": routineSideQuestionWriter, "kept": true, "kept_until": time.Now().Add(time.Hour).UnixMilli(),
		}},
	} {
		t.Run(row.answer, func(t *testing.T) {
			_, url := serveSwitchedListener(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set(routineDeliveryHeader, "1")
				core.WriteJSON(w, row.status, row.body)
			}))
			question := strandRoutineSideQuestion(t, url)
			logged := apitest.CaptureLog(t)
			question.resume()
			want := `msg="dispatch: sent a definition's side question" definition=` + question.id +
				` session=` + routineSideQuestionWriter + ` answer=` + row.answer
			if lines := strings.Count(logged.String(), want); lines != 1 {
				t.Fatalf("the send logged %d lines carrying %q, want one:\n%s", lines, want, logged.String())
			}
		})
	}
}

func TestASideQuestionThatAnOlderReleaseSettledStaysSettledOutsideTheIntentDay(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		unavailable bool
		age         time.Duration
	}{
		{"control: an older release wrote it and no send of it failed for want of the routine route", false, core.SideQuestionWaitForTest + time.Second},
		{"control: its intent day has ended", true, model.IntentMaxRetryAge + time.Second},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var refused, delivered atomic.Int32
			listener, url := serveSwitchedListener(t, earlierListener(&refused))
			question := strandRoutineSideQuestion(t, url)
			if row.unavailable {
				question.resume()
				question.requireOwed(t, "after an earlier listener's 404 on the routine route")
			}
			question.age(t, row.age)
			lapseAsRelease82(t, question)
			listener.serve(routineRouteListener(t, &delivered))
			question.sweep()
			if delivered.Load() != 0 {
				t.Fatalf("the routine route took %d sends of the side question, want none", delivered.Load())
			}
			question.requireSettledUnsent(t, "after this release's sweep")
		})
	}
	t.Run("control: an older release sent it", func(t *testing.T) {
		t.Parallel()
		var refused, delivered atomic.Int32
		listener, url := serveSwitchedListener(t, earlierListener(&refused))
		question := strandRoutineSideQuestion(t, url)
		question.resume()
		question.requireOwed(t, "after an earlier listener's 404 on the routine route")
		sendAsRelease82(t, question)
		question.rig.EndSideQuestionWait(question.id)
		listener.serve(routineRouteListener(t, &delivered))
		question.sweep()
		if delivered.Load() != 0 {
			t.Fatalf("the routine route took %d sends of a side question that legion-envoy-v82.0.0 sent, want none", delivered.Load())
		}
		if stored := question.rig.StoredSideQuestion(question.id); stored.Owed || !stored.Asks(routineSideQuestionWriter, routineSideQuestion) {
			t.Fatalf("after this release's sweep: %v, want the sent question as legion-envoy-v82.0.0 left it", stored)
		}
	})
}

func TestASideQuestionStaysOwedWhenAGatewayAnswersWithoutTheRoutineHeader(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			t.Parallel()
			var answered atomic.Int32
			gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				answered.Add(1)
				w.Header().Set("Content-Type", "text/plain")
				w.WriteHeader(status)
				_, _ = w.Write([]byte("no healthy upstream"))
			}))
			t.Cleanup(gateway.Close)
			question := strandRoutineSideQuestion(t, gateway.URL)
			question.resume()
			if answered.Load() != 1 {
				t.Fatalf("the gateway answered %d requests, want the one routine send", answered.Load())
			}
			question.requireOwed(t, "after a gateway's "+strconv.Itoa(status)+" without the routine header")
		})
	}
	t.Run("control: a listener's uncoded 503 with the routine header settles the question unsent", func(t *testing.T) {
		t.Parallel()
		listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set(routineDeliveryHeader, "1")
			w.Header().Set("Retry-After", "1")
			core.WriteJSON(w, http.StatusServiceUnavailable, listenerwire.APIError{Error: "the listener is still starting"})
		}))
		t.Cleanup(listener.Close)
		question := strandRoutineSideQuestion(t, listener.URL)
		question.resume()
		if stored := question.rig.StoredSideQuestion(question.id); stored.Owed || !stored.Cleared() {
			t.Fatalf("after a listener's uncoded 503 with the routine header: %v, want the question and writer cleared", stored)
		}
	})
}

func TestASideQuestionWhoseProcessStoppedBeforeItsFirstSendIsSentOnceAfterAnOlderReleasesLapse(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRewriteRig(t, []string{"btw", "steer"})
	askID := rig.Ask(apitest.RewriteQuestion + " The store holds it.")
	api.ServerDetachedForTest(rig.Served).Stop()
	response := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/definitions",
		map[string]any{"ask_id": askID, "words": []string{"store"}}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("alice's Define: %d %s", response.Code, response.Body.String())
	}
	defined := apitest.DecodeBody[graphkit.DefinitionReadForTest](t, response)
	writer, asked := defined.Agent.Session, defined.Agent.Question
	if defined.Agent.State != graphkit.DefinitionAgentWaiting || writer != apitest.AskWriter || asked == "" {
		t.Fatalf("alice's Define answered the agent %+v, want a side question to %s", defined.Agent, apitest.AskWriter)
	}
	if sent := sideQuestionSends(rig.Listener, defined.ID); len(sent) != 0 {
		t.Fatalf("the stopped process sent the side question %+v, want no send", sent)
	}
	rig.EndSideQuestionWait(defined.ID)
	if agent := rig.AgentOf(defined.ID); agent.State != graphkit.DefinitionAgentWaiting || agent.Until == nil ||
		!agent.Until.After(time.Now().Add(model.IntentMaxRetryAge/2)) {
		t.Errorf("past the 60 s wait with no send result the definition's agent reads %+v, want waiting until the intent day after its creation", agent)
	}
	lapseAsRelease82(t, strandedRoutineSideQuestion{rig: rig, id: defined.ID})
	nextURL, next := testserver.NewRewriteListener(t, "btw", "steer")
	nextHandler, _, _, nextServed := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Store: rig.Database, EnvoyURL: nextURL, EnvoyTimeout: 2 * time.Second,
	})
	sweepSideQuestions(t, nextServed, 2)
	if stopped, sent := sideQuestionSends(rig.Listener, defined.ID), sideQuestionSends(next, defined.ID); len(stopped) != 0 ||
		len(sent) != 1 || sent[0] != (sideQuestionSend{target: writer, body: asked}) {
		t.Fatalf("after the lapse of legion-envoy-v84.0.0 (466738af, the same statements as b19cafb0) the next process's sweep sent %+v (the stopped one %+v), want %q to %s once",
			sent, stopped, asked, writer)
	}
	if stored := rig.StoredSideQuestion(defined.ID); stored.Owed || !stored.Asks(writer, asked) {
		t.Fatalf("after the late send: %v, want %s's question %q back with the debt settled", stored, writer, asked)
	}
	if status, state, body := answerSideQuestionAs(t, nextHandler, defined.ID, writer, apitest.AgentAnswer); status != http.StatusAccepted || state != graphkit.DefinitionAgentAnswered {
		t.Fatalf("the writer's answer within 60 s of the late send: %d %s, want 202 with state answered", status, body)
	}
}

func TestASideQuestionSentOnItsPlainPathIsNotSentAgainAfterTheClaimBound(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRewriteRig(t, []string{"btw", "steer"})
	defined, asked := rig.SentSideQuestion(rig.Ask(apitest.RewriteQuestion + " The store holds it."))
	ctx := t.Context()
	var copied bool
	if err := rig.Database.Pool.QueryRow(ctx, `select side_question_writer is not null or side_question_text is not null
		from definitions where id = $1::uuid`, defined.ID).Scan(&copied); err != nil || copied {
		t.Fatalf("after the plain path's send the definition keeps its copy (%v, %v), want none: the copy marks a question no send settled", copied, err)
	}
	if _, err := rig.Database.Pool.Exec(ctx, `update definitions set created_at = created_at - $2::interval,
		side_question_claimed_at = side_question_claimed_at - $2::interval where id = $1::uuid`,
		defined.ID, conversationkit.IntervalOfForTest(core.SideQuestionWaitForTest+graphkit.SideQuestionClaimBound+time.Second)); err != nil {
		t.Fatalf("age definition %s past its wait and the claim bound: %v", defined.ID, err)
	}
	if settled, err := rig.Database.Pool.Exec(ctx, release82SettleLapsedSideQuestions, conversationkit.IntervalOfForTest(core.SideQuestionWaitForTest), 100,
		conversationkit.IntervalOfForTest(graphkit.SideQuestionClaimBound)); err != nil || settled.RowsAffected() != 0 {
		t.Fatalf("the lapse of legion-envoy-v84.0.0 settled %d questions (%v), want none: the plain path settled its question", settled.RowsAffected(), err)
	}
	sweepSideQuestions(t, rig.Served, 2)
	if sent := sideQuestionSends(rig.Listener, defined.ID); len(sent) != 1 || sent[0] != (sideQuestionSend{target: apitest.AskWriter, body: asked}) {
		t.Fatalf("the sends of the side question were %+v, want the plain path's one send of %q to %s alone", sent, asked, apitest.AskWriter)
	}
	if stored := rig.StoredSideQuestion(defined.ID); stored.Owed || !stored.Asks(apitest.AskWriter, asked) {
		t.Fatalf("after the sweeps: %v, want %s's sent question %q, settled", stored, apitest.AskWriter, asked)
	}
}

func TestASideQuestionAnOlderReleaseRefusedIsSentOnceMoreAndASecondRefusalSettlesIt(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRewriteRig(t, []string{"btw", "steer"})
	askID := rig.Ask(apitest.RewriteQuestion + " The store holds it.")
	api.ServerDetachedForTest(rig.Served).Stop()
	response := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/definitions",
		map[string]any{"ask_id": askID, "words": []string{"store"}}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("alice's Define: %d %s", response.Code, response.Body.String())
	}
	id := apitest.DecodeBody[graphkit.DefinitionReadForTest](t, response).ID
	refuseAsRelease82(t, rig, id)
	if stored := rig.StoredSideQuestion(id); stored.Owed || !stored.Cleared() {
		t.Fatalf("after legion-envoy-v84.0.0's refusal (466738af, the same statements as b19cafb0): %v, want the question settled unsent", stored)
	}
	rig.EndSideQuestionWait(id)
	var refused atomic.Int32
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != routineSendRoute {
			t.Errorf("the side question used %s %s, want POST %s", r.Method, r.URL.Path, routineSendRoute)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		refused.Add(1)
		w.Header().Set(routineDeliveryHeader, "1")
		core.WriteJSON(w, http.StatusBadRequest, listenerwire.APIError{Error: "the listener refuses the send"})
	}))
	t.Cleanup(listener.Close)
	_, _, _, next := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		Store: rig.Database, EnvoyURL: listener.URL, EnvoyTimeout: 2 * time.Second,
	})
	sweepSideQuestions(t, next, 1)
	if refused.Load() != 1 {
		t.Fatalf("this release's sweep sent the question an older release refused %d times, want exactly one more send", refused.Load())
	}
	if stored := rig.StoredSideQuestion(id); stored.Owed || !stored.Cleared() {
		t.Fatalf("after the second refusal: %v, want the question settled unsent", stored)
	}
	sweepSideQuestions(t, next, 3)
	if refused.Load() != 1 {
		t.Fatalf("three more sweeps sent the twice-refused question %d times in all, want the one send: nothing sends it again", refused.Load())
	}
	var copied bool
	if err := rig.Database.Pool.QueryRow(t.Context(), `select side_question_writer is not null or side_question_text is not null
		from definitions where id = $1::uuid`, id).Scan(&copied); err != nil || copied {
		t.Fatalf("after the second refusal the definition keeps its copy (%v, %v), want none", copied, err)
	}
}
