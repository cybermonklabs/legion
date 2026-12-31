package main

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	pg_query "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// kind is a kind of value that differs between two replays of a set: the functions whose call in
// a migration's statement writes it, the expression a baseline computes it again with in its
// load's transaction, the fixed literal the cut's dump carries in its place, so that two cuts write
// the same bytes, and the assertion that holds of it on a replay and on a database that computes it
// again. A varying column takes its kind from the functions its sources call (kindOf), never from
// its name, so a later file that writes one of these functions into a new column needs no change
// here, and a column whose sources call none stops the cut and the proof until a kind holds it.
type kind struct {
	name       string
	calls      []string
	expression string
	literal    string
	assertion  string
	// holds is the assertion as an SQL condition over cell, the cell's column of the row named
	// row, where versions are those of the files whose statements write the column. A null cell
	// fails it: the condition is false or null there, and checkKind reads null as false.
	holds func(row, cell string, versions []int) string
	// covers names the kinds whose values also meet this kind's assertion: a column whose sources
	// call the functions of this kind and of a kind it covers takes this kind.
	covers []*kind
}

// transactionTime is a value of the time of the transaction that wrote it. The runner records each
// file in the file's own transaction and a baseline's every row in the baseline's, so on a replay
// and on a database that computes it again it equals the applied_at of a row of that database's
// version table, which a value frozen at another database's time matches none of.
var transactionTime = kind{
	name:       "transaction time",
	calls:      []string{"now", "current_timestamp", "transaction_timestamp"},
	expression: "now()",
	literal:    "'2000-01-01 00:00:00+00'",
	assertion:  "equals the applied_at of a schema_migrations row of the same database",
	holds: func(_, cell string, _ []int) string {
		return "exists (select from public.schema_migrations m where m.applied_at = " + cell + ")"
	},
}

// transactionID is the id of the transaction that wrote the row, which a reader compares with the
// snapshot's horizon to wait for the transactions older than the row: a frozen one can lie in the
// loading server's future, where that wait never ends. On a replay and on a database that computes
// it again, the transaction that wrote the value is the one that wrote the row's version, so its
// low 32 bits are the row's xmin, and it committed. pg_xact_status is read only where the bits
// match, since it raises on a transaction id in the server's future.
var transactionID = kind{
	name:       "transaction id",
	calls:      []string{"pg_current_xact_id"},
	expression: "pg_current_xact_id()",
	literal:    "'0'",
	assertion:  "its low 32 bits equal the row's xmin, and pg_xact_status of it is committed",
	holds: func(row, cell string, _ []int) string {
		return "case when " + cell + "::text::bigint % 4294967296 = " + row + ".xmin::text::bigint then pg_xact_status(" + cell + ") = 'committed' end"
	},
}

// clockTime is a value of a clock read inside a transaction that writes it: the transaction of a
// file whose statement writes it, which starts at the applied_at of the row the runner records of
// that file, or a later one, such as an update a file's trigger stamps. So it lies at or after the
// applied_at of one of those files' rows, and no later than the check. A baseline records each
// file it covers in its load's transaction, where its own statements compute the value again. A
// value frozen before the writing file ran lies before that row's applied_at. A value of now()
// that a writing file stores equals that file's applied_at, so this kind covers transactionTime.
var clockTime = kind{
	name:       "clock time",
	calls:      []string{"clock_timestamp", "statement_timestamp"},
	expression: "clock_timestamp()",
	literal:    "'2000-01-01 00:00:00+00'",
	assertion:  "lies at or after the applied_at of the schema_migrations row of a file that writes it, and no later than the check",
	holds: func(_, cell string, versions []int) string {
		listed := make([]string, len(versions))
		for i, version := range versions {
			listed[i] = strconv.Itoa(version)
		}
		return "exists (select from public.schema_migrations m where m.version = any (array[" + strings.Join(listed, ", ") + "]::bigint[]) and m.applied_at <= " + cell + ") and " + cell + " <= clock_timestamp()"
	},
	covers: []*kind{&transactionTime},
}

var kinds = []*kind{&transactionTime, &transactionID, &clockTime}

// varyingKind is the kind of a varying column and the versions of the files whose statements
// write it, which clockTime's assertion reads.
type varyingKind struct {
	*kind
	versions []int
}

func kindOf(c column, sources []pgmigrate.ColumnSource) (*kind, error) {
	var matched []*kind
	for _, k := range kinds {
		for _, source := range sources {
			if slices.ContainsFunc(source.Calls, func(call string) bool { return slices.Contains(k.calls, call) }) {
				matched = append(matched, k)
				break
			}
		}
	}
	var found []*kind
	for _, k := range matched {
		if !slices.ContainsFunc(matched, func(other *kind) bool { return slices.Contains(other.covers, k) }) {
			found = append(found, k)
		}
	}
	if len(found) == 1 {
		return found[0], nil
	}
	var names []string
	for _, k := range kinds {
		names = append(names, k.name+" ("+strings.Join(k.calls, ", ")+")")
	}
	what := "the functions of no kind"
	if len(found) > 1 {
		what = "the functions of more than one kind"
	}
	return nil, fmt.Errorf("%s differs between two replays, and its sources call %s, so no assertion holds it: %s; the kinds are %s",
		c, what, describeSources(sources), strings.Join(names, "; "))
}

func describeSources(sources []pgmigrate.ColumnSource) string {
	if len(sources) == 0 {
		return "no statement of the set writes it"
	}
	described := make([]string, len(sources))
	for i, source := range sources {
		described[i] = fmt.Sprintf("%s:%d %s (calls: %s)", source.File, source.Line, source.Text, strings.Join(source.Calls, ", "))
	}
	return strings.Join(described, "; ")
}

func kindsOf(migrations []pgmigrate.Migration, varying map[column][]key) (map[column]varyingKind, []string, []error) {
	columns := sortedColumns(varying)
	var listed []pgmigrate.TableColumn
	for _, c := range columns {
		if c.Schema == "public" {
			listed = append(listed, pgmigrate.TableColumn{Table: c.Table, Column: c.Column})
		}
	}
	sources, err := pgmigrate.ColumnSources(migrations, listed)
	if err != nil {
		return nil, nil, []error{fmt.Errorf("read the sources of the varying columns: %w", err)}
	}
	versionOf := make(map[string]int, len(migrations))
	for _, migration := range migrations {
		versionOf[migration.Name] = migration.Version
	}
	found := map[column]varyingKind{}
	var records []string
	var problems []error
	for _, c := range columns {
		var written []pgmigrate.ColumnSource
		if c.Schema == "public" {
			written = sources[pgmigrate.TableColumn{Table: c.Table, Column: c.Column}]
		}
		k, err := kindOf(c, written)
		if err != nil {
			problems = append(problems, err)
			continue
		}
		var versions []int
		for _, source := range written {
			versions = append(versions, versionOf[source.File])
		}
		slices.Sort(versions)
		found[c] = varyingKind{kind: k, versions: slices.Compact(versions)}
		records = append(records, fmt.Sprintf("varying %s: of the kind %s; its assertion: %s; %d cells vary; sources: %s", c, k.name, k.assertion, len(varying[c]), describeSources(written)))
	}
	return found, records, problems
}

func checkKind(ctx context.Context, databaseURL, label string, c column, k varyingKind, keys []key) ([]finding, error) {
	conn, err := testdb.Connect(ctx, urlFlag, databaseURL)
	if err != nil {
		return nil, err
	}
	defer func() { _ = conn.Close(ctx) }()
	table, err := describeTable(ctx, conn, c.Schema, c.Table)
	if err != nil {
		return nil, err
	}
	cell, ok := table.column(c.Column)
	if !ok {
		return []finding{{"assertion", fmt.Sprintf("%s in %s: the table has no such column", c, label)}}, nil
	}
	read, err := readRows(ctx, conn, table)
	if err != nil {
		return nil, err
	}
	if c.tableName() == "graph_tuples" {
		if err := placeFacts(ctx, conn, read); err != nil {
			return nil, err
		}
	}
	var named []key
	for _, place := range keys {
		if at, ok := read.at[place]; ok {
			named = append(named, read.rows[at].key)
		}
	}
	held := map[key]bool{}
	if len(named) > 0 {
		where, err := table.keyClause(named)
		if err != nil {
			return nil, err
		}
		rows, err := conn.Query(ctx, "select "+table.keyText()+", coalesce("+k.holds("t", "t."+cell.sql, k.versions)+", false) from "+table.sql+" t where "+where)
		if err != nil {
			return nil, fmt.Errorf("read %s in %s: %w", c, label, err)
		}
		var values []string
		var holds bool
		if _, err := pgx.ForEachRow(rows, []any{&values, &holds}, func() error {
			held[keyOf(values...)] = holds
			return nil
		}); err != nil {
			return nil, fmt.Errorf("read %s in %s: %w", c, label, err)
		}
	}
	var findings []finding
	for _, place := range keys {
		at, ok := read.at[place]
		switch {
		case !ok:
			findings = append(findings, finding{"assertion", fmt.Sprintf("%s in %s: %s holds no row %s, whose cell varies", c, label, label, place)})
		case !held[read.rows[at].key]:
			findings = append(findings, finding{"assertion", fmt.Sprintf("%s in %s: the cell of row %s fails the assertion of the kind %s: %s", c, label, place, k.name, k.assertion)})
		}
	}
	return findings, nil
}

type guard struct {
	file        string
	statements  []string
	role        string
	afterRights bool
}

// guards declares the statements that a cut repeats in its baseline (guardStatements). pg_dump
// writes each row policy, and each GRANT and REVOKE on an object in the database that a clean
// server shows, with the exceptions below; the baseline repeats from the files what no dump holds,
// such as the statements that make the roles dispatch_reader, dispatch_app and dispatch_row_limited
// where the server has none, the one that lets the server's role act as dispatch_app, those that
// revoke rights from the first two, the one of 20261224031500_role_statement_timeout that gives the
// server's role its statement_timeout in the database, the one of
// 20261230125920_one_process_maintenance that gives the database its
// max_parallel_maintenance_workers (from the first cut that covers that file), and those of
// 20261130131125_pull_request_texts that refuse a database whose encoding is not UTF8 or whose
// collation folds ASCII letters in another way than C. An entry with afterRights runs after the
// dumped rights; of the others, one that names a role runs before the baseline's first object, and
// one that names none after the baseline's objects and before those rights.
//
// So the two that revoke the rights of dispatch_reader on the tables and sequences of schema
// public run after every object and before the dumped rights, because a default right that names
// this schema opens each table to the role as it is made. Where default rights that name this
// schema (IN SCHEMA public) already open its tables to dispatch_reader, therefore, a table that a
// covered file makes after 20261224052013_dispatch_reader_columns keeps the right that they give
// in a database that the files built, and lacks it in one that the baseline built.
//
// The grants of 20261225163000_request_roles to dispatch_app on all tables and all sequences run
// before the baseline's first object, so the only tables of Dispatch that they reach are
// schema_migrations and index_build_declarations, whose rights the baseline's dump does not hold:
// the cut leaves those two tables out of it, because the runner makes them. The default rights
// that this file gives dispatch_app are repeated too, after every object, because an object made
// after them would take rights that the files do not give it; the cut takes them out of the dump:
// pg_dump writes them FOR ROLE the role that the cut runs as, which another server can lack.
//
// The block of 20261229060001_check_scope_trigger_owners, which refuses a server where another
// role holds EXECUTE on a trigger function of schema public, or PUBLIC holds it on one of the
// block's own twelve, stands last in the baseline that the cut writes, after the dumped rights:
// before them its own functions are still open to PUBLIC. So it judges the end state: where a
// later covered file opens one of its twelve functions, or gives a role any trigger function of
// schema public, the baseline refuses every empty database, and the proof fails.
var guards = []guard{
	{
		file: "20261130131125_pull_request_texts.up.sql",
		statements: []string{
			"create function attribution_database_refuse()",
			"select attribution_database_refuse()",
			"drop function attribution_database_refuse()",
		},
	},
	{file: "20261224031500_role_statement_timeout.up.sql", statements: []string{"do $$"}},
	{
		file: "20261224052013_dispatch_reader_columns.up.sql",
		statements: []string{
			"do $$\nbegin\n  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader')",
			"alter default privileges revoke all on tables",
			"alter default privileges revoke all on sequences",
			"alter default privileges revoke all on functions",
			"alter default privileges revoke all on types",
			"alter default privileges revoke all on schemas",
		},
		role: "dispatch_reader",
	},
	{file: "20261224052013_dispatch_reader_columns.up.sql", statements: []string{"revoke all on all tables", "revoke all on all sequences"}},
	{
		file: "20261225163000_request_roles.up.sql",
		statements: []string{
			"do $$\nbegin\n  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_app')",
			"do $$\nbegin\n  if not pg_catalog.pg_has_role(current_user, 'dispatch_app', 'SET')",
			"grant select, insert, update, delete on all tables",
			"grant usage, select, update on all sequences",
		},
		role: "dispatch_app",
	},
	{
		file:       "20261225163000_request_roles.up.sql",
		statements: []string{"do $$\nbegin\n  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_row_limited')"},
		role:       "dispatch_row_limited",
	},
	{
		file: "20261225163000_request_roles.up.sql",
		statements: []string{
			"alter default privileges in schema public grant select, insert, update, delete on tables",
			"alter default privileges in schema public grant usage, select, update on sequences",
		},
	},
	{
		file:       "20261225194952_issue_inheritance_function.up.sql",
		statements: []string{"revoke execute on function public.dispatch_issue_inheritance(text[], timestamptz) from dispatch_app"},
	},
	{file: "20261229060001_check_scope_trigger_owners.up.sql", statements: []string{"do $bindings$"}, afterRights: true},
	{file: "20261230125920_one_process_maintenance.up.sql", statements: []string{"do $$"}},
}

// dumpedBlocks declares the blocks that the cut takes without repeating them. Declare a block in
// dumpedBlocks instead of guards where the dump holds all of its work and a repeat would do harm:
// the block of 20261228210345_dispatch_reader_task_workflow_columns could give back a right that a
// later covered file takes.
var dumpedBlocks = []guard{
	{file: "20261228210345_dispatch_reader_task_workflow_columns.up.sql", statements: []string{"do $$"}},
}

func byPlace(source []pgmigrate.Migration, cut int, declared []guard) (makers, afterObjects, afterRights []guard, roles []string) {
	for _, g := range declared {
		switch {
		case g.afterRights:
			afterRights = append(afterRights, g)
		case g.role == "":
			afterObjects = append(afterObjects, g)
		default:
			makers = append(makers, g)
			if slices.ContainsFunc(source, func(m pgmigrate.Migration) bool { return m.Name == g.file && m.Version <= cut }) {
				roles = append(roles, g.role)
			}
		}
	}
	return makers, afterObjects, afterRights, roles
}

func guardStatements(source []pgmigrate.Migration, cut int, declared []guard) ([]string, error) {
	var statements []string
	for _, g := range declared {
		i := slices.IndexFunc(source, func(m pgmigrate.Migration) bool { return m.Name == g.file })
		if i < 0 || source[i].Version > cut {
			continue
		}
		held := pgmigrate.Statements(source[i].SQL)
		for _, leading := range g.statements {
			var matched []string
			for _, statement := range held {
				if strings.HasPrefix(statement, leading) {
					matched = append(matched, statement)
				}
			}
			if len(matched) != 1 {
				return nil, fmt.Errorf("the guard of %s declares a statement that begins %q, which the file holds %d times; want once", g.file, leading, len(matched))
			}
			statements = append(statements, matched[0])
		}
	}
	return statements, nil
}

// refuseUnknownKinds refuses each statement of a covered file that no baseline is known to carry.
// A clean server shows nothing of a statement that acts on what a server or a deployment had
// before, or that gives a right which the default already gives, so no comparison of two
// databases there shows that a baseline lacks it. Of the statements that neither guards nor
// dumpedBlocks declares, the cut therefore takes only the kinds that carried lists, and refuses
// every other one, with its file, before it replays anything.
func refuseUnknownKinds(source []pgmigrate.Migration, cut int, declared, roles []string) error {
	var refused []string
	for _, m := range source {
		if m.Baseline != nil || m.Version > cut {
			continue
		}
		for _, statement := range pgmigrate.Statements(m.SQL) {
			if slices.Contains(declared, statement) {
				continue
			}
			parsed, err := pgquery.Parse(statement)
			if err != nil && carriedUnread.MatchString(statement) {
				continue
			}
			if err != nil || !carried(parsed.Stmts[0].Stmt, roles) || parsed.Stmts[0].Stmt.GetDoStmt() != nil && blockHides(statement, roles) {
				start := strings.Join(strings.Fields(statement), " ")
				refused = append(refused, m.Name+": "+start[:min(len(start), 120)])
			}
		}
	}
	if len(refused) > 0 {
		return fmt.Errorf("no baseline is known to carry a statement of this kind, or a grant to a role that the baseline does not make; add the kind to carried where pg_dump writes its work, else declare the statement in guards, or in dumpedBlocks where the dump holds the work of a block and a repeat would do harm: %s", strings.Join(refused, "; "))
	}
	return nil
}

var carriedUnread = regexp.MustCompile(`(?i)^(?:alter\s+table|create\s+(?:or\s+replace\s+)?function)\b`)

var (
	columnGrant   = regexp.MustCompile(`(?i)\bgrant\s+select\s*\([^)]*\)\s+on\s+([\w."]+)\s+to\s+(\w+)\s*;`)
	hiddenInBlock = regexp.MustCompile(`(?i)\b(?:grant|revoke|default\s+privileges|(?:drop|reassign)\s+owned|(?:create|alter|drop)\s+(?:role|user|group|database|system)|policy|row\s+level\s+security)\b`)
)

// blockHides reports whether a DO block holds what the cut does not take. Inside a DO block that
// neither guards nor dumpedBlocks declares, the cut takes one form of GRANT:
// GRANT SELECT (<columns>) ON <table> TO <role>;, to one role that the baseline makes, named in
// small letters and without quotes. The names of the columns can stand in quotes, and so can the
// table's, which holds only ASCII letters, digits, underscores and dots, does not begin with
// information_schema. and does not end in schema_migrations or index_build_declarations. The cut
// refuses such a block where it holds any other GRANT, a REVOKE, the words DEFAULT PRIVILEGES,
// POLICY, ROW LEVEL SECURITY, DROP OWNED or REASSIGN OWNED, or one of CREATE, ALTER and DROP
// directly before ROLE, USER, GROUP, DATABASE or SYSTEM, in capitals or not. It looks for nothing
// else in a block, so before the replay it misses, among others:
//
//   - a statement that holds none of those words whole, because the block builds it from parts,
//     or one that stands between "grant select (" in a quoted text or a comment and the next ")",
//     where that belongs to such a grant;
//   - a right on an object of information_schema that a statement names without its schema, after
//     a change of the search path, or with the name of the database before that of the schema;
//   - a comment that a block puts on an extension or an object that belongs to one, on a role, on
//     a database or on a built-in object;
//   - whatever a function does that a file makes and then calls;
//   - a block that changes nothing and only refuses some servers;
//   - a GRANT that a block makes only under a condition that a clean server does not meet, other
//     than that the role exists;
//   - a grant to dispatch_app or dispatch_row_limited that a block makes if the role exists, in a
//     file numbered below 20261225163000: whether the replay makes it depends on the server that
//     cuts.
func blockHides(block string, roles []string) bool {
	return hiddenInBlock.MatchString(columnGrant.ReplaceAllStringFunc(block, func(grant string) string {
		named := columnGrant.FindStringSubmatch(grant)
		table := strings.ToLower(strings.ReplaceAll(named[1], `"`, ""))
		if slices.ContainsFunc(runnerTables, func(runner string) bool { return strings.HasSuffix(table, runner) }) || strings.HasPrefix(table, "information_schema.") || !slices.Contains(roles, named[2]) {
			return grant
		}
		return ""
	}))
}

// carried reports whether the cut takes a statement of this kind where neither guards nor
// dumpedBlocks declares it; blockHides looks inside a block. An undeclared GRANT outside a block
// passes only in the forms ON TABLE, with or without that word, ON SCHEMA and ON FUNCTION, never
// on schema_migrations or index_build_declarations, and only to roles that the baseline makes:
// pg_dump writes no grant that gives an owner what it holds by default, and the role that the cut
// runs as owns every object that the files make, so such a grant to it would be lost. An
// undeclared REVOKE outside a block passes only as REVOKE … ON FUNCTION … FROM PUBLIC. pg_dump
// writes nothing that a file does in information_schema. Outside a block the cut refuses each
// undeclared GRANT and REVOKE on this schema, or on an object that the statement names with this
// schema, but it can take another statement that acts on an object there, such as CREATE TABLE or
// CREATE POLICY, and the baseline then lacks its work.
func carried(statement *pg_query.Node, roles []string) bool {
	switch s := statement.Node.(type) {
	case *pg_query.Node_CreateStmt, *pg_query.Node_CreateTableAsStmt, *pg_query.Node_AlterTableStmt, *pg_query.Node_IndexStmt,
		*pg_query.Node_CreateSeqStmt, *pg_query.Node_ViewStmt, *pg_query.Node_CreateFunctionStmt, *pg_query.Node_AlterFunctionStmt,
		*pg_query.Node_CreateTrigStmt, *pg_query.Node_CreateExtensionStmt, *pg_query.Node_DropStmt, *pg_query.Node_InsertStmt,
		*pg_query.Node_UpdateStmt, *pg_query.Node_DeleteStmt, *pg_query.Node_SelectStmt, *pg_query.Node_LockStmt,
		*pg_query.Node_VariableSetStmt, *pg_query.Node_TransactionStmt, *pg_query.Node_DoStmt, *pg_query.Node_CreatePolicyStmt:
		return true
	case *pg_query.Node_RenameStmt:
		return slices.Contains([]pg_query.ObjectType{pg_query.ObjectType_OBJECT_TABLE, pg_query.ObjectType_OBJECT_INDEX,
			pg_query.ObjectType_OBJECT_COLUMN, pg_query.ObjectType_OBJECT_TABCONSTRAINT, pg_query.ObjectType_OBJECT_FUNCTION}, s.RenameStmt.RenameType)
	case *pg_query.Node_GrantStmt:
		if s.GrantStmt.Targtype != pg_query.GrantTargetType_ACL_TARGET_OBJECT || slices.ContainsFunc(s.GrantStmt.Objects, func(object *pg_query.Node) bool {
			return slices.Contains(runnerTables, object.GetRangeVar().GetRelname()) || ofInformationSchema(object)
		}) {
			return false
		}
		return !slices.ContainsFunc(s.GrantStmt.Grantees, func(grantee *pg_query.Node) bool {
			role := grantee.GetRoleSpec().GetRoletype()
			if s.GrantStmt.IsGrant {
				return role != pg_query.RoleSpecType_ROLESPEC_CSTRING || !slices.Contains(roles, grantee.GetRoleSpec().GetRolename()) || !slices.Contains([]pg_query.ObjectType{pg_query.ObjectType_OBJECT_TABLE,
					pg_query.ObjectType_OBJECT_SCHEMA, pg_query.ObjectType_OBJECT_FUNCTION}, s.GrantStmt.Objtype)
			}
			return role != pg_query.RoleSpecType_ROLESPEC_PUBLIC || s.GrantStmt.Objtype != pg_query.ObjectType_OBJECT_FUNCTION
		})
	}
	return false
}

func ofInformationSchema(object *pg_query.Node) bool {
	names := append(slices.Clone(object.GetObjectWithArgs().GetObjname()), object)
	return object.GetRangeVar().GetSchemaname() == "information_schema" || slices.ContainsFunc(names, func(name *pg_query.Node) bool {
		return name.GetString_().GetSval() == "information_schema"
	})
}
