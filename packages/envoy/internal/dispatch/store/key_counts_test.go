package store

import (
	"flag"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

var writeKeyCounts = flag.String("write-key-counts", "", "write the statements that count wrong stored keys, and those that stamp their rows again, to this file, which psql runs in production as the tables' owner")

// storeNoKeys are the tables of the registry that no count reads, because they store no key of a project.
var storeNoKeys = []string{"delivery_session_group_members", "delivery_session_groups", "merge_bot_groups", "merge_bot_queue_reads"}

// notStampedAgain are the tables whose wrong rows are listed and get no statement: a row written under the name of a
// project that did not exist is rightly held to none, and a fresh stamp would give it to the project of that name.
var notStampedAgain = []string{"going_requests", "going_runs"}

// keyCountMetadata is what the count compares in a table. A row about a repository stores no key of its own, so its
// targets and flags are all that it is judged by.
func keyCountMetadata(t *testing.T, name string) RowSecurityMetadata {
	t.Helper()
	if !RowSecurityClasses[name].TargetOnly {
		return rowSecurityMetadataOf(t, name)
	}
	expected, err := RowSecurityExpectedKeys(RowSecurityClasses, name)
	if err != nil {
		t.Fatalf("read the targets of %s: %v", name, err)
	}
	return RowSecurityMetadata{
		Columns:      RowSecurityColumns(RowSecurityClasses, name),
		Complete:     "not (" + RowSecurityClasses.unfilledRow(name, "t") + ")",
		ExpectedKeys: expected,
		Placement:    RowSecurityPlacement{RowProject: "null::text", WriterDecides: "false", WriterProject: "null::text", WriterProjectKnown: "true"},
	}
}

// keyCount is one table of the count.
type keyCount struct {
	table    string
	metadata RowSecurityMetadata
	// names are the columns that name a row: those of the primary key, or all that the server does not stamp where the
	// table has none.
	names []rowName
	// stamps are the triggers that stamp a row of the table.
	stamps []string
}

type rowName struct {
	Column  string
	NotNull bool
}

func (c keyCount) relation() string { return pgx.Identifier{"public", c.table}.Sanitize() }

// rowSecurityStoredNames are the columns of the table that the server stamps.
func rowSecurityStoredNames(table string) []string {
	var names []string
	for _, column := range rowSecurityStoredColumns(RowSecurityClasses, table) {
		names = append(names, column.Name)
	}
	return names
}

// keyCounts lists each table of the registry that stores keys, a table after those that its keys come from. A right row
// stamped before its parent's wrong key is put right would take that key.
func keyCounts(t *testing.T, q Queryer) []keyCount {
	t.Helper()
	rows, err := q.Query(t.Context(), `select c.relname::text, a.attname::text, a.attnotnull, i.indexrelid is not null
		from pg_class c join pg_attribute a on a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped
			left join pg_index i on i.indrelid = c.oid and i.indisprimary
		where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p')
			and (a.attnum = any (i.indkey::int2[]) or i.indexrelid is null and a.atttypid not in ('json'::regtype, 'jsonb'::regtype))
		order by c.relname, a.attnum`)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string][]rowName{}
	var table string
	var name rowName
	var primary bool
	if _, err := pgx.ForEachRow(rows, []any{&table, &name.Column, &name.NotNull, &primary}, func() error {
		if primary || !slices.Contains(rowSecurityStoredNames(table), name.Column) {
			names[table] = append(names[table], name)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	stamps := map[string][]string{}
	for _, stamp := range readerStrings(t, q, `select c.relname || ' ' || g.tgname from pg_trigger g join pg_class c on c.oid = g.tgrelid
		where g.tgname like 'zz\_row\_security\_stamp%' and c.relnamespace = 'public'::regnamespace order by 1`) {
		table, trigger, _ := strings.Cut(stamp, " ")
		stamps[table] = append(stamps[table], trigger)
	}
	var order []string
	for _, fill := range rowSecurityKeyFills() {
		order = append(order, fill.table)
	}
	var counts []keyCount
	seen := map[string]bool{}
	for _, name := range append(order, slices.Sorted(maps.Keys(RowSecurityClasses))...) {
		table, found := RowSecurityClasses[name]
		if !found || seen[name] || !table.installed() || slices.Contains(storeNoKeys, name) {
			continue
		}
		seen[name] = true
		count := keyCount{table: name, metadata: keyCountMetadata(t, name), names: names[name], stamps: stamps[name]}
		if len(count.names) == 0 || count.keepsOldKey() && len(count.stamps) == 0 {
			t.Fatalf("%s: a row is named by %v and stamped by %q", name, count.names, count.stamps)
		}
		counts = append(counts, count)
	}
	return counts
}

// rowsSQL lists three kinds of rows by the columns that name them: stale ones, which hold other keys than their parents give them or
// which the table's key check refuses; misplaced ones, which their last writer placed, and in another project than the one
// that the writer names; and unjudged ones, whose writer cannot be judged. No table is to have any.
func (c keyCount) rowsSQL(t *testing.T) string {
	t.Helper()
	placement := c.metadata.Placement
	for _, part := range []string{c.metadata.Complete, c.metadata.ExpectedKeys, placement.WriterDecides, placement.WriterProject, placement.WriterProjectKnown, placement.RowProject} {
		if strings.TrimSpace(part) == "" {
			t.Fatalf("the keys of %s cannot be counted: %+v", c.table, c.metadata)
		}
	}
	id := make([]string, len(c.names))
	for index, name := range c.names {
		id[index] = "'" + name.Column + "', t." + pgx.Identifier{name.Column}.Sanitize()
	}
	return fmt.Sprintf(`select '%s', jsonb_build_object(%s), judged.stale, judged.misplaced, judged.unjudged
from %s t
cross join lateral (select (%s)::boolean as writer_decides, (%s)::text as writer_project, (%s)::boolean as writer_known, (%s)::text as row_project offset 0) source
cross join lateral (select (%s) is not true or coalesce(source.writer_decides is false and %s, false) as stale,
	coalesce(source.writer_decides and source.writer_known and source.writer_project is not null and source.row_project is distinct from source.writer_project, false) as misplaced,
	source.writer_decides is null or coalesce(source.writer_decides and source.writer_known is not true, false) as unjudged offset 0) judged
where judged.stale or judged.misplaced or judged.unjudged`,
		c.table, strings.Join(id, ", "), c.relation(),
		placement.WriterDecides, placement.WriterProject, placement.WriterProjectKnown, placement.RowProject,
		c.metadata.Complete, rowSecurityExpectedKeyDifferenceSQL(c.metadata))
}

const (
	wrongKeysTable = `create temp table wrong_keys (relation text, id jsonb, stale boolean, misplaced boolean, unjudged boolean)`
	stampStepRows  = 100
	listedRows     = "LISTED_ROWS"
)

// keepsOldKey says whether the stamp of a row puts its old key back, because the row can hold a copied or a recorded one.
func (c keyCount) keepsOldKey() bool {
	table := RowSecurityClasses[c.table]
	return !table.TargetOnly && (table.Writer || slices.ContainsFunc(table.Parents, func(parent RowSecurityParent) bool { return parent.Copy }))
}

// stampAgainSQL writes into the listed rows of the table the keys that they should hold, and leaves out a row that holds them
// by now or whose writer decides. Where the stamp would put the old key back, it is switched off for the one transaction,
// under a lock that lets no other session write the table, so that no write passes unstamped. No constraint may wait for
// the end of that transaction, since a table with such a check still to run cannot have its trigger switched on again.
func (c keyCount) stampAgainSQL() string {
	matched := make([]string, len(c.names))
	for index, name := range c.names {
		column, equal := pgx.Identifier{name.Column}.Sanitize(), " = "
		if !name.NotNull {
			equal = " is not distinct from "
		}
		matched[index] = "t." + column + equal + "listed." + column
	}
	var set, keys []string
	for _, column := range c.metadata.Columns {
		set, keys = append(set, pgx.Identifier{column.Name}.Sanitize()), append(keys, "k."+pgx.Identifier{"key_" + column.Name}.Sanitize())
	}
	update := "update " + c.relation() + " t set (" + strings.Join(set, ", ") + ") = (select " + strings.Join(keys, ", ") + " from (" + c.metadata.ExpectedKeys + ") k)\n" +
		"from jsonb_populate_recordset(null::" + c.relation() + ", " + listedRows + ") listed\n" +
		"where " + strings.Join(matched, " and ") + " and (" + c.metadata.Placement.WriterDecides + ") is false and " + rowSecurityExpectedKeyDifferenceSQL(c.metadata)
	if !c.keepsOldKey() {
		return update
	}
	alter := func(state string) string {
		return "alter table " + c.relation() + " " + state + " trigger " + strings.Join(c.stamps, ", "+state+" trigger ")
	}
	return "set constraints all immediate;\n" + alter("disable") + ";\n" + update + ";\n" + alter("enable")
}

// stepsSQL answers one statement for each stampStepRows stale rows of the table in wrong_keys. It leaves out a row whose
// writer placed it elsewhere or cannot be judged, because its right key is not known.
func (c keyCount) stepsSQL() string {
	return fmt.Sprintf(`select replace($again$%s$again$, '%s', quote_literal(jsonb_agg(id)::text) || '::jsonb')
from (select id, (row_number() over (order by id) - 1) / %d as step from wrong_keys where relation = '%s' and stale and not misplaced and not unjudged) listed
group by step order by step`, c.stampAgainSQL(), listedRows, stampStepRows, c.table)
}

// keyCountScript is run by psql. It lists each wrong row and ends there, having changed nothing. With
// -v stamp=1 it goes on: it stamps the stale rows again, and lists once more. A step that fails, or waits half a second for
// another session, changes nothing, and its rows stand in the second list.
func keyCountScript(t *testing.T, counts []keyCount) string {
	t.Helper()
	var list, script strings.Builder
	for _, count := range counts {
		fmt.Fprintf(&list, "\\echo count %s\ninsert into wrong_keys %s;\n", count.table, count.rowsSQL(t))
	}
	fmt.Fprintf(&list, `\echo %d tables are counted; those with wrong rows, and the rows:
select relation, count(*) filter (where stale) as stale, count(*) filter (where misplaced) as misplaced, count(*) filter (where unjudged) as unjudged
from wrong_keys group by relation order by relation;
select * from wrong_keys order by relation, id;
`, len(counts))
	script.WriteString("\\set ON_ERROR_STOP on\n\\timing on\nset statement_timeout = 0;\n" + wrongKeysTable + ";\n" + list.String())
	script.WriteString("\\if :{?stamp}\n\\set ON_ERROR_STOP off\nset lock_timeout = '500ms';\nset statement_timeout = '5s';\n")
	for _, count := range counts {
		if slices.Contains(notStampedAgain, count.table) {
			fmt.Fprintf(&script, "\\echo %s is not stamped again: a row under the name of a project that did not exist is rightly held to none\n", count.table)
			continue
		}
		fmt.Fprintf(&script, "\\echo stamp %s\n%s \\gexec\n", count.table, count.stepsSQL())
	}
	script.WriteString("\\set ON_ERROR_STOP on\nset statement_timeout = 0;\ntruncate wrong_keys;\n" + list.String() + "\\endif\n")
	return script.String()
}

// listWrongKeys fills wrong_keys anew from the tables, and answers how many rows of each kind each table has.
func listWrongKeys(t *testing.T, tx pgx.Tx, counts []keyCount) map[string][3]int64 {
	t.Helper()
	readerExec(t, tx, `truncate wrong_keys`)
	for _, count := range counts {
		if _, err := tx.Exec(t.Context(), `insert into wrong_keys `+count.rowsSQL(t)); err != nil {
			t.Fatalf("count the keys of %s: %v", count.table, err)
		}
	}
	rows, err := tx.Query(t.Context(), `select relation, count(*) filter (where stale), count(*) filter (where misplaced), count(*) filter (where unjudged) from wrong_keys group by relation`)
	if err != nil {
		t.Fatal(err)
	}
	found := map[string][3]int64{}
	var table string
	var kinds [3]int64
	if _, err := pgx.ForEachRow(rows, []any{&table, &kinds[0], &kinds[1], &kinds[2]}, func() error { found[table] = kinds; return nil }); err != nil {
		t.Fatal(err)
	}
	return found
}

// stampAgain runs each step of the table over the rows in wrong_keys.
func (c keyCount) stampAgain(t *testing.T, tx pgx.Tx) error {
	t.Helper()
	for _, step := range readerStrings(t, tx, c.stepsSQL()) {
		if err := pgx.BeginFunc(t.Context(), tx, func(tx pgx.Tx) error { _, err := tx.Exec(t.Context(), step); return err }); err != nil {
			return err
		}
	}
	return nil
}

// contents answers each whole row of the table.
func (c keyCount) contents(t *testing.T, tx pgx.Tx) []string {
	t.Helper()
	return readerStrings(t, tx, `select to_jsonb(t)::text from `+c.relation()+` t order by 1`)
}

// TestTheKeyCountReadsEveryTableThatStoresKeys takes the tables from the columns that the server stamps.
func TestTheKeyCountReadsEveryTableThatStoresKeys(t *testing.T) {
	t.Parallel()
	tx := readerTx(t, openTestStore(t))
	var counted []string
	for _, count := range keyCounts(t, tx) {
		counted = append(counted, count.table)
	}
	stamped := readerStrings(t, tx, `select c.relname::text from pg_class c where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p') and not c.relispartition
		and (exists (select from pg_attribute a where a.attrelid = c.oid and not a.attisdropped and a.attname in ('target_project_key', 'target_project_keys', 'maker_project_key'))
			or exists (select from pg_trigger g where g.tgrelid = c.oid and g.tgname like 'zz\_row\_security\_stamp%')) order by 1`)
	if missing := without(stamped, counted); len(missing) > 0 {
		t.Errorf("the server stores keys in %q, and no count reads them", missing)
	}
	for _, name := range storeNoKeys {
		if _, found := RowSecurityClasses[name]; !found || slices.Contains(stamped, name) {
			t.Errorf("%s is left out of the counts as a table without keys: in the registry %t, with keys %t", name, found, slices.Contains(stamped, name))
		}
	}
	var later []string
	for name, table := range RowSecurityClasses {
		if !table.Keyed() || table.View || table.PartitionOf != "" || slices.Contains(counted, name) || slices.Contains(storeNoKeys, name) {
			continue
		}
		if !table.Unkeyed {
			t.Errorf("the registry says that %s stores keys, and no count reads them", name)
		}
		later = append(later, name)
	}
	slices.Sort(later)
	t.Logf("%d tables are counted, %d of them for their targets alone; the registry holds these as unkeyed, and they store no key: %s", len(counted), len(targetOnlyRelations(RowSecurityClasses)), strings.Join(later, " "))
}

// TestAWrongValueInEachStoredKeyIsCountedAndStampedAgain plants one wrong value at a time in each column that the count
// compares. Every whole row is as before once the statement has run, and the statement changes no right row.
func TestAWrongValueInEachStoredKeyIsCountedAndStampedAgain(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedReaderRows(t, database)
	tx := readerTx(t, database)
	readerExec(t, tx, wrongKeysTable)
	counts := keyCounts(t, tx)
	if found := listWrongKeys(t, tx, counts); len(found) != 0 {
		t.Errorf("the count finds %v in rows that the server stamped", found)
	}
	flags, planted := 0, 0
	var keeping, sources []string
	for _, count := range counts {
		alone := []keyCount{count}
		stamped := !slices.Contains(notStampedAgain, count.table)
		right := count.contents(t, tx)
		if stamped {
			readerExec(t, tx, `savepoint right_rows; truncate wrong_keys;
				insert into wrong_keys select '`+count.table+`', to_jsonb(t), true, false, false from `+count.relation()+` t`)
			if err := count.stampAgain(t, tx); err != nil {
				t.Errorf("stamp the right rows of %s again: %v", count.table, err)
			} else if after := count.contents(t, tx); !slices.Equal(after, right) {
				t.Errorf("the statement changes a right row of %s:\n%s\nbefore:\n%s", count.table, strings.Join(after, "\n"), strings.Join(right, "\n"))
			}
			readerExec(t, tx, `rollback to savepoint right_rows; release savepoint right_rows`)
		}
		if count.keepsOldKey() {
			keeping = append(keeping, count.table)
		}
		check := pgx.Identifier{count.table + "_row_security_key_check"}.Sanitize()
		definition := readerStrings(t, tx, `select replace(pg_get_constraintdef(oid), ' NOT VALID', '') from pg_constraint where conrelid = '`+count.relation()+`'::regclass and conname = '`+count.table+`_row_security_key_check'`)
		withoutFlags := count
		withoutFlags.metadata.Columns = slices.DeleteFunc(slices.Clone(count.metadata.Columns), func(column RowSecurityColumn) bool { return column.Type == "boolean" })
		for _, column := range count.metadata.Columns {
			if slices.ContainsFunc(columnNamed.FindAllStringSubmatch(count.metadata.ExpectedKeys, -1), func(named []string) bool { return named[1] == column.Name }) {
				sources = append(sources, count.table+"."+column.Name)
				continue
			}
			quoted := pgx.Identifier{column.Name}.Sanitize()
			wrong := map[string]string{"text": `'WRONG'`, "text[]": `array['WRONG']`, "boolean": `not coalesce(` + quoted + `, false)`}[column.Type]
			readerExec(t, tx, `savepoint fault; alter table `+count.relation()+` drop constraint if exists `+check+`;
				set local session_replication_role = replica; update `+count.relation()+` set `+quoted+` = `+wrong+`; set local session_replication_role = origin`)
			for _, definition := range definition {
				readerExec(t, tx, `alter table `+count.relation()+` add constraint `+check+` `+definition+` not valid`)
			}
			planted++
			if column.Type == "boolean" {
				flags++
				if found := listWrongKeys(t, tx, []keyCount{withoutFlags}); len(found) != 0 {
					t.Errorf("control: without the flags the count still finds %v with a wrong %s", found, column.Name)
				}
			}
			found := listWrongKeys(t, tx, alone)
			if len(found) == 0 {
				t.Errorf("the count does not find a wrong %s in %s", column.Name, count.table)
			}
			if stamped && found[count.table][0] > 0 {
				if err := count.stampAgain(t, tx); err != nil {
					t.Errorf("stamp the rows of %s with a wrong %s again: %v", count.table, column.Name, err)
				} else if left := listWrongKeys(t, tx, alone); len(left) != 0 {
					t.Errorf("a wrong %s stays in %s after the statement: %v", column.Name, count.table, left)
				} else if after := count.contents(t, tx); !slices.Equal(after, right) {
					t.Errorf("with a wrong %s stamped again the rows of %s are\n%s\nwant\n%s", column.Name, count.table, strings.Join(after, "\n"), strings.Join(right, "\n"))
				}
			}
			readerExec(t, tx, `rollback to savepoint fault; release savepoint fault`)
		}
	}
	slices.Sort(keeping)
	slices.Sort(sources)
	t.Logf("no value is wrong in a column that itself says where the row belongs: %s", strings.Join(sources, " "))
	t.Logf("planted a wrong value in %d columns of %d tables, %d of them flags; in %d tables the statement switches the stamp off: %s", planted, len(counts), flags, len(keeping), strings.Join(keeping, " "))
}

// TestTwoOverlappingWritesLeaveWrongKeysThatTheStatementsPutRight has one session create an issue, and the first head of a
// pull request, while another stores a link to that issue and a check run of that head's commit.
func TestTwoOverlappingWritesLeaveWrongKeysThatTheStatementsPutRight(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	const link = `insert into refs (from_kind, from_id, kind, to_kind, to_id) values ('issue', 'KEYCASE-1', 'mentions', 'issue', '%s')`
	const head = `insert into pull_request_heads (repo, number, head_sha, state, issue_key) values ('acme/widgets', %d, '%s', 'open', 'KEYCASE-2')`
	const checkRun = `insert into ci_check_runs (check_run_id, repository_id, repo, head_sha, name, app_id, app_slug, check_suite_id, status, html_url,
		first_stored_at, last_message_at, stream_seq, stream_epoch, delivery)
		values (%d, 1, 'acme/widgets', '%s', 'build', 1, 'app', 0, 'in_progress', 'https://example.com/check', now(), now(), 1, 1, 'delivery')`
	for _, statement := range []string{fmt.Sprintf(link, "KEYCASE-2"), fmt.Sprintf(head, 1, "earlier"), fmt.Sprintf(checkRun, 1, "earlier")} {
		changeRow(t, database, statement)
	}
	first, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Rollback(t.Context()) }()
	readerExec(t, first, `insert into issues (key, project_key, number, title, rank, created_by) values ('KEYCASE-3', 'SEEDB', 3, 'being created', '3', '{"kind":"user","id":"dave"}');`+fmt.Sprintf(head, 2, "pushed"))
	changeRow(t, database, `set local lock_timeout = '5s';`+fmt.Sprintf(link, "KEYCASE-3")+`;`+fmt.Sprintf(checkRun, 2, "pushed"))
	if err := first.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}

	tx := readerTx(t, database)
	readerExec(t, tx, wrongKeysTable)
	counts := keyCounts(t, tx)
	want := map[string][3]int64{"refs": {1, 0, 0}, "ci_check_runs": {1, 0, 0}}
	for _, round := range []string{"after the two writes", "control: without the statements"} {
		if found := listWrongKeys(t, tx, counts); !maps.Equal(found, want) {
			t.Fatalf("%s: the count finds %v, want %v", round, found, want)
		}
	}
	named := readerStrings(t, tx, `select id::text from wrong_keys order by relation`)
	t.Logf("the count names %q", named)
	others := func() map[string][]string {
		held := map[string][]string{}
		for _, count := range counts {
			if _, wrong := want[count.table]; wrong {
				held[count.table] = readerStrings(t, tx, `select (to_jsonb(t) - '{target_project_key,target_project_keys}'::text[])::text from `+count.relation()+` t order by 1`)
			}
		}
		return held
	}
	before := others()
	rightRows := func() []string {
		return readerStrings(t, tx, `select to_jsonb(r)::text from refs r where to_id = 'KEYCASE-2' union all select to_jsonb(c)::text from ci_check_runs c where check_run_id = 1 order by 1`)
	}
	right := rightRows()
	for _, count := range counts {
		if slices.Contains(notStampedAgain, count.table) {
			continue
		}
		if err := count.stampAgain(t, tx); err != nil {
			t.Fatalf("stamp %s again: %v", count.table, err)
		}
	}
	if found := listWrongKeys(t, tx, counts); len(found) != 0 {
		t.Errorf("after the statements the count finds %v", found)
	}
	if after := rightRows(); !slices.Equal(after, right) {
		t.Errorf("the statements change the right rows to %q, before %q", after, right)
	}
	if after := others(); !maps.EqualFunc(after, before, slices.Equal[[]string]) {
		t.Errorf("the statements change more than the targets: %q, before %q", after, before)
	}
}

func TestTheKeyCountsNameEachTableThatHoldsAWrongKey(t *testing.T) {
	t.Parallel()
	const file = "50000000-0000-4000-8000-000000000001"
	// The rows that copied the right key from the comment differ from it once it holds a wrong one.
	copiesOfAComment := []string{"comment_block_state", "comment_list_marks", "user_threads"}
	database := openTestStore(t)
	counts := keyCounts(t, database.Pool)
	if *writeKeyCounts != "" {
		if err := os.WriteFile(*writeKeyCounts, []byte(keyCountScript(t, counts)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	seedContentProjects(t, database)
	for _, statement := range []string{
		`insert into comments (issue_key, author, body) values ('KEYCASE-1', '{"kind":"user","id":"carol"}', 'counted')`,
		`insert into issue_links (issue_key, target_key, kind) values ('KEYCASE-1', 'KEYCASE-2', 'blocked_by')`,
		`insert into artifacts (id, session_id, slug, name, kind, created_by) values ('` + file + `', 'ses', 'notes', 'notes.md', 'doc', '{"kind":"session","id":"ses"}')`,
		`insert into artifact_versions (artifact_id, number, markdown, authors) values ('` + file + `', 1, '# Notes', '[{"kind":"session","id":"ses","project":"SEEDB"}]')`,
	} {
		contentExec(t, database, statement)
	}
	for _, fault := range []struct {
		name, table, change string
		want                [3]int64
		copies              []string
		// left are the kinds of rows that no statement puts right.
		left map[string][3]int64
	}{
		{name: "no fault"},
		{"another project than the parent's", "comments", `update comments set project_key = 'SEEDB'`, [3]int64{1, 0, 0}, copiesOfAComment, nil},
		{"no key", "comments", `update comments set project_key = null`, [3]int64{1, 0, 0}, copiesOfAComment, nil},
		{"another second project than the target's", "issue_links", `update issue_links set target_project_key = 'ALPHA'`, [3]int64{1, 0, 0}, nil, nil},
		{"another project than its last writer names", "artifact_versions", `update artifact_versions set project_key = 'SEEDA'`, [3]int64{0, 1, 0}, []string{"artifacts"},
			map[string][3]int64{"artifact_versions": {0, 1, 0}}},
	} {
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		readerExec(t, tx, wrongKeysTable)
		want := map[string][3]int64{}
		if fault.table != "" {
			want[fault.table] = fault.want
			for _, table := range fault.copies {
				want[table] = [3]int64{1, 0, 0}
			}
			readerExec(t, tx, `alter table `+fault.table+` drop constraint if exists `+fault.table+`_row_security_key_check;
				set local session_replication_role = replica; `+fault.change+`; set local session_replication_role = origin`)
		}
		if found := listWrongKeys(t, tx, counts); !maps.Equal(found, want) {
			t.Errorf("%s: the counts find %v, want %v", fault.name, found, want)
		}
		for _, count := range counts {
			if err := count.stampAgain(t, tx); err != nil {
				t.Errorf("%s: stamp %s again: %v", fault.name, count.table, err)
			}
		}
		if found := listWrongKeys(t, tx, counts); !maps.Equal(found, fault.left) {
			t.Errorf("%s: after the statements the counts find %v, want %v", fault.name, found, fault.left)
		}
		if err := tx.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}
