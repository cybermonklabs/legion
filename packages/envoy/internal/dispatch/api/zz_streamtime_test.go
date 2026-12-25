package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestZZWhereTheStreamsTimeGoes(t *testing.T) {
	requireIssueListScaleTests(t)
	rawDB, corpus := openScaleCorpus(t, 7558)
	sent := &storetest.SentStatements{}
	sentDB := storetest.SentStore(t, rawDB, sent)
	trace := &speedTrace{}
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{store: sentDB, tracer: trace, identity: headerIdentity(sentDB)})
	target := "/api/v1/issues?project=" + corpus.LargestProject
	serve := func() time.Duration {
		req := httptest.NewRequestWithContext(context.WithValue(context.Background(), countedRead{}, true), http.MethodGet, target, nil)
		req.Header.Set("X-Dispatch-User", scaleCorpusReader)
		rec := httptest.NewRecorder()
		start := time.Now()
		handler.ServeHTTP(rec, req)
		took := time.Since(start)
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s: %d %.200s", target, rec.Code, rec.Body.String())
		}
		return took
	}
	before := len(sent.Statements())
	trace.take()
	serve()
	declared := ""
	for _, ws := range sent.Statements()[before:] {
		if query, ok := splitCursorDeclare(ws.SQL); ok {
			declared = query
		}
	}
	traced, _ := trace.take()
	var arguments []any
	found := false
	for _, st := range traced {
		if st.sql == declared {
			arguments, found = st.arguments, true
		}
	}
	if declared == "" || !found {
		t.Fatalf("no declared listing in the trace")
	}

	ctx := context.Background()
	pool := rawDB.Pool
	roster := served.routeRosterOrUnknown(ctx)
	now := time.Now()

	var blocks func(resolve, judge, clearActors bool, mode pgx.QueryExecMode, sizeOf func(fetch int) int) func() (time.Duration, time.Duration, int)
	readRows := func(rows pgx.Rows, actors actorDecodeCache, resolve, judge bool) int {
		var row issueSummaryRow
		targets := row.targets()
		n := 0
		for rows.Next() {
			row = issueSummaryRow{}
			if err := rows.Scan(targets...); err != nil {
				t.Fatal(err)
			}
			if resolve {
				issue, err := row.resolveWith(actors)
				if err != nil {
					t.Fatal(err)
				}
				if judge {
					roster.judge(&issue, now)
				}
			}
			n++
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return n
	}
	plain := func(resolve, inRepeatableRead bool) func() (time.Duration, time.Duration, int) {
		return func() (time.Duration, time.Duration, int) {
			start := time.Now()
			var q interface {
				Query(context.Context, string, ...any) (pgx.Rows, error)
			} = pool
			var tx pgx.Tx
			if inRepeatableRead {
				var err error
				if tx, err = pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}); err != nil {
					t.Fatal(err)
				}
				q = tx
			}
			queried := time.Now()
			rows, err := q.Query(ctx, declared, arguments...)
			if err != nil {
				t.Fatal(err)
			}
			readRows(rows, make(actorDecodeCache), resolve, false)
			span := time.Since(queried)
			if tx != nil {
				if err := tx.Commit(ctx); err != nil {
					t.Fatal(err)
				}
			}
			return time.Since(start), span, 1
		}
	}
	cursor := func(resolve, judge, clearActors bool, mode pgx.QueryExecMode, block int) func() (time.Duration, time.Duration, int) {
		return blocks(resolve, judge, clearActors, mode, func(int) int { return block })
	}
	blocks = func(resolve, judge, clearActors bool, mode pgx.QueryExecMode, sizeOf func(fetch int) int) func() (time.Duration, time.Duration, int) {
		return func() (time.Duration, time.Duration, int) {
			start := time.Now()
			tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
			if err != nil {
				t.Fatal(err)
			}
			var spans time.Duration
			batchStart := time.Now()
			batch := &pgx.Batch{}
			batch.Queue("select set_config('cursor_tuple_fraction', '1', true), set_config('statement_timeout', '30000ms', true), set_config('idle_in_transaction_session_timeout', '130000ms', true)")
			batch.Queue("declare zz_cursor no scroll cursor for "+declared, arguments...)
			if err := tx.SendBatch(ctx, batch).Close(); err != nil {
				t.Fatal(err)
			}
			spans += time.Since(batchStart)
			actors := make(actorDecodeCache)
			fetches := 0
			for {
				block := sizeOf(fetches)
				fetchStart := time.Now()
				rows, err := tx.Query(ctx, "fetch forward "+itoa(block)+" from zz_cursor", mode)
				if err != nil {
					t.Fatal(err)
				}
				fetched := readRows(rows, actors, resolve, judge)
				spans += time.Since(fetchStart)
				fetches++
				if clearActors {
					clear(actors)
				}
				if fetched < block {
					break
				}
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			return time.Since(start), spans, fetches
		}
	}
	roundTrip := func() (time.Duration, time.Duration, int) {
		start := time.Now()
		var one int
		if err := pool.QueryRow(ctx, "select 1").Scan(&one); err != nil {
			t.Fatal(err)
		}
		took := time.Since(start)
		return took, took, 1
	}
	handlerRun := func() (time.Duration, time.Duration, int) {
		took := serve()
		return took, took, 0
	}

	for _, v := range []struct {
		name string
		run  func() (time.Duration, time.Duration, int)
	}{
		{"round trip (select 1)", roundTrip},
		{"handler, the head's whole streamed answer", handlerRun},
		{"plain statement, scan and resolve (the base's loop)", plain(true, false)},
		{"plain statement, scan only", plain(false, false)},
		{"plain statement in a repeatable-read read-only transaction, scan and resolve", plain(true, true)},
		{"cursor as the head runs it: block 500, describe-exec, resolve, judge, cache cleared each fetch", cursor(true, true, true, pgx.QueryExecModeDescribeExec, 500)},
		{"cursor, block 500, describe-exec, resolve, no judge, cache kept", cursor(true, false, false, pgx.QueryExecModeDescribeExec, 500)},
		{"cursor, block 500, describe-exec, scan only", cursor(false, false, false, pgx.QueryExecModeDescribeExec, 500)},
		{"cursor, block 500, cached statement, scan only", cursor(false, false, false, pgx.QueryExecModeCacheStatement, 500)},
		{"cursor, block 8000 (one fetch), describe-exec, scan only", cursor(false, false, false, pgx.QueryExecModeDescribeExec, 8000)},
		{"cursor, block 8000 (one fetch), describe-exec, resolve, judge", cursor(true, true, true, pgx.QueryExecModeDescribeExec, 8000)},
		{"cursor as the head runs it but cache-describe (one round trip a fetch)", cursor(true, true, true, pgx.QueryExecModeCacheDescribe, 500)},
		{"cursor, block 1000, describe-exec, resolve, judge", cursor(true, true, true, pgx.QueryExecModeDescribeExec, 1000)},
		{"cursor, block 2000, describe-exec, resolve, judge", cursor(true, true, true, pgx.QueryExecModeDescribeExec, 2000)},
		{"cursor, blocks 500, 1000, 2000, 4000 then 4000, describe-exec, resolve, judge", blocks(true, true, true, pgx.QueryExecModeDescribeExec, func(fetch int) int { return 500 << min(fetch, 3) })},
		{"cursor, blocks 500, 1000, 2000, 4000 then 4000, cache-describe, resolve, judge", blocks(true, true, true, pgx.QueryExecModeCacheDescribe, func(fetch int) int { return 500 << min(fetch, 3) })},
	} {
		var walls, spans []time.Duration
		calls := 0
		for run := 0; run < 28; run++ {
			wall, span, n := v.run()
			if run < 3 {
				continue
			}
			walls, spans, calls = append(walls, wall), append(spans, span), n
		}
		slices.Sort(walls)
		slices.Sort(spans)
		at := func(d []time.Duration, q float64) float64 {
			return float64(d[int(q*float64(len(d)-1))].Microseconds()) / 1000
		}
		t.Logf("SPLIT %s: wall p50 %.1f p95 %.1f ms; statement spans p50 %.1f p95 %.1f ms; fetches %d (n=%d)",
			v.name, at(walls, 0.5), at(walls, 0.95), at(spans, 0.5), at(spans, 0.95), calls, len(walls))
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	digits := []byte{}
	for ; n > 0; n /= 10 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
	}
	return string(digits)
}
