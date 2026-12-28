package store

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testwait"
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
	seedSourcedProjects(t, database)
	return database
}

func seedSourcedProjects(t *testing.T, database *Store) {
	t.Helper()
	changeRow(t, database, `insert into projects (key, name, default_assignee, visibility, owner) values
		('OPEN', 'Open', 'carol', 'public', null), ('HIDE', 'Hidden', 'dave', 'private', 'dave@example.com')`)
	changeRow(t, database, `insert into issues (key, project_key, number, title, rank, created_by) values ('OPEN-1', 'OPEN', 1, 'Target', 'U', '{"kind":"user","id":"carol"}')`)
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

func (row sourcedRow) read(t *testing.T, database *Store, viewer Viewer, place int) (held bool) {
	t.Helper()
	readAsRequest(t, database, viewer, func(tx pgx.Tx) {
		if err := tx.QueryRow(t.Context(), `select exists (select from `+row.table+` t where `+row.held+`)`, place).Scan(&held); err != nil {
			t.Fatalf("read %s: %v", row.name, err)
		}
	})
	return held
}

func readAsRequest(t *testing.T, database *Store, viewer Viewer, read func(pgx.Tx)) {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if err := SetViewer(t.Context(), tx, viewer); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), "set local role dispatch_app"); err != nil {
		t.Fatal(err)
	}
	read(tx)
}

var (
	readsEveryProject = Viewer{Person: "gina", Sees: []string{"HIDE", "OPEN"}, EveryProject: true, Open: true}
	readsBothProjects = Viewer{Person: "dave", Sees: []string{"HIDE", "OPEN"}, Open: true}
	readsOpenAlone    = Viewer{Person: "erin", Sees: []string{"OPEN"}, Open: true}
	limitedToOpen     = Viewer{Person: "frank", Sees: []string{"OPEN"}}
)

func rowOfTable(t *testing.T, table string, link bool) sourcedRow {
	t.Helper()
	index := slices.IndexFunc(sourcedRows, func(row sourcedRow) bool { return row.table == table && row.link == link })
	if index < 0 {
		t.Fatalf("sourcedRows holds no row of %s with link=%t", table, link)
	}
	return sourcedRows[index]
}

// TestARowWithoutItsItemIsReadByWhoSeesEveryProjectOrByNobody: a link says only that two items were connected, so a
// reader of every project reads it. A row that holds words of its item is read by nobody.
func TestARowWithoutItsItemIsReadByWhoSeesEveryProjectOrByNobody(t *testing.T) {
	t.Parallel()
	database := openSourcedStore(t)
	inOneTransaction(t, database, func(tx pgx.Tx) { writeSourcedRows(t, tx, 2) })
	for _, row := range sourcedRows {
		for name, reader := range map[string]struct {
			viewer Viewer
			reads  bool
		}{
			"a reader of every project":                {readsEveryProject, row.link},
			"a full member of the two projects":        {readsBothProjects, false},
			"a full member outside the hidden project": {readsOpenAlone, false},
			"a limited member":                         {limitedToOpen, false},
		} {
			if reads := row.read(t, database, reader.viewer, 2); reads != reader.reads {
				t.Errorf("%s reads %s without its item: %t, want %t (keys %s)", name, row.name, reads, reader.reads, row.keys(t, database, 2))
			}
		}
	}
	window := rowOfTable(t, "embeddings", false)
	window.withoutTriggers(t, database, `target_project_keys = array['`+EveryProjectTarget+`']`, 2)
	if !window.read(t, database, readsEveryProject, 2) {
		t.Errorf("control: a reader of every project does not read %s that holds the marker of a link", window.name)
	}
}

// TestARowWrittenBeforeItsItemTakesTheItemsKeysAtItsNextStamp: the marker of a lost item stops being right when the item
// comes, and then it is a wrong key like any other.
func TestARowWrittenBeforeItsItemTakesTheItemsKeysAtItsNextStamp(t *testing.T) {
	t.Parallel()
	database := openSourcedStore(t)
	items := func(place int) func(pgx.Tx) { return func(tx pgx.Tx) { writeItems(t, tx, place) } }
	rows := func(place int) func(pgx.Tx) { return func(tx pgx.Tx) { writeSourcedRows(t, tx, place) } }
	const first, twoTransactions, oneTransaction, unmarked = 1, 2, 3, 4
	inOneTransaction(t, database, items(first), rows(first))
	inOneTransaction(t, database, rows(twoTransactions))
	inOneTransaction(t, database, items(twoTransactions))
	inOneTransaction(t, database, rows(oneTransaction), items(oneTransaction))
	inOneTransaction(t, database, rows(unmarked), items(unmarked))
	for _, row := range sourcedRows {
		want := row.keys(t, database, first)
		for name, place := range map[string]int{"two transactions": twoTransactions, "one transaction": oneTransaction} {
			row.stampAgain(t, database, place)
			if keys := row.keys(t, database, place); keys != want {
				t.Errorf("%s, written before its item in %s and stamped again, has the keys\n%s\nwant those of a row written after its item\n%s", row.name, name, keys, want)
			}
			if row.read(t, database, readsOpenAlone, place) || !row.read(t, database, readsBothProjects, place) {
				t.Errorf("%s, written before its item in %s and stamped again: a full member outside the hidden project reads it: %t, want false, and one inside: %t, want true",
					row.name, name, row.read(t, database, readsOpenAlone, place), row.read(t, database, readsBothProjects, place))
			}
		}
	}
	value := rowOfTable(t, "graph_tuples", false)
	value.withoutTriggers(t, database, `target_project_keys = '{}'`, unmarked)
	value.stampAgain(t, database, unmarked)
	if keys := value.keys(t, database, unmarked); keys == value.keys(t, database, first) || !value.read(t, database, readsOpenAlone, unmarked) {
		t.Errorf("control: %s whose marker is gone takes the keys of its item at a second stamp, so this test cannot see a lost marker: %s", value.name, keys)
	}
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

func fillFirstStepOf(t *testing.T, database *Store, table string) {
	t.Helper()
	fills := rowSecurityKeyFills()
	of := fills[slices.IndexFunc(fills, func(fill keyFill) bool { return fill.table == table })]
	if err := database.fillTable(testwait.Context(t), discardLog, RowSecurityClasses, of); err != nil {
		t.Fatalf("fill the keys of %s: %v", table, err)
	}
}

// TestTheKeyFillCountsTheLinksWithoutTheirSource fills rows of three kinds: with an item, written before an item that has
// come since, and without one.
func TestTheKeyFillCountsTheLinksWithoutTheirSource(t *testing.T) {
	t.Parallel()
	database := openSourcedStore(t)
	const standing, come = 1, 2
	lost := []int{3, 4, 5}
	inOneTransaction(t, database, func(tx pgx.Tx) {
		writeItems(t, tx, standing)
		for _, place := range append([]int{standing, come}, lost...) {
			writeSourcedRows(t, tx, place)
		}
		writeItems(t, tx, come)
	})
	// The nodes that the migrations store give their tuples their keys.
	fillFirstStepOf(t, database, "graph_nodes")
	for _, table := range sourcedLinks {
		rows, unkeyed := 0, []string{}
		_, added := rowSecurityStoredProtection(t, database, table)
		for _, column := range added {
			unkeyed = append(unkeyed, pgx.Identifier{column}.Sanitize()+" = null")
		}
		for _, row := range sourcedRows {
			if row.table == table {
				rows++
				row.withoutTriggers(t, database, strings.Join(unkeyed, ", "), lost[0])
			}
		}
		fillFirstStepOf(t, database, table)
		var unsourced int
		if err := database.Pool.QueryRow(t.Context(), `select unsourced from key_fills where table_name = $1 and done_at is not null`, table).Scan(&unsourced); err != nil {
			t.Fatalf("read the count of %s: %v", table, err)
		}
		if want := rows * len(lost); unsourced != want {
			t.Errorf("the fill of %s counts %d rows without their source, want %d", table, unsourced, want)
		}
		for _, row := range sourcedRows {
			if row.table == table && row.keys(t, database, come) != row.keys(t, database, standing) {
				t.Errorf("after the fill %s, whose item came after it, has the keys\n%s\nwant\n%s", row.name, row.keys(t, database, come), row.keys(t, database, standing))
			}
		}
	}
	requireRowSecurityExpectedKeys(t, database, sourcedLinks)
}

// TestTheCountOfLinksWithoutTheirSourceReadsItsBlocksAlone runs the statement that the fill sends. The fill adds up what it
// answers for each batch of blocks, inside the time that a batch has. The control lets the condition's second half out of
// the batch.
func TestTheCountOfLinksWithoutTheirSourceReadsItsBlocksAlone(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	sent := &sentStatements{}
	database := openTestStoreWithPool(t, func(config *pgxpool.Config) { config.ConnConfig.Tracer = sent })
	seedSourcedProjects(t, database)
	inOneTransaction(t, database, func(tx pgx.Tx) { writeSourcedRows(t, tx, 1) })
	fillFirstStepOf(t, database, "graph_nodes")
	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Release()
	for _, table := range sourcedLinks {
		links := 0
		for _, row := range sourcedRows {
			if row.table == table {
				links++
			}
		}
		fillFirstStepOf(t, database, table)
		count := sent.beginningWith(`select count(*) from "public"."` + table + `" t`)
		if count == "" {
			t.Fatalf("the fill of %s sends no count of its links without their source", table)
		}
		for _, blocks := range []struct {
			first, past string
			want        int
		}{{"(0,0)", "(1000000,0)", links}, {"(1000000,0)", "(1000064,0)", 0}} {
			var found int
			if err := connection.QueryRow(ctx, count, blocks.first, blocks.past).Scan(&found); err != nil {
				t.Fatalf("count the links of %s from %s to %s: %v", table, blocks.first, blocks.past, err)
			}
			if found != blocks.want {
				t.Errorf("the count of %s from %s to %s finds %d links without their source, want %d", table, blocks.first, blocks.past, found, blocks.want)
			}
		}
		batch := []string{"'(0,0)'", fmt.Sprintf("'(%d,0)'", keyFillBlocks)}
		readsMore := func(name, statement string) (bool, string) {
			t.Helper()
			plan := explaintest.GenericPlan(t, ctx, connection.Conn(), name+"_"+table, statement, []string{"tid", "tid"}, batch)
			var scans []string
			for _, node := range explaintest.Nodes(t, plan) {
				if node.Relation == table {
					scans = append(scans, node.Type)
				}
			}
			return !slices.Equal(scans, []string{"Tid Range Scan"}), explaintest.Outline(t, plan)
		}
		if more, plan := readsMore("count", count); more {
			t.Errorf("the count of %s reads more than the blocks of its batch:\n%s", table, plan)
		}
		condition := RowSecurityClasses[table].keepsOwnMarker()
		control := strings.Replace(count, "("+condition+")", condition, 1)
		if control == count {
			t.Errorf("control: the count of %s does not hold its whole condition in parentheses:\n%s", table, count)
			continue
		}
		if more, plan := readsMore("control", control); !more {
			t.Errorf("control: the count of %s without its parentheses reads its batch alone, so this check cannot tell:\n%s", table, plan)
		}
	}
}
