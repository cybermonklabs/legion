package upkeep_test

import (
	"context"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
)

type zzTimes struct {
	started time.Time
	sql     string
	took    map[string]time.Duration
	last    time.Time
}

func (z *zzTimes) add(sql string, d time.Duration) {
	key := strings.Join(strings.Fields(sql), " ")
	key = key[:min(len(key), 90)]
	z.took[key] = max(z.took[key], d)
}

func (z *zzTimes) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	z.started, z.sql = time.Now(), d.SQL
	return ctx
}
func (z *zzTimes) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {
	z.add(z.sql, time.Since(z.started))
}
func (z *zzTimes) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	z.last = time.Now()
	return ctx
}
func (z *zzTimes) TraceBatchQuery(_ context.Context, _ *pgx.Conn, d pgx.TraceBatchQueryData) {
	z.add("batch: "+d.SQL, time.Since(z.last))
	z.last = time.Now()
}
func (z *zzTimes) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func TestZZMeasureLargeTexts(t *testing.T) {
	for _, tc := range []struct {
		name             string
		issues, rewrites int
	}{{"300 issues, one text each", 300, 1}, {"500 issues, one text each", 500, 1}, {"one issue, 200 waiting texts", 1, 200}} {
		t.Run(tc.name, func(t *testing.T) { zzMeasure(t, tc.name, tc.issues, tc.rewrites) })
	}
}

func zzMeasure(t *testing.T, name string, issues, rewrites int) {
	f := openFixture(t, true)
	f.api(t)
	config := f.Pool.Config()
	times := &zzTimes{took: map[string]time.Duration{}}
	config.ConnConfig.Tracer = times
	leases, _ := oneConnection(t, config)
	w := upkeep.NewTestWorker(leases, holdUpkeep(t, f))
	must(t, w.Activate(t.Context()))
	for range issues {
		f.create(t, "A large spec", "Small.")
	}
	drain(t, w, f)
	for n := range rewrites {
		exec(t, f.Pool, `update artifact_versions v set markdown = body.text from (
			select a.id, (select string_agg(md5(a.id::text || n || $1), '') from generate_series(1, 28125) n) as text from artifacts a where a.is_primary
		) body where v.artifact_id = body.id`, fmt.Sprint(n))
	}
	clear(times.took)
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	var peak atomic.Uint64
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		var m runtime.MemStats
		for {
			runtime.ReadMemStats(&m)
			if m.HeapAlloc > peak.Load() {
				peak.Store(m.HeapAlloc)
			}
			select {
			case <-stop:
				return
			case <-time.After(5 * time.Millisecond):
			}
		}
	}()
	marks := number(t, f, `select count(*) from search_upkeep_marks where source = 'issue_text'`)
	started, batches := time.Now(), 0
	for {
		more, err := w.Batch(t.Context())
		must(t, err)
		batches++
		if !more {
			break
		}
	}
	took := time.Since(started)
	close(stop)
	<-done
	runtime.ReadMemStats(&after)
	t.Errorf("MEASURED %s: marks=%d batches=%d took=%s heap before=%d MiB peak=%d MiB allocated=%d MiB",
		name, marks, batches, took.Round(time.Millisecond), before.HeapAlloc>>20, peak.Load()>>20, (after.TotalAlloc-before.TotalAlloc)>>20)
	type one struct {
		sql string
		d   time.Duration
	}
	var all []one
	for sql, d := range times.took {
		all = append(all, one{sql, d})
	}
	slices.SortFunc(all, func(a, b one) int { return int(b.d - a.d) })
	for _, s := range all[:min(5, len(all))] {
		t.Errorf("STATEMENT %s: %s %s", name, s.d.Round(time.Millisecond), s.sql)
	}
	t.Errorf("LIMIT test pool %s, worker pool %s; queued %d rows, %s bytes, wrong hashes %d",
		textAt(t, f, `select current_setting('statement_timeout')`), zzLeaseLimit(t, f),
		number(t, f, `select count(*) from embedding_queue where kind = 'issue'`),
		textAt(t, f, `select sum(octet_length(text_snapshot))::text from embedding_queue where kind = 'issue'`),
		number(t, f, `select count(*) from embedding_queue where kind = 'issue' and content_hash <> encode(sha256(convert_to(text_snapshot, 'UTF8')), 'hex')`))
}

func zzLeaseLimit(t *testing.T, f *fixture) string {
	callers, err := f.Pool.Leases()
	must(t, err)
	leases, err := callers.ForAll(upkeep.LeaseCallers()...)
	must(t, err)
	var limit string
	must(t, leases.QueryRow(t.Context(), `select current_setting('statement_timeout')`).Scan(&limit))
	return limit
}
