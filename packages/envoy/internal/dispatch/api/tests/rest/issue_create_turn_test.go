//go:build testhooks

package rest_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func turnCreate(project, name string, more map[string]any) turnRequest {
	body := map[string]any{"project": project, "title": name}
	maps.Copy(body, more)
	return turnRequest{name: name, method: http.MethodPost, target: "/api/v1/issues", body: body}
}

// If this test fails because it is brittle, delete it.
func TestNewIssuesThatWaitHoldNoConnection(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		scene func(t *testing.T, process *turnProcess) turnScene
	}{
		{"behind their project", func(t *testing.T, process *turnProcess) turnScene {
			pinned := turnIssue(t, process.handler, "TEST", "Pinned", "").Key
			return turnScene{
				holds: turnIssueState(pinned, "the pin that holds the project", true),
				wait: turnRequests(turnWriters, func(i int) turnRequest {
					more := map[string]any{}
					if i%2 == 0 {
						more["external"] = fmt.Sprintf("acme/widgets#%d", i+1)
					}
					return turnCreate("TEST", fmt.Sprintf("New issue %d", i), more)
				}),
			}
		}},
		{"behind a blocked issue of another project under the same parent", func(t *testing.T, process *turnProcess) turnScene {
			turnProject(t, process.handler, "OTHER")
			under := map[string]any{"parent": turnIssue(t, process.handler, "TEST", "Parent", "").Key}
			blocked := map[string]any{"parent": under["parent"], "blocked_by": []string{turnIssue(t, process.handler, "OTHER", "Blocker", "").Key}}
			return turnScene{
				holds: turnCreate("OTHER", "The blocked child that holds the tree", blocked),
				wait:  turnRequests(turnWriters, func(i int) turnRequest { return turnCreate("TEST", fmt.Sprintf("Child %d", i), under) }),
			}
		}},
		{"behind the first import of their GitHub issue", func(*testing.T, *turnProcess) turnScene {
			return turnScene{
				holds: turnImport("the first import"),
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
func TestANewIssueHoldsNeitherItsProjectNorTheBoardWhileItWaitsForTheOther(t *testing.T) {
	t.Parallel()
	project := func(ctx context.Context, tx pgx.Tx) error {
		return store.LockOwner(ctx, tx, store.ProjectOwner("TEST"))
	}
	board := func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtext('issue-rank:' || $1))`, "TEST")
		return err
	}
	for _, test := range []struct {
		name          string
		first, second func(ctx context.Context, tx pgx.Tx) error
	}{{"a move holds the board and takes the project", board, project}, {"a move holds the project and takes the board", project, board}} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			process := newTurnProcess(t, storetest.Open(t), "turn-one", turnPoolSize)
			turnProject(t, process.handler, "TEST")
			ctx := testwait.Context(t)
			move, err := process.seen.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the move of another process: %v", err)
			}
			testcleanup.Add(t, func() { _ = move.Rollback(context.Background()) })
			if err := test.first(ctx, move); err != nil {
				t.Fatalf("take the first lock of the move: %v", err)
			}
			creates := process.sendAll(t, turnRequests(turnWriters, func(i int) turnRequest { return turnCreate("TEST", fmt.Sprintf("New issue %d", i), nil) }))
			count := process.awaitPlaces(t, "each create to wait", creates...)
			if count.AtLock != 1 || count.ForConnection != 0 || count.InMemory != len(creates)-1 {
				t.Errorf("of %d creates behind the move, %s; want one at the lock and the others in memory", len(creates), count)
			}
			if err := test.second(ctx, move); err != nil {
				t.Fatalf("the move cannot take its second lock while the creates wait for its first: %v", err)
			}
			if err := move.Commit(ctx); err != nil {
				t.Fatalf("end the move: %v", err)
			}
			requireTurnsSucceed(t, creates...)
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestANewChildGoesToWhomItsParentHasAfterTheWait(t *testing.T) {
	t.Parallel()
	process := newTurnProcess(t, storetest.Open(t), "turn-one", turnPoolSize)
	turnProject(t, process.handler, "TEST")
	parent := turnIssue(t, process.handler, "TEST", "The parent", "").Key
	asPerson := process.handler
	process.handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Del("X-Dispatch-User")
		r.Header.Set("Authorization", "Bearer agent-token")
		asPerson.ServeHTTP(w, r)
	})
	release := storetest.HoldInTurn(t, process.store, store.ProjectOwner("TEST"))
	create := process.send(t, turnCreate("TEST", "The child", map[string]any{"parent": parent, "force": true, "actor": apitest.SessionActor()}))
	if place := process.awaitPlaces(t, "the create to wait for the project", create); place.InMemory != 1 {
		t.Fatalf("the create is not in memory while its project is busy: %s", place)
	}
	apitest.SeedExec(t, process.seen, "give the parent to bob", `update issues set assignee = 'bob' where key = $1`, parent)
	release()
	requireTurnsSucceed(t, create)
	apitest.ExpectAssignee(t, apitest.DecodeBody[model.Issue](t, create.response).Assignee, "bob")
}
