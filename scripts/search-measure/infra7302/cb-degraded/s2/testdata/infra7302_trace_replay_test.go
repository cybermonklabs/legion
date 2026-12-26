package api

import (
	"context"
	"errors"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestInfra7302TraceSettingsBefore(t *testing.T) {
	for _, tc := range []struct {
		name   string
		events []infra7302Event
		want   []string
		args   [][]any
	}{
		{
			name: "combined opening",
			events: []infra7302Event{
				{SQL: "set local enable_sort = on"},
				{SQL: "begin isolation level repeatable read read only; set transaction snapshot 'snapshot'; set local enable_seqscan = off; set local enable_sort = off"},
			},
			want: []string{" set local enable_seqscan = off", " set local enable_sort = off"},
		},
		{
			name: "standalone and multiple settings keep overrides",
			events: []infra7302Event{
				{SQL: "begin"},
				{SQL: "set local enable_sort = off", Batch: true},
				{SQL: "set local enable_sort = on; select 1; set local enable_sort = off"},
				{SQL: "select set_config('lock_timeout', $1, true)", Args: []any{"50ms"}},
			},
			want: []string{"set local enable_sort = off", "set local enable_sort = on", " set local enable_sort = off", "select set_config('lock_timeout', $1, true)"},
			args: [][]any{nil, nil, nil, {"50ms"}},
		},
		{
			name: "PostgreSQL quotes and comments",
			events: []infra7302Event{
				{SQL: "/* ; begin */ begin; -- ; commit\nset /* ; */ local application_name = 'it''s;quoted'; /* outer ; /* nested ; */ */ select set_config('application_name', $tag$dollar;value$tag$, true); set local application_name = E'escape\\';value'; set local \"app;name\" = 'last'"},
				{SQL: "select 'set_config(' /* set_config( */"},
			},
			want: []string{" -- ; commit\nset /* ; */ local application_name = 'it''s;quoted'", " /* outer ; /* nested ; */ */ select set_config('application_name', $tag$dollar;value$tag$, true)", " set local application_name = E'escape\\';value'", " set local \"app;name\" = 'last'"},
		},
		{
			name: "failed events and other connections excluded",
			events: []infra7302Event{
				{SQL: "begin; set local enable_seqscan = off"},
				{SQL: "set local enable_seqscan = on", Err: "invalid setting"},
				{SQL: "set local application_name = 'unterminated", Err: "syntax error"},
				{SQL: "set local enable_sort = off", Err: "failed event", Batch: true},
				{SQL: "select set_config('enable_seqscan', 'on', true)", Err: "failed event", Batch: true},
				{Conn: 2, SQL: "commit; begin; set local enable_seqscan = on"},
				{SQL: "set local lock_timeout = '50ms'"},
			},
			want: []string{" set local enable_seqscan = off", "set local lock_timeout = '50ms'"},
		},
		{
			name: "last transaction within an event",
			events: []infra7302Event{
				{SQL: "begin; set local enable_seqscan = on; end; start transaction; set transaction snapshot 'snapshot'; set session characteristics as transaction read only; set local enable_seqscan = off"},
			},
			want: []string{" set local enable_seqscan = off"},
		},
		{
			name: "committed settings do not cross the boundary",
			events: []infra7302Event{
				{SQL: "begin; set local enable_seqscan = off; commit"},
			},
		},
		{
			name: "rollback work is a boundary",
			events: []infra7302Event{
				{SQL: "begin; set local enable_seqscan = off"},
				{SQL: "rollback work;"},
			},
		},
		{
			name: "rollback to a savepoint is not a transaction boundary",
			events: []infra7302Event{
				{SQL: "begin; set local enable_seqscan = off"},
				{SQL: "savepoint item"},
				{SQL: "set local enable_sort = invalid", Err: "invalid value"},
				{SQL: "rollback transaction to savepoint item; release savepoint item"},
			},
			want: []string{" set local enable_seqscan = off", "savepoint item", "rollback transaction to savepoint item", " release savepoint item"},
		},
		{
			name: "successful setting survives only within replayed scope",
			events: []infra7302Event{
				{SQL: "begin; set local enable_sort = off"},
				{SQL: "savepoint item", Batch: true},
				{SQL: "select set_config('enable_sort', $1, true)", Args: []any{"on"}, Batch: true},
				{SQL: "select 1 / 0", Err: "division by zero", Batch: true},
				{SQL: "rollback to savepoint item"},
				{SQL: "release savepoint item"},
				{SQL: "select current_setting('enable_seqscan'), set_config('statement_timeout', $1, true)", Args: []any{"5000"}},
			},
			want: []string{" set local enable_sort = off", "savepoint item", "select set_config('enable_sort', $1, true)", "rollback to savepoint item", "release savepoint item", "select current_setting('enable_seqscan'), set_config('statement_timeout', $1, true)"},
			args: [][]any{nil, nil, {"on"}, nil, nil, {"5000"}},
		},
		{
			name: "combined savepoint prelude projects settings in order",
			events: []infra7302Event{
				{SQL: "begin"},
				{SQL: "savepoint \"item;scope\"; select set_config('application_name', $2, true); rollback to \"item;scope\"; release \"item;scope\"; select set_config('lock_timeout', $1, true)", Args: []any{pgx.QueryExecModeSimpleProtocol, "25ms", "temporary"}},
			},
			want: []string{"savepoint \"item;scope\"", " select set_config('application_name', $1, true)", " rollback to \"item;scope\"", " release \"item;scope\"", " select set_config('lock_timeout', $1, true)"},
			args: [][]any{{pgx.QueryExecModeSimpleProtocol}, {pgx.QueryExecModeSimpleProtocol, "temporary"}, {pgx.QueryExecModeSimpleProtocol}, {pgx.QueryExecModeSimpleProtocol}, {pgx.QueryExecModeSimpleProtocol, "25ms"}},
		},
		{
			name: "split statements project repeated sparse arguments",
			events: []infra7302Event{
				{SQL: "begin"},
				{SQL: "select $1; select set_config('application_name', $3::text || $3::text || ';$1', true); select set_config('lock_timeout', $2::text, true)", Args: []any{pgx.QueryExecModeSimpleProtocol, "ignored", "75ms", "last;"}},
			},
			want: []string{" select set_config('application_name', $1::text || $1::text || ';$1', true)", " select set_config('lock_timeout', $1::text, true)"},
			args: [][]any{{pgx.QueryExecModeSimpleProtocol, "last;"}, {pgx.QueryExecModeSimpleProtocol, "75ms"}},
		},
		{
			name: "standalone SQL and argument options stay intact",
			events: []infra7302Event{
				{SQL: "begin"},
				{SQL: "/* ; */ select set_config('lock_timeout', $1, true); -- ;", Args: []any{pgx.QueryExecModeSimpleProtocol, "25ms"}},
			},
			want: []string{"/* ; */ select set_config('lock_timeout', $1, true); -- ;"},
			args: [][]any{{pgx.QueryExecModeSimpleProtocol, "25ms"}},
		},
		{
			name: "standalone named arguments stay intact",
			events: []infra7302Event{
				{SQL: "begin"},
				{SQL: "select set_config('lock_timeout', @value, true)", Args: []any{pgx.NamedArgs{"value": "25ms"}}},
			},
			want: []string{"select set_config('lock_timeout', @value, true)"},
			args: [][]any{{pgx.NamedArgs{"value": "25ms"}}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			trace := newInfra7302Trace()
			trace.setLabel("proof")
			var conn, other pgx.Conn
			for _, event := range tc.events {
				connection := &conn
				if event.Conn == 2 {
					connection = &other
				}
				var err error
				if event.Err != "" {
					err = errors.New(event.Err)
				}
				if event.Batch {
					trace.TraceBatchQuery(context.Background(), connection, pgx.TraceBatchQueryData{SQL: event.SQL, Args: event.Args, Err: err})
				} else {
					ctx := trace.TraceQueryStart(context.Background(), connection, pgx.TraceQueryStartData{SQL: event.SQL, Args: event.Args})
					trace.TraceQueryEnd(ctx, connection, pgx.TraceQueryEndData{Err: err})
				}
			}
			ctx := trace.TraceQueryStart(context.Background(), &conn, pgx.TraceQueryStartData{SQL: "select 'target'"})
			trace.TraceQueryEnd(ctx, &conn, pgx.TraceQueryEndData{})
			target := trace.events[len(trace.events)-1]
			trace.record(&conn, "set local enable_seqscan = on", nil, false, nil)
			before := make([]infra7302Event, len(trace.events))
			for i, event := range trace.events {
				before[i] = *event
				before[i].Args = slices.Clone(event.Args)
			}
			settings, err := trace.settingsBefore(target)
			if err != nil {
				t.Fatal(err)
			}
			if len(settings) != len(tc.want) {
				t.Fatalf("replay setting count = %d, want %d: %#v", len(settings), len(tc.want), settings)
			}
			var got []string
			for i, setting := range settings {
				got = append(got, setting.SQL)
				var wantArgs []any
				if tc.args != nil {
					wantArgs = tc.args[i]
				}
				if !reflect.DeepEqual(setting.Args, wantArgs) {
					t.Errorf("setting %d args = %#v, want %#v", i, setting.Args, wantArgs)
				}
				if setting.Err != "" || setting.Label != "proof" || setting.Conn != target.Conn {
					t.Errorf("setting metadata = %#v", setting)
				}
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("replay settings = %#v, want %#v", got, tc.want)
			}
			for i, event := range trace.events {
				if !reflect.DeepEqual(*event, before[i]) {
					t.Errorf("trace event %d changed: %#v, want %#v", i, *event, before[i])
				}
			}
		})
	}
}

func TestInfra7302TraceSettingsUnreadable(t *testing.T) {
	for _, tc := range []struct {
		name  string
		sql   string
		args  []any
		err   string
		batch bool
		want  string
	}{
		{
			name: "scanner error",
			sql:  "set local application_name = 'unterminated",
			want: "scan traced SQL",
		},
		{
			name: "missing split argument",
			sql:  "select 1; select set_config('lock_timeout', $2, true)",
			args: []any{"50ms"},
			want: "invalid traced parameter",
		},
		{
			name: "split query rewriter",
			sql:  "select 1; select set_config('lock_timeout', @value, true)",
			args: []any{pgx.NamedArgs{"value": "50ms"}},
			want: "cannot split a traced query rewriter",
		},
		{
			name:  "failed combined batch settings are ambiguous",
			sql:   "set local enable_sort = off; select set_config('enable_seqscan', 'on', true)",
			err:   "failed event",
			batch: true,
			want:  "ambiguous failed traced event",
		},
		{
			name: "failed combined savepoint history is ambiguous",
			sql:  "savepoint item; select 1 / 0",
			err:  "division by zero",
			want: "ambiguous failed traced event",
		},
		{
			name: "failed combined transaction history is ambiguous",
			sql:  "commit; begin; select 1 / 0",
			err:  "division by zero",
			want: "ambiguous failed traced event",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			trace := newInfra7302Trace()
			trace.record(nil, "begin", nil, false, nil)
			var err error
			if tc.err != "" {
				err = errors.New(tc.err)
			}
			trace.record(nil, tc.sql, tc.args, tc.batch, err)
			target := trace.record(nil, "select 1", nil, false, nil)
			reading := trace.explain(context.Background(), nil, target, false)
			if !strings.HasPrefix(reading.Error, "trace settings:") || !strings.Contains(reading.Error, tc.want) {
				t.Fatalf("unreadable setting error = %q, want %q", reading.Error, tc.want)
			}
		})
	}
}

func TestInfra7302TraceReplayPostgres(t *testing.T) {
	dsn := os.Getenv("LEGION_TEST_PG_DSN")
	if dsn == "" {
		t.Fatal("LEGION_TEST_PG_DSN must name an isolated test database")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	config, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal("parse isolated test configuration")
	}
	config.MinConns, config.MaxConns = 0, 1
	config.ConnConfig.RuntimeParams["enable_seqscan"] = "on"
	config.ConnConfig.RuntimeParams["enable_bitmapscan"] = "on"
	config.ConnConfig.RuntimeParams["enable_sort"] = "on"
	config.ConnConfig.RuntimeParams["application_name"] = "trace-proof-baseline"
	config.ConnConfig.RuntimeParams["lock_timeout"] = "0"
	replay, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal("open isolated replay pool")
	}
	defer replay.Close()
	exporter, err := pgx.ConnectConfig(ctx, config.ConnConfig.Copy())
	if err != nil {
		t.Fatal("open isolated snapshot exporter")
	}
	defer func() { _ = exporter.Close(context.WithoutCancel(ctx)) }()
	if _, err := exporter.Exec(ctx, "begin isolation level repeatable read read only"); err != nil {
		t.Fatal(err)
	}
	var snapshot string
	if err := exporter.QueryRow(ctx, "select pg_export_snapshot()").Scan(&snapshot); err != nil {
		t.Fatal(err)
	}
	trace := newInfra7302Trace()
	trace.setLabel("database-proof")
	sourceConfig := config.ConnConfig.Copy()
	sourceConfig.Tracer = trace
	source, err := pgx.ConnectConfig(ctx, sourceConfig)
	if err != nil {
		t.Fatal("open isolated traced connection")
	}
	defer func() { _ = source.Close(context.WithoutCancel(ctx)) }()
	opening := "begin isolation level repeatable read read only; set transaction snapshot " + store.QuoteLiteral(snapshot) + "; set local enable_seqscan = off; set local application_name = 'open;value'; set local lock_timeout = '25ms'"
	if _, err := source.Exec(ctx, opening); err != nil {
		t.Fatal(err)
	}
	batch := new(pgx.Batch)
	batch.Queue("set local enable_sort = off")
	batch.Queue("select set_config('enable_bitmapscan', $1, true)", "off")
	if err := source.SendBatch(ctx, batch).Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := source.Exec(ctx, "/* ; */ set local enable_bitmapscan = on; -- ;\nselect set_config('application_name', $tag$quoted;value$tag$, true)"); err != nil {
		t.Fatal(err)
	}
	if _, err := source.Exec(ctx, "select $1::text; select set_config('application_name', $3::text || $3::text, true); select set_config('lock_timeout', $2::text, true)", pgx.QueryExecModeSimpleProtocol, "ignored", "75ms", "last;"); err != nil {
		t.Fatal(err)
	}
	const passTimeout = "select current_setting('enable_seqscan'), set_config('statement_timeout', $1, true)"
	var seqscan string
	if err := source.QueryRow(ctx, passTimeout, "5000").Scan(&seqscan, nil); err != nil {
		t.Fatal(err)
	}
	if seqscan != "off" {
		t.Fatalf("pass timeout setting read enable_seqscan = %q, want off", seqscan)
	}
	if _, err := source.Exec(ctx, "savepoint item"); err != nil {
		t.Fatal(err)
	}
	if _, err := source.Exec(ctx, "set local enable_seqscan = 'not_a_boolean'"); err == nil {
		t.Fatal("invalid enable_seqscan unexpectedly succeeded")
	}
	if _, err := source.Exec(ctx, "rollback to savepoint item; release savepoint item"); err != nil {
		t.Fatal(err)
	}
	if _, err := source.Exec(ctx, "savepoint meaning_item"); err != nil {
		t.Fatal(err)
	}
	rolledBack := new(pgx.Batch)
	rolledBack.Queue("select set_config('enable_sort', $1, true)", "on")
	rolledBack.Queue("select set_config('application_name', $1, true)", "rolled-back")
	rolledBack.Queue("select set_config('lock_timeout', $1, true)", "5s")
	if err := source.SendBatch(ctx, rolledBack).Close(); err != nil {
		t.Fatal(err)
	}
	var scopedSort, scopedName, scopedLock string
	if err := source.QueryRow(ctx, "select current_setting('enable_sort'), current_setting('application_name'), current_setting('lock_timeout')").
		Scan(&scopedSort, &scopedName, &scopedLock); err != nil {
		t.Fatal(err)
	}
	if scopedSort != "on" || scopedName != "rolled-back" || scopedLock != "5s" {
		t.Fatalf("successful scoped settings = %q, want %q", []string{scopedSort, scopedName, scopedLock}, []string{"on", "rolled-back", "5s"})
	}
	if _, err := source.Exec(ctx, "select 1 / 0"); err == nil {
		t.Fatal("unrelated division by zero unexpectedly succeeded")
	}
	if _, err := source.Exec(ctx, "rollback to savepoint meaning_item"); err != nil {
		t.Fatal(err)
	}
	if _, err := source.Exec(ctx, "release savepoint meaning_item"); err != nil {
		t.Fatal(err)
	}
	const sql = "select current_setting('enable_seqscan'), current_setting('enable_bitmapscan'), current_setting('enable_sort'), current_setting('application_name'), current_setting('lock_timeout'), $1::text"
	actual := make([]string, 6)
	if err := source.QueryRow(ctx, sql, "target;").Scan(&actual[0], &actual[1], &actual[2], &actual[3], &actual[4], &actual[5]); err != nil {
		t.Fatal(err)
	}
	want := []string{"off", "on", "off", "last;last;", "75ms", "target;"}
	if !slices.Equal(actual, want) {
		t.Fatalf("traced current_setting values = %q, want %q", actual, want)
	}
	var target *infra7302Event
	for _, event := range trace.labelled("database-proof") {
		if event.SQL == sql {
			target = event
		}
	}
	if target == nil {
		t.Fatal("the target was not traced")
	}
	if _, err := source.Exec(ctx, "set local enable_seqscan = on; rollback"); err != nil {
		t.Fatal(err)
	}
	if _, err := exporter.Exec(ctx, "rollback"); err != nil {
		t.Fatal(err)
	}
	reading := trace.explain(ctx, store.NewPool(replay), target, true)
	if reading.Error != "" {
		t.Fatalf("replay failed: %s", reading.Error)
	}
	if !reflect.DeepEqual(reading.Rows, [][]string{want}) {
		t.Fatalf("replayed current_setting values = %q, want %q", reading.Rows, [][]string{want})
	}
	if len(reading.Plan) == 0 {
		t.Fatal("replay produced no EXPLAIN plan")
	}
	var baseline string
	if err := replay.QueryRow(ctx, "select current_setting('enable_seqscan')").Scan(&baseline); err != nil {
		t.Fatal(err)
	}
	if baseline != "on" {
		t.Fatalf("replay transaction leaked enable_seqscan = %q", baseline)
	}
	for _, tc := range []struct {
		name  string
		steps []string
		want  string
	}{
		{
			name: "nested rollback restores parent setting",
			steps: []string{
				`savepoint "outer;scope"`,
				"set local application_name = 'outer'",
				"savepoint inner_scope",
				"set local application_name = 'inner'",
				"rollback work to savepoint inner_scope",
				"release savepoint inner_scope",
			},
			want: "outer",
		},
		{
			name: "outer rollback removes nested settings",
			steps: []string{
				"savepoint outer_scope",
				"set local application_name = 'outer'",
				"savepoint inner_scope",
				"set local application_name = 'inner'",
				"rollback to outer_scope",
				"release outer_scope",
			},
			want: "root",
		},
		{
			name: "released savepoint retains setting",
			steps: []string{
				"savepoint item",
				"set local application_name = 'released'",
				"release savepoint item",
			},
			want: "released",
		},
		{
			name: "released nested setting rolls back with parent",
			steps: []string{
				"savepoint outer_scope",
				"set local application_name = 'outer'",
				"savepoint inner_scope",
				"set local application_name = 'released'",
				"release inner_scope",
				"rollback to outer_scope",
				"release outer_scope",
			},
			want: "root",
		},
		{
			name: "duplicate name selects newest scope",
			steps: []string{
				"savepoint item",
				"set local application_name = 'older'",
				"savepoint item",
				"set local application_name = 'newer'",
				"rollback to item",
			},
			want: "older",
		},
		{
			name: "release duplicate exposes older scope",
			steps: []string{
				"savepoint item",
				"set local application_name = 'older'",
				"savepoint item",
				"set local application_name = 'newer'",
				"release item",
				"rollback to item",
				"release item",
			},
			want: "root",
		},
		{
			name: "repeated rollback reuses scope",
			steps: []string{
				"savepoint item",
				"set local application_name = 'first'",
				"rollback to item",
				"set local application_name = 'second'",
				"rollback to item",
				"release item",
			},
			want: "root",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			trace.setLabel(tc.name)
			if _, err := source.Exec(ctx, "begin; set local application_name = 'root'"); err != nil {
				t.Fatal(err)
			}
			defer func() { _, _ = source.Exec(context.WithoutCancel(ctx), "rollback") }()
			for _, sql := range tc.steps {
				if _, err := source.Exec(ctx, sql); err != nil {
					t.Fatalf("source %q: %v", sql, err)
				}
			}
			const sql = "select current_setting('application_name')"
			var actual string
			if err := source.QueryRow(ctx, sql).Scan(&actual); err != nil {
				t.Fatal(err)
			}
			if actual != tc.want {
				t.Fatalf("source application_name = %q, want %q", actual, tc.want)
			}
			var target *infra7302Event
			for _, event := range trace.labelled(tc.name) {
				if event.SQL == sql {
					target = event
				}
			}
			if target == nil {
				t.Fatal("the savepoint target was not traced")
			}
			if _, err := source.Exec(ctx, "rollback"); err != nil {
				t.Fatal(err)
			}
			reading := trace.explain(ctx, store.NewPool(replay), target, true)
			if reading.Error != "" {
				t.Fatalf("savepoint replay failed: %s", reading.Error)
			}
			if !reflect.DeepEqual(reading.Rows, [][]string{{tc.want}}) {
				t.Fatalf("replayed savepoint state = %q, want %q", reading.Rows, tc.want)
			}
			if len(reading.Plan) == 0 {
				t.Fatal("savepoint replay produced no EXPLAIN plan")
			}
		})
	}
	for _, tc := range []struct {
		name   string
		events []infra7302Event
		prefix string
	}{
		{
			name:   "unknown rollback scope refused",
			events: []infra7302Event{{SQL: "rollback to savepoint missing"}},
			prefix: "replay ",
		},
		{
			name:   "unknown release scope refused",
			events: []infra7302Event{{SQL: "release savepoint missing"}},
			prefix: "replay ",
		},
		{
			name: "released scope refused",
			events: []infra7302Event{
				{SQL: "savepoint item"},
				{SQL: "release item"},
				{SQL: "rollback to item"},
			},
			prefix: "replay ",
		},
		{
			name: "discarded nested scope refused",
			events: []infra7302Event{
				{SQL: "savepoint outer_scope"},
				{SQL: "savepoint inner_scope"},
				{SQL: "rollback to outer_scope"},
				{SQL: "release inner_scope"},
			},
			prefix: "replay ",
		},
		{
			name: "failed combined setting history refused",
			events: []infra7302Event{
				{SQL: "savepoint item"},
				{SQL: "set local application_name = 'ambiguous'; select 1 / 0", Err: "division by zero"},
				{SQL: "rollback to item"},
				{SQL: "release item"},
			},
			prefix: "trace settings:",
		},
		{
			name: "failed combined boundary history refused",
			events: []infra7302Event{
				{SQL: "commit; begin; set local application_name = 'ambiguous'; select 1 / 0", Err: "division by zero"},
			},
			prefix: "trace settings:",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			trace := newInfra7302Trace()
			trace.record(nil, "begin; set local application_name = 'root'", nil, false, nil)
			for _, event := range tc.events {
				var err error
				if event.Err != "" {
					err = errors.New(event.Err)
				}
				trace.record(nil, event.SQL, event.Args, event.Batch, err)
			}
			target := trace.record(nil, "select current_setting('application_name')", nil, false, nil)
			reading := trace.explain(ctx, store.NewPool(replay), target, true)
			if !strings.HasPrefix(reading.Error, tc.prefix) {
				t.Fatalf("untrusted history error = %q, want prefix %q", reading.Error, tc.prefix)
			}
			if len(reading.Plan) != 0 || len(reading.Rows) != 0 {
				t.Fatalf("untrusted history produced plan or rows: %#v", reading)
			}
		})
	}
}
