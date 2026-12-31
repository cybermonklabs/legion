//go:build testhooks

package going_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/sjawhar/envoy/internal/testwait"
)

const goingTestTry = 200 * time.Millisecond

type goingCallScene struct {
	testserver.CommandDocumentFixture
	handler http.Handler
	run     string
	undo    bool
	start   func(ctx context.Context) <-chan func(*testing.T)
}

func newGoingCallScene(t *testing.T, undo bool, options testserver.TestServerOptions) goingCallScene {
	t.Helper()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
	f := testserver.SeedCommandDocument(t, testserver.HeaderCommandWitness(handler, database, served, t.Context()))
	scene := goingCallScene{CommandDocumentFixture: f, handler: handler, undo: undo}
	if undo {
		scene.run = f.ApproveDocument(t, testserver.CommandDocumentWords, f.SuggestChange(t), 0).Run
		scene.start = func(ctx context.Context) <-chan func(*testing.T) { return scene.startUndo(ctx, "") }
	} else {
		_, client, calls := approvedSuggestions(t, f.CommandWitness, f)
		scene.run = calls[0].Run
		scene.start = func(ctx context.Context) <-chan func(*testing.T) {
			ended := make(chan func(*testing.T), 1)
			go func() {
				answer, err := client.Call(ctx, calls[0])
				ended <- rowEnding{answer, err}.requireCarriedOut
			}()
			return ended
		}
	}
	f.Server.GoingTurnLimit = goingTestTry
	limits := f.Db.Pool.TurnLimits()
	limits.Release = goingTestTry
	f.Db.Pool.SetTurnLimitsForTest(limits)
	testserver.AwaitSettled(t, f.Db, f.Artifact)
	return scene
}

func (s goingCallScene) startUndo(ctx context.Context, key string) <-chan func(*testing.T) {
	request := httptest.NewRequest(http.MethodPut, apitest.CommandBarRuns+"/"+s.run+"/reversal", nil)
	if key != "" {
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	ended := make(chan func(*testing.T), 1)
	go func() {
		answer := httptest.NewRecorder()
		testserver.HeaderCommandWitness(s.handler, s.Db, s.Server, ctx).Alice.ServeHTTP(answer, request)
		ended <- func(t *testing.T) {
			t.Helper()
			apitest.RequireCommandStatus(t, "undo the run once its issue is free", answer, http.StatusOK)
		}
	}()
	return ended
}

func (s goingCallScene) landed(t *testing.T) bool {
	t.Helper()
	var landed bool
	if err := s.Db.Pool.QueryRow(testwait.ReadingContext(t), `select exists(
		select from going_plan_landings where run_id = $1::uuid and (not $2 or reversal is not null))`, s.run, s.undo).Scan(&landed); err != nil {
		t.Fatalf("read whether the call is stored: %v", err)
	}
	return landed
}

func (s goingCallScene) comment(t *testing.T, body string) <-chan *httptest.ResponseRecorder {
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- apitest.DispatchRequest(t, s.Alice, http.MethodPost, "/api/v1/issues/"+s.Issue+"/comments", map[string]any{"body": body}, "")
	}()
	return answered
}

func (s goingCallScene) aroundEachTry(around func(try int, r *http.Request, serve func())) {
	canonical, gate := s.Server.GoingWrites, http.NewServeMux()
	var tries atomic.Int32
	gate.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		around(int(tries.Add(1)), r, func() { canonical.ServeHTTP(w, r) })
	})
	s.Server.GoingWrites = gate
}

func (s goingCallScene) countTries() (begun *atomic.Int32) {
	begun = new(atomic.Int32)
	s.aroundEachTry(func(try int, _ *http.Request, serve func()) {
		begun.Store(int32(try))
		serve()
	})
	return begun
}

func (s goingCallScene) stopBeforeTheSecondTry() (stopped <-chan struct{}, goOn func()) {
	reached, let := make(chan struct{}), make(chan struct{})
	s.aroundEachTry(func(try int, r *http.Request, serve func()) {
		if try == 2 {
			close(reached)
			select {
			case <-let:
			case <-r.Context().Done():
				return
			}
		}
		serve()
	})
	return reached, sync.OnceFunc(func() { close(let) })
}

func eachGoingCall(t *testing.T, test func(t *testing.T, scene goingCallScene)) {
	t.Helper()
	for name, undo := range map[string]bool{"a row": false, "an undo": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			test(t, newGoingCallScene(t, undo, testserver.TestServerOptions{}))
		})
	}
}

// A Going call has no transaction between two tries. A later write of its issue still waits for it
// when the issue is free by then.
func TestALaterWriteWaitsForAGoingCallBetweenItsTries(t *testing.T) {
	t.Parallel()
	const later = "the later comment"
	eachGoingCall(t, func(t *testing.T, scene goingCallScene) {
		stopped, goOn := scene.stopBeforeTheSecondTry()
		defer goOn()
		other := storetest.SecondProcess(t, scene.Db)
		hold := apitest.HoldIssueElsewhere(t, other, scene.Issue)
		ended := scene.start(t.Context())
		testwait.Receive(t, "the first try to end", stopped)
		answered := scene.comment(t, later)
		testwait.Until(t, "the later comment to wait in memory or in Postgres", func() ([2]int, bool) {
			standing, err := storetest.LockWaiters(testwait.ReadingContext(t), hold.Tx)
			if err != nil {
				t.Fatal(err)
			}
			inMemory := scene.Db.Pool.WritersInMemoryForTest()
			return [2]int{inMemory, standing}, inMemory == 2 || standing == 1
		})
		hold.Release()
		apitest.HoldIssueElsewhere(t, other, scene.Issue).Release()
		if stored := apitest.CommentsNamed(t, scene.Db, scene.Issue, later); stored != 0 {
			t.Fatal("a later comment had the issue between two tries of the call")
		}
		goOn()
		testwait.Receive(t, "the call to end", ended)(t)
		apitest.RequireCommandStatus(t, "the later comment", testwait.Receive(t, "the later comment to be stored", answered), http.StatusCreated)
	})
}

// While another connection holds the lock of the run, the next try cannot begin. So the call holds up
// no write of its issue.
func TestAGoingCallThatWaitsForItsRunHoldsUpNoWriteOfTheIssue(t *testing.T) {
	t.Parallel()
	eachGoingCall(t, func(t *testing.T, scene goingCallScene) {
		other := storetest.SecondProcess(t, scene.Db)
		hold := apitest.HoldIssueElsewhere(t, other, scene.Issue)
		ended := scene.start(t.Context())
		storetest.WaitForLockWaiters(t, hold.Tx, 1)
		rival := &lockstep.Hold{Name: "the lock of the run in another process", Step: lockstep.StepOwner}
		lockstep.Begin(t, other, rival)
		if err := core.LockGoingWrites(t.Context(), rival.Tx, scene.run); err != nil {
			t.Fatalf("hold the run between two tries: %v", err)
		}
		answered := scene.comment(t, "the later comment")
		hold.Release()
		apitest.RequireCommandStatus(t, "the later comment", testwait.Receive(t, "the later comment to be stored", answered), http.StatusCreated)
		if scene.landed(t) {
			t.Fatal("the call is stored while another connection holds its run")
		}
		rival.Release()
		testwait.Receive(t, "the call to end", ended)(t)
		if !scene.landed(t) {
			t.Fatal("the call ended and is not stored")
		}
	})
}

func TestAGoingCallWhoseCallerLeftHoldsUpNoWriteOfTheIssue(t *testing.T) {
	t.Parallel()
	eachGoingCall(t, func(t *testing.T, scene goingCallScene) {
		stopped, goOn := scene.stopBeforeTheSecondTry()
		defer goOn()
		hold := apitest.HoldIssueElsewhere(t, storetest.SecondProcess(t, scene.Db), scene.Issue)
		ctx, leave := context.WithCancel(t.Context())
		defer leave()
		scene.start(ctx)
		testwait.Receive(t, "the first try to end", stopped)
		answered := scene.comment(t, "the later comment")
		hold.Release()
		leave()
		apitest.RequireCommandStatus(t, "the later comment", testwait.Receive(t, "the later comment to be stored", answered), http.StatusCreated)
		if scene.landed(t) {
			t.Fatal("the call of a caller that left is stored")
		}
		testwait.Receive(t, "a second call", scene.start(t.Context()))(t)
		if !scene.landed(t) {
			t.Fatal("the second call ended and is not stored")
		}
	})
}

func TestAnUndoWhoseCallerLeavesWhileItWaitsGoesOnOnlyUnderItsKey(t *testing.T) {
	t.Parallel()
	for name, key := range map[string]string{"without a key": "", "with a key": "undo-goes-on"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			scene := newGoingCallScene(t, true, testserver.TestServerOptions{})
			tries := scene.countTries()
			hold := apitest.HoldIssueElsewhere(t, storetest.SecondProcess(t, scene.Db), scene.Issue)
			awaitATryAfter := func(earlier int32, inLine int) {
				t.Helper()
				testwait.Until(t, fmt.Sprintf("a try after try %d of the undo to wait (the tries begun, and the writers in line)", earlier), func() ([2]int, bool) {
					standing, err := storetest.LockWaiters(testwait.ReadingContext(t), hold.Tx)
					if err != nil {
						t.Fatal(err)
					}
					begun := tries.Load()
					return [2]int{int(begun), standing}, begun > earlier && standing == inLine
				})
			}
			var newest int64
			if err := scene.Db.Pool.QueryRow(t.Context(), `select max(id) from events`).Scan(&newest); err != nil {
				t.Fatal(err)
			}
			ctx, leave := context.WithCancel(t.Context())
			defer leave()
			undo := scene.startUndo(ctx, key)
			awaitATryAfter(1, 1)
			leave()
			const later = "the later comment"
			var answered <-chan *httptest.ResponseRecorder
			if key == "" {
				testwait.Receive(t, "the undo to end while its issue is busy", undo)
				if scene.landed(t) {
					t.Fatal("the undo of a caller that left is stored")
				}
				scene.RequireSuggestions(t, 1, 1)
				left := tries.Load()
				answered = scene.comment(t, later)
				storetest.WaitForLockWaiters(t, hold.Tx, 1)
				undo = scene.startUndo(t.Context(), key)
				testwait.Until(t, "a second undo to begin while the issue is busy (the tries begun)", func() (int32, bool) {
					return tries.Load(), tries.Load() > left
				})
			} else {
				awaitATryAfter(tries.Load(), 1)
				answered = scene.comment(t, later)
			}
			hold.Release()
			apitest.RequireCommandStatus(t, "the later comment", testwait.Receive(t, "the later comment to be stored", answered), http.StatusCreated)
			testwait.Receive(t, "the undo to end once its issue is free", undo)(t)
			testwait.Receive(t, "the undo to be sent again", scene.startUndo(t.Context(), key))(t)
			if !scene.landed(t) {
				t.Fatal("the undo ended and is not stored")
			}
			scene.RequireSuggestions(t, 1, 0)
			if stored := apitest.CountRows(t, scene.Db, `select count(*) from events where id > $1 and type <> 'comment.created'`, newest); stored != 1 {
				t.Errorf("the undo is stored %d times, want once", stored)
			}
		})
	}
}

// A full queue makes a call pause before its next try. A caller that leaves in that pause ends it.
func TestAnUndoWhoseCallerLeavesInItsPauseChangesNothing(t *testing.T) {
	t.Parallel()
	pauses := clocktest.New(time.Now())
	scene := newGoingCallScene(t, true, testserver.TestServerOptions{Clock: pauses})
	limits := scene.Db.Pool.TurnLimits()
	limits.Requests = 1
	scene.Db.Pool.SetTurnLimitsForTest(limits)
	hold := apitest.HoldIssueElsewhere(t, storetest.SecondProcess(t, scene.Db), scene.Issue)
	waiting := scene.comment(t, "the comment that fills the queue")
	storetest.WaitForLockWaiters(t, hold.Tx, 1)
	ctx, leave := context.WithCancel(t.Context())
	defer leave()
	ended := scene.start(ctx)
	testwait.Until(t, "the undo to pause before its next try", func() ([]time.Time, bool) {
		now, armed := pauses.Now(), pauses.Armed()
		return armed, slices.ContainsFunc(armed, func(at time.Time) bool { return at.After(now) && !at.After(now.Add(3*time.Second)) })
	})
	leave()
	testwait.Receive(t, "the undo to end while its issue is busy", ended)
	hold.Release()
	apitest.RequireCommandStatus(t, "the comment that waited", testwait.Receive(t, "the comment to be stored", waiting), http.StatusCreated)
	if scene.landed(t) {
		t.Fatal("the undo of a caller that left is stored")
	}
	scene.RequireSuggestions(t, 1, 1)
	testwait.Receive(t, "a second undo", scene.start(t.Context()))(t)
	scene.RequireSuggestions(t, 1, 0)
}

// Each try waits its whole time, also when the call has waited for longer in all. Otherwise it would
// try again and again with no wait.
func TestEachTryOfAGoingCallWaitsItsWholeTime(t *testing.T) {
	t.Parallel()
	const expired = 4
	eachGoingCall(t, func(t *testing.T, scene goingCallScene) {
		tries := make(chan time.Duration, 100)
		scene.aroundEachTry(func(_ int, _ *http.Request, serve func()) {
			began := time.Now()
			serve()
			tries <- time.Since(began)
		})
		hold := apitest.HoldIssueElsewhere(t, storetest.SecondProcess(t, scene.Db), scene.Issue)
		ended := scene.start(t.Context())
		for try := range expired {
			if took := testwait.Receive(t, "a try to end", tries); took < goingTestTry {
				t.Errorf("try %d ended after %s, want at least %s", try+1, took, goingTestTry)
			}
		}
		hold.Release()
		testwait.Receive(t, "the call to end", ended)(t)
	})
}
