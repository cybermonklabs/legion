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
	zoned      bool
	// holds is the assertion as an SQL condition over cell, the cell's column of the row named
	// row, where versions are those of the files whose statements write the column, and end is the
	// SQL of the time at which the run of the last file had ended. A null cell fails it: the
	// condition is false or null there, and checkKind reads null as false.
	holds func(row, cell string, versions []int, end string) string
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
	zoned:      true,
	assertion:  "equals the applied_at of a schema_migrations row of the same database",
	holds: func(_, cell string, _ []int, _ string) string {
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
	holds: func(row, cell string, _ []int, _ string) string {
		return "case when " + cell + "::text::bigint % 4294967296 = " + row + ".xmin::text::bigint then pg_xact_status(" + cell + ") = 'committed' end"
	},
}

// clockTime is a value of a clock read inside a transaction that writes it: the transaction of a
// file whose statement writes it, or whose text inserts into its table and can leave the column to
// its default, or of the file that wrote the row last, such as a later file whose update fires a
// trigger that stamps it. The runner records each file in the file's own transaction, so the row's
// xmin names that last file. A run starts at the applied_at of the file's row and ends before the
// next later applied_at, or, for the last file, at the end of the replay, which only the cut knows:
// a check of a database alone takes the time of the check. So a value that a file computes from a
// clock, such as the clock and 30 seconds, lies outside each of these runs, unless its offset is
// shorter than the run. Two plain clocks fail too, where a later file changed the row: a stamp from
// the trigger of a file between these two, and a row whose file does not name the table after INSERT
// INTO, because it calls the function of an older file or builds the statement at run time. A
// baseline records each file it covers in its load's transaction, where its own statements compute
// the value again, and that transaction is one run. A value of now() that a writing file stores
// equals that file's applied_at, so this kind covers transactionTime.
var clockTime = kind{
	name:       "clock time",
	calls:      []string{"clock_timestamp", "statement_timestamp"},
	expression: "clock_timestamp()",
	literal:    "'2000-01-01 00:00:00+00'",
	zoned:      true,
	assertion:  "lies in the run of a file that writes it or inserts into its table, or of the file that wrote its row last: not before the applied_at of that file, and not after the next applied_at",
	holds: func(row, cell string, versions []int, end string) string {
		listed := make([]string, len(versions))
		for i, version := range versions {
			listed[i] = strconv.Itoa(version)
		}
		return "exists (select from public.schema_migrations m where (m.version = any (array[" + strings.Join(listed, ", ") + "]::bigint[]) or m.xmin = " + row + ".xmin) and m.applied_at <= " + cell +
			" and " + cell + " <= coalesce((select min(later.applied_at) from public.schema_migrations later where later.applied_at > m.applied_at), " + end + "))"
	},
	covers: []*kind{&transactionTime},
}

var kinds = []*kind{&transactionTime, &transactionID, &clockTime}

const atTheCheck = "clock_timestamp()"

// varyingKind is the kind of a varying column, the versions of the files that write it, which
// clockTime's assertion reads, and the statements that write it.
type varyingKind struct {
	*kind
	versions []int
	sources  string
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
	return nil, undecided{fmt.Errorf("%s differs between two replays, one in the time zone "+firstZone+" and one in "+secondZone+", and its sources call %s, so no assertion holds it: %s; the kinds are %s",
		c, what, describeSources(sources), strings.Join(names, "; ")), ofAVaryingColumn}
}

func describeSources(sources []pgmigrate.ColumnSource) string {
	if len(sources) == 0 {
		return "no statement of the set writes it"
	}
	var described []string
	for i, source := range sources {
		if i == shownPerTable {
			described = append(described, fmt.Sprintf("and %d more", len(sources)-shownPerTable))
			break
		}
		described = append(described, fmt.Sprintf("%s:%d %s (calls: %s)", source.File, source.Line, source.Text, strings.Join(source.Calls, ", ")))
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
	writtenAt := make(map[string][]int, len(migrations))
	for _, migration := range migrations {
		writtenAt[migration.Name] = []int{migration.Version}
		if migration.Baseline != nil {
			writtenAt[migration.Name] = coveredVersions(migration)
		}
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
			versions = append(versions, writtenAt[source.File]...)
		}
		if k == &clockTime {
			inserts := regexp.MustCompile(`(?i)\binsert\s+into\s+(?:[\w"]+\s*\.\s*)?"?` + regexp.QuoteMeta(c.Table) + `"?(?:[\s(]|$)`)
			for _, migration := range migrations {
				if inserts.MatchString(migration.SQL) {
					versions = append(versions, writtenAt[migration.Name]...)
				}
			}
		}
		slices.Sort(versions)
		found[c] = varyingKind{kind: k, versions: slices.Compact(versions), sources: describeSources(written)}
		records = append(records, fmt.Sprintf("varying %s: of the kind %s; its assertion: %s; %d cells vary; sources: %s", c, k.name, k.assertion, len(varying[c]), found[c].sources))
	}
	return found, records, problems
}

func checkKind(ctx context.Context, databaseURL, label, end string, c column, k varyingKind, keys []key) ([]finding, error) {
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
	if k.zoned && !cell.zoned {
		return []finding{{"assertion", fmt.Sprintf("%s in %s: the column has the type %s, and a baseline computes a value of the kind %s only in a timestamp with time zone, because PostgreSQL converts it to each other type in the time zone of the session; the statements that write the column: %s", c, label, cell.typ, k.name, k.sources)}}, nil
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
		rows, err := conn.Query(ctx, "select "+table.keyText()+", coalesce("+k.holds("t", "t."+cell.sql, k.versions, end)+", false) from "+table.sql+" t where "+where)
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
			findings = append(findings, finding{"assertion", fmt.Sprintf("%s in %s: the cell of row %s fails the assertion of the kind %s: %s; the statements that write the column: %s", c, label, place, k.name, k.assertion, k.sources)})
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
	{file: "20261229060001_check_scope_trigger_owners.up.sql", statements: []string{"do $bindings$"}, afterRights: true},
	{file: "20261229080210_content_row_security_functions.up.sql", statements: []string{"do $reader$"}},
	{file: "20261229080400_open_role.up.sql", statements: []string{"do $$"}, role: "dispatch_open"},
	{
		file: "20261229080400_open_role.up.sql",
		statements: []string{
			"alter default privileges in schema public grant select, insert, update, delete on tables",
			"alter default privileges in schema public grant usage, select, update on sequences",
		},
	},
	{file: "20261229080403_role_for_build_step_two.up.sql", statements: []string{"do $$"}},
	{file: "20261230085001_delivery_trigger_owners.up.sql", statements: []string{"do $bindings$"}, afterRights: true},
	{file: "20261230101500_dispatch_reader_replay_key_copies.up.sql", statements: []string{"do $$"}},
	{file: "20261230112931_search_upkeep_function_owners.up.sql", statements: []string{"do $bindings$"}, afterRights: true},
	{file: "20261230125920_one_process_maintenance.up.sql", statements: []string{"do $$"}},
}

var dumpedBlocks = []guard{
	{file: "20261228210345_dispatch_reader_task_workflow_columns.up.sql", statements: []string{"do $$"}},
	{file: "20261229080223_retained_document_revisions.up.sql", statements: []string{"do $legacy$"}},
	{file: "20261229080400_open_role.up.sql", statements: []string{"create function public.dispatch_equal_request_roles()"}},
}

type declarations struct {
	guards, dumped []guard
	retired        []string
}

var shipped = declarations{guards: guards, dumped: dumpedBlocks}

func (d declarations) all() []guard {
	return slices.Concat(d.guards, d.dumped)
}

const (
	choicesPath   = commandDir + "/varying.go"
	alsoInTheTest = `Add its file also to the list in the test TestEachDeclaredStatementStandsInItsFileAndTheCutNeedsIt.`
	notAskedFor   = ` Add it there also to the names after roles in the call of declaredForNothing, because the command does not ask for this entry.`
	leftObject    = `An object is also left if a migration only gave it another name or another schema, or did that to the type of an argument.`
	losesRevoke   = `The entry in dumpedBlocks is enough only if each object that the REVOKE names is gone. ` + leftObject + ` Each object that is left loses the REVOKE. The next run prints a line that names each table, sequence, function, type, domain and schema that is left, until a new baseline holds the REVOKE for it. For a REVOKE on another kind of object, or on all objects of a schema, the line says that the command did not look. These lines do not stop the run. They do not name an object to which a DO block gave another name, or a function with an argument whose type has another name. Look for these yourself.`
	repeatsRevoke = `A new migration on main must repeat the REVOKE, outside of a DO block, for each object that is left, with the name and the argument types that it has now. For a table or a sequence of schema public, make the cut after a deploy of it, because the proof compares their rights. For each other object, it must be on main before you run this command again, because no proof shows the loss.`
	afterADeploy  = `So each deployed database must have run that file more than one hour before. Make the cut after a deploy of the new migration. Put the name of the older file in place of <file>:`
	inNewDatabase = `The migration also runs on each deployed database, where the row has a value of its own. This statement changes the row only in a new database, where the older file ran some minutes ago. ` + afterADeploy + `
     update <table> set <column> = <value> where <key> and ` + onlyWhereNew + `;`
	onlyWhereNew = `exists (select from public.schema_migrations where name = '<file>' and applied_at > now() - interval '1 hour')`
)

const (
	ofAStatement = `The command does not know if a baseline carries the work of a statement that the line names. The line gives only the start of each statement. Read the full statement in its file.
Ask one question for each statement: does pg_dump of a clean server show what the statement does?
  - If it does, add the kind of the statement to the list carried.
  - If it does, and the statement is a DO block, its kind is in the list already. The command refuses a GRANT, a REVOKE or a statement on a role or a row policy in the block. If pg_dump shows all that the block does, add the block to the list dumpedBlocks. ` + alsoInTheTest + `
  - If the statement makes a function or a procedure that holds a REVOKE, pg_dump shows it, but not a right that it takes away. If no migration calls it, add the statement to the list dumpedBlocks. If one does, a new migration on main must make the same REVOKE outside of it. Make the cut after a deploy of that migration, and add the statement to the list dumpedBlocks. ` + alsoInTheTest + `
  - If the statement is a REVOKE, and an object that it names is gone under that name after all the migrations, for example because it went away with its table, add the statement to the list dumpedBlocks. ` + alsoInTheTest + ` ` + losesRevoke + ` ` + repeatsRevoke + `
  - If it does not, add the statement to the list guards. The baseline then repeats the statement. ` + alsoInTheTest + `
`
	ofABlock = `A block can drop, rename or move an object, and an earlier file takes a right on that object with REVOKE. Read the block:
  - If the object still has the same name after the block, add the REVOKE to the list guards.
  - If the block drops the object in an empty database, and the REVOKE names no other object, add the REVOKE to the list dumpedBlocks.
  - If the block gives the object another name or another schema, or if it drops the object and the REVOKE names more objects, no baseline can repeat the REVOKE as it is. ` + repeatsRevoke + ` A baseline that covers the new migration repeats its REVOKE, so the new one needs no list. Add the older REVOKE to the list dumpedBlocks.
` + alsoInTheTest + ` Add the file of the block to that list too. Without it, the cut in the test does not need the REVOKE.
`
	fixedValue = `a fixed value of the type of the column, with no clock and no conversion between types:
      - for a timestamp with time zone, a time with its zone, such as '2027-01-31 09:00:00+00'
      - for a timestamp without time zone, a time without a zone, such as '2027-01-31 09:00:00'
      - for a date, a day, such as '2027-01-31'
      - for text or JSON, the text itself.
    Each new database then holds this one value, also when it lies in the past.`
	ofAVaryingColumn = `A migration writes a value into the column that changes with each run, such as a random number, or with the time zone of the session, such as current_date.
  - If a clock gives the value and the migration changes it, such as the day current_date, if a clock stands in a primary key or in a table without one, or if the migration gives a fixed time that PostgreSQL converts in the time zone of the session: No list can carry such a value, so a new migration on main must write ` + fixedValue + ` ` + inNewDatabase + `
  - If a function of its own gives the value, such as gen_random_uuid(), and the list kinds does not hold that function, add a kind: the function, the assertion that a check can prove, and the expression that computes the value again.
`
	ofAChangedClock = `A migration changed the clock before it stored it, and a baseline would write the clock alone. No list and no kind carries such a value, so a new migration on main must write another one:
  - If the line gives the type of the column, no clock can stand there, because only a timestamp with time zone can hold one. Write ` + fixedValue + `
  - In place of a clock with an interval, such as now() + interval '30 seconds', write the plain clock, now() or clock_timestamp(), and let the code that reads the row add the interval. Change that code in the same pull request. Do this only if the code adds the interval to this row alone, or if no row of the column holds it. The row of a deployed database holds the interval already, so the same migration must subtract it there: use the statement below once more, with "not exists" in place of "exists". If the row itself must hold the interval, this command must first learn an expression for the column. The cut waits for that change, in the list kinds and the functions that read it, with a test.
  - In place of a part of the clock, such as its day, write ` + fixedValue + `
  - If each statement stores the plain clock, nothing is lost, but the command cannot tell which file wrote the value, because a later file changed the row. This happens if a file calls a function that an older file made, if a block builds the INSERT at run time, or if the trigger of one file wrote the clock. Write the plain clock into the row again.
` + inNewDatabase + `
`
	ofASequence = `A migration gives a sequence a number of its own run, such as the day, and a baseline would hold the number of this cut. No list can carry such a number, so a new migration on main must give the sequence a fixed one that is not below a number in use. The migration also runs on each deployed database, where the sequence has gone on. This statement changes it only in a new database, where the older file ran some minutes ago. ` + afterADeploy + `
     select setval('<sequence>', <number>) where ` + onlyWhereNew + `;
`
	ofTheSchemas = `A statement wrote a value of its own run, such as the day, into a default, a constraint, a comment or a name. It can stand in a DO block or in a function, or be a plain text such as 'today'. A time without a zone also differs. The line does not name the migration: find it with the git grep line below.
No list can carry such a value, so a new migration on main must set the default, the constraint, the comment or the name again, for example with ALTER TABLE. It must drop no table. Write the value that a deployed database holds now, and a time with its zone, such as '2027-01-31 09:00:00+00'. Read it there, because the values in the lines above are those of the two replays. This statement runs in every database, with no condition. If each new row must take its own day, write a default that PostgreSQL computes for it, such as current_date. If a migration also made rows that took the older default, the next run stops for them, so the new migration must give these rows a plain value too, each by its key. ` + inNewDatabase + `
`
	ofAnObject = `The line names what no baseline carries: a right, an owner, a default privilege, a comment that no dump holds, a trigger that is not enabled, or a table that the dump leaves out. It does not name the migration. A DO block or a function can have done the work. Find the migration with the git grep line below: put a name that the line gives in place of <name>.
  - If it is a default privilege, or a right of a role that a migration makes, add the statement to the list guards. The entry of the statement that makes the role gives the name of the role in the field role. ` + alsoInTheTest + `
  - In each other case, no baseline can carry the work. A new migration on main must take it back. Make the cut after a deploy of that migration.
`
)

func howToDecide(advice string, commits []string) string {
	return `
Work on the line above that starts with "cut: this run stopped". A line that starts with "cut: varying" needs no work.
` + advice + `
` + linesThatFind(commits) + `

The lists are in ` + choicesPath + `. An entry of guards or dumpedBlocks gives the file and the start of the statement, as the other entries do.
The reasons are in the package doc of ` + commandDir + `/main.go.
` + testAndRerun
}

func linesThatFind(commits []string) string {
	return fmt.Sprintf(`These lines also read the files that main no longer holds, from older commits. The first line finds each file that holds a name. Put only the last part of the name in place of <name>, without its schema, its quotes and its arguments in parentheses. The answer can hold a baseline too, and no list takes the name of a baseline. The second line shows a file. Put the name of the file, the part after the last slash, in place of <file>:
     git grep -l "<name>" %[1]s -- '%[2]s/*.up.sql'
     for commit in %[1]s; do git show "$commit:%[2]s/<file>" 2> /dev/null && break; done`, strings.Join(commits, " "), migrationsPath)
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
				return nil, fmt.Errorf("the guard of %s declares a statement that begins %q, which the file holds %d times; want once. Correct the entry in %s", g.file, leading, len(matched), choicesPath)
			}
			statements = append(statements, matched[0])
		}
	}
	return statements, nil
}

func isDeclared(declared []guard, file, statement string) bool {
	return slices.ContainsFunc(declared, func(g guard) bool {
		return g.file == file && slices.ContainsFunc(g.statements, func(leading string) bool { return strings.HasPrefix(statement, leading) })
	})
}

func startOf(statement string) string {
	start := strings.Join(strings.Fields(statement), " ")
	return start[:min(len(start), 120)]
}

func refuseUnknownKinds(source []pgmigrate.Migration, cut int, declared []guard, roles []string) error {
	var refused []string
	for _, m := range source {
		if m.Baseline != nil || m.Version > cut {
			continue
		}
		for _, statement := range pgmigrate.Statements(m.SQL) {
			if isDeclared(declared, m.Name, statement) {
				continue
			}
			parsed, err := pgquery.Parse(statement)
			takesInRoutine := revokeInRoutine.MatchString(statement)
			if err != nil && !takesInRoutine && carriedUnread.MatchString(statement) {
				continue
			}
			if err != nil || takesInRoutine || !carried(parsed.Stmts[0].Stmt, roles) || parsed.Stmts[0].Stmt.GetDoStmt() != nil && blockHides(statement, roles) {
				refused = append(refused, m.Name+": "+startOf(statement))
			}
		}
	}
	if len(refused) > 0 {
		return undecided{fmt.Errorf("no baseline is known to carry a statement of this kind, or a grant to a role that the baseline does not make; add the kind to carried where pg_dump writes its work, else declare the statement in guards, or in dumpedBlocks where the dump holds the work of a block and a repeat would do harm: %s", strings.Join(refused, "; ")), ofAStatement}
	}
	return nil
}

var carriedUnread = regexp.MustCompile(`(?i)^(?:alter\s+table|create\s+(?:or\s+replace\s+)?function)\b`)

var revokeInRoutine = regexp.MustCompile(`(?is)^create\s+(?:or\s+replace\s+)?(?:function|procedure)\b.*\brevoke\b`)

var (
	columnGrant   = regexp.MustCompile(`(?i)\bgrant\s+select\s*\([^)]*\)\s+on\s+([\w."]+)\s+to\s+(\w+)\s*;`)
	hiddenInBlock = regexp.MustCompile(`(?i)\b(?:grant|revoke|default\s+privileges|(?:drop|reassign)\s+owned|(?:create|alter|drop)\s+(?:role|user|group|database|system)|policy|row\s+level\s+security)\b`)
)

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

func carried(statement *pg_query.Node, roles []string) bool {
	switch s := statement.Node.(type) {
	case *pg_query.Node_CreateStmt, *pg_query.Node_CreateTableAsStmt, *pg_query.Node_AlterTableStmt, *pg_query.Node_IndexStmt,
		*pg_query.Node_CreateSeqStmt, *pg_query.Node_ViewStmt, *pg_query.Node_CreateFunctionStmt, *pg_query.Node_AlterFunctionStmt,
		*pg_query.Node_CreateTrigStmt, *pg_query.Node_CreateExtensionStmt, *pg_query.Node_DropStmt, *pg_query.Node_InsertStmt,
		*pg_query.Node_UpdateStmt, *pg_query.Node_DeleteStmt, *pg_query.Node_TruncateStmt, *pg_query.Node_SelectStmt, *pg_query.Node_LockStmt,
		*pg_query.Node_VariableSetStmt, *pg_query.Node_ConstraintsSetStmt, *pg_query.Node_DoStmt, *pg_query.Node_CreatePolicyStmt, *pg_query.Node_AlterPolicyStmt:
		return true
	case *pg_query.Node_TransactionStmt:
		return slices.Contains([]pg_query.TransactionStmtKind{pg_query.TransactionStmtKind_TRANS_STMT_BEGIN,
			pg_query.TransactionStmtKind_TRANS_STMT_START, pg_query.TransactionStmtKind_TRANS_STMT_COMMIT}, s.TransactionStmt.Kind)
	case *pg_query.Node_CommentStmt:
		return slices.Contains([]pg_query.ObjectType{pg_query.ObjectType_OBJECT_TABLE, pg_query.ObjectType_OBJECT_COLUMN, pg_query.ObjectType_OBJECT_INDEX,
			pg_query.ObjectType_OBJECT_TABCONSTRAINT, pg_query.ObjectType_OBJECT_SEQUENCE, pg_query.ObjectType_OBJECT_VIEW, pg_query.ObjectType_OBJECT_FUNCTION,
			pg_query.ObjectType_OBJECT_TRIGGER, pg_query.ObjectType_OBJECT_POLICY, pg_query.ObjectType_OBJECT_SCHEMA}, s.CommentStmt.Objtype)
	case *pg_query.Node_RenameStmt:
		return slices.Contains([]pg_query.ObjectType{pg_query.ObjectType_OBJECT_TABLE, pg_query.ObjectType_OBJECT_INDEX,
			pg_query.ObjectType_OBJECT_COLUMN, pg_query.ObjectType_OBJECT_TABCONSTRAINT, pg_query.ObjectType_OBJECT_FUNCTION}, s.RenameStmt.RenameType)
	case *pg_query.Node_GrantStmt:
		if s.GrantStmt.Targtype != pg_query.GrantTargetType_ACL_TARGET_OBJECT || slices.ContainsFunc(s.GrantStmt.Objects, func(object *pg_query.Node) bool {
			return slices.Contains(runnerTables, object.GetRangeVar().GetRelname()) || ofInformationSchema(object)
		}) {
			return false
		}
		if !s.GrantStmt.IsGrant && (s.GrantStmt.GrantOption || s.GrantStmt.Behavior == pg_query.DropBehavior_DROP_CASCADE ||
			s.GrantStmt.Objtype != pg_query.ObjectType_OBJECT_TABLE && s.GrantStmt.Objtype != pg_query.ObjectType_OBJECT_FUNCTION) {
			return false
		}
		ofAnyArguments := slices.ContainsFunc(s.GrantStmt.Objects, func(object *pg_query.Node) bool { return object.GetObjectWithArgs().GetArgsUnspecified() })
		return !slices.ContainsFunc(s.GrantStmt.Grantees, func(grantee *pg_query.Node) bool {
			unmade := grantee.GetRoleSpec().GetRoletype() != pg_query.RoleSpecType_ROLESPEC_CSTRING || !slices.Contains(roles, grantee.GetRoleSpec().GetRolename())
			if s.GrantStmt.IsGrant {
				return unmade || !slices.Contains([]pg_query.ObjectType{pg_query.ObjectType_OBJECT_TABLE,
					pg_query.ObjectType_OBJECT_SCHEMA, pg_query.ObjectType_OBJECT_FUNCTION}, s.GrantStmt.Objtype)
			}
			return (unmade || ofAnyArguments) && !isPublic(grantee)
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
