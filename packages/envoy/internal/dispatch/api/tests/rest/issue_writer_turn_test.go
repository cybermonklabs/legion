//go:build testhooks

package rest_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func turnStatusChange(issue, name string, change map[string]any) turnRequest {
	return turnRequest{name: name, method: http.MethodPost, target: "/api/v1/issues/" + issue + "/status-change", body: change}
}

func turnNode(issue, name, source string) turnRequest {
	return turnRequest{
		name: name, method: http.MethodPost, target: "/api/v2/issues/" + issue + "/node-operations",
		body: map[string]any{"ops": []map[string]any{{"op": "create", "kind": "requirement", "text": name, "under": source}}},
	}
}

func turnIssueState(issue, name string, pinned bool) turnRequest {
	return turnRequest{
		name: name, method: http.MethodPut, target: "/api/v1/me/issues/" + issue + "/state",
		body: map[string]any{"pinned": pinned},
	}
}

func turnImport(name string) turnRequest {
	return turnRequest{
		name: name, method: http.MethodPost, target: "/api/v1/issues",
		body: map[string]any{"project": "TEST", "title": "An import", "external": "acme/widgets#1"},
	}
}

// If this test fails because it is brittle, delete it.
func TestTheClaimNodesAndStateOfABusyIssueWaitWithNoConnection(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		scene func(t *testing.T, process *turnProcess) turnScene
	}{
		{"an issue's claims, nodes and status changes", func(t *testing.T, process *turnProcess) turnScene {
			busy := turnIssue(t, process.handler, "TEST", "Busy", "alpha\n").Key
			sent := apitest.Created(t, "send the message that the nodes stand under", apitest.DispatchRequest(t, process.handler, http.MethodPost,
				"/api/v1/issues/"+busy+"/messages", map[string]any{"body": "Every write keeps its order."}, "alice"))
			source := "dispatch://" + busy + "/message/" + apitest.DecodeBody[model.Message](t, sent).ID
			return turnScene{
				holds: turnComment(busy, "the comment that holds the issue"),
				wait: slices.Concat(
					turnRequests(turnWriters/3, func(i int) turnRequest {
						return turnRequest{
							name: fmt.Sprintf("claim %d", i), method: http.MethodPost, target: "/api/v1/issues/" + busy + "/claim",
							body: map[string]any{},
						}
					}),
					turnRequests(turnWriters/3, func(i int) turnRequest { return turnNode(busy, fmt.Sprintf("Requirement %d", i), source) }),
					turnRequests(turnWriters/3, func(i int) turnRequest {
						return turnStatusChange(busy, fmt.Sprintf("status change %d", i), map[string]any{"status": "in_progress"})
					}),
				),
			}
		}},
		{"a person's state of a project's issue", func(t *testing.T, process *turnProcess) turnScene {
			issue := turnIssue(t, process.handler, "TEST", "Pinned", "").Key
			return turnScene{
				holds: turnIssueState(issue, "the pin that holds the project", true),
				wait:  turnRequests(turnWriters, func(i int) turnRequest { return turnIssueState(issue, fmt.Sprintf("pin %d", i), i%2 == 0) }),
			}
		}},
		{"an issue that its GitHub reference names again", func(t *testing.T, process *turnProcess) turnScene {
			first := turnImport("the first import")
			imported := apitest.DecodeBody[model.Issue](t, apitest.Created(t, first.name,
				apitest.DispatchRequest(t, process.handler, first.method, first.target, first.body, "alice")))
			return turnScene{
				holds: turnComment(imported.Key, "the comment that holds the imported issue"),
				wait:  turnRequests(turnWriters, func(i int) turnRequest { return turnImport(fmt.Sprintf("import %d", i)) }),
			}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			requireTurnScene(t, test.scene)
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestAStatusChangeFollowsAnIssueThatMovesAtEachWait(t *testing.T) {
	t.Parallel()
	process := newTurnProcess(t, storetest.Open(t), "turn-one", turnPoolSize)
	turnProject(t, process.handler, "TEST")
	parents := make([]string, 4)
	for index := range parents {
		parents[index] = turnIssue(t, process.handler, "TEST", fmt.Sprintf("Parent %d", index), "").Key
	}
	child := turnIssue(t, process.handler, "TEST", "Child", "").Key
	moveUnder := func(parent string) {
		apitest.SeedExec(t, process.seen, "move the child", `update issues set parent_key = $1 where key = $2`, parent, child)
	}
	moveUnder(parents[0])
	release := storetest.HoldInTurn(t, process.store, store.IssueOwner(child))
	change := process.send(t, turnStatusChange(child, "the status change", map[string]any{"status": "in_progress"}))
	awaitWaitFor := func(issue string) {
		waiting := testwait.Until(t, "the status change to wait for "+issue+", or to answer", func() (int, bool) {
			waiting := process.store.Pool.WritersWaitingForOwnerForTest(store.IssueOwner(issue))
			return waiting, waiting == 1 || change.answered()
		})
		if waiting != 1 {
			t.Fatalf("the status change does not wait for %s: %s", issue, change.answer())
		}
	}
	awaitWaitFor(child)
	for _, parent := range parents[1:] {
		next := storetest.HoldInTurn(t, process.store, store.IssueOwner(parent))
		moveUnder(parent)
		release()
		release = next
		awaitWaitFor(parent)
	}
	release()
	requireTurnsSucceed(t, change)
	for index, parent := range parents {
		told := apitest.CountRows(t, process.seen, `select count(*) from events where issue_key = $1 and type = $2`, parent, contracts.DispatchChildStatus)
		if told != int64(index/3) {
			t.Errorf("parent %d has %d events of its child's status, want %d", index, told, index/3)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestTheCommentThatEndsAStatusChangeWaitsWithNoConnection(t *testing.T) {
	t.Parallel()
	process := newTurnProcess(t, storetest.Open(t), "turn-one", turnPoolSize)
	turnProject(t, process.handler, "TEST")
	root, child := turnIssue(t, process.handler, "TEST", "Root", "").Key, turnIssue(t, process.handler, "TEST", "Child", "").Key
	apitest.SeedExec(t, process.seen, "put the child under the root", `update issues set parent_key = $1 where key = $2`, root, child)
	stepped, let := make(chan struct{}), make(chan struct{})
	goOn := sync.OnceFunc(func() { close(let) })
	testcleanup.Add(t, goOn)
	process.served.Hooks.StatusChangeAfterStep = func(ctx context.Context, step int) {
		if step != 1 {
			return
		}
		process.observer.forgetWait(turnCallOf(ctx))
		close(stepped)
		<-let
	}
	change := process.send(t, turnStatusChange(root, "the status change of two issues", map[string]any{"status": "in_progress", "include_children": true}))
	select {
	case <-stepped:
	case <-change.done:
		t.Fatalf("%s wrote no second issue: %s", change.name, change.answer())
	}
	holder := process.sendHeld(t, turnComment(root, "the comment that holds the issue"))
	goOn()
	if place := process.awaitPlaces(t, "the last comment to wait", change); place.InMemory != 1 {
		t.Errorf("the comment that ends the status change is not in memory: %s", place)
	}
	holder.holds.release()
	requireTurnsSucceed(t, change, holder)
	if comments := apitest.CountRows(t, process.seen, `select count(*) from comments where issue_key = $1`, root); comments != 2 {
		t.Errorf("%s has %d comments, want the one that held it and the status change's", root, comments)
	}
}

// If this test fails because it is brittle, delete it.
func TestAnUndoThatChangesNothingWaitsWithNoConnection(t *testing.T) {
	t.Parallel()
	process := newTurnProcess(t, storetest.Open(t), "turn-one", turnPoolSize)
	turnProject(t, process.handler, "TEST")
	issue := turnIssue(t, process.handler, "TEST", "Busy", "alpha\n").Key
	kept, sequence := 0, 0
	undo := &core.GoingRouteMutation{
		Item: issue, Sequence: &sequence,
		BeforeIssue: func(ctx context.Context, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `select last_seq from issues where key = $1`, issue).Scan(&sequence)
		},
		Keep: func(context.Context, pgx.Tx, *goingplan.Effect, int) error {
			kept++
			return nil
		},
	}
	holder := process.sendHeld(t, turnComment(issue, "the comment that holds the issue"))
	undoes := process.run(t, "the undo", func(ctx context.Context) error {
		return api.ServerKeepUnchangedGoingUndoForTest(process.served, ctx, undo)
	})
	if place := process.awaitPlaces(t, "the undo to wait", undoes); place.InMemory != 1 {
		t.Errorf("behind %s, the undo is not in memory: %s", holder.name, place)
	}
	holder.holds.release()
	requireTurnsSucceed(t, undoes, holder)
	if kept != 1 {
		t.Errorf("the undo was kept %d times, want once", kept)
	}
}
