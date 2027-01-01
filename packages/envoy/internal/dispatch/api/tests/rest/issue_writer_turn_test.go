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

func (p *turnProcess) holdOwner(t *testing.T, owner store.Owner) (release func()) {
	t.Helper()
	held, err := p.store.Pool.BeginInTurn(testwait.Context(t), func(ctx context.Context, tx pgx.Tx) error {
		return store.LockOwner(ctx, tx, owner)
	})
	if err != nil {
		t.Fatalf("hold %s: %v", owner.LockKey(), err)
	}
	release = sync.OnceFunc(func() { _ = held.Rollback(context.Background()) })
	testcleanup.Add(t, release)
	return release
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
	release := process.holdOwner(t, store.IssueOwner(child))
	change := process.send(t, turnStatusChange(child, "the status change", map[string]any{"status": "in_progress"}))
	for _, parent := range parents[1:] {
		if place := process.awaitPlaces(t, "the status change to answer or to wait", change); place.InMemory != 1 {
			t.Fatalf("the status change is not in memory before the child's move under %s: %s", parent, place)
		}
		moveUnder(parent)
		next := process.holdOwner(t, store.IssueOwner(parent))
		process.observer.forgetWait(change)
		release()
		release = next
	}
	if place := process.awaitPlaces(t, "the status change to wait for the last parent", change); place.InMemory != 1 {
		t.Errorf("the status change does not wait for %s, under which the child is now: %s", parents[3], place)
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

func TestARunOverTheOrdersOfProjectsLetsTheirWritesGoFirstOnlyOnce(t *testing.T) {
	t.Parallel()
	process := newTurnProcess(t, storetest.Open(t), "turn-one", turnPoolSize)
	turnProject(t, process.handler, "TEST")
	turnProject(t, process.handler, "FREE")
	apitest.SeedExec(t, process.seen, "ask for the order of both projects", `
		insert into delivery_rank_order_wakes (project_key) values ('TEST'), ('FREE') on conflict do nothing`)
	storetest.RequireOneTimeToGiveWay(t, process.store, store.ProjectOwner("TEST"), store.ProjectOwner("FREE"), func(ctx context.Context) error {
		api.ServerPublishPendingRankOrdersForTest(process.served, ctx)
		return nil
	})
	if asked := apitest.CountRows(t, process.seen, `select count(*) from delivery_rank_order_wakes`); asked != 0 {
		t.Errorf("%d projects still wait for their order, want none", asked)
	}
}

// If this test fails because it is brittle, delete it.
func TestTheOrderOfAProjectWaitsForItsRevisionWithoutTheProject(t *testing.T) {
	t.Parallel()
	process := newTurnProcess(t, storetest.Open(t), "turn-one", turnPoolSize)
	turnProject(t, process.handler, "TEST")
	issue := turnIssue(t, process.handler, "TEST", "Ranked", "").Key
	apitest.SeedExec(t, process.seen, "ask for the project's order", `insert into delivery_rank_order_wakes (project_key) values ('TEST') on conflict do nothing`)
	other, err := process.seen.Pool.Begin(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	release := sync.OnceFunc(func() { _ = other.Rollback(context.Background()) })
	testcleanup.Add(t, release)
	held, err := store.LockRows(testwait.Context(t), other, `select revision from delivery_rank_project_revisions where project_key = 'TEST' for update`)
	if err != nil || held.RowsAffected() != 1 {
		t.Fatalf("another transaction locks %d revisions of the project, want 1: %v", held.RowsAffected(), err)
	}
	order := process.run(t, "the project's order", func(ctx context.Context) error {
		api.ServerPublishPendingRankOrdersForTest(process.served, ctx)
		return nil
	})
	testwait.Until(t, "the project's order to give its connection back while another transaction holds the revision", func() (string, bool) {
		if waiting := apitest.CountRows(t, process.seen, `
			select count(*) from pg_stat_activity where datname = current_database() and wait_event_type = 'Lock'`); waiting != 0 {
			t.Fatalf("%d sessions wait in PostgreSQL for the revision, want the project's order to wait with no connection and without the project", waiting)
		}
		return process.count(t, []*turnCall{order}).String(), process.observer.inMemory(order)
	})
	process.requireAnswered(t, process.send(t, turnIssueState(issue, "a pin in the same project", true)), "while the project's order waits for the revision")
	release()
	requireTurnsSucceed(t, order)
	if asked := apitest.CountRows(t, process.seen, `select count(*) from delivery_rank_order_wakes`); asked != 0 {
		t.Errorf("%d projects still wait for their order, want none", asked)
	}
}
