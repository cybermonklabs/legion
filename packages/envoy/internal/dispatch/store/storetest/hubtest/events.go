package hubtest

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// RunLogWaker starts the production after-commit waker on an untraced connection
// of its own. The caller stops it before closing database.
func RunLogWaker(t testing.TB, database *store.Store, readers func()) func() {
	t.Helper()
	return runLogWaker(t, database, readers, true)
}

// RunEventWaker runs the production event and horizon wake path for a fixture
// with no search worker. Standing search rows do not wake those readers.
func RunEventWaker(t testing.TB, database *store.Store, readers func()) func() {
	t.Helper()
	return runLogWaker(t, database, readers, false)
}

type eventReads struct {
	*pgxpool.Pool
	queue bool
}

func (r eventReads) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if !r.queue && strings.Contains(sql, "search_items_queue") {
		args = []any{false}
	}
	return r.Pool.QueryRow(ctx, sql, args...)
}

// OpenEventWaker prepares an event and horizon waker without starting it. Its
// caller runs the returned function until cancellation, then closes its pool.
func OpenEventWaker(database *store.Store, readers func()) (run func(context.Context), close func(), err error) {
	waker, pool, err := openLogWaker(database, readers, false)
	if err != nil {
		return nil, nil, err
	}
	return waker.Run, pool.Close, nil
}

func openLogWaker(database *store.Store, readers func(), queue bool) (*events.LogWaker, *pgxpool.Pool, error) {
	config := database.Pool.Config()
	config.ConnConfig.Tracer = nil
	config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
	if config.ConnConfig.RuntimeParams == nil {
		config.ConnConfig.RuntimeParams = make(map[string]string)
	}
	config.ConnConfig.RuntimeParams["application_name"] = "hubtest event wakes"
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		return nil, nil, err
	}
	waker := events.NewLogWaker(eventReads{Pool: pool, queue: queue})
	waker.Readers = readers
	return waker, pool, nil
}

func runLogWaker(t testing.TB, database *store.Store, readers func(), queue bool) func() {
	t.Helper()
	waker, pool, err := openLogWaker(database, readers, queue)
	if err != nil {
		t.Fatalf("open the event waker's pool: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		waker.Run(ctx)
	}()
	var once sync.Once
	return func() {
		once.Do(func() {
			cancel()
			testwait.Receive(t, "the event waker to stop", done)
			pool.Close()
		})
	}
}

// EventWake returns the wake the production log waker signals after a committed
// event or a standing search queue row. It stops the waker when the test ends.
func EventWake(t testing.TB, database *store.Store) <-chan struct{} {
	t.Helper()
	wake := make(chan struct{}, 1)
	stop := RunLogWaker(t, database, func() {
		select {
		case wake <- struct{}{}:
		default:
		}
	})
	testcleanup.Add(t, stop)
	return wake
}

// EventOnlyWake returns a production event and horizon wake for a fixture with
// no search worker, and stops its waker when the test ends.
func EventOnlyWake(t testing.TB, database *store.Store) <-chan struct{} {
	t.Helper()
	wake := make(chan struct{}, 1)
	testcleanup.Add(t, RunEventWaker(t, database, func() {
		select {
		case wake <- struct{}{}:
		default:
		}
	}))
	return wake
}
