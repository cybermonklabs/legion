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

const absentProject = "a row under the name of a project that did not exist is rightly held to none, and fresh keys would give it to the project of that name"

// notStampedAgain are the tables whose wrong rows are listed and get no statement, each with the reason.
var notStampedAgain = map[string]string{
	"going_requests": absentProject,
	"going_runs":     absentProject,
	"graph_tuples":   "a row that holds a value keeps a wrong owner, and can lose the marker that hides it. The README of the store has the repair of one row by its seq",
}

// judgedByItem says, by table, which rows t that copied their keys from an item are compared with the item, once it exists,
// and not with their own copy. A row that found no item carries a marker, which is right only while the item is missing.
// A value keeps a wrong owner however often it is stamped.
var judgedByItem = map[string]string{"graph_tuples": "t.to_kind = 'value' or '" + EveryProjectTarget + "' = any(t.target_project_keys)"}

// commentKeyCopies holds, for the marks of a comment list, the keys that each comment had last. It outlives the comment.
const commentKeyCopies = "comment_list_mark_sources"

var notWriterPlaced = RowSecurityPlacement{RowProject: "null::text", WriterDecides: "false", WriterProject: "null::text", WriterProjectKnown: "true", WriterOrigin: "'parent'"}

// keyCountMetadata is what the count compares in a table. A row about a repository stores no key of its own, so its
// targets and flags are all that it is judged by. The class of commentKeyCopies says nothing of its keys, since only the
// server reads them.
func keyCountMetadata(t *testing.T, name string) RowSecurityMetadata {
	t.Helper()
	if name == commentKeyCopies {
		metadata := RowSecurityMetadata{Columns: RowSecurityColumns(RowSecurityClasses, "comments"), Complete: "true", Placement: notWriterPlaced}
		var keys []string
		for _, column := range metadata.Columns {
			keys = append(keys, "comment."+column.Name+" as key_"+column.Name)
		}
		metadata.ExpectedKeys = "select " + strings.Join(keys, ", ") + " from public.comments comment where " + commentOfCopy("t", "comment")
		return metadata
	}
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
		Placement:    notWriterPlaced,
	}
}

func commentOfCopy(copied, comment string) string {
	return fmt.Sprintf("%[2]s.id = %[1]s.comment_id and (%[2]s.issue_key = %[1]s.issue_key or %[2]s.issue_key is null and %[2]s.artifact_id = %[1]s.artifact_id)", copied, comment)
}

// expectedOfItem renders the expected keys of a table so that the rows of the condition are taken as if they held no key and
// no copy of one yet.
func expectedOfItem(name, condition, expected string) string {
	table := RowSecurityClasses[name]
	var stored, items []string
	for _, column := range rowSecurityStoredNames(name) {
		stored = append(stored, `"`+column+`": null`)
	}
	for _, edge := range table.edges() {
		if edge.Copy {
			items = append(items, "exists (select from public."+edge.Table+" p where "+edge.On+")")
		}
	}
	return fmt.Sprintf(`select k.* from (select case when (%s) and (%s) then jsonb_populate_record(t, '{%s}') else t end as held offset 0) judged
	cross join lateral (select (judged.held).* offset 0) t
	cross join lateral (%s) k`, condition, strings.Join(items, " or "), strings.Join(stored, ", "), expected)
}

// keyCount is one table of the count.
type keyCount struct {
	table    string
	metadata RowSecurityMetadata
	// rows are those that the count reads, as t, and expected the keys that such a row should hold.
	rows, expected string
	// home are the columns that say where a row belongs: its project, and where it can have an owner the owner and people.
	home []string
	// names are the columns that name a row: those of the primary key, or all that the server does not stamp where the
	// table has none.
	names []rowName
	// stamps are the triggers that stamp a row of the table.
	stamps []string
	// undecided are the conditions under which row t takes a key from a row that is listed and that no statement puts right.
	undecided []string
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
		if !found || seen[name] || !table.installed() && name != commentKeyCopies || slices.Contains(storeNoKeys, name) {
			continue
		}
		seen[name] = true
		count := keyCount{table: name, metadata: keyCountMetadata(t, name), names: names[name], stamps: stamps[name]}
		count.rows, count.expected = count.relation()+" t", count.metadata.ExpectedKeys
		if condition := judgedByItem[name]; condition != "" {
			count.expected = expectedOfItem(name, condition, count.expected)
		}
		switch {
		case name == commentKeyCopies:
			count.rows = "(select copied.* from " + count.relation() + " copied where exists (select from public.comments comment where " + commentOfCopy("copied", "comment") + ")) t"
			count.home = []string{"project_key", "owner", "parties"}
			count.names = slices.DeleteFunc(count.names, func(name rowName) bool {
				return slices.ContainsFunc(count.metadata.Columns, func(column RowSecurityColumn) bool { return column.Name == name.Column })
			})
		case table.TargetOnly || len(table.CustomKeyColumns) != 0:
		case RowSecurityClasses.HoldsOwner(name):
			count.home = []string{table.KeyColumn(), "owner", table.PartiesColumn()}
		default:
			count.home = []string{table.KeyColumn()}
		}
		if len(count.names) == 0 || count.keepsOldKey() && len(count.stamps) == 0 {
			t.Fatalf("%s: a row is named by %v and stamped by %q", name, count.names, count.stamps)
		}
		counts = append(counts, count)
	}
	for index := range counts {
		edges := RowSecurityClasses[counts[index].table].edges()
		if counts[index].table == commentKeyCopies {
			edges = []RowSecurityParent{{Table: "comments", On: commentOfCopy("t", "p")}}
		}
		for _, edge := range edges {
			above := slices.IndexFunc(counts, func(count keyCount) bool { return count.table == edge.Table })
			if above < 0 {
				continue
			}
			kept := " and (up.misplaced or up.unjudged)"
			if notStampedAgain[edge.Table] != "" {
				kept = ""
			}
			counts[index].undecided = append(counts[index].undecided, fmt.Sprintf("exists (select from public.%[1]s p where (%[2]s) and exists (select from wrong_keys up where up.relation = '%[1]s' and up.id = %[3]s%[4]s))",
				edge.Table, edge.On, counts[above].id("p"), kept))
		}
	}
	return counts
}

// id names a row of the table, as the list does.
func (c keyCount) id(row string) string {
	parts := make([]string, len(c.names))
	for index, name := range c.names {
		parts[index] = "'" + name.Column + "', " + row + "." + pgx.Identifier{name.Column}.Sanitize()
	}
	return "jsonb_build_object(" + strings.Join(parts, ", ") + ")"
}

func expectedKey(column string) string { return "k." + pgx.Identifier{"key_" + column}.Sanitize() }

// differs says whether row t holds another value than right gives in one of the columns that chosen takes. The order of a
// list says nothing.
func (c keyCount) differs(chosen func(column string) bool, right func(column string) string) string {
	differs := []string{"false"}
	for _, column := range c.metadata.Columns {
		if !chosen(column.Name) {
			continue
		}
		stored, right := "t."+pgx.Identifier{column.Name}.Sanitize(), right(column.Name)
		if column.Type == "text[]" {
			differs = append(differs, fmt.Sprintf("(%[1]s is null) <> (%[2]s is null) or not coalesce(%[1]s @> %[2]s and %[1]s <@ %[2]s, true)", stored, right))
		} else {
			differs = append(differs, stored+" is distinct from "+right)
		}
	}
	return "(" + strings.Join(differs, " or ") + ")"
}

func (c keyCount) isHome(column string) bool { return slices.Contains(c.home, column) }

// placed says whether row t belongs somewhere: to one project, or to one owner with the people beside it.
func (c keyCount) placed() string {
	switch len(c.home) {
	case 0:
		return "true"
	case 1:
		return "coalesce(t." + c.home[0] + ", '') <> ''"
	}
	return fmt.Sprintf("(num_nonnulls(t.%[1]s, t.%[2]s) = 1 and coalesce(t.%[1]s, t.%[2]s) <> '' and (t.%[2]s is null) = (t.%[3]s is null))", c.home[0], c.home[1], c.home[2])
}

// rowsSQL lists three kinds of rows by the columns that name them. A stale row lacks a key, or holds others than its
// parents, its targets and its readers give it. A misplaced one belongs elsewhere than its last writer, who placed it, says.
// An unjudged one has a writer who cannot be judged. No table is to have any.
func (c keyCount) rowsSQL(t *testing.T) string {
	t.Helper()
	placement := c.metadata.Placement
	for _, part := range []string{c.metadata.Complete, c.expected, placement.WriterDecides, placement.WriterProject, placement.WriterProjectKnown, placement.WriterOrigin, placement.RowProject} {
		if strings.TrimSpace(part) == "" {
			t.Fatalf("the keys of %s cannot be counted: %+v", c.table, c.metadata)
		}
	}
	otherOwner := "false"
	if len(c.home) == 3 {
		otherOwner = "source.row_project is null and " + expectedKey(c.home[0]) + " is null and " + c.differs(func(column string) bool { return c.isHome(column) && column != c.home[0] }, expectedKey)
	}
	return fmt.Sprintf(`select '%s', %s, judged.stale, judged.misplaced, judged.unjudged
from %s
left join lateral (select * from (%s) k offset 0) k on true
cross join lateral (select (%s)::boolean as writer_decides, (%s)::text as writer_project, (%s)::boolean as writer_known, (%s)::text as writer_origin, (%s)::text as row_project offset 0) source
cross join lateral (select (%s) is not true or %s or coalesce(source.writer_decides is false and %s, false) as stale,
	coalesce(%s and source.writer_decides and source.writer_known and (source.writer_project is not null and source.row_project is distinct from source.writer_project
		or source.writer_origin = 'owner' and source.row_project is not null or %s), false) as misplaced,
	source.writer_decides is null or coalesce(source.writer_decides and source.writer_known is not true, false) as unjudged offset 0) judged
where judged.stale or judged.misplaced or judged.unjudged`,
		c.table, c.id("t"), c.rows, c.expected,
		placement.WriterDecides, placement.WriterProject, placement.WriterProjectKnown, placement.WriterOrigin, placement.RowProject,
		c.metadata.Complete, c.differs(func(column string) bool { return !c.isHome(column) }, expectedKey), c.differs(c.isHome, expectedKey),
		c.placed(), otherOwner)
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

// stampAgainSQL gives the listed rows of the table the keys that they should hold, and leaves out a row that holds them by
// now. A row that its writer placed stays where it is, and one without a place gets what its recorded writer gives it. A
// row below one that a person has to decide on waits for that, since it would take a key that can be wrong. Where the
// stamp would put the old key back, it is switched off for the one transaction, under a lock that lets no other session
// write the table, so that no write passes unstamped. No constraint may wait for the end of that transaction, since a
// table with such a check still to run cannot have its trigger switched on again. A copy of a comment's keys comes from
// the comment, whose own trigger writes it and then stamps the marks that read it.
func (c keyCount) stampAgainSQL() string {
	listed := "from jsonb_populate_recordset(null::" + c.relation() + ", " + listedRows + ") listed\n"
	waits := "\nand not (" + strings.Join(append([]string{"false"}, c.undecided...), " or ") + ")"
	if c.table == commentKeyCopies {
		return "update public.comments comment set project_key = comment.project_key\n" + strings.Replace(listed, ") listed", ") t", 1) + "where " + commentOfCopy("t", "comment") + waits
	}
	matched := make([]string, len(c.names))
	for index, name := range c.names {
		column, equal := pgx.Identifier{name.Column}.Sanitize(), " = "
		if !name.NotNull {
			equal = " is not distinct from "
		}
		matched[index] = "t." + column + equal + "listed." + column
	}
	right := func(column string) string {
		if !c.isHome(column) {
			return expectedKey(column)
		}
		return "case when (" + c.metadata.Placement.WriterDecides + ") and " + c.placed() + " then t." + pgx.Identifier{column}.Sanitize() + " else " + expectedKey(column) + " end"
	}
	var set, keys []string
	for _, column := range c.metadata.Columns {
		set, keys = append(set, pgx.Identifier{column.Name}.Sanitize()), append(keys, right(column.Name))
	}
	expected := "(values (0)) one left join lateral (select * from (" + c.expected + ") k offset 0) k on true"
	update := "update " + c.relation() + " t set (" + strings.Join(set, ", ") + ") = (select " + strings.Join(keys, ", ") + " from " + expected + ")\n" + listed +
		"where " + strings.Join(matched, " and ") + " and (" + c.metadata.Placement.WriterDecides + ") is not null\n" +
		"and exists (select from " + expected + " where " + c.differs(func(string) bool { return true }, right) + ")" + waits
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
		if reason, kept := notStampedAgain[count.table]; kept {
			fmt.Fprintf(&script, "\\echo %s is not stamped again: %s\n", count.table, reason)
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
	// One title was stored without its writer.
	if found, want := listWrongKeys(t, tx, counts), (map[string][3]int64{"session_titles": {0, 0, 1}}); !maps.Equal(found, want) {
		t.Errorf("the count finds %v in rows that the server stamped, want %v", found, want)
	}
	readerExec(t, tx, `delete from session_titles t using wrong_keys w where to_jsonb(t) @> w.id`)
	flags, planted := 0, 0
	var keeping, sources, misplaced []string
	for _, count := range counts {
		alone := []keyCount{count}
		stamped := notStampedAgain[count.table] == ""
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
			found := listWrongKeys(t, tx, alone)[count.table]
			if found == ([3]int64{}) {
				t.Errorf("the count does not find a wrong %s in %s", column.Name, count.table)
			}
			if stamped && found[0] > 0 {
				if err := count.stampAgain(t, tx); err != nil {
					t.Errorf("stamp the rows of %s with a wrong %s again: %v", count.table, column.Name, err)
				} else if left := listWrongKeys(t, tx, alone)[count.table]; left != ([3]int64{0, found[1], 0}) {
					t.Errorf("with a wrong %s in %s the count finds %v, and after the statement %v", column.Name, count.table, found, left)
				} else if after := count.contents(t, tx); found[1] == 0 && !slices.Equal(after, right) {
					t.Errorf("with a wrong %s stamped again the rows of %s are\n%s\nwant\n%s", column.Name, count.table, strings.Join(after, "\n"), strings.Join(right, "\n"))
				}
			}
			if found[1] > 0 {
				misplaced = append(misplaced, count.table+"."+column.Name)
			}
			readerExec(t, tx, `rollback to savepoint fault; release savepoint fault`)
		}
	}
	slices.Sort(keeping)
	slices.Sort(sources)
	t.Logf("no value is wrong in a column that itself says where the row belongs: %s", strings.Join(sources, " "))
	t.Logf("a row that its writer placed is only listed with a wrong value in: %s", strings.Join(misplaced, " "))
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
		if notStampedAgain[count.table] != "" {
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
	copiesOfAComment, copiesOfAMessage := []string{"comment_block_state", "comment_list_marks", "user_threads"}, []string{"message_block_state"}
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
		`insert into refs (from_kind, from_id, kind, to_kind, to_id) values ('issue', 'KEYCASE-1', 'mentions', 'issue', 'KEYCASE-2')`,
		`insert into messages (author, body, target) values ('{"kind":"user","id":"alice"}', 'counted', 'session:ses')`,
		`insert into agent_sessions (id, project_key, placed_by_broker) values ('mover', 'SEEDA', true)`,
		`insert into messages (author, body, target) values ('{"kind":"session","id":"mover"}', 'counted', 'session:ses')`,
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
		// holds is what the statements leave as it is, where the fault does not say so by itself.
		holds string
	}{
		{name: "no fault"},
		{name: "another project than the parent's", table: "comments", change: `update comments set project_key = 'SEEDB'`, want: [3]int64{1, 0, 0}, copies: copiesOfAComment},
		{name: "no key", table: "comments", change: `update comments set project_key = null`, want: [3]int64{1, 0, 0}, copies: copiesOfAComment},
		{name: "another project in the copy of a comment's keys", table: "comment_list_mark_sources", change: `update comment_list_mark_sources set project_key = 'SEEDB'`,
			want: [3]int64{1, 0, 0}, copies: []string{"comment_list_marks"}},
		{name: "another second project than the target's", table: "issue_links", change: `update issue_links set target_project_key = 'ALPHA'`, want: [3]int64{1, 0, 0}},
		{name: "the target's project twice", table: "refs", change: `update refs set target_project_keys = '{SEEDB,SEEDB}'`},
		{name: "another project than its last writer names", table: "artifact_versions", change: `update artifact_versions set project_key = 'SEEDA'`, want: [3]int64{0, 1, 0},
			copies: []string{"artifacts"}, left: map[string][3]int64{"artifact_versions": {0, 1, 0}, "artifacts": {1, 0, 0}}},
		{name: "a project although its last writer names none", table: "messages", change: `update messages set project_key = 'SEEDA', owner = null, parties = null where owner is not null`,
			want: [3]int64{0, 1, 0}, copies: copiesOfAMessage, left: map[string][3]int64{"messages": {0, 1, 0}, "message_block_state": {1, 0, 0}}},
		{name: "another owner than its last writer", table: "messages", change: `update messages set owner = 'person:mallory' where owner is not null`,
			want: [3]int64{0, 1, 0}, copies: copiesOfAMessage, left: map[string][3]int64{"messages": {0, 1, 0}, "message_block_state": {1, 0, 0}}},
		{name: "no key, and a last writer", table: "messages", change: `update messages set owner = null, parties = null where owner is not null`, want: [3]int64{1, 0, 0}, copies: copiesOfAMessage},
		{name: "another target, and a writer whose session has moved since", table: "messages",
			change: `update agent_sessions set project_key = 'SEEDB' where id = 'mover'; update messages set target_project_keys = '{ALPHA}' where project_key = 'SEEDA'`,
			want:   [3]int64{1, 0, 0}, copies: copiesOfAMessage, holds: `select count(*) = 1 from messages where project_key = 'SEEDA'`},
	} {
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		readerExec(t, tx, wrongKeysTable)
		want := map[string][3]int64{}
		if fault.table != "" {
			if fault.want != ([3]int64{}) {
				want[fault.table] = fault.want
			}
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
		if fault.holds != "" {
			var holds bool
			if err := tx.QueryRow(t.Context(), fault.holds).Scan(&holds); err != nil || !holds {
				t.Errorf("%s: after the statements %s is %t (%v)", fault.name, fault.holds, holds, err)
			}
		}
		if err := tx.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}

// TestTheKeyCountJudgesAValueByItsItem has a value of an issue that exists and one of an issue that does not, and gives both
// the same wrong keys. It runs the repair that the README gives for one row.
func TestTheKeyCountJudgesAValueByItsItem(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	changeRow(t, database, `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		values ('issue', 'KEYCASE-1', 'issue', 'project', 'live', now(), '{"kind":"user","id":"carol"}', 0) on conflict (kind, id) do nothing`)
	changeRow(t, database, `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		values ('issue', 'KEYCASE-1', 'role', 'value', 'of an issue', now(), '{"kind":"user","id":"carol"}', 0),
			('issue', 'KEYCASE-9', 'role', 'value', 'of a missing issue', now(), '{"kind":"user","id":"carol"}', 0)`)
	tx := readerTx(t, database)
	readerExec(t, tx, wrongKeysTable)
	counts := keyCounts(t, tx)
	index := slices.IndexFunc(counts, func(count keyCount) bool { return count.table == "graph_tuples" })
	alone := counts[index : index+1]
	byItself := alone[0]
	byItself.expected = byItself.metadata.ExpectedKeys
	if found := listWrongKeys(t, tx, alone); len(found) != 0 {
		t.Fatalf("before the fault the count finds %v", found)
	}
	readme, err := os.ReadFile("README.md")
	if err != nil {
		t.Fatal(err)
	}
	_, repair, _ := strings.Cut(string(readme), "begin;\nupdate public.graph_tuples ")
	repair, _, found := strings.Cut("update public.graph_tuples "+repair, "commit;")
	if !found || strings.Count(repair, "seq = :seq") != 2 {
		t.Fatalf("the README holds no repair of one row of graph_tuples: %q", repair)
	}
	value := func() []string {
		return readerStrings(t, tx, `select to_jsonb(t)::text from graph_tuples t where to_id = 'of an issue'`)
	}
	right := value()
	for name, wrong := range map[string]string{
		"a marker and another owner": `target_project_keys = '{` + EveryProjectTarget + `}', copied_project_keys = '{` + EveryProjectTarget + `}', project_key = null, owner = 'session:other', parties = '{}'`,
		"another owner":              `project_key = null, owner = 'session:other', parties = '{}'`,
		"another project":            `project_key = 'SEEDB', owner = null, parties = null`,
	} {
		readerExec(t, tx, `savepoint fault; set local session_replication_role = replica; update graph_tuples set `+wrong+` where to_id in ('of an issue', 'of a missing issue'); set local session_replication_role = origin`)
		if found, want := listWrongKeys(t, tx, alone), (map[string][3]int64{"graph_tuples": {1, 0, 0}}); !maps.Equal(found, want) {
			t.Errorf("%s: the count finds %v, want %v", name, found, want)
		}
		if named := readerStrings(t, tx, `select t.to_id from wrong_keys w join graph_tuples t on t.seq = (w.id ->> 'seq')::bigint`); !slices.Equal(named, []string{"of an issue"}) {
			t.Errorf("%s: the count names the values %q, want that of the issue that exists", name, named)
		}
		if found := listWrongKeys(t, tx, []keyCount{byItself}); len(found) != 0 {
			t.Errorf("control: %s: compared with its own copy the value is found all the same: %v", name, found)
		}
		if !strings.Contains(name, "marker") {
			seq := readerStrings(t, tx, `select seq::text from graph_tuples where to_id = 'of an issue'`)
			readerExec(t, tx, `update graph_tuples set project_key = project_key where seq = `+seq[0])
			if found := listWrongKeys(t, tx, alone); found["graph_tuples"] != ([3]int64{1, 0, 0}) {
				t.Errorf("control: %s: after a plain second stamp the count finds %v", name, found)
			}
			readerExec(t, tx, strings.ReplaceAll(repair, ":seq", seq[0]))
			if found := listWrongKeys(t, tx, alone); len(found) != 0 {
				t.Errorf("%s: after the repair the count finds %v", name, found)
			}
			if after := value(); !slices.Equal(after, right) {
				t.Errorf("%s: after the repair the value is %q, before the fault %q", name, after, right)
			}
		}
		readerExec(t, tx, `rollback to savepoint fault; release savepoint fault`)
	}
}
