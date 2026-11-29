package storetest

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// xidPoll is one read of pg_stat_activity: sent when the query left, received when its answer
// came back, and the backends that held an xid in the snapshot taken between the two.
type xidPoll struct {
	sent     time.Time
	received time.Time
	holders  []uint32
}

// Measure runs operation while it records every statement and polls which backends hold an xid,
// and answers the xid windows of the transactions operation's marked context ran (MarkXid). pool
// is the pool under test; the poller dials a connection of its own from its configuration,
// untraced, so it never waits for one of the pool's. operation runs on its caller's goroutine, in
// a test that runs alone in the process: a Measure in a parallel test, or in a subtest of one,
// fails before it measures (requireMeasuredAlone).
func (x *XidTracer) Measure(t testing.TB, pool *store.Pool, operation func()) *XidReport {
	t.Helper()
	requireMeasuredAlone(t)

	ctx := context.Background()
	config := pool.Config().ConnConfig.Copy()
	config.Tracer = nil
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatalf("xid rig: open the poll connection: %v", err)
	}
	defer conn.Close(ctx)
	const holdersQuery = `
		select pid from pg_stat_activity
		where datname = current_database() and backend_xid is not null and pid <> pg_backend_pid()`
	poll := func() (xidPoll, error) {
		sample := xidPoll{sent: time.Now()}
		rows, err := conn.Query(ctx, holdersQuery)
		if err != nil {
			return sample, err
		}
		holders, err := pgx.CollectRows(rows, pgx.RowTo[uint32])
		sample.received = time.Now()
		sample.holders = holders
		return sample, err
	}
	// The first poll prepares the statement, so no later one pays for it.
	if _, err := poll(); err != nil {
		t.Fatalf("xid rig: poll pg_stat_activity: %v", err)
	}

	x.mu.Lock()
	x.spans = nil
	blind := x.blind
	x.mu.Unlock()
	x.recording.Store(true)

	stop := make(chan struct{})
	var polls []xidPoll
	var pollErr error
	polled := make(chan struct{})
	go func() {
		defer close(polled)
		if blind > 0 {
			select {
			case <-stop:
				return
			case <-time.After(blind):
			}
		}
		for {
			sample, err := poll()
			if err != nil {
				pollErr = err
				return
			}
			polls = append(polls, sample)
			select {
			case <-stop:
				return
			default:
			}
			if wait := xidPollInterval - time.Since(sample.sent); wait > 0 {
				time.Sleep(wait)
			}
		}
	}()
	// The capture ends however operation leaves: a t.Fatalf inside it exits through the deferred
	// calls alone. Left running, the poller would query a connection Measure's defer closes, and
	// the tracer would go on recording into the next Measure's capture
	// (TestAStoppedMeasureEndsItsCapture). endCapture is deferred after conn.Close, so on such an
	// exit it runs first.
	endCapture := sync.OnceFunc(func() {
		close(stop)
		<-polled
		x.recording.Store(false)
	})
	defer endCapture()

	started := time.Now()
	operation()
	finished := time.Now()
	// The statements done by now are copied once the capture has ended: a route's own goroutines,
	// a broadcast's deliveries, may still run a transaction after operation returns, and a
	// statement still in flight is left out, and its transaction unjudged, as one that begins
	// after the capture is.
	endCapture()
	statements := x.doneStatements()
	if pollErr != nil {
		t.Fatalf("xid rig: poll pg_stat_activity: %v", pollErr)
	}
	return analyzeXidWindows(statements, polls, finished.Sub(started))
}

// doneStatements takes the capture's spans and answers the statements of those done by now: end
// writes a statement whole before it marks the span done, and a span still in flight is left out.
func (x *XidTracer) doneStatements() []XidStatement {
	x.mu.Lock()
	spans := x.spans
	x.spans = nil
	x.mu.Unlock()
	statements := make([]XidStatement, 0, len(spans))
	for _, span := range spans {
		if span.done.Load() {
			statements = append(statements, span.statement)
		}
	}
	return statements
}

// xidMeasuringEnv is the variable requireMeasuredAlone sets for the rest of a measuring test.
// Nothing reads it: setting it through testing.T.Setenv is how a Measure claims the process.
const xidMeasuringEnv = "DISPATCH_XID_MEASURING"

// requireMeasuredAlone fails t before anything is measured when another test of the process may
// run beside it: when t, or a test it runs under, called t.Parallel. A Measure needs the process
// to itself for its window's first statement, which the polls decide where they leave a blind
// spot (xidWindowOf): of the statements that began before the first poll that saw the xid, the
// first that may assign one (xidWriteSQL) and ends after the last poll that saw none opens the
// window, though its own result says it wrote nothing. Other tests' work beside the Measure, on
// this process's CPUs and on the database server they share, stretches the poller's round trips
// and so that blind spot, which can start a window at such a statement and count statements the
// transaction ran with no xid against the shape the measurement declares (XidShape).
//
// The check is testing's own for a test that changes the process: T.Setenv refuses a test that is
// parallel or under a parallel one, and makes a later t.Parallel in it panic.
func requireMeasuredAlone(t testing.TB) {
	t.Helper()
	if refused := setenvRefusal(t); refused != nil {
		t.Fatalf("XID RIG PROBLEM (not a finding about the code): Measure needs its test to run alone in the process, and this test or one it runs under called t.Parallel (%v); remove that t.Parallel", refused)
	}
}

// setenvRefusal sets xidMeasuringEnv for the rest of t and answers testing's refusal, nil when
// there was none. The refusal is answered rather than failed here, so the failure is reported at
// the test's call to Measure and not inside testing's own frames.
func setenvRefusal(t testing.TB) (refused any) {
	defer func() { refused = recover() }()
	t.Setenv(xidMeasuringEnv, "1")
	return nil
}
