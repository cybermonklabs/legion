//go:build testhooks

// Package holdmeasure times how long one background step holds its owner locks, and what the step does in that time.
package holdmeasure

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// Statement is one exchange with PostgreSQL: a statement, or a batch of Queued statements.
type Statement struct {
	Conn       *pgx.Conn
	SQL        string
	Queued     int
	Start, End time.Time
}

// Tracer records the exchanges of each connection of a pool.
type Tracer struct {
	mu         sync.Mutex
	statements []*Statement
}

type openKey struct{}

func (r *Tracer) open(ctx context.Context, conn *pgx.Conn, sql string, queued int) context.Context {
	statement := &Statement{Conn: conn, SQL: sql, Queued: queued, Start: time.Now()}
	r.mu.Lock()
	r.statements = append(r.statements, statement)
	r.mu.Unlock()
	return context.WithValue(ctx, openKey{}, statement)
}

func (r *Tracer) end(ctx context.Context) {
	if statement, ok := ctx.Value(openKey{}).(*Statement); ok {
		at := time.Now()
		r.mu.Lock()
		if statement.End.IsZero() {
			statement.End = at
		}
		r.mu.Unlock()
	}
}

func (r *Tracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return r.open(ctx, conn, data.SQL, 1)
}

func (r *Tracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) { r.end(ctx) }

func (r *Tracer) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	queued := make([]string, 0, len(data.Batch.QueuedQueries))
	for _, query := range data.Batch.QueuedQueries {
		queued = append(queued, query.SQL)
	}
	return r.open(ctx, conn, strings.Join(queued, " ;; "), len(queued))
}

func (r *Tracer) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (r *Tracer) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchEndData) { r.end(ctx) }

// Reset forgets what the tracer recorded.
func (r *Tracer) Reset() {
	r.mu.Lock()
	r.statements = nil
	r.mu.Unlock()
}

// Hold is one transaction from its first owner lock to the end of its commit or rollback.
type Hold struct {
	Asked, Granted, Ended time.Time
	Committed             bool
	Statements            []*Statement
}

// Held is the time from the grant of the lock to the end of the transaction.
func (h Hold) Held() time.Duration { return h.Ended.Sub(h.Granted) }

// Trips and Queued count the exchanges after the lock and the statements in them.
func (h Hold) Trips() int { return len(h.Statements) }

func (h Hold) Queued() int {
	total := 0
	for _, statement := range h.Statements {
		total += statement.Queued
	}
	return total
}

// Holds are the transactions that took an owner lock, in the order of their grants.
func (r *Tracer) Holds() []Hold {
	r.mu.Lock()
	defer r.mu.Unlock()
	var holds []*Hold
	open := map[*pgx.Conn]*Hold{}
	for _, statement := range r.statements {
		hold := open[statement.Conn]
		if hold == nil {
			if strings.Contains(statement.SQL, "owner_lock(") {
				hold = &Hold{Asked: statement.Start, Granted: statement.End}
				open[statement.Conn] = hold
				holds = append(holds, hold)
			}
			continue
		}
		hold.Statements = append(hold.Statements, statement)
		word := strings.ToLower(strings.TrimSpace(statement.SQL))
		if word == "commit" || word == "rollback" {
			hold.Ended, hold.Committed = statement.End, word == "commit"
			delete(open, statement.Conn)
		}
	}
	ended := make([]Hold, 0, len(holds))
	for _, hold := range holds {
		if !hold.Ended.IsZero() {
			ended = append(ended, *hold)
		}
	}
	return ended
}

// Starter names the section that begins at a statement holding Contains, or that is what follows its "=".
type Starter struct{ Name, Contains string }

// Section is a stretch of a hold. SQL is the time of its exchanges, Go the time between them, and
// After the time from its last exchange to the next section's first.
type Section struct {
	Name           string
	Trips, Queued  int
	SQL, Go, After time.Duration
}

func (h Hold) Sections(starters []Starter) []Section {
	sections := []Section{{Name: "lock"}}
	last := h.Granted
	for _, statement := range h.Statements {
		name := ""
		for _, starter := range starters {
			if exact, whole := strings.CutPrefix(starter.Contains, "="); whole && statement.SQL == exact || !whole && strings.Contains(statement.SQL, starter.Contains) {
				name = starter.Name
				break
			}
		}
		current := &sections[len(sections)-1]
		gap := statement.Start.Sub(last)
		if name != "" && name != current.Name {
			current.After += gap
			sections = append(sections, Section{Name: name})
			current = &sections[len(sections)-1]
		} else {
			current.Go += gap
		}
		current.Trips++
		current.Queued += statement.Queued
		current.SQL += statement.End.Sub(statement.Start)
		last = statement.End
	}
	return sections
}

func Millis(d time.Duration) string { return fmt.Sprintf("%.1f", float64(d.Microseconds())/1000) }

// Report logs the hold and its sections, each line with the marker MEASURE.
func (h Hold) Report(t testing.TB, label string, starters []Starter) {
	t.Helper()
	t.Logf("MEASURE hold | %s | ms %s | trips %d | statements %d | committed %t | waited ms %s", label, Millis(h.Held()), h.Trips(), h.Queued(), h.Committed, Millis(h.Granted.Sub(h.Asked)))
	for _, section := range h.Sections(starters) {
		if section.Trips > 1 || section.SQL+section.Go+section.After >= time.Millisecond {
			t.Logf("MEASURE section | %s | %s | trips %d | sql ms %s | go ms %s | then go ms %s", label, section.Name, section.Trips, Millis(section.SQL), Millis(section.Go), Millis(section.After))
		}
	}
}

// List logs the first statements that differ, each with its count, its first place and its time.
func (h Hold) List(t testing.TB, label string, most int) {
	t.Helper()
	type group struct {
		first, count int
		total, most  time.Duration
	}
	groups, order := map[string]*group{}, []string{}
	for index, statement := range h.Statements {
		words := strings.Join(strings.Fields(statement.SQL), " ")
		words = words[:min(130, len(words))]
		if groups[words] == nil {
			groups[words] = &group{first: index}
			order = append(order, words)
		}
		took := statement.End.Sub(statement.Start)
		groups[words].count++
		groups[words].total += took
		groups[words].most = max(groups[words].most, took)
	}
	for _, words := range order[:min(most, len(order))] {
		of := groups[words]
		t.Logf("MEASURE statement | %s | first at %d | times %d | ms %s | longest ms %s | %s", label, of.first, of.count, Millis(of.total), Millis(of.most), words)
	}
}

// Seed runs sql with no trigger but the ones that are always on and no foreign key checked, without a limit.
func Seed(t testing.TB, pool *store.Pool, sql string, args ...any) int64 {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the seed: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, setting := range []string{`set local session_replication_role = replica`, `set local statement_timeout = 0`} {
		if _, err := tx.Exec(ctx, setting); err != nil {
			t.Fatalf("%s: %v", setting, err)
		}
	}
	tag, err := tx.Exec(ctx, sql, args...)
	if err != nil {
		t.Fatalf("seed: %v\n%s", err, sql)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the seed: %v", err)
	}
	return tag.RowsAffected()
}

// Copy inserts a copy of each row of table that where names, once for each row of series. row is the
// copy's jsonb, written over src, the source row's.
func Copy(t testing.TB, pool *store.Pool, table, where, series, row string, args ...any) int64 {
	t.Helper()
	var columns, read string
	if err := pool.QueryRow(context.Background(), `
		select string_agg(quote_ident(column_name), ', ' order by ordinal_position),
		       string_agg('r.' || quote_ident(column_name), ', ' order by ordinal_position)
		from information_schema.columns
		where table_schema = 'public' and table_name = $1 and is_generated = 'NEVER' and is_identity = 'NO'
			and coalesce(column_default, '') not like 'nextval%'`, table).Scan(&columns, &read); err != nil {
		t.Fatalf("read the columns of %s: %v", table, err)
	}
	copied := Seed(t, pool, fmt.Sprintf(`
		insert into public.%[1]s (%[2]s)
		select %[3]s from (select to_jsonb(held) as src from public.%[1]s held where %[4]s) source
		cross join (%[5]s) series
		cross join lateral jsonb_populate_record(null::public.%[1]s, %[6]s) r`, table, columns, read, where, series, row), args...)
	if copied == 0 {
		t.Fatalf("the seed copied no row of %s where %s", table, where)
	}
	return copied
}

// Settle vacuums and analyzes the database after a seed.
func Settle(t testing.TB, pool *store.Pool) {
	t.Helper()
	if err := testdb.ExecSetupMaintenance(context.Background(), pool, `vacuum (analyze)`); err != nil {
		t.Fatalf("vacuum after the seed: %v", err)
	}
}
