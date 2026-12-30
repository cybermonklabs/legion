//go:build testhooks

package rest_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func turnPatch(issue, name string, fields map[string]any) turnRequest {
	return turnRequest{name: name, method: http.MethodPatch, target: "/api/v1/issues/" + issue, body: fields}
}

func turnStatusChange(issue, name string, change map[string]any) turnRequest {
	return turnRequest{name: name, method: http.MethodPost, target: "/api/v1/issues/" + issue + "/status-change", body: change}
}

func turnState(issue, name string, status map[string]any) turnRequest {
	return turnRequest{name: name, method: http.MethodPut, target: apitest.IssueStatePath(issue), body: map[string]any{"state": status["status"]}}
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

func turnImport(number int, more map[string]any) turnRequest {
	name := fmt.Sprintf("the import of acme/widgets#%d", number)
	body := map[string]any{"project": "TEST", "title": name, "external": fmt.Sprintf("acme/widgets#%d", number)}
	maps.Copy(body, more)
	return turnRequest{name: name, method: http.MethodPost, target: "/api/v1/issues", body: body}
}

func turnsOnOneIssue(t *testing.T, process *turnProcess) turnScene {
	handler := process.handler
	busy := turnIssue(t, handler, "TEST", "Busy", "alpha\n").Key
	sent := apitest.Created(t, "send the message that the nodes stand under", apitest.DispatchRequest(t, handler, http.MethodPost,
		"/api/v1/issues/"+busy+"/messages", map[string]any{"body": "Every write keeps its order."}, "alice"))
	source := "dispatch://" + busy + "/message/" + apitest.DecodeBody[model.Message](t, sent).ID
	return turnScene{
		holds: turnPatch(busy, "the title that holds the issue", map[string]any{"title": "Held"}),
		wait: slices.Concat(
			turnRequests(10, func(i int) turnRequest {
				title := fmt.Sprintf("Title %d", i)
				return turnPatch(busy, title, map[string]any{"title": title})
			}),
			turnRequests(10, func(i int) turnRequest {
				return turnStatusChange(busy, fmt.Sprintf("status change %d", i), map[string]any{"status": "in_progress"})
			}),
			turnRequests(10, func(i int) turnRequest {
				return turnState(busy, fmt.Sprintf("state write %d", i), map[string]any{"status": []string{"testing", "in_progress"}[i%2]})
			}),
			turnRequests(10, func(i int) turnRequest { return turnNode(busy, fmt.Sprintf("Requirement %d", i), source) }),
			turnRequests(10, func(i int) turnRequest {
				return turnRequest{
					name: fmt.Sprintf("claim %d", i), method: http.MethodPost, target: "/api/v1/issues/" + busy + "/claim",
					body: map[string]any{},
				}
			}),
		),
	}
}

func turnsOnDependencies(t *testing.T, process *turnProcess) turnScene {
	handler := process.handler
	blocker, parent := turnIssue(t, handler, "TEST", "Blocker", ""), turnIssue(t, handler, "TEST", "Parent", "")
	waitFor := func(name string) turnRequest {
		return turnPatch(turnIssue(t, handler, "TEST", name, "").Key, name, map[string]any{"blocked_by": []string{blocker.Key}})
	}
	return turnScene{
		holds: waitFor("the blocker that holds the project's dependencies"),
		wait: slices.Concat(
			turnRequests(turnWriters, func(i int) turnRequest { return waitFor(fmt.Sprintf("blocker %d", i)) }),
			turnRequests(turnWriters, func(i int) turnRequest { return turnImport(i+1, map[string]any{"parent": parent.Key}) }),
		),
	}
}

func turnsOnOneProject(t *testing.T, process *turnProcess) turnScene {
	handler := process.handler
	issue := turnIssue(t, handler, "TEST", "Pinned", "").Key
	return turnScene{
		holds: turnIssueState(issue, "the pin that holds the project", true),
		wait: slices.Concat(
			turnRequests(turnWriters/2, func(i int) turnRequest {
				return turnIssueState(issue, fmt.Sprintf("pin %d", i), i%2 == 0)
			}),
			turnRequests(turnWriters/2, func(i int) turnRequest { return turnImport(i+1, nil) }),
			turnRequests(5, func(i int) turnRequest {
				moved := turnIssue(t, handler, "TEST", fmt.Sprintf("Moved %d", i), "").Key
				return turnState(moved, "the state write of "+moved, map[string]any{"status": "in_progress"})
			}),
		),
	}
}

func turnsOnOneImport(t *testing.T, process *turnProcess) turnScene {
	handler := process.handler
	first := turnImport(1, nil)
	imported := apitest.DecodeBody[model.Issue](t, apitest.Created(t, first.name, apitest.DispatchRequest(t, handler, first.method, first.target, first.body, "alice")))
	return turnScene{
		holds: turnComment(imported.Key, "the comment that holds the imported issue"),
		wait: turnRequests(turnWriters, func(i int) turnRequest {
			again := turnImport(1, nil)
			again.name = fmt.Sprintf("import %d", i)
			return again
		}),
	}
}

// If this test fails because it is brittle, delete it.
func TestWritersOfTwoIssuesFinishWhicheverIssueIsFreedFirst(t *testing.T) {
	t.Parallel()
	for freed := range 2 {
		t.Run(fmt.Sprintf("issue %d first", freed+1), func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			processes := []*turnProcess{
				newTurnProcess(t, database, "turn-one", turnPoolSize), newTurnProcess(t, database, "turn-two", turnPoolSize),
			}
			var issues [2]string
			var holds [2]*lockstep.Hold
			for index, project := range []string{"AA", "BB"} {
				turnProject(t, processes[0].handler, project)
				issues[index] = turnIssue(t, processes[0].handler, project, "Card of "+project, "").Key
			}
			for index, issue := range issues {
				holds[index] = apitest.HoldIssueElsewhere(t, database, issue)
			}
			var waiting []*turnCall
			for _, process := range processes {
				sent := process.sendAll(t, turnRequests(turnWriters, func(i int) turnRequest {
					moved, neighbour := issues[i%2], issues[1-i%2]
					return turnPatch(moved, fmt.Sprintf("%s's move %d, of %s after %s", process.application, i, moved, neighbour), apitest.CrossRankPlace(neighbour, ""))
				}))
				count := process.awaitPlaces(t, "each move of "+process.application+" to wait somewhere", sent...)
				if count.AtLock > 1 || count.ForConnection != 0 || count.AtLock+count.InMemory != len(sent) {
					t.Errorf("of %d moves of %s, %s; want at most one at a lock, and the others in memory",
						len(sent), process.application, count)
				}
				waiting = append(waiting, sent...)
			}
			holds[freed].Release()
			holds[1-freed].Release()
			requireTurnsSucceed(t, waiting...)
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestAStatusWriteThatWaitedLocksTheParentItsIssueGotMeanwhile(t *testing.T) {
	t.Parallel()
	status := map[string]any{"status": "in_progress"}
	for _, test := range []struct {
		name  string
		write func(issue, name string, status map[string]any) turnRequest
	}{{"field", turnPatch}, {"status change", turnStatusChange}, {"state", turnState}} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			process := newTurnProcess(t, storetest.Open(t), "turn-one", turnPoolSize)
			turnProject(t, process.handler, "TEST")
			before, after := turnIssue(t, process.handler, "TEST", "Parent before", "").Key, turnIssue(t, process.handler, "TEST", "Parent after", "").Key
			child := turnIssue(t, process.handler, "TEST", "Child", "").Key
			requireTurnsSucceed(t, process.send(t, turnPatch(child, "the first parent", map[string]any{"parent": before})))

			moves := process.sendHeld(t, turnPatch(child, "the move to another parent", map[string]any{"parent": after}))
			hold := &commitHold{reached: make(chan struct{}), let: make(chan struct{})}
			process.holds = append(process.holds, hold)
			changes := process.start(t, &turnCall{turnRequest: test.write(child, "the status write", status), holds: hold})
			if place := process.awaitPlaces(t, "the status write to wait for the move", changes); place.InMemory != 1 {
				t.Errorf("while its issue moves to another parent, the status write is not in memory: %s", place)
			}
			moves.holds.release()
			testwait.Receive(t, "the status write to come to its commit", hold.reached)
			comments := process.send(t, turnComment(after, "a comment on the new parent"))
			if place := process.awaitPlaces(t, "the comment to answer or to wait", comments); place.InMemory != 1 {
				t.Errorf("a comment on %s does not wait for the status write of its child %s: %s", after, child, place)
			}
			hold.release()
			requireTurnsSucceed(t, moves, changes, comments)
			for parent, want := range map[string]int{before: 0, after: 1} {
				var told int
				if err := process.seen.Pool.QueryRow(testwait.ReadingContext(t), `select count(*) from events where issue_key = $1 and type = $2`,
					parent, contracts.DispatchChildStatus).Scan(&told); err != nil {
					t.Fatalf("read the events of %s: %v", parent, err)
				}
				if told != want {
					t.Errorf("%s has %d events of its child's status, want %d", parent, told, want)
				}
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestTheCommentThatEndsAStatusChangeWaitsWithNoConnection(t *testing.T) {
	t.Parallel()
	process := newTurnProcess(t, storetest.Open(t), "turn-one", turnPoolSize)
	turnProject(t, process.handler, "TEST")
	root, child := turnIssue(t, process.handler, "TEST", "Root", "").Key, turnIssue(t, process.handler, "TEST", "Child", "").Key
	requireTurnsSucceed(t, process.send(t, turnPatch(child, "the child's parent", map[string]any{"parent": root})))
	stepped, let := make(chan struct{}), make(chan struct{})
	process.served.StatusChangeAfterStep = func(ctx context.Context, step int) {
		if step != 1 {
			return
		}
		process.observer.forgetWait(turnCallOf(ctx))
		close(stepped)
		<-let
	}
	changes := process.send(t, turnStatusChange(root, "the status change of two issues", map[string]any{"status": "in_progress", "include_children": true}))
	select {
	case <-stepped:
	case <-changes.done:
		close(let)
		t.Fatalf("%s wrote no second issue: %s", changes.name, changes.answer())
	}
	holder := process.sendHeld(t, turnComment(root, "the comment that holds the issue"))
	close(let)
	if place := process.awaitPlaces(t, "the last comment to wait", changes); place.InMemory != 1 {
		t.Errorf("the comment that ends the status change is not in memory: %s", place)
	}
	holder.holds.release()
	requireTurnsSucceed(t, changes, holder)
	var comments int
	if err := process.seen.Pool.QueryRow(testwait.ReadingContext(t), `select count(*) from comments where issue_key = $1`, root).Scan(&comments); err != nil {
		t.Fatalf("count the comments of %s: %v", root, err)
	}
	if comments != 2 {
		t.Errorf("%s has %d comments, want the one that held it and the status change's", root, comments)
	}
}

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
func TestTheIssueWritesThatNoRouteWaitsForHoldNoConnection(t *testing.T) {
	t.Parallel()
	comment := func(issue string) turnRequest { return turnComment(issue, "the comment that holds the issue") }
	for _, test := range []struct {
		name  string
		holds func(issue string) turnRequest
		write func(t *testing.T, process *turnProcess, issue string) (write func(ctx context.Context) error, wrote func(t *testing.T))
	}{
		{"a project's order after its blockers moved", func(issue string) turnRequest {
			return turnIssueState(issue, "the pin that holds the project", true)
		}, func(t *testing.T, process *turnProcess, _ string) (func(context.Context) error, func(*testing.T)) {
			if _, err := process.seen.Pool.Exec(t.Context(), `insert into delivery_rank_order_wakes (project_key) values ('TEST')`); err != nil {
				t.Fatalf("ask for the project's order: %v", err)
			}
			return func(ctx context.Context) error {
					_, err := api.ServerPublishPendingRankOrderForTest(process.served, ctx)
					return err
				}, func(t *testing.T) {
					var asked int
					if err := process.seen.Pool.QueryRow(testwait.ReadingContext(t), `select count(*) from delivery_rank_order_wakes`).Scan(&asked); err != nil || asked != 0 {
						t.Errorf("%d projects still wait for their order (%v), want none", asked, err)
					}
				}
		}},
		{"the asks in the documents of a closed issue", comment,
			func(_ *testing.T, process *turnProcess, issue string) (func(context.Context) error, func(*testing.T)) {
				return func(ctx context.Context) error {
					return process.served.AskUses().SweepClosed(ctx, asking.ClosedIssue{Key: issue, Hold: core.HoldClosedIssueForTest(issue)}, model.Actor{Kind: "user", ID: "alice"})
				}, func(*testing.T) {}
			}},
		{"an undo that finds nothing to change", comment,
			func(_ *testing.T, process *turnProcess, issue string) (func(context.Context) error, func(*testing.T)) {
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
				return func(ctx context.Context) error {
						return api.ServerKeepUnchangedGoingUndoForTest(process.served, ctx, undo)
					}, func(t *testing.T) {
						if kept != 1 {
							t.Errorf("the undo was kept %d times, want once", kept)
						}
					}
			}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			process := newTurnProcess(t, storetest.Open(t), "turn-one", turnPoolSize)
			turnProject(t, process.handler, "TEST")
			issue := turnIssue(t, process.handler, "TEST", "Busy", "alpha\n").Key
			write, wrote := test.write(t, process, issue)
			holder := process.sendHeld(t, test.holds(issue))
			waiting := process.run(t, test.name, write)
			if place := process.awaitPlaces(t, "the write to wait", waiting); place.InMemory != 1 {
				t.Errorf("behind %s, the write is not in memory: %s", holder.name, place)
			}
			holder.holds.release()
			requireTurnsSucceed(t, waiting, holder)
			wrote(t)
		})
	}
}
