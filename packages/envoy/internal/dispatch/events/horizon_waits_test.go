package events

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/store/connwait"
)

var waitBounds = connwait.Bounds{First: time.Second, Later: 2 * time.Second}

func requestOf(ctx context.Context) context.Context {
	accesslog.HandlerOn("/r", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { ctx = r.Context() }),
		nil, slog.New(slog.DiscardHandler), nil).ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, http.MethodGet, "/r", nil))
	return ctx
}

func waitingHorizonDB() (db *scriptedHorizonDB, free chan struct{}, acquires *int) {
	db = &scriptedHorizonDB{script: []scriptedObservation{{newest: 8, xid: 101, selfProves: true}}}
	free, acquires = make(chan struct{}), new(int)
	db.acquiring = func(ctx context.Context) error {
		*acquires++
		shared := connwait.SharedOf(ctx)
		shared.Begin(waitBounds)
		select {
		case <-free:
			shared.End(true)
			return nil
		case <-ctx.Done():
			shared.End(false)
			return ctx.Err()
		}
	}
	return db, free, acquires
}

func TestHorizonAnObservationsWaitOutlivesTheCallerThatStartedIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		start func(ctx context.Context) (context.Context, context.CancelFunc)
		ends  func(err error) bool
	}{
		{"a caller that left", context.WithCancel, func(err error) bool { return errors.Is(err, context.Canceled) }},
		{"a request that was refused its wait", func(ctx context.Context) (context.Context, context.CancelFunc) {
			return context.WithCancel(requestOf(ctx))
		}, func(err error) bool { refused, ok := connwait.Refused(err); return ok && !refused.Later }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				db, free, acquires := waitingHorizonDB()
				horizon := NewHorizon(db)
				starting, leave := tc.start(t.Context())
				defer leave()
				started, joined := make(chan observeAnswer, 1), make(chan observeAnswer, 1)
				go observeInto(starting, horizon, 0, started)
				synctest.Wait()
				go observeInto(t.Context(), horizon, 0, joined)
				time.Sleep(waitBounds.First)
				synctest.Wait()
				leave()
				if got := <-started; !tc.ends(got.err) {
					t.Fatalf("the starter's observe answered %v", got.err)
				}
				close(free)
				if got := <-joined; got.err != nil || got.number != 1 || *acquires != 1 {
					t.Fatalf("the caller that joined got observation %d, %v after %d waits; want observation 1 of the one wait that both shared", got.number, got.err, *acquires)
				}
			})
		})
	}
}

func TestHorizonAnObservationWaitsForNoOneOnceItsCallersLeft(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		db, free, acquires := waitingHorizonDB()
		horizon := NewHorizon(db)
		answers := make(chan observeAnswer, 2)
		for range 2 {
			go observeInto(requestOf(t.Context()), horizon, 0, answers)
		}
		for range 2 {
			if _, refused := connwait.Refused((<-answers).err); !refused {
				t.Fatal("a request was not refused its wait")
			}
		}
		synctest.Wait()
		horizon.mu.Lock()
		inFlight := horizon.inFlight
		horizon.mu.Unlock()
		if inFlight != nil {
			t.Fatal("the observation still waits for a connection that no caller waits for")
		}
		close(free)
		if number, _, err := horizon.observe(t.Context(), 0, &ownRuns{}); err != nil || number != 2 || *acquires != 2 {
			t.Fatalf("the next caller got observation %d, %v after %d waits; want observation 2, its own", number, err, *acquires)
		}
	})
}

func TestHorizonARequestThatWaitsForItIsRefusedByWhatItHasDone(t *testing.T) {
	t.Parallel()
	reads := map[string]func(ctx context.Context, horizon *Horizon) error{
		"Safe":  func(ctx context.Context, horizon *Horizon) error { _, err := horizon.Safe(ctx); return err },
		"Await": func(ctx context.Context, horizon *Horizon) error { _, err := horizon.Await(ctx); return err },
		"AwaitWithin": func(ctx context.Context, horizon *Horizon) error {
			wait, cancel := context.WithTimeout(ctx, time.Minute)
			defer cancel()
			_, err := horizon.AwaitWithin(ctx, wait)
			return err
		},
	}
	for name, read := range reads {
		for _, connected := range []bool{false, true} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					db, _, _ := waitingHorizonDB()
					ctx, want := requestOf(t.Context()), waitBounds.First
					if connected {
						accesslog.TimingOf(ctx).NoteConnection()
						want = waitBounds.Later
					}
					began := time.Now()
					refused, ok := connwait.Refused(read(ctx, NewHorizon(db)))
					if !ok || refused.Later != connected || time.Since(began) != want {
						t.Fatalf("%s of a request (connected before: %t) was refused %+v (%t) after %s; want a refusal after %s", name, connected, refused, ok, time.Since(began), want)
					}
				})
			})
		}
	}
}
