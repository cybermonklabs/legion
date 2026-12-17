package api

// Measurement only (not for merge): the statements a POST /api/v1/issues sends, and their time.

import (
	"context"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

type perfStat struct {
	calls int
	total time.Duration
}

type perfTracer struct {
	mu sync.Mutex
	by map[string]*perfStat
}

type perfStartKey struct{}

type perfStart struct {
	sql string
	at  time.Time
}

func perfKey(sql string) string {
	text := strings.Join(strings.Fields(sql), " ")
	if len(text) > 110 {
		text = text[:110]
	}
	return text
}

func (p *perfTracer) add(sql string, d time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	key := perfKey(sql)
	s := p.by[key]
	if s == nil {
		s = &perfStat{}
		p.by[key] = s
	}
	s.calls++
	s.total += d
}

func (p *perfTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, perfStartKey{}, perfStart{data.SQL, time.Now()})
}

func (p *perfTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if start, ok := ctx.Value(perfStartKey{}).(perfStart); ok {
		p.add(start.sql, time.Since(start.at))
	}
}

func (p *perfTracer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return context.WithValue(ctx, perfStartKey{}, perfStart{"(batch)", time.Now()})
}

func (p *perfTracer) TraceBatchQuery(_ context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	p.add("[in batch] "+data.SQL, 0)
}

func (p *perfTracer) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchEndData) {
	if start, ok := ctx.Value(perfStartKey{}).(perfStart); ok {
		p.add("(batch round trip)", time.Since(start.at))
	}
}

func (p *perfTracer) take() map[string]*perfStat {
	p.mu.Lock()
	defer p.mu.Unlock()
	by := p.by
	p.by = map[string]*perfStat{}
	return by
}

func perfReport(t *testing.T, what string, by map[string]*perfStat, elapsed time.Duration, n int) {
	type row struct {
		key string
		*perfStat
	}
	var rows []row
	var calls int
	var total time.Duration
	for key, s := range by {
		rows = append(rows, row{key, s})
		calls += s.calls
		total += s.total
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].total > rows[j].total })
	fmt.Printf("PERF %s: %d requests in %s (%.1f ms each); %d statements (%.1f each), %.1f ms of statement time each\n",
		what, n, elapsed.Round(time.Millisecond), float64(elapsed.Milliseconds())/float64(n), calls,
		float64(calls)/float64(n), float64(total.Microseconds())/1000/float64(n))
	for i, r := range rows {
		if i >= 45 {
			break
		}
		fmt.Printf("PERF %s: %6.2f calls/req %8.2f ms/req  %s\n", what, float64(r.calls)/float64(n),
			float64(r.total.Microseconds())/1000/float64(n), r.key)
	}
}

func TestPerfIssueCreateStatements(t *testing.T) {
	tracer := &perfTracer{by: map[string]*perfStat{}}
	handler, _, _ := newTestServer(t, testServerOptions{tracer: tracer})
	tracer.take()
	const projects = 20
	began := time.Now()
	for i := 0; i < projects; i++ {
		key := fmt.Sprintf("P%02d", i)
		if r := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": key, "name": key}, "alice"); r.Code != http.StatusCreated {
			t.Fatalf("create project %s: %d %s", key, r.Code, r.Body.String())
		}
	}
	perfReport(t, "POST projects", tracer.take(), time.Since(began), projects)
	for _, force := range []bool{false, true} {
		const issues = 60
		began = time.Now()
		for i := 0; i < issues; i++ {
			body := map[string]any{"project": "P00", "title": fmt.Sprintf("A %t issue number %d about the walk of the list", force, i)}
			if force {
				body["force"] = true
			}
			if r := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", body, "alice"); r.Code != http.StatusCreated {
				t.Fatalf("create issue %d: %d %s", i, r.Code, r.Body.String())
			}
		}
		perfReport(t, fmt.Sprintf("POST issues force=%t", force), tracer.take(), time.Since(began), issues)
	}
}
