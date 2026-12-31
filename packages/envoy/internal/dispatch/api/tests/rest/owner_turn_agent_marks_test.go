//go:build testhooks

package rest_test

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/sjawhar/envoy/internal/testwait"
)

type waitingMark struct {
	process  *turnProcess
	database *store.Store
	hold     *lockstep.Hold
	mark     *turnCall
	free     string
	thread   string
	answer   string
}

func aMarkThatWaitsWithThePersonsMarks(t *testing.T, application string) *waitingMark {
	t.Helper()
	database := storetest.Open(t)
	process := newTurnProcess(t, database, application, turnPoolSize)
	turnProject(t, process.handler, "TEST")
	busy := turnIssue(t, process.handler, "TEST", "Busy", "alpha\n").Key
	free := turnIssue(t, process.handler, "TEST", "Free", "alpha\n").Key
	thread := apitest.SeedUnreadThread(t, process.handler, "/api/v1/issues/"+busy+"/comments", "Mark this thread")
	_, answer := apitest.AgentThread(t, process.handler, "btw", "Can you look at the build?", "Looking now.")
	hold := apitest.HoldIssueElsewhere(t, database, busy)
	mark := process.send(t, turnRequest{
		name: "the mark of a thread on the busy issue", method: http.MethodPatch, target: "/api/v2/me/marks/thread/" + thread,
		body: map[string]any{"read_through": time.Now().UTC().Format(time.RFC3339Nano)},
	})
	testwait.Until(t, "the mark to stand at the busy issue with the person's marks lock", func() (int, bool) {
		standing := lockWaitersOf(t, hold, process)
		return standing, standing == 1
	})
	return &waitingMark{process: process, database: database, hold: hold, mark: mark, free: free, thread: thread, answer: answer.ID}
}

func (w *waitingMark) reply(name string) turnRequest {
	return turnRequest{
		name: name, method: http.MethodPost, target: "/api/v1/agents/s1/messages", key: uuid.NewString(),
		body: map[string]any{"body": name, "delivery": "btw", "in_reply_to": w.answer},
	}
}

func agentStateWrite(session string, state map[string]any) turnRequest {
	return turnRequest{
		name: "the write of " + session + "'s state", method: http.MethodPut, target: "/api/v1/me/agents/" + session + "/state", body: state,
	}
}

func agentStates(t *testing.T, handler http.Handler) map[string]core.UserAgentStateForTest {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/me/agents/state", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read alice's agent states: status=%d body=%s", response.Code, response.Body.String())
	}
	return apitest.DecodeBody[map[string]core.UserAgentStateForTest](t, response)
}

// If this test fails because it is brittle, delete it.
func TestTheOtherWritersOfAPersonsMarksWaitForTheirBusyMarkWithNoConnection(t *testing.T) {
	t.Parallel()
	const writers = 12
	for _, test := range []struct {
		name   string
		write  func(w *waitingMark, index int) turnRequest
		stored func(t *testing.T, w *waitingMark)
	}{
		{"the state of an agent", func(w *waitingMark, index int) turnRequest {
			if index == 0 {
				return agentStateWrite("s1", map[string]any{"read_replies": []string{w.answer}})
			}
			return agentStateWrite(fmt.Sprintf("pinned-%d", index), map[string]any{"pinned": true})
		}, func(t *testing.T, w *waitingMark) {
			states := agentStates(t, w.process.handler)
			for index := 1; index < writers; index++ {
				if session := fmt.Sprintf("pinned-%d", index); states[session].PinnedAt == nil {
					t.Errorf("%s is not pinned once its write was answered", session)
				}
			}
		}},
		{"a reply to an agent", func(w *waitingMark, index int) turnRequest {
			return w.reply(fmt.Sprintf("reply %d", index))
		}, func(t *testing.T, w *waitingMark) {
			if replies := apitest.CountRows(t, w.database, `select count(*) from messages where in_reply_to = $1`, w.answer); replies != writers {
				t.Errorf("%d replies are stored, want %d", replies, writers)
			}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			w := aMarkThatWaitsWithThePersonsMarks(t, "turn-agent-marks")
			waiting := w.process.sendAll(t, turnRequests(writers, func(index int) turnRequest { return test.write(w, index) }))
			count := w.process.awaitPlaces(t, "each write to wait for the person's marks lock", waiting...)
			if count.InMemory != writers {
				t.Fatalf("%d writes while a mark has the person's marks lock: %s; want each of them waiting in memory", writers, count)
			}
			testwait.Until(t, "the mark alone to have a connection of the pool (the connections in use last read)", func() (int32, bool) {
				inUse := w.process.store.Pool.Stat().AcquiredConns()
				return inUse, inUse == 1
			})
			w.process.requireAnswered(t, w.process.send(t, turnComment(w.free, "the comment on a free issue")), "while the person's marks lock is busy")
			if count := w.process.count(t, waiting); count.InMemory != writers {
				t.Fatalf("the writes after a comment on a free issue: %s; want each of them still waiting in memory", count)
			}
			w.hold.Release()
			requireTurnsSucceed(t, append(waiting, w.mark)...)
			test.stored(t, w)
			if _, unread := apitest.ThreadMark(t, w.database, "alice", w.thread); unread {
				t.Error("the thread that the mark named is still unread")
			}
			if unread := agentStates(t, w.process.handler)["s1"].UnreadReplies; unread != 0 {
				t.Errorf("%d of the agent's replies are unread, want none", unread)
			}
		})
	}
}
