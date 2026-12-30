//go:build testhooks

package rest_test

import (
	"context"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAWriterThatIsExemptIsNeitherRefusedNorCountedAtAFullQueue(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name        string
		exemptFirst bool
	}{
		{"behind the ordinary writers", false},
		{"before the ordinary writers", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			process := newTurnProcess(t, database, "turn-exempt", turnPoolSize)
			stream := agentstream.NewMemory()
			handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
				Store: process.store, Settle: time.Hour, TestHooks: true, AgentStream: stream, EnvoyURL: withdrawalListenerURL(t),
			})
			process.Handler = handler
			turnProject(t, handler, "TEST")
			busy := turnIssue(t, handler, "TEST", "Busy", "alpha\n")
			child := turnChildIssue(t, handler, busy.Key, "Child").Key
			mark := marksThatWait(t, process, busy, 1)[0]
			message := testserver.SendWithdrawalMessage(t, handler, busy.Key, apitest.InterruptTestSession)
			apitest.SetStopped(t, stream, apitest.InterruptTestSession, message.ID)

			reached, let := make(chan struct{}), make(chan struct{})
			goOn := sync.OnceFunc(func() { close(let) })
			defer goOn()
			served.StatusChangeAfterStep = func(_ context.Context, step int) {
				if step == 0 {
					close(reached)
					<-let
				}
			}
			committed := process.send(t, turnStatusChange(busy.Key, "the status change that has committed its first step",
				map[string]any{"status": "in_progress", "include_children": true}))
			testwait.Receive(t, "the status change to commit its first step", reached)
			hold := apitest.HoldIssueElsewhere(t, database, busy.Key)

			comments := commentsThatWait(t, process, busy, turnQueue)
			var sent []*turnCall
			sendOrdinary := func() {
				sent = append(sent, process.sendAll(t, turnRequests(turnQueue, func(i int) turnRequest { return comments[i].write }))...)
				process.awaitNoneAnswered(t, "as many ordinary writers as may wait", sent...)
			}
			if !test.exemptFirst {
				sendOrdinary()
			}
			process.observer.forgetWait(committed)
			goOn()
			stop := process.send(t, turnRequest{
				name: "the stop", method: http.MethodPost, target: "/api/v1" + apitest.InterruptTestPath, body: api.AgentInterruptInputForTest{TurnID: "turn"},
			})
			sent = append(sent, committed, stop, process.send(t, mark.write))
			process.awaitNoneAnswered(t, "the exempt writers", sent...)
			if test.exemptFirst {
				sendOrdinary()
			}
			past := process.send(t, turnComment(busy.Key, "the comment past the queue's length"))
			testwait.Receive(t, "the comment past the queue's length to be refused", past.done)
			if code := apitest.RefusalCode(past.response.Body.Bytes()); past.response.Code != http.StatusTooManyRequests || code != turnQueueFull {
				t.Errorf("%s answered %s, want 429 %s", past.name, past.answer(), turnQueueFull)
			}

			hold.Release()
			requireTurnsSucceed(t, sent...)
			for index, comment := range comments {
				if stored := comment.stored(t); stored != 1 {
					t.Errorf("comment %d is stored %d times, want once", index, stored)
				}
			}
			if stored := mark.stored(t); stored != 1 {
				t.Errorf("%s is stored %d times, want once", mark.write.name, stored)
			}
			expectInterrupt(t, stop.response, "turn", agentstream.Stopped, []string{message.ID}, "")
			if asked := stream.Interrupts(apitest.InterruptTestSession); !slices.Equal(asked, []string{"turn"}) {
				t.Errorf("the session was asked to stop the turns %v, want one turn once", asked)
			}
			if events := withdrawalEvents(t, database); len(events) != 1 {
				t.Errorf("the stop recorded %+v, want one withdrawal", events)
			}
			if moved := apitest.CountRows(t, database, `select count(*) from issues where key = any($1) and status = 'in_progress'`, []string{busy.Key, child}); moved != 2 {
				t.Errorf("the status change moved %d issues, want the issue and its child", moved)
			}
			if told := apitest.CountRows(t, database, `select count(*) from comments where issue_key = $1 and body like 'Dispatch changed the issues below%'`, busy.Key); told != 1 {
				t.Errorf("the status change is told %d times on its issue, want once", told)
			}
		})
	}
}
