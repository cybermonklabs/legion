package pgmigrate

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	pg_query "github.com/pganalyze/pg_query_go/v6"
	pgqueryparser "github.com/wasilibs/go-pgquery/parser"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// rowWrite is what a statement does to the rows of the table it names, which decides the tables
// a foreign key reaches from it (CensusTables). A statement that writes no row (DDL, lock table, a
// foreign key's references) is 0, but for drop table (dropsTable), which removes the table's own
// foreign keys and so locks each table they reference.
type rowWrite int

const (
	insertsRows rowWrite = 1 << iota
	updatesRows
	deletesRows
	truncatesRows
	dropsTable
)

// RelationName is the census's name of a relation: the one form in which it compares and prints
// every table and index it reads, from a statement's parse tree and from the catalog alike. It is
// name, with schema and a dot before it where schema is neither empty nor public. Each part is
// written bare where it is made of lower-case ASCII letters, digits, _ and $ and starts with a
// letter or _, and otherwise in double quotes, each quote inside it doubled. So public .
// graph_tuples, public."graph_tuples" and PUBLIC.GRAPH_TUPLES all read graph_tuples, "Name" reads
// "Name", a table other than name, other . t and "other".t read other.t, and "Other".t reads
// "Other".t. A plain lower-case name of the public schema reads as that name alone. to_regclass
// reads the form back as the relation it names, since it splits a name at the dots outside quotes
// and folds each unquoted part, so tableQuery, firstLockTables, indexTable and primaryKeyQuery
// resolve each name the census reads through it.
func RelationName(schema, name string) string {
	if schema == "" || schema == "public" {
		return namePart(name)
	}
	return namePart(schema) + "." + namePart(name)
}

// namePart is one part of a RelationName: bare where it matches ^[a-z_][a-z0-9_$]*$, otherwise
// quoted with each quote doubled.
func namePart(part string) string {
	bare := part != ""
	for i := range len(part) {
		c := part[i]
		if bare = c >= 'a' && c <= 'z' || c == '_' || i > 0 && (c >= '0' && c <= '9' || c == '$'); !bare {
			break
		}
	}
	if bare {
		return part
	}
	return `"` + strings.ReplaceAll(part, `"`, `""`) + `"`
}

// TouchedTables names, sorted and once each, the tables a migration's statements lock above
// ACCESS SHARE, in the census's name form (RelationName), as the census's reader reads them from
// Postgres's parse tree of the migration (reader.readMessage lists the forms): the table of an
// alter table, a create index, a drop table, a truncate, a create trigger, a drop trigger, an
// update, a delete, an insert (an upsert among them), a lock table, a rename of a table or of one
// of its columns or constraints and an alter table … set schema, and the table a foreign key
// references. A table a statement only reads (insert … select from, create view … as) is left out:
// its ACCESS SHARE waits only behind an ACCESS EXCLUSIVE holder. It reads the statements the
// migration runs, a DO block's body among them (reader.readBody), and not its comments, its string
// literals or a function body it defines as a string; a BEGIN ATOMIC body, which Postgres parses
// with the statement that defines it, is read. It reads no database, so the SQL an EXECUTE runs is
// read only where it is made of constants alone, and a statement whose tables the census cannot
// read is left out: CensusTables and Census name each such statement. CensusTables supplements this
// reading with routes for merge and copy … from targets and the additional lock targets of partition
// and inheritance statements. The runner's first lock reads only this direct reading
// (firstLockNames), so those supplemental targets add no first lock.
// CensusTables is what every store's tests hold to what each of its migrations really locks
// (pgmigratetest.CheckTouchedTablesAgainstLocks), so a migration written in a form the census does
// not know (reindex, cluster, create policy … on) fails there, and the reader must learn the form.
func TouchedTables(sql string) []string {
	var names []string
	for _, table := range readText(sql).tables {
		names = append(names, table.name)
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// Querier is what the package reads the catalog and a version table through: the census's
// transaction (pgx.Tx), the connection the lock audit applies a set on (*pgx.Conn), a runner's
// transaction or connection (ReadRecorded, VersionTableColumns), and a pool.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// TouchedTable is one table of the census's reading of a migration (CensusTables).
type TouchedTable struct {
	// Name is the table in the census's name form (RelationName).
	Name string
	// Through is the table a foreign key reaches this one from, when no statement of the migration
	// names it and no foreign key's action writes it; empty for a table one names.
	Through string
	// Route is the first route, in statement order, that reaches the table through code, through
	// a view the migration writes, through a foreign key's action, through an ancestor whose write
	// reaches it, or through the statement, for a table it locks that TouchedTables does not name;
	// empty for direct names alone. A lock-only target is a route that only locks the table, as an
	// attach partition locks its partition, a create table … inherits its parents and a merge whose
	// actions write nothing its target (codeFollower.target). It gives way to the first later route
	// that is not a lock-only target, whether or not that route writes the table. A table a route
	// reaches is sized without any exemption, even where a statement also names it.
	Route string
	// Via says how Route reaches the table: "code", "a view", "a key", "an ancestor" or "the
	// statement"; empty where Route is.
	Via string
	// Conditional says only a DO block, code, a foreign key's action or a write of an ancestor
	// reaches the table, directly or through an index, or a view whose writes an instead of
	// trigger or rule takes over. Whether the migration locks it can depend on its rows or a
	// branch; the census reads it all.
	Conditional bool
}

// UnreadError is CensusTables' error for a migration that holds statements whose tables the
// census cannot read: Statements holds one entry for each, in the migration's order, in the words
// Census refuses the statement with (reader.readStatements, unparsedText).
type UnreadError struct {
	Statements []string
}

func (e *UnreadError) Error() string {
	return strings.Join(e.Statements, "; ")
}

// CensusTables is the census's one reading of the tables a migration locks above ACCESS SHARE,
// sorted by name: Census checks each, and pgmigratetest.CheckTouchedTablesAgainstLocks holds the
// reading to the locks each migration of a set takes. It parses the migration once and reads,
// through q's catalog:
//
//   - every table TouchedTables names, with the SQL an EXECUTE runs read under q's
//     current_schema() (reader.generatedSQL);
//   - every table a statement locks that TouchedTables does not name: the target of a merge, with
//     the write kinds of its actions, which a merge whose actions write nothing locks ROW
//     EXCLUSIVE all the same, and of a copy … from, an insert of the columns it fills, whose data
//     Postgres reads with each column type's input function (codeFollower.copyFrom, copiedValues);
//     the partition an attach partition or detach partition locks ACCESS EXCLUSIVE; each parent a
//     create table … inherits or alter table … inherit locks SHARE UPDATE EXCLUSIVE; the parent a
//     create table … partition of locks ACCESS EXCLUSIVE; and the default partition a partition
//     attach, detach or creation locks ACCESS EXCLUSIVE, resolved through the ordered relation
//     model (codeFollower.defaultTarget). A no inherit's parent takes only ACCESS SHARE and stays
//     out. At the top level and in a DO block's body, each has a route naming the statement (Via
//     "the statement"), and in a body the census follows, as code (codeFollower.target);
//   - the table of each index the migration drops or alters (an index the database does not have
//     yet is skipped: the pending migration that creates it names its table);
//   - every table reached by a function, procedure or fired trigger, with a Route naming the
//     statement, calls and writes. A trigger fires for each write of its event, whatever its WHEN
//     clause: CensusTables holds no proof that a trigger does not run, so it follows graph_tuples'
//     question triggers too, which Census passes over for a migration's own inserts into the
//     table only where it proves that none of them runs for their rows (questionProof). SQL and
//     PL/pgSQL definitions are followed in statement order across pending migrations, under their
//     search paths. Operators and casts contribute every candidate function. Bodies that cannot
//     be read, or natives with unknown effects, refuse the route. Index expressions stored for
//     later writes and implicit operators and casts absent from the parse tree, but a literal's
//     input below, are not followed. The code a write runs includes the stored expressions of
//     the rows it writes (defaults, generation expressions, checks, domain checks and row-level
//     security policies), the actions of the rules of the relation it writes, and the queries of
//     the views a statement reads (codeFollower.writeCode, viewQuery). A literal runs the input
//     function of its type, followed as a call with what that function reads and calls (a
//     domain's base type, an array's element type, a composite type's attributes, a range's
//     subtype, canonical function and subtype comparison function, a multirange's range type):
//     an explicit coercion's type, the type of the column a write gives it, and, for an untyped
//     literal anywhere else, a definition Postgres stores among them, every type the catalog
//     holds or a pending migration creates (codeFollower.typeInput, literal);
//   - every base table of a view the migration writes, with the write's kind, through views over
//     views, as a table the statement names (Via "a view"), Conditional only where an instead of
//     trigger or a do instead rule takes the write over;
//   - every table a foreign key's on delete or on update action writes (cascade, set null, set
//     default), with the action's write kind, through further keys to a fixed point, Conditional
//     and with a route naming the key (Via "a key"; codeFollower.keyActions);
//   - every descendant a write reaches (pg_inherits, through descendants of descendants, read in
//     statement order over each pending create table … partition of or inherits, attach and
//     detach partition, inherit and no inherit, and drop table): every inheritance child and
//     partition of a table an update, a delete or a truncate names without only, and every
//     partition of a partitioned table an insert, a copy or a merge's insert writes, only or not;
//     with the write's kind, Conditional, and with a route naming the ancestor, the descendant and
//     the write kind (Via "an ancestor"; codeFollower.descendants). A partition bound is not
//     evaluated, so every partition is read. An update of a partitioned table can move a row
//     between its partitions, which runs their delete and insert row triggers;
//   - every table a foreign key reaches from rows the migration writes, which a statement locks
//     only when it writes a row, or from a table it drops, whose own foreign keys go with it and
//     lock the table each references (ACCESS EXCLUSIVE). A row inserted or updated is checked
//     against the table its foreign key references (ROW SHARE). A row deleted, or one whose key an
//     update changes, is checked against every table that references it (ROW SHARE) or acted on
//     there by the key's on delete or on update (ROW EXCLUSIVE); a cascaded delete goes on from
//     that table, as truncate … cascade goes on from every table it reaches, while a set null or a
//     cascaded update stops at the table it writes. An insert's on conflict do update is read as an
//     update too. Such a table is read Through the table it is reached from unless an action
//     writes it.
//
// The foreign keys followed are the ones the catalog holds, read when the census is taken; Census
// adds the ones earlier pending migrations add (reading.keys), which the lock audit, applying
// each migration before it reads the next, finds in the catalog. Where the census cannot read the
// tables of a statement of the migration, or of its whole text, CensusTables answers the tables it
// did read with an *UnreadError that names each such statement; any other error answers no table.
func CensusTables(ctx context.Context, q Querier, sql string) ([]TouchedTable, error) {
	statements, parseErr := statementsOfText(sql)
	read, err := readParsedCode(ctx, q, nil, sql, statements, parseErr, newCodeReader(ctx, q, nil), unfiredTriggers{})
	if err != nil {
		return nil, err
	}
	var keys []foreignKey
	if read.writesRows() {
		if keys, err = foreignKeys(ctx, q); err != nil {
			return nil, err
		}
	}
	tables, err := censusTables(ctx, q, read, keys)
	if err != nil {
		return nil, err
	}
	unread := read.unread
	for _, locked := range read.locked {
		unread = append(unread, locked.refusal)
	}
	if len(unread) > 0 {
		return tables, &UnreadError{Statements: unread}
	}
	return tables, nil
}

// censusTables is CensusTables over a migration's reading, following keys, the foreign keys the
// database holds by the time the migration applies.
func censusTables(ctx context.Context, q Querier, read censusReading, keys []foreignKey) ([]TouchedTable, error) {
	writes := map[string]rowWrite{}
	unconditional := map[string]bool{}
	routes := map[string]touch{}
	route := func(name string, t touch) {
		if current := routes[name]; current.route == "" || current.lock && !t.lock {
			routes[name] = t
		}
	}
	indexTables := map[string]string{}
	tableOf := func(index string) (string, error) {
		if table, read := indexTables[index]; read {
			return table, nil
		}
		table, err := indexTable(ctx, q, index)
		if err == nil {
			indexTables[index] = table
		}
		return table, err
	}
	for _, table := range read.tables {
		writes[table.name] |= table.writes
		if !table.conditional {
			unconditional[table.name] = true
		}
	}
	for _, table := range read.routeTables {
		writes[table.name] |= table.writes
		if !table.conditional {
			unconditional[table.name] = true
		}
		route(table.name, table)
	}
	for _, index := range read.indexes {
		table, err := tableOf(index.name)
		if err != nil {
			return nil, err
		}
		if table == "" {
			continue
		}
		if _, named := writes[table]; !named {
			writes[table] = 0
		}
		if !index.conditional {
			unconditional[table] = true
		}
	}
	for _, index := range read.routeIndexes {
		table, err := tableOf(index.name)
		if err != nil {
			return nil, err
		}
		if table == "" {
			continue
		}
		if _, named := writes[table]; !named {
			writes[table] = 0
		}
		route(table, index)
	}
	tables := make([]TouchedTable, 0, len(writes))
	for name := range writes {
		tables = append(tables, TouchedTable{Name: name, Conditional: !unconditional[name], Route: routes[name].route, Via: routes[name].via})
	}
	for name, through := range reachedByForeignKeys(writes, keys) {
		if _, named := writes[name]; !named {
			tables = append(tables, TouchedTable{Name: name, Through: through})
		}
	}
	slices.SortFunc(tables, func(a, b TouchedTable) int { return strings.Compare(a.Name, b.Name) })
	return tables, nil
}

// indexTable names the table of the index named index (a RelationName, which to_regclass reads),
// in the census's name form: its schema only where the table is not visible on q's search_path,
// which is where its regclass would print it qualified. It answers "" where the database holds no
// index of that name: the pending migration that creates it names its table. censusTables and
// firstLockNames both resolve an index's table through it.
func indexTable(ctx context.Context, q Querier, index string) (string, error) {
	var schema, table string
	err := q.QueryRow(ctx, `
		select case when pg_table_is_visible(c.oid) then '' else n.nspname::text end, c.relname::text
		from pg_index i
			join pg_class c on c.oid = i.indrelid
			join pg_namespace n on n.oid = c.relnamespace
		where i.indexrelid = to_regclass($1)`, index).Scan(&schema, &table)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("resolve index %s: %w", index, err)
	}
	return RelationName(schema, table), nil
}

// foreignKey is one foreign key of the database: the table that holds it, the table it
// references, each in the census's name form (RelationName), and its on delete action
// (pg_constraint.confdeltype: c is cascade).
type foreignKey struct {
	from, to, onDelete string
}

// foreignKeys reads every foreign key the catalog holds, each table named as indexTable names one:
// its schema only where it is not visible on q's search_path. They come in the order of the two
// tables' regclass texts and then the key's name, so reachedByForeignKeys meets them in one order
// on every census.
func foreignKeys(ctx context.Context, q Querier) ([]foreignKey, error) {
	rows, err := q.Query(ctx, `
		select case when pg_table_is_visible(f.oid) then '' else fn.nspname::text end, f.relname::text,
			case when pg_table_is_visible(t.oid) then '' else tn.nspname::text end, t.relname::text,
			k.confdeltype::text
		from pg_constraint k
			join pg_class f on f.oid = k.conrelid
			join pg_namespace fn on fn.oid = f.relnamespace
			join pg_class t on t.oid = k.confrelid
			join pg_namespace tn on tn.oid = t.relnamespace
		where k.contype = 'f'
		order by k.conrelid::regclass::text, k.confrelid::regclass::text, k.conname`)
	if err != nil {
		return nil, fmt.Errorf("read foreign keys: %w", err)
	}
	keys, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (foreignKey, error) {
		var fromSchema, from, toSchema, to string
		var key foreignKey
		err := row.Scan(&fromSchema, &from, &toSchema, &to, &key.onDelete)
		key.from, key.to = RelationName(fromSchema, from), RelationName(toSchema, to)
		return key, err
	})
	if err != nil {
		return nil, fmt.Errorf("read foreign keys: %w", err)
	}
	return keys, nil
}

// reachedByForeignKeys names each table a foreign key reaches from the rows writes says the
// migration writes, with the table it is reached from (CensusTables says which keys reach where).
func reachedByForeignKeys(writes map[string]rowWrite, keys []foreignKey) map[string]string {
	reached := map[string]string{}
	reach := func(table, from string) {
		if _, ok := reached[table]; !ok {
			reached[table] = from
		}
	}
	type removal struct {
		table     string
		truncates bool
	}
	var removals []removal
	for _, table := range slices.Sorted(maps.Keys(writes)) {
		w := writes[table]
		for _, key := range keys {
			if w&(insertsRows|updatesRows|dropsTable) != 0 && key.from == table {
				reach(key.to, table)
			}
			if w&updatesRows != 0 && key.to == table {
				reach(key.from, table)
			}
		}
		if w&deletesRows != 0 {
			removals = append(removals, removal{table: table})
		}
		if w&truncatesRows != 0 {
			removals = append(removals, removal{table: table, truncates: true})
		}
	}
	done := map[removal]bool{}
	for len(removals) > 0 {
		r := removals[0]
		removals = removals[1:]
		if done[r] {
			continue
		}
		done[r] = true
		for _, key := range keys {
			if key.to != r.table {
				continue
			}
			reach(key.from, r.table)
			if r.truncates || key.onDelete == "c" {
				removals = append(removals, removal{table: key.from, truncates: r.truncates})
			}
		}
	}
	return reached
}

// touch is one relation a statement of a migration names: its census name (RelationName), what the
// statement does to its rows, whether the statement names it as the table a foreign key
// references (referencedByItsPrimaryKey reads that), and whether a DO block's body names it
// (TouchedTable.Conditional). A touch a route reaches has the route and how it reaches the table
// (TouchedTable.Route, Via); lock says that route is a lock-only target, one that only locks the
// table, as an attach partition locks its partition and a create table … inherits its parents
// (codeFollower.target), so the first later route that is not a lock-only target is the table's
// Route (censusTables), whether or not it writes the table.
type touch struct {
	name        string
	route, via  string
	writes      rowWrite
	references  bool
	conditional bool
	lock        bool
}

// censusReading is the census's reading of a migration (reader): the tables its statements name,
// the indexes they drop or alter, whose tables the catalog names (indexTable), the tables and
// indexes a route reaches (code, a view the migration writes, a foreign key's action, an ancestor
// whose write reaches its descendants, a statement's own write or lock of a table it does not
// name), the foreign keys they add, each from a create table's or an alter table's own table to the
// table it references, and, for each statement whose tables or code the census cannot read, its
// refusal, in the migration's order; locked holds the refusals of routes whose code another
// session's lock on a table kept the census from reading.
type censusReading struct {
	tables, indexes           []touch
	routeTables, routeIndexes []touch
	keys                      []foreignKey
	unread                    []string
	locked                    []lockedRefusal
}

// lockedRefusal is the refusal of a route whose code a lock another session holds on table kept
// the census from reading (codeFollower.locked). Census refuses it only where it does not refuse
// table itself for that lock (TableCensus.Unread), which names the holder.
type lockedRefusal struct {
	table, refusal string
}

// writesRows says whether a statement of the reading writes or drops a table, the one case in
// which CensusTables needs the catalog's foreign keys.
func (r censusReading) writesRows() bool {
	return slices.ContainsFunc(r.tables, func(table touch) bool { return table.writes != 0 }) ||
		slices.ContainsFunc(r.routeTables, func(table touch) bool { return table.writes != 0 })
}

// dropsTables reports whether a statement of the reading drops a table, which drops the table's
// own foreign keys too and locks each table they reference ACCESS EXCLUSIVE (firstLockNames).
func (r censusReading) dropsTables() bool {
	return slices.ContainsFunc(r.tables, func(table touch) bool { return table.writes&dropsTable != 0 })
}

// readMigrationTables reads sql, parsed once (statementsOfText: the reader reads no treeNames),
// through a reader on q, nil for no database, with schema, current_schema() where the caller has
// read it already, nil for the reader to read it through q the first time generated SQL needs it.
func readMigrationTables(ctx context.Context, q Querier, schema *string, sql string) (censusReading, error) {
	statements, err := statementsOfText(sql)
	return readParsed(ctx, q, schema, sql, statements, err)
}

// readParsed reads sql's statements as statementsOfText or parseMigration answered them,
// statements or parseErr, through a reader on q and schema (readMigrationTables). A text that does
// not parse reads no table and one refusal (unparsedText).
func readParsed(ctx context.Context, q Querier, schema *string, sql string, statements []statement, parseErr error) (censusReading, error) {
	return readParsedCode(ctx, q, schema, sql, statements, parseErr, nil, unfiredTriggers{})
}

// readParsedCode adds calls and fired triggers to the direct reading, in statement order.
// A nil code reader keeps the runner's first locks and bounded-write proofs on direct names.
// unfired are the triggers of graph_tuples the census proves the migration's own inserts into it
// run for none of the rows of (questionProof), which the code reader passes over for those inserts
// alone; the zero value, as a reading without the census's proof takes it (CensusTables), follows
// every trigger.
func readParsedCode(ctx context.Context, q Querier, schema *string, sql string, statements []statement, parseErr error, code *codeReader, unfired unfiredTriggers) (censusReading, error) {
	if parseErr != nil {
		return censusReading{unread: []string{unparsedText(sql, parseErr)}}, nil
	}
	r := &reader{ctx: ctx, q: q, schema: schema, schemaRead: schema != nil, code: code, unfired: unfired}
	if code != nil {
		code.start()
		r.memo = code.memo
	}
	if err := r.readStatements(statements); err != nil {
		return censusReading{}, err
	}
	return r.reading, nil
}

// readText is the reading of sql with no database, TouchedTables': a reader with no database
// sends no query, so nothing it reads can fail.
func readText(sql string) censusReading {
	read, _ := readMigrationTables(context.Background(), nil, nil, sql)
	return read
}

// unparsedText is the refusal of a migration whose text does not parse at all, err being
// statementsOfText's error (parseMigration's), which names no statement: at the line of the
// parser's cursor where the parser gives one (Cursorpos, which counts characters from 1).
func unparsedText(sql string, err error) string {
	var at string
	var parseErr *pgqueryparser.Error
	if errors.As(err, &parseErr) && parseErr.Cursorpos > 0 {
		line, n := 1, 0
		for _, c := range sql {
			if n++; n >= parseErr.Cursorpos {
				break
			}
			if c == '\n' {
				line++
			}
		}
		at = " at line " + strconv.Itoa(line)
	}
	return fmt.Sprintf("the census cannot read the tables of the migration: its text does not parse%s (%v)", at, err)
}

// reader reads a migration's parsed statements into the reading it builds. It holds the database
// it reads through, q, nil where it has none (TouchedTables), and current_schema() as q answers it
// (currentSchema), which generated SQL can name; the number of the top-level statement being read,
// from 1; whether that statement stands in a DO block's body (inDo), and the line of the body being
// read (line, 0 outside a body); and why the census cannot read the statement, if it cannot (why,
// found at whyLine, whyParse true for a parse failure). readStatement reads one parsed statement
// node, and readBody a DO block's PL/pgSQL body. memo is the code reader's (codeReader.memo), where
// the reader has one, so the code follower parses no body or statement text the reader parsed;
// nil where it has none.
// unfired are the triggers the code follower passes over for the statements it names
// (readParsedCode).
type reader struct {
	ctx         context.Context
	q           Querier
	schema      *string
	schemaRead  bool
	reading     censusReading
	statement   int
	inDo        bool
	line        int
	why         string
	whyLine     int
	whyParse    bool
	code        *codeReader
	memo        *parseMemo
	resolveName func(schema, name string) (string, error)
	resolveErr  error
	unfired     unfiredTriggers
}

// readStatements reads the top-level statements of a migration, as statementsOfText gives them,
// each numbered from 1. A statement whose tables the census cannot read adds one refusal to the
// reading, naming it and why, beside the tables it did read:
//
//	the census cannot read the tables of statement <n> of the migration (<%q of its firstLine>): <why>
func (r *reader) readStatements(statements []statement) error {
	for i, s := range statements {
		r.statement, r.why, r.whyLine, r.whyParse = i+1, "", 0, false
		if err := r.readStatement(s.tree); err != nil {
			return err
		}
		if r.why != "" {
			r.reading.unread = append(r.reading.unread, fmt.Sprintf("the census cannot read the tables of statement %d of the migration (%q): %s", r.statement, firstLine(s.text), r.why))
		}
		if r.code != nil {
			var proven *unfiredTriggers
			if slices.Contains(r.unfired.statements, i) {
				proven = &r.unfired
			}
			if err := r.code.follow(s, i+1, &r.reading, proven); err != nil {
				return err
			}
		}
	}
	return nil
}

// cannotRead records why the census cannot read the statement being read. The first reason stands,
// but that in a DO block's body a reason at an earlier line of the body replaces it, so the refusal
// names the first statement of the body the census cannot read, whatever order the body's tree is
// walked in. It reports whether this reason was recorded.
func (r *reader) cannotRead(why string) bool {
	if r.why == "" || r.line < r.whyLine {
		r.why, r.whyLine, r.whyParse = why, r.line, false
		return true
	}
	return false
}

// cannotParse records a parse failure, keeping its diagnostic distinct from a readable parse
// tree whose effects the census cannot read (codeFollower.bodySQL).
func (r *reader) cannotParse(why string) {
	if r.cannotRead(why) {
		r.whyParse = true
	}
}

// readStatement reads a parsed statement node, of the migration's top level, of a DO block's body
// or of the SQL an EXECUTE in a body runs, into the reading: it walks the node's whole tree, so a
// data-modifying WITH, an EXPLAIN or a PREPARE of a write and a BEGIN ATOMIC body are read, and
// reads each message the walk meets (readMessage). A node that nodeOf cannot read, or whose tree
// holds a message carrying unknown bytes, a field a later libpg_query writes that these generated
// types do not declare (as fieldList.admits refuses one), is a statement the census cannot read.
func (r *reader) readStatement(n *pg_query.Node) error {
	_, m, ok := nodeOf(n)
	if !ok || carriesUnknown(n.ProtoReflect()) {
		r.cannotRead("its parse tree holds a field the census does not know")
		return nil
	}
	var err error
	walk(m, func(msg protoreflect.Message) {
		if err == nil {
			err = r.readMessage(msg)
		}
	})
	if err == nil {
		err = r.resolveErr
	}
	return err
}

// carriesUnknown says whether m or any message under it carries unknown bytes.
func carriesUnknown(m protoreflect.Message) bool {
	unknown := false
	walk(m, func(msg protoreflect.Message) {
		unknown = unknown || len(msg.GetUnknown()) > 0
	})
	return unknown
}

// readMessage reads one message of a statement's tree:
//
//   - an insert's relation, which it inserts rows of, and with on conflict … do update also
//     updates; an update's and a delete's relation (its FROM or USING tables are reads); each
//     relation of a truncate; each relation of a lock table, which writes no row; the relation of a
//     create index and of a create trigger;
//   - an alter table's relation, and an alter index's index, whose table the catalog names
//     (indexTable); a rename's relation where it renames a table, a table's constraint or a
//     column of a table, and its index where it renames an index; the relation of an alter table …
//     set schema;
//   - each table a drop table drops, each index a drop index drops, and the table of each trigger
//     a drop trigger drops: every part of the trigger's name but the last (relationNamed);
//   - the table each foreign key references (a Constraint), marked as a reference;
//   - the foreign keys a create table or an alter table adds (addedKeys);
//   - a DO block's body (readDo).
//
// Every other message reads no table, so a statement form the reader does not know reads none, and
// the lock audit (pgmigratetest.CheckTouchedTablesAgainstLocks) fails on each store migration
// written in one. A statement with cascade (changesWithCascade), a drop owned or a reassign owned
// is a statement the census cannot read: the tables it names are still read as above.
func (r *reader) readMessage(msg protoreflect.Message) error {
	if changesWithCascade(msg) {
		r.cannotRead("it uses cascade, and the census does not read what the cascade changes or drops")
	}
	switch node := msg.Interface().(type) {
	case *pg_query.DropOwnedStmt, *pg_query.ReassignOwnedStmt:
		r.cannotRead("the census does not read which objects the role owns")
	case *pg_query.InsertStmt:
		writes := insertsRows
		if node.GetOnConflictClause().GetAction() == pg_query.OnConflictAction_ONCONFLICT_UPDATE {
			writes |= updatesRows
		}
		r.table(node.GetRelation(), writes)
	case *pg_query.UpdateStmt:
		r.table(node.GetRelation(), updatesRows)
	case *pg_query.DeleteStmt:
		r.table(node.GetRelation(), deletesRows)
	case *pg_query.TruncateStmt:
		for _, relation := range node.GetRelations() {
			r.table(relation.GetRangeVar(), truncatesRows)
		}
	case *pg_query.LockStmt:
		for _, relation := range node.GetRelations() {
			r.table(relation.GetRangeVar(), 0)
		}
	case *pg_query.IndexStmt:
		r.table(node.GetRelation(), 0)
	case *pg_query.CreateTrigStmt:
		r.table(node.GetRelation(), 0)
	case *pg_query.CreateStmt:
		r.addedKeys(msg, node.GetRelation())
	case *pg_query.AlterTableStmt:
		switch node.GetObjtype() {
		case pg_query.ObjectType_OBJECT_TABLE:
			r.table(node.GetRelation(), 0)
			r.addedKeys(msg, node.GetRelation())
		case pg_query.ObjectType_OBJECT_INDEX:
			r.index(node.GetRelation())
		}
	case *pg_query.RenameStmt:
		switch renamed := node.GetRenameType(); {
		case renamed == pg_query.ObjectType_OBJECT_TABLE, renamed == pg_query.ObjectType_OBJECT_TABCONSTRAINT, node.GetRelationType() == pg_query.ObjectType_OBJECT_TABLE:
			r.table(node.GetRelation(), 0)
		case renamed == pg_query.ObjectType_OBJECT_INDEX:
			r.index(node.GetRelation())
		}
	case *pg_query.AlterObjectSchemaStmt:
		if node.GetObjectType() == pg_query.ObjectType_OBJECT_TABLE {
			r.table(node.GetRelation(), 0)
		}
	case *pg_query.DropStmt:
		for _, object := range node.GetObjects() {
			parts := object.GetList().GetItems()
			switch node.GetRemoveType() {
			case pg_query.ObjectType_OBJECT_TABLE:
				if name, ok := r.relationNamed(parts); ok {
					r.reading.tables = append(r.reading.tables, touch{name: name, writes: dropsTable, conditional: r.inDo})
				}
			case pg_query.ObjectType_OBJECT_INDEX:
				if name, ok := r.relationNamed(parts); ok {
					r.reading.indexes = append(r.reading.indexes, touch{name: name, conditional: r.inDo})
				}
			case pg_query.ObjectType_OBJECT_TRIGGER:
				if name, ok := r.relationNamed(parts[:max(len(parts)-1, 0)]); ok {
					r.reading.tables = append(r.reading.tables, touch{name: name, conditional: r.inDo})
				}
			}
		}
	case *pg_query.Constraint:
		if node.GetContype() == pg_query.ConstrType_CONSTR_FOREIGN && node.GetPktable() != nil {
			r.reading.tables = append(r.reading.tables, touch{name: r.name(node.GetPktable().GetSchemaname(), node.GetPktable().GetRelname()), references: true, conditional: r.inDo})
		}
	case *pg_query.DoStmt:
		return r.readDo(node)
	}
	return nil
}

// changesWithCascade says whether msg changes or drops dependents with cascade. Every DropStmt
// and drop subscription is covered, with no kind of object let through. Every AlterTableCmd is
// covered too: besides drop column and drop constraint, an alter type's add, alter or drop
// attribute propagates to the type's typed tables and their descendants. An alter type's rename
// attribute propagates to those tables as well (RenameStmt); an alter domain's drop constraint is
// the other cascading drop (AlterDomainStmt, subtype X).
//
// Postgres locks the tables those changes reach, and the census does not read them from the parse
// tree or pg_depend. With RESTRICT, the default, these statements keep their reading. Drops and
// changes of owned objects are refused separately, with or without cascade (readMessage).
// TestCensusRefusesAStatementItCannotRead holds both rules.
func changesWithCascade(msg protoreflect.Message) bool {
	const cascade = pg_query.DropBehavior_DROP_CASCADE
	switch node := msg.Interface().(type) {
	case *pg_query.DropStmt:
		return node.GetBehavior() == cascade
	case *pg_query.DropSubscriptionStmt:
		return node.GetBehavior() == cascade
	case *pg_query.AlterTableCmd:
		return node.GetBehavior() == cascade
	case *pg_query.RenameStmt:
		return node.GetBehavior() == cascade
	case *pg_query.AlterDomainStmt:
		return node.GetSubtype() == "X" && node.GetBehavior() == cascade
	}
	return false
}

// rangeName is a RangeVar's relation in the census's name form. A catalog name is dropped:
// Postgres refuses one other than the current database, so a three-part name that runs names the
// relation its schema and name do.
func rangeName(relation *pg_query.RangeVar) string {
	return RelationName(relation.GetSchemaname(), relation.GetRelname())
}

func (r *reader) name(schema, name string) string {
	if r.resolveName != nil && r.resolveErr == nil {
		resolved, err := r.resolveName(schema, name)
		r.resolveErr = err
		return resolved
	}
	return RelationName(schema, name)
}

// table reads relation, which a statement names, as a table it writes writes of; a statement that
// gives none reads nothing.
func (r *reader) table(relation *pg_query.RangeVar, writes rowWrite) {
	if relation != nil {
		r.reading.tables = append(r.reading.tables, touch{name: r.name(relation.GetSchemaname(), relation.GetRelname()), writes: writes, conditional: r.inDo})
	}
}

// index reads relation, which a statement names, as an index it alters.
func (r *reader) index(relation *pg_query.RangeVar) {
	if relation != nil {
		r.reading.indexes = append(r.reading.indexes, touch{name: r.name(relation.GetSchemaname(), relation.GetRelname()), conditional: r.inDo})
	}
}

// relationNamed reads a relation's name from a list of name parts, as a drop gives it: [name],
// [schema, name] or [catalog, schema, name], the catalog dropped as rangeName drops it. A part that
// is not a String, and more than three parts, are a name the census cannot read, and ok is false.
func (r *reader) relationNamed(parts []*pg_query.Node) (name string, ok bool) {
	strs := names(parts)
	ok = len(parts) >= 1 && len(parts) <= 3
	for _, part := range parts {
		ok = ok && part.GetString_() != nil
	}
	if !ok {
		r.cannotRead("it names a relation as " + strings.Join(strs, ".") + ", which the census cannot read")
		return "", false
	}
	schema, name := nameParts(parts)
	return r.name(schema, name), true
}

// addedKeys reads the foreign keys statement, a create table or an alter table of the table
// relation names, adds: one from that table to the table each foreign key under it references.
// Where any of them cascades on delete, every key of the statement reads as cascading, which
// reaches more tables, never fewer.
func (r *reader) addedKeys(statement protoreflect.Message, relation *pg_query.RangeVar) {
	var to []string
	cascades := false
	walk(statement, func(msg protoreflect.Message) {
		constraint, ok := msg.Interface().(*pg_query.Constraint)
		if ok && constraint.GetContype() == pg_query.ConstrType_CONSTR_FOREIGN && constraint.GetPktable() != nil {
			to = append(to, r.name(constraint.GetPktable().GetSchemaname(), constraint.GetPktable().GetRelname()))
			cascades = cascades || constraint.GetFkDelAction() == "c"
		}
	})
	onDelete := "a"
	if cascades {
		onDelete = "c"
	}
	for _, table := range to {
		r.reading.keys = append(r.reading.keys, foreignKey{from: r.name(relation.GetSchemaname(), relation.GetRelname()), to: table, onDelete: onDelete})
	}
}

// doArgs are a DO block's body (the DefElem as) and its language as written (the DefElem
// language, plpgsql where it has none).
func doArgs(do *pg_query.DoStmt) (body, language string) {
	language = "plpgsql"
	for _, arg := range do.GetArgs() {
		switch def := arg.GetDefElem(); def.GetDefname() {
		case "as":
			body = def.GetArg().GetString_().GetSval()
		case "language":
			language = def.GetArg().GetString_().GetSval()
		}
	}
	return body, language
}

// readDo reads a DO block: its body, in the block's language (doArgs). A body in PL/pgSQL is
// read as readBody reads it, everything read in it conditional; a body in any other language is
// one the census cannot read.
func (r *reader) readDo(do *pg_query.DoStmt) error {
	body, language := doArgs(do)
	if strings.ToLower(language) != "plpgsql" {
		r.cannotRead(fmt.Sprintf("its DO block is in the language %s, whose body the census cannot read", language))
		return nil
	}
	inDo, line := r.inDo, r.line
	r.inDo = true
	defer func() { r.inDo, r.line = inDo, line }()
	return r.readBody(body)
}

// readBody reads a DO block's PL/pgSQL body from the tree parsePlpgsql gives of it, parsed once
// a census (parseMemo.plpgsql), walked whole (readPlpgsql). A body that does not parse as
// PL/pgSQL is one the census cannot read.
func (r *reader) readBody(body string) error {
	tree, err := r.memo.plpgsql(body)
	if err != nil {
		r.cannotParse(fmt.Sprintf("its DO block's body does not parse as PL/pgSQL (%v)", err))
		return nil
	}
	return r.readPlpgsql(tree)
}

// plpgsqlStatements are the kinds of PL/pgSQL statement (PLpgSQL_stmt_<kind>) that run no SQL but
// the SQL their PLpgSQL_expr hold, which readPlpgsql reads. dynexecute and dynfors, and a
// statement holding a dynquery, run generated SQL (readGenerated); any other kind is one the
// census does not read.
var plpgsqlStatements = []string{
	"block", "assign", "if", "case", "loop", "while", "fori", "fors", "forc", "foreach_a", "exit",
	"return", "return_next", "return_query", "raise", "assert", "execsql", "getdiag", "open",
	"fetch", "close", "perform", "call", "commit", "rollback",
}

// readPlpgsql reads one value of a body's decoded tree: each element of an array, and each value of
// an object, in the order of their keys, the line of the body being the lineno of the nearest
// object that holds one. A PLpgSQL_stmt_<kind> is read as readPlpgsqlStatement reads it, and a
// PLpgSQL_expr as readExpr reads it.
func (r *reader) readPlpgsql(v any) error {
	switch v := v.(type) {
	case []any:
		for _, element := range v {
			if err := r.readPlpgsql(element); err != nil {
				return err
			}
		}
	case map[string]any:
		line := r.line
		defer func() { r.line = line }()
		if lineno, ok := v["lineno"].(float64); ok {
			r.line = int(lineno)
		}
		for _, key := range slices.Sorted(maps.Keys(v)) {
			var err error
			switch kind, isStatement := strings.CutPrefix(key, "PLpgSQL_stmt_"); {
			case isStatement:
				err = r.readPlpgsqlStatement(kind, v[key])
			case key == "PLpgSQL_expr":
				err = r.readExpr(v[key])
			default:
				err = r.readPlpgsql(v[key])
			}
			if err != nil {
				return err
			}
		}
	}
	return nil
}

// readPlpgsqlStatement reads a PL/pgSQL statement of kind, at its lineno of the body: the SQL a
// dynexecute, a dynfors or a statement holding a dynquery (open … for execute, return query
// execute) generates, read by readGenerated, and then every field of it (readPlpgsql). A kind that
// is not on plpgsqlStatements is one the census does not read.
func (r *reader) readPlpgsqlStatement(kind string, v any) error {
	statement, _ := v.(map[string]any)
	line := r.line
	defer func() { r.line = line }()
	if lineno, ok := statement["lineno"].(float64); ok {
		r.line = int(lineno)
	}
	switch {
	case kind == "dynexecute" || kind == "dynfors":
		if err := r.readGenerated(statement["query"]); err != nil {
			return err
		}
	case !slices.Contains(plpgsqlStatements, kind):
		r.cannotRead(fmt.Sprintf("its DO block's body holds a %s at line %d, which the census does not read", kind, r.line))
		return nil
	}
	if dynquery, dynamic := statement["dynquery"]; dynamic {
		if err := r.readGenerated(dynquery); err != nil {
			return err
		}
	}
	return r.readPlpgsql(statement)
}

// readExpr reads a PLpgSQL_expr: one whose parseMode is 0 (or absent) holds a whole SQL statement
// in query, read as the body's statements (readBodySQL), parsed once a census (parseMemo.read);
// one of any other parseMode is an expression (a condition, an assignment's value, a raise
// parameter), a read, which touches nothing.
func (r *reader) readExpr(v any) error {
	expr, _ := v.(map[string]any)
	if mode, _ := expr["parseMode"].(float64); mode != 0 {
		return nil
	}
	query, _ := expr["query"].(string)
	statements, err := r.memo.read(query)
	if err != nil {
		r.cannotParse(fmt.Sprintf("the statement at line %d of its DO block's body does not parse (%v)", r.line, err))
		return nil
	}
	return r.readBodySQL(statements)
}

// readBodySQL reads each statement a body runs as readStatement reads a top-level one.
func (r *reader) readBodySQL(statements []statement) error {
	for _, s := range statements {
		if err := r.readStatement(s.tree); err != nil {
			return err
		}
	}
	return nil
}

// generatedStatements are the statements of the SQL an EXECUTE runs, v being the field of the
// statement that holds the PLpgSQL_expr of its text, as parse reads them: ok where generatedSQL
// resolves the text, and the SQL it gives parses and holds no parameter (a $n, which only a USING
// value fills); parseErr where that SQL does not parse. readGenerated and the code follower's
// generated both read an EXECUTE through it.
func (r *reader) generatedStatements(v any, parse func(string) ([]statement, error)) (statements []statement, parseErr error, ok bool, err error) {
	field, _ := v.(map[string]any)
	expr, _ := field["PLpgSQL_expr"].(map[string]any)
	text, _ := expr["query"].(string)
	sql, ok, err := r.generatedSQL(text)
	if err != nil || !ok {
		return nil, nil, false, err
	}
	if statements, parseErr = parse(sql); parseErr != nil {
		return nil, parseErr, false, nil
	}
	if slices.ContainsFunc(statements, func(s statement) bool { return holdsParameter(s.tree) }) {
		return nil, nil, false, nil
	}
	return statements, nil, true, nil
}

// readGenerated reads the SQL an EXECUTE at the current line of the body runs, v being the field
// of the statement that holds the PLpgSQL_expr of its text: each statement generatedStatements
// gives of it is read as the body's own statements are. SQL that does not parse is a statement
// the census cannot read, and any other SQL generatedStatements does not give is dynamic SQL the
// census cannot read.
func (r *reader) readGenerated(v any) error {
	statements, parseErr, ok, err := r.generatedStatements(v, r.memo.read)
	switch {
	case err != nil:
		return err
	case parseErr != nil:
		r.cannotParse(fmt.Sprintf("the statement at line %d of its DO block's body does not parse (%v)", r.line, parseErr))
		return nil
	case !ok:
		r.cannotRead(fmt.Sprintf("its DO block's body runs dynamic SQL (EXECUTE) at line %d of the body, whose tables the census cannot read", r.line))
		return nil
	}
	return r.readBodySQL(statements)
}

// holdsParameter says whether a statement's tree holds a parameter ($n).
func holdsParameter(n *pg_query.Node) bool {
	holds := false
	walk(n.ProtoReflect(), func(msg protoreflect.Message) {
		_, isParameter := msg.Interface().(*pg_query.ParamRef)
		holds = holds || isParameter
	})
	return holds
}

// generatedSQL resolves expression, the text of an EXECUTE's PL/pgSQL expression, to the SQL it
// makes, ok false where it cannot: the expression must be one target of a select with nothing else
// (parsed as select <expression>), made of constants and known schema values alone (constant).
func (r *reader) generatedSQL(expression string) (sql string, ok bool, err error) {
	tree, err := r.memo.generatedTree("select " + expression)
	if err != nil || len(tree.GetStmts()) != 1 {
		return "", false, nil
	}
	query := tree.GetStmts()[0].GetStmt().GetSelectStmt()
	if query == nil || carriesUnknown(query.ProtoReflect()) || len(query.GetTargetList()) != 1 {
		return "", false, nil
	}
	target := query.GetTargetList()[0].GetResTarget()
	onlyTarget := &pg_query.SelectStmt{TargetList: query.GetTargetList(), LimitOption: pg_query.LimitOption_LIMIT_OPTION_DEFAULT, Op: pg_query.SetOperation_SETOP_NONE}
	if target == nil || !proto.Equal(query, onlyTarget) || !proto.Equal(target, &pg_query.ResTarget{Val: target.GetVal(), Location: target.GetLocation()}) {
		return "", false, nil
	}
	return r.constant(target.GetVal())
}

// constant resolves an expression of generated SQL to its text, ok false where it is not made of
// these alone: a string constant; current_schema() or current_schema, as currentSchema reads it;
// a || b of two of them (also OPERATOR(pg_catalog.||)); and a plain call of format(fmt, args…),
// quote_ident(x) or quote_literal(x) (also pg_catalog-qualified) of them (call). A variable, a
// parameter, a subquery, a column, a NULL, a number, a cast and any other call or operator make
// the text unresolvable.
func (r *reader) constant(n *pg_query.Node) (string, bool, error) {
	switch node := n.GetNode().(type) {
	case *pg_query.Node_AConst:
		if value := node.AConst.GetSval(); value != nil && !node.AConst.GetIsnull() {
			return value.GetSval(), true, nil
		}
	case *pg_query.Node_SqlvalueFunction:
		if node.SqlvalueFunction.GetOp() == pg_query.SQLValueFunctionOp_SVFOP_CURRENT_SCHEMA {
			return r.currentSchema()
		}
	case *pg_query.Node_AExpr:
		if node.AExpr.GetKind() == pg_query.A_Expr_Kind_AEXPR_OP && catalogName(node.AExpr.GetName()) == "||" {
			left, ok, err := r.constant(node.AExpr.GetLexpr())
			if err != nil || !ok {
				return "", false, err
			}
			right, ok, err := r.constant(node.AExpr.GetRexpr())
			if err != nil || !ok {
				return "", false, err
			}
			return left + right, true, nil
		}
	case *pg_query.Node_FuncCall:
		return r.call(node.FuncCall)
	}
	return "", false, nil
}

// catalogName is the last part of a function's or an operator's name where the name is that part
// alone or pg_catalog and that part, "" otherwise.
func catalogName(parts []*pg_query.Node) string {
	strs := names(parts)
	switch {
	case len(parts) == 1 && parts[0].GetString_() != nil:
		return strs[0]
	case len(parts) == 2 && parts[0].GetString_() != nil && parts[1].GetString_() != nil && strs[0] == "pg_catalog":
		return strs[1]
	}
	return ""
}

// call resolves a call of generated SQL (constant): a plain call, with no ORDER BY, FILTER, OVER,
// WITHIN GROUP, *, DISTINCT or VARIADIC, of current_schema() with no argument, format with a
// format and arguments, or quote_ident or quote_literal of one argument, each argument resolved by
// constant.
func (r *reader) call(call *pg_query.FuncCall) (string, bool, error) {
	if call.GetAggOrder() != nil || call.GetAggFilter() != nil || call.GetOver() != nil || call.GetAggWithinGroup() || call.GetAggStar() || call.GetAggDistinct() || call.GetFuncVariadic() {
		return "", false, nil
	}
	args := make([]string, len(call.GetArgs()))
	for i, arg := range call.GetArgs() {
		value, ok, err := r.constant(arg)
		if err != nil || !ok {
			return "", false, err
		}
		args[i] = value
	}
	switch name := catalogName(call.GetFuncname()); {
	case name == "current_schema" && len(args) == 0:
		return r.currentSchema()
	case name == "format" && len(args) > 0:
		text, ok := formatted(args[0], args[1:])
		return text, ok, nil
	case name == "quote_ident" && len(args) == 1:
		text, ok := quoteIdentifier(args[0])
		return text, ok, nil
	case name == "quote_literal" && len(args) == 1:
		return quoteLiteral(args[0]), true, nil
	}
	return "", false, nil
}

// currentSchema is current_schema() as the reader's database answers it: the value the caller gave
// the reader, or else read through q the first time generated SQL needs it, in the census's
// transaction or connection, under the search_path the migration runs under. ok is false where the
// reader has no database (TouchedTables) or current_schema() is null.
func (r *reader) currentSchema() (string, bool, error) {
	if !r.schemaRead && r.q != nil {
		r.schemaRead = true
		if err := r.q.QueryRow(r.ctx, "select current_schema()").Scan(&r.schema); err != nil {
			return "", false, fmt.Errorf("read current_schema(): %w", err)
		}
	}
	if r.schema == nil {
		return "", false, nil
	}
	return *r.schema, true, nil
}

// formatted is format(f, args…) as Postgres's text_format writes it, ok false where the census does
// not resolve it: %s writes an argument as it is, %I as quote_ident writes it (quoteIdentifier), %L
// as quote_literal does (quoteLiteral), and %% a %. An argument is the next after the last one
// used, or the n-th where the specifier is %n$s, %n$I or %n$L. A width or a flag, another
// conversion, a format that ends inside a specifier and too few arguments are unresolved, as
// Postgres refuses the last two.
func formatted(f string, args []string) (string, bool) {
	var out strings.Builder
	last := 0
	for i := 0; i < len(f); i++ {
		if f[i] != '%' {
			out.WriteByte(f[i])
			continue
		}
		if i++; i < len(f) && f[i] == '%' {
			out.WriteByte('%')
			continue
		}
		arg := last + 1
		digits := i
		for digits < len(f) && f[digits] >= '0' && f[digits] <= '9' {
			digits++
		}
		if digits > i {
			n, err := strconv.Atoi(f[i:digits])
			if err != nil || n == 0 || digits >= len(f) || f[digits] != '$' {
				return "", false
			}
			arg, i = n, digits+1
		}
		if i >= len(f) || arg > len(args) {
			return "", false
		}
		last = arg
		switch f[i] {
		case 's':
			out.WriteString(args[arg-1])
		case 'I':
			quoted, ok := quoteIdentifier(args[arg-1])
			if !ok {
				return "", false
			}
			out.WriteString(quoted)
		case 'L':
			out.WriteString(quoteLiteral(args[arg-1]))
		default:
			return "", false
		}
	}
	return out.String(), true
}

// quoteIdentifier quotes ident as Postgres's quote_identifier does: bare where it is all a-z, 0-9
// and _, starts with a-z or _, and is no keyword but an unreserved one, by libpg_query's own keyword
// table (keywordKind); otherwise in double quotes, each quote doubled. ok is false where the
// scanner fails.
func quoteIdentifier(ident string) (string, bool) {
	bare := ident != "" && (ident[0] >= 'a' && ident[0] <= 'z' || ident[0] == '_')
	for _, c := range []byte(ident) {
		if bare = bare && (c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_'); !bare {
			break
		}
	}
	if bare {
		kind, err := keywordKind(ident)
		if err != nil {
			return "", false
		}
		bare = kind == pg_query.KeywordKind_NO_KEYWORD || kind == pg_query.KeywordKind_UNRESERVED_KEYWORD
	}
	if bare {
		return ident, true
	}
	return `"` + strings.ReplaceAll(ident, `"`, `""`) + `"`, true
}

// quoteLiteral quotes s as Postgres's quote_literal does: in single quotes, each quote and each
// backslash doubled, behind an E where s holds a backslash.
func quoteLiteral(s string) string {
	var out strings.Builder
	if strings.Contains(s, `\`) {
		out.WriteByte('E')
	}
	out.WriteByte('\'')
	for _, c := range []byte(s) {
		if c == '\'' || c == '\\' {
			out.WriteByte(c)
		}
		out.WriteByte(c)
	}
	out.WriteByte('\'')
	return out.String()
}

// firstLockTable is one existing table a transactional migration's first lock acquires
// SHARE UPDATE EXCLUSIVE on before the migration's own statements run (firstLockTables): its
// catalog OID, and its schema-qualified identifier for LOCK TABLE.
type firstLockTable struct {
	OID       uint32
	Qualified string
}

// firstLockNames names, sorted and once each, the tables whose autovacuum can hold up a
// migration's statements, given read, the migration's reading, and keys, the foreign keys the
// database holds by the time it applies. Those are the tables its statements lock in a mode that
// conflicts with an autovacuum's SHARE UPDATE EXCLUSIVE, and the tables of the indexes it drops or
// alters:
//
//   - every table the reading names but one a statement only inserts, updates or deletes rows of.
//     Those three take ROW EXCLUSIVE, which an autovacuum never blocks, so a table the migration
//     only writes rows of needs no first lock, and taking one would only hold up a concurrent
//     ANALYZE or index build of it;
//   - the table of each index the migration drops or alters (reading.indexes), resolved as
//     censusTables resolves it (indexTable); an index the database does not hold is skipped.
//     DROP INDEX locks that table ACCESS EXCLUSIVE. ALTER INDEX locks the index alone, and a
//     SET (fastupdate = …) locks it ACCESS EXCLUSIVE, which waits for the ROW EXCLUSIVE a vacuum
//     of the table holds on the index; the first lock on the table keeps every autovacuum off its
//     indexes. It is taken for every form of ALTER INDEX: on one no vacuum blocks, it costs what
//     any first lock costs (FirstLockTimeout): an ANALYZE or a DDL of the table waits for it;
//   - each table that a foreign key of a table the migration drops references, which DROP TABLE
//     locks ACCESS EXCLUSIVE as it drops the key (reachedByForeignKeys, from the dropped tables
//     alone).
//
// A table a foreign key reaches from rows the migration writes is locked ROW SHARE or ROW
// EXCLUSIVE, which an autovacuum never blocks, so it adds none. Nor does a table whose foreign key
// references a table that a truncate … cascade empties or a drop table … cascade drops, though
// Postgres locks it ACCESS EXCLUSIVE.
func firstLockNames(ctx context.Context, q Querier, read censusReading, keys []foreignKey) ([]string, error) {
	var names []string
	dropped := map[string]rowWrite{}
	for _, table := range read.tables {
		if table.writes&(insertsRows|updatesRows|deletesRows) == 0 {
			names = append(names, table.name)
		}
		if table.writes&dropsTable != 0 {
			dropped[table.name] = dropsTable
		}
	}
	for _, index := range read.indexes {
		table, err := indexTable(ctx, q, index.name)
		if err != nil {
			return nil, err
		}
		if table != "" {
			names = append(names, table)
		}
	}
	for table := range reachedByForeignKeys(dropped, keys) {
		names = append(names, table)
	}
	slices.Sort(names)
	return slices.Compact(names), nil
}

// firstLockTables returns, in firstLockNames' sorted order, every existing ordinary or partitioned
// table (pg_class.relkind in ('r', 'p')) that Locking.Exec takes SHARE UPDATE EXCLUSIVE on before
// a transactional migration's own statements run, given read and keys as firstLockNames takes
// them, resolved under q's search_path (the reset search_path that Pin and Census both set) with
// one catalog read for the tables and one for each index the migration drops or alters.
// Non-transactional migrations take no first lock, because a concurrent index build cannot run
// inside a transaction that holds one, so they return nil. A name is skipped where it resolves to
// no ordinary or partitioned table (a table the migration itself creates, or a view), and where
// q's role holds none of UPDATE, DELETE or TRUNCATE on it, which LOCK TABLE asks for that mode:
// such a table, which a runner that owns its tables never meets, gets no first lock, so the census
// judges its holders, and the runner waits for it, under the statements' bound. Two names of one
// table give it once, at the first. Both Locking.Exec and Locking.Census call this one function,
// so the runner's first-locked table set and the census's cannot drift.
func firstLockTables(ctx context.Context, q Querier, migration Migration, read censusReading, keys []foreignKey) ([]firstLockTable, error) {
	if migration.NonTransactional || nonTransactionalHeader(migration.SQL) {
		return nil, nil
	}
	names, err := firstLockNames(ctx, q, read, keys)
	if err != nil {
		return nil, err
	}
	if len(names) == 0 {
		return nil, nil
	}
	rows, err := q.Query(ctx, `
		select c.oid, n.nspname, c.relname
		from unnest($1::text[]) with ordinality as t(name, ord)
			join pg_class c on c.oid = to_regclass(t.name)
			join pg_namespace n on n.oid = c.relnamespace
		where c.relkind in ('r', 'p') and has_table_privilege(c.oid, 'UPDATE, DELETE, TRUNCATE')
		order by t.ord`, names)
	if err != nil {
		return nil, fmt.Errorf("resolve first-lock tables %s: %w", strings.Join(names, ", "), err)
	}
	tables := make([]firstLockTable, 0, len(names))
	seen := make(map[uint32]bool, len(names))
	var oid uint32
	var schema, relname string
	_, err = pgx.ForEachRow(rows, []any{&oid, &schema, &relname}, func() error {
		if !seen[oid] {
			seen[oid] = true
			tables = append(tables, firstLockTable{OID: oid, Qualified: pgx.Identifier{schema, relname}.Sanitize()})
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("resolve first-lock tables %s: %w", strings.Join(names, ", "), err)
	}
	return tables, nil
}
