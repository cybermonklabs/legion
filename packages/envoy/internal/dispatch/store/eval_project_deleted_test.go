package store

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// deletedEvalProject and keptEvalProject are the two projects whose rows
// TestADeletedProjectLeavesNoEvalRowBehind writes: the kept key begins with the deleted one, so a
// delete that matched the deleted key as a prefix of an eval id or of a project key would take the
// kept project's rows too.
const (
	deletedEvalProject = "EVT"
	keptEvalProject    = "EVTX"
)

// evalTablesThatSetProjectKeyNull names each table named eval_* whose project_key the delete of
// a project sets null in place of deleting the row, with the reason: the row is keyed by something
// other than the project, and its project_key only says which project it served. The test judges a
// named table where the catalog holds it, and logs each name it does not hold.
var evalTablesThatSetProjectKeyNull = map[string]string{
	// #5237's table (dispatch://INFRA-978), which this tree does not hold.
	"eval_days_rules": "the row is keyed by a repository and holds the rule that its stored rows were built under " +
		"(dispatch://INFRA-978/comment/b822ebe1-926f-41e9-9e8e-732949b047b8)",
}

// evalRowValues are the values, as SQL, that a row of a table needs beyond the one its column's
// type gives (evalColumnValue): each a value one of the table's checks admits, or one a nullable
// column must hold for a check to pass. A table the catalog gains whose checks the typed values do
// not pass fails the test, naming the table and the refusal, until it has its values here.
// eval_rebuild_walks' next day stands past the rows' day, today, so the deletes of the project's
// day rows queue that day for the building rebuild (eval_rebuild_queue_days), and
// eval_rebuild_reverify's own row is of another family than those queued days, and is a refold
// record, since the table's check (eval_rebuild_reverify_refold_eval) admits an eval id only on one.
// eval_rebuild_moved's row is of yesterday: the test's own eval_days row, which it writes first in
// name order while the rebuild builds, has its trigger (eval_rebuild_record_moved) record today's
// day of the same key there already.
var evalRowValues = map[string]map[string]string{
	"eval_versions":              {"kind": "'legion'", "source": "'logged'", "written_via": "'seed'"},
	"eval_series":                {"role": "'headline'", "agg": "'sum'"},
	"eval_readings":              {"value": "1"},
	"eval_days_walks":            {"family": "'legion'"},
	"eval_days_serving":          {"family": "'legion'"},
	"eval_rebuild_walks":         {"family": "'legion'", "next_day": "current_date + 1"},
	"eval_rebuild_firsts":        {"family": "'legion'"},
	"eval_rebuild_days":          {"op": "'u'"},
	"eval_rebuild_members":       {"op": "'u'"},
	"eval_rebuild_range_figures": {"op": "'u'"},
	"eval_rebuild_day_figures":   {"op": "'u'"},
	"eval_rebuild_reverify":      {"family": "'figures'", "refold": "true"},
	"eval_rebuild_moved":         {"day": "current_date - 1"},
}

// evalSlug is the slug of every eval id the test writes, and the value of every text column it
// fills by type, so eval_versions' check that the id is the project key, '/' and the slug holds.
const evalSlug = "r4"

// evalColumnValue is the SQL value a column whose information_schema data_type is dataType takes in
// a row the test writes, and false for a type the test writes no value of.
func evalColumnValue(dataType string) (string, bool) {
	switch dataType {
	case "text", "character varying":
		return "'" + evalSlug + "'", true
	case "smallint", "integer", "bigint", "numeric", "real", "double precision":
		return "1", true
	case "boolean":
		return "true", true
	case "date":
		return "current_date", true
	case "timestamp with time zone":
		return "now()", true
	case "jsonb", "json":
		return "'{}'", true
	case "uuid":
		return "gen_random_uuid()", true
	case "bytea":
		return `'\x00'`, true
	case "ARRAY":
		return "'{}'", true
	}
	return "", false
}

// evalCatalogColumn is one column of a table named eval_*, as information_schema.columns lists it.
type evalCatalogColumn struct {
	name, dataType                           string
	nullable, defaulted, identity, generated bool
}

// evalCatalogTable is one base table named eval_* that has a project_key or an eval_id column.
type evalCatalogTable struct {
	name               string
	columns            []evalCatalogColumn
	projectKey, evalID bool
}

// evalCatalogTables is every base table named eval_* that has a project_key or an eval_id column,
// with its columns, by name, read from information_schema.columns.
func evalCatalogTables(t *testing.T, ctx context.Context, store *Store) []evalCatalogTable {
	t.Helper()
	rows, err := store.Pool.Query(ctx, `
		select c.table_name::text, c.column_name::text, c.data_type::text, c.is_nullable = 'YES',
		       c.column_default is not null, c.is_identity = 'YES', c.is_generated = 'ALWAYS'
		from information_schema.columns c
		join information_schema.tables t
		  on t.table_schema = c.table_schema and t.table_name = c.table_name and t.table_type = 'BASE TABLE'
		where c.table_schema = current_schema() and c.table_name like 'eval\_%'
		order by c.table_name, c.ordinal_position
	`)
	if err != nil {
		t.Fatalf("read the columns of the eval_ tables: %v", err)
	}
	var tables []evalCatalogTable
	var table string
	var column evalCatalogColumn
	if _, err := pgx.ForEachRow(rows, []any{&table, &column.name, &column.dataType, &column.nullable,
		&column.defaulted, &column.identity, &column.generated}, func() error {
		if len(tables) == 0 || tables[len(tables)-1].name != table {
			tables = append(tables, evalCatalogTable{name: table})
		}
		last := &tables[len(tables)-1]
		last.columns = append(last.columns, column)
		last.projectKey = last.projectKey || column.name == "project_key"
		last.evalID = last.evalID || column.name == "eval_id"
		return nil
	}); err != nil {
		t.Fatalf("read the columns of the eval_ tables: %v", err)
	}
	return slices.DeleteFunc(tables, func(table evalCatalogTable) bool { return !table.projectKey && !table.evalID })
}

// evalRowInsert is the insert of one row of table for the project $1: its project_key is the
// project, its eval_id the project's eval `<project>/r4`, each column values names takes that
// value, and each other column that is not null and has no default the value of its type. A
// column of a type evalColumnValue does not know is an error naming it.
func evalRowInsert(table evalCatalogTable, values map[string]string) (string, error) {
	var names, written []string
	for _, column := range table.columns {
		value, given := values[column.name]
		switch {
		case column.name == "project_key":
			value = "$1::text"
		case column.name == "eval_id":
			value = "$1::text || '/" + evalSlug + "'"
		case given:
		case column.identity || column.generated || column.nullable || column.defaulted:
			continue
		default:
			typed, known := evalColumnValue(column.dataType)
			if !known {
				return "", fmt.Errorf("its column %s is of type %s, which the test writes no value of", column.name, column.dataType)
			}
			value = typed
		}
		names = append(names, pgx.Identifier{column.name}.Sanitize())
		written = append(written, value)
	}
	return fmt.Sprintf("insert into %s (%s) values (%s)",
		pgx.Identifier{table.name}.Sanitize(), strings.Join(names, ", "), strings.Join(written, ", ")), nil
}

// evalRowsOf counts the rows of table that are the project's: its project_key is the project, or
// its eval_id begins with the project's key and '/'. A table that sets project_key null is read by
// its project_key alone.
func evalRowsOf(t *testing.T, ctx context.Context, store *Store, table evalCatalogTable, project string) int {
	t.Helper()
	var of []string
	if table.projectKey {
		of = append(of, "project_key = $1::text")
	}
	_, setsNull := evalTablesThatSetProjectKeyNull[table.name]
	if table.evalID && !setsNull {
		of = append(of, "starts_with(eval_id, $1::text || '/')")
	}
	var count int
	if err := store.Pool.QueryRow(ctx, `select count(*) from `+pgx.Identifier{table.name}.Sanitize()+
		` where `+strings.Join(of, " or "), project).Scan(&count); err != nil {
		t.Fatalf("count the rows of %s in %s: %v", project, table.name, err)
	}
	return count
}

// evalRowsWithNoProject counts the rows of table whose project_key is null.
func evalRowsWithNoProject(t *testing.T, ctx context.Context, store *Store, table string) int {
	t.Helper()
	var count int
	if err := store.Pool.QueryRow(ctx, `select count(*) from `+pgx.Identifier{table}.Sanitize()+
		` where project_key is null`).Scan(&count); err != nil {
		t.Fatalf("count the rows of %s with no project: %v", table, err)
	}
	return count
}

// TestADeletedProjectLeavesNoEvalRowBehind: an eval's id is `<project key>/<slug>`, so a project
// made again under a deleted project's key would read every eval row the deleted one left
// (dispatch://INFRA-6238/spec, R4). The test reads from information_schema.columns every base
// table named eval_* that has a project_key or an eval_id column, so a table a later change adds
// with no delete path fails it, and logs each one it examined. It writes one row of each of two
// projects into each, EVT and EVTX, built from the table's columns and their types
// (evalColumnValue) with the values its checks need (evalRowValues); a table it cannot fill fails
// it, naming the table. It deletes EVT's projects row and finds, in each table, no row of EVT and
// every row of EVTX, whose key begins with EVT's: a table that sets project_key null in place of a
// delete (evalTablesThatSetProjectKeyNull, each with its reason) holds EVT's rows with a null
// project_key instead. A rebuild is building while the project goes, with a delivery walk that has
// built today, so the deletes of EVT's day rows and members queue today for EVT into
// eval_rebuild_reverify (eval_rebuild_queue_days and eval_rebuild_queue_members), which the
// delete must remove too.
func TestADeletedProjectLeavesNoEvalRowBehind(t *testing.T) {
	ctx := context.Background()
	store := migratedEmptyStore(t)
	if _, err := store.Pool.Exec(ctx, `insert into projects (key, name, default_assignee)
		values ($1, 'Deleted', 'alice'), ($2, 'Kept', 'alice')`, deletedEvalProject, keptEvalProject); err != nil {
		t.Fatalf("seed the projects: %v", err)
	}
	var rebuild int64
	if err := store.Pool.QueryRow(ctx,
		`insert into eval_rebuilds (reason, built_by) values ('release', 'r4') returning id`).Scan(&rebuild); err != nil {
		t.Fatalf("begin a rebuild: %v", err)
	}
	if _, err := store.Pool.Exec(ctx, `insert into eval_rebuild_walks (rebuild_id, family, project_key, next_day)
		values ($1, 'delivery', '', current_date + 1)`, rebuild); err != nil {
		t.Fatalf("record the rebuild's delivery walk: %v", err)
	}

	tables := evalCatalogTables(t, ctx, store)
	if len(tables) == 0 {
		t.Fatal("the catalog holds no base table named eval_* with a project_key or an eval_id column, so the test examined none")
	}
	names := make([]string, 0, len(tables))
	for _, table := range tables {
		names = append(names, table.name)
	}
	t.Logf("examined %d tables named eval_* with a project_key or an eval_id column: %s", len(names), strings.Join(names, ", "))
	for _, name := range slices.Sorted(maps.Keys(evalTablesThatSetProjectKeyNull)) {
		if !slices.Contains(names, name) {
			t.Logf("%s sets its project_key null in place of a delete (%s); the catalog holds no such table, so it is not judged",
				name, evalTablesThatSetProjectKeyNull[name])
		}
	}

	var filled []evalCatalogTable
	for _, table := range tables {
		values := map[string]string{"rebuild_id": strconv.FormatInt(rebuild, 10)}
		maps.Copy(values, evalRowValues[table.name])
		insert, err := evalRowInsert(table, values)
		if err != nil {
			t.Errorf("the test cannot fill %s: %v", table.name, err)
			continue
		}
		wrote := true
		for _, project := range []string{deletedEvalProject, keptEvalProject} {
			if _, err := store.Pool.Exec(ctx, insert, project); err != nil {
				t.Errorf("the test cannot fill %s with a row of %s (%s): %v", table.name, project, insert, err)
				wrote = false
				break
			}
		}
		if wrote {
			filled = append(filled, table)
		}
	}

	type held struct{ deleted, kept, noProject int }
	before := map[string]held{}
	for _, table := range filled {
		counts := held{
			deleted: evalRowsOf(t, ctx, store, table, deletedEvalProject),
			kept:    evalRowsOf(t, ctx, store, table, keptEvalProject),
		}
		if _, setsNull := evalTablesThatSetProjectKeyNull[table.name]; setsNull {
			counts.noProject = evalRowsWithNoProject(t, ctx, store, table.name)
		}
		if counts.deleted == 0 || counts.kept == 0 {
			t.Errorf("%s holds %d rows of %s and %d of %s after the test wrote one of each", table.name,
				counts.deleted, deletedEvalProject, counts.kept, keptEvalProject)
		}
		before[table.name] = counts
	}

	if _, err := store.Pool.Exec(ctx, `delete from projects where key = $1`, deletedEvalProject); err != nil {
		t.Fatalf("delete %s: %v", deletedEvalProject, err)
	}

	for _, table := range filled {
		was := before[table.name]
		left := evalRowsOf(t, ctx, store, table, deletedEvalProject)
		kept := evalRowsOf(t, ctx, store, table, keptEvalProject)
		t.Logf("%s: %d rows of %s before its delete and %d after; %d rows of %s before and %d after",
			table.name, was.deleted, deletedEvalProject, left, was.kept, keptEvalProject, kept)
		if left != 0 {
			t.Errorf("%s still holds rows of the deleted project %s: %d after its delete, %d before it",
				table.name, deletedEvalProject, left, was.deleted)
		}
		if kept != was.kept {
			t.Errorf("%s holds %d rows of %s after %s's delete, want the %d it held before", table.name, kept,
				keptEvalProject, deletedEvalProject, was.kept)
		}
		if reason, setsNull := evalTablesThatSetProjectKeyNull[table.name]; setsNull {
			if noProject := evalRowsWithNoProject(t, ctx, store, table.name); noProject != was.noProject+was.deleted {
				t.Errorf("%s holds %d rows with a null project_key after %s's delete, want %d: the %d it held before and %s's %d, "+
					"since it sets project_key null in place of a delete (%s)", table.name, noProject, deletedEvalProject,
					was.noProject+was.deleted, was.noProject, deletedEvalProject, was.deleted, reason)
			}
		}
	}
}
