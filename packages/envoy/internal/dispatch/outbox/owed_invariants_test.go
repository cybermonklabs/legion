package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestCountValidationFallsBackToTheOriginalPayloadInItsSnapshot(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	for index, body := range []string{"original detail", ""} {
		if _, err := database.Pool.Exec(t.Context(), `insert into events (issue_key, seq, type, actor, payload, notify)
			values ('T-1', $1, '', '{"kind":"user","id":"alice"}', jsonb_build_object('body', $2::text), false)`, index+1, body); err != nil {
			t.Fatal(err)
		}
	}
	if err := readOwed(t.Context(), Deps{Store: database}, ampleBudget, func(ctx context.Context, reader *owedReader) error {
		reader.counting = true
		if err := reader.open(ctx); err != nil {
			return err
		}
		rows, err := reader.fetch(ctx, owedReadPage)
		if err != nil {
			return err
		}
		if len(rows) != 2 {
			t.Fatalf("count fallback read %d events, want two", len(rows))
		}
		for _, row := range rows {
			row.event.IssueKey = new("")
			if _, err := countEnvelope(row.event, row.slug, row.record); !errors.Is(err, errCountFullPayload) {
				t.Fatalf("blank summary did not require the original payload: %v", err)
			}
		}
		if _, err := database.Pool.Exec(t.Context(), `update events set payload = '{"body":"later detail"}'`); err != nil {
			t.Fatal(err)
		}
		if err := reader.restoreCountPayloads(ctx, rows); err != nil {
			return err
		}
		for index, row := range rows {
			if !row.fullCountPayload || payloadString(row.event.Payload, "body") != []string{"original detail", ""}[index] {
				t.Fatalf("fallback did not restore event %d's own payload", row.event.ID)
			}
			full, fullErr := envelope(row.event, row.slug, row.record)
			if fullErr != nil {
				t.Fatal(fullErr)
			}
			if validationErr := full.Validate(); validationErr == nil {
				t.Fatalf("full fallback accepted the blank event type at row %d", index)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestPlanMemoizationSharesBatchesAndWaitsForCancellation(t *testing.T) {
	t.Parallel()
	var calls atomic.Int64
	entered := make(chan struct{})
	release := make(chan struct{})
	read := memoizedPlanDependents(func(ctx context.Context, _ store.Queryer, sources []string) (map[string][]string, error) {
		if calls.Add(1) == 1 {
			close(entered)
		}
		select {
		case <-release:
			return map[string][]string{"source": {"dependent"}}, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})
	var workers sync.WaitGroup
	var first map[string][]string
	var firstErr error
	workers.Go(func() { first, firstErr = read(t.Context(), nil, []string{"source", "source", "empty"}) })
	testwait.Receive(t, "the first source batch", entered)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if found, err := read(ctx, nil, []string{"source"}); !errors.Is(err, context.Canceled) || found != nil {
		t.Fatalf("waiting reader ignored cancellation: %v, %v", found, err)
	}
	close(release)
	workers.Wait()
	second, err := read(t.Context(), nil, []string{"source", "empty"})
	if firstErr != nil || err != nil || calls.Load() != 1 || !reflect.DeepEqual(first, second) ||
		!reflect.DeepEqual(second["source"], []string{"dependent"}) || len(second["empty"]) != 0 {
		t.Fatalf("shared source result first=%v,%v second=%v,%v calls=%d", first, firstErr, second, err, calls.Load())
	}
}

func TestParallelCountSQLFailureReturnsNoSampleAndAllConnections(t *testing.T) {
	t.Parallel()
	base := storetest.Open(t)
	seedCountPages(t, base, 4001)
	trace := &countSnapshotTrace{}
	allImports := make(chan struct{})
	var imports atomic.Int64
	trace.onImport = func(context.Context) {
		if imports.Add(1) == 3 {
			close(allImports)
		}
	}
	trace.onFetch = func(ctx context.Context) {
		select {
		case <-allImports:
		case <-ctx.Done():
		}
	}
	database := countPool(t, base, 4, trace)
	if _, err := base.Pool.Exec(t.Context(), `alter table delivery_intents rename to unreachable_delivery_intents`); err != nil {
		t.Fatal(err)
	}
	var kinds map[string]unsentKind
	err := readOwed(t.Context(), countDeps(t, database), ampleBudget, func(ctx context.Context, reader *owedReader) error {
		var err error
		kinds, err = reader.kinds(ctx)
		return err
	})
	var sqlErr *pgconn.PgError
	if !errors.As(err, &sqlErr) || sqlErr.Code != "42P01" || kinds != nil {
		t.Fatalf("required SQL failure lost its cause or returned kinds: %v, %v", err, kinds)
	}
	requireCountImports(t, trace, 3)
	if held := trace.held.Load(); held != 0 {
		t.Fatalf("required lookup failure returned with %d unreleased connections", held)
	}
	read, registry := servedBacklog(ampleBudget)
	read.readAt(t.Context(), countDeps(t, database), time.Now())
	requireBacklogSample(t, registry, "after a required lookup relation disappeared", false, 1)
}

func TestCountRangeBoundariesPreserveEveryAgeWithPendingHoles(t *testing.T) {
	t.Parallel()
	base := storetest.Open(t)
	seedCountPages(t, base, 4001)
	if _, err := base.Pool.Exec(t.Context(), `update events set payload = '{"pending":true}' where seq in (1,1001,2001,3001)`); err != nil {
		t.Fatal(err)
	}
	trace := &countSnapshotTrace{}
	database := countPool(t, base, 4, trace)
	got := unsentKinds(t, countDeps(t, database))
	oldest := time.Date(2026, 12, 1, 0, 0, 0, int(2*time.Millisecond), time.UTC)
	want := map[string]unsentKind{sendOwnerTopic: {count: 3997, since: oldest}, sendSession: {count: 3997, since: oldest}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("range boundaries with pending holes returned %v, want %v", got, want)
	}
	requireCountImports(t, trace, 3)
}

func TestCountRangeAndCursorAvoidPublishedHistoryScans(t *testing.T) {
	t.Parallel()
	base := storetest.Open(t)
	seedIssue(t, base, "T-1", new("session:s1"))
	for _, query := range []string{
		`insert into events (issue_key, seq, type, actor, payload, notify, published_at, created_at)
		 select 'T-1', n, 'message.created', '{"kind":"user","id":"alice"}',
		        case when n = 20002 then '{"pending":true}'::jsonb else '{"body":"count"}'::jsonb end,
		        true, case when n between 2 and 20001 then now() end,
		        timestamptz '2026-12-01 00:00:00+00' + n * interval '1 millisecond'
		 from generate_series(1, 24002) n`,
		`update issues set last_seq = 24002 where key = 'T-1'`,
		`analyze events`,
	} {
		if _, err := base.Pool.Exec(t.Context(), query); err != nil {
			t.Fatal(err)
		}
	}
	trace := &statementTracer{}
	database := tracedStore(t, base, trace)
	if err := readOwed(t.Context(), countDeps(t, database), ampleBudget, func(ctx context.Context, reader *owedReader) error {
		ranges, err := reader.countRanges(ctx)
		if err != nil {
			return err
		}
		var count int64
		for _, bounds := range ranges {
			count += bounds.count
		}
		if len(ranges) != 4 || count != 4001 {
			t.Fatalf("range boundaries include published or pending rows: ranges=%v count=%d", ranges, count)
		}
		reader.counting, reader.bounded = true, true
		for _, bounds := range ranges {
			reader.first, reader.last = bounds.first, bounds.last
			if err := reader.open(ctx); err != nil {
				return err
			}
			if _, err := reader.tx.Exec(ctx, "close "+owedCursor); err != nil {
				return err
			}
		}
		rangeStatements, cursorStatements := trace.matching("ntile(4)"), trace.matching("declare "+owedCursor)
		if len(rangeStatements) != 1 || len(cursorStatements) != 4 {
			t.Fatalf("expected actual range and all four cursor statements, found %d and %d", len(rangeStatements), len(cursorStatements))
		}
		for _, statement := range append(rangeStatements, cursorStatements...) {
			requireCountHistoryPlan(t, reader.tx, statement)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func requireCountHistoryPlan(t testing.TB, tx pgx.Tx, statement tracedStatement) {
	t.Helper()
	var raw []byte
	if err := tx.QueryRow(t.Context(), "explain (analyze, buffers, format json) "+statement.sql, statement.args...).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var plans []struct {
		Plan planNode `json:"Plan"`
	}
	if err := json.Unmarshal(raw, &plans); err != nil || len(plans) != 1 {
		t.Fatalf("decode count plan: %v: %s", err, raw)
	}
	var scans int
	plans[0].Plan.walk(func(node planNode) {
		if node.Relation != "events" {
			return
		}
		scans++
		if strings.Contains(node.NodeType, "Seq Scan") || node.RemovedByFilter != 0 || node.RemovedByRecheck != 0 {
			t.Errorf("count walked published history with %s (%s), removed %.0f/%.0f rows:\n%s",
				node.NodeType, node.Index, node.RemovedByFilter, node.RemovedByRecheck, raw)
		}
	})
	if scans == 0 {
		t.Fatalf("count plan read no events: %s", raw)
	}
	t.Logf("count plan for %s:\n%s", statement.sql, raw)
}
