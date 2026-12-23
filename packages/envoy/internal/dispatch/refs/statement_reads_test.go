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

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// The helpers below read one of this package's statements the way a plan test reads it: as the
// function sent it, text and arguments (statementRecorder), over a fixture written in bulk so the
// planner plans it from real sizes (loadFixture), and by the plan it ran under (explainAnalyzed).

// recordedStatement is one statement a statementRecorder passed on, its text and the arguments
// it bound, as the caller sent them.
type recordedStatement struct {
	sql  string
	args []any
}

// statementRecorder forwards each statement and records it in order, so a test can run the
// function's own statement again for its rows or its plan.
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

// copyText writes rows into columns of table in one COPY of the text format, on tx's connection,
// and fails the test unless every row landed. The text format takes each value as its column's
// type reads its text, so a uuid, a jsonb document, an array or a time is written the way SQL
// writes it, and a fixture needs no Go type for any of them.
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
	tag, err := tx.Conn().PgConn().CopyFrom(context.Background(), strings.NewReader(data.String()),
		"copy "+table+" ("+strings.Join(columns, ", ")+") from stdin")
	if err != nil {
		t.Fatalf("copy %d rows into %s: %v", len(rows), table, err)
	}
	if tag.RowsAffected() != int64(len(rows)) {
		t.Fatalf("%d of %d rows landed in %s", tag.RowsAffected(), len(rows), table)
	}
}

// copyTextEscapes are the characters the text format of COPY reads as the end of a value or a
// row, each written as the escape it reads back.
var copyTextEscapes = strings.NewReplacer(`\`, `\\`, "\t", `\t`, "\n", `\n`, "\r", `\r`)

// copyTextValue is value as the text format of COPY writes it: nil, and a nil pointer, are SQL
// null, and a time is written with its microseconds, the precision Postgres keeps.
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

// copyTable is one table a bulk fixture writes and the columns its rows carry.
type copyTable struct {
	name    string
	columns []string
}

// loadFixture writes a fixture in bulk: in one transaction, it turns off every user trigger of
// tables, copies each table's rows (copyText) in the order of tables, each after every table its
// foreign keys name, turns the triggers on again and commits, then analyzes every table of
// tables, so the planner plans from the tables' real sizes. The triggers are on again before the
// commit, so no other session sees them off, as testdata/coverage_corpus.sql of embedqueue loads
// its corpus; one test login owns every table, so it may turn them off. They write the search
// vectors, the owed queues, the user threads, the watermarks and the embeddings, which no read
// of these tests reads, and they were most of a load's time. artifacts_ref_key is one of them, so
// a fixture writes each document's ref_key itself, and artifact_versions_version_count_insert is
// another, so it stores each document's count of versions in artifact_version_counts itself.
// messages_mirror is one too, so it carries the messages it copies to the comments with the same
// ids itself (carryMessages), as the copy migration and the mirror do for every stored message.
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
	setUserTriggers(t, tx, true, names...)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the fixture: %v", err)
	}
	if _, err := pool.Exec(ctx, "analyze "+strings.Join(names, ", ")); err != nil {
		t.Fatalf("analyze the fixture: %v", err)
	}
}

// carryMessagesStatements write, one statement for each table, the comment side the mirror writes
// for the messages a bulk fixture copies, columns as the mirror functions write them
// (migration 20261223091100): each message's comment, its blocks, its block state at the carry's
// revision 1, and, for a message on an issue, its block links and its refs rows. They are set
// statements because mirror_carry_message runs some fifteen statements for each message, which
// for the ten thousand of the one-hop fixture is most of its load. They leave out
// comment_block_texts_owed, the queue of the texts arm, which no read of these tests reads, so a
// carried block reads the body's split (commentBlockTexts).
var carryMessagesStatements = []struct{ what, sql string }{
	{"comments", `
		with recursive heads (id, head) as (
			select id, id from messages where in_reply_to is null
			union all
			select m.id, h.head from messages m join heads h on m.in_reply_to = h.id
		)
		insert into comments (id, issue_key, author, body, created_at, answers, reply_to, direct_session_id, carried_role,
		                      broadcast_id, broadcast_position, replies_to_block, edited_at, deleted_at, deleted_by,
		                      replies_to_quote, replies_to_occurrence, moved)
		select m.id, m.issue_key, m.author, m.body, m.created_at, m.in_reply_to, nullif(h.head, m.id),
		       mirror_message_owner(coalesce(h.head, m.id)), mirror_message_carried_role(coalesce(h.head, m.id)),
		       m.broadcast_id, m.broadcast_position, regexp_replace(m.replies_to_block, '^message/', 'comment/'),
		       m.edited_at, m.deleted_at, m.deleted_by, m.replies_to_quote, m.replies_to_occurrence, true
		from messages m left join heads h on h.id = m.id`},
	{"comment_blocks", `
		insert into comment_blocks (comment_id, block_id, node_id, position, type, text_sha256, excerpt, created_at, made_at,
		                            changed_revision, changed_at, removed_at)
		select b.message_id, b.block_id, regexp_replace(b.node_id, '^message/', 'comment/'), b.position, b.type,
		       b.text_sha256, b.excerpt, b.created_at, b.made_at, 1, b.changed_at, b.removed_at
		from message_blocks b`},
	{"comment_block_state", `
		insert into comment_block_state (comment_id, revision, next_block)
		select b.message_id, 1, max(coalesce(substring(b.block_id from '^b([0-9]+)$')::integer, 0)) + 1
		from message_blocks b group by b.message_id`},
	{"comment_block_refs", `
		insert into comment_block_refs (comment_id, block_id, from_node, to_kind, to_id, kind, created_at, source_seq)
		select r.message_id, r.block_id, regexp_replace(r.from_node, '^message/', 'comment/'), r.to_kind, r.to_id, r.kind,
		       r.created_at, r.source_seq
		from message_block_refs r join messages m on m.id = r.message_id where m.issue_key is not null`},
	{"refs", `
		insert into refs (from_kind, from_id, to_kind, to_id, kind, created_at, source_seq, excerpt_block_id, excerpt_text,
		                  excerpt_version)
		select 'comment', r.from_id, r.to_kind, r.to_id, r.kind, r.created_at, r.source_seq, r.excerpt_block_id,
		       r.excerpt_text, r.excerpt_version
		from refs r join messages m on m.id::text = r.from_id where r.from_kind = 'message' and m.issue_key is not null`},
}

// carryMessages runs carryMessagesStatements in tx under the mirror's guard, which keeps each
// comment-side write from carrying back to the message side.
func carryMessages(t testing.TB, tx pgx.Tx) {
	t.Helper()
	ctx := context.Background()
	if _, err := tx.Exec(ctx, `select set_config('dispatch.mirroring', 'on', true)`); err != nil {
		t.Fatalf("set the mirror's guard: %v", err)
	}
	for _, statement := range carryMessagesStatements {
		if _, err := tx.Exec(ctx, statement.sql); err != nil {
			t.Fatalf("carry the fixture's messages to %s: %v", statement.what, err)
		}
	}
}

// setUserTriggers turns every user trigger of each of tables on, or off, in tx, in the order of
// tables, as loadFixture does around its copies.
func setUserTriggers(t testing.TB, tx pgx.Tx, on bool, tables ...string) {
	t.Helper()
	action, state := "disable", "off"
	if on {
		action, state = "enable", "on"
	}
	for _, table := range tables {
		if _, err := tx.Exec(context.Background(), "alter table "+table+" "+action+" trigger user"); err != nil {
			t.Fatalf("turn the triggers of %s %s: %v", table, state, err)
		}
	}
}

// explainAnalyzed is the plan statement ran under, from explain (analyze, format json), in a
// transaction of its own that runs each of settings first (each a `set local`) and rolls back.
func explainAnalyzed(t testing.TB, pool *store.Pool, statement recordedStatement, settings ...string) json.RawMessage {
	t.Helper()
	plan, err := explainAnalyzedWith(t, pool, "analyze, format json", statement, settings...)
	if err != nil {
		t.Fatalf("explain the statement under %v: %v\n%s", settings, err, statement.sql)
	}
	return plan
}

// explainAnalyzedWith is explainAnalyzed's plan read with the explain options given, analyze and
// format json among them, or the error the explain ended with, which it answers where
// explainAnalyzed fails the test: a statement_timeout among settings ends a statement that runs
// past it with SQLSTATE 57014.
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
