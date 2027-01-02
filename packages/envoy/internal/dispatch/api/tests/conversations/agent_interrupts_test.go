//go:build testhooks

package conversations_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream/agentstreamtest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func expectStopRefusal(t *testing.T, response *httptest.ResponseRecorder, code apicode.Code, message string) {
	t.Helper()
	got := apitest.DecodeBody[apitest.RefusalAnswer](t, response)
	if response.Code != code.V1Status() || got.Code != code.V1Name() || !strings.Contains(got.Error, message) {
		t.Fatalf("stop = %d %s, want %d %s naming %q", response.Code, response.Body, code.V1Status(), code.V1Name(), message)
	}
}

func stopNoAnswerCause(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile("../../../../../../contracts/fixtures/agent-interrupt-no-answer.json")
	if err != nil {
		t.Fatalf("read Stop no-answer fixture: %v", err)
	}
	var cases []struct {
		Name  string                                              `json:"name"`
		Valid bool                                                `json:"valid"`
		Value conversations.AgentInterruptNoAnswerResponseForTest `json:"value"`
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatalf("decode Stop no-answer fixture: %v", err)
	}
	for _, row := range cases {
		if row.Name == name && row.Valid && row.Value.Cause != "" {
			return row.Value.Cause
		}
	}
	t.Fatalf("Stop no-answer fixture has no valid cause for %q", name)
	return ""
}

func expectStopCause(t *testing.T, response *httptest.ResponseRecorder, name string) {
	t.Helper()
	want := stopNoAnswerCause(t, name)
	got := apitest.DecodeBody[map[string]any](t, response)["cause"]
	if got != want {
		t.Fatalf("stop cause = %v, want %s in %s", got, want, response.Body)
	}
}

type observedControlCheck struct {
	context.Context
	calls     atomic.Int32
	checkedAt int32
	checked   func(error)
}

func (c *observedControlCheck) Err() error {
	err := c.Context.Err()
	if c.calls.Add(1) == c.checkedAt {
		c.checked(err)
	}
	return err
}

func awaitStopWork(t *testing.T, s *api.ServerForTest) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		api.ServerDetachedForTest(s).Wait()
	}()
	testwait.Receive(t, "the Stop background work to finish", done)
}

func pressTimeAt(at time.Time) *conversations.PressTimeForTest {
	press := conversations.NewPressTimeForTest(conversations.PressTimeFieldsForTest{Done: make(chan struct{}), At: at})
	close(conversations.PressTimeDoneForTest(press))
	return press
}

func awaitStopPressRead(t *testing.T, fake *clocktest.Fake, deadline time.Time) {
	t.Helper()
	testwait.Until(t, "the Stop's press-time read to return before its deadline", func() (int, bool) {
		atDeadline := len(slices.DeleteFunc(fake.Armed(), func(at time.Time) bool { return !at.Equal(deadline) }))
		return atDeadline, atDeadline <= 1
	})
}

func stopControlSubscription(t *testing.T, uri, seed string) *natsgo.Subscription {
	t.Helper()
	session, err := testnats.ConnectSeed(t, uri, seed)
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, session.Close)
	control, err := session.SubscribeSync(contracts.AgentStreamControlSubject(apitest.InterruptTestSession))
	if err != nil {
		t.Fatal(err)
	}
	if err := session.Flush(); err != nil {
		t.Fatal(err)
	}
	return control
}

func TestStopAndReplayReturnAtTheirDeadlinesWhileNATSIsLocked(t *testing.T) {
	t.Parallel()
	uri, _, seeds := agentstreamtest.Hub(t, apitest.InterruptTestSession)
	control := stopControlSubscription(t, uri, seeds[apitest.InterruptTestSession])
	type controlResult struct {
		message *natsgo.Msg
		err     error
	}
	firstControl := make(chan controlResult, 1)
	go func() {
		msg, err := control.NextMsgWithContext(t.Context())
		if err == nil && msg.Reply != "" {
			err = msg.Respond([]byte(`{"v":1,"outcome":"nothing_to_stop"}`))
		}
		firstControl <- controlResult{msg, err}
	}()
	hold := testnats.StartHandshakeHold(t, uri)
	conn, err := natsgo.Connect(hold.URL(), natsgo.UserInfo("dispatch", "dispatch"), natsgo.ReconnectBufSize(-1))
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, conn.Close)
	relay := agentstream.NewNATS(conn)
	type lockResult struct {
		release func()
		err     error
	}
	stopLocked := make(chan lockResult)
	stopTransportReturned := make(chan struct{})
	source := apitest.InterruptSource{Source: relay, Answer: func(send, reply context.Context, session, turn string) (agentstream.Frame, error) {
		defer close(stopTransportReturned)
		view := &observedControlCheck{Context: send, checkedAt: 3, checked: func(err error) {
			result := lockResult{err: err}
			if err == nil {
				result.release, result.err = hold.TakeWriteLock(conn)
			}
			select {
			case stopLocked <- result:
			case <-t.Context().Done():
				if result.release != nil {
					result.release()
				}
			}
		}}
		return relay.Interrupt(view, reply, session, turn, "")
	}}
	fake := clocktest.New(time.Now())
	start := fake.Now()
	stopDeadline := start.Add(conversations.StopAnswerWaitForTest)
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{AgentStream: source, Clock: fake})
	defer fake.Set(stopDeadline.Add(conversations.LateStopAnswerWindowForTest))

	request := apitest.NewDispatchRequest(t, http.MethodPost, "/api/v1"+apitest.InterruptTestPath, conversations.AgentInterruptInputForTest{TurnID: "expired"}, "alice")
	response := httptest.NewRecorder()
	stopReturned := make(chan struct{})
	go func() {
		defer close(stopReturned)
		handler.ServeHTTP(response, request)
	}()
	held := testwait.Receive(t, "Stop to take the NATS lock before ChanSubscribe", stopLocked)
	if held.err != nil {
		t.Fatalf("lock NATS at Stop's pre-subscribe check: %v", held.err)
	}
	defer held.release()

	replayCtx, cancelReplay := fake.WithTimeout(t.Context(), access.AgentStreamReplayTimeoutForTest)
	defer cancelReplay()
	type replayResult struct {
		frame agentstream.Frame
		err   error
	}
	replayStarted := make(chan error, 1)
	replayReturned := make(chan replayResult, 1)
	go func() {
		view := &observedControlCheck{Context: replayCtx, checkedAt: 2, checked: func(err error) {
			replayStarted <- err
		}}
		frame, err := relay.Replay(view, apitest.OtherInterruptTestSession)
		replayReturned <- replayResult{frame, err}
	}()
	if err := testwait.Receive(t, "Replay's expiration check before subscribing", replayStarted); err != nil {
		t.Fatalf("Replay's context expired before the test moved the clock: %v", err)
	}
	fake.Set(start.Add(access.AgentStreamReplayTimeoutForTest))
	if got := testwait.Receive(t, "Replay to return without the NATS lock", replayReturned); got.frame != nil || !errors.Is(got.err, context.DeadlineExceeded) {
		t.Fatalf("Replay = %q, %v, want no history and the replay deadline error", got.frame, got.err)
	}
	testnats.RequireLockHeld(t, conn)

	fake.Set(stopDeadline)
	testwait.Receive(t, "the Stop HTTP refusal while NATS is locked", stopReturned)
	expectStopRefusal(t, response, apicode.AgentNoAnswer, "The turn may still stop.")
	testnats.RequireLockHeld(t, conn)
	held.release()
	testwait.Receive(t, "Stop's NATS transport to return after release", stopTransportReturned)
	awaitStopWork(t, served)

	const fence = "after the expired Stop worker"
	if err := conn.Publish(contracts.AgentStreamControlSubject(apitest.InterruptTestSession), []byte(fence)); err != nil {
		t.Fatal(err)
	}
	got := testwait.Receive(t, "the first control message on the ordered subscription", firstControl)
	if got.err != nil {
		t.Fatalf("read the ordered control fence: %v", got.err)
	}
	if string(got.message.Data) != fence {
		t.Fatalf("first control message = %q, want the fence and no interrupt", got.message.Data)
	}
}

func TestTheStopRouteRecordsLateWithdrawalsOnlyWithinTheGraceWindow(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		expired       bool
		afterShutdown bool
		conflict      bool
	}{
		{name: "before cutoff"},
		{name: "before cutoff, after a conflict", conflict: true},
		{name: "at cutoff", expired: true},
		{name: "after shutdown", afterShutdown: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			const turn = "late-turn"
			uri, conn, seeds := agentstreamtest.Hub(t, apitest.InterruptTestSession)
			control := stopControlSubscription(t, uri, seeds[apitest.InterruptTestSession])
			relay := agentstream.NewNATS(conn)
			gotAnswer := make(chan context.Context, 1)
			finishAnswer := make(chan struct{})
			release := sync.OnceFunc(func() { close(finishAnswer) })
			defer release()
			source := apitest.InterruptSource{Source: relay, Answer: func(send, reply context.Context, session, turn string) (agentstream.Frame, error) {
				frame, err := relay.Interrupt(send, reply, session, turn, "")
				if err == nil && (row.expired || row.afterShutdown) {
					gotAnswer <- reply
					if row.expired {
						<-finishAnswer
					}
				}
				return frame, err
			}}
			lifetime, shutdown := context.WithCancel(t.Context())
			defer shutdown()
			fake := clocktest.New(time.Now())
			logs := &logtest.Buffer{}
			if row.conflict {
				apitest.ExpectConflict(t)
			}
			handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
				AgentStream: source, Clock: fake, EnvoyURL: apitest.WithdrawalListenerURL(t), Lifetime: lifetime,
				Logger: slog.New(slog.NewJSONHandler(logs, nil)),
			})
			message := testserver.SendWithdrawalMessage(t, handler, "", apitest.InterruptTestSession)
			fake.Set(apitest.DatabaseClock(t, database))
			if row.conflict {
				api.SetServerWriteAttemptWaitForTest(served, func() time.Duration { return 0 })
				plantWithdrawalConflicts(t, database, 1)
			}
			input := conversations.AgentInterruptInputForTest{TurnID: turn}
			request := apitest.NewDispatchRequest(t, http.MethodPost, "/api/v2"+apitest.InterruptTestPath, input, "alice")
			key := uuid.NewString()
			request.Header.Set(contracts.IdempotencyKeyHeader, key)
			response := httptest.NewRecorder()
			returned := make(chan struct{})
			deadline := fake.Now().Add(conversations.StopAnswerWaitForTest)
			cutoff := deadline.Add(conversations.LateStopAnswerWindowForTest)
			defer fake.Set(cutoff)
			go func() {
				defer close(returned)
				handler.ServeHTTP(response, request)
			}()
			msg, err := control.NextMsgWithContext(testwait.Context(t))
			if err != nil {
				t.Fatalf("the session did not receive its Stop request: %v", err)
			}
			respond := func() {
				t.Helper()
				if err := msg.Respond([]byte(`{"v":1,"outcome":"stopped","withdrawn":["` + message.ID + `","not-a-uuid"]}`)); err != nil {
					t.Fatal(err)
				}
			}
			if row.afterShutdown {
				fake.StepWall(deadline.Sub(fake.Now()) + time.Second)
				shutdown()
				respond()
				reply := testwait.Receive(t, "the valid NATS answer after shutdown", gotAnswer)
				testwait.Receive(t, "the Stop coordinator to finish after shutdown", reply.Done())
			}
			awaitStopPressRead(t, fake, deadline)
			fake.Set(deadline)
			testwait.Receive(t, "the keyed Stop's HTTP refusal at its deadline", returned)
			expectStopRefusal(t, response, apicode.AgentNoAnswer, "The turn may still stop.")
			if got := response.Header().Get(contracts.IdempotencyKeyHeader); got != key {
				t.Fatalf("Stop answered with key %q, want %q", got, key)
			}

			if !row.afterShutdown {
				if got := withdrawalEvents(t, database); len(got) != 0 {
					t.Fatalf("Stop timed out before the session answered but wrote %+v", got)
				}
				fake.Set(cutoff.Add(-time.Second))
				respond()
			}
			if row.expired {
				testwait.Receive(t, "the valid NATS answer ready before the cutoff", gotAnswer)
				fake.Set(cutoff)
				release()
			}
			awaitStopWork(t, served)

			withdrawn := readWithdrawnMessage(t, handler, message.ID).Deliveries[0].WithdrawnAt
			recorded := withdrawalEvents(t, database)
			initial := slices.Collect(strings.Lines(logs.Lines("dispatch: agent stop")))
			late := slices.Collect(strings.Lines(logs.Lines("dispatch: late agent stop answer")))
			if len(initial) != 1 {
				t.Fatalf("initial Stop log = %v, want one line", initial)
			}
			expectStopLog(t, initial[0], map[string]any{
				"turn_id": turn, "session_id": apitest.InterruptTestSession, "person": "alice", "cause": stopNoAnswerCause(t, "timeout"),
				"outcome": "no_answer", "withdrawn_recorded": float64(0), "withdrawn_skipped": float64(0),
			})
			if row.expired || row.afterShutdown {
				if withdrawn != nil || len(recorded) != 0 || len(late) != 0 {
					t.Fatalf("late answer %s marked %v, wrote %+v and logged %v", row.name, withdrawn, recorded, late)
				}
				return
			}
			want := model.CommentWithdrawnEventPayload{CommentID: message.ID, Attempt: 1, SessionID: apitest.InterruptTestSession, Target: "session:" + apitest.InterruptTestSession, TurnID: turn, DirectSessionID: apitest.InterruptTestSession}
			if withdrawn == nil || len(recorded) != 1 || recorded[0].Payload != want ||
				recorded[0].Actor.Kind != "user" || recorded[0].Actor.ID != "alice" || recorded[0].Notify {
				t.Fatalf("late withdrawal = %v, events = %+v, want one committed quiet event %+v from alice", withdrawn, recorded, want)
			}
			if len(late) != 1 {
				t.Fatalf("late Stop log = %v, want one line", late)
			}
			expectStopLog(t, late[0], map[string]any{
				"turn_id": turn, "session_id": apitest.InterruptTestSession, "person": "alice", "caller_kind": "person",
				"outcome": "stopped", "withdrawn_recorded": float64(1), "withdrawn_skipped": float64(1), "record_error": nil,
			})
		})
	}
}

func expectStopLog(t *testing.T, line string, fields map[string]any) {
	t.Helper()
	var record map[string]any
	if err := json.Unmarshal([]byte(line), &record); err != nil {
		t.Fatal(err)
	}
	for key, want := range fields {
		if got := record[key]; got != want {
			t.Errorf("stop log %s = %v, want %v in %s", key, got, want, line)
		}
	}
}

type withdrawalEventRow struct {
	ID           int64
	Payload      model.CommentWithdrawnEventPayload
	Actor        model.Actor
	Issue        *string
	Seq          int
	Notify       bool
	PublishedAt  *time.Time
	Destinations []string
}

func withdrawalEvents(t *testing.T, database *store.Store) []withdrawalEventRow {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select id, payload, actor, issue_key, seq, notify, published_at, published_destinations
		from event_delivery where type = 'comment.withdrawn' order by id
	`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var recorded []withdrawalEventRow
	for rows.Next() {
		var event withdrawalEventRow
		if err := rows.Scan(&event.ID, &event.Payload, &event.Actor, &event.Issue, &event.Seq, &event.Notify, &event.PublishedAt, &event.Destinations); err != nil {
			t.Fatal(err)
		}
		recorded = append(recorded, event)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return recorded
}

func readWithdrawnMessage(t *testing.T, handler http.Handler, id string) model.Message {
	t.Helper()
	read := testserver.ReadMessageThread(t, handler, id).Message.Message
	if len(read.Deliveries) == 0 {
		t.Fatalf("message %s has no delivery attempts: %#v", id, read)
	}
	return read
}

func TestAStopUsesTheDatabasePressTimeDespiteHostClockSkew(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		skew time.Duration
	}{
		{name: "host behind database", skew: -24 * time.Hour},
		{name: "host ahead of database", skew: 24 * time.Hour},
	} {
		t.Run(row.name, func(t *testing.T) {
			testStopPreservesAnAcceptedRetry(t, row.skew)
		})
	}
}

func testStopPreservesAnAcceptedRetry(t *testing.T, hostSkew time.Duration) {
	t.Helper()
	for _, row := range []struct {
		name string
		late bool
	}{
		{name: "in time"},
		{name: "late within grace", late: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			const turn = "retried-turn"
			uri, conn, seeds := agentstreamtest.Hub(t, apitest.InterruptTestSession)
			control := stopControlSubscription(t, uri, seeds[apitest.InterruptTestSession])
			fake := clocktest.New(time.Now())
			handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
				AgentStream: agentstream.NewNATS(conn), Clock: fake, EnvoyURL: apitest.WithdrawalListenerURL(t), Relay: true,
			})
			message := testserver.SendWithdrawalMessage(t, handler, "", apitest.InterruptTestSession)
			if first := message.Deliveries[0]; first.Attempt != 1 || first.AcceptedAt != nil || first.WithdrawnAt != nil {
				t.Fatalf("initial attempt = %+v, want unaccepted, unwithdrawn attempt 1", first)
			}
			started := apitest.DatabaseClock(t, database)
			hostStarted := started.Add(hostSkew)
			fake.Set(hostStarted)
			if hostSkew < 0 && !message.Deliveries[0].CreatedAt.After(hostStarted) {
				t.Fatalf("pre-press attempt = %+v, want created after the skewed host's %v", message.Deliveries[0], hostStarted)
			}
			deadline := hostStarted.Add(conversations.StopAnswerWaitForTest)
			cutoff := deadline.Add(conversations.LateStopAnswerWindowForTest)
			defer fake.Set(cutoff)
			request := apitest.NewDispatchRequest(t, http.MethodPost, "/api/v1"+apitest.InterruptTestPath, conversations.AgentInterruptInputForTest{TurnID: turn}, "alice")
			response := httptest.NewRecorder()
			returned := make(chan struct{})
			go func() {
				defer close(returned)
				handler.ServeHTTP(response, request)
			}()
			stop, err := control.NextMsgWithContext(testwait.Context(t))
			if err != nil {
				t.Fatalf("the session did not receive its Stop request: %v", err)
			}
			awaitStopPressRead(t, fake, deadline)

			retry := apitest.RetryDelivery(t, handler, message.ID, "steer", "alice")
			if retry.Code != http.StatusCreated {
				t.Fatalf("retry after the Stop press = %d %s, want 201", retry.Code, retry.Body)
			}
			retried := apitest.DecodeBody[model.MessageDelivery](t, retry)
			if retried.Attempt != 2 || retried.SessionID != apitest.InterruptTestSession || !retried.CreatedAt.After(started) {
				t.Fatalf("retry = %+v, want attempt 2 to the same session created after %v", retried, started)
			}
			if hostSkew > 0 && !retried.CreatedAt.Before(hostStarted) {
				t.Fatalf("post-press retry = %+v, want created before the skewed host's %v", retried, hostStarted)
			}
			accept := apitest.AcceptDelivery(t, handler, message.ID, 2, apitest.InterruptTestSession)
			if accept.Code != http.StatusOK {
				t.Fatalf("accept the retry = %d %s, want 200", accept.Code, accept.Body)
			}
			accepted := apitest.DecodeBody[core.AcceptedDeliveryForTest](t, accept)
			if accepted.AcceptedAt == nil || accepted.AcceptedAs == nil || *accepted.AcceptedAs != conversations.AcceptedAsUserTurnForTest {
				t.Fatalf("accepted retry = %+v, want accepted_at and accepted_as user_turn", accepted)
			}

			if row.late {
				fake.Set(deadline)
				testwait.Receive(t, "the Stop's HTTP refusal before its answer", returned)
				expectStopRefusal(t, response, apicode.AgentNoAnswer, "The turn may still stop.")
				fake.Set(cutoff.Add(-time.Second))
			}
			if got := withdrawalEvents(t, database); len(got) != 0 {
				t.Fatalf("unanswered Stop wrote withdrawal events %+v", got)
			}
			if err := stop.Respond([]byte(`{"v":1,"outcome":"stopped","withdrawn":["` + message.ID + `"]}`)); err != nil {
				t.Fatal(err)
			}
			if !row.late {
				testwait.Receive(t, "the in-time Stop answer after retry acceptance", returned)
				testserver.ExpectInterrupt(t, response, turn, agentstream.Stopped, []string{message.ID}, "")
			}
			awaitStopWork(t, served)

			attempts := readWithdrawnMessage(t, handler, message.ID).Deliveries
			if len(attempts) != 2 {
				t.Fatalf("attempts after Stop = %+v, want two", attempts)
			}
			first, second := attempts[0], attempts[1]
			if first.Attempt != 1 || first.WithdrawnAt == nil || first.AcceptedAt != nil {
				t.Errorf("attempt at the press = %+v, want only attempt 1 withdrawn and still unaccepted", first)
			}
			if second.Attempt != 2 || second.WithdrawnAt != nil {
				t.Errorf("retry after the press = %+v, want attempt 2 without a withdrawal", second)
			}
			if second.AcceptedAt == nil || !second.AcceptedAt.Equal(*accepted.AcceptedAt) ||
				second.AcceptedAs == nil || *second.AcceptedAs != *accepted.AcceptedAs || second.State != accepted.State {
				t.Errorf("retry after Stop = %+v, want acceptance and state unchanged from %+v", second, accepted.MessageDelivery)
			}
			want := model.CommentWithdrawnEventPayload{
				CommentID: message.ID, Attempt: 1, SessionID: apitest.InterruptTestSession,
				Target: "session:" + apitest.InterruptTestSession, TurnID: turn, DirectSessionID: apitest.InterruptTestSession,
			}
			if got := withdrawalEvents(t, database); len(got) != 1 || got[0].Payload != want {
				t.Fatalf("withdrawal events = %+v, want exactly one naming attempt 1: %+v", got, want)
			}
		})
	}
}

func TestTwoStopsAtOnceWithdrawTheAttemptOfEachPress(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		late bool
	}{
		{name: "the second in time"},
		{name: "the second late", late: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			uri, conn, seeds := agentstreamtest.Hub(t, apitest.InterruptTestSession)
			control := stopControlSubscription(t, uri, seeds[apitest.InterruptTestSession])
			fake := clocktest.New(time.Now())
			handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
				AgentStream: agentstream.NewNATS(conn), Clock: fake, EnvoyURL: apitest.WithdrawalListenerURL(t), Relay: true,
			})
			message := testserver.SendWithdrawalMessage(t, handler, "", apitest.InterruptTestSession)
			defer func() {
				fake.Set(fake.Now().Add(conversations.StopAnswerWaitForTest + conversations.LateStopAnswerWindowForTest))
			}()
			type pressedStop struct {
				deadline time.Time
				asked    *natsgo.Msg
				response *httptest.ResponseRecorder
				returned chan struct{}
			}
			press := func(turn string) pressedStop {
				fake.Set(fake.Now().Add(time.Millisecond))
				stop := pressedStop{
					deadline: fake.Now().Add(conversations.StopAnswerWaitForTest),
					response: httptest.NewRecorder(), returned: make(chan struct{}),
				}
				request := apitest.NewDispatchRequest(t, http.MethodPost, "/api/v1"+apitest.InterruptTestPath, conversations.AgentInterruptInputForTest{TurnID: turn}, "alice")
				go func() {
					defer close(stop.returned)
					handler.ServeHTTP(stop.response, request)
				}()
				var err error
				if stop.asked, err = control.NextMsgWithContext(testwait.Context(t)); err != nil {
					t.Fatalf("the session did not receive the Stop of %s: %v", turn, err)
				}
				awaitStopPressRead(t, fake, stop.deadline)
				return stop
			}
			withdrew := []byte(`{"v":1,"outcome":"stopped","withdrawn":["` + message.ID + `"]}`)

			first := press("first-turn")
			if retry := apitest.RetryDelivery(t, handler, message.ID, "steer", "alice"); retry.Code != http.StatusCreated {
				t.Fatalf("retry between the presses = %d %s, want 201", retry.Code, retry.Body)
			}
			second := press("second-turn")

			if err := first.asked.Respond(withdrew); err != nil {
				t.Fatal(err)
			}
			testwait.Receive(t, "the first Stop's answer", first.returned)
			testserver.ExpectInterrupt(t, first.response, "first-turn", agentstream.Stopped, []string{message.ID}, "")
			if row.late {
				fake.Set(second.deadline)
				testwait.Receive(t, "the second Stop's refusal before its answer", second.returned)
				expectStopRefusal(t, second.response, apicode.AgentNoAnswer, "The turn may still stop.")
			}
			if err := second.asked.Respond(withdrew); err != nil {
				t.Fatal(err)
			}
			if !row.late {
				testwait.Receive(t, "the second Stop's answer", second.returned)
				testserver.ExpectInterrupt(t, second.response, "second-turn", agentstream.Stopped, []string{message.ID}, "")
			}
			awaitStopWork(t, served)

			for _, attempt := range readWithdrawnMessage(t, handler, message.ID).Deliveries {
				if attempt.WithdrawnAt == nil {
					t.Errorf("attempt %d after both Stops = %+v, want it withdrawn", attempt.Attempt, attempt)
				}
			}
			var withdrawn []string
			for _, event := range withdrawalEvents(t, database) {
				withdrawn = append(withdrawn, fmt.Sprintf("attempt %d by %s", event.Payload.Attempt, event.Payload.TurnID))
			}
			if want := []string{"attempt 1 by first-turn", "attempt 2 by second-turn"}; !slices.Equal(withdrawn, want) {
				t.Errorf("the two Stops recorded %q, want %q", withdrawn, want)
			}
		})
	}
}

type heldPressRead struct {
	armed    atomic.Bool
	reached  chan struct{}
	returned chan struct{}
	release  <-chan struct{}
}

func (h *heldPressRead) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL != conversations.StopPressTimeQueryForTest || !h.armed.CompareAndSwap(true, false) {
		return ctx
	}
	close(h.reached)
	defer close(h.returned)
	select {
	case <-ctx.Done():
	case <-h.release:
	}
	return ctx
}

func (h *heldPressRead) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

type interruptCommitObserver struct {
	http.ResponseWriter
	beforeOK func()
}

func (w interruptCommitObserver) WriteHeader(status int) {
	if status == http.StatusOK {
		w.beforeOK()
	}
	w.ResponseWriter.WriteHeader(status)
}

func TestTheStopRouteAdmitsExactlyTheCallersTheSendRouteAdmits(t *testing.T) {
	t.Parallel()
	stream := agentstream.NewMemory()
	stream.SetInterrupt(apitest.InterruptTestSession, agentstream.Frame(`{"v":1,"outcome":"nothing_to_stop"}`))
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{AgentStream: stream})
	caller := testserver.NewBrokerCaller(t)
	type makeRequest func(path string, body any) *http.Request
	broker := func(name string, answer ciphertoken.Introspection) makeRequest {
		rig.Broker.Says(name, answer)
		return func(path string, body any) *http.Request {
			return caller.Presenting(t, http.MethodPost, path, name, body)
		}
	}
	browser := func(login string) makeRequest {
		return func(path string, body any) *http.Request {
			return apitest.NewDispatchRequest(t, http.MethodPost, path, body, login)
		}
	}
	bearer := func(token string) makeRequest {
		return func(path string, body any) *http.Request {
			return apitest.BrokerRequest(t, http.MethodPost, path, body, "Bearer "+token, "")
		}
	}
	person := broker("person", apitest.PersonScopedTokenAnswer(caller.Jkt))
	rows := []struct {
		name    string
		request makeRequest
	}{
		{"no credential", browser("")},
		{"person's browser", browser("alice")},
		{"another person's browser", browser("bob")},
		{"shared token", bearer("agent-token")},
		{"personal token with person", bearer(testserver.PersonalTokenHolding(t, rig.Database, model.ScopePerson))},
		{"personal token with no scope", bearer(testserver.PersonalTokenHolding(t, rig.Database))},
		{"broker token for a person", person},
		{"broker token for a project", broker("project", apitest.LiveNamedToken(caller.Jkt))},
		{"broker token for a service", broker("service", apitest.ServiceOnlyToken(caller.Jkt))},
		{"broker token for a machine login", broker("machine", apitest.MachineLoginToken(caller.Jkt))},
		{"broker token naming another session", func(path string, body any) *http.Request { return person(path+"?session=s-another", body) }},
		{"read-only token", broker("read", apitest.ReadOnlyToken(caller.Jkt))},
		{"read-only token with a cut", broker("cut", apitest.CutTokenAnswer(t, caller.Jkt, apitest.DatabaseCut(t, rig.Database)))},
		{"results token", broker("results", apitest.ResultsOnlyToken(caller.Jkt, apitest.ResultsTokenProject))},
		{"approve-only token", broker("approve", apitest.ApproveOnlyAnswer(caller.Jkt))},
	}
	refusal := func(response *httptest.ResponseRecorder) apitest.RefusalAnswer {
		return apitest.DecodeBody[apitest.RefusalAnswer](t, response)
	}
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		t.Run(prefix, func(t *testing.T) {
			base := prefix + "/agents/" + apitest.InterruptTestSession
			admitted := 0
			for _, row := range rows {
				t.Run(row.name, func(t *testing.T) {
					before := len(stream.Interrupts(apitest.InterruptTestSession))
					send := rig.Serve(row.request(base+"/messages", map[string]string{"body": "Send this", "delivery": "steer"}))
					stop := rig.Serve(row.request(base+"/interrupts", map[string]string{"turn_id": row.name}))
					got := stream.Interrupts(apitest.InterruptTestSession)[before:]
					if send.Code == http.StatusCreated {
						admitted++
						if stop.Code != http.StatusOK || !slices.Equal(got, []string{row.name}) {
							t.Fatalf("send admitted; stop = %d %s, calls = %v; want 200 and one interrupt", stop.Code, stop.Body, got)
						}
						return
					}
					if stop.Code != send.Code || refusal(stop).Code != refusal(send).Code || len(got) != 0 {
						t.Fatalf("send = %d %s; stop = %d %s, calls = %v; want the same refusal and no interrupt", send.Code, send.Body, stop.Code, stop.Body, got)
					}
				})
			}
			if admitted == 0 || admitted == len(rows) {
				t.Fatalf("send admitted %d of %d callers; want some admitted and some refused", admitted, len(rows))
			}
		})
	}
}

func TestTheStopRouteAnswersEachOutcomeTheSessionGives(t *testing.T) {
	t.Parallel()
	stream := agentstream.NewMemory()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{AgentStream: stream, EnvoyURL: apitest.WithdrawalListenerURL(t)})
	first := testserver.SendWithdrawalMessage(t, handler, "", apitest.InterruptTestSession)
	second := testserver.SendWithdrawalMessage(t, handler, "", apitest.InterruptTestSession)
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		const turn = "opaque:turn😀"
		stop := func() *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, handler, http.MethodPost, prefix+apitest.InterruptTestPath, conversations.AgentInterruptInputForTest{TurnID: turn}, "alice")
		}
		before := len(stream.Interrupts(apitest.InterruptTestSession))
		apitest.SetStopped(t, stream, apitest.InterruptTestSession, second.ID, first.ID)
		testserver.ExpectInterrupt(t, stop(), turn, agentstream.Stopped, []string{second.ID, first.ID}, "")
		apitest.SetStopped(t, stream, apitest.InterruptTestSession)
		testserver.ExpectInterrupt(t, stop(), turn, agentstream.Stopped, []string{}, "")
		stream.SetInterrupt(apitest.InterruptTestSession, agentstream.Frame(`{"v":1,"outcome":"nothing_to_stop"}`))
		testserver.ExpectInterrupt(t, stop(), turn, agentstream.NothingToStop, nil, "")
		stream.SetInterrupt(apitest.InterruptTestSession, agentstream.Frame(`{"v":1,"outcome":"cannot_stop","reason":"This session cannot stop its turns."}`))
		testserver.ExpectInterrupt(t, stop(), turn, agentstream.CannotStop, nil, "This session cannot stop its turns.")
		if got := stream.Interrupts(apitest.InterruptTestSession)[before:]; !slices.Equal(got, []string{turn, turn, turn, turn}) {
			t.Fatalf("%s published %v, want each submitted turn ID once", prefix, got)
		}
	}
}

// A stop reaches the session through the agent stream as a frame with no event, and a write's
// recipients are read from its events alone, so each answer the session gives calls the audience
// unknown: a stop that withdrew nothing, one that withdrew a message, whose withdrawal event names
// only some of what the stop reached, and a stop the session could not make.
func TestEveryStopTheSessionAnswersCallsItsAudienceUnknown(t *testing.T) {
	t.Parallel()
	stream := agentstream.NewMemory()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{AgentStream: stream, EnvoyURL: apitest.WithdrawalListenerURL(t)})
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		stop := func(answer string) {
			t.Helper()
			response := apitest.DispatchRequest(t, handler, http.MethodPost, prefix+apitest.InterruptTestPath, conversations.AgentInterruptInputForTest{TurnID: "turn"}, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("%s: the stop the session answered %s = %d %s, want 200", prefix, answer, response.Code, response.Body)
			}
			if recipients := apitest.DecodeBody[core.WriteRecipientFieldsForTest](t, response).Recipients; recipients == nil || recipients.Known {
				t.Errorf("%s: the stop the session answered %s named the recipients %+v, want an unknown audience", prefix, answer, recipients)
			}
		}
		apitest.SetStopped(t, stream, apitest.InterruptTestSession)
		stop("stopped, with nothing withdrawn")
		apitest.SetStopped(t, stream, apitest.InterruptTestSession, testserver.SendWithdrawalMessage(t, handler, "", apitest.InterruptTestSession).ID)
		stop("stopped, with a message withdrawn")
		stream.SetInterrupt(apitest.InterruptTestSession, agentstream.Frame(`{"v":1,"outcome":"cannot_stop","reason":"This session cannot stop its turns."}`))
		stop("cannot_stop")
	}
}

func TestShutdownEndsPendingLateStopWork(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		stalled bool
	}{
		{"waiting for a reply", false},
		{"transport stalled", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			testwait.Bubble(t, func(t testing.TB) {
				lifetime, shutdown := context.WithCancel(t.Context())
				defer shutdown()
				fake := clocktest.New(time.Now())
				start := fake.Now()
				deadline := start.Add(conversations.StopAnswerWaitForTest)
				defer fake.Set(deadline.Add(conversations.LateStopAnswerWindowForTest))
				releaseTransport := make(chan struct{})
				release := sync.OnceFunc(func() { close(releaseTransport) })
				defer release()
				pending := make(chan context.Context, 1)
				source := apitest.InterruptSource{Source: agentstream.NewMemory(), Answer: func(_, reply context.Context, _, _ string) (agentstream.Frame, error) {
					pending <- reply
					if row.stalled {
						<-releaseTransport
					}
					<-reply.Done()
					return nil, reply.Err()
				}}
				served := api.RegisterForTest(http.NewServeMux(), lifetime, core.Deps{AgentStream: source, Clock: fake})
				outcome := make(chan error, 1)
				go func() {
					_, err := api.ServerWaitForAgentStopForTest(served, t.Context(), model.Actor{}, apitest.InterruptTestSession, "pending", start, deadline, pressTimeAt(start))
					outcome <- err
				}()
				reply := testwait.Receive(t, "the pending Stop's reply context", pending)
				fake.Set(deadline)
				if err := testwait.Receive(t, "the Stop wait's deadline", outcome); !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("Stop wait error = %v, want deadline exceeded", err)
				}

				waited := make(chan struct{})
				go func() {
					defer close(waited)
					api.ServerBackgroundForTest(served).Stop()
					api.ServerWaitBackgroundForTest(served)
				}()
				synctest.Wait()
				select {
				case <-waited:
					t.Fatal("the background joins returned with a pending Stop")
				default:
				}
				shutdown()
				synctest.Wait()
				if row.stalled {
					select {
					case <-waited:
						t.Fatal("the background joins returned while the cancelled interrupt transport still ran and no exit deadline had passed")
					default:
					}
					release()
					synctest.Wait()
				}
				select {
				case <-waited:
				default:
					t.Fatal("the background joins did not return after lifetime cancellation and the interrupt transport's return")
				}
				if err := reply.Err(); !errors.Is(err, context.Canceled) {
					t.Fatalf("late reply context error = %v, want cancellation before the cutoff", err)
				}
			})
		})
	}
}

func TestTheStopRouteAnswersNoAnswerForASilentAbsentOrUnreadableSession(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	stream := agentstream.NewMemory()
	reached := make(chan struct{}, 1)
	source := apitest.InterruptSource{Source: stream, Answer: func(ctx, reply context.Context, session, turn string) (agentstream.Frame, error) {
		if turn == "silent" {
			reached <- struct{}{}
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return stream.Interrupt(ctx, reply, session, turn, "")
	}}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{AgentStream: source, Clock: fake})
	absent := testserver.PostInterrupt(t, handler, "absent")
	expectStopRefusal(t, absent, apicode.AgentNoAnswer, "no session is listening")
	expectStopCause(t, absent, "no responder")
	_, cases := agentstreamtest.StopCases(t)
	for _, row := range cases {
		if !row.Valid {
			t.Run(row.Name, func(t *testing.T) {
				stream.SetInterrupt(apitest.InterruptTestSession, agentstream.Frame(row.Value))
				unreadable := testserver.PostInterrupt(t, handler, "unreadable")
				expectStopRefusal(t, unreadable, apicode.AgentNoAnswer, "invalid stop answer")
				expectStopCause(t, unreadable, "unreadable answer")
			})
		}
	}
	request := apitest.NewDispatchRequest(t, http.MethodPost, "/api/v1"+apitest.InterruptTestPath, conversations.AgentInterruptInputForTest{TurnID: "silent"}, "alice").WithContext(t.Context())
	response := httptest.NewRecorder()
	done := make(chan struct{})
	deadline := fake.Now().Add(conversations.StopAnswerWaitForTest)
	go func() {
		defer close(done)
		handler.ServeHTTP(response, request)
	}()
	testwait.Receive(t, "the silent request reaching the relay", reached)
	fake.AwaitArmedAt(t, "the route's stop deadline", deadline)
	fake.Set(deadline)
	testwait.Receive(t, "the silent session's HTTP refusal", done)
	expectStopRefusal(t, response, apicode.AgentNoAnswer, "did not answer")
	expectStopCause(t, response, "timeout")
	if got := withdrawalEvents(t, database); len(got) != 0 {
		t.Fatalf("failed stops appended %+v", got)
	}
}

type stopWriters struct {
	agentstream.Source
	names chan string
}

func (s stopWriters) Interrupt(_, _ context.Context, _, _, writer string) (agentstream.Frame, error) {
	s.names <- writer
	return agentstream.Frame(`{"v":1,"outcome":"nothing_to_stop"}`), nil
}

func TestTheStopRouteNamesWhoStops(t *testing.T) {
	t.Parallel()
	source := stopWriters{agentstream.NewMemory(), make(chan string, 1)}
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{AgentStream: source})
	path, body := "/api/v1"+apitest.InterruptTestPath, conversations.AgentInterruptInputForTest{TurnID: "turn"}
	token := apitest.MintPersonalToken(t, handler, "alice", apitest.ActingTokenName, nil).Token

	apitest.DispatchRequest(t, handler, http.MethodPost, path, body, "alice")
	if got := testwait.Receive(t, "the person's stop", source.names); got != "person:alice" {
		t.Errorf("a person's stop is named %q", got)
	}
	apitest.AgentRequest(t, handler, http.MethodPost, path+"?session="+apitest.ActingSession, body, token)
	if got := testwait.Receive(t, "the agent's stop", source.names); got != "agent:"+apitest.ActingSession {
		t.Errorf("the stop of an agent with a person's token is named %q", got)
	}
}

func TestTheStopRouteRefusesASessionIDThatIsNoUUIDBeforeAnySubject(t *testing.T) {
	t.Parallel()
	calls := 0
	source := apitest.InterruptSource{Source: agentstream.NewMemory(), Answer: func(context.Context, context.Context, string, string) (agentstream.Frame, error) {
		calls++
		return nil, agentstream.ErrNoResponder
	}}
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{AgentStream: source})
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		for _, id := range []string{"%2A", "%3E", "a.b", "not-a-uuid", "." + apitest.InterruptTestSession + "."} {
			response := apitest.DispatchRequest(t, handler, http.MethodPost, prefix+"/agents/"+id+"/interrupts", conversations.AgentInterruptInputForTest{TurnID: "turn"}, "alice")
			expectStopRefusal(t, response, apicode.SessionIDInput, "session uuid")
		}
	}
	if calls != 0 {
		t.Fatalf("invalid session IDs reached the relay %d times", calls)
	}
}

func TestTheStopRouteRefusesABodyWithNoTurnOrAnOversizedTurn(t *testing.T) {
	t.Parallel()
	stream := agentstream.NewMemory()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{AgentStream: stream})
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		path := prefix + apitest.InterruptTestPath
		expectStopRefusal(t, apitest.DispatchRequest(t, handler, http.MethodPost, path, nil, "alice"), apicode.InvalidJSON, "invalid JSON body")
		for _, body := range []any{
			map[string]any{}, map[string]any{"turn_id": nil}, conversations.AgentInterruptInputForTest{},
			conversations.AgentInterruptInputForTest{TurnID: strings.Repeat("😀", contracts.AgentStreamTurnIDChars+1)},
		} {
			expectStopRefusal(t, apitest.DispatchRequest(t, handler, http.MethodPost, path, body, "alice"), apicode.InterruptInput, "turn_id")
		}
	}
	if calls := stream.Interrupts(apitest.InterruptTestSession); len(calls) != 0 {
		t.Fatalf("invalid turns reached the relay: %v", calls)
	}
}

func TestTheStopRouteWithNoRelayIsStreamUnavailable(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	expectStopRefusal(t, testserver.PostInterrupt(t, handler, "turn"), apicode.StreamUnavailable, "no agent stream relay")
	source := apitest.InterruptSource{Source: agentstream.NewMemory(), Answer: func(context.Context, context.Context, string, string) (agentstream.Frame, error) {
		return nil, errors.New("test transport could not publish")
	}}
	handler, _, _ = testserver.NewTestServer(t, testserver.TestServerOptions{AgentStream: source})
	expectStopRefusal(t, testserver.PostInterrupt(t, handler, "turn"), apicode.StreamUnavailable, "relay could not request a stop")
}

const (
	withdrawalHeldRole  = "stop-target-role"
	withdrawalOtherRole = "another-role"
)

func seedRolePost(t *testing.T, database *store.Store, issue, role string) string {
	t.Helper()
	var id string
	if err := database.Pool.QueryRow(t.Context(), `
		insert into comments (issue_key, author, body) values ($1, '{"kind":"user","id":"alice"}', 'For the role.')
		returning id::text
	`, issue).Scan(&id); err != nil {
		t.Fatalf("seed a post to role:%s: %v", role, err)
	}
	apitest.SeedExec(t, database, "a mention of role:"+role, `
		insert into comment_mentions (comment_id, target, delivery) values ($1, $2, 'steer')
	`, id, "role:"+role)
	return id
}

func seedRoleQueuedPost(t *testing.T, database *store.Store, issue, role string) string {
	t.Helper()
	id := seedRolePost(t, database, issue, role)
	apitest.SeedExec(t, database, "an attempt queued for role:"+role, `
		insert into comment_deliveries (comment_id, target, attempt, delivery, state, queues_unknown_session)
		values ($1, $2, 1, 'steer', 'queued', true)
	`, id, "role:"+role)
	return id
}

// The role rows prove that a stop also marks the newest attempt, of two that name no session, of a
// message whose target is a role the stopping session holds; marks the attempt that names the
// session, not a newer failed one that names no session, of another message to that role; and
// marks nothing on a message queued for a role it does not hold.
func TestAStopRecordsEachWithdrawnMessageOnItsAttemptToThisSession(t *testing.T) {
	t.Parallel()
	stream := agentstream.NewMemory()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{AgentStream: stream, EnvoyURL: apitest.WithdrawalListenerURL(t, withdrawalHeldRole)})
	first := testserver.SendWithdrawalMessage(t, handler, "", apitest.InterruptTestSession)
	second := testserver.SendWithdrawalMessage(t, handler, "", apitest.InterruptTestSession)
	apitest.SeedExec(t, database, "a newer attempt to the same session and a later one elsewhere", `
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state)
		values ($1, 'session:' || $2, 2, 'steer', $2, 'queued'), ($1, 'session:' || $2, 3, 'steer', 'another-session', 'queued')
	`, first.ID, apitest.InterruptTestSession)
	apitest.SetStopped(t, stream, apitest.InterruptTestSession, second.ID, first.ID, second.ID)
	testserver.ExpectInterrupt(t, testserver.PostInterrupt(t, handler, "turn"), "turn", agentstream.Stopped, []string{second.ID, first.ID}, "")
	if got := readWithdrawnMessage(t, handler, first.ID).Deliveries; len(got) != 3 ||
		got[0].WithdrawnAt != nil || got[1].WithdrawnAt == nil || got[2].WithdrawnAt != nil {
		t.Fatalf("withdrawal marks on three attempts = %+v, want one on attempt 2", got)
	}
	if got := readWithdrawnMessage(t, handler, second.ID).Deliveries; len(got) != 1 || got[0].WithdrawnAt == nil {
		t.Fatalf("withdrawal marks = %+v, want one", got)
	}
	issue := apitest.CreateInteractionIssue(t, handler, "STOP", "Test role withdrawal", "Spec").Key
	held := seedRoleQueuedPost(t, database, issue, withdrawalHeldRole)
	apitest.SeedExec(t, database, "a second attempt queued for role:"+withdrawalHeldRole, `
		insert into comment_deliveries (comment_id, target, attempt, delivery, state, queues_unknown_session)
		values ($1, $2, 2, 'steer', 'queued', true)
	`, held, "role:"+withdrawalHeldRole)
	unheld := seedRoleQueuedPost(t, database, issue, withdrawalOtherRole)
	failed := seedRolePost(t, database, issue, withdrawalHeldRole)
	apitest.SeedExec(t, database, "an attempt sent to the holder of role:"+withdrawalHeldRole+" and a newer failed one naming no session", `
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, queues_unknown_session)
		values ($1, $2, 1, 'steer', $3, 'sent', true), ($1, $2, 2, 'steer', null, 'failed', true)
	`, failed, "role:"+withdrawalHeldRole, apitest.InterruptTestSession)
	apitest.SetStopped(t, stream, apitest.InterruptTestSession, unheld, held, failed)
	roleStop := testserver.PostInterrupt(t, handler, "role turn")
	if got := readWithdrawnMessage(t, handler, held).Deliveries; len(got) != 2 || got[0].WithdrawnAt != nil || got[1].WithdrawnAt == nil {
		t.Fatalf("withdrawal marks on two attempts of the message queued for role:%s = %+v, want one on attempt 2", withdrawalHeldRole, got)
	}
	if got := readWithdrawnMessage(t, handler, unheld).Deliveries; len(got) != 1 || got[0].WithdrawnAt != nil {
		t.Fatalf("withdrawal marks on the message queued for role:%s = %+v, want none", withdrawalOtherRole, got)
	}
	if got := readWithdrawnMessage(t, handler, failed).Deliveries; len(got) != 2 || got[0].WithdrawnAt == nil || got[1].WithdrawnAt != nil {
		t.Fatalf("withdrawal marks on an attempt sent to %s and a newer failed one naming no session = %+v, want one on attempt 1", apitest.InterruptTestSession, got)
	}
	testserver.ExpectInterrupt(t, roleStop, "role turn", agentstream.Stopped, []string{held, failed}, "")
	events := withdrawalEvents(t, database)
	if len(events) != 4 {
		t.Fatalf("withdrawal events = %+v, want four", events)
	}
	for i, id := range []string{second.ID, first.ID} {
		want := model.CommentWithdrawnEventPayload{CommentID: id, Attempt: i + 1, SessionID: apitest.InterruptTestSession, Target: "session:" + apitest.InterruptTestSession, TurnID: "turn", DirectSessionID: apitest.InterruptTestSession}
		if event := events[i]; event.Payload != want || event.Actor.ID != "alice" || event.Actor.Kind != "user" ||
			event.Issue != nil || event.Seq != 0 || event.Notify {
			t.Errorf("withdrawal[%d] = %+v, want %+v as alice, direct and quiet", i, event, want)
		}
	}
	for i, marked := range []struct {
		id      string
		attempt int
	}{{held, 2}, {failed, 1}} {
		want := model.CommentWithdrawnEventPayload{CommentID: marked.id, Attempt: marked.attempt, SessionID: apitest.InterruptTestSession, Target: "role:" + withdrawalHeldRole, TurnID: "role turn"}
		if event := events[2+i]; event.Payload != want || event.Actor.ID != "alice" || event.Actor.Kind != "user" ||
			event.Issue == nil || *event.Issue != issue || event.Seq == 0 || event.Notify {
			t.Errorf("withdrawal[%d] = %+v, want %+v as alice, on %s and quiet", 2+i, event, want, issue)
		}
	}
}

type failingRegistry struct {
	URL                  string
	mu                   sync.Mutex
	status, left, failed int
}

func newFailingRegistry(t *testing.T) *failingRegistry {
	t.Helper()
	delivering, err := url.Parse(apitest.WithdrawalListenerURL(t, withdrawalHeldRole))
	if err != nil {
		t.Fatalf("parse the delivering listener's URL: %v", err)
	}
	relayed := httputil.NewSingleHostReverseProxy(delivering)
	registry := &failingRegistry{}
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/v1/registry/"+apitest.InterruptTestSession {
			if status, failing := registry.take(); failing {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(status)
				_, _ = io.WriteString(w, `{"error":"the registry cannot be read now"}`)
				return
			}
		}
		relayed.ServeHTTP(w, r)
	}))
	testcleanup.Add(t, front.Close)
	registry.URL = front.URL
	return registry
}

func (f *failingRegistry) fail(status, reads int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status, f.left, f.failed = status, reads, 0
}

func (f *failingRegistry) take() (int, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.left == 0 {
		return 0, false
	}
	if f.left > 0 {
		f.left--
	}
	f.failed++
	return f.status, true
}

func (f *failingRegistry) Failed() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.failed
}

// A read of the stopping session's roles that the listener does not answer, here two 503s, is
// made again until the listener answers, and the stop then records the withdrawal of the message
// queued for the role the session holds.
func TestAStopReadsTheSessionsRolesAgainUntilTheListenerAnswers(t *testing.T) {
	t.Parallel()
	stream := agentstream.NewMemory()
	registry := newFailingRegistry(t)
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{AgentStream: stream, EnvoyURL: registry.URL})
	issue := apitest.CreateInteractionIssue(t, handler, "STOP", "Test role withdrawal", "Spec").Key
	held := seedRoleQueuedPost(t, database, issue, withdrawalHeldRole)
	apitest.SetStopped(t, stream, apitest.InterruptTestSession, held)
	registry.fail(http.StatusServiceUnavailable, 2)
	testserver.ExpectInterrupt(t, testserver.PostInterrupt(t, handler, "role turn"), "role turn", agentstream.Stopped, []string{held}, "")
	if failed := registry.Failed(); failed != 2 {
		t.Fatalf("the listener failed %d reads of the session's roles, want 2", failed)
	}
	if got := readWithdrawnMessage(t, handler, held).Deliveries; len(got) != 1 || got[0].WithdrawnAt == nil {
		t.Fatalf("withdrawal marks on the message queued for role:%s = %+v, want one", withdrawalHeldRole, got)
	}
	want := model.CommentWithdrawnEventPayload{CommentID: held, Attempt: 1, SessionID: apitest.InterruptTestSession, Target: "role:" + withdrawalHeldRole, TurnID: "role turn"}
	if got := withdrawalEvents(t, database); len(got) != 1 || got[0].Payload != want {
		t.Fatalf("withdrawal events = %+v, want one with payload %+v", got, want)
	}
}

// A message to a role the stopping session holds, whose attempt from before the stop press is
// pending when the stop reads which withdrawn messages are queued for a role, and which the relay
// settles queued, naming no session, before the stop locks the message's owner, is withdrawn: the
// stop marks that attempt, records its withdrawal and names the message in its answer.
func TestAStopWithdrawsAMessageWhoseRoleAttemptIsQueuedAfterItsFirstRead(t *testing.T) {
	t.Parallel()
	stream := agentstream.NewMemory()
	commits := storetest.NewCommitBetweenReads("d.session_id is null and d.state = 'queued'")
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{AgentStream: stream, EnvoyURL: apitest.WithdrawalListenerURL(t, withdrawalHeldRole), Tracer: commits})
	issue := apitest.CreateInteractionIssue(t, handler, "STOP", "Test role withdrawal", "Spec").Key
	held := seedRolePost(t, database, issue, withdrawalHeldRole)
	apitest.SeedExec(t, database, "an attempt to role:"+withdrawalHeldRole+" that the relay has not settled", `
		insert into comment_deliveries (comment_id, target, attempt, delivery, state, queues_unknown_session)
		values ($1, $2, 1, 'steer', 'pending', true)
	`, held, "role:"+withdrawalHeldRole)
	apitest.SetStopped(t, stream, apitest.InterruptTestSession, held)
	var settled int64
	var settleErr error
	commits.Arm(func() {
		tag, err := database.Pool.Exec(t.Context(), `
			update comment_deliveries set state = 'queued'
			where comment_id = $1 and target = $2 and attempt = 1 and session_id is null and state = 'pending'
		`, held, "role:"+withdrawalHeldRole)
		settled, settleErr = tag.RowsAffected(), err
	})
	stop := testserver.PostInterrupt(t, handler, "role turn")
	if !commits.Fired() {
		t.Fatal("the relay's settle did not commit at the end of the stop's read of the messages queued for a role")
	}
	if settleErr != nil || settled != 1 {
		t.Fatalf("the relay's settle of the pending attempt as queued changed %d rows (%v), want 1", settled, settleErr)
	}
	testserver.ExpectInterrupt(t, stop, "role turn", agentstream.Stopped, []string{held}, "")
	if got := readWithdrawnMessage(t, handler, held).Deliveries; len(got) != 1 || got[0].State != model.DeliveryStateQueued || got[0].WithdrawnAt == nil {
		t.Fatalf("attempts of the message queued for role:%s after the stop = %+v, want attempt 1 queued and withdrawn", withdrawalHeldRole, got)
	}
	want := model.CommentWithdrawnEventPayload{CommentID: held, Attempt: 1, SessionID: apitest.InterruptTestSession, Target: "role:" + withdrawalHeldRole, TurnID: "role turn"}
	if got := withdrawalEvents(t, database); len(got) != 1 || got[0].Payload != want {
		t.Fatalf("withdrawal events = %+v, want one with payload %+v", got, want)
	}
}

// A stop whose read of the session's roles fails still records the withdrawal of the message sent to
// the session itself, whose attempt names the session whatever roles it holds, and answers 503
// ENVOY_UNAVAILABLE that names it as recorded and names the message queued for a role, whose
// withdrawal depends on those roles, as unresolved and not recorded. A listener that does not
// answer is asked again after a wait on the server's clock until the role read's deadline, half
// the withdrawal write's, and the write commits before its own deadline. When the listener answers
// the read with a failure of its own, a 500, which asking again repeats, the stop answers at once,
// the fake clock never moved. The session has stopped, so a second Stop finds no turn to stop and
// changes nothing.
func TestAStopWhoseRoleReadFailsRecordsTheWithdrawalsPinnedToTheSession(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		status   int
		deadline bool
	}{
		{name: "the listener does not answer until the role read's deadline", status: http.StatusServiceUnavailable, deadline: true},
		{name: "the listener refuses the read", status: http.StatusInternalServerError},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			stream := agentstream.NewMemory()
			registry := newFailingRegistry(t)
			fake := clocktest.New(time.Now())
			handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{AgentStream: stream, Clock: fake, EnvoyURL: registry.URL})
			direct := testserver.SendWithdrawalMessage(t, handler, "", apitest.InterruptTestSession)
			issue := apitest.CreateInteractionIssue(t, handler, "STOP", "Test role withdrawal", "Spec").Key
			held := seedRoleQueuedPost(t, database, issue, withdrawalHeldRole)
			apitest.SetStopped(t, stream, apitest.InterruptTestSession, direct.ID, held)
			registry.fail(row.status, -1)
			start := fake.Now()
			stopped := make(chan *httptest.ResponseRecorder, 1)
			go func() { stopped <- testserver.PostInterrupt(t, handler, "role turn") }()
			if row.deadline {
				firstWait := start.Add(conversations.StoppingRolesBackoffForTest.Base)
				rolesDeadline := start.Add(api.ServerKeyedRunLimitForTest(served) / 2)
				testwait.UntilBeforeAnswer(t, "the stop's wait to read the session's roles again and the role read's deadline, armed on the server's clock", "the stop", stopped, func() ([]time.Time, bool) {
					armed := fake.Armed()
					return armed, slices.ContainsFunc(armed, firstWait.Equal) && slices.ContainsFunc(armed, rolesDeadline.Equal)
				})
				fake.Set(rolesDeadline)
			}
			refused := testwait.Receive(t, "the stop to answer", stopped)
			expectStopRefusal(t, refused, apicode.EnvoyUnavailable, "unresolved and not recorded: "+held+";")
			if recorded := "the recorded withdrawals are " + direct.ID; !strings.Contains(apitest.DecodeBody[apitest.RefusalAnswer](t, refused).Error, recorded) {
				t.Fatalf("stop = %s, want it to name %q", refused.Body, recorded)
			}
			awaitStopWork(t, served)
			if got := readWithdrawnMessage(t, handler, direct.ID).Deliveries; len(got) != 1 || got[0].WithdrawnAt == nil {
				t.Fatalf("withdrawal marks on the message sent to the session = %+v, want one", got)
			}
			for _, attempt := range readWithdrawnMessage(t, handler, held).Deliveries {
				if attempt.WithdrawnAt != nil {
					t.Errorf("attempt %d of the message queued for role:%s is withdrawn at %v, want no withdrawal recorded", attempt.Attempt, withdrawalHeldRole, attempt.WithdrawnAt)
				}
			}
			want := model.CommentWithdrawnEventPayload{CommentID: direct.ID, Attempt: 1, SessionID: apitest.InterruptTestSession, Target: "session:" + apitest.InterruptTestSession, TurnID: "role turn", DirectSessionID: apitest.InterruptTestSession}
			if got := withdrawalEvents(t, database); len(got) != 1 || got[0].Payload != want {
				t.Fatalf("withdrawal events = %+v, want one with payload %+v", got, want)
			}
			stream.SetInterrupt(apitest.InterruptTestSession, agentstream.Frame(`{"v":1,"outcome":"nothing_to_stop"}`))
			testserver.ExpectInterrupt(t, testserver.PostInterrupt(t, handler, "role turn"), "role turn", agentstream.NothingToStop, nil, "")
			if got := withdrawalEvents(t, database); len(got) != 1 || got[0].Payload != want {
				t.Fatalf("withdrawal events after a second Stop = %+v, want the one with payload %+v", got, want)
			}
		})
	}
}

// The session has stopped before its answer is recorded, and a second request would find no turn to
// stop. So neither limit of a request holds for that record: behind a busy issue it outlasts the
// longest wait of a request, and it waits where a full queue refuses the next request.
func TestAStopRecordsWhatItWithdrewOnceABusyIssueIsFree(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		full  bool
		limit time.Duration
	}{
		{"past the longest wait of a request", false, 200 * time.Millisecond},
		{"behind a full queue", true, time.Minute},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			stream := agentstream.NewMemory()
			handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{AgentStream: stream, EnvoyURL: apitest.WithdrawalListenerURL(t)})
			issue := testserver.CreateTestIssue(t, handler, "TEST", "Busy")
			message := testserver.SendWithdrawalMessage(t, handler, issue, apitest.InterruptTestSession)
			apitest.SetStopped(t, stream, apitest.InterruptTestSession, message.ID)
			limits := database.Pool.TurnLimits()
			limits.Wait, limits.Requests = test.limit, 3
			database.Pool.SetTurnLimitsForTest(limits)
			comment := func(body string) *httptest.ResponseRecorder {
				return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue+"/comments", map[string]any{"body": body}, "alice")
			}

			hold := apitest.HoldIssueElsewhere(t, storetest.SecondProcess(t, database), issue)
			waiting := 0
			if test.full {
				waiting = limits.Requests
			}
			comments := make(chan int, waiting)
			for range waiting {
				go func() { comments <- comment("It waits.").Code }()
			}
			awaitWriters := func(writers int) {
				t.Helper()
				storetest.WaitForLockWaiters(t, hold.Tx, 1)
				testwait.Until(t, "the writers behind the busy issue to wait", func() (int, bool) {
					inMemory := database.Pool.WritersInMemoryForTest()
					return inMemory, inMemory == writers-1
				})
			}
			if waiting > 0 {
				awaitWriters(waiting)
			}
			stopped := make(chan *httptest.ResponseRecorder, 1)
			go func() { stopped <- testserver.PostInterrupt(t, handler, "turn") }()
			awaitWriters(waiting + 1)
			if refused := comment("One more."); refused.Code != http.StatusTooManyRequests {
				t.Fatalf("a comment past the limit answered HTTP %d %s, want it refused", refused.Code, refused.Body)
			}
			hold.Release()
			testserver.ExpectInterrupt(t, testwait.Receive(t, "the stop to answer", stopped), "turn", agentstream.Stopped, []string{message.ID}, "")
			for range waiting {
				if code := testwait.Receive(t, "a comment that waited", comments); code != http.StatusCreated {
					t.Errorf("a comment that waited answered HTTP %d, want 201", code)
				}
			}
			if got := readWithdrawnMessage(t, handler, message.ID).Deliveries; len(got) != 1 || got[0].WithdrawnAt == nil {
				t.Fatalf("withdrawal marks = %+v, want one", got)
			}
			if events := withdrawalEvents(t, database); len(events) != 1 {
				t.Fatalf("withdrawal events = %+v, want one", events)
			}
		})
	}
}

// A Stop's press time is read from the database's clock, and here that read is held, as a slow
// database would hold it. The session is still asked. An answer that withdraws nothing reaches the
// caller while the read is held. An answer that withdraws a message waits for the read, which ends
// at the Stop's answer deadline; the caller then gets the record failure, and nothing is withdrawn.
func TestAStopReachesTheSessionWhileItsPressTimeReadIsHeld(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		withdraws bool
	}{
		{name: "answer withdraws nothing"},
		{name: "answer withdraws a message", withdraws: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			const turn = "held-press"
			asked := make(chan struct{})
			answers := make(chan agentstream.Frame)
			ended := t.Context().Done()
			source := apitest.InterruptSource{Source: agentstream.NewMemory(), Answer: func(send, _ context.Context, _, _ string) (agentstream.Frame, error) {
				close(asked)
				select {
				case frame := <-answers:
					return frame, nil
				case <-send.Done():
					return nil, send.Err()
				case <-ended:
					return nil, context.Canceled
				}
			}}
			release, _ := apitest.HeldUntilReleased(t)
			held := &heldPressRead{reached: make(chan struct{}), returned: make(chan struct{}), release: release}
			fake := clocktest.New(time.Now())
			handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{AgentStream: source, Clock: fake, EnvoyURL: apitest.WithdrawalListenerURL(t), Tracer: held})
			withdrawn := []string{}
			if row.withdraws {
				withdrawn = append(withdrawn, testserver.SendWithdrawalMessage(t, handler, "", apitest.InterruptTestSession).ID)
			}
			answer, err := json.Marshal(map[string]any{"v": 1, "outcome": "stopped", "withdrawn": withdrawn})
			if err != nil {
				t.Fatal(err)
			}
			start := fake.Now()
			deadline := start.Add(conversations.StopAnswerWaitForTest)
			defer fake.Set(deadline.Add(conversations.LateStopAnswerWindowForTest))

			request := apitest.NewDispatchRequest(t, http.MethodPost, "/api/v1"+apitest.InterruptTestPath, conversations.AgentInterruptInputForTest{TurnID: turn}, "alice")
			response := httptest.NewRecorder()
			returned := make(chan struct{})
			held.armed.Store(true)
			go func() {
				defer close(returned)
				handler.ServeHTTP(response, request)
			}()
			testwait.Receive(t, "the Stop to ask the session while its press-time read is held", asked)
			testwait.Receive(t, "the Stop's press-time read to be held", held.reached)
			answers <- answer
			if !row.withdraws {
				testwait.Receive(t, "the Stop's answer while its press-time read is held", returned)
				testserver.ExpectInterrupt(t, response, turn, agentstream.Stopped, []string{}, "")
				select {
				case <-held.returned:
					t.Fatal("the press-time read returned before the Stop's deadline")
				default:
				}
			} else {
				fake.AwaitArmedAt(t, "the in-time Stop's withdrawal write", start.Add(api.ServerKeyedRunLimitForTest(served)))
				select {
				case <-returned:
					t.Fatalf("the Stop answered %d %s before its press-time read ended", response.Code, response.Body)
				default:
				}
				fake.Set(deadline)
				testwait.Receive(t, "the Stop's answer once its press-time read ran out its deadline", returned)
				expectStopRefusal(t, response, apicode.InternalError, "internal server error")
				if got := withdrawalEvents(t, database); len(got) != 0 {
					t.Fatalf("a Stop with no press time wrote withdrawal events %+v", got)
				}
			}
			awaitStopWork(t, served)
		})
	}
}

func TestAStopRecordsNothingForAMessageToAnotherSessionOrNoMessage(t *testing.T) {
	t.Parallel()
	stream := agentstream.NewMemory()
	logs, logger := apitest.ServerLog()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{AgentStream: stream, EnvoyURL: apitest.WithdrawalListenerURL(t), Logger: logger})
	other := testserver.SendWithdrawalMessage(t, handler, "", apitest.OtherInterruptTestSession)
	apitest.SetStopped(t, stream, apitest.InterruptTestSession, other.ID, uuid.NewString(), "not-a-uuid")
	testserver.ExpectInterrupt(t, testserver.PostInterrupt(t, handler, "turn"), "turn", agentstream.Stopped, []string{}, "")
	if events := withdrawalEvents(t, database); len(events) != 0 {
		t.Fatalf("skipped withdrawals appended %+v", events)
	}
	if got := readWithdrawnMessage(t, handler, other.ID).Deliveries[0].WithdrawnAt; got != nil {
		t.Fatalf("attempt to another session was withdrawn at %v", got)
	}
	api.ServerDetachedForTest(served).Wait()
	lines := slices.Collect(strings.Lines(logs.Lines("dispatch: agent stop")))
	if len(lines) != 1 || !strings.Contains(lines[0], "withdrawn_recorded=0 withdrawn_skipped=3") {
		t.Fatalf("stop logs = %v, want zero recorded and three skipped", lines)
	}
}

func TestASecondAnswerNamingTheSameMessageWritesNothingMore(t *testing.T) {
	t.Parallel()
	stream := agentstream.NewMemory()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{AgentStream: stream, EnvoyURL: apitest.WithdrawalListenerURL(t)})
	message := testserver.SendWithdrawalMessage(t, handler, "", apitest.InterruptTestSession)
	apitest.SetStopped(t, stream, apitest.InterruptTestSession, message.ID)
	testserver.ExpectInterrupt(t, testserver.PostInterrupt(t, handler, "first"), "first", agentstream.Stopped, []string{message.ID}, "")
	first := readWithdrawnMessage(t, handler, message.ID).Deliveries[0].WithdrawnAt
	testserver.ExpectInterrupt(t, testserver.PostInterrupt(t, handler, "second"), "second", agentstream.Stopped, []string{message.ID}, "")
	after := readWithdrawnMessage(t, handler, message.ID).Deliveries[0].WithdrawnAt
	if first == nil || after == nil || !first.Equal(*after) {
		t.Fatalf("withdrawn_at before = %v, after = %v; want same timestamp", first, after)
	}
	if got := withdrawalEvents(t, database); len(got) != 1 || got[0].Payload.TurnID != "first" {
		t.Fatalf("withdrawal events = %+v, want just the first stop", got)
	}
}

func TestAWithdrawalOfAnIssueMessageAndADirectMessageLocksBothOwners(t *testing.T) {
	t.Parallel()
	stream := agentstream.NewMemory()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{AgentStream: stream, EnvoyURL: apitest.WithdrawalListenerURL(t)})
	issue := apitest.CreateInteractionIssue(t, handler, "STOP", "Test issue withdrawal", "Spec")
	onIssue := testserver.SendWithdrawalMessage(t, handler, issue.Key, apitest.InterruptTestSession)
	direct := testserver.SendWithdrawalMessage(t, handler, "", apitest.InterruptTestSession)
	apitest.SetStopped(t, stream, apitest.InterruptTestSession, direct.ID, onIssue.ID)
	testserver.ExpectInterrupt(t, testserver.PostInterrupt(t, handler, "both"), "both", agentstream.Stopped, []string{direct.ID, onIssue.ID}, "")
	got := withdrawalEvents(t, database)
	if len(got) != 2 || got[0].Issue != nil || got[0].Seq != 0 || got[0].Notify ||
		got[1].Issue == nil || *got[1].Issue != issue.Key || got[1].Seq == 0 || got[1].Notify {
		t.Fatalf("withdrawal event ownership = %+v; want a quiet direct event and a quiet issue event", got)
	}
	for _, event := range got {
		if event.PublishedAt == nil || len(event.Destinations) != 0 {
			t.Errorf("withdrawal event %d: published_at=%v destinations=%v, want settled without any Envoy destination", event.ID, event.PublishedAt, event.Destinations)
		}
	}
}

func TestAReadAtACutCarriesAWithdrawalOnlyFromItsTime(t *testing.T) {
	t.Parallel()
	stream := agentstream.NewMemory()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{AgentStream: stream, EnvoyURL: apitest.WithdrawalListenerURL(t)})
	message := testserver.SendWithdrawalMessage(t, handler, "", apitest.InterruptTestSession)
	before := apitest.DatabaseClock(t, database)
	apitest.SetStopped(t, stream, apitest.InterruptTestSession, message.ID)
	testserver.ExpectInterrupt(t, testserver.PostInterrupt(t, handler, "turn"), "turn", agentstream.Stopped, []string{message.ID}, "")
	after := apitest.DatabaseClock(t, database)
	for _, row := range []struct {
		cut       time.Time
		withdrawn bool
	}{{before, false}, {after, true}} {
		read := apitest.GetRaw(t, handler, "/api/v1/messages/"+message.ID+"?as_of="+row.cut.UTC().Format(time.RFC3339Nano))
		got := apitest.DecodeAnswer[conversations.MessageReadForTest](t, read).Message.Deliveries
		if len(got) != 1 || (got[0].WithdrawnAt != nil) != row.withdrawn {
			t.Fatalf("delivery at %v = %+v, want withdrawal %t", row.cut, got, row.withdrawn)
		}
	}
}

func TestAKeyedStopRecoversWithdrawalsAfterItsCommitFails(t *testing.T) {
	t.Parallel()
	for name, invocation := range map[string]string{"under a plain key": "", "as a step of an invocation": "recover-withdrawal"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			keyedStopRecoversWithdrawals(t, invocation)
		})
	}
}

func keyedStopRecoversWithdrawals(t *testing.T, invocation string) {
	t.Helper()
	stream := agentstream.NewMemory()
	var stops atomic.Int32
	source := apitest.InterruptSource{Source: stream, Answer: func(ctx, reply context.Context, session, turn string) (agentstream.Frame, error) {
		if stops.Add(1) > 1 {
			return agentstream.Frame(`{"v":1,"outcome":"nothing_to_stop"}`), nil
		}
		return stream.Interrupt(ctx, reply, session, turn, "")
	}}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{AgentStream: source, EnvoyURL: apitest.WithdrawalListenerURL(t)})
	message := testserver.SendWithdrawalMessage(t, handler, "", apitest.InterruptTestSession)
	apitest.SetStopped(t, stream, apitest.InterruptTestSession, message.ID, "\x00", "not-a-message-id", message.ID)
	key := uuid.NewString()
	token := testserver.PersonalTokenHolding(t, database, model.ScopePerson)
	send := func(step store.BeforeCommit) *httptest.ResponseRecorder {
		body := conversations.AgentInterruptInputForTest{TurnID: "recover-withdrawal"}
		request := apitest.NewDispatchRequest(t, http.MethodPost, "/api/v2"+apitest.InterruptTestPath, body, "alice")
		if step != nil {
			request = apitest.BrokerRequest(t, http.MethodPost, "/api/v2"+apitest.InterruptTestPath, body, "Bearer "+token, "")
		}
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		if invocation != "" {
			request.Header.Set(contracts.DispatchInvocationIDHeader, invocation)
			request.Header.Set(contracts.DispatchInvocationDigestHeader, strings.Repeat("a", 64))
		}
		if step != nil {
			request = request.WithContext(store.WithBeforeRequestWriteCommit(request.Context(), step))
		}
		answer := httptest.NewRecorder()
		handler.ServeHTTP(answer, request)
		return answer
	}
	refusedCommit := false
	first := send(func(ctx context.Context, tx pgx.Tx) error {
		if refusedCommit {
			return nil
		}
		var writesWithdrawal bool
		if err := tx.QueryRow(ctx, `
			select exists (
				select 1 from pg_locks
				where pid = pg_backend_pid() and relation = 'comment_deliveries'::regclass
				  and mode = 'RowExclusiveLock'
			)`).Scan(&writesWithdrawal); err != nil {
			return err
		}
		if !writesWithdrawal {
			return nil
		}
		refusedCommit = true
		return errors.New("refuse the withdrawal commit once")
	})
	if first.Code < http.StatusInternalServerError || !refusedCommit {
		t.Fatalf("failed withdrawal commit answered %d %s, commit refused %t", first.Code, first.Body, refusedCommit)
	}
	if got := withdrawalEvents(t, database); len(got) != 0 {
		t.Fatalf("failed withdrawal commit left events %+v", got)
	}
	if got := readWithdrawnMessage(t, handler, message.ID).Deliveries; len(got) != 1 || got[0].WithdrawnAt != nil {
		t.Fatalf("failed withdrawal commit left attempts %+v", got)
	}
	testserver.ExpectInterrupt(t, send(nil), "recover-withdrawal", agentstream.Stopped, []string{message.ID}, "")
	want := model.CommentWithdrawnEventPayload{CommentID: message.ID, Attempt: 1, SessionID: apitest.InterruptTestSession, Target: "session:" + apitest.InterruptTestSession, TurnID: "recover-withdrawal", DirectSessionID: apitest.InterruptTestSession}
	if got := withdrawalEvents(t, database); len(got) != 1 || got[0].Payload != want || got[0].Actor.Kind != "user" || got[0].Actor.ID != "alice" {
		t.Fatalf("recovered withdrawal events %+v, want one quiet withdrawal %+v by alice", got, want)
	} else if act := got[0].Actor.Act; act == nil || act.TokenID == "" {
		t.Errorf("the recovered withdrawal is by %+v, want alice's token, which pressed the stop", got[0].Actor)
	}
	testserver.ExpectInterrupt(t, send(nil), "recover-withdrawal", agentstream.Stopped, []string{message.ID}, "")
	if got := withdrawalEvents(t, database); len(got) != 1 {
		t.Fatalf("replayed stop left %d withdrawal events, want one", len(got))
	}
	var stored string
	if err := database.Pool.QueryRow(t.Context(), `select idempotency_key from request_keys where recovery ? 'withdrawn'`).Scan(&stored); err != nil {
		t.Fatalf("read the key that keeps the withdrawals: %v", err)
	}
	apitest.LoseAnswer(t, database, stored)
	apitest.SeedExec(t, database, "a later attempt that the same session took", `
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, created_at)
		select comment_id, target, 2, delivery, session_id, 'queued', created_at from comment_deliveries where comment_id = $1 and attempt = 1
	`, message.ID)
	testserver.ExpectInterrupt(t, send(nil), "recover-withdrawal", agentstream.Stopped, []string{message.ID}, "")
	for _, attempt := range readWithdrawnMessage(t, handler, message.ID).Deliveries {
		if (attempt.WithdrawnAt != nil) != (attempt.Attempt == 1) {
			t.Errorf("the replay of a saved stop left the attempt %+v, want the first withdrawn and no other", attempt)
		}
	}
	stopsBeforeInvalid := stops.Load()
	invalid := apitest.NewDispatchRequest(t, http.MethodPost, "/api/v2"+apitest.InterruptTestPath, conversations.AgentInterruptInputForTest{}, "alice")
	refused := httptest.NewRecorder()
	handler.ServeHTTP(refused, invalid)
	if refused.Code < http.StatusBadRequest || stops.Load() != stopsBeforeInvalid {
		t.Fatalf("invalid turn answered %d and made %d stop calls", refused.Code, stops.Load()-stopsBeforeInvalid)
	}
	awaitStopWork(t, served)
}

func TestAKeyedStopRecordsItsWithdrawalsWhereItsKeyCannotKeepThem(t *testing.T) {
	t.Parallel()
	stream := agentstream.NewMemory()
	logged, logger := apitest.ServerLog()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{AgentStream: stream, EnvoyURL: apitest.WithdrawalListenerURL(t), Logger: logger})
	message := testserver.SendWithdrawalMessage(t, handler, "", apitest.InterruptTestSession)
	apitest.SetStopped(t, stream, apitest.InterruptTestSession, message.ID)
	apitest.RefuseKeptWithdrawals(t, database)
	request := apitest.NewDispatchRequest(t, http.MethodPost, "/api/v2"+apitest.InterruptTestPath, conversations.AgentInterruptInputForTest{TurnID: "turn"}, "alice")
	request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
	answer := httptest.NewRecorder()
	handler.ServeHTTP(answer, request)
	testserver.ExpectInterrupt(t, answer, "turn", agentstream.Stopped, []string{message.ID}, "")
	if got := withdrawalEvents(t, database); len(got) != 1 {
		t.Errorf("the stop left %d withdrawal events, want one", len(got))
	}
	awaitStopWork(t, served)
	if logs := logged.String(); !strings.Contains(logs, "a stop's withdrawals were not kept for a retry") || !strings.Contains(logs, "P0001") || strings.Contains(logs, "this key keeps nothing") {
		t.Errorf("want the log to name the fault by PostgreSQL's code and hold none of its message; it reads %s", logs)
	}
}

func TestTheStopAnswersOnlyAfterTheWithdrawalCommits(t *testing.T) {
	t.Parallel()
	client, disconnect := context.WithCancel(t.Context())
	defer disconnect()
	stream := agentstream.NewMemory()
	source := apitest.InterruptSource{Source: stream, Answer: func(ctx, reply context.Context, session, turn string) (agentstream.Frame, error) {
		frame, err := stream.Interrupt(ctx, reply, session, turn, "")
		disconnect()
		return frame, err
	}}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{AgentStream: source, EnvoyURL: apitest.WithdrawalListenerURL(t)})
	message := testserver.SendWithdrawalMessage(t, handler, "", apitest.InterruptTestSession)
	apitest.SetStopped(t, stream, apitest.InterruptTestSession, message.ID)
	feed, _, _ := testserver.SubscribeRelay(t, (*api.ServerEventRelayForTest(served)))
	response := httptest.NewRecorder()
	writer := interruptCommitObserver{ResponseWriter: response, beforeOK: func() {
		var withdrawnAt *time.Time
		if err := database.Pool.QueryRow(t.Context(), `
			select withdrawn_at from comment_deliveries where comment_id = $1 and attempt = 1
		`, message.ID).Scan(&withdrawnAt); err != nil || withdrawnAt == nil {
			t.Errorf("withdrawal at WriteHeader(200) = %v (%v), want a committed timestamp", withdrawnAt, err)
		}
	}}
	request := apitest.NewDispatchRequest(t, http.MethodPost, "/api/v1"+apitest.InterruptTestPath, conversations.AgentInterruptInputForTest{TurnID: "turn"}, "alice")
	handler.ServeHTTP(writer, request.WithContext(client))
	testserver.ExpectInterrupt(t, response, "turn", agentstream.Stopped, []string{message.ID}, "")
	got := withdrawalEvents(t, database)
	if len(got) != 1 {
		t.Fatalf("committed events = %+v, want one", got)
	}
	if broadcast := testwait.Receive(t, "the committed withdrawal on the live event feed", feed).Event; broadcast.Type != "comment.withdrawn" || broadcast.ID != got[0].ID {
		t.Fatalf("live event = %+v, want comment.withdrawn event %d", broadcast, got[0].ID)
	}
}

func TestTheStopRouteRecordsAWithdrawalIfTheClientDisconnectsBeforeTheReply(t *testing.T) {
	t.Parallel()
	const turnID = "turn"
	client, disconnect := context.WithCancel(t.Context())
	defer disconnect()
	published := make(chan [2]string, 1)
	replies := make(chan agentstream.Frame, 1)
	defer close(replies)
	source := apitest.InterruptSource{Source: agentstream.NewMemory(), Answer: func(ctx, _ context.Context, session, turn string) (agentstream.Frame, error) {
		published <- [2]string{session, turn}
		frame := <-replies
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return frame, nil
	}}
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{AgentStream: source, EnvoyURL: apitest.WithdrawalListenerURL(t)})
	message := testserver.SendWithdrawalMessage(t, handler, "", apitest.InterruptTestSession)
	request := apitest.NewDispatchRequest(t, http.MethodPost, "/api/v1"+apitest.InterruptTestPath, conversations.AgentInterruptInputForTest{TurnID: turnID}, "alice")
	response := httptest.NewRecorder()
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		handler.ServeHTTP(response, request.WithContext(client))
	}()

	if got := testwait.Receive(t, "the published stop request", published); got != [2]string{apitest.InterruptTestSession, turnID} {
		t.Fatalf("published stop = %v, want %s on %s", got, turnID, apitest.InterruptTestSession)
	}
	disconnect()
	replies <- agentstream.Frame(`{"v":1,"outcome":"stopped","withdrawn":["` + message.ID + `"]}`)
	testwait.Receive(t, "the handler to finish after the session replies", returned)

	testserver.ExpectInterrupt(t, response, turnID, agentstream.Stopped, []string{message.ID}, "")
	if got := readWithdrawnMessage(t, handler, message.ID).Deliveries; len(got) != 1 || got[0].WithdrawnAt == nil {
		t.Fatalf("delivery attempts = %+v, want one with a committed withdrawal", got)
	}
	want := model.CommentWithdrawnEventPayload{CommentID: message.ID, Attempt: 1, SessionID: apitest.InterruptTestSession, Target: "session:" + apitest.InterruptTestSession, TurnID: turnID, DirectSessionID: apitest.InterruptTestSession}
	if got := withdrawalEvents(t, database); len(got) != 1 || got[0].Payload != want {
		t.Fatalf("withdrawal events = %+v, want one with payload %+v", got, want)
	}
}

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault).
func TestTheStopRouteLogsOneLineForEachStop(t *testing.T) {
	fake := clocktest.New(time.Now())
	stream := agentstream.NewMemory()
	source := apitest.InterruptSource{Source: stream, Answer: func(ctx, reply context.Context, session, turn string) (agentstream.Frame, error) {
		fake.Set(fake.Now().Add(37 * time.Millisecond))
		return stream.Interrupt(ctx, reply, session, turn, "")
	}}
	var holdRegistry, registryDown, stopping atomic.Bool
	registryStarted, releaseRegistry := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(releaseRegistry) })
	delivering, err := url.Parse(apitest.WithdrawalListenerURL(t))
	if err != nil {
		t.Fatalf("parse the delivering listener's URL: %v", err)
	}
	relayed := httputil.NewSingleHostReverseProxy(delivering)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !stopping.Load() {
			relayed.ServeHTTP(w, r)
			return
		}
		if r.URL.Path != "/v1/registry/"+apitest.InterruptTestSession {
			http.NotFound(w, r)
			return
		}
		fake.Set(fake.Now().Add(time.Second))
		if holdRegistry.Swap(false) {
			close(registryStarted)
			select {
			case <-releaseRegistry:
			case <-r.Context().Done():
				return
			}
		}
		if registryDown.Load() {
			http.Error(w, "private registry diagnostic", http.StatusServiceUnavailable)
			return
		}
		_, _ = io.WriteString(w, `{"plugin":"@legion/stand-in","plugin_version":"123.4.5"}`)
	}))
	defer listener.Close()
	defer release()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{AgentStream: source, Clock: fake, EnvoyURL: listener.URL})
	message := testserver.SendWithdrawalMessage(t, handler, "", apitest.InterruptTestSession)
	rejected := testserver.SendWithdrawalMessage(t, handler, "", apitest.InterruptTestSession)
	stopping.Store(true)
	fake.Set(apitest.DatabaseClock(t, database))
	apitest.SetStopped(t, stream, apitest.InterruptTestSession, message.ID, "bad-message-id")
	token := testserver.PersonalTokenHolding(t, database, model.ScopePerson)
	logs := &logtest.Buffer{}
	logtest.SetDefault(t, slog.NewJSONHandler(logs, nil))
	holdRegistry.Store(true)
	personRequest := apitest.NewDispatchRequest(t, http.MethodPost, "/api/v1"+apitest.InterruptTestPath, conversations.AgentInterruptInputForTest{TurnID: "person-turn"}, "alice")
	personResponse := httptest.NewRecorder()
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		handler.ServeHTTP(personResponse, personRequest)
	}()
	testwait.Receive(t, "the registry lookup to enter the held GET", registryStarted)
	testwait.Receive(t, "the Stop handler to return while the registry GET is held", returned)
	testserver.ExpectInterrupt(t, personResponse, "person-turn", agentstream.Stopped, []string{message.ID}, "")
	release()
	api.ServerDetachedForTest(served).Wait()
	request := apitest.BrokerRequest(t, http.MethodPost, "/api/v2"+apitest.InterruptTestPath+"?session=acting-session", conversations.AgentInterruptInputForTest{TurnID: "agent-turn"}, "Bearer "+token, "")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	testserver.ExpectInterrupt(t, response, "agent-turn", agentstream.Stopped, []string{message.ID}, "")
	api.ServerDetachedForTest(served).Wait()
	registryDown.Store(true)
	stream.SetInterrupt(apitest.InterruptTestSession, agentstream.Frame(`{"v":2,"outcome":"stopped"}`))
	expectStopRefusal(t, testserver.PostInterrupt(t, handler, "bad-answer"), apicode.AgentNoAnswer, "invalid stop answer")
	api.ServerDetachedForTest(served).Wait()
	registryDown.Store(false)
	apitest.SeedExec(t, database, "an attempt that refuses its withdrawal update", `
		alter table comment_deliveries add constraint test_withdrawal_refused
		check (withdrawn_at is null) not valid
	`)
	apitest.SetStopped(t, stream, apitest.InterruptTestSession, rejected.ID)
	if response := testserver.PostInterrupt(t, handler, "record-failure"); response.Code != http.StatusInternalServerError {
		t.Fatalf("a failed withdrawal write answered %d %s, want 500", response.Code, response.Body)
	}
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1"+apitest.InterruptTestPath, conversations.AgentInterruptInputForTest{TurnID: "refused-turn"}, ""); response.Code < 400 {
		t.Fatalf("unauthenticated stop reached the relay: %d %s", response.Code, response.Body)
	}
	api.ServerDetachedForTest(served).Wait()
	lines := slices.Collect(strings.Lines(logs.Lines("dispatch: agent stop")))
	if len(lines) != 4 || strings.Contains(logs.String(), message.Body) || strings.Contains(logs.String(), "private registry diagnostic") {
		t.Fatalf("expected four stop lines without message or registry bodies: %v", lines)
	}
	for i, row := range []struct {
		kind, actingSession, turn, outcome string
		recorded, skipped                  float64
		extra                              map[string]any
	}{
		{"person", "", "person-turn", "stopped", 1, 1, nil},
		{"agent", "acting-session", "agent-turn", "stopped", 0, 2, nil},
		{"person", "", "bad-answer", "no_answer", 0, 0, map[string]any{
			"cause": stopNoAnswerCause(t, "unreadable answer"), "session_plugin_error": "registry read failed",
			"session_plugin": "", "session_plugin_version": "",
		}},
		{"person", "", "record-failure", "stopped", 0, 0, map[string]any{"record_error": true}},
	} {
		fields := map[string]any{
			"level": "INFO", "session_id": apitest.InterruptTestSession, "caller_kind": row.kind, "person": "alice",
			"acting_session": row.actingSession, "session_plugin": "@legion/stand-in", "session_plugin_version": "123.4.5",
			"turn_id": row.turn, "outcome": row.outcome, "withdrawn_recorded": row.recorded,
			"withdrawn_skipped": row.skipped, "elapsed_ms": float64(37),
			"cause": nil, "record_error": nil, "session_plugin_error": nil,
		}
		for key, want := range row.extra {
			fields[key] = want
		}
		expectStopLog(t, lines[i], fields)
	}
}

// Shutdown ends only the wait for a late answer. A session that answers before the deadline,
// while Dispatch drains, still answers its caller.
func TestShutdownStillHandsAnInTimeStopAnswerToTheCaller(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		lifetime, shutdown := context.WithCancel(t.Context())
		defer shutdown()
		fake := clocktest.New(time.Now())
		start := fake.Now()
		deadline := start.Add(conversations.StopAnswerWaitForTest)
		defer fake.Set(deadline.Add(conversations.LateStopAnswerWindowForTest))
		const stopped = `{"v":1,"outcome":"stopped","withdrawn":[]}`
		asked := make(chan struct{})
		answer := make(chan struct{})
		source := apitest.InterruptSource{Source: agentstream.NewMemory(), Answer: func(_, reply context.Context, _, _ string) (agentstream.Frame, error) {
			close(asked)
			select {
			case <-reply.Done():
				return nil, reply.Err()
			case <-answer:
				return agentstream.Frame(stopped), nil
			}
		}}
		served := api.RegisterForTest(http.NewServeMux(), lifetime, core.Deps{AgentStream: source, Clock: fake})
		type result struct {
			frame agentstream.Frame
			err   error
		}
		outcome := make(chan result, 1)
		go func() {
			frame, err := api.ServerWaitForAgentStopForTest(served, t.Context(), model.Actor{}, apitest.InterruptTestSession, "in-time", start, deadline, pressTimeAt(start))
			outcome <- result{frame, err}
		}()
		testwait.Receive(t, "the Stop request to reach the session", asked)
		shutdown()
		synctest.Wait()
		close(answer)
		synctest.Wait()
		fake.Set(deadline)
		got := testwait.Receive(t, "the Stop wait to return", outcome)
		if got.err != nil || string(got.frame) != stopped {
			t.Fatalf("Stop answered before its deadline during shutdown = %q, %v; want the session's answer %s", got.frame, got.err, stopped)
		}
	})
}

func plantWithdrawalConflicts(t *testing.T, database *store.Store, conflicts int) {
	t.Helper()
	apitest.SeedExec(t, database, "end the first records of a withdrawal in a conflict", fmt.Sprintf(`
		create sequence withdrawal_runs;
		create function meet_another_write() returns trigger language plpgsql security definer as $$
		begin
			if nextval('withdrawal_runs') <= %d then
				raise exception 'planted conflict' using errcode = '40001';
			end if;
			return new;
		end $$;
		create trigger meet_another_write before update of withdrawn_at on comment_deliveries
		for each row execute function meet_another_write()`, conflicts))
}

var stopUnderAnInvocation = map[string]string{
	contracts.DispatchInvocationIDHeader: "conflicting-stop", contracts.DispatchInvocationDigestHeader: strings.Repeat("a", 64),
	contracts.IdempotencyKeyHeader: "stop",
}

func stopWith(t *testing.T, handler http.Handler, version string, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	request := apitest.NewDispatchRequest(t, http.MethodPost, "/api/"+version+apitest.InterruptTestPath, conversations.AgentInterruptInputForTest{TurnID: "turn"}, "alice")
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func TestAStopThatWasSentIsNotSentAgain(t *testing.T) {
	t.Parallel()
	const retried, conflicted = "envoy_dispatch_write_attempts_retried_total", "envoy_dispatch_write_conflicts_total"
	for _, form := range []struct {
		name, version string
		headers       map[string]string
	}{
		{"without a key", "v1", nil},
		{"with a key", "v2", map[string]string{contracts.IdempotencyKeyHeader: "stop"}},
		{"under an invocation", "v2", stopUnderAnInvocation},
	} {
		for _, record := range []struct {
			name                             string
			conflicts, status                int
			runs, withdrawals, endedConflict int64
		}{
			{"one conflict", 1, http.StatusOK, 2, 1, 0},
			{"a conflict in each run", 3, http.StatusInternalServerError, 3, 0, 1},
		} {
			t.Run(form.name+"/"+record.name, func(t *testing.T) {
				t.Parallel()
				apitest.ExpectConflict(t)
				stream, registry := agentstream.NewMemory(), metrics.New()
				handler, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
					TestHooks: true, AgentStream: stream, EnvoyURL: apitest.WithdrawalListenerURL(t), Metrics: registry,
				})
				apitest.SetStopped(t, stream, apitest.InterruptTestSession, testserver.SendWithdrawalMessage(t, handler, "", apitest.InterruptTestSession).ID)
				plantWithdrawalConflicts(t, database, record.conflicts)
				requireRecorded := func(when string, withdrawals int64) {
					t.Helper()
					marked := apitest.CountRows(t, database, `select count(*) from comment_deliveries where withdrawn_at is not null`)
					if events := withdrawalEvents(t, database); marked != withdrawals || int64(len(events)) != withdrawals {
						t.Errorf("%s, %d messages are withdrawn and the events are %+v, want %d of each", when, marked, events, withdrawals)
					}
				}
				response := stopWith(t, handler, form.version, form.headers)
				if response.Code != record.status {
					t.Fatalf("the stop answered %d %s, want %d", response.Code, response.Body.String(), record.status)
				}
				if runs := apitest.CountRows(t, database, `select last_value from withdrawal_runs`); runs != record.runs {
					t.Errorf("the withdrawal was written in %d runs, want %d", runs, record.runs)
				}
				if attempts := testserver.AttemptsOf(t, handler, http.MethodPost, "/api/"+form.version+apitest.InterruptTestPath); len(attempts) != 1 {
					t.Errorf("the stop ran %+v, want one attempt", attempts)
				}
				if sent := stream.Interrupts(apitest.InterruptTestSession); !slices.Equal(sent, []string{"turn"}) {
					t.Errorf("the session was asked to stop %v, want once", sent)
				}
				requireRecorded("after the stop", record.withdrawals)
				counted := string(registry.Text(retried, conflicted))
				for name, want := range map[string]int64{retried: record.runs - 1, conflicted: record.endedConflict} {
					if sample := fmt.Sprintf("%s{route=%q} %d\n", name, "POST /api/"+form.version+"/agents/{session_id}/interrupts", want); !strings.Contains(counted, sample) {
						t.Errorf("the counters lack %q: %s", sample, counted)
					}
				}
				if form.headers == nil {
					return
				}
				if kept := apitest.CountRows(t, database, `select count(*) from request_keys where recovery ? 'withdrawn' and not recovery ? 'outside'`); kept != 1 {
					t.Errorf("%d keys keep what the stop withdrew, want 1", kept)
				}
				repeat := stopWith(t, handler, form.version, form.headers)
				if repeat.Code != http.StatusOK || !apitest.Replayed(repeat) {
					t.Errorf("the repeat answered %d %s, replayed %t, want 200, replayed", repeat.Code, repeat.Body.String(), apitest.Replayed(repeat))
				}
				if sent := stream.Interrupts(apitest.InterruptTestSession); !slices.Equal(sent, []string{"turn"}) {
					t.Errorf("after the repeat the session was asked to stop %v, want once", sent)
				}
				requireRecorded("after the repeat", 1)
			})
		}
	}
}

func TestAConflictBeforeAStopIsSentRunsItsRequestAgain(t *testing.T) {
	t.Parallel()
	apitest.ExpectConflict(t)
	stream := agentstream.NewMemory()
	handler, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
		TestHooks: true, AgentStream: stream, EnvoyURL: apitest.WithdrawalListenerURL(t),
	})
	apitest.SetStopped(t, stream, apitest.InterruptTestSession, testserver.SendWithdrawalMessage(t, handler, "", apitest.InterruptTestSession).ID)
	apitest.SeedExec(t, database, "end the first store of a point outside the database in a conflict", `
		create sequence outside_points;
		create function meet_another_key() returns trigger language plpgsql security definer as $$
		begin
			if nextval('outside_points') = 1 then
				raise exception 'planted conflict' using errcode = '40001';
			end if;
			return new;
		end $$;
		create trigger meet_another_key before update of recovery on request_keys
		for each row when (new.recovery ? 'outside') execute function meet_another_key()`)
	response := stopWith(t, handler, "v2", stopUnderAnInvocation)
	attempts := testserver.AttemptsOf(t, handler, http.MethodPost, "/api/v2"+apitest.InterruptTestPath)
	if response.Code != http.StatusOK || len(attempts) != 2 {
		t.Fatalf("the stop answered %d %s after %+v, want 200 after two attempts", response.Code, response.Body.String(), attempts)
	}
	if sent := stream.Interrupts(apitest.InterruptTestSession); !slices.Equal(sent, []string{"turn"}) {
		t.Errorf("the session was asked to stop %v, want once", sent)
	}
	if events := withdrawalEvents(t, database); len(events) != 1 {
		t.Errorf("the stop recorded the events %+v, want one", events)
	}
}
