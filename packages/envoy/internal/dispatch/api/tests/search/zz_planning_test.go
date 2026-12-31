//go:build testhooks

package search_test

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"encoding/json"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

type zzSent struct {
	what, sql string
	args      []any
	began     time.Time
	took      time.Duration
	conn      uint32
}

type zzTimer struct {
	mu   sync.Mutex
	sent []*zzSent
}

type zzKey struct{}

func (z *zzTimer) start(ctx context.Context, conn *pgx.Conn, what, sql string, args []any) context.Context {
	s := &zzSent{what: what, sql: sql, args: args, began: time.Now(), conn: conn.PgConn().PID()}
	z.mu.Lock()
	z.sent = append(z.sent, s)
	z.mu.Unlock()
	return context.WithValue(ctx, zzKey{}, s)
}

func (z *zzTimer) end(ctx context.Context) {
	if s, ok := ctx.Value(zzKey{}).(*zzSent); ok {
		s.took = time.Since(s.began)
	}
}

func (z *zzTimer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return z.start(ctx, conn, "query", data.SQL, data.Args)
}
func (z *zzTimer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	z.end(ctx)
}
func (z *zzTimer) TracePrepareStart(ctx context.Context, conn *pgx.Conn, data pgx.TracePrepareStartData) context.Context {
	return z.start(ctx, conn, "prepare", data.SQL, nil)
}
func (z *zzTimer) TracePrepareEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TracePrepareEndData) {
	z.end(ctx)
}
func (z *zzTimer) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, q := range data.Batch.QueuedQueries {
		s := &zzSent{what: "in batch", sql: q.SQL, args: q.Arguments, began: time.Now(), conn: conn.PgConn().PID()}
		z.mu.Lock()
		z.sent = append(z.sent, s)
		z.mu.Unlock()
	}
	return z.start(ctx, conn, "batch", "the batch", nil)
}
func (z *zzTimer) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}
func (z *zzTimer) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchEndData) {
	z.end(ctx)
}

func TestZZWhatASearchAtACutSpendsOnPlanning(t *testing.T) {
	built := newCutReadsCorpus(t, cutReadsCounts, cutReadsCorpusOptions{})
	timer := &zzTimer{}
	handler, _, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: built.database, Tracer: timer, CutStatementBound: 2 * apitest.PastTheRun,
		Embedder: &apitest.FakeEmbedder{Vectors: map[string][]float32{searchAtCutQuery: apitest.QueryVector()}}})
	target := testserver.WithAsOf(t, "/api/v1/search/results?"+url.Values{"q": {searchAtCutQuery}}.Encode(), built.cut)
	mark := 0
	var began time.Time
	for range 6 {
		timer.mu.Lock()
		mark = len(timer.sent)
		timer.mu.Unlock()
		began = time.Now()
		if answer := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice"); answer.Code != http.StatusOK {
			t.Fatalf("%d %s", answer.Code, answer.Body.String())
		} else {
			t.Logf("ZZ whole %s, %d bytes", time.Since(began), answer.Body.Len())
		}
	}
	timer.mu.Lock()
	sent := timer.sent[mark:]
	timer.mu.Unlock()
	name := func(sql string) string {
		sql = strings.Join(strings.Fields(sql), " ")
		if len(sql) > 150 {
			sql = sql[:60] + " ... " + sql[len(sql)-85:]
		}
		return sql
	}
	for at, s := range sent {
		t.Logf("ZZ %2d conn %d %-8s +%6.1fms %6.1fms len %6d %s", at, s.conn, s.what, float64(s.began.Sub(began).Microseconds())/1000, float64(s.took.Microseconds())/1000, len(s.sql), name(s.sql))
	}
	conn, err := built.database.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	for at, s := range sent {
		if s.what == "prepare" || s.what == "batch" || len(s.sql) < 300 || strings.HasPrefix(s.sql, "deallocate") {
			continue
		}
		args := []any{pgx.QueryExecModeExec}
		for _, a := range s.args {
			if _, mode := a.(pgx.QueryExecMode); !mode {
				args = append(args, a)
			}
		}
		if len(s.args) == 0 && strings.Contains(s.sql, "$1") {
			continue
		}
		var best, bestRun, bestParse float64 = 1e9, 1e9, 1e9
		for range 5 {
			parse := time.Now()
			if _, err := conn.Conn().PgConn().Prepare(t.Context(), "", s.sql, nil); err != nil {
				t.Logf("ZZ %2d prepare: %v", at, err)
				break
			}
			bestParse = min(bestParse, float64(time.Since(parse).Microseconds())/1000)
			var plan json.RawMessage
			if err := conn.QueryRow(t.Context(), "explain (analyze, summary, format json) "+s.sql, args...).Scan(&plan); err != nil {
				t.Logf("ZZ %2d explain: %v", at, err)
				break
			}
			var read []struct {
				Planning  float64 `json:"Planning Time"`
				Execution float64 `json:"Execution Time"`
			}
			if err := json.Unmarshal(plan, &read); err != nil {
				t.Fatal(err)
			}
			best, bestRun = min(best, read[0].Planning), min(bestRun, read[0].Execution)
		}
		t.Logf("ZZ %2d parse %6.1f plan %6.1f run %6.1f ms %s", at, bestParse, best, bestRun, name(s.sql))
	}
	rows, _ := built.database.Pool.Query(t.Context(), "select steps::text from search_records order by 1 desc limit 6")
	steps, err := pgx.CollectRows(rows, pgx.RowTo[string])
	t.Log("ZZ steps", steps, err)
	t.Fail()
}
