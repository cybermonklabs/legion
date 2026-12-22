package refs

import (
	"context"
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// backlinkCountReadsFixture is what the issue's count reads as
// TestTriggerInventoryFromIssueStatement found it at the base, 63ade0de, in statementReads.String's
// form: the inventory the triggers are held to. A statement that comes to read another relation,
// column, view or function fails the test until a person reads what changed and captures the new
// inventory, its marks among it.
const backlinkCountReadsFixture = "testdata/backlink_count_reads.txt"

// statementReads is what a statement reads, as Postgres's own pg_depend rows name it: each
// relation with the columns it reads of it, sorted, each view and each function of public, sorted,
// functions as `name(argument types)`.
type statementReads struct {
	relations map[string][]string
	views     []string
	functions []string
}

// String is the reads one to a line, as backlinkCountReadsFixture holds them.
func (reads statementReads) String() string {
	var b strings.Builder
	for _, relation := range slices.Sorted(maps.Keys(reads.relations)) {
		b.WriteString("relation " + relation + ": " + strings.Join(reads.relations[relation], ", ") + "\n")
	}
	for _, view := range reads.views {
		b.WriteString("view " + view + "\n")
	}
	for _, function := range reads.functions {
		b.WriteString("function " + function + "\n")
	}
	return b.String()
}

// fingerprintRelations is the reads' relations as issue_backlink_count_fingerprint_of takes them,
// `relation:column,column,...`.
func (reads statementReads) fingerprintRelations() []string {
	relations := make([]string, 0, len(reads.relations))
	for _, relation := range slices.Sorted(maps.Keys(reads.relations)) {
		relations = append(relations, relation+":"+strings.Join(reads.relations[relation], ","))
	}
	return relations
}

// positionalParameter is $n, a parameter of a statement or of a SQL function's body.
var positionalParameter = regexp.MustCompile(`\$([0-9]+)`)

// boundAsNulls is the query of a view that reads what body reads, body's parameters of types,
// named names where a SQL function's body may name them: a view takes no parameter, so each $n is
// written as a null of types[n-1], and body is read laterally beside one row of a null of each
// type under its name, which a name the body does not resolve to a column of its own resolves to,
// as a SQL function's own name resolution does. A typed null keeps the type of every expression,
// so Postgres analyzes the view's query as it analyzes the body, and records in pg_depend every
// relation, column and function it reads.
func boundAsNulls(body string, types, names []string) (string, error) {
	var missing string
	bound := positionalParameter.ReplaceAllStringFunc(body, func(parameter string) string {
		n, err := strconv.Atoi(parameter[1:])
		if err != nil || n < 1 || n > len(types) {
			missing = parameter
			return parameter
		}
		return "(null::" + types[n-1] + ")"
	})
	if missing != "" {
		return "", fmt.Errorf("%s names no parameter of the %d it binds", missing, len(types))
	}
	var named []string
	for i, name := range names {
		if name != "" && i < len(types) {
			named = append(named, "null::"+types[i]+" as "+pgx.Identifier{name}.Sanitize())
		}
	}
	return "select 1 as read from (select " + strings.Join(named, ", ") + ") parameters cross join lateral (" +
		strings.TrimSuffix(strings.TrimSpace(bound), ";") + ") body", nil
}

// viewReadsQuery is every relation, column and function a view's query reads, from the pg_depend
// rows of the view's rule: its schema, the relation's name and kind and the column, empty for a
// dependency on the whole relation, or the function as `name(argument types)` with its language,
// its source, its argument types and their names. The rule's dependency on its own view is left
// out.
const viewReadsQuery = `
	select coalesce(cn.nspname, pn.nspname)::text, coalesce(c.relname::text, ''), coalesce(c.relkind::text, ''),
	       coalesce(a.attname::text, ''),
	       coalesce(p.proname::text || '(' || pg_catalog.oidvectortypes(p.proargtypes) || ')', ''),
	       coalesce(l.lanname::text, ''), coalesce(p.prosrc, ''),
	       array(select pg_catalog.format_type(u.t, null) from pg_catalog.unnest(p.proargtypes::oid[]) with ordinality u (t, i) order by u.i),
	       coalesce(p.proargnames, '{}')
	from pg_catalog.pg_depend d
	join pg_catalog.pg_rewrite w on d.classid = 'pg_catalog.pg_rewrite'::regclass and d.objid = w.oid
	left join pg_catalog.pg_class c on d.refclassid = 'pg_catalog.pg_class'::regclass and c.oid = d.refobjid
	left join pg_catalog.pg_namespace cn on cn.oid = c.relnamespace
	left join pg_catalog.pg_attribute a on a.attrelid = c.oid and a.attnum = d.refobjsubid and d.refobjsubid > 0
	left join pg_catalog.pg_proc p on d.refclassid = 'pg_catalog.pg_proc'::regclass and p.oid = d.refobjid
	left join pg_catalog.pg_namespace pn on pn.oid = p.pronamespace
	left join pg_catalog.pg_language l on l.oid = p.prolang
	where w.ev_class = pg_catalog.to_regclass($1) and d.refobjid <> w.ev_class and (c.oid is not null or p.oid is not null)`

// readStatementReads is what statement reads, its parameters of types: the pg_depend rows of a
// temporary view of it, and recursively of a temporary view of each SQL function's body it calls
// and of each view it reads, in tx, which the caller rolls back. A function Postgres records no
// reads of, one in any language but sql, or a read outside public and pg_catalog, is an error:
// the reads would be incomplete.
func readStatementReads(ctx context.Context, tx pgx.Tx, statement string, types []string) (statementReads, error) {
	columns := map[string]map[string]bool{}
	views, functions := map[string]bool{}, map[string]bool{}
	var pending []string
	made := 0
	view := func(what, body string, types, names []string) error {
		bound, err := boundAsNulls(body, types, names)
		if err != nil {
			return fmt.Errorf("bind %s: %w", what, err)
		}
		made++
		name := fmt.Sprintf("backlink_reads_%d", made)
		if _, err := tx.Exec(ctx, "create temporary view "+name+" as "+bound); err != nil {
			return fmt.Errorf("make a view of %s: %w", what, err)
		}
		pending = append(pending, "pg_temp."+name)
		return nil
	}
	if err := view("the statement", statement, types, nil); err != nil {
		return statementReads{}, err
	}
	for len(pending) > 0 {
		reader := pending[0]
		pending = pending[1:]
		rows, err := tx.Query(ctx, viewReadsQuery, reader)
		if err != nil {
			return statementReads{}, fmt.Errorf("read what %s reads: %w", reader, err)
		}
		type read struct {
			schema, relation, kind, column, function, language, source string
			arguments, names                                           []string
		}
		reads, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (read, error) {
			var r read
			err := row.Scan(&r.schema, &r.relation, &r.kind, &r.column, &r.function, &r.language, &r.source, &r.arguments, &r.names)
			return r, err
		})
		if err != nil {
			return statementReads{}, fmt.Errorf("read what %s reads: %w", reader, err)
		}
		for _, r := range reads {
			switch {
			case r.schema == "pg_catalog":
			case r.schema != "public":
				return statementReads{}, fmt.Errorf("%s reads %s.%s%s, outside public", reader, r.schema, r.relation, r.function)
			case r.function != "":
				if functions[r.function] {
					continue
				}
				functions[r.function] = true
				if r.language != "sql" {
					return statementReads{}, fmt.Errorf("%s calls %s, a function in %s, whose reads Postgres does not record", reader, r.function, r.language)
				}
				if err := view(r.function, r.source, r.arguments, r.names); err != nil {
					return statementReads{}, err
				}
			case r.kind == "v" || r.kind == "m":
				if !views[r.relation] {
					views[r.relation] = true
					pending = append(pending, "public."+r.relation)
				}
			default:
				if columns[r.relation] == nil {
					columns[r.relation] = map[string]bool{}
				}
				if r.column != "" {
					columns[r.relation][r.column] = true
				}
			}
		}
	}
	reads := statementReads{relations: map[string][]string{}, views: slices.Sorted(maps.Keys(views)), functions: slices.Sorted(maps.Keys(functions))}
	for relation, read := range columns {
		reads.relations[relation] = slices.Sorted(maps.Keys(read))
	}
	return reads, nil
}

// issueStatementReads is what the issue's count reads over database: backlinkCountSQL for an
// issue's own count, its $1 the issue's key, $2 the node kinds and $3 the reader's credential.
func issueStatementReads(t *testing.T, database *store.Store) statementReads {
	t.Helper()
	ctx := context.Background()
	statement, ok := backlinkCountSQL("issue", nil, true)
	if !ok {
		t.Fatal("backlinkCountSQL answers no statement for an issue's own count")
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the reads' transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	reads, err := readStatementReads(ctx, tx, statement, []string{"text", "text[]", "jsonb"})
	if err != nil {
		t.Fatalf("read what the issue's count reads: %v", err)
	}
	return reads
}

// The bits of pg_trigger.tgtype (Postgres's catalog/pg_trigger.h, TRIGGER_TYPE_*).
const (
	markTriggerRow      = 1 << 0
	markTriggerBefore   = 1 << 1
	markTriggerInsert   = 1 << 2
	markTriggerDelete   = 1 << 3
	markTriggerUpdate   = 1 << 4
	markTriggerTruncate = 1 << 5
	markTriggerInstead  = 1 << 6
)

// markTrigger is one trigger as pg_trigger holds it, in the terms the marks are checked in: when it
// fires, on which events, for each row or statement, the transition tables it names, the columns
// an update must name, whether it has a when clause or arguments, the function it runs and
// tgenabled, 'O' for a trigger that fires in the ordinary mode of session_replication_role.
type markTrigger struct {
	timing, events, oldTable, newTable, function, enabled string
	row, qualified                                        bool
	columns, arguments                                    int
}

// String is the trigger as a failure names it.
func (trigger markTrigger) String() string {
	level := "statement"
	if trigger.row {
		level = "row"
	}
	described := trigger.timing + " " + trigger.events + ", for each " + level
	if trigger.oldTable != "" {
		described += ", old table " + trigger.oldTable
	}
	if trigger.newTable != "" {
		described += ", new table " + trigger.newTable
	}
	if trigger.columns > 0 {
		described += fmt.Sprintf(", update of %d columns", trigger.columns)
	}
	if trigger.qualified {
		described += ", with a when clause"
	}
	if trigger.arguments > 0 {
		described += fmt.Sprintf(", %d arguments", trigger.arguments)
	}
	described += ", runs " + trigger.function
	if trigger.enabled != "O" {
		described += fmt.Sprintf(", tgenabled %q", trigger.enabled)
	}
	return described
}

// wantedMarkTriggers are the four triggers that mark relation, by name, as each table that holds
// its rows carries them (backlinkMarkTriggers).
func wantedMarkTriggers(relation backlinkMarkedRelation) map[string]markTrigger {
	function := "public.issue_backlink_mark_" + relation.name
	prefix := "issue_backlink_mark_" + relation.name + "_"
	return map[string]markTrigger{
		prefix + "insert":   {timing: "after", events: "insert", newTable: "new_rows", function: function, enabled: "O"},
		prefix + "update":   {timing: "after", events: "update", oldTable: "old_rows", newTable: "new_rows", function: function, enabled: "O"},
		prefix + "delete":   {timing: "after", events: "delete", oldTable: "old_rows", function: function, enabled: "O"},
		prefix + "truncate": {timing: "before", events: "truncate", function: "public.issue_backlink_mark_truncate", enabled: "O"},
	}
}

// markTriggersQuery is every trigger named issue_backlink_mark_ of the table $1 names and of each
// of its partitions, at any depth, with each such table once with no trigger, so a table with none
// is read too.
const markTriggersQuery = `
	with recursive tree (oid) as (
		select pg_catalog.to_regclass($1)::oid
		union all
		select i.inhrelid from pg_catalog.pg_inherits i join tree on i.inhparent = tree.oid
	)
	select c.relname::text, coalesce(t.tgname::text, ''), coalesce(t.tgtype::int, 0), coalesce(t.tgenabled::text, ''),
	       coalesce(t.tgoldtable::text, ''), coalesce(t.tgnewtable::text, ''),
	       coalesce(pn.nspname::text || '.' || p.proname::text, ''),
	       coalesce(pg_catalog.cardinality(t.tgattr::int2[]), 0), t.tgqual is not null, coalesce(t.tgnargs::int, 0)
	from tree
	join pg_catalog.pg_class c on c.oid = tree.oid
	left join pg_catalog.pg_trigger t on t.tgrelid = c.oid and not t.tgisinternal and t.tgname like 'issue\_backlink\_mark\_%'
	left join pg_catalog.pg_proc p on p.oid = t.tgfoid
	left join pg_catalog.pg_namespace pn on pn.oid = p.pronamespace`

// markTriggerDifferences names every way table, and each of its partitions, differs from the four
// triggers that mark relation: each of the four missing, each one whose timing, events, level,
// transition tables, column list, when clause, arguments, function or mode differs, and each other
// trigger named issue_backlink_mark_. It is empty when they agree.
func markTriggerDifferences(t *testing.T, q store.Queryer, table string, relation backlinkMarkedRelation) []string {
	t.Helper()
	rows, err := q.Query(context.Background(), markTriggersQuery, table)
	if err != nil {
		t.Fatalf("read the mark triggers of %s: %v", table, err)
	}
	type held struct {
		table, name string
		trigger     markTrigger
	}
	triggers, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (held, error) {
		var h held
		var tgtype int
		err := row.Scan(&h.table, &h.name, &tgtype, &h.trigger.enabled, &h.trigger.oldTable, &h.trigger.newTable,
			&h.trigger.function, &h.trigger.columns, &h.trigger.qualified, &h.trigger.arguments)
		h.trigger.row = tgtype&markTriggerRow != 0
		switch {
		case tgtype&markTriggerInstead != 0:
			h.trigger.timing = "instead of"
		case tgtype&markTriggerBefore != 0:
			h.trigger.timing = "before"
		default:
			h.trigger.timing = "after"
		}
		var events []string
		for _, event := range []struct {
			bit  int
			name string
		}{{markTriggerInsert, "insert"}, {markTriggerUpdate, "update"}, {markTriggerDelete, "delete"}, {markTriggerTruncate, "truncate"}} {
			if tgtype&event.bit != 0 {
				events = append(events, event.name)
			}
		}
		h.trigger.events = strings.Join(events, " or ")
		return h, err
	})
	if err != nil {
		t.Fatalf("read the mark triggers of %s: %v", table, err)
	}
	if len(triggers) == 0 {
		return []string{table + ": no such relation"}
	}
	byTable := map[string]map[string]markTrigger{}
	for _, h := range triggers {
		if byTable[h.table] == nil {
			byTable[h.table] = map[string]markTrigger{}
		}
		if h.name != "" {
			byTable[h.table][h.name] = h.trigger
		}
	}
	want := wantedMarkTriggers(relation)
	var differences []string
	for _, held := range slices.Sorted(maps.Keys(byTable)) {
		installed := byTable[held]
		for _, name := range slices.Sorted(maps.Keys(want)) {
			got, found := installed[name]
			switch {
			case !found:
				differences = append(differences, fmt.Sprintf("%s: missing %s (%s)", held, name, want[name]))
			case got != want[name]:
				differences = append(differences, fmt.Sprintf("%s: %s is %s, want %s", held, name, got, want[name]))
			}
		}
		for _, name := range slices.Sorted(maps.Keys(installed)) {
			if _, wanted := want[name]; !wanted {
				differences = append(differences, fmt.Sprintf("%s: %s (%s) is not one of the four triggers that mark %s", held, name, installed[name], relation.name))
			}
		}
	}
	return differences
}

// installedFunctionSource is the source of the function signature names, as pg_proc.prosrc holds
// it, and false where there is none.
func installedFunctionSource(t *testing.T, q store.Queryer, signature string) (string, bool) {
	t.Helper()
	var source *string
	if err := q.QueryRow(context.Background(), `select (select p.prosrc from pg_catalog.pg_proc p where p.oid = pg_catalog.to_regprocedure($1))`, signature).Scan(&source); err != nil {
		t.Fatalf("read the source of %s: %v", signature, err)
	}
	if source == nil {
		return "", false
	}
	return *source, true
}

// requireFunctionSource fails t where the installed source of signature is not source.
func requireFunctionSource(t *testing.T, q store.Queryer, signature, source, renderer string) {
	t.Helper()
	installed, ok := installedFunctionSource(t, q, signature)
	switch {
	case !ok:
		t.Errorf("no function %s is installed", signature)
	case installed != source:
		t.Errorf("%s is not the text %s writes:\ninstalled: %s\nwritten:   %s", signature, renderer, installed, source)
	}
}

// partitionedRefs makes refs_partitioned, a copy of refs partitioned by to_kind into
// refs_partitioned_issues, for links to an issue, and refs_partitioned_others, with refs' four
// triggers on the parent and on each leaf triggered names: no relation the count reads is
// partitioned today, and this one stands in for one that could be. It commits.
func partitionedRefs(t *testing.T, database *store.Store, triggered ...string) {
	t.Helper()
	statements := `create table public.refs_partitioned (like public.refs including defaults) partition by list (to_kind);
		create table public.refs_partitioned_issues partition of public.refs_partitioned for values in ('issue');
		create table public.refs_partitioned_others partition of public.refs_partitioned default;` + "\n"
	refsRelation := markedRelation(t, "refs")
	for _, table := range append([]string{"refs_partitioned"}, triggered...) {
		statements += backlinkMarkTriggers(refsRelation, table)
	}
	if _, err := database.Pool.Exec(context.Background(), statements); err != nil {
		t.Fatalf("make the partitioned copy of refs: %v", err)
	}
}

// markedRelation is the entry of backlinkMarkedRelations named name.
func markedRelation(t *testing.T, name string) backlinkMarkedRelation {
	t.Helper()
	index := slices.IndexFunc(backlinkMarkedRelations, func(relation backlinkMarkedRelation) bool { return relation.name == name })
	if index < 0 {
		t.Fatalf("backlinkMarkedRelations holds no %s", name)
	}
	return backlinkMarkedRelations[index]
}

// backlinkFingerprint is issue_backlink_count_fingerprint_of over the build's own lists, read
// through q.
func backlinkFingerprint(t *testing.T, q store.Queryer) string {
	t.Helper()
	var fingerprint string
	if err := q.QueryRow(context.Background(), `select public.issue_backlink_count_fingerprint_of($1, $2, $3)`,
		backlinkCountRelations, backlinkCountViews, backlinkCountFunctions).Scan(&fingerprint); err != nil {
		t.Fatalf("read the catalog's fingerprint: %v", err)
	}
	return fingerprint
}

// The inventory reads the relations, columns, views and functions the issue's count reads from
// Postgres itself, the pg_depend rows of a temporary
// view of the statement and, recursively, of each SQL function's body it calls and each view it
// reads, and holds them to the inventory captured at the base (backlinkCountReadsFixture) and to
// backlinkMarkedRelations. Then, for each relation it reads, and each of the relation's
// partitions, it requires the four triggers that mark it, each with its timing, level, event,
// transition tables and function, and the relation's function as backlinkMarkFunction writes it
// from the table, which holds the migration's trigger text to the Go table. No relation the
// count reads is partitioned, so partitioned-copy makes a partitioned copy of refs to show a
// write into a leaf and one through the parent each leave their mark; missing-trigger-fails
// drops a trigger, and leaves a leaf without its own, and requires the check to name each; and
// fingerprint-covers-the-statement holds the build's dependency lists to the same reads and
// shows both issue_backlink_count_fingerprint_of and G2 itself, using the stored read's G2 SQL,
// move with counted changes, while an unrelated table and an unread column move neither.
func TestTriggerInventoryFromIssueStatement(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	found := issueStatementReads(t, database)
	fixture, err := os.ReadFile(backlinkCountReadsFixture)
	if err != nil {
		t.Fatalf("read the captured inventory: %v", err)
	}
	var captured strings.Builder
	for _, line := range strings.SplitAfter(string(fixture), "\n") {
		if line != "" && !strings.HasPrefix(line, "#") {
			captured.WriteString(line)
		}
	}
	if found.String() != captured.String() {
		t.Errorf("the issue's count reads, as pg_depend names it:\n%s\nand %s holds:\n%s", found, backlinkCountReadsFixture, captured.String())
	}
	requireFunctionSource(t, database.Pool, "public.issue_backlink_mark_truncate()", backlinkMarkTruncateSource, "backlinkMarkTruncateSource")
	// Read before partitioned-copy adds triggers of its own to this database, and held to another
	// database's in fingerprint-covers-the-statement.
	var elsewhere string
	elsewhereErr := database.Pool.QueryRow(ctx, `select public.issue_backlink_count_fingerprint_of($1, $2, $3)`,
		backlinkCountRelations, backlinkCountViews, backlinkCountFunctions).Scan(&elsewhere)

	marked := map[string]backlinkMarkedRelation{}
	for _, relation := range backlinkMarkedRelations {
		marked[relation.name] = relation
	}
	relations := slices.Sorted(maps.Keys(marked))
	for relation := range found.relations {
		if !slices.Contains(relations, relation) {
			relations = append(relations, relation)
		}
	}
	slices.Sort(relations)
	for _, name := range relations {
		t.Run(name, func(t *testing.T) {
			relation, isMarked := marked[name]
			columns, isRead := found.relations[name]
			switch {
			case !isMarked:
				t.Fatalf("the issue's count reads %s (%s), and backlinkMarkedRelations marks no write of it", name, strings.Join(columns, ", "))
			case !isRead:
				t.Fatalf("backlinkMarkedRelations marks %s, which the issue's count does not read", name)
			}
			if !slices.Equal(relation.counted, columns) {
				t.Errorf("backlinkMarkedRelations counts %q of %s, and the count reads %q", relation.counted, name, columns)
			}
			if differences := markTriggerDifferences(t, database.Pool, name, relation); len(differences) > 0 {
				t.Errorf("%s's triggers differ from the four that mark it:\n%s", name, strings.Join(differences, "\n"))
			}
			requireFunctionSource(t, database.Pool, "public.issue_backlink_mark_"+name+"()", backlinkMarkFunction(relation), "backlinkMarkFunction")
		})
	}

	t.Run("partitioned-copy", func(t *testing.T) {
		partitionedRefs(t, database, "refs_partitioned_issues", "refs_partitioned_others")
		refsRelation := markedRelation(t, "refs")
		if differences := markTriggerDifferences(t, database.Pool, "refs_partitioned", refsRelation); len(differences) > 0 {
			t.Errorf("the partitioned copy's triggers differ from the four that mark refs:\n%s", strings.Join(differences, "\n"))
		}
		// A write into a leaf marks through the leaf's own triggers, and one through the parent
		// through the parent's alone, Postgres firing a statement trigger only on the table the
		// statement names, so neither is marked twice and neither goes unmarked. Every table of the
		// copy runs refs' function, whose marks name refs.
		t.Run("into-a-leaf", func(t *testing.T) {
			requireMarks(t, marksOfOneWrite(t, database, func(tx pgx.Tx) {
				execFixture(t, tx, "cite ACME-1 in the leaf", `insert into public.refs_partitioned_issues (from_kind, from_id, to_kind, to_id, kind)
					values ('comment', 'leaf', 'issue', 'ACME-1', 'mentions')`)
			}), []backlinkMark{newBacklinkMark("refs", "insert", []string{"ACME-1"})})
		})
		t.Run("through-the-parent", func(t *testing.T) {
			requireMarks(t, marksOfOneWrite(t, database, func(tx pgx.Tx) {
				execFixture(t, tx, "cite into both leaves through the parent", `insert into public.refs_partitioned (from_kind, from_id, to_kind, to_id, kind)
					values ('comment', 'parent', 'artifact', 'ACME/notes', 'mentions'), ('comment', 'parent', 'issue', 'ACME-2', 'mentions')`)
			}), []backlinkMark{newBacklinkMark("refs", "insert", []string{"ACME-2"}, [2]string{"comment", "parent"})})
		})
		// An update through the parent that moves a row from one leaf to the other, which
		// Postgres runs as a delete from the one and an insert into the other, hands the
		// parent's update trigger the row before and after.
		t.Run("from-one-leaf-to-another", func(t *testing.T) {
			requireMarks(t, marksOfOneWrite(t, database, func(tx pgx.Tx) {
				execFixture(t, tx, "cite ACME-3 in the leaf", `insert into public.refs_partitioned_issues (from_kind, from_id, to_kind, to_id, kind)
					values ('comment', 'moved', 'issue', 'ACME-3', 'mentions')`)
				execFixture(t, tx, "move the row to the other leaf", `update public.refs_partitioned set to_kind = 'artifact' where from_id = 'moved'`)
			}), []backlinkMark{
				newBacklinkMark("refs", "insert", []string{"ACME-3"}),
				newBacklinkMark("refs", "update", []string{"ACME-3"}, [2]string{"comment", "moved"}),
			})
		})
	})

	t.Run("missing-trigger-fails", func(t *testing.T) {
		other := storetest.Open(t)
		if _, err := other.Pool.Exec(ctx, `drop trigger issue_backlink_mark_issue_links_update on public.issue_links`); err != nil {
			t.Fatalf("drop a trigger of issue_links: %v", err)
		}
		differences := markTriggerDifferences(t, other.Pool, "issue_links", markedRelation(t, "issue_links"))
		if len(differences) != 1 || !strings.HasPrefix(differences[0], "issue_links: missing issue_backlink_mark_issue_links_update ") {
			t.Errorf("with issue_backlink_mark_issue_links_update dropped the check found %q, want that trigger named alone", differences)
		}
		partitionedRefs(t, other, "refs_partitioned_issues")
		differences = markTriggerDifferences(t, other.Pool, "refs_partitioned", markedRelation(t, "refs"))
		var leaf []string
		for _, difference := range differences {
			if strings.HasPrefix(difference, "refs_partitioned_others: missing issue_backlink_mark_refs_") {
				leaf = append(leaf, difference)
			}
		}
		if len(differences) != 4 || len(leaf) != 4 {
			t.Errorf("with refs_partitioned_others carrying no trigger the check found %q, want its four named alone", differences)
		}
	})

	t.Run("fingerprint-covers-the-statement", func(t *testing.T) {
		if relations := found.fingerprintRelations(); !slices.Equal(backlinkCountRelations, relations) {
			t.Errorf("backlinkCountRelations is %q, and the statement reads %q", backlinkCountRelations, relations)
		}
		if !slices.Equal(backlinkCountViews, found.views) {
			t.Errorf("backlinkCountViews is %q, and the statement reads %q", backlinkCountViews, found.views)
		}
		if !slices.Equal(backlinkCountFunctions, found.functions) {
			t.Errorf("backlinkCountFunctions is %q, and the statement calls %q", backlinkCountFunctions, found.functions)
		}
		other := storetest.Open(t)
		fingerprint := backlinkFingerprint(t, other.Pool)
		if elsewhereErr != nil {
			t.Fatalf("read the catalog's fingerprint of the test's first database: %v", elsewhereErr)
		}
		if elsewhere != fingerprint {
			t.Errorf("two databases of one schema answer the fingerprints %s and %s: it must read no oid", fingerprint, elsewhere)
		}
		process := newBacklinkProcess(t, other, "backlink-catalog-guard", thisBacklinkBuild())
		definition := process.current(t)
		build := thisBacklinkBuild()
		// Compare G2 itself using the stored read's SQL, not a copy. A stored read could answer
		// through the fingerprint fallback even when its G2 stamp no longer matches.
		guardMatches := func(q store.Queryer) bool {
			t.Helper()
			stamp, _ := registeredCatalogRows(t, q, definition.ID)
			var matches bool
			if err := q.QueryRow(ctx, `select (`+backlinkCatalogRowsSQL("$1", "$2", "$3")+`) = $4`,
				build.relations, build.views, build.functions, stamp).Scan(&matches); err != nil {
				t.Fatalf("compare G2 with its registered stamp: %v", err)
			}
			return matches
		}
		if !guardMatches(other.Pool) {
			t.Fatal("G2 rejects the catalog its definition was just registered over")
		}
		for _, change := range []struct {
			name, statement string
			moves           bool
		}{
			{"a-counted-column-made-nullable", `alter table public.refs alter column kind drop not null`, true},
			{"a-counted-column-renamed", `alter table public.issue_links rename column target_key to target`, true},
			{"a-counted-functions-body", `create or replace function public.block_ref_listed(to_types text[], to_id text) returns boolean language sql stable as $$ select $1 is null $$`, true},
			{"a-mark-trigger-made-again", `drop trigger issue_backlink_mark_refs_update on public.refs;
				create trigger issue_backlink_mark_refs_update after update on public.refs for each statement execute function public.issue_backlink_mark_refs()`, true},
			{"a-mark-triggers-function", `create or replace function public.issue_backlink_mark_refs() returns trigger language plpgsql as $$ begin return null; end $$`, true},
			{"a-mark-trigger-dropped", `drop trigger issue_backlink_mark_issues_truncate on public.issues`, true},
			{"an-unrelated-table", `create table public.backlink_fingerprint_unrelated (id int primary key)`, false},
			{"a-column-the-statement-does-not-read", `alter table public.issues add column backlink_fingerprint_unread text`, false},
		} {
			t.Run(change.name, func(t *testing.T) {
				tx, err := other.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin: %v", err)
				}
				defer func() { _ = tx.Rollback(ctx) }()
				if _, err := tx.Exec(ctx, change.statement); err != nil {
					t.Fatalf("make the change: %v", err)
				}
				changed := backlinkFingerprint(t, tx)
				switch {
				case change.moves && changed == fingerprint:
					t.Errorf("the fingerprint stayed %s, and the change is of what the statement reads", fingerprint)
				case !change.moves && changed != fingerprint:
					t.Errorf("the fingerprint moved from %s to %s, and the change is of nothing the statement reads", fingerprint, changed)
				}
				switch matches := guardMatches(tx); {
				case change.moves && matches:
					t.Error("G2 still matches the registered stamp, and the change is of what the statement reads")
				case !change.moves && !matches:
					t.Error("G2 no longer matches the registered stamp, and the change is of nothing the statement reads")
				}
			})
		}
	})
}

// backlinkMark is one raw mark: its relation and operation, and the issues and node pairs it names.
type backlinkMark struct {
	relation, op string
	issues       []string
	nodes        [][2]string
}

// newBacklinkMark is a mark with its issues and nodes sorted in byte order, as the triggers sort
// them.
func newBacklinkMark(relation, op string, issues []string, nodes ...[2]string) backlinkMark {
	issues = slices.Sorted(slices.Values(issues))
	slices.SortFunc(nodes, func(a, b [2]string) int {
		return strings.Compare(a[0]+"\x00"+a[1], b[0]+"\x00"+b[1])
	})
	if issues == nil {
		issues = []string{}
	}
	if nodes == nil {
		nodes = [][2]string{}
	}
	return backlinkMark{relation: relation, op: op, issues: issues, nodes: nodes}
}

// String is the mark as a failure names it.
func (mark backlinkMark) String() string {
	return fmt.Sprintf("%s %s issues %q nodes %q", mark.relation, mark.op, mark.issues, mark.nodes)
}

// readMarks is every raw mark above after, in id order.
func readMarks(t *testing.T, q store.Queryer, after int64) []backlinkMark {
	t.Helper()
	rows, err := q.Query(context.Background(), `select relation, op, issues, nodes from public.issue_backlink_marks where id > $1 order by id`, after)
	if err != nil {
		t.Fatalf("read the marks: %v", err)
	}
	marks, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (backlinkMark, error) {
		var mark backlinkMark
		err := row.Scan(&mark.relation, &mark.op, &mark.issues, &mark.nodes)
		return mark, err
	})
	if err != nil {
		t.Fatalf("read the marks: %v", err)
	}
	return marks
}

// lastMark is the id of the newest raw mark q sees, 0 for none.
func lastMark(t *testing.T, q store.Queryer) int64 {
	t.Helper()
	var id int64
	if err := q.QueryRow(context.Background(), `select coalesce(max(id), 0) from public.issue_backlink_marks`).Scan(&id); err != nil {
		t.Fatalf("read the last mark: %v", err)
	}
	return id
}

// marksOfOneWrite runs write alone in a transaction of its own and answers the marks it left, read
// in that transaction, which it then rolls back, so every write is made over the same rows.
func marksOfOneWrite(t *testing.T, database *store.Store, write func(tx pgx.Tx)) []backlinkMark {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the write: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	after := lastMark(t, tx)
	write(tx)
	return readMarks(t, tx, after)
}

// requireMarks fails t unless got are want, in any order: the marks of one statement's cascades
// are made in the order Postgres runs their triggers.
func requireMarks(t *testing.T, got, want []backlinkMark) {
	t.Helper()
	order := func(a, b backlinkMark) int { return strings.Compare(a.String(), b.String()) }
	got, want = slices.SortedFunc(slices.Values(got), order), slices.SortedFunc(slices.Values(want), order)
	if !slices.EqualFunc(got, want, func(a, b backlinkMark) bool { return a.String() == b.String() }) {
		t.Errorf("the write left the marks\n%s\nwant\n%s", marksText(got), marksText(want))
	}
}

func marksText(marks []backlinkMark) string {
	if len(marks) == 0 {
		return "  none"
	}
	lines := make([]string, len(marks))
	for i, mark := range marks {
		lines[i] = "  " + mark.String()
	}
	return strings.Join(lines, "\n")
}

// markSeed is the rows TestEveryCountedWriteLeavesItsMark writes each relation's writes over: five
// issues of ACME, ACME-2 a child of ACME-1, ACME-3 blocked by ACME-1 and ACME-5 named by no row;
// ACME-1's spec with one block, which cites ACME-2 and the notes document; an issue's node and
// the block's; the block's mention of ACME-2 as a tuple; a comment's mention of ACME-3 and the
// spec's of the notes in refs; and of each item kind an item with a first block citing ACME-2,
// and a second item. After commit, newMarkSeed removes only ACME-5's derived issue_resolved row
// to preserve the unreferenced leaf the key-update case requires; otherwise
// issue_resolved_issue_key_fkey would refuse that update.
type markSeed struct {
	specID, specRef, notesID, notesRef, specBlock string
	tuple                                         int64
	comment                                       string
	items                                         map[ItemKind][2]string
}

func newMarkSeed(t *testing.T, database *store.Store) markSeed {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the seed: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	createReferenceProject(t, tx, "ACME")
	for number, parent := range []string{"", "ACME-1", "", "", ""} {
		execFixture(t, tx, fmt.Sprintf("create ACME-%d", number+1), `
			insert into issues (key, project_key, number, title, parent_key, created_by, rank)
			values ($1, 'ACME', $2, 'Marked', nullif($3, ''), '{"kind":"user","id":"alice"}', 'U')
		`, fmt.Sprintf("ACME-%d", number+1), number+1, parent)
	}
	execFixture(t, tx, "block ACME-1", `insert into issue_links (issue_key, kind, target_key) values ('ACME-3', 'blocked_by', 'ACME-1')`)
	seed := markSeed{items: map[ItemKind][2]string{}}
	seed.specID, seed.specRef = createReferenceArtifact(t, tx, "ACME-1", "ACME", "spec")
	seed.notesID, seed.notesRef = createReferenceArtifact(t, tx, "", "ACME", "notes")
	seed.specBlock = seed.specRef + "#b1"
	execFixture(t, tx, "index the spec's block", `
		insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at)
		values ($1::uuid, 'b1', $2, 'paragraph', 'sha', 'excerpt', 1, now())
	`, seed.specID, seed.specBlock)
	execFixture(t, tx, "store the nodes", `
		insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event)
		values ('issue', 'ACME-4', 'issue', 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0),
		       ('block', $1, 'paragraph', 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0)
	`, seed.specBlock)
	execFixture(t, tx, "cite ACME-2 and the notes from the spec's block", `
		insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version)
		values ($1::uuid, 'b1', $2, 'issue', 'ACME-2', 'mentions', 1), ($1::uuid, 'b1', $2, 'artifact', $3, 'mentions', 1)
	`, seed.specID, seed.specBlock, seed.notesRef)
	if err := tx.QueryRow(ctx, `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
		values ('block', $1, 'mentions', 'issue', 'ACME-2', now(), '{"kind":"user","id":"alice"}', 0, true)
		returning seq
	`, seed.specBlock).Scan(&seed.tuple); err != nil {
		t.Fatalf("state the block's mention: %v", err)
	}
	seed.comment = createReferenceComment(t, tx, "ACME-1")
	execFixture(t, tx, "cite ACME-3 from the comment and the notes from the spec", `
		insert into refs (from_kind, from_id, to_kind, to_id, kind)
		values ('comment', $1, 'issue', 'ACME-3', 'mentions'), ('artifact', $2, 'artifact', $3, 'mentions')
	`, seed.comment, seed.specID, seed.notesRef)
	for _, kind := range itemKinds {
		var ids [2]string
		for i := range ids {
			switch kind {
			case ItemComment:
				ids[i] = createReferenceComment(t, tx, "ACME-1")
			case ItemMessage:
				ids[i] = scanFixture(t, tx, "create a message", `
					insert into messages (issue_key, author, body) values ('ACME-1', '{"kind":"user","id":"alice"}', 'marked')
					returning id::text`)
			case ItemAsk:
				ids[i] = scanFixture(t, tx, "create an ask", `
					insert into asks (issue_key, author, question) values ('ACME-1', '{"kind":"user","id":"alice"}', 'marked?')
					returning id::text`)
			}
		}
		seed.items[kind] = ids
		insertItemBlock(t, tx, kind, ids[0], "b1", 0)
		insertItemBlockRef(t, tx, kind, ids[0], "b1", "issue", "ACME-2")
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the seed: %v", err)
	}
	// Delete after commit: the deferred issues_issue_resolved_insert trigger creates ACME-5's row then.
	if _, err := database.Pool.Exec(ctx, `delete from issue_resolved where issue_key = 'ACME-5'`); err != nil {
		t.Fatalf("remove ACME-5's row of issue_resolved: %v", err)
	}
	return seed
}

func insertItemBlock(t *testing.T, tx pgx.Tx, kind ItemKind, item, block string, position int) {
	t.Helper()
	tables, err := kind.tables()
	if err != nil {
		t.Fatal(err)
	}
	columns, values := tables.item+", block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_at", "$1::uuid, $2, $3, $4, 'paragraph', 'sha', 'excerpt', now(), now()"
	if tables.revisions() {
		columns, values = columns+", changed_revision", values+", 1"
	}
	execFixture(t, tx, "index "+tables.blocks+" "+block, `insert into `+tables.blocks+` (`+columns+`) values (`+values+`)`,
		item, block, itemBlockNodeID(kind, item, block), position)
}

func insertItemBlockRef(t *testing.T, tx pgx.Tx, kind ItemKind, item, block, toKind, toID string) {
	t.Helper()
	tables, err := kind.tables()
	if err != nil {
		t.Fatal(err)
	}
	execFixture(t, tx, "cite "+toID+" from "+tables.refs, `insert into `+tables.refs+` (`+tables.item+`, block_id, from_node, to_kind, to_id, kind)
		values ($1::uuid, $2, $3, $4, $5, 'mentions')`, item, block, itemBlockNodeID(kind, item, block), toKind, toID)
}

// markCase is one write of a relation, alone in its transaction, and the marks it must leave; a
// write whose marks depend on what it wrote answers them itself.
type markCase struct {
	name  string
	write func(t *testing.T, tx pgx.Tx) []backlinkMark
}

// statementCase is a case of one statement and the marks it leaves.
func statementCase(name, statement string, want ...backlinkMark) markCase {
	return markCase{name: name, write: func(t *testing.T, tx pgx.Tx) []backlinkMark {
		t.Helper()
		execFixture(t, tx, name, statement)
		if want == nil {
			return []backlinkMark{}
		}
		return want
	}}
}

// quoted is value as a SQL string literal.
func quoted(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "''") + "'"
}

// markCases are the writes of each marked relation over seed: an insert, an update of each column
// the count reads (named "update <column>"), an update of a column it does not read, which leaves
// no mark, and a delete; for issues also an update of last_seq alone, which the event broker makes
// at each event of the issue and which leaves no mark. Each relation's truncate is
// TestEveryCountedWriteLeavesItsMark's own.
func markCases(seed markSeed) map[string][]markCase {
	issue := func(op string, relation string, issues []string, nodes ...[2]string) backlinkMark {
		return newBacklinkMark(relation, op, issues, nodes...)
	}
	spec, specBlock, notes := quoted(seed.specID), quoted(seed.specBlock), quoted(seed.notesRef)
	comment := quoted(seed.comment)
	cases := map[string][]markCase{
		"refs": {
			statementCase("insert", `insert into refs (from_kind, from_id, to_kind, to_id, kind) values ('comment', `+comment+`, 'issue', 'ACME-4', 'mentions'), ('comment', `+comment+`, 'artifact', `+notes+`, 'mentions')`,
				issue("insert", "refs", []string{"ACME-4"}, [2]string{"comment", seed.comment})),
			statementCase("update to_kind", `update refs set to_kind = 'artifact' where to_id = 'ACME-3'`,
				issue("update", "refs", []string{"ACME-3"}, [2]string{"comment", seed.comment})),
			statementCase("update to_id", `update refs set to_id = 'ACME-5' where to_id = 'ACME-3'`,
				issue("update", "refs", []string{"ACME-3", "ACME-5"})),
			statementCase("update from_kind", `update refs set from_kind = 'message' where to_id = 'ACME-3'`,
				issue("update", "refs", []string{"ACME-3"})),
			statementCase("update from_id", `update refs set from_id = 'another' where to_id = 'ACME-3'`,
				issue("update", "refs", []string{"ACME-3"})),
			statementCase("update kind", `update refs set kind = 'cites' where to_id = 'ACME-3'`,
				issue("update", "refs", []string{"ACME-3"})),
			statementCase("update of an uncounted column", `update refs set excerpt_text = 'quoted'`),
			statementCase("delete", `delete from refs`,
				issue("delete", "refs", []string{"ACME-3"}, [2]string{"artifact", seed.specID})),
		},
		"block_refs": {
			statementCase("insert", `insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version) values (`+spec+`, 'b1', `+specBlock+`, 'issue', 'ACME-4', 'mentions', 1)`,
				issue("insert", "block_refs", []string{"ACME-4"})),
			statementCase("update to_kind", `update block_refs set to_kind = 'artifact' where to_id = 'ACME-2'`,
				issue("update", "block_refs", []string{"ACME-2"}, [2]string{"block", seed.specBlock})),
			statementCase("update to_id", `update block_refs set to_id = 'ACME-5' where to_id = 'ACME-2'`,
				issue("update", "block_refs", []string{"ACME-2", "ACME-5"})),
			statementCase("update to_types", `update block_refs set to_types = '{paragraph}' where to_id = 'ACME-2'`,
				issue("update", "block_refs", []string{"ACME-2"})),
			statementCase("update node_kind", `update block_refs set node_kind = 'block' where to_id = 'ACME-2'`,
				issue("update", "block_refs", []string{"ACME-2"})),
			statementCase("update node_address", `update block_refs set node_address = `+specBlock+` where to_id = 'ACME-2'`,
				issue("update", "block_refs", []string{"ACME-2"})),
			statementCase("update from_node", `update block_refs set from_node = 'elsewhere' where to_id = 'ACME-2'`,
				issue("update", "block_refs", []string{"ACME-2"})),
			statementCase("update kind", `update block_refs set kind = 'cites' where to_id = 'ACME-2'`,
				issue("update", "block_refs", []string{"ACME-2"})),
			statementCase("update artifact_id", `update block_refs set artifact_id = `+quoted(seed.notesID)+` where to_id = 'ACME-2'`,
				issue("update", "block_refs", []string{"ACME-2"})),
			statementCase("update of an uncounted column", `update block_refs set created_version = 2`),
			statementCase("delete", `delete from block_refs`,
				issue("delete", "block_refs", []string{"ACME-2"}, [2]string{"block", seed.specBlock})),
		},
		"document_blocks": {
			statementCase("insert", `insert into document_blocks (artifact_id, block_id, node_id, type, text_sha256, excerpt, changed_version, changed_at) values (`+spec+`, 'b2', `+quoted(seed.specRef+"#b2")+`, 'paragraph', 'sha', 'excerpt', 1, now())`,
				issue("insert", "document_blocks", nil, [2]string{"block", seed.specRef + "#b2"})),
			statementCase("update node_id", `update document_blocks set node_id = `+quoted(seed.specRef+"#b9"),
				issue("update", "document_blocks", nil, [2]string{"block", seed.specBlock}, [2]string{"block", seed.specRef + "#b9"})),
			statementCase("update type", `update document_blocks set type = 'heading'`,
				issue("update", "document_blocks", nil, [2]string{"block", seed.specBlock})),
			statementCase("update of an uncounted column", `update document_blocks set excerpt = 'edited'`),
			statementCase("delete", `delete from document_blocks`,
				issue("delete", "document_blocks", nil, [2]string{"block", seed.specBlock})),
		},
		"graph_nodes": {
			statementCase("insert", `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event) values ('comment', `+comment+`, 'comment', 'project', 'live', now(), '{"kind":"user","id":"alice"}', 0)`,
				issue("insert", "graph_nodes", nil, [2]string{"comment", seed.comment})),
			statementCase("update attributes", `update graph_nodes set attributes = '{"title":"t"}' where id = 'ACME-4'`,
				issue("update", "graph_nodes", []string{"ACME-4"}, [2]string{"issue", "ACME-4"})),
			statementCase("update id", `update graph_nodes set id = 'ACME-5' where id = 'ACME-4'`,
				issue("update", "graph_nodes", []string{"ACME-4", "ACME-5"}, [2]string{"issue", "ACME-4"}, [2]string{"issue", "ACME-5"})),
			statementCase("update kind", `update graph_nodes set kind = 'ask_block' where kind = 'block'`,
				issue("update", "graph_nodes", nil, [2]string{"ask_block", seed.specBlock}, [2]string{"block", seed.specBlock})),
			statementCase("update made_by", `update graph_nodes set made_by = '{"kind":"user","id":"bob"}' where id = 'ACME-4'`,
				issue("update", "graph_nodes", []string{"ACME-4"}, [2]string{"issue", "ACME-4"})),
			statementCase("update state", `update graph_nodes set state = 'gone' where id = 'ACME-4'`,
				issue("update", "graph_nodes", []string{"ACME-4"}, [2]string{"issue", "ACME-4"})),
			statementCase("update visibility", `update graph_nodes set visibility = 'author' where id = 'ACME-4'`,
				issue("update", "graph_nodes", []string{"ACME-4"}, [2]string{"issue", "ACME-4"})),
			statementCase("update of an uncounted column", `update graph_nodes set made_at = now() - interval '1 day' where kind in ('issue', 'block')`),
			statementCase("delete", `delete from graph_nodes where kind in ('issue', 'block')`,
				issue("delete", "graph_nodes", []string{"ACME-4"}, [2]string{"block", seed.specBlock}, [2]string{"issue", "ACME-4"})),
		},
		"graph_tuples": {
			statementCase("insert", `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event) values ('block', `+specBlock+`, 'mentions', 'issue', 'ACME-4', now(), '{}', 0), ('block', `+specBlock+`, 'mentions', 'artifact', `+notes+`, now(), '{}', 0)`,
				issue("insert", "graph_tuples", []string{"ACME-4"}, [2]string{"block", seed.specBlock})),
			statementCase("update asserted", `update graph_tuples set asserted = false where to_id = 'ACME-2'`,
				issue("update", "graph_tuples", []string{"ACME-2"})),
			statementCase("update from_id", `update graph_tuples set from_id = 'elsewhere' where to_id = 'ACME-2'`,
				issue("update", "graph_tuples", []string{"ACME-2"})),
			statementCase("update from_kind", `update graph_tuples set from_kind = 'comment' where to_id = 'ACME-2'`,
				issue("update", "graph_tuples", []string{"ACME-2"})),
			statementCase("update kind", `update graph_tuples set kind = 'cites' where to_id = 'ACME-2'`,
				issue("update", "graph_tuples", []string{"ACME-2"})),
			statementCase("update seq", fmt.Sprintf(`update graph_tuples set seq = seq + 1000000 where seq = %d`, seed.tuple),
				issue("update", "graph_tuples", []string{"ACME-2"})),
			statementCase("update to_id", `update graph_tuples set to_id = 'ACME-5' where to_id = 'ACME-2'`,
				issue("update", "graph_tuples", []string{"ACME-2", "ACME-5"})),
			statementCase("update to_kind", `update graph_tuples set to_kind = 'artifact' where to_id = 'ACME-2'`,
				issue("update", "graph_tuples", []string{"ACME-2"}, [2]string{"block", seed.specBlock})),
			statementCase("update of an uncounted column", `update graph_tuples set who = '{"kind":"user","id":"bob"}' where to_id = 'ACME-2'`),
			statementCase("delete", `delete from graph_tuples where to_id = 'ACME-2'`,
				issue("delete", "graph_tuples", []string{"ACME-2"})),
		},
		"artifacts": {
			{name: "insert", write: func(t *testing.T, tx pgx.Tx) []backlinkMark {
				id, ref := createReferenceArtifact(t, tx, "ACME-2", "ACME", "brief")
				return []backlinkMark{issue("insert", "artifacts", []string{"ACME-2"}, [2]string{"artifact", ref}, [2]string{"artifact-id", id})}
			}},
			{name: "update id", write: func(t *testing.T, tx pgx.Tx) []backlinkMark {
				id := scanFixture(t, tx, "give the notes a new id", `update artifacts set id = gen_random_uuid() where id = $1::uuid returning id::text`, seed.notesID)
				return []backlinkMark{issue("update", "artifacts", nil, [2]string{"artifact", seed.notesRef}, [2]string{"artifact-id", id}, [2]string{"artifact-id", seed.notesID})}
			}},
			{name: "update issue_key", write: func(t *testing.T, tx pgx.Tx) []backlinkMark {
				// artifacts_ref_key writes the ref_key of the issue's document anew.
				ref := scanFixture(t, tx, "attach the notes to ACME-2", `update artifacts set issue_key = 'ACME-2' where id = $1::uuid returning ref_key`, seed.notesID)
				return []backlinkMark{issue("update", "artifacts", []string{"ACME-2"}, [2]string{"artifact", ref}, [2]string{"artifact", seed.notesRef}, [2]string{"artifact-id", seed.notesID})}
			}},
			{name: "update ref_key", write: func(t *testing.T, tx pgx.Tx) []backlinkMark {
				// artifacts_ref_key writes ref_key from the slug before the row is stored, so a
				// rename of the slug is how a ref_key changes, and the new row the trigger is
				// handed holds the ref_key stored.
				ref := scanFixture(t, tx, "rename the notes", `update artifacts set slug = 'renamed' where id = $1::uuid returning ref_key`, seed.notesID)
				return []backlinkMark{issue("update", "artifacts", nil, [2]string{"artifact", ref}, [2]string{"artifact", seed.notesRef}, [2]string{"artifact-id", seed.notesID})}
			}},
			statementCase("update of an uncounted column", `update artifacts set name = 'Renamed'`),
			statementCase("delete", `delete from artifacts where id = `+quoted(seed.notesID),
				issue("delete", "artifacts", nil, [2]string{"artifact", seed.notesRef}, [2]string{"artifact-id", seed.notesID})),
		},
		"issues": {
			statementCase("insert", `insert into issues (key, project_key, number, title, parent_key, created_by, rank) values ('ACME-6', 'ACME', 6, 'New', 'ACME-1', '{"kind":"user","id":"alice"}', 'U')`,
				issue("insert", "issues", []string{"ACME-1", "ACME-6"}, [2]string{"issue", "ACME-6"})),
			statementCase("update key", `update issues set key = 'ACME-7' where key = 'ACME-5'`,
				issue("update", "issues", []string{"ACME-5", "ACME-7"}, [2]string{"issue", "ACME-5"}, [2]string{"issue", "ACME-7"})),
			statementCase("update parent_key", `update issues set parent_key = 'ACME-4' where key = 'ACME-2'`,
				issue("update", "issues", []string{"ACME-1", "ACME-2", "ACME-4"}, [2]string{"issue", "ACME-2"})),
			statementCase("update of an uncounted column", `update issues set title = 'Retitled', updated_at = now()`),
			statementCase("update of last_seq alone", `update issues set last_seq = last_seq + 1 where key = 'ACME-1'`),
			statementCase("delete", `delete from issues where key = 'ACME-5'`,
				issue("delete", "issues", []string{"ACME-5"}, [2]string{"issue", "ACME-5"})),
		},
		"issue_links": {
			statementCase("insert", `insert into issue_links (issue_key, kind, target_key) values ('ACME-4', 'blocked_by', 'ACME-2')`,
				issue("insert", "issue_links", []string{"ACME-2"}, [2]string{"issue", "ACME-4"})),
			statementCase("update issue_key", `update issue_links set issue_key = 'ACME-4'`,
				issue("update", "issue_links", []string{"ACME-1"}, [2]string{"issue", "ACME-3"}, [2]string{"issue", "ACME-4"})),
			// The schema admits blocked_by alone (issue_links_kind_check), which the count reads
			// all the same; the check goes in this transaction alone, so a link of another kind
			// shows the trigger reads the kind.
			statementCase("update kind", `alter table issue_links drop constraint issue_links_kind_check;
				update issue_links set kind = 'relates_to'`,
				issue("update", "issue_links", []string{"ACME-1"}, [2]string{"issue", "ACME-3"})),
			statementCase("update target_key", `update issue_links set target_key = 'ACME-2'`,
				issue("update", "issue_links", []string{"ACME-1", "ACME-2"}, [2]string{"issue", "ACME-3"})),
			statementCase("update of an uncounted column", `update issue_links set created_at = now() - interval '1 day'`),
			statementCase("delete", `delete from issue_links`,
				issue("delete", "issue_links", []string{"ACME-1"}, [2]string{"issue", "ACME-3"})),
		},
	}
	for _, kind := range itemKinds {
		tables, _ := kind.tables()
		item, second := seed.items[kind][0], seed.items[kind][1]
		node := itemBlockNodeID(kind, item, "b1")
		block, key := kind.BlockKind(), kind.BlockKind()+"_key"
		// A block moved from one key to another: the mark names both keys, so the references at
		// each are counted again. A comment's or a message's block keeps its node; the guard of the
		// ask's kept count (backlink_mark_ask_blocks) refuses an ask_blocks row whose node_id is not
		// ask/<ask_id>#<block_id>, so an ask's block moves with its node, and the mark names both.
		moveBlock, moveItem := ``, ``
		movedBlock := [][2]string{{block, node}, {key, item + "/b1"}, {key, item + "/b9"}}
		movedItem := [][2]string{{block, node}, {key, item + "/b1"}, {key, second + "/b1"}}
		if kind == ItemAsk {
			moveBlock = `, node_id = 'ask/' || ask_id || '#b9'`
			moveItem = `, node_id = 'ask/' || ` + quoted(second) + ` || '#' || block_id`
			movedBlock = append(movedBlock, [2]string{block, itemBlockNodeID(kind, item, "b9")})
			movedItem = append(movedItem, [2]string{block, itemBlockNodeID(kind, second, "b1")})
		}
		cases[tables.blocks] = []markCase{
			{name: "insert", write: func(t *testing.T, tx pgx.Tx) []backlinkMark {
				insertItemBlock(t, tx, kind, item, "b2", 1)
				return []backlinkMark{issue("insert", tables.blocks, nil, [2]string{block, itemBlockNodeID(kind, item, "b2")}, [2]string{key, item + "/b2"})}
			}},
			statementCase("update position", `update `+tables.blocks+` set position = 1`,
				issue("update", tables.blocks, nil, [2]string{block, node}, [2]string{key, item + "/b1"})),
			statementCase("update block_id", `update `+tables.blocks+` set block_id = 'b9'`+moveBlock,
				issue("update", tables.blocks, nil, movedBlock...)),
			statementCase("update "+tables.item, `update `+tables.blocks+` set `+tables.item+` = `+quoted(second)+`::uuid`+moveItem,
				issue("update", tables.blocks, nil, movedItem...)),
			statementCase("update of an uncounted column", `update `+tables.blocks+` set excerpt = 'edited'`),
			statementCase("delete", `delete from `+tables.blocks,
				issue("delete", tables.blocks, nil, [2]string{block, node}, [2]string{key, item + "/b1"})),
		}
		cases[tables.refs] = []markCase{
			{name: "insert", write: func(t *testing.T, tx pgx.Tx) []backlinkMark {
				insertItemBlockRef(t, tx, kind, item, "b1", "artifact", seed.notesRef)
				return []backlinkMark{issue("insert", tables.refs, nil, [2]string{block, node})}
			}},
			statementCase("update to_kind", `update `+tables.refs+` set to_kind = 'artifact'`,
				issue("update", tables.refs, []string{"ACME-2"}, [2]string{block, node})),
			statementCase("update to_id", `update `+tables.refs+` set to_id = 'ACME-5'`,
				issue("update", tables.refs, []string{"ACME-2", "ACME-5"})),
			statementCase("update "+tables.item, `update `+tables.refs+` set `+tables.item+` = `+quoted(second)+`::uuid`,
				issue("update", tables.refs, []string{"ACME-2"})),
			statementCase("update block_id", `update `+tables.refs+` set block_id = 'b9'`,
				issue("update", tables.refs, []string{"ACME-2"})),
			statementCase("update from_node", `update `+tables.refs+` set from_node = 'elsewhere'`,
				issue("update", tables.refs, []string{"ACME-2"})),
			// The count reads no item block ref's kind.
			statementCase("update of an uncounted column", `update `+tables.refs+` set kind = 'cites'`),
			statementCase("delete", `delete from `+tables.refs,
				issue("delete", tables.refs, []string{"ACME-2"})),
		}
	}
	return cases
}

// unchangedCases are the writes of relation that change nothing the count reads, whatever rows it
// holds: an insert, an update and a delete of no row, and an update of each other column its names
// read (named) alone. Each leaves no mark.
func unchangedCases(relation backlinkMarkedRelation) []markCase {
	table, column := "public."+relation.name, relation.counted[0]
	cases := []markCase{
		statementCase("insert of no row", "insert into "+table+" ("+column+") select "+column+" from "+table+" where false"),
		statementCase("update of no row", "update "+table+" set "+column+" = "+column+" where false"),
		statementCase("delete of no row", "delete from "+table+" where false"),
	}
	for _, other := range relation.named {
		statement := "update " + table + " set " + other + " = " + other + " || '-moved'"
		// The guard of the ask's kept count refuses an ask_blocks row whose node_id is not
		// ask/<ask_id>#<block_id>, so no write moves an ask block's node alone. The case turns that
		// guard off in its own transaction, which the check rolls back, to show the count's
		// triggers leave no mark of a node_id moved alone all the same.
		if relation.name == "ask_blocks" && other == "node_id" {
			statement = "alter table public.ask_blocks disable trigger backlink_mark_ask_blocks_update; " + statement
		}
		cases = append(cases, statementCase("update "+other+" alone", statement))
	}
	return cases
}

// TestEveryCountedWriteLeavesItsMark holds each relation's writes (markCases and unchangedCases)
// to the marks they leave, and each write that leaves no mark to running no insert into
// issue_backlink_marks: its mark function returns before the insert. Those writes run on a
// connection of their own on which auto_explain sends, as a notice, the text of each statement the
// connection runs, those a trigger function runs included, and a write that leaves a mark must be
// seen to run an insert, so the connection's silence about the others says something.
func TestEveryCountedWriteLeavesItsMark(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seed := newMarkSeed(t, database)
	cases := markCases(seed)
	every := []string{"ACME-1", "ACME-2", "ACME-3", "ACME-4", "ACME-5"}
	config := database.Pool.Config().ConnConfig.Copy()
	var ran []string
	config.OnNotice = func(_ *pgconn.PgConn, notice *pgconn.Notice) { ran = append(ran, notice.Message) }
	writes, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatalf("open the writes' connection: %v", err)
	}
	defer func() { _ = writes.Close(ctx) }()
	for _, setting := range []string{
		`load 'auto_explain'`,
		`set auto_explain.log_min_duration = 0`,
		`set auto_explain.log_nested_statements = on`,
		`set auto_explain.log_level = notice`,
		`set client_min_messages = notice`,
	} {
		if _, err := writes.Exec(ctx, setting); err != nil {
			t.Fatalf("%s: %v", setting, err)
		}
	}
	// marksAndInserts runs write alone in a transaction of writes, which it then rolls back, and
	// answers the marks the write left and the inserts into issue_backlink_marks it ran.
	marksAndInserts := func(t *testing.T, write func(tx pgx.Tx)) ([]backlinkMark, []string) {
		t.Helper()
		tx, err := writes.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the write: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		after := lastMark(t, tx)
		ran = nil
		write(tx)
		var inserts []string
		for _, statement := range ran {
			if strings.Contains(statement, "insert into public.issue_backlink_marks ") {
				inserts = append(inserts, statement)
			}
		}
		return readMarks(t, tx, after), inserts
	}
	for _, relation := range backlinkMarkedRelations {
		t.Run(relation.name, func(t *testing.T) {
			named := map[string]bool{}
			for _, c := range cases[relation.name] {
				named[c.name] = true
			}
			for _, want := range append([]string{"insert", "update of an uncounted column", "delete"}, prefixed("update ", relation.counted)...) {
				if !named[want] {
					t.Errorf("no case writes %s of %s", want, relation.name)
				}
			}
			for _, c := range append(slices.Clone(cases[relation.name]), unchangedCases(relation)...) {
				t.Run(c.name, func(t *testing.T) {
					var want []backlinkMark
					got, inserts := marksAndInserts(t, func(tx pgx.Tx) { want = c.write(t, tx) })
					requireMarks(t, got, want)
					if len(want) == 0 && len(inserts) > 0 {
						t.Errorf("the write leaves no mark and ran %d inserts into issue_backlink_marks, want none:\n%s", len(inserts), strings.Join(inserts, "\n"))
					}
					if len(got) > 0 && len(inserts) == 0 {
						t.Error("the write left a mark and the connection was sent no insert into issue_backlink_marks, so its silence about a write that leaves none says nothing")
					}
				})
			}
			// A truncate empties the relation and, with cascade, every table whose foreign keys
			// reach it: each counted relation among them leaves one mark of every issue there was.
			t.Run("truncate", func(t *testing.T) {
				got := marksOfOneWrite(t, database, func(tx pgx.Tx) {
					execFixture(t, tx, "truncate "+relation.name, `truncate `+relation.name+` cascade`)
				})
				truncated := map[string]bool{}
				for _, mark := range got {
					if mark.op != "truncate" || truncated[mark.relation] || !slices.Equal(mark.issues, every) || len(mark.nodes) != 0 {
						t.Errorf("the truncate of %s left %s, want one mark of each relation it empties, naming every issue %q", relation.name, mark, every)
					}
					truncated[mark.relation] = true
				}
				if !truncated[relation.name] {
					t.Errorf("the truncate of %s left no mark of it:\n%s", relation.name, marksText(got))
				}
			})
		})
	}

	run := func(name string, want []backlinkMark, write func(t *testing.T, tx pgx.Tx)) {
		t.Run(name, func(t *testing.T) {
			requireMarks(t, marksOfOneWrite(t, database, func(tx pgx.Tx) { write(t, tx) }), want)
		})
	}
	copyRows := func(t *testing.T, tx pgx.Tx, table string, columns []string, rows [][]any) {
		t.Helper()
		if _, err := tx.CopyFrom(ctx, pgx.Identifier{table}, columns, pgx.CopyFromRows(rows)); err != nil {
			t.Fatalf("copy into %s: %v", table, err)
		}
	}
	run("copy-into-refs", []backlinkMark{newBacklinkMark("refs", "insert", []string{"ACME-4"}, [2]string{"ask", "asked"})},
		func(t *testing.T, tx pgx.Tx) {
			copyRows(t, tx, "refs", []string{"from_kind", "from_id", "to_kind", "to_id", "kind"},
				[][]any{{"comment", seed.comment, "issue", "ACME-4", "mentions"}, {"ask", "asked", "artifact", seed.notesRef, "mentions"}})
		})
	run("copy-into-issues", []backlinkMark{newBacklinkMark("issues", "insert", []string{"ACME-2", "ACME-8"}, [2]string{"issue", "ACME-8"})},
		func(t *testing.T, tx pgx.Tx) {
			copyRows(t, tx, "issues", []string{"key", "project_key", "number", "title", "parent_key", "created_by", "rank"},
				[][]any{{"ACME-8", "ACME", 8, "Copied", "ACME-2", `{"kind":"user","id":"alice"}`, "U"}})
		})
	run("copy-into-issue-links", []backlinkMark{newBacklinkMark("issue_links", "insert", []string{"ACME-1"}, [2]string{"issue", "ACME-4"})},
		func(t *testing.T, tx pgx.Tx) {
			copyRows(t, tx, "issue_links", []string{"issue_key", "kind", "target_key"}, [][]any{{"ACME-4", "blocked_by", "ACME-1"}})
		})
	// One row inserted and one row that conflicts and is updated: the insert trigger marks the
	// first and the update trigger the second, each with its own mark.
	run("upsert", []backlinkMark{
		newBacklinkMark("refs", "insert", []string{"ACME-4"}),
		newBacklinkMark("refs", "update", []string{"ACME-3"}),
	}, func(t *testing.T, tx pgx.Tx) {
		execFixture(t, tx, "upsert refs", `
			insert into refs (from_kind, from_id, to_kind, to_id, kind)
			values ('comment', $1, 'issue', 'ACME-4', 'mentions'), ('comment', $1, 'issue', 'ACME-3', 'cites')
			on conflict (from_kind, from_id, to_kind, to_id) do update set kind = excluded.kind`, seed.comment)
	})
	// Three rows, two of which name one issue: one mark, each issue and node in it once.
	run("several-rows", []backlinkMark{newBacklinkMark("issue_links", "insert", []string{"ACME-2", "ACME-4"}, [2]string{"issue", "ACME-1"}, [2]string{"issue", "ACME-5"})},
		func(t *testing.T, tx pgx.Tx) {
			execFixture(t, tx, "link three issues", `
				insert into issue_links (issue_key, kind, target_key)
				values ('ACME-5', 'blocked_by', 'ACME-2'), ('ACME-5', 'blocked_by', 'ACME-4'), ('ACME-1', 'blocked_by', 'ACME-2')`)
		})
	// An artifact's delete cascades into its blocks and their links, each of whose statement
	// triggers is handed the rows the cascade deleted.
	run("cascade-from-an-artifact", []backlinkMark{
		newBacklinkMark("artifacts", "delete", []string{"ACME-1"}, [2]string{"artifact", seed.specRef}, [2]string{"artifact-id", seed.specID}),
		newBacklinkMark("block_refs", "delete", []string{"ACME-2"}, [2]string{"block", seed.specBlock}),
		newBacklinkMark("document_blocks", "delete", nil, [2]string{"block", seed.specBlock}),
	}, func(t *testing.T, tx pgx.Tx) {
		execFixture(t, tx, "delete the spec", `delete from artifacts where id = $1::uuid`, seed.specID)
	})
	run("cascade-from-an-issue", []backlinkMark{
		newBacklinkMark("issues", "delete", []string{"ACME-3"}, [2]string{"issue", "ACME-3"}),
		newBacklinkMark("issue_links", "delete", []string{"ACME-1"}, [2]string{"issue", "ACME-3"}),
	}, func(t *testing.T, tx pgx.Tx) {
		execFixture(t, tx, "delete ACME-3", `delete from issues where key = 'ACME-3'`)
	})
	run("marked-issues", []backlinkMark{newBacklinkMark("", "sweep", []string{"ACME-2", "ACME-9"})},
		func(t *testing.T, tx pgx.Tx) {
			execFixture(t, tx, "mark two issues", `select issue_backlink_mark_issues(array['ACME-9', null, 'ACME-2', 'ACME-9'], 'sweep')`)
			execFixture(t, tx, "mark none", `select issue_backlink_mark_issues('{}', 'sweep')`)
		})
	// A key with a stored count that issues no longer holds is marked too, so its count is
	// deleted.
	run("every-issue", []backlinkMark{newBacklinkMark("", "restore", append(slices.Clone(every), "ACME-0"))},
		func(t *testing.T, tx pgx.Tx) {
			execFixture(t, tx, "store a count of a removed issue", `
				insert into issue_backlink_count_definitions (id, build_hash, catalog_fingerprint, catalog_rows, inputs, registered_at, seen_at)
				values ('definition', 'build', 'catalog', 'rows', '{}', now(), now());
				insert into issue_backlink_counts (issue_key, definition_id, part, count, counted_at, first_counted_at, generation)
				values ('ACME-0', 'definition', '', 1, now(), now(), 1), ('ACME-1', 'definition', '', 1, now(), now(), 1)`)
			execFixture(t, tx, "mark every issue", `select issue_backlink_mark_every_issue('restore')`)
		})

	t.Run("rolled-back", func(t *testing.T) {
		before := lastMark(t, database.Pool)
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		execFixture(t, tx, "cite ACME-4", `insert into refs (from_kind, from_id, to_kind, to_id) values ('ask', 'rolled', 'issue', 'ACME-4')`)
		if marks := readMarks(t, tx, before); len(marks) != 1 {
			t.Fatalf("inside its transaction the write left\n%s\nwant one mark", marksText(marks))
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatalf("roll back: %v", err)
		}
		if marks := readMarks(t, database.Pool, before); len(marks) != 0 {
			t.Errorf("a write rolled back left\n%s", marksText(marks))
		}
	})

	// Last, since it commits: the mark is there for every connection once the write commits, and
	// the write notifies the channel the worker listens on.
	t.Run("committed", func(t *testing.T) {
		listener, err := database.Pool.Acquire(ctx)
		if err != nil {
			t.Fatalf("acquire a listener: %v", err)
		}
		defer listener.Release()
		if _, err := listener.Exec(ctx, `listen dispatch_issue_backlink_marks`); err != nil {
			t.Fatalf("listen: %v", err)
		}
		defer func() { _, _ = listener.Exec(ctx, `unlisten *`) }()
		before := lastMark(t, database.Pool)
		if _, err := database.Pool.Exec(ctx, `insert into refs (from_kind, from_id, to_kind, to_id) values ('ask', 'committed', 'issue', 'ACME-4')`); err != nil {
			t.Fatalf("cite ACME-4: %v", err)
		}
		requireMarks(t, readMarks(t, database.Pool, before), []backlinkMark{newBacklinkMark("refs", "insert", []string{"ACME-4"})})
		notification, err := listener.Conn().WaitForNotification(testwait.Context(t))
		if err != nil {
			t.Fatalf("wait for the write's notification: %v", err)
		}
		if notification.Channel != "dispatch_issue_backlink_marks" || notification.Payload != "" {
			t.Errorf("the write notified %q with %q, want dispatch_issue_backlink_marks with no payload", notification.Channel, notification.Payload)
		}
	})
}

// TestEachMarkStatementIsPlannedOnceOnAConnection checks that each statement of a mark function,
// the test before its insert and the insert, is planned once on a connection: none takes a
// parameter, so Postgres plans each as a generic plan on its first execution and reuses that plan,
// under the session's plan_cache_mode of auto. On one connection with log_planner_stats on,
// Postgres sends a PLANNER STATISTICS notice for each plan, including statements inside trigger
// functions. For each relation, each write runs four times over the simple protocol: a write of
// no row of the relation, whose trigger returns before its insert, and an insert, an update of a
// counted column and a delete of one row of a copy of the relation that carries its four
// triggers, whose trigger runs the insert. The first execution plans the branch's statements;
// each later one must plan once, the write alone.
func TestEachMarkStatementIsPlannedOnceOnAConnection(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	var allowed bool
	if err := database.Pool.QueryRow(ctx, `select pg_catalog.has_parameter_privilege('log_planner_stats', 'SET')`).Scan(&allowed); err != nil {
		t.Fatalf("ask whether the login may set log_planner_stats: %v", err)
	}
	if !allowed {
		t.Fatal("the test database's login must be allowed to set log_planner_stats, as a superuser is, for the test to read each planning")
	}
	// A copy takes the relation's columns with none of its constraints, defaults or other
	// triggers, so a row of nulls is written whatever the relation requires, and the write plans
	// nothing but itself and its mark function's statements.
	var copies strings.Builder
	for _, relation := range backlinkMarkedRelations {
		copies.WriteString("create table public." + relation.name + "_planned as select * from public." + relation.name + " with no data;\n")
		copies.WriteString(backlinkMarkTriggers(relation, relation.name+"_planned"))
	}
	if _, err := database.Pool.Exec(ctx, copies.String()); err != nil {
		t.Fatalf("make a copy of each marked relation: %v", err)
	}
	config := database.Pool.Config().ConnConfig.Copy()
	plannings := 0
	// The relations carry the triggers of the ask's kept count too (backlink_mark_*), whose
	// functions plan statements of their own on a write of no row; a planning whose context names
	// one of them is that count's, not this one's.
	keptCount := regexp.MustCompile(`function "?(public\.)?backlink_`)
	config.OnNotice = func(_ *pgconn.PgConn, notice *pgconn.Notice) {
		if notice.Message == "PLANNER STATISTICS" && !keptCount.MatchString(notice.Where) {
			plannings++
		}
	}
	connection, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatalf("open a connection for the plannings: %v", err)
	}
	defer func() { _ = connection.Close(ctx) }()
	for _, setting := range []string{`set plan_cache_mode = auto`, `set log_planner_stats = on`, `set client_min_messages = log`} {
		if _, err := connection.Exec(ctx, setting); err != nil {
			t.Fatalf("%s: %v", setting, err)
		}
	}
	for _, relation := range backlinkMarkedRelations {
		t.Run(relation.name, func(t *testing.T) {
			table, column, copied := "public."+relation.name, relation.counted[0], "public."+relation.name+"_planned"
			var text string
			if err := database.Pool.QueryRow(ctx, `
				select a.attname::text from pg_catalog.pg_attribute a
				where a.attrelid = pg_catalog.to_regclass($1) and a.attname = any($2::text[])
					and a.atttypid = 'pg_catalog.text'::pg_catalog.regtype
				order by a.attname limit 1`, table, relation.counted).Scan(&text); err != nil {
				t.Fatalf("find a counted column of type text of %s: %v", relation.name, err)
			}
			// The copy's four rows, inserted first, are nulls; each update moves the counted column
			// text of all of them between null and 'planned', and each delete removes one of them.
			for _, write := range []struct{ name, statement string }{
				{"insert of no row", "insert into " + table + " (" + column + ") select " + column + " from " + table + " where false"},
				{"update of no row", "update " + table + " set " + column + " = " + column + " where false"},
				{"delete of no row", "delete from " + table + " where false"},
				{"insert", "insert into " + copied + " default values"},
				{"update", "update " + copied + " set " + text + " = case when " + text + " is null then 'planned' end"},
				{"delete", "delete from " + copied + " where ctid = (select ctid from " + copied + " limit 1)"},
			} {
				t.Run(write.name, func(t *testing.T) {
					for execution := 1; execution <= 4; execution++ {
						plannings = 0
						if _, err := connection.Exec(ctx, write.statement, pgx.QueryExecModeSimpleProtocol); err != nil {
							t.Fatalf("execution %d of the %s of %s: %v", execution, write.name, relation.name, err)
						}
						if execution > 1 && plannings != 1 {
							t.Errorf("execution %d of the %s of %s planned %d statements, want 1, the write's own", execution, write.name, relation.name, plannings)
						}
					}
				})
			}
		})
	}
}

// TestTheMarksQueueIsVacuumedAndAnalyzedOnlyAfterTenThousandChanges keeps autovacuum on,
// with a floor of 10,000 dead rows for vacuum and 10,000 changes for analyze, either no vacuum
// for inserts alone or a floor of 10,000 inserts, and either no cap on the vacuum threshold or a
// cap of at least 10,000. Postgres accepts only 0 to 100 for a scale factor, so with every scale
// factor at least 0 the thresholds alone hold the floors. A migration that drops these settings
// could make every connection plan each mark function's insert again after frequent vacuum or
// analyze runs, which would show up only as timing noise in c-page.
func TestTheMarksQueueIsVacuumedAndAnalyzedOnlyAfterTenThousandChanges(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	settings := []string{
		"autovacuum_enabled",
		"autovacuum_vacuum_threshold",
		"autovacuum_vacuum_max_threshold",
		"autovacuum_vacuum_insert_threshold",
		"autovacuum_analyze_threshold",
	}
	rows, err := database.Pool.Query(context.Background(), `
		select setting.name,
			case when setting.name = 'autovacuum_enabled'
				then coalesce(o.option_value::boolean, true)::text
				else coalesce(o.option_value, pg_catalog.current_setting(setting.name))
			end,
			case when o.option_value is not null then 'table'
				when setting.name = 'autovacuum_enabled' then 'table default'
				else 'server'
			end
		from pg_catalog.pg_class c
		cross join pg_catalog.unnest($1::text[]) as setting(name)
		left join lateral pg_catalog.pg_options_to_table(c.reloptions) o on o.option_name = setting.name
		where c.oid = 'public.issue_backlink_marks'::pg_catalog.regclass`, settings)
	if err != nil {
		t.Fatalf("read issue_backlink_marks autovacuum settings: %v", err)
	}
	unread := slices.Clone(settings)
	var name, value, source string
	if _, err := pgx.ForEachRow(rows, []any{&name, &value, &source}, func() error {
		unread = slices.DeleteFunc(unread, func(setting string) bool { return setting == name })
		var want string
		if name == "autovacuum_enabled" {
			if value != "true" {
				want = "true"
			}
		} else {
			number, err := strconv.Atoi(value)
			if err != nil {
				return fmt.Errorf("issue_backlink_marks: read %s = %q from the %s as an integer: %w", name, value, source, err)
			}
			switch {
			case name == "autovacuum_vacuum_max_threshold" && number != -1 && number < 10_000:
				want = "-1 (no cap) or at least 10,000"
			case name == "autovacuum_vacuum_insert_threshold" && number != -1 && number < 10_000:
				want = "-1 (off) or at least 10,000"
			case (name == "autovacuum_vacuum_threshold" || name == "autovacuum_analyze_threshold") && number < 10_000:
				want = "at least 10,000"
			}
		}
		if want != "" {
			t.Errorf("issue_backlink_marks: %s = %s from the %s, want %s", name, value, source, want)
		}
		return nil
	}); err != nil {
		t.Fatalf("read issue_backlink_marks autovacuum settings: %v", err)
	}
	if len(unread) > 0 {
		t.Fatalf("the query returned no row for issue_backlink_marks' %s, so their bounds were not held", strings.Join(unread, ", "))
	}
}

func prefixed(prefix string, values []string) []string {
	out := make([]string, len(values))
	for i, value := range values {
		out[i] = prefix + value
	}
	return out
}
