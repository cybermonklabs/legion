package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// sourcedRow is a row that names the item it comes from. Its insert takes the place of its item as $1.
type sourcedRow struct {
	name, table  string
	insert, held string
	// link says that a reader of every project reads the row while its item is not found.
	link bool
}

const (
	lateID      = `('7b000000-0000-4000-8000-' || lpad($1::int::text, 12, '0'))`
	lateComment = `('7c000000-0000-4000-8000-' || lpad($1::int::text, 12, '0'))`
	lateNode    = `('late-' || $1::int)`
	lateIssue   = `('HIDE-' || $1::int)`
)

var sourcedRows = []sourcedRow{
	{name: "a reference from a comment", table: "refs", link: true,
		insert: `insert into refs (from_kind, from_id, to_kind, to_id) values ('comment', ` + lateComment + `, 'issue', 'OPEN-1')`,
		held:   `t.from_kind = 'comment' and t.from_id = ` + lateComment},
	{name: "a reference from an issue", table: "refs",
		insert: `insert into refs (from_kind, from_id, to_kind, to_id) values ('issue', ` + lateIssue + `, 'issue', 'OPEN-1')`,
		held:   `t.from_kind = 'issue' and t.from_id = ` + lateIssue},
	{name: "a reference that quotes a document", table: "refs",
		insert: `insert into refs (from_kind, from_id, to_kind, to_id, excerpt_text) values ('artifact', ` + lateID + `, 'issue', 'OPEN-1', 'a quoted word')`,
		held:   `t.from_kind = 'artifact' and t.from_id = ` + lateID},
	{name: "a relation of a node", table: "graph_tuples", link: true,
		insert: `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			values ('risk', ` + lateNode + `, 'mentions', 'issue', 'OPEN-1', now(), '{"kind":"user","id":"carol"}', 0)`,
		held: `t.from_id = ` + lateNode + ` and t.to_kind <> 'value'`},
	{name: "a value of a node", table: "graph_tuples",
		insert: `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			values ('risk', ` + lateNode + `, 'status', 'value', 'a value', now(), '{"kind":"user","id":"carol"}', 0)`,
		held: `t.from_id = ` + lateNode + ` and t.to_kind = 'value'`},
	{name: "a relation of a priority", table: "priority_tuples", link: true,
		insert: `insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			values ('issue', ` + lateIssue + `, 'blocks', 'issue', 'OPEN-1', now(), '{"kind":"user","id":"carol"}', 0)`,
		held: `t.from_id = ` + lateIssue + ` and t.to_kind <> 'value'`},
	{name: "a value of a priority", table: "priority_tuples",
		insert: `insert into priority_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			values ('issue', ` + lateIssue + `, 'status', 'value', 'a value', now(), '{"kind":"user","id":"carol"}', 0)`,
		held: `t.from_id = ` + lateIssue + ` and t.to_kind = 'value'`},
	{name: "a window of a comment", table: "embeddings",
		insert: `insert into embeddings (kind, id, text_snapshot, content_hash) values ('comment_block', 'comment/' || ` + lateComment + ` || '#w1', 'a word', 'hash')`,
		held:   `t.kind = 'comment_block' and t.id = 'comment/' || ` + lateComment + ` || '#w1'`},
	{name: "the state of a comment's windows", table: "embedding_window_states",
		insert: `insert into embedding_window_states (kind, owner_key, block_state) values ('comment_block', 'comment/' || ` + lateComment + `, 'a state')`,
		held:   `t.kind = 'comment_block' and t.owner_key = 'comment/' || ` + lateComment},
	{name: "a searched text of a comment", table: "search_text_versions",
		insert: `insert into search_text_versions (kind, id, project_key, event_id, event_seq, started_at, body, body_from, search)
			values ('comment', ` + lateComment + `, coalesce((select i.project_key from comments c join issues i on i.key = c.issue_key where c.id::text = ` + lateComment + `), ''),
				1, 1, now(), 'a word', 'event', to_tsvector('english', 'a word'))`,
		held: `t.kind = 'comment' and t.id = ` + lateComment + ` and t.event_id = 1`},
}

var sourceItems = []string{
	`insert into issues (key, project_key, number, title, rank, created_by) values (` + lateIssue + `, 'HIDE', $1::int, 'Late', 'V' || $1::int, '{"kind":"user","id":"dave"}')`,
	`insert into artifacts (id, project_key, slug, name, kind, created_by) values (` + lateID + `::uuid, 'HIDE', ` + lateNode + `, 'Late', 'doc', '{"kind":"user","id":"dave"}')`,
	`insert into graph_nodes (kind, id, supertag, project_key, visibility, state, made_at, made_by, source_event)
		values ('risk', ` + lateNode + `, 'risk', 'HIDE', 'project', 'live', now(), '{"kind":"user","id":"dave"}', 0)`,
	`insert into comments (id, issue_key, author, body) values (` + lateComment + `::uuid, ` + lateIssue + `, '{"kind":"user","id":"dave"}', 'a word')`,
}

func openSourcedStore(t *testing.T) *Store {
	t.Helper()
	database := openTestStore(t)
	changeRow(t, database, `insert into projects (key, name, default_assignee, visibility, owner) values
		('OPEN', 'Open', 'carol', 'public', null), ('HIDE', 'Hidden', 'dave', 'private', 'dave@example.com')`)
	changeRow(t, database, `insert into issues (key, project_key, number, title, rank, created_by) values ('OPEN-1', 'OPEN', 1, 'Target', 'U', '{"kind":"user","id":"carol"}')`)
	return database
}

func writeItems(t *testing.T, tx pgx.Tx, place int) {
	t.Helper()
	for _, statement := range sourceItems {
		if _, err := tx.Exec(t.Context(), statement, place); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}

func writeSourcedRows(t *testing.T, tx pgx.Tx, place int) {
	t.Helper()
	for _, row := range sourcedRows {
		if _, err := tx.Exec(t.Context(), row.insert, place); err != nil {
			t.Fatalf("write %s: %v", row.name, err)
		}
	}
}

func inOneTransaction(t *testing.T, database *Store, steps ...func(pgx.Tx)) {
	t.Helper()
	if err := pgx.BeginFunc(context.Background(), database.Pool, func(tx pgx.Tx) error {
		for _, step := range steps {
			step(tx)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func (row sourcedRow) keys(t *testing.T, database *Store, place int) string {
	t.Helper()
	columns, _ := rowSecurityStoredProtection(t, database, row.table)
	for index, column := range columns {
		columns[index] = fmt.Sprintf("'%s=' || coalesce(t.%s::text, 'null')", column, pgx.Identifier{column}.Sanitize())
	}
	var keys string
	if err := database.Pool.QueryRow(t.Context(), `select concat_ws(' ', `+strings.Join(columns, ", ")+`) from `+row.table+` t where `+row.held, place).Scan(&keys); err != nil {
		t.Fatalf("read the keys of %s at place %d: %v", row.name, place, err)
	}
	return keys
}

func (row sourcedRow) stampAgain(t *testing.T, database *Store, place int) {
	t.Helper()
	key := pgx.Identifier{RowSecurityClasses[row.table].KeyColumn()}.Sanitize()
	changeRow(t, database, `update `+row.table+` t set `+key+` = t.`+key+` where `+row.held, place)
}

// withoutTriggers stores what no trigger of the table answers for.
func (row sourcedRow) withoutTriggers(t *testing.T, database *Store, set string, place int) {
	t.Helper()
	inOneTransaction(t, database, func(tx pgx.Tx) {
		for _, statement := range []string{`alter table ` + row.table + ` disable trigger user`, `update ` + row.table + ` t set ` + set + ` where ` + row.held, `alter table ` + row.table + ` enable trigger user`} {
			var args []any
			if strings.HasPrefix(statement, "update") {
				args = []any{place}
			}
			if _, err := tx.Exec(t.Context(), statement, args...); err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
		}
	})
}

func rowOfTable(t *testing.T, table string, link bool) sourcedRow {
	t.Helper()
	index := slices.IndexFunc(sourcedRows, func(row sourcedRow) bool { return row.table == table && row.link == link })
	if index < 0 {
		t.Fatalf("sourcedRows holds no row of %s with link=%t", table, link)
	}
	return sourcedRows[index]
}

// TestAStampLeavesTheKeysThatAreStillRight stamps a row whose item is still missing, and a value whose node has moved.
func TestAStampLeavesTheKeysThatAreStillRight(t *testing.T) {
	t.Parallel()
	database := openSourcedStore(t)
	inOneTransaction(t, database, func(tx pgx.Tx) { writeItems(t, tx, 1); writeSourcedRows(t, tx, 1); writeSourcedRows(t, tx, 2) })
	for _, row := range sourcedRows {
		before := row.keys(t, database, 2)
		row.stampAgain(t, database, 2)
		if keys := row.keys(t, database, 2); keys != before {
			t.Errorf("a second stamp of %s, whose item is still missing, changes its keys from\n%s\nto\n%s", row.name, before, keys)
		}
		if row.keys(t, database, 1) == before {
			t.Errorf("control: %s has the same keys with its item and without it: %s", row.name, before)
		}
	}
	value := rowOfTable(t, "graph_tuples", false)
	before := value.keys(t, database, 1)
	inOneTransaction(t, database, func(tx pgx.Tx) {
		if _, err := tx.Exec(t.Context(), `alter table graph_nodes disable trigger user; update graph_nodes set subject_project = 'OPEN' where id = 'late-1'; alter table graph_nodes enable trigger user`); err != nil {
			t.Fatal(err)
		}
	})
	value.stampAgain(t, database, 1)
	if keys := value.keys(t, database, 1); keys != before {
		t.Errorf("a second stamp of %s takes the project that its node has moved to: %s, want the copied keys %s", value.name, keys, before)
	}
}
