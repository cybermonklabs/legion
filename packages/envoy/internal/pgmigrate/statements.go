package pgmigrate

import (
	"fmt"
	"slices"
	"strconv"
)

// RelationName is the name of a table, an index, a type, a function or another schema object as a
// statement writes it.
type RelationName struct {
	Schema, Name string // as Postgres reads each part: unquoted downcased, then truncated to 63 bytes; a written `public` schema reads as empty, so Same and every map key agree
	Placeholder  string // set ("%I" or "%L") for a name an execute template leaves to its arguments; Schema and Name are then empty
}

// Known says whether n names an object: Placeholder is empty and Name is set. The reader sets
// either Placeholder or Schema and Name, never both, and leaves all empty only for an unnamed
// index, which is not Known, so Same never matches it.
func (n RelationName) Known() bool { return n.Placeholder == "" && n.Name != "" }

// Same says whether n and o are both known and equal: an unknown name matches no name, itself
// included.
func (n RelationName) Same(o RelationName) bool { return n.Known() && o.Known() && n == o }

// Statement is one statement the guard or a test reads: every statement reads as a kind; a
// head the reader does not know reads as Unclassified, which the guard refuses at any size and the
// set's classification test refuses.
type Statement interface{ isStatement() }

// DML is an INSERT, UPDATE, DELETE, MERGE, SELECT (but a top-level SELECT … INTO, a CreateTable),
// VALUES or TABLE (a WITH of them included), a body's PERFORM, SELECT … INTO, FOR … IN, RETURN
// QUERY or OPEN … FOR static query, and a CALL (its procedure among the names its text calls): it
// builds no index. Writes is each relation it inserts into, updates, deletes from or merges into,
// a data-modifying WITH's included, in the order written, once for each write.
type DML struct {
	Writes []RelationName
	// Conflicts is each insert … on conflict of the statement, a data-modifying WITH's included, in
	// the order written.
	Conflicts []Conflict
	// refusal is a rule of AnySizeRefusal the statement's text meets: an execute template's on
	// conflict table, target or constraint is a placeholder.
	refusal anySize
}

// Conflict is an insert … on conflict: the insert's table as written, and its conflict target as
// written in the text the reader read (a body's, or a template's with each placeholder written as
// the reader writes it, templatePlaceholder), from the token after conflict up to do, "" where
// it names none.
type Conflict struct {
	Table  RelationName
	Target string
}

// TableStatement is a statement that builds no index and rewrites none (the allow-list's
// TableStatement row): admitted whatever its tables. A statement naming several tables gives one
// for each.
type TableStatement struct {
	Kind        TableKind
	Table       RelationName // the table it acts on
	Column      string       // the column a column subcommand changes (drop column, set default, …)
	Detached    RelationName // the partition a detach partition subcommand takes out of Table's tree
	Index       RelationName // the index an add unique | primary key using index or a replica identity using index names
	DropsColumn bool         // a drop column of Column
	// partial is why the reader read an alter table subcommand only in part (ReadInPart).
	partial string
}

// NoTable is a statement that names no existing table's storage (the allow-list's NoTable row).
type NoTable struct {
	Head     string         // its first words, lower case
	DropKind DropKind       // for a drop, the type of the objects it drops; zero for any other statement
	Dropped  []RelationName // for a drop of a DropKind that names its objects, the objects it drops
	Created  RelationName   // for a create view, the view it creates, whose row type bears its name
	// role says it is a role's statement, which names no relation: a create role, user or group,
	// an alter of one, or a grant or revoke of one.
	role bool
	// refusal is a rule of AnySizeRefusal its text meets: a change of a guarded setting
	// (settingRefusal), a view, materialized view or sequence outside public or temporary, a
	// schema it creates, or an operator, an operator class or family, a cast, an aggregate or a
	// type that names a function (functionObjectRefusal).
	refusal anySize
}

// RenameColumn is ALTER TABLE | VIEW | MATERIALIZED VIEW | FOREIGN TABLE … RENAME [COLUMN] a TO b,
// whatever the spelling (PostgreSQL renames a table's column through each): admitted; read for
// Touches.
type RenameColumn struct {
	Table    RelationName
	From, To string
}

// RenameType is ALTER TYPE | DOMAIN … RENAME TO or SET SCHEMA: admitted; read for Touches.
type RenameType struct{ From, To RelationName }

// DropConstraint is ALTER TABLE … DROP CONSTRAINT [IF EXISTS] n: admitted at any size (it builds
// nothing); read for Touches, so an attach after it is judged right before it runs.
type DropConstraint struct {
	Table RelationName
	Name  string
}

// Truncate is TRUNCATE of one table: admitted (new empty files, no index built over rows).
type Truncate struct{ Table RelationName }

// CreateType is CREATE TYPE … AS ENUM | (…) | RANGE: an enum, composite or range type, which has
// no constraint and no default.
type CreateType struct{ Type RelationName }

// AlterTypeAttribute is ALTER TYPE … ADD | DROP | ALTER | RENAME ATTRIBUTE: refused at any size.
type AlterTypeAttribute struct{ Type RelationName }

// AlterIndexOther is an ALTER INDEX holding any subcommand but SET (…) or RESET (…) (its
// subcommands split as an ALTER TABLE's are, so `set (…), set tablespace …` is one
// AlterIndexOther); the guard has PostgreSQL resolve its table from pg_index right before the
// statement.
type AlterIndexOther struct{ Index RelationName }

// Unclassified is a statement whose head the reader does not know.
type Unclassified struct{ Head string }

// CreateTable is CREATE [UNLOGGED | TEMPORARY] TABLE, CREATE TABLE … AS and a top-level SELECT …
// INTO.
type CreateTable struct {
	Table       RelationName
	Partitioned bool           // PARTITION BY
	IfNotExists bool           // IF NOT EXISTS: where the name already names a relation, the statement changes nothing
	Temporary   bool           // TEMP or TEMPORARY, or a name written in pg_temp: the session's table, beside any other of its name
	PartitionOf RelationName   // the parent a PARTITION OF names, which the new table becomes a partition of
	Inherits    []RelationName // the parents an INHERITS names, which the new table becomes a child of
	// partial is why the reader read the statement only in part (ReadInPart).
	partial string
}

// RenameRelation is ALTER TABLE | INDEX | VIEW | MATERIALIZED VIEW | FOREIGN TABLE | SEQUENCE …
// RENAME TO (To: the relation's own schema, the new name), and the same … SET SCHEMA (To: the new
// schema, the same name). It builds nothing; whatever the spelling, PostgreSQL resolves what
// Relation names, a table or another relation, wherever a later statement is judged.
type RenameRelation struct{ Relation, To RelationName }

// IndexBuildStatement is CREATE [UNIQUE] INDEX.
type IndexBuildStatement struct {
	Table                    RelationName
	Index                    RelationName // Name empty where unnamed; Placeholder set where an execute template leaves it
	Unique, Concurrent, Only bool
	// Definition is the statement's text after its table, as written in the text the reader read:
	// the access method, the key, include, nulls, with, tablespace and a predicate, as
	// IndexBuild.Definition.
	Definition string
	// Names is each name part Definition writes, a word or a quoted name, as the reader reads a
	// name's part (a word downcased, each cut to 63 bytes), keywords included, in the order written.
	Names []string
	// partial is why the reader read the statement only in part (ReadInPart).
	partial string
}

// IndexDropStatement is DROP INDEX of one or more indexes.
type IndexDropStatement struct{ Indexes []RelationName }

// ReindexTable is REINDEX TABLE, whatever its options: `(concurrently false)` parses as the option,
// and a concurrent reindex cannot run in a migration's transaction (25001).
type ReindexTable struct{ Table RelationName }

// ReindexIndex is REINDEX INDEX, whatever its options, as ReindexTable.
type ReindexIndex struct{ Index RelationName }

// ClusterTable is CLUSTER [VERBOSE | (options)] <table> [USING <index>], and the old
// CLUSTER <index> ON <table>; Table is the table in each, and Index the index written, zero where
// none is.
type ClusterTable struct{ Table, Index RelationName }

// AddIndexConstraint is ADD [CONSTRAINT n] UNIQUE | PRIMARY KEY | EXCLUDE with a column list
// (whatever index parameters follow, `using index tablespace` among them); not
// `USING INDEX <name>` with no column list.
type AddIndexConstraint struct {
	Table RelationName
	Kind  ConstraintKind
	Name  string // empty where unnamed
}

// AddColumn is ALTER TABLE … ADD [COLUMN].
type AddColumn struct {
	Table  RelationName
	Column AddedColumn
	// partial is why the reader read the column's definition only in part (ReadInPart).
	partial string
}

// AlterColumnType is ALTER [COLUMN] c [SET DATA] TYPE t [COLLATE x] [USING …].
type AlterColumnType struct {
	Table               RelationName
	Column              string
	Type                string   // the decoded base type name, without modifier or array syntax
	TypeSchema          string   // the written schema, or pg_catalog for a keyword type; empty where unqualified
	TypeArrayDimensions int      // the number of array bounds, zero for a scalar
	TypeModifiers       []string // the type modifiers as SQL expressions, separate from its decoded name
	Collate             string   // the COLLATE clause's name, empty where none
	Using               bool
	// partial is why the reader read the subcommand only in part (ReadInPart).
	partial string
}

// TableRewrite is a subcommand that rebuilds the table's indexes.
type TableRewrite struct {
	Table RelationName
	Kind  RewriteKind
}

// AttachPartition is ALTER TABLE … ATTACH PARTITION.
type AttachPartition struct {
	Table, Partition RelationName
	// partial is why the reader read the subcommand only in part (ReadInPart).
	partial string
}

// UnclassifiedAlter is an ALTER TABLE subcommand not known to build no index and rewrite no table.
type UnclassifiedAlter struct {
	Table    RelationName
	Words    string       // the subcommand's first three words, lower case, for an error
	Inherits RelationName // the parent an inherit subcommand makes Table a child of
}

// RenameFunction is ALTER FUNCTION | PROCEDURE | ROUTINE … RENAME TO or SET SCHEMA: a call by the
// new name would run a body no check reads.
type RenameFunction struct{ Function, To RelationName }

// AlterFunction is ALTER FUNCTION | PROCEDURE | ROUTINE … other than RENAME TO or SET SCHEMA (a
// volatility change among them): a later default calling it is judged as if volatile.
type AlterFunction struct {
	Function RelationName
	// refusal is a rule of AnySizeRefusal its text meets: its own set option of
	// standard_conforming_strings.
	refusal anySize
}

// AlterDomain is CREATE, ALTER or DROP DOMAIN: a later added column of it, or of a domain over it,
// is judged as of a type the catalog cannot describe.
type AlterDomain struct {
	Domain RelationName
	// refusal is the rule of AnySizeRefusal the calls of its check and default meet (domainRefusal).
	refusal anySize
}

// RenameSchema is ALTER SCHEMA … RENAME TO: a call qualified by the new name would run a body no
// check reads.
type RenameSchema struct{ Schema, To string }

// DynamicSQL is EXECUTE in a do body or a function body of SQL the reader does not read: any but a
// format template it reads (formatTemplate), and a do or function body it does not read.
type DynamicSQL struct {
	// why is why the reader does not read the SQL, one of the dynamic… reasons, or "" for an
	// execute of an expression the reader does not read.
	why string
}

// PlaceholderConstraint is ALTER TABLE … ADD CONSTRAINT n p in a format template, where p, a %s, %I
// or %L, stands for the whole constraint: it may build an index (unique, primary key, exclude) or
// none (check, foreign key), and no check can tell which.
type PlaceholderConstraint struct {
	Table       RelationName
	Name        string // the constraint's name, or the placeholder that stands for it
	Placeholder string // the placeholder that stands for the constraint
}

// CreateFunction is CREATE [OR REPLACE] FUNCTION or PROCEDURE: read so that a later migration's
// call can be followed.
type CreateFunction struct {
	Name     RelationName
	Args     string // the type of each in, inout or variadic parameter as the grammar reads it (int reads int4), with its schema where written, but pg_catalog, and public before a name no pg_catalog type bears, and [] for an array, each name part bare where it is a plain lower-case identifier and else double-quoted with each " doubled (quotedPart), comma-separated, names, defaults and out columns left out
	Language string // lower case: plpgsql and sql are read; another language is not
	Body     string
	// refusal is a rule of AnySizeRefusal its text meets: its own set option of
	// standard_conforming_strings.
	refusal anySize
	// copiesType says that a parameter's type is written as a column's (%type), which names the
	// type the column has when the definition runs, so Args cannot say which type it is.
	copiesType bool
	moved      bool
}

// Overload is the identity of a function's overload, under which a later definition replaces an
// earlier one, as CREATE OR REPLACE does. It is only compared.
type Overload struct{ definition CreateFunction }

// Overload is f's identity: its name and Args, or f's whole definition where a parameter copies a
// column's type, since two definitions of one such Args, around a change of the column's type, can
// define two overloads, and where Overloads read it after a move of a type name its Args writes
// (MovedTypes). Such a definition then replaces, and is replaced by, only a definition of its own
// text, whose body reads as its own.
func (f CreateFunction) Overload() Overload {
	if f.copiesType || f.moved {
		return Overload{f}
	}
	return Overload{CreateFunction{Name: f.Name, Args: f.Args}}
}

func (DML) isStatement()                   {}
func (TableStatement) isStatement()        {}
func (NoTable) isStatement()               {}
func (RenameColumn) isStatement()          {}
func (RenameType) isStatement()            {}
func (DropConstraint) isStatement()        {}
func (Truncate) isStatement()              {}
func (CreateType) isStatement()            {}
func (AlterTypeAttribute) isStatement()    {}
func (AlterIndexOther) isStatement()       {}
func (Unclassified) isStatement()          {}
func (CreateTable) isStatement()           {}
func (RenameRelation) isStatement()        {}
func (IndexBuildStatement) isStatement()   {}
func (IndexDropStatement) isStatement()    {}
func (ReindexTable) isStatement()          {}
func (ReindexIndex) isStatement()          {}
func (ClusterTable) isStatement()          {}
func (AddIndexConstraint) isStatement()    {}
func (AddColumn) isStatement()             {}
func (AlterColumnType) isStatement()       {}
func (TableRewrite) isStatement()          {}
func (AttachPartition) isStatement()       {}
func (UnclassifiedAlter) isStatement()     {}
func (RenameFunction) isStatement()        {}
func (AlterFunction) isStatement()         {}
func (AlterDomain) isStatement()           {}
func (RenameSchema) isStatement()          {}
func (DynamicSQL) isStatement()            {}
func (PlaceholderConstraint) isStatement() {}
func (CreateFunction) isStatement()        {}

// FollowedStatement is a statement of a called function's body, with the function it came from and
// whether an execute's format template gave it.
type FollowedStatement struct {
	Function  RelationName
	Statement Statement
	Template  bool
}

// TableKind is the kind of a TableStatement.
type TableKind int

const (
	TableCreateTrigger TableKind = iota + 1
	TableDropTrigger
	TableComment
	TableGrant
	TableRevoke
	TablePolicy
	TableLock
	TableAnalyze
	TableRename // a constraint's or a trigger's
	TableAlterIndexSet
	TableSafeAlter
)

// ConstraintKind is the kind of the index an AddIndexConstraint builds.
type ConstraintKind int

const (
	ConstraintUnique ConstraintKind = iota + 1
	ConstraintPrimaryKey
	ConstraintExclusion
)

// RewriteKind is the kind of a TableRewrite.
type RewriteKind int

const (
	RewriteSetExpression RewriteKind = iota + 1
	RewriteSetLogged                 // SET LOGGED or SET UNLOGGED
	RewriteSetAccessMethod
)

// DropKind is the type of the objects a drop of a NoTable drops.
type DropKind int

const (
	DropTable DropKind = iota + 1
	DropView
	DropMaterializedView
	DropForeignTable
	DropSequence
	DropType
	DropFunction
	DropProcedure
	DropRoutine
	DropAggregate
	DropSchema
	DropExtension
	DropOther // an object whose name the reader does not keep (a rule, a cast, an operator, …): Dropped is empty
)

// AddedColumn is the column an AddColumn adds.
type AddedColumn struct {
	Name                string
	Type                string   // the decoded base type name: int and integer read int4, bigint int8, boolean bool; a serial type (IsSerialType) and a domain's name as written
	TypeSchema          string   // the written schema, or pg_catalog for a keyword type; empty where unqualified
	TypeArrayDimensions int      // the number of array bounds, zero for a scalar; a nullable array with no default rewrites nothing, whatever its element
	TypeModifiers       []string // the type modifiers as SQL expressions, separate from its decoded name
	Catalog             bool     // the type is pg_catalog's whatever the search_path: a keyword type or one written pg_catalog-qualified
	Unique              bool
	PrimaryKey          bool
	StoredGenerated     bool           // generated always as (…) stored, which PostgreSQL computes into each row, rewriting the table; a virtual one (virtual, or neither word, PostgreSQL 18's default) is computed when a row is read and rewrites nothing
	Identity            bool           // generated always | by default as identity
	DefaultCalls        []RelationName // each function the default calls, named as written (Name as PostgreSQL reads it, a word downcased and a quoted name as written; Schema as written, "" for none or public), in the order written
}

// IsSerialType says whether name, an AddedColumn.Type, is a serial type: serial, bigserial,
// smallserial, serial2, serial4 or serial8, which PostgreSQL makes an integer column whose default
// takes the next value of a sequence it creates, so each row gets its own value and the table is
// rewritten.
func IsSerialType(name string) bool {
	switch name {
	case "serial", "bigserial", "smallserial", "serial2", "serial4", "serial8":
		return true
	}
	return false
}

func (k TableKind) String() string {
	switch k {
	case TableCreateTrigger:
		return "create trigger"
	case TableDropTrigger:
		return "drop trigger"
	case TableComment:
		return "comment"
	case TableGrant:
		return "grant"
	case TableRevoke:
		return "revoke"
	case TablePolicy:
		return "policy"
	case TableLock:
		return "lock"
	case TableAnalyze:
		return "analyze"
	case TableRename:
		return "rename"
	case TableAlterIndexSet:
		return "alter index set"
	case TableSafeAlter:
		return "alter table subcommand that builds nothing"
	}
	return "TableKind(" + strconv.Itoa(int(k)) + ")"
}

func (k ConstraintKind) String() string {
	switch k {
	case ConstraintUnique:
		return "unique"
	case ConstraintPrimaryKey:
		return "primary key"
	case ConstraintExclusion:
		return "exclusion"
	}
	return "ConstraintKind(" + strconv.Itoa(int(k)) + ")"
}

func (k RewriteKind) String() string {
	switch k {
	case RewriteSetExpression:
		return "set expression"
	case RewriteSetLogged:
		return "set logged"
	case RewriteSetAccessMethod:
		return "set access method"
	}
	return "RewriteKind(" + strconv.Itoa(int(k)) + ")"
}

// dropKinds are the drop object words whose objects a NoTable names, with their kind.
var dropKinds = map[string]DropKind{
	"table": DropTable, "view": DropView, "materialized view": DropMaterializedView, "foreign table": DropForeignTable,
	"sequence": DropSequence, "type": DropType, "function": DropFunction, "procedure": DropProcedure,
	"routine": DropRoutine, "aggregate": DropAggregate, "schema": DropSchema, "extension": DropExtension,
}

func (k DropKind) String() string {
	for words, kind := range dropKinds {
		if kind == k {
			return words
		}
	}
	if k == DropOther {
		return "other"
	}
	return "DropKind(" + strconv.Itoa(int(k)) + ")"
}

// StatementKinds gives the zero value of each statement type, for the guard's inventory test.
func StatementKinds() []Statement {
	return []Statement{
		DML{}, TableStatement{}, NoTable{}, RenameColumn{}, RenameType{}, DropConstraint{}, Truncate{},
		CreateType{}, AlterTypeAttribute{}, AlterIndexOther{}, Unclassified{}, CreateTable{}, RenameRelation{},
		IndexBuildStatement{}, IndexDropStatement{}, ReindexTable{}, ReindexIndex{}, ClusterTable{},
		AddIndexConstraint{}, AddColumn{}, AlterColumnType{}, TableRewrite{}, AttachPartition{},
		UnclassifiedAlter{}, RenameFunction{}, AlterFunction{}, AlterDomain{}, RenameSchema{}, DynamicSQL{},
		PlaceholderConstraint{}, CreateFunction{},
	}
}

// dataStatement says whether st is a statement a body may run at any size: a row write or a read
// (DML, a call and a perform among them), a truncate, a lock of tables, which changes no fact
// either check reads, and a role's statement (create role, an alter role that changes no guarded
// setting, a grant or revoke of a role), which names no relation. PL/pgSQL's control, assignments
// and messages (if, case, loop, return, raise, exit, continue, null, get diagnostics) give the
// reader no statement.
func dataStatement(st Statement) bool {
	switch s := st.(type) {
	case DML, Truncate:
		return true
	case TableStatement:
		return s.Kind == TableLock
	case NoTable:
		return s.role && s.refusal.why == ""
	}
	return false
}

// noBuildSubcommands is the closed list of ALTER TABLE subcommands the reader reads as
// TableSafeAlter, and rename constraint, which it reads as TableRename: each builds no index and
// rewrites no table. The reader names each subcommand it reads by one of these forms, and a form
// not on the list is an UnclassifiedAlter.
var noBuildSubcommands = []string{
	"drop column",
	"alter column set default", "alter column drop default",
	"alter column set not null", "alter column drop not null",
	"add check", "add foreign key",
	"validate constraint", "rename constraint",
	"alter column set statistics", "alter column set storage", "alter column set compression",
	"set (...)", "reset (...)",
	"enable trigger", "enable always trigger", "enable replica trigger", "disable trigger",
	"enable rule", "enable always rule", "enable replica rule", "disable rule",
	"enable row level security", "disable row level security",
	"force row level security", "no force row level security",
	"owner to", "replica identity", "detach partition",
	"alter column add generated as identity", "alter column set generated", "alter column restart",
	"alter column drop identity", "alter column drop expression",
	"add unique using index", "add primary key using index",
}

// NoBuildAlterSubcommands names the closed list of ALTER TABLE subcommands the reader reads as
// TableSafeAlter or TableRename, for the store's test to iterate over.
func NoBuildAlterSubcommands() []string { return slices.Clone(noBuildSubcommands) }

// ReadStatements reads sql, a migration's text, as the statements it runs, in order, each as a
// kind (Statement). It splits the text as Statements does, but keeps a begin atomic … end body
// whole, and reads an alter table as one statement for each subcommand. It also reads, as
// statements of the same migration, the body of each do block and of each function or procedure of
// language plpgsql or sql the text defines, written as a string literal (an E'…' holding a
// backslash and a U&'…' give DynamicSQL, since the reader does not decode their escapes, and so
// does a body or an execute string a plain string of which holds a backslash right before a
// quote, backslashBeforeQuote), and the SQL of each execute in such a body that it can read: a
// string literal, or format's literal template of the one shape formatTemplate reads, whose %I and
// %L placeholders read as names it does not know (RelationName's Placeholder), and whose %s reads
// as the number 0 where its argument is one name that the innermost enclosing block or for loop
// declaring it declares in its declare section as smallint, integer, int or bigint, sqlstate and
// sqlerrm never. A placeholder of a statement of a judged kind (any kind but DML,
// TableStatement, Truncate, NoTable and CreateType) anywhere but its own table's name or a
// build's, a reindex's or a drop's index name makes that statement DynamicSQL, and so does any
// other execute: the reader fails closed on a place it does not know. An alter table's add
// constraint n whose whole constraint a %I or %L stands for reads as PlaceholderConstraint, and so
// does a template whose one statement is such a subcommand with a %s there, whatever the %s's
// argument, so the refusal names the statement. A name written U&"…" reads as the name
// PostgreSQL's parser decodes (significantTokens). It runs on this package's own scanner, not
// libpg_query; TestReadStatementsReadsEachMigrationAsLibpgQueryDoes holds it to libpg_query's
// reading. A text the lexer refuses, a U&"…" name PostgreSQL's parser refuses, and a PL/pgSQL
// body whose structure it cannot follow, is an error.
func ReadStatements(sql string) ([]Statement, error) {
	statements, _, err := ReadStatementsAndCalls(sql)
	return statements, err
}

// ReadStatementsAndCalls is ReadStatements of sql and each name sql calls as a function, from one
// reading of it. The names are those at any depth (do bodies and function bodies included): each
// qualified identifier followed by "(" (whitespace or a comment may come between), leaving out the
// name a create [or replace] function|procedure header defines and the name of each function,
// procedure or routine a drop, alter, comment on, grant, revoke or security label … on
// function|procedure|routine names, and of an alter extension … add|drop function, outside a
// string or a comment, and leaving out each unquoted word PostgreSQL reserves that does not follow
// "." (pg_get_keywords() catcode R on 18.7: `when (`, `or (`, `and (`, `in (`, `any (`, which a
// stored body's deparse writes and its source may not). They may name more than PostgreSQL calls
// (a column list's table, a type's modifier, a default a signature declares), never fewer; the
// guard and the store's tests follow only the names an earlier migration defines with CREATE
// FUNCTION or CREATE PROCEDURE. The SQL of an EXECUTE that the reader reads (a string literal, or
// format's literal template) is read for its calls too. A placeholder the reader reads as a
// relation (after on, only, exists, into, table, references or update, alone or qualified as
// %I.%I) is no call; after from or join a name followed by "(" is a function call, placeholder or
// not.
func ReadStatementsAndCalls(sql string) ([]Statement, []RelationName, error) {
	var r statementReader
	if err := r.readSQL(sql); err != nil {
		return nil, nil, err
	}
	return r.statements, r.calls, nil
}

// ReadFunctionBody reads a CreateFunction's body: a plpgsql body as the reader reads a do body, a
// sql body (begin atomic included) as SQL; a body of another language, and one a plain string of
// which holds a backslash right before a quote (backslashBeforeQuote), gives DynamicSQL, as a do
// block of either does. It returns the body's statements and the names it calls.
func ReadFunctionBody(f CreateFunction) ([]Statement, []RelationName, error) {
	r, err := readFunctionBody(f)
	if err != nil {
		return nil, nil, err
	}
	return r.statements, r.calls, nil
}

// readFunctionBody is ReadFunctionBody's reader, which keeps which statements a format template
// gave.
func readFunctionBody(f CreateFunction) (statementReader, error) {
	var r statementReader
	err := r.body(true, -1, func() error {
		switch {
		case f.Language != "plpgsql" && f.Language != "sql":
			r.statements = append(r.statements, DynamicSQL{why: dynamicLanguage})
		case backslashBeforeQuote(f.Body):
			r.statements = append(r.statements, DynamicSQL{why: dynamicBackslash})
		case f.Language == "plpgsql":
			return r.readPlpgsql(f.Body)
		default:
			return r.readSQL(f.Body)
		}
		return nil
	})
	return r, err
}

// FollowCalls reads the body of each function of calls that define finds, every overload of the
// name, and of each function those bodies call, each once (a cycle ends), and returns their
// statements in call order, each with its function and whether a format template gave it. define
// is asked with the name as the reader keeps it (public written as empty): an unqualified call
// matches a definition of that name in any schema, and an unqualified definition matches a call
// of that name qualified by any schema, since search_path decides either; a qualified call matches
// a qualified definition only of its schema; it gives every overload it holds (the last definition
// of each CreateFunction.Overload), and none for a name no earlier migration defines, which is not
// read. A call whose name is a placeholder is returned as an error, which every caller (the guard
// and store's later-migrations rule) refuses.
func FollowCalls(calls []RelationName, define func(RelationName) []CreateFunction) ([]FollowedStatement, error) {
	return new(FunctionBodies).FollowCalls(calls, define)
}

// FunctionBodies keeps ReadFunctionBody's reading of each body it has read, for a caller that
// follows the calls of many texts calling the same functions, as the guard follows each piece of a
// run: a body's reading is its language's and its text's alone. The zero value is empty; it is not
// safe for concurrent use.
type FunctionBodies struct{ readings map[functionBody]bodyReading }

type functionBody struct{ language, body string }

type bodyReading struct {
	statements []Statement
	templated  []bool // whether a format template gave statements[i]
	calls      []RelationName
	err        error
}

// read is ReadFunctionBody(f), read once for each language and body, with whether a format
// template gave each statement.
func (b *FunctionBodies) read(f CreateFunction) bodyReading {
	key := functionBody{f.Language, f.Body}
	if r, ok := b.readings[key]; ok {
		return r
	}
	r, err := readFunctionBody(f)
	reading := bodyReading{err: err}
	if err == nil {
		reading.statements, reading.calls = r.statements, r.calls
		for i := range r.statements {
			reading.templated = append(reading.templated, r.templated(i))
		}
	}
	if b.readings == nil {
		b.readings = map[functionBody]bodyReading{}
	}
	b.readings[key] = reading
	return reading
}

// FollowCalls is the package's FollowCalls, reading each body through b.
func (b *FunctionBodies) FollowCalls(calls []RelationName, define func(RelationName) []CreateFunction) ([]FollowedStatement, error) {
	var followed []FollowedStatement
	read := map[Overload]bool{}
	var follow func([]RelationName) error
	follow = func(calls []RelationName) error {
		for _, call := range calls {
			if call.Placeholder != "" {
				return fmt.Errorf("a call of a function an execute template names with %s, whose body no check can read", call.Placeholder)
			}
			for _, f := range define(call) {
				identity := f.Overload()
				if read[identity] {
					continue
				}
				read[identity] = true
				reading := b.read(f)
				if reading.err != nil {
					return fmt.Errorf("read the body of %s(%s): %w", f.Name.String(), f.Args, reading.err)
				}
				for i, st := range reading.statements {
					followed = append(followed, FollowedStatement{Function: f.Name, Statement: st, Template: reading.templated[i]})
				}
				if err := follow(reading.calls); err != nil {
					return err
				}
			}
		}
		return nil
	}
	if err := follow(calls); err != nil {
		return nil, err
	}
	return followed, nil
}

// String is n as written: its placeholder, or its schema and name, with public left out.
func (n RelationName) String() string {
	switch {
	case n.Placeholder != "":
		return n.Placeholder
	case n.Schema != "":
		return n.Schema + "." + n.Name
	}
	return n.Name
}

// DefinedBelow is the define of the text callers (store's later-migrations rule): for a called
// name, what Overloads gives once it has read each statement of each migration of set below
// version, in version order. The guard's define reads the catalog and the run's pending text
// instead. A migration whose text the reader refuses defines nothing here: Postgres refuses that
// text too, so no database holds what it defines.
func DefinedBelow(set []Migration, version int) func(RelationName) []CreateFunction {
	ordered := slices.Clone(set)
	slices.SortStableFunc(ordered, func(a, b Migration) int { return a.Version - b.Version })
	var overloads Overloads
	for _, m := range ordered {
		if m.Version >= version {
			break
		}
		// A baseline defines only what the files it covers define, as they stood when it was cut,
		// so a later file of a lower version that defines a function again would read as the older.
		if m.Baseline != nil {
			continue
		}
		statements, err := ReadStatements(m.SQL)
		if err != nil {
			continue
		}
		for _, st := range statements {
			overloads.Read(st)
		}
	}
	return overloads.Define
}

// Overloads is every overload of the functions the statements it reads define, in the order each
// was first defined: the last definition of each CreateFunction.Overload, as CREATE OR REPLACE
// keeps it. PostgreSQL binds a parameter to the type its name denotes when the definition runs, so
// a definition read after a move of a type name its Args writes (MovedTypes), where that move
// follows the definition of the same name and Args it would replace, replaces nothing, and its
// Overload is its whole definition, so that nothing replaces it but a definition of its own text.
// The zero value holds none; it is not safe for concurrent use.
type Overloads struct {
	order    []Overload
	defined  map[Overload]definedAt
	moved    map[string]int
	movedAny int
	read     int
}

type definedAt struct {
	function CreateFunction
	at       int
}

// Read reads st, the statement after those o has read: a CreateFunction of a known name defines its
// overload, and a statement that moves a type name (MovedTypes) moves it for the definitions after
// it. Read the catalog's definitions before the statements of a run: PostgreSQL writes each under
// the names as they stand.
func (o *Overloads) Read(st Statement) {
	o.read++
	f, ok := st.(CreateFunction)
	if !ok {
		types, anyName := MovedTypes(st)
		if anyName {
			o.movedAny = o.read
		}
		for _, t := range types {
			if o.moved == nil {
				o.moved = map[string]int{}
			}
			o.moved[t] = o.read
		}
		return
	}
	if !f.Name.Known() {
		return
	}
	if earlier, ok := o.defined[f.Overload()]; ok && o.movedSince(f, earlier.at) {
		f.moved = true
	}
	key := f.Overload()
	if o.defined == nil {
		o.defined = map[Overload]definedAt{}
	}
	if _, ok := o.defined[key]; !ok {
		o.order = append(o.order, key)
	}
	o.defined[key] = definedAt{f, o.read}
}

func (o *Overloads) movedSince(f CreateFunction, at int) bool {
	if f.Args != "" && o.movedAny > at {
		return true
	}
	for _, t := range f.ArgTypes() {
		if o.moved[t] > at {
			return true
		}
	}
	return false
}

// Define is FollowCalls' define over what o has read: every overload of call's name, matched by
// name as FollowCalls says, in the order each was first defined.
func (o *Overloads) Define(call RelationName) []CreateFunction {
	var found []CreateFunction
	for _, key := range o.order {
		if f := o.defined[key].function; f.Name.Name == call.Name && (call.Schema == "" || f.Name.Schema == "" || f.Name.Schema == call.Schema) {
			found = append(found, f)
		}
	}
	return found
}

// MovedTypes is each type name, as CreateFunction.Args writes a type, that st may make denote
// another type, or none: the name before and the name after of a type, a domain, a table, a view
// or a materialized view st renames or moves to another schema, and the name of one it creates or
// drops, each with its array type's name; and whether st does so to a name a placeholder stands
// for, which may be any name. A name of public stands both bare and public-qualified, as Args
// writes a name no pg_catalog type bears and one such a type bears.
func MovedTypes(st Statement) (types []string, anyName bool) {
	var names []RelationName
	switch s := st.(type) {
	case RenameType:
		names = []RelationName{s.From, s.To}
	case RenameRelation:
		names = []RelationName{s.Relation, s.To}
	case CreateType:
		names = []RelationName{s.Type}
	case CreateTable:
		names = []RelationName{s.Table}
	case AlterDomain:
		names = []RelationName{s.Domain}
	case NoTable:
		names = []RelationName{s.Created}
		switch s.DropKind {
		case DropTable, DropView, DropMaterializedView, DropForeignTable, DropType:
			names = append(names, s.Dropped...)
		}
	}
	for _, n := range names {
		if n.Placeholder != "" {
			anyName = true
			continue
		}
		if n.Name == "" {
			continue
		}
		for _, name := range []string{n.Name, "_" + n.Name} {
			if n.Schema != "" {
				types = append(types, pgType{parts: []string{n.Schema, name}}.identity())
				continue
			}
			types = append(types, pgType{parts: []string{name}}.identity(), pgType{parts: []string{"public", name}}.identity())
		}
	}
	return types, anyName
}
