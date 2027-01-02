//go:build testhooks

package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/testwait"
)

type sentStatements struct {
	mu  sync.Mutex
	sql []string
}

func (s *sentStatements) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sql = append(s.sql, data.SQL)
	return ctx
}

func (s *sentStatements) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (s *sentStatements) takesATransactionID() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.ContainsFunc(s.sql, func(sql string) bool { return strings.Contains(sql, "pg_current_xact_id()") })
}

func TestAPausedKeyFillStartsNothing(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database, classes := openFillStartStore(t, true)
	sent := &sentStatements{}
	config := database.Pool.Config()
	config.ConnConfig.Tracer = sent
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		testwait.Returns(t, "the connections of the traced pool to come back, so the pool closes", pool.Close)
	})
	traced := &Store{Pool: NewPool(pool)}
	fills := []keyFill{{table: fillStartChild, around: traced.pausedAndPaced(clock.Real(), func(float64, int64, time.Duration, int64) time.Duration { return 0 })}}

	changeRow(t, database, `update key_fill_control set paused = true`)
	if err := traced.fillKeys(ctx, discardLog, classes, fills); !errors.Is(err, ErrKeyFillPaused) {
		t.Fatalf("the paused fill answers %v, want %v", err, ErrKeyFillPaused)
	}
	if rows := countRowSecurityRows(t, database, "key_fills", "t.started_at is not null and t.done_at is null"); rows != 0 || sent.takesATransactionID() {
		t.Errorf("the paused fill recorded %d tables and took a transaction id: %t, want neither", rows, sent.takesATransactionID())
	}

	changeRow(t, database, `update key_fill_control set paused = false`)
	if err := traced.fillKeys(ctx, discardLog, classes, fills); err != nil {
		t.Fatalf("the started fill: %v", err)
	}
	if record := readKeyFill(t, database, fillStartChild); !record.done || !sent.takesATransactionID() {
		t.Errorf("the started fill reads %+v and took a transaction id: %t, want done after it took one", record, sent.takesATransactionID())
	}
}

func TestAKeyFillPausedWhileItWaitsStopsAndWaitsAgain(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database, classes := openFillStartStore(t, true)
	begun := countRowSecurityRows(t, database, "key_fills", "t.started_at is not null")
	request, _ := openRequestThatSawNoMark(t, ctx, database)
	fill := func(afterAttempt func(attempt int)) error {
		attempt := 0
		around := database.pausedAndPaced(clock.Real(), func(float64, int64, time.Duration, int64) time.Duration {
			attempt++
			afterAttempt(attempt)
			return 0
		})
		return database.fillKeys(ctx, discardLog, classes, []keyFill{{table: fillStartChild, around: around}})
	}
	requireOnlyMarked := func(when string) {
		t.Helper()
		if record := readKeyFill(t, database, fillStartChild); record != (keyFillRecord{}) || countRowSecurityRows(t, database, "key_fills", "t.started_at is not null and t.table_name not in ("+QuoteLiterals(StepsOfMessages())+")") != begun+1 {
			t.Errorf("%s the fill reads %+v, want its mark and no block", when, record)
		}
		requireFillStartKey(t, database, 1, "no key")
	}

	attempts := 0
	if err := fill(func(attempt int) {
		if attempts = attempt; attempt == 2 {
			changeRow(t, database, `update key_fill_control set paused = true`)
		}
	}); !errors.Is(err, ErrKeyFillPaused) || attempts != 2 {
		t.Fatalf("a fill paused at its first look for older transactions answers %v after %d attempts, want %v after 2", err, attempts, ErrKeyFillPaused)
	}
	requireOnlyMarked("after the pause")

	changeRow(t, database, `update key_fill_control set paused = false`)
	if err := fill(func(attempt int) {
		if attempt == 2 {
			requireOnlyMarked("after it looked again")
			if err := request.Commit(ctx); err != nil {
				t.Error(err)
			}
		}
	}); err != nil {
		t.Fatalf("the resumed fill: %v", err)
	}
	requireFillStartKey(t, database, 1, "ALPHA")
}
