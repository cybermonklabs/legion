//go:build testhooks

package events

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/runlimit"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestHorizonRequestBatchesKeepTheOriginalRunLimit(t *testing.T) {
	t.Parallel()
	for name, call := range map[string]func(*Horizon, context.Context) error{
		"Mark": func(h *Horizon, ctx context.Context) error {
			_, err := h.Mark(ctx)
			return err
		},
		"Safe": func(h *Horizon, ctx context.Context) error {
			_, err := h.Safe(ctx)
			return err
		},
		"Await": func(h *Horizon, ctx context.Context) error {
			_, err := h.Await(ctx)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runs := clocktest.New(horizonTestStart)
			client, leave := context.WithCancel(t.Context())
			defer leave()
			request, endRequest := (runlimit.Limit{Clock: runs, Until: horizonTestStart.Add(10 * time.Minute)}).End(client)
			defer endRequest()
			runs.Advance(10*time.Minute - 2*time.Second)
			db := newRunLimitHorizonDB(t)
			horizon := NewHorizon(db)
			horizon.SetClock(runs)
			answered := make(chan error, 1)
			go func() { answered <- call(horizon, request) }()
			work := testwait.Receive(t, "the request's batch to reach the database", db.sent)
			leave()
			if err := testwait.Receive(t, "the caller to leave its held batch", answered); !errors.Is(err, context.Canceled) {
				t.Fatalf("the departed caller = %v, want its cancellation", err)
			}
			endRequest()
			runs.Advance(2*time.Second - time.Nanosecond)
			if err := work.Err(); err != nil {
				t.Fatalf("the batch ended before the original request limit after its client left: %v", err)
			}
			runs.Advance(time.Nanosecond)
			if err := work.Err(); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("the batch at the original request limit = %v, want deadline exceeded", err)
			}
			testwait.Receive(t, "the expired batch's results to close", db.closed)
			testwait.Receive(t, "the expired batch's connection to release", db.released)
		})
	}
}

func TestHorizonARequestLimitDoesNotEndAnIndependentObservation(t *testing.T) {
	t.Parallel()
	runs := clocktest.New(horizonTestStart)
	request, endRequest := (runlimit.Limit{Clock: runs, Until: horizonTestStart.Add(10 * time.Minute)}).End(t.Context())
	defer endRequest()
	runs.Advance(10*time.Minute - 2*time.Second)
	db := newRunLimitHorizonDB(t)
	horizon := NewHorizon(db)
	horizon.SetClock(runs)
	independent := make(chan error, 1)
	go func() {
		_, _, err := horizon.observe(t.Context(), 0, &ownRuns{})
		independent <- err
	}()
	work := testwait.Receive(t, "the independent observation to reach the database", db.sent)
	parked := make(chan struct{}, 1)
	horizon.afterObservationParked = func() { parked <- struct{}{} }
	joined := make(chan error, 1)
	go func() {
		_, _, err := horizon.observe(request, 0, &ownRuns{})
		joined <- err
	}()
	testwait.Receive(t, "the limited request to join the independent observation", parked)
	runs.Advance(2 * time.Second)
	if err := testwait.Receive(t, "the joined request to leave at its limit", joined); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the request at its limit = %v, want deadline exceeded", err)
	}
	if err := work.Err(); err != nil {
		t.Fatalf("the request's limit ended an independently owned observation: %v", err)
	}
	db.unblock()
	if err := testwait.Receive(t, "the independent observation to finish after its waiter left", independent); err != nil {
		t.Fatalf("the independent observation after its limited waiter left: %v", err)
	}
	testwait.Receive(t, "the independent batch's results to close", db.closed)
	testwait.Receive(t, "the independent batch's connection to release", db.released)
}

type runLimitHorizonDB struct {
	*scriptedHorizonDB
	sent     chan context.Context
	closed   chan struct{}
	released chan struct{}
	resume   chan struct{}
	unblock  func()
}

func newRunLimitHorizonDB(t *testing.T) *runLimitHorizonDB {
	t.Helper()
	db := &runLimitHorizonDB{
		scriptedHorizonDB: &scriptedHorizonDB{script: []scriptedObservation{{newest: 8, xid: 101, selfProves: true}}},
		sent:              make(chan context.Context, 1), closed: make(chan struct{}, 1), released: make(chan struct{}, 1), resume: make(chan struct{}),
	}
	db.unblock = sync.OnceFunc(func() { close(db.resume) })
	t.Cleanup(db.unblock)
	return db
}

func (db *runLimitHorizonDB) Acquire(ctx context.Context) (*runLimitHorizonDB, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return db, nil
}

func (db *runLimitHorizonDB) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	db.sent <- ctx
	var results pgx.BatchResults
	select {
	case <-ctx.Done():
		results = &scriptedResults{err: ctx.Err()}
	case <-db.resume:
		results = db.scriptedHorizonDB.SendBatch(ctx, batch)
	}
	return &closeRecordingResults{BatchResults: results, closed: db.closed}
}

func (db *runLimitHorizonDB) Release() { db.released <- struct{}{} }
