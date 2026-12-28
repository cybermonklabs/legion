package store_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

//nolint:paralleltest // it replaces the default logger (logtest.SetDefault) to read the access-log row.
func TestSendBatchInOneTripSendsOneExchange(t *testing.T) {
	ctx := testwait.Context(t)
	storetest.SkipWithoutDatabase(t)
	dsn := os.Getenv(storetest.DatabaseURLEnv)
	databaseURL := testdb.DatabaseOn(t, dsn, "", "dispatch_one_trip")
	database, err := store.Open(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	storetest.WithTestDeadline(t, database)
	t.Cleanup(database.Pool.Close)
	if err := database.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	for _, setting := range []string{
		"datestyle = 'German, DMY'",
		"intervalstyle = postgres_verbose",
		"bytea_output = escape",
		"extra_float_digits = -12",
		"timezone = 'Asia/Kathmandu'",
	} {
		if _, err := database.Pool.Exec(ctx, "alter database "+pgx.Identifier{database.Pool.Config().ConnConfig.Database}.Sanitize()+" set "+setting); err != nil {
			t.Fatalf("set the isolated database's default %s: %v", setting, err)
		}
	}
	isolatedURL := store.IsolatedSessionURLForTest(t, databaseURL)
	isolatedConfig, err := store.PoolConfig(isolatedURL)
	if err != nil {
		t.Fatalf("construct the isolated pool configuration: %v", err)
	}
	store.RemoveEmptySessionParamsForTest(isolatedConfig.ConnConfig)
	cut := asof.CutAt(time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC))
	atCut := asof.WithCut(ctx, cut)
	const (
		first       = "select generate_series(1, $1::int)"
		second      = "select encode($1::bytea, 'hex'), $2::jsonb->>'id', $3::jsonb is null"
		third       = "select count(*) from pg_prepared_statements"
		readOnly    = "select current_setting('transaction_read_only')"
		largeSelect = "select cardinality($1::uuid[])"
	)
	var recorder oneTripTrace
	sent := &storetest.SentStatements{}
	pool := underTheCutDecorator(t, storetest.SentStore(t, database, sent, storetest.SentStoreWithMaxConns(1), func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams = isolatedConfig.ConnConfig.RuntimeParams
		config.MinConns = 0
		config.MinIdleConns = 0
		config.ShouldPing = func(context.Context, pgxpool.ShouldPingParams) bool { return false }
		config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, &recorder)
	}).Pool)
	t.Cleanup(func() {
		if blind := sent.Blind(); len(blind) != 0 {
			t.Errorf("the recorder could not read %v", blind)
		}
	})
	type sendBatch func(context.Context, *pgx.Batch) pgx.BatchResults
	mustClose := func(t *testing.T, results pgx.BatchResults) {
		t.Helper()
		if err := results.Close(); err != nil {
			t.Fatalf("close batch: %v", err)
		}
	}
	at := func() int { return len(sent.RoundTrips()) }
	checkTrips := func(t *testing.T, before int, want ...[]string) []storetest.RoundTrip {
		t.Helper()
		trips := sent.RoundTrips()[before:]
		if len(trips) != len(want) {
			t.Fatalf("got %d exchanges, want %d: %+v", len(trips), len(want), trips)
		}
		for i, trip := range trips {
			var sql []string
			for _, statement := range trip.Statements {
				sql = append(sql, statement.SQL)
			}
			if !slices.Equal(sql, want[i]) || (i > 0 && trip.Connection != trips[0].Connection) {
				t.Fatalf("exchange %d: got %+v, want %q on connection %d", i, trip, want[i], trips[0].Connection)
			}
		}
		return trips
	}
	readThree := func(t *testing.T, send sendBatch, wantPrepared *int) {
		t.Helper()
		var calls []int
		var batch pgx.Batch
		batch.Queue(first, 3)
		batch.Queue(second, []byte{0, 255}, json.RawMessage(`{"id":"alice"}`), nil).QueryRow(func(row pgx.Row) error {
			calls = append(calls, 2)
			var raw, id string
			var noAuthor bool
			if err := row.Scan(&raw, &id, &noAuthor); err != nil {
				return err
			}
			if raw != "00ff" || id != "alice" || !noAuthor {
				return fmt.Errorf("got bytea %q, JSON id %q, no author %t", raw, id, noAuthor)
			}
			return nil
		})
		batch.Queue(third).Query(func(rows pgx.Rows) error {
			calls = append(calls, 3)
			prepared, err := pgx.CollectExactlyOneRow(rows, pgx.RowTo[int])
			if err == nil && wantPrepared != nil && prepared != *wantPrepared {
				return fmt.Errorf("got %d named prepared statements, want %d", prepared, *wantPrepared)
			}
			return err
		})
		results := send(ctx, &batch)
		defer func() { _ = results.Close() }()
		rows, err := results.Query()
		if err != nil {
			t.Fatal(err)
		}
		if got, err := pgx.CollectRows(rows, pgx.RowTo[int]); err != nil || !slices.Equal(got, []int{1, 2, 3}) {
			t.Fatalf("read the first statement: got %v (%v), want [1 2 3]", got, err)
		}
		if len(calls) != 0 {
			t.Fatalf("before Close, ran callbacks %v", calls)
		}
		mustClose(t, results)
		mustClose(t, results)
		if !slices.Equal(calls, []int{2, 3}) {
			t.Fatalf("callbacks = %v, want [2 3]", calls)
		}
	}
	for _, name := range []string{"new connection", "after discard all and DeallocateAll", "warm"} {
		t.Run(name, func(t *testing.T) {
			if name == "after discard all and DeallocateAll" {
				conn, err := pool.Acquire(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer conn.Release()
				if _, err := conn.Exec(ctx, "select $1::int", 1); err != nil {
					t.Fatal(err)
				}
				if _, err := conn.Exec(ctx, "discard all"); err != nil {
					t.Fatal(err)
				}
				if err := conn.Conn().DeallocateAll(ctx); err != nil {
					t.Fatal(err)
				}
				conn.Release()
			}
			before := at()
			zero := 0
			readThree(t, pool.SendBatchInOneTrip, &zero)
			if name == "new connection" {
				trips := sent.RoundTrips()[before:]
				if len(trips) != 3 || trips[0].Kind != storetest.RoundTripStartup || len(trips[1].Statements) != 1 ||
					trips[1].Statements[0].SQL != store.RecordDefaultStatementTimeoutQuery || trips[2].Connection != trips[0].Connection {
					t.Fatalf("first call: got %+v, want startup, the connect hook's record of the default statement_timeout, then one exchange on that connection", trips)
				}
				before += 2
			}
			trip := checkTrips(t, before, []string{first, second, third})[0]
			if trip.Kind != storetest.RoundTripSync || !slices.Equal(trip.Prepared, []string{first, second, third}) || trip.Closes != 0 {
				t.Fatalf("want one extended exchange with a Parse for each statement: %+v", trip)
			}
		})
	}
	t.Run("rows and callbacks agree with SendBatch", func(t *testing.T) {
		readThree(t, database.Pool.SendBatch, nil)
	})
	t.Run("text values agree with cached binary results", func(t *testing.T) {
		const scalarSQL = `select timestamptz '2026-11-10 23:45:12.345678+00', make_date(2026, 11, 10),
			make_interval(years => 1, months => 2, days => -3, hours => -4, mins => -5, secs => -6.000007),
			decode('00275c80ff', 'hex'), 1.2345678::float4, 1.2345678901234567::float8,
			timestamptz '2026-11-10 23:45:12.345678+00'::timestamp, current_setting('TimeZone')`
		type scalarValues struct {
			stamp, local time.Time
			date         pgtype.Date
			interval     pgtype.Interval
			data         []byte
			float4       float32
			float8       float64
			zone         string
		}
		scan := func(row pgx.Row) (scalarValues, error) {
			var got scalarValues
			err := row.Scan(&got.stamp, &got.date, &got.interval, &got.data, &got.float4, &got.float8, &got.local, &got.zone)
			return got, err
		}
		controlConfig, err := pgx.ParseConfig(isolatedURL)
		if err != nil {
			t.Fatalf("parse the plain cached binary control: %v", err)
		}
		store.RemoveEmptySessionParamsForTest(controlConfig)
		control, err := pgx.ConnectConfig(ctx, controlConfig)
		if err != nil {
			t.Fatalf("connect the plain cached binary control: %v", err)
		}
		defer func() {
			if err := control.Close(ctx); err != nil {
				t.Errorf("close the plain cached binary control: %v", err)
			}
		}()
		var settings [4]string
		if err := control.QueryRow(ctx, `select current_setting('datestyle'), current_setting('intervalstyle'),
			current_setting('bytea_output'), current_setting('extra_float_digits')`).Scan(&settings[0], &settings[1], &settings[2], &settings[3]); err != nil {
			t.Fatalf("read the control's inherited output settings: %v", err)
		}
		if want := [4]string{"German, DMY", "postgres_verbose", "escape", "-12"}; settings != want {
			t.Fatalf("plain control inherited output settings = %q, want %q", settings, want)
		}
		rows, err := control.Query(ctx, scalarSQL, pgx.QueryExecModeCacheStatement)
		if err != nil {
			t.Fatalf("query the plain cached binary control: %v", err)
		}
		defer rows.Close()
		if !rows.Next() {
			t.Fatalf("plain cached binary control returned no scalar row: %v", rows.Err())
		}
		fields := rows.FieldDescriptions()
		if len(fields) != 8 {
			t.Fatalf("plain cached binary control returned %d columns, want eight", len(fields))
		}
		for i, field := range fields[:7] {
			if field.Format != pgtype.BinaryFormatCode {
				t.Fatalf("plain cached control column %d uses result format %d, want binary", i, field.Format)
			}
		}
		want, err := scan(rows)
		if err != nil {
			t.Fatalf("decode the plain cached binary control: %v", err)
		}
		if rows.Next() || rows.Err() != nil {
			t.Fatalf("plain cached binary control returned extra rows or error: %v", rows.Err())
		}
		if !want.stamp.Equal(time.Date(2026, 11, 10, 23, 45, 12, 345678000, time.UTC)) ||
			want.date != (pgtype.Date{Time: time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC), Valid: true}) ||
			want.interval != (pgtype.Interval{Months: 14, Days: -3, Microseconds: -14706000007, Valid: true}) ||
			!bytes.Equal(want.data, []byte{0, 39, 92, 128, 255}) ||
			want.float4 != float32(1.2345678) || want.float8 != 1.2345678901234567 ||
			!want.local.Equal(time.Date(2026, 11, 11, 5, 30, 12, 345678000, time.UTC)) || want.zone != "Asia/Kathmandu" {
			t.Fatalf("plain cached binary control lost a scalar value: %+v", want)
		}
		for _, tc := range []struct {
			name string
			ctx  context.Context
			held bool
		}{
			{"pooled present", ctx, false},
			{"pooled cut", atCut, false},
			{"held present", ctx, true},
			{"held cut", atCut, true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				send := pool.SendBatchInOneTrip
				if tc.held {
					tx, err := pool.BeginTx(tc.ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
					if err != nil {
						t.Fatalf("begin the held scalar transaction: %v", err)
					}
					defer func() { _ = tx.Rollback(ctx) }()
					send = func(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
						return pool.SendTxBatchInOneTrip(ctx, tx, batch)
					}
				}
				before := at()
				var batch pgx.Batch
				batch.Queue(scalarSQL)
				results := send(tc.ctx, &batch)
				defer func() { _ = results.Close() }()
				got, err := scan(results.QueryRow())
				if err != nil {
					t.Fatalf("one-trip scalar decode failed under hostile output defaults: %v", err)
				}
				mustClose(t, results)
				if !got.stamp.Equal(want.stamp) || got.date != want.date || got.interval != want.interval ||
					!bytes.Equal(got.data, want.data) || got.float4 != want.float4 || got.float8 != want.float8 ||
					!got.local.Equal(want.local) || got.zone != want.zone {
					t.Fatalf("one-trip scalar values differ from cached binary control: got %+v, want %+v", got, want)
				}
				if tc.ctx == atCut && !tc.held {
					checkTrips(t, before, []string{"begin read only"}, []string{scalarSQL}, []string{"rollback"})
				} else {
					checkTrips(t, before, []string{scalarSQL})
				}
			})
		}
	})
	t.Run("first failure stops the batch", func(t *testing.T) {
		before := at()
		recorder = oneTripTrace{}
		const fail = "select 10 / n from generate_series($1::int, 0) n"
		var batch pgx.Batch
		batch.Queue(first, 1).Exec(func(tag pgconn.CommandTag) error {
			if tag.String() != "SELECT 1" {
				return fmt.Errorf("first tag = %s, want SELECT 1", tag)
			}
			return nil
		})
		batch.Queue(fail, 0).Query(func(rows pgx.Rows) error {
			for rows.Next() {
			}
			return rows.Err()
		})
		batch.Queue(third).Exec(func(pgconn.CommandTag) error {
			t.Error("ran a callback after a failed statement")
			return nil
		})
		results := pool.SendBatchInOneTrip(ctx, &batch)
		err := results.Close()
		if !store.ReadSQLState(err).Is(pgerrcode.DivisionByZero) || results.Close() != err {
			t.Fatalf("Close = %v, want stable SQLSTATE %s", err, pgerrcode.DivisionByZero)
		}
		trip := checkTrips(t, before, []string{first, fail})[0]
		if !trip.Statements[1].Failed || !store.SQLStateOf(trip.Statements[1].Code).Is(pgerrcode.DivisionByZero) {
			t.Fatalf("recorder did not see the failure: %+v", trip.Statements[1])
		}
		if len(recorder.queries) != 2 || recorder.queries[1].SQL != fail || !errors.Is(recorder.queries[1].Err, err) || len(recorder.ends) != 1 || !errors.Is(recorder.ends[0], err) {
			t.Fatalf("batch trace did not report the failure: %+v", recorder)
		}
	})
	t.Run("unread row error stops callbacks on Close", func(t *testing.T) {
		var batch pgx.Batch
		batch.Queue("select 10 / n from generate_series($1::int, 0) n", 0)
		batch.Queue(third).Fn = func(results pgx.BatchResults) error {
			t.Error("ran a callback after a row error")
			_, err := results.Exec()
			return err
		}
		results := pool.SendBatchInOneTrip(ctx, &batch)
		defer func() { _ = results.Close() }()
		if _, err := results.Query(); err != nil {
			t.Fatal(err)
		}
		if err := results.Close(); !store.ReadSQLState(err).Is(pgerrcode.DivisionByZero) {
			t.Fatalf("Close = %v, want SQLSTATE %s", err, pgerrcode.DivisionByZero)
		}
	})
	t.Run("batch holds the tracked connection through callbacks", func(t *testing.T) {
		tracked := poolguard.WithTransactionTracking(ctx)
		var batch pgx.Batch
		batch.Queue(first, 1).QueryRow(func(row pgx.Row) error {
			var one int
			if err := row.Scan(&one); err != nil {
				return err
			}
			nested, cancel := context.WithCancel(tracked)
			cancel()
			if err := pool.QueryRow(nested, "select 1").Scan(&one); !errors.Is(err, poolguard.ErrNestedAcquire) {
				return fmt.Errorf("nested query = %v, want %w", err, poolguard.ErrNestedAcquire)
			}
			return nil
		})
		mustClose(t, pool.SendBatchInOneTrip(tracked, &batch))
		var one int
		if err := pool.QueryRow(tracked, "select 1").Scan(&one); err != nil || one != 1 {
			t.Fatalf("query after Close = %d, %v; want 1, nil", one, err)
		}
	})
	t.Run("one read only transaction at a cut", func(t *testing.T) {
		before := at()
		var batch pgx.Batch
		batch.Queue(first, 3)
		batch.Queue(readOnly).QueryRow(func(row pgx.Row) error {
			var got string
			if err := row.Scan(&got); err != nil {
				return err
			}
			if got != "on" {
				return fmt.Errorf("transaction_read_only = %q, want on", got)
			}
			return nil
		})
		mustClose(t, pool.SendBatchInOneTrip(atCut, &batch))
		checkTrips(t, before, []string{"begin read only"}, []string{first, readOnly}, []string{"rollback"})
	})
	t.Run("large arguments through release", func(t *testing.T) {
		const overwrite = "select cardinality(array[$1::int])"
		ids := make([]string, 2000)
		for i := range ids {
			ids[i] = fmt.Sprintf("00000000-0000-0000-0000-%012d", i)
		}
		for _, tc := range []struct {
			name string
			ctx  context.Context
			send sendBatch
			want [][]string
		}{
			{"present", ctx, pool.SendBatchInOneTrip, [][]string{{largeSelect}}},
			{"at a cut", atCut, pool.SendBatchInOneTrip, [][]string{{"begin read only"}, {largeSelect}, {"rollback"}}},
			{"ordinary batch", ctx, pool.SendBatch, [][]string{{}, {largeSelect}, {overwrite}}},
			{"ordinary batch at a cut", atCut, pool.SendBatch, [][]string{{"begin read only"}, {largeSelect}, {"rollback"}, {overwrite}}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				before := at()
				var batch pgx.Batch
				batch.Queue(largeSelect, ids).QueryRow(func(row pgx.Row) error {
					var got int
					if err := row.Scan(&got); err != nil {
						return err
					}
					if got != len(ids) {
						return fmt.Errorf("got %d ids, want %d", got, len(ids))
					}
					return nil
				})
				mustClose(t, tc.send(tc.ctx, &batch))
				checkTrips(t, before, tc.want...)
			})
		}
	})
	t.Run("pgx options and other transactions refused before sending anything", func(t *testing.T) {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		before := at()
		for _, option := range []any{pgx.QueryExecModeExec, pgx.NamedArgs{"n": 1}, pgx.QueryResultFormats{1}, pgx.QueryResultFormatsByOID{23: 1}} {
			for _, send := range []func() error{
				func() error { return pool.SendBatchInOneTrip(ctx, optioned(first, second, option)).Close() },
				func() error { return pool.SendBatchInOneTrip(atCut, optioned(first, second, option)).Close() },
				func() error { return pool.SendTxBatchInOneTrip(ctx, tx, optioned(first, second, option)).Close() },
			} {
				if err := send(); err == nil || !strings.Contains(err.Error(), second) {
					t.Fatalf("refuse %T and name %q: %v", option, second, err)
				}
			}
		}
		var batch pgx.Batch
		batch.Queue(first, 1)
		wrapped := struct{ pgx.Tx }{tx}
		if err := pool.SendTxBatchInOneTrip(ctx, wrapped, &batch).Close(); err == nil {
			t.Fatal("sent a batch on the connection under a transaction that wraps another")
		}
		checkTrips(t, before)
	})

	comment := seedOneTripComment(t, ctx, database.Pool)
	const bodySQL = "select body from comments where id = $1"
	bound, err := asof.Bind(bodySQL, cut)
	if err != nil || bound == bodySQL {
		t.Fatalf("bind historical comment read: changed = %t, error = %v", bound != bodySQL, err)
	}
	readBody := func(t *testing.T, send sendBatch, readCtx context.Context, want string) {
		t.Helper()
		var batch pgx.Batch
		batch.Queue(bodySQL, comment)
		batch.Queue(first, 1)
		results := send(readCtx, &batch)
		defer func() { _ = results.Close() }()
		var got string
		if err := results.QueryRow().Scan(&got); err != nil || got != want {
			t.Fatalf("read comment: got %q (%v), want %q", got, err, want)
		}
		mustClose(t, results)
	}
	t.Run("transaction opened with no cut keeps its snapshot and is refused under one", func(t *testing.T) {
		tx, err := pool.BeginTx(poolguard.WithTransactionTracking(ctx), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		var initial string
		if err := tx.QueryRow(ctx, bodySQL, comment).Scan(&initial); err != nil || initial != "present body" {
			t.Fatalf("establish the snapshot: got %q (%v)", initial, err)
		}
		if _, err := database.Pool.Exec(ctx, "update comments set body = 'new body' where id = $1", comment); err != nil {
			t.Fatal(err)
		}
		before := at()
		mustClose(t, pool.SendTxBatchInOneTrip(ctx, tx, &pgx.Batch{}))
		readBody(t, func(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
			return pool.SendTxBatchInOneTrip(ctx, tx, batch)
		}, ctx, initial)
		checkTrips(t, before, []string{bodySQL, first})
		before = at()
		var past pgx.Batch
		past.Queue(bodySQL, comment)
		var refused *asof.RefusedAtCutError
		if err := pool.SendTxBatchInOneTrip(atCut, tx, &past).Close(); !errors.As(err, &refused) {
			t.Fatalf("a batch under a cut on a transaction opened with none: %v, want an *asof.RefusedAtCutError", err)
		}
		checkTrips(t, before)
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		before = at()
		var batch pgx.Batch
		batch.Queue(first, 1)
		if err := pool.SendTxBatchInOneTrip(ctx, tx, &batch).Close(); !errors.Is(err, pgx.ErrTxClosed) {
			t.Fatalf("send after commit: got %v, want %v", err, pgx.ErrTxClosed)
		}
		checkTrips(t, before)
	})
	for _, held := range []bool{true, false} {
		name := "pool binds the historical parameterized read"
		if held {
			name = "tracked cut transaction keeps its own cut without a context cut"
		}
		t.Run(name, func(t *testing.T) {
			var trips []storetest.RoundTrip
			if held {
				tx, err := pool.BeginTx(poolguard.WithTransactionTracking(atCut), pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = tx.Rollback(ctx) }()
				before := at()
				readBody(t, func(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
					return pool.SendTxBatchInOneTrip(ctx, tx, batch)
				}, ctx, "old body")
				trips = checkTrips(t, before, []string{bound, first})
			} else {
				before := at()
				readBody(t, pool.SendBatchInOneTrip, atCut, "old body")
				trips = checkTrips(t, before, []string{"begin read only"}, []string{bound, first}, []string{"rollback"})[1:]
			}
			statement := trips[0].Statements[0]
			if id, ok := statement.Text(0); !ok || id != comment {
				t.Fatalf("first argument = %q (%t), want %q", id, ok, comment)
			}
		})
	}
	t.Run("each way a pool is made binds a batch at a cut", func(t *testing.T) {
		opened, err := store.Open(ctx, databaseURL, store.WithDecorator(asof.Decorate))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(opened.Pool.Close)
		outbox, err := pool.Outbox()
		if err != nil {
			t.Fatal(err)
		}
		textTrees, err := pool.TextTrees()
		if err != nil {
			t.Fatal(err)
		}
		for name, way := range map[string]*store.Pool{"Open": opened.Pool, "NewPool": pool, "Outbox": outbox, "TextTrees": textTrees} {
			t.Run(name, func(t *testing.T) {
				readBody(t, way.SendBatchInOneTrip, atCut, "old body")
				tx, err := way.BeginTx(atCut, pgx.TxOptions{})
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = tx.Rollback(ctx) }()
				readBody(t, func(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
					return way.SendTxBatchInOneTrip(ctx, tx, batch)
				}, ctx, "old body")
			})
		}
	})
	t.Run("db calls and tracer data", func(t *testing.T) {
		before := at()
		recorder = oneTripTrace{}
		logged := &logtest.Buffer{}
		logtest.SetDefault(t, slog.NewTextHandler(logged, nil))
		accesslog.Handler("/read", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
			var batch pgx.Batch
			batch.Queue(first, 3).Query(func(rows pgx.Rows) error {
				_, err := pgx.CollectRows(rows, pgx.RowTo[int])
				return err
			})
			batch.Queue("select $1::text", "alice").QueryRow(func(row pgx.Row) error {
				var got string
				return row.Scan(&got)
			})
			batch.Queue("select $1::int", 17)
			mustClose(t, pool.SendBatchInOneTrip(r.Context(), &batch))
		}), nil).ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, http.MethodGet, "/read", nil))
		sqls := []string{first, "select $1::text", "select $1::int"}
		checkTrips(t, before, sqls)
		lines := accesslogtest.Lines(logged.String())
		if len(lines) != 1 || accesslogtest.Timings(t, lines[0])[1] != int64(len(sqls)) {
			t.Fatalf("want one access-log line with db_calls=3, got %q", lines)
		}
		if len(recorder.starts) != 1 || recorder.starts[0].Len() != len(sqls) || len(recorder.queries) != len(sqls) || len(recorder.ends) != 1 || recorder.ends[0] != nil {
			t.Fatalf("batch trace = %+v, want one start, three queries and one successful end", recorder)
		}
		args := [][]any{{3}, {"alice"}, {17}}
		tags := []string{"SELECT 3", "SELECT 1", "SELECT 1"}
		for i, query := range recorder.queries {
			queued := recorder.starts[0].QueuedQueries[i]
			if queued.SQL != sqls[i] || len(queued.Arguments) != 0 || query.SQL != sqls[i] || !slices.Equal(query.Args, args[i]) || query.CommandTag.String() != tags[i] || query.Err != nil {
				t.Fatalf("statement %d: start %+v and query %+v, want SQL %q, query args %v and tag %s", i, queued, query, sqls[i], args[i], tags[i])
			}
		}
	})
	t.Run("empty batch and guard", func(t *testing.T) {
		before := at()
		mustClose(t, pool.SendBatchInOneTrip(ctx, &pgx.Batch{}))
		mustClose(t, pool.SendBatchInOneTrip(atCut, &pgx.Batch{}))
		held, done := poolguard.HoldsConnection(ctx)
		defer done()
		var batch pgx.Batch
		batch.Queue(first, 1)
		if err := pool.SendBatchInOneTrip(held, &batch).Close(); !errors.Is(err, poolguard.ErrNestedAcquire) {
			t.Fatalf("nested acquire: got %v, want %v", err, poolguard.ErrNestedAcquire)
		}
		checkTrips(t, before)
	})
}

//nolint:paralleltest // it replaces the default logger (logtest.SetDefault) to read the access-log row.
func TestSendBatchInOneTripThroughEachWayAPoolIsMade(t *testing.T) {
	ctx := testwait.Context(t)
	storetest.SkipWithoutDatabase(t)
	dsn := os.Getenv(storetest.DatabaseURLEnv)
	databaseURL := testdb.DatabaseOn(t, dsn, "", "dispatch_one_trip_ways")
	plain, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	for _, setting := range []string{
		"datestyle = 'German, DMY'", "intervalstyle = sql_standard", "bytea_output = escape", "extra_float_digits = -12",
	} {
		if _, err := plain.Exec(ctx, "alter database "+pgx.Identifier{plain.Config().Database}.Sanitize()+" set "+setting); err != nil {
			t.Fatalf("set the isolated database's default %s: %v", setting, err)
		}
	}
	if err := plain.Close(ctx); err != nil {
		t.Fatal(err)
	}

	opened, err := store.Open(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(opened.Pool.Close)
	sent := &storetest.SentStatements{}
	recorded := underTheCutDecorator(t, storetest.SentStore(t, opened, sent).Pool)
	outbox, err := recorded.Outbox()
	if err != nil {
		t.Fatal(err)
	}
	textTrees, err := recorded.TextTrees()
	if err != nil {
		t.Fatal(err)
	}

	names := []string{"datestyle", "intervalstyle", "bytea_output", "extra_float_digits"}
	want := []string{"ISO", "postgres", "hex", "3"}
	for _, way := range []struct {
		name      string
		pool      *store.Pool
		exchanges []int
	}{
		{"Open", opened.Pool, nil},
		{"NewPool", recorded, []int{len(names)}},
		{"Outbox", outbox, []int{len(names)}},
		{"TextTrees", textTrees, []int{len(names)}},
	} {
		t.Run(way.name, func(t *testing.T) {
			before := len(sent.RoundTrips())
			logged := &logtest.Buffer{}
			logtest.SetDefault(t, slog.NewTextHandler(logged, nil))
			got := make([]string, len(names))
			accesslog.Handler("/read", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				var batch pgx.Batch
				for i, name := range names {
					batch.Queue("select current_setting('" + name + "')").QueryRow(func(row pgx.Row) error { return row.Scan(&got[i]) })
				}
				if err := way.pool.SendBatchInOneTrip(r.Context(), &batch).Close(); err != nil {
					t.Errorf("send the batch: %v", err)
				}
			}), nil).ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, http.MethodGet, "/read", nil))
			got[0], _, _ = strings.Cut(got[0], ",")
			if !slices.Equal(got, want) {
				t.Errorf("the connection reads %q as %q, want %q", names, got, want)
			}
			lines := accesslogtest.Lines(logged.String())
			if len(lines) != 1 || accesslogtest.Timings(t, lines[0])[1] != int64(len(names)) {
				t.Errorf("want one access-log line with db_calls=%d, got %q", len(names), lines)
			}
			var exchanges []int
			for _, trip := range sent.RoundTrips()[before:] {
				reads := 0
				for _, statement := range trip.Statements {
					if strings.HasPrefix(statement.SQL, "select current_setting(") {
						reads++
					}
				}
				if reads > 0 {
					exchanges = append(exchanges, reads)
				}
			}
			if !slices.Equal(exchanges, way.exchanges) {
				t.Errorf("the recorder saw exchanges of %v reads, want %v", exchanges, way.exchanges)
			}
		})
	}
	if blind := sent.Blind(); len(blind) != 0 {
		t.Errorf("the recorder could not read %v", blind)
	}
}

func optioned(first, second string, option any) *pgx.Batch {
	batch := &pgx.Batch{}
	batch.Queue(first, 1)
	batch.Queue(second, option)
	return batch
}

func underTheCutDecorator(t *testing.T, pool *store.Pool) *store.Pool {
	t.Helper()
	opened, err := pgxpool.NewWithConfig(t.Context(), pool.Config())
	if err != nil {
		t.Fatalf("open the pool under the cut decorator: %v", err)
	}
	decorated := store.NewPool(opened, asof.Decorate)
	t.Cleanup(decorated.Close)
	return decorated
}

func seedOneTripComment(t *testing.T, ctx context.Context, pool *store.Pool) string {
	t.Helper()
	const id = "00000000-0000-0000-0000-000000000001"
	for _, sql := range []string{
		`update schema_migrations set applied_at = '2026-11-10 11:00Z' where version = 20261110224508`,
		`insert into projects (key, name, default_assignee) values ('TRIP', 'Trips', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank)
		 values ('TRIP-1', 'TRIP', 1, 'Trips', '{"kind":"user","id":"alice"}', 'U')`,
		`insert into comments (id, issue_key, author, body, created_at, edited_at)
		 values ('` + id + `', 'TRIP-1', '{"kind":"user","id":"alice"}', 'present body', '2026-11-10 10:00Z', '2026-11-10 14:00Z')`,
		`insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		 values ('TRIP-1', 1, 'comment.created', '{"kind":"user","id":"alice"}',
		         '{"id":"` + id + `","body":"old body","created_at":"2026-11-10T10:00:00Z"}', false, '2026-11-10 10:00Z'),
		        ('TRIP-1', 2, 'comment.edited', '{"kind":"user","id":"alice"}',
		         '{"id":"` + id + `","body":"present body","edited_at":"2026-11-10T14:00:00Z"}', false, '2026-11-10 14:00Z')`,
		`insert into post_body_history (comment_id, body, edited_by, edited_at)
		 values ('` + id + `', 'old body', '{"kind":"user","id":"alice"}', '2026-11-10 14:00:01Z')`,
	} {
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatalf("seed comment with history: %v", err)
		}
	}
	return id
}

type oneTripTrace struct {
	starts  []*pgx.Batch
	queries []pgx.TraceBatchQueryData
	ends    []error
}

func (*oneTripTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}
func (*oneTripTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}
func (r *oneTripTrace) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	r.starts = append(r.starts, data.Batch)
	return ctx
}
func (r *oneTripTrace) TraceBatchQuery(_ context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	r.queries = append(r.queries, data)
}
func (r *oneTripTrace) TraceBatchEnd(_ context.Context, _ *pgx.Conn, data pgx.TraceBatchEndData) {
	r.ends = append(r.ends, data.Err)
}
