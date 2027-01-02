//go:build testhooks

package rest_test

import (
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
)

func turnState(issue, name string, status map[string]any) turnRequest {
	return turnRequest{name: name, method: http.MethodPut, target: apitest.IssueStatePath(issue), body: map[string]any{"state": status["status"]}}
}

func turnsOnState(t *testing.T, process *turnProcess) turnScene {
	busy := turnIssue(t, process.handler, "TEST", "Busy", "").Key
	return turnScene{
		holds: turnComment(busy, "the comment that holds the issue"),
		wait: turnRequests(turnWriters, func(i int) turnRequest {
			return turnState(busy, fmt.Sprintf("state write %d", i), map[string]any{"status": []string{"testing", "in_progress"}[i%2]})
		}),
	}
}

func TestAStateWriteDoesNotWaitForTheProjectOfAnotherWaiterOfItsBlocker(t *testing.T) {
	t.Parallel()
	process := newTurnProcess(t, storetest.Open(t), "turn-one", turnPoolSize)
	turnProject(t, process.handler, "TEST")
	turnProject(t, process.handler, "OTHER")
	blocker := turnIssue(t, process.handler, "TEST", "The blocker", "").Key
	issue, other := turnIssue(t, process.handler, "TEST", "It waits", "").Key, turnIssue(t, process.handler, "OTHER", "It waits too", "").Key
	waits := map[string]any{"blocked_by": []string{blocker}}
	requireTurnsSucceed(t, process.send(t, turnPatch(issue, "the issue's blocker", waits)), process.send(t, turnPatch(other, "the other issue's blocker", waits)))
	release := storetest.HoldInTurn(t, process.seen, store.ProjectOwner("OTHER"))
	process.requireAnswered(t, process.send(t, turnState(issue, "the state of the issue", map[string]any{"status": "in_progress"})), "while another write holds the project of the other waiter")
	release()
}

func TestAStateWriteClosesPastADocumentWhoseFailedRoomIsStillClosing(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	process := newTurnProcess(t, database, "turn-one", turnPoolSize)
	var closes atomic.Pointer[turnCall]
	process.documents.BeforeFailedEvictionForTest(func(string) {
		for call := closes.Load(); call != nil && !call.answered() && len(goroutinetest.Running(".(*Service).AwaitRoomCleared(")) == 0; {
			time.Sleep(time.Millisecond)
		}
	})
	turnProject(t, process.handler, "TEST")
	issue := turnIssue(t, process.handler, "TEST", "Closed past an unreadable document", "").Key
	document := turnIssueDocument(t, process.handler, issue, "notes.md", "alpha\n")
	requireTurnsSucceed(t, process.send(t, turnEdit(document, "alpha")))
	breakTurnDocument(t, database, document)

	call := &turnCall{turnRequest: turnState(issue, "the close past the unreadable document", map[string]any{"status": "done"})}
	closes.Store(call)
	requireTurnsSucceed(t, process.start(t, call))
	apitest.CloseCheckStatus(t, database, issue, "done", true)
}

func TestAStateThatTheIssueHasAlreadyWaitsForNoProject(t *testing.T) {
	t.Parallel()
	process := newTurnProcess(t, storetest.Open(t), "turn-one", turnPoolSize)
	turnProject(t, process.handler, "TEST")
	issue := turnIssue(t, process.handler, "TEST", "Repeated", "").Key
	progress := map[string]any{"status": "in_progress"}
	requireTurnsSucceed(t, process.send(t, turnState(issue, "the state", progress)))
	release := storetest.HoldInTurn(t, process.seen, store.ProjectOwner("TEST"))
	process.requireAnswered(t, process.send(t, turnState(issue, "the same state again", progress)), "while another write holds the project")
	release()
}

func TestAStateWriteOfAnIssueWhoseBlockerHasAnotherWaiterIsTakenOld(t *testing.T) {
	t.Parallel()
	process := newTurnProcess(t, storetest.Open(t), "turn-one", turnPoolSize)
	turnProject(t, process.handler, "TEST")
	turnProject(t, process.handler, "OTHER")
	blocker := turnIssue(t, process.handler, "TEST", "The blocker", "").Key
	issue, other := turnIssue(t, process.handler, "TEST", "It waits", "").Key, turnIssue(t, process.handler, "OTHER", "It waits too", "").Key
	waits := map[string]any{"blocked_by": []string{blocker}}
	requireTurnsSucceed(t, process.send(t, turnPatch(issue, "the issue's blocker", waits)), process.send(t, turnPatch(other, "the other issue's blocker", waits)))
	requireTurnsSucceed(t, process.send(t, turnState(issue, "the state of the issue", map[string]any{"status": "in_progress"})))
}
