//go:build testhooks

package rest_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/testwait"
)

type deployCloses struct {
	testserver.CloseDeployRig
	keys []string
}

func newDeployCloses(t *testing.T, count int) deployCloses {
	t.Helper()
	rig := deployCloses{CloseDeployRig: testserver.NewCloseDeployRig(t, "", true, false)}
	rig.keys = []string{rig.Key}
	for number := 1; number < count; number++ {
		key := rig.Issue(t, fmt.Sprintf("Close %d", number), testserver.LiveDeployCheck(""))
		apitest.WriteKnownMergeOnBase(t, rig.Database, apitest.CloseRepo, 100+number, fmt.Sprintf("%040x", number), key, "main", apitest.AfterMergeM)
		rig.Record(t, key, "live", "tester", "pass", apitest.AfterMergeC1)
		rig.keys = append(rig.keys, key)
	}
	return rig
}

func (rig deployCloses) process(t *testing.T, application string) *turnProcess {
	t.Helper()
	options, github := testserver.AfterMergeGitHubOptions(t, nil)
	github.Carry("main", apitest.AfterMergeM, apitest.AfterMergeC1, apitest.AfterMergeC2)
	github.Hold(apitest.AfterMergeM, apitest.AfterMergeC1, apitest.AfterMergeC2)
	return newTurnProcessOf(t, rig.Database, application, turnPoolSize, options)
}

func (rig deployCloses) holdDeploys(t *testing.T) (release func()) {
	t.Helper()
	tx, err := rig.Database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	release = sync.OnceFunc(func() { _ = tx.Rollback(context.Background()) })
	t.Cleanup(release)
	if err := delivery.LockCheckedDeploys(t.Context(), tx, apitest.CloseRepo, nil); err != nil {
		t.Fatal(err)
	}
	return release
}

func (rig deployCloses) awaitWaiters(t *testing.T, what string, want int) {
	t.Helper()
	testwait.Until(t, what, func() (int, bool) {
		var waiting int
		if err := rig.Database.Pool.QueryRow(testwait.ReadingContext(t), `
			select count(*) from pg_stat_activity
			where datname = current_database() and wait_event_type = 'Lock' and wait_event = 'advisory'`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting, waiting == want
	})
}

func (rig deployCloses) requireDone(t *testing.T) {
	t.Helper()
	for _, key := range rig.keys {
		apitest.CloseCheckStatus(t, rig.Database, key, "done", true)
	}
}

// If this test fails because it is brittle, delete it.
func TestClosesThatWaitForOneRepositorysDeploysHoldAtMostEightConnections(t *testing.T) {
	t.Parallel()
	rig := newDeployCloses(t, turnPoolSize+2)
	process := rig.process(t, "turn-one")
	release := rig.holdDeploys(t)
	done := map[string]any{"status": "done"}
	waiting := process.sendAll(t, turnRequests(len(rig.keys), func(i int) turnRequest {
		key := rig.keys[i]
		if i%2 == 0 {
			return turnPatch(key, "the PATCH that closes "+key, done)
		}
		return turnState(key, "the state write that closes "+key, done)
	}))
	count := process.awaitPlaces(t, "each close to wait somewhere", waiting...)
	if count.AtLock > turnPlaces || count.ForConnection != 0 || count.AtLock+count.InMemory != len(waiting) {
		t.Errorf("of %d closes that wait for the deploys of one repository, %s; want at most %d at a lock and the others in memory",
			len(waiting), count, turnPlaces)
	}
	release()
	requireTurnsSucceed(t, waiting...)
	rig.requireDone(t)
}

// If this test fails because it is brittle, delete it.
func TestAnUndoInLineForItsRunAndACloseUnderThatRunBothEnd(t *testing.T) {
	t.Parallel()
	rig := newDeployCloses(t, 2)
	undoes, calls := rig.process(t, "turn-undo"), rig.process(t, "turn-call")
	run, undone, called := uuid.NewString(), rig.keys[0], rig.keys[1]
	stopped, stop := context.WithCancel(context.Background())
	closes := func(ctx context.Context, process *turnProcess, key string) error {
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		defer context.AfterFunc(stopped, cancel)()
		response := httptest.NewRecorder()
		request := apitest.NewDispatchRequest(t, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": "done"}, "alice")
		process.handler.ServeHTTP(response, request.WithContext(ctx))
		if response.Code != http.StatusOK {
			return fmt.Errorf("the close of %s answered %d %s", key, response.Code, response.Body)
		}
		return nil
	}
	release := rig.holdDeploys(t)
	var underRun atomic.Bool

	undo := undoes.run(t, "the undo, which takes its run before the deploys", func(ctx context.Context) error {
		sequence := 0
		return closes(going.WithGoingMutationForTest(ctx, &core.GoingRouteMutation{
			Item: undone, Sequence: &sequence,
			BeforeIssue: func(ctx context.Context, tx pgx.Tx) error {
				return errors.Join(going.LockGoingWrites(ctx, tx, run), tx.QueryRow(ctx, `select last_seq from issues where key = $1`, undone).Scan(&sequence))
			},
			Keep: func(context.Context, pgx.Tx, *goingplan.Effect, int) error { return nil },
		}), undoes, undone)
	})
	rig.awaitWaiters(t, "the undo to stand in line for its run and the deploys", 1)
	call := calls.run(t, "the call that closes an issue under the run", func(ctx context.Context) error {
		guard, err := rig.Database.Pool.Begin(stopped)
		if err != nil {
			return err
		}
		defer func() { _ = guard.Rollback(context.Background()) }()
		if err := going.LockGoingWrites(stopped, guard, run); err != nil {
			return err
		}
		underRun.Store(true)
		return closes(ctx, calls, called)
	})
	t.Cleanup(stop)
	rig.awaitWaiters(t, "the call to wait too", 2)
	if underRun.Load() {
		t.Error("the undo waits for the deploys without its run, so the call took the run and waits for the deploys behind it")
	}
	release()
	requireTurnsSucceed(t, undo, call)
	rig.requireDone(t)
}
