package refs

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

type recordedStatement struct {
	sql  string
	args []any
}

type statementRecorder struct {
	store.Queryer
	statements []recordedStatement
}

func (r *statementRecorder) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	r.statements = append(r.statements, recordedStatement{sql: sql, args: args})
	return r.Queryer.Query(ctx, sql, args...)
}

func (r *statementRecorder) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	r.statements = append(r.statements, recordedStatement{sql: sql, args: args})
	return r.Queryer.QueryRow(ctx, sql, args...)
}

func (r *statementRecorder) WithOwnerReads(_ context.Context, _ store.OwnerRule, read func(store.Queryer) error) error {
	return read(r)
}

func (r *statementRecorder) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	for _, queued := range batch.QueuedQueries {
		if len(queued.Arguments) > 0 && queued.SQL != store.LocalSettingSQL && !boundsAStatement(queued.SQL) {
			r.statements = append(r.statements, recordedStatement{sql: queued.SQL, args: queued.Arguments})
		}
	}
	return r.Queryer.(BatchQueryer).SendBatch(ctx, batch)
}

func boundsAStatement(sql string) bool {
	return sql == store.SaveStatementTimeout || strings.HasPrefix(sql, "select pg_catalog.set_config('statement_timeout', ")
}

func loadNodes(
	ctx context.Context, q store.Queryer, load nodeLoader, who model.Actor, kind string, byRefKey bool, scopes nodeScopes, ids []string, nodes map[[2]string]resolvedNode,
) error {
	read := &nodeRead{who: who, scopes: scopes, results: allowsResultNodes(ctx)}
	if err := load(read, kind, byRefKey, ids, nodes); err != nil {
		return err
	}
	return read.send(ctx, q)
}

func copyText(t testing.TB, tx pgx.Tx, table string, columns []string, rows [][]any) {
	t.Helper()
	if len(rows) == 0 {
		return
	}
	var data strings.Builder
	for _, row := range rows {
		if len(row) != len(columns) {
			t.Fatalf("a row of %s holds %d values for its %d columns: %v", table, len(row), len(columns), row)
		}
		for index, value := range row {
			if index > 0 {
				data.WriteByte('\t')
			}
			data.WriteString(copyTextValue(t, value))
		}
		data.WriteByte('\n')
	}
	tag, err := storetest.ConnOf(tx).PgConn().CopyFrom(context.Background(), strings.NewReader(data.String()),
		"copy "+table+" ("+strings.Join(columns, ", ")+") from stdin")
	if err != nil {
		t.Fatalf("copy %d rows into %s: %v", len(rows), table, err)
	}
	if tag.RowsAffected() != int64(len(rows)) {
		t.Fatalf("%d of %d rows landed in %s", tag.RowsAffected(), len(rows), table)
	}
}

var copyTextEscapes = strings.NewReplacer(`\`, `\\`, "\t", `\t`, "\n", `\n`, "\r", `\r`)

func copyTextValue(t testing.TB, value any) string {
	t.Helper()
	switch value := value.(type) {
	case nil:
		return `\N`
	case string:
		return copyTextEscapes.Replace(value)
	case *string:
		if value == nil {
			return `\N`
		}
		return copyTextEscapes.Replace(*value)
	case int:
		return strconv.Itoa(value)
	case *int:
		if value == nil {
			return `\N`
		}
		return strconv.Itoa(*value)
	case time.Time:
		return value.UTC().Format("2006-01-02 15:04:05.000000Z07:00")
	}
	t.Fatalf("copyText writes no value of type %T", value)
	return ""
}

type copyTable struct {
	name    string
	columns []string
}

func loadFixture(t testing.TB, pool *store.Pool, tables []copyTable, rows map[string][][]any) {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the fixture: %v", err)
	}
	defer tx.Rollback(ctx)
	names := make([]string, len(tables))
	for index, table := range tables {
		names[index] = table.name
	}
	linked := slices.ContainsFunc(names, func(name string) bool { return strings.HasSuffix(name, "refs") })
	if linked {
		names = append(names, "text_links")
	}
	setUserTriggers(t, tx, false, names...)
	for _, table := range tables {
		copyText(t, tx, table.name, table.columns, rows[table.name])
	}
	if slices.Contains(names, "artifact_versions") {
		if _, err := tx.Exec(ctx, `
			insert into artifact_version_counts as kept (artifact_id, version_count)
			select a.id, (select count(*) from artifact_versions v where v.artifact_id = a.id)
			  from artifacts a
			    on conflict (artifact_id) do update set version_count = excluded.version_count
		`); err != nil {
			t.Fatalf("store the fixture artifacts' counts of versions: %v", err)
		}
	}
	if slices.Contains(names, "messages") {
		carryMessages(t, tx)
	}
	if linked {
		if _, err := tx.Exec(ctx, refstest.TextLinksFromTheOldTables); err != nil {
			t.Fatalf("state the fixture's links in text_links: %v", err)
		}
	}
	setUserTriggers(t, tx, true, names...)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the fixture: %v", err)
	}
	if err := testdb.ExecSetupMaintenance(ctx, pool, "analyze "+strings.Join(names, ", ")); err != nil {
		t.Fatalf("analyze the fixture: %v", err)
	}
}

func carryMessages(t testing.TB, tx pgx.Tx) {
	t.Helper()
	if _, err := tx.Exec(context.Background(), `select message_comments_make(array(select id from messages))`); err != nil {
		t.Fatalf("make the comments of the fixture's messages: %v", err)
	}
}

func setUserTriggers(t testing.TB, tx pgx.Tx, on bool, tables ...string) {
	t.Helper()
	action, state := "disable", "off"
	if on {
		action, state = "enable", "on"
		if _, err := tx.Exec(context.Background(), "set constraints all immediate"); err != nil {
			t.Fatalf("check the deferred keys of the rows, which ALTER TABLE would refuse to leave pending: %v", err)
		}
	}
	for _, table := range tables {
		if _, err := tx.Exec(context.Background(), "alter table "+table+" "+action+" trigger user"); err != nil {
			t.Fatalf("turn the triggers of %s %s: %v", table, state, err)
		}
	}
}

func explainAnalyzed(t testing.TB, pool *store.Pool, statement recordedStatement, settings ...string) json.RawMessage {
	t.Helper()
	plan, err := explainAnalyzedWith(t, pool, "analyze, format json", statement, settings...)
	if err != nil {
		t.Fatalf("explain the statement under %v: %v\n%s", settings, err, statement.sql)
	}
	return plan
}

func explainAnalyzedWith(t testing.TB, pool *store.Pool, options string, statement recordedStatement, settings ...string) (json.RawMessage, error) {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the plan's transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	for _, setting := range settings {
		if _, err := tx.Exec(ctx, setting); err != nil {
			t.Fatalf("%s: %v", setting, err)
		}
	}
	var raw []byte
	if err := tx.QueryRow(ctx, "explain ("+options+") "+statement.sql, statement.args...).Scan(&raw); err != nil {
		return nil, err
	}
	return explaintest.OnePlan(t, raw), nil
}
