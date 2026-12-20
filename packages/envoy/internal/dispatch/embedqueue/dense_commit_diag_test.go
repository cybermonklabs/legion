package embedqueue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The sampler uses its own connection so it cannot keep a write transaction open or change its
// lock_timeout. The server's error context survives a refusal whose holder ends between samples.
func diagnoseDenseCommits(t *testing.T, database *store.Store) (*store.Store, func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	config := database.Pool.Config().ConnConfig.Copy()
	config.RuntimeParams["application_name"] = "dense-lock-sampler"
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	d := &denseLockDiag{done: make(chan struct{})}
	ready := make(chan struct{})
	var once sync.Once
	finish := func() {
		once.Do(func() {
			cancel()
			<-d.done
			_ = conn.Close(context.Background())
			d.dump(t, database)
		})
	}
	t.Cleanup(finish)
	go d.sample(ctx, conn, ready)
	testwait.Receive(t, "the dense commit diagnostic's first lock sample", ready)
	d.mu.Lock()
	failure := d.failure
	d.mu.Unlock()
	if failure != "" {
		t.Fatalf("the dense commit diagnostic's first lock sample: %s", failure)
	}
	return storetest.TracedStore(t, database, d), finish
}

type denseLockDiag struct {
	mu         sync.Mutex
	done       chan struct{}
	boundaries []denseDiagBoundary
	samples    []denseDiagSample
	failure    string
}

type denseDiagBoundary struct {
	At     time.Time
	PID    uint32
	Phase  string
	SQL    string
	IDs    []string
	Error  string
	Server *pgconn.PgError
}

type denseDiagSample struct {
	Started time.Time
	Ended   time.Time
	Flagged bool
	State   json.RawMessage
}

type denseDiagStatement struct {
	sql string
	ids []string
}

type denseDiagStatementKey struct{}

// Each sample is its own transaction, so pg_stat_activity is read afresh. The chain includes every
// backend of this database, the recursive blockers of each, and every lock those backends hold:
// a transaction-ID or shared-object lock has no database oid, and a prepared holder has no pid.
const denseDiagLocks = `
	with recursive activity as materialized (
		select * from pg_stat_activity
	), locks as materialized (
		select * from pg_locks
	), chain(pid) as (
		select pid from activity where datname = current_database() and pid <> pg_backend_pid()
		union
		select blocker from chain c cross join lateral unnest(pg_blocking_pids(c.pid)) blocker
	), selected_locks as (
		select l.*, n.nspname as schema, r.relname as relation_name, p.relname as toast_parent
		from locks l
		left join pg_class r on r.oid = l.relation
			and l.database = (select oid from pg_database where datname = current_database())
		left join pg_namespace n on n.oid = r.relnamespace
		left join pg_class p on p.reltoastrelid = r.oid
		where l.pid in (select pid from chain)
		   or (l.pid is null and (l.database is null or l.database = 0
		       or l.database = (select oid from pg_database where datname = current_database())))
	), selected_activity as (
		select * from activity where pid in (select pid from chain)
	)
	select (exists (select from selected_locks where not granted)
	        or exists (select from selected_activity where backend_type <> 'client backend')
	        or exists (select from selected_locks where pid is null)),
	       jsonb_build_object(
		'at', clock_timestamp(),
		'activity', coalesce((select jsonb_agg(jsonb_build_object(
			'pid', a.pid, 'backend_type', a.backend_type, 'application_name', a.application_name,
			'database', a.datname, 'state', a.state, 'xact_start', a.xact_start,
			'query_start', a.query_start, 'query', a.query, 'backend_xid', a.backend_xid,
			'wait_event_type', a.wait_event_type, 'wait_event', a.wait_event,
			'blockers', pg_blocking_pids(a.pid)) order by a.pid)
			from selected_activity a), '[]'::jsonb),
		'locks', coalesce((select jsonb_agg(to_jsonb(l) order by l.pid, l.locktype, l.relation, l.mode)
			from selected_locks l), '[]'::jsonb))::text`

func (d *denseLockDiag) sample(ctx context.Context, conn *pgx.Conn, ready chan<- struct{}) {
	defer close(d.done)
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		started := time.Now()
		var state string
		var flagged bool
		err := conn.QueryRow(ctx, denseDiagLocks).Scan(&flagged, &state)
		ended := time.Now()
		d.mu.Lock()
		if err != nil && ctx.Err() == nil {
			d.failure = err.Error()
		}
		if err == nil {
			d.samples = append(d.samples, denseDiagSample{Started: started, Ended: ended, Flagged: flagged, State: json.RawMessage(state)})
		}
		d.mu.Unlock()
		if ready != nil {
			close(ready)
			ready = nil
		}
		if err != nil {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (d *denseLockDiag) boundary(conn *pgx.Conn, phase string, statement denseDiagStatement, err error) {
	event := denseDiagBoundary{At: time.Now(), PID: conn.PgConn().PID(), Phase: phase, SQL: statement.sql, IDs: statement.ids}
	if statement.sql == commitStatement {
		event.SQL = "commitStatement"
	}
	if err != nil {
		event.Error = err.Error()
		var server *pgconn.PgError
		if errors.As(err, &server) {
			held := *server
			event.Server = &held
		}
	}
	d.mu.Lock()
	d.boundaries = append(d.boundaries, event)
	d.mu.Unlock()
}

func (d *denseLockDiag) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	statement := denseDiagStatement{sql: data.SQL}
	d.boundary(conn, "query-start", statement, nil)
	return context.WithValue(ctx, denseDiagStatementKey{}, statement)
}

func (d *denseLockDiag) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	statement, _ := ctx.Value(denseDiagStatementKey{}).(denseDiagStatement)
	d.boundary(conn, "query-end", statement, data.Err)
}

func (d *denseLockDiag) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	var statement denseDiagStatement
	if data.Batch != nil {
		for _, query := range data.Batch.QueuedQueries {
			statement.sql = query.SQL
			if query.SQL == commitStatement && len(query.Arguments) > 1 {
				if ids, ok := query.Arguments[1].([]string); ok {
					statement.ids = append([]string(nil), ids...)
				}
			}
			d.boundary(conn, "batch-start", statement, nil)
		}
	}
	return context.WithValue(ctx, denseDiagStatementKey{}, statement)
}

func (d *denseLockDiag) TraceBatchQuery(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	statement, _ := ctx.Value(denseDiagStatementKey{}).(denseDiagStatement)
	statement.sql = data.SQL
	d.boundary(conn, "batch-query", statement, data.Err)
}

func (d *denseLockDiag) TraceBatchEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchEndData) {
	statement, _ := ctx.Value(denseDiagStatementKey{}).(denseDiagStatement)
	d.boundary(conn, "batch-end", statement, data.Err)
}

func (d *denseLockDiag) dump(t *testing.T, database *store.Store) {
	t.Helper()
	t.Logf("dense-diag commitStatement: %s", commitStatement)
	d.mu.Lock()
	defer d.mu.Unlock()
	t.Logf("dense-diag sampler: samples=%d failure=%q", len(d.samples), d.failure)
	if d.failure != "" {
		t.Errorf("the dense commit diagnostic stopped sampling: %s", d.failure)
	}
	for _, boundary := range d.boundaries {
		encoded, err := json.Marshal(boundary)
		if err != nil {
			t.Error(err)
			continue
		}
		t.Logf("dense-diag boundary: %s", encoded)
	}
	var refusals []time.Time
	for _, boundary := range d.boundaries {
		if boundary.Server != nil && boundary.Server.Code == "55P03" {
			refusals = append(refusals, boundary.At)
		}
	}
	printed := 0
	for _, sample := range d.samples {
		near := false
		for _, refused := range refusals {
			if sample.Ended.After(refused.Add(-250*time.Millisecond)) && sample.Started.Before(refused.Add(250*time.Millisecond)) {
				near = true
				break
			}
		}
		if !sample.Flagged && !near {
			continue
		}
		encoded, err := json.Marshal(sample)
		if err != nil {
			t.Error(err)
			continue
		}
		t.Logf("dense-diag sample: %s", encoded)
		printed++
	}
	t.Logf("dense-diag printed %d of %d samples: those with a waiting lock, another backend, a prepared holder, or within 250 ms of a refusal", printed, len(d.samples))
	for i := 1; i < len(d.samples); i++ {
		if gap := d.samples[i].Started.Sub(d.samples[i-1].Ended); gap > 10*time.Millisecond {
			t.Logf("dense-diag sample gap: %s from %s to %s", gap, d.samples[i-1].Ended.Format(time.RFC3339Nano), d.samples[i].Started.Format(time.RFC3339Nano))
		}
	}
	rows, err := database.Pool.Query(testwait.Context(t), `
		select c.oid::regclass::text, coalesce(p.oid::regclass::text, ''),
		       coalesce(c.reloptions::text, '{}'), to_jsonb(s)::text
		from pg_class c
		left join pg_class p on p.reltoastrelid = c.oid
		join pg_stat_all_tables s on s.relid = c.oid
		where c.relname = any($1::text[]) or p.relname = any($1::text[])
		order by c.oid::regclass::text`, []string{"embeddings", "embeddings_claims", "issues", "search_coverage_issues", "search_coverage_deltas", "meaning_vectors_owner_repairs"})
	if err != nil {
		t.Logf("dense-diag table stats: %v", err)
		return
	}
	defer rows.Close()
	for rows.Next() {
		var relation, parent, options, stats string
		if err := rows.Scan(&relation, &parent, &options, &stats); err != nil {
			t.Logf("dense-diag table stats: %v", err)
			return
		}
		t.Logf("dense-diag table stats: relation=%s toast_parent=%s options=%s stats=%s", relation, parent, options, stats)
	}
	if err := rows.Err(); err != nil {
		t.Logf("dense-diag table stats: %v", err)
	}
	var refused []string
	for _, boundary := range d.boundaries {
		if boundary.Server != nil && boundary.Server.Code == "55P03" {
			refused = append(refused, fmt.Sprintf("pid=%d phase=%s rows=%s Where=%q Detail=%q", boundary.PID, boundary.Phase, strings.Join(boundary.IDs, ","), boundary.Server.Where, boundary.Server.Detail))
		}
	}
	t.Logf("dense-diag refused: %v", refused)
}
