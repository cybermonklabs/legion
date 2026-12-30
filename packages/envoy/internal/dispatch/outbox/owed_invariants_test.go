package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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

func TestPlanMemoizationReadsEachSourceOnce(t *testing.T) {
	t.Parallel()
	var batches [][]string
	read := memoizedPlanDependents(func(_ context.Context, _ store.Queryer, sources []string) (map[string][]string, error) {
		batches = append(batches, sources)
		return map[string][]string{"source": {"dependent"}}, nil
	})
	want := map[string][]string{"source": {"dependent"}, "empty": nil}
	for _, sources := range [][]string{{"source", "source", "empty"}, {"source", "empty"}} {
		if found, err := read(t.Context(), nil, sources); err != nil || !reflect.DeepEqual(found, want) {
			t.Fatalf("the dependents of %v are %v, %v, want %v", sources, found, err, want)
		}
	}
	if !reflect.DeepEqual(batches, [][]string{{"source", "empty"}}) {
		t.Fatalf("the sources were read in the batches %v, want each once in one batch", batches)
	}
}

func TestPlanMemoizationAnswersAFailedReadWithItsErrorAlone(t *testing.T) {
	t.Parallel()
	refused := errors.New("refused")
	read := memoizedPlanDependents(func(context.Context, store.Queryer, []string) (map[string][]string, error) {
		return nil, refused
	})
	if found, err := read(t.Context(), nil, []string{"source"}); !errors.Is(err, refused) || found != nil {
		t.Fatalf("a failed read answered %v, %v, want its error alone", found, err)
	}
}

func TestCountPagesReadOneSnapshotAndCountPendingRowsOnce(t *testing.T) {
	t.Parallel()
	const events = 2*owedReadPage + 1
	base := storetest.Open(t)
	seedCountPages(t, base, events)
	oweDelivery(t, base, nil, "pending", time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC))
	if _, err := base.Pool.Exec(t.Context(), `insert into outbox_role_copy_expiries
		(event_id, role, keep_attempt, copy_sequence, dedupe_key, kept_at, dropped_at, received_at)
		select min(id), 'reviewer', 1, 1, 'key', now(), now(), now() from events`); err != nil {
		t.Fatal(err)
	}
	gate := storetest.NewStatementGate()
	gate.Arm(func(data pgx.TraceQueryStartData) bool { return strings.HasPrefix(data.SQL, "fetch forward ") },
		func(context.Context, *pgx.Conn) {
			for _, query := range []string{
				"update events set published_at = now() where seq % 2 = 0",
				"update issues set route = null where key = 'T-1'",
				"update delivery_intents set state = 'sent'",
				"update outbox_role_copy_expiries set settled_at = now(), outcome = 'skipped'",
			} {
				if _, err := base.Pool.Exec(t.Context(), query); err != nil {
					t.Errorf("write beside the first page: %v", err)
				}
			}
		})
	database := storetest.Reopened(t, base, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
		config.ConnConfig.Tracer = gate
	})
	requireUnsent(t, Deps{Store: database}, "in the snapshot before the writes",
		map[string]int64{sendOwnerTopic: events, sendSession: events, sendIntent: 1, sendRoleKept: 1})
	requireUnsent(t, Deps{Store: database}, "in a snapshot after the writes", map[string]int64{sendOwnerTopic: owedReadPage + 1})
}

func TestACountThatFailsAtItsLastReadServesNothing(t *testing.T) {
	t.Parallel()
	base := storetest.Open(t)
	seedCountPages(t, base, 3)
	database := storetest.SingleConnection(t, base)
	if _, err := base.Pool.Exec(t.Context(), `alter table outbox_role_copy_expiries rename to unreachable_role_copy_expiries`); err != nil {
		t.Fatal(err)
	}
	var kinds map[string]unsentKind
	err := readOwed(t.Context(), Deps{Store: database}, ampleBudget, func(ctx context.Context, reader *owedReader) error {
		var err error
		kinds, err = reader.kinds(ctx)
		return err
	})
	var sqlErr *pgconn.PgError
	if !errors.As(err, &sqlErr) || sqlErr.Code != "42P01" || !strings.Contains(err.Error(), "count the pending deliveries and expired role copies") || kinds != nil {
		t.Fatalf("the failed last read lost its cause or returned kinds: %v, %v", err, kinds)
	}
	if held := database.Pool.Stat().AcquiredConns(); held != 0 {
		t.Fatalf("the failed read kept %d connections", held)
	}
	read, registry := servedBacklog(ampleBudget)
	read.readAt(t.Context(), Deps{Store: database}, read.clock.Now())
	requireBacklogSample(t, registry, "after the last read failed", false, 1)
}

func TestCountPagesKeepTheOldestAgeAndLeaveOutPendingEvents(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedCountPages(t, database, 2*owedReadPage+1)
	oldest := time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC)
	for _, query := range []string{
		`update events set payload = '{"pending":true}' where seq in (1, 1000, 1001, 2001)`,
		`update events set created_at = '2026-11-30 00:00:00+00' where seq = 1500`,
	} {
		if _, err := database.Pool.Exec(t.Context(), query); err != nil {
			t.Fatal(err)
		}
	}
	got := unsentKinds(t, Deps{Store: database})
	for _, kind := range []string{sendOwnerTopic, sendSession} {
		if one := got[kind]; one.count != 2*owedReadPage-3 || !one.since.Equal(oldest) {
			t.Fatalf("%s counts %d events since %s, want %d since %s, on the second page", kind, one.count, one.since, 2*owedReadPage-3, oldest)
		}
	}
	if len(got) != 2 {
		t.Fatalf("the count names %v, want the owner's topic and the session alone", got)
	}
}

func TestTheCountCursorAvoidsPublishedHistoryScans(t *testing.T) {
	t.Parallel()
	base := storetest.Open(t)
	seedIssue(t, base, "T-1", new("session:s1"))
	for _, query := range []string{
		`insert into events (issue_key, seq, type, actor, payload, notify, published_at, created_at)
		 select 'T-1', n, 'message.created', '{"kind":"user","id":"alice"}',
		        case when n = 20002 then '{"pending":true}'::jsonb else '{"body":"count"}'::jsonb end,
		        true, case when n between 2 and 20001 then now() end,
		        timestamptz '2026-12-01 00:00:00+00' + n * interval '1 millisecond'
		 from generate_series(1, 21002) n`,
		`update issues set last_seq = 21002 where key = 'T-1'`,
		`analyze events`,
	} {
		if _, err := base.Pool.Exec(t.Context(), query); err != nil {
			t.Fatal(err)
		}
	}
	trace := &statementTracer{}
	database := tracedStore(t, base, trace)
	if err := readOwed(t.Context(), Deps{Store: database}, ampleBudget, func(ctx context.Context, reader *owedReader) error {
		reader.counting = true
		if err := reader.open(ctx); err != nil {
			return err
		}
		if _, err := reader.tx.Exec(ctx, "close "+owedCursor); err != nil {
			return err
		}
		cursors := trace.matching("declare " + owedCursor)
		if len(cursors) != 1 {
			t.Fatalf("the count declared %d cursors, want one", len(cursors))
		}
		requireCountHistoryPlan(t, reader.tx, cursors[0])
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
