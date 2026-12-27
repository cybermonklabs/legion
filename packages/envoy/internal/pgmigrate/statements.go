package pgmigrate

import (
	"fmt"
	"slices"
	"strconv"
)

// RelationName is an object's name as a statement writes it, each literal part as PostgreSQL reads
// it. Placeholder marks a template name, while SchemaPlaceholder keeps an unknown qualifier apart
// from an unqualified name. Schema keeps an explicit literal qualifier, except public reads as
// empty so Same and a map key take public names alike with and without it.
type RelationName struct {
	Schema, Name      string
	Placeholder       string
	SchemaPlaceholder string
}

// Known says whether n names an object: no placeholder is set and Name is set. A partial template
// name can keep an explicit literal Schema or Name, but is not Known. An unnamed index has neither
// a Name nor a Placeholder and is not Known either, so Same never matches it.
func (n RelationName) Known() bool {
	return n.Placeholder == "" && n.SchemaPlaceholder == "" && n.Name != ""
}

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
	Writes    []RelationName
	Conflicts []Conflict
	refusal   anySize
}

// Conflict is an insert … on conflict: the insert's table as written, and its conflict target
// from the token after conflict up to the clause's unqualified do, "" where it names none.
// Target preserves the surviving SQL's literal tokens; its whitespace is not significant.
type Conflict struct {
	Table  RelationName
	Target string
}

// TableStatement is a statement that builds no index and rewrites none (the allow-list's
// TableStatement row): admitted whatever its tables, except a template's LOCK TABLE target with
// no literal public qualifier. A statement naming several tables gives one for each. References
// keeps foreign-key lock targets; CommentTarget is the canonical lowercase PostgreSQL object kind
// of a comment.
type TableStatement struct {
	Kind          TableKind
	Table         RelationName
	Column        string
	Detached      RelationName
	Index         RelationName
	DropsColumn   bool
	CommentScope  CommentScope
	CommentTarget string
	ChangesOwner  bool
	References    []RelationName
	partial       string
	refusal       anySize
}

// CommentScope identifies where a comment's target stores its description; zero means unread.
type CommentScope uint8

const (
	CommentUnknown CommentScope = iota
	CommentLocal
	CommentShared
)

// NoTable is a statement that names no existing table's storage (the allow-list's NoTable row).
// Created is the view a create view creates, whose row type bears its name. ChangesRole identifies
// statements that select or change a role or its authority, including role-setting set_config calls.
type NoTable struct {
	Head        string
	DropKind    DropKind
	Dropped     []RelationName
	Created     RelationName
	ChangesRole bool
	role        bool
	refusal     anySize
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

// Truncate is TRUNCATE of one table: admitted (new empty files, no index built over rows), except
// a template's target with no literal public qualifier. Only excludes descendants; Cascade can
// also empty tables the statement does not name.
type Truncate struct {
	Table         RelationName
	Only, Cascade bool
	refusal       anySize
}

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
// INTO. References keeps the foreign-key relations the creation may lock.
type CreateTable struct {
	Table       RelationName
	Partitioned bool
	IfNotExists bool
	Temporary   bool
	PartitionOf RelationName
	Inherits    []RelationName
	References  []RelationName
	partial     string
}

// RenameRelation is ALTER TABLE | INDEX | VIEW | MATERIALIZED VIEW | FOREIGN TABLE | SEQUENCE …
// RENAME TO (To: the relation's own schema, the new name), and the same … SET SCHEMA (To: the new
// schema, the same name). It builds nothing; whatever the spelling, PostgreSQL resolves what
// Relation names, a table or another relation, wherever a later statement is judged.
type RenameRelation struct{ Relation, To RelationName }

// IndexBuildStatement is CREATE [UNIQUE] INDEX.
type IndexBuildStatement struct {
	Table                    RelationName
	Index                    RelationName
	Unique, Concurrent, Only bool
	Definition               string
	Names                    []string
	partial                  string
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
	Name  string
}

// AddColumn is ALTER TABLE … ADD [COLUMN], including its foreign-key lock targets in References.
type AddColumn struct {
	Table      RelationName
	Column     AddedColumn
	References []RelationName
	partial    string
}

// AlterColumnType is ALTER [COLUMN] c [SET DATA] TYPE t [COLLATE x] [USING …].
type AlterColumnType struct {
	Table               RelationName
	Column              string
	Type                string
	TypeSchema          string
	TypeArrayDimensions int
	TypeModifiers       []string
	Collate             string
	Using               bool
	partial             string
}

// TableRewrite is a subcommand that rebuilds the table's indexes.
type TableRewrite struct {
	Table RelationName
	Kind  RewriteKind
}

// AttachPartition is ALTER TABLE … ATTACH PARTITION.
type AttachPartition struct {
	Table, Partition RelationName
	partial          string
}

// UnclassifiedAlter is an ALTER TABLE subcommand not known to build no index and rewrite no table.
type UnclassifiedAlter struct {
	Table    RelationName
	Words    string
	Inherits RelationName
}

// RenameFunction is ALTER FUNCTION | PROCEDURE | ROUTINE … RENAME TO, or SET SCHEMA followed by
// anything but a string constant (a schema's name, quoted or not, a missing name among them): a
// call by the new name would run a body no check reads.
type RenameFunction struct{ Function, To RelationName }

// AlterFunction is ALTER FUNCTION | PROCEDURE | ROUTINE … other than RENAME TO or SET SCHEMA name
// (a volatility change among them): a later default calling it is judged as if volatile. SET
// SCHEMA with a string constant is the routine's own search_path option, which the guard admits as
// it admits CREATE FUNCTION's; a value the reader does not decode (U&'…' or an E'…' with a
// backslash among them), and any option it cannot read whole, is refused as naming any setting.
type AlterFunction struct {
	Function RelationName
	refusal  anySize
}

// AlterDomain is CREATE, ALTER or DROP DOMAIN: a later added column of it, or of a domain over it,
// is judged as of a type the catalog cannot describe. An alter of the domain's constraints, default,
// not null or owner moves no name (MovesATypeName); a create, a drop and an alter of a subcommand the
// reader does not know move the domain's.
type AlterDomain struct {
	Domain      RelationName
	refusal     anySize
	movesNoName bool
}

// RenameSchema is ALTER SCHEMA … RENAME TO: a call qualified by the new name would run a body no
// check reads.
type RenameSchema struct{ Schema, To string }

// DynamicSQL is EXECUTE in a do body or a function body of SQL the reader does not read: any but a
// format template it reads (renderTemplate), and a do or function body it does not read.
type DynamicSQL struct {
	why string
}

// PlaceholderConstraint is ALTER TABLE … ADD CONSTRAINT n p in a format template, where p, a %s, %I
// or %L, stands for the whole constraint: it may build an index (unique, primary key, exclude) or
// none (check, foreign key), and no check can tell which.
type PlaceholderConstraint struct {
	Table       RelationName
	Name        string
	Placeholder string
}

// CreateFunction is CREATE [OR REPLACE] FUNCTION or PROCEDURE: read so that a later migration's
// call can be followed. Args is the type of each in, inout or variadic parameter as the grammar
// reads it (int as int4), comma-separated, with names, defaults and out columns left out: a type's
// schema where written, but pg_catalog, and public before a name a pg_catalog type bears; [] for an
// array; and each part of a name bare where it is a plain lower-case identifier, else double-quoted
// with each " doubled. A definition whose parameter copies a column's type (%type), or which
// Overloads read after a move of a type name that may change what its Args denote, has its whole
// definition as its Overload.
type CreateFunction struct {
	Name          RelationName
	Args          string
	Language      string
	Body          string
	parameters    string
	trigger       bool
	refusal       anySize
	copiesType    bool
	underscoreArg bool
	moved         bool
}

// Overload is the identity of a function's overload, under which a later definition replaces an
// earlier one, as CREATE OR REPLACE does. It is only compared.
type Overload struct{ definition CreateFunction }

// Overload is f's identity: its name and Args, or f's whole definition where a parameter copies a
// column's type, since two definitions of one such Args, around a change of the column's type, can
// define two overloads, and where Overloads read it after a move of a type name its Args writes
// (MovesATypeName), or of any type name where a type its Args writes has an own name that starts with
// an underscore. Such a definition then replaces, and is replaced by, only a definition of its own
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

// FollowedStatement is a statement of a called function's body, with its source function and
// template status. Retained marks a possible future trigger effect, not immediate execution.
type FollowedStatement struct {
	Function  RelationName
	Statement Statement
	Template  bool
	Retained  bool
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
	TableRename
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
	RewriteSetLogged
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
	DropOther
)

// AddedColumn is the column an AddColumn adds.
type AddedColumn struct {
	Name                string
	Type                string
	TypeSchema          string
	TypeArrayDimensions int
	TypeModifiers       []string
	Catalog             bool
	Unique              bool
	PrimaryKey          bool
	StoredGenerated     bool
	Identity            bool
	DefaultCalls        []RelationName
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

func dataStatement(st Statement) bool {
	switch s := st.(type) {
	case DML, Truncate:
		return true
	case TableStatement:
		return s.Kind == TableLock
	case NoTable:
		return (s.role || s.Head == "set_config" && s.ChangesRole) && s.refusal.why == ""
	}
	return false
}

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

var domainSubcommandsMovingNoName = [][]string{
	{"add"}, {"drop", "constraint"}, {"validate", "constraint"}, {"rename", "constraint"},
	{"set", "default"}, {"drop", "default"}, {"set", "not", "null"}, {"drop", "not", "null"},
	{"owner", "to"},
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
// string literal, or format's literal template of the one shape renderTemplate reads, whose %I and
// %L placeholders read as names it does not know (RelationName's Placeholder), and whose %s reads
// as a representative number where its argument is an integer variable or parameter declared
// with the type keyword smallint, integer, int or bigint, while retaining the placeholder's
// origin. Each placeholder must stand where the statement's grammar reads a name (%I), a value
// (%L, or a %s read as an integer), or a part whose own refusal the statement carries (a setting
// name, a conflict target); a placeholder no such part claims, such as one between a called name
// and its argument list, makes the statement DynamicSQL, and one where the grammar takes a
// keyword, such as alter role's optional in database and set or reset clause, gives DynamicSQL
// too. A judged statement (any kind but DML, TableStatement, Truncate, NoTable and CreateType)
// is also DynamicSQL when a placeholder stands outside its proved object-name and bound slots,
// unless a complete value production claims it as an integer %s. A partial or failed production
// withdraws its claims. An unsupported execute also gives DynamicSQL: the reader refuses a
// position it cannot prove. An alter table's add constraint n whose whole constraint a %I or %L
// stands for reads as PlaceholderConstraint, and so does a template whose one statement is such a
// subcommand with a %s there, whatever the %s's argument, so the refusal names the statement.
// A name written U&"…"
// reads as the name PostgreSQL's parser decodes (significantTokens); in a PL/pgSQL body, after
// the body's own words and INTO targets are read. It runs on this package's own scanner, not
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
// string or a comment, and leaving out a VALUES query head and each unquoted word PostgreSQL
// reserves that does not follow "." (pg_get_keywords() catcode R on 18.7: `when (`, `or (`,
// `and (`, `in (`, `any (`, which a stored body's deparse writes and its source may not). They
// also hold, unqualified, the last name of each dotted column reference, and each field selected
// from a value, that the reader reads as part of an expression: a query's output list,
// conditions, sort and group keys, assignments and RETURNING; a function's arguments; a DDL
// statement's default, check, generated, index, policy and trigger expressions; and a PL/pgSQL body's
// declaration values, assignments, conditions, RETURN values and PERFORM queries. PostgreSQL calls
// a function of that name on the row where no column bears it, so its qualifier names a row, not
// the function's schema. A relation's, a type's or another object's name, a PL/pgSQL declaration's
// type, a PL/pgSQL datum's field or INTO target, a whole row (.*) and a placeholder's last name are
// no such call. Where that grammar cannot read a query's clauses or a PL/pgSQL statement, each
// dotted name of the unread text, and each field it selects from a parenthesized or subscripted
// value or a $n parameter, is such a call, whatever the name is.
// They may name more than PostgreSQL calls (a type's modifier, a default a signature declares, a
// column a function's name also names, a relation named in unread text, a table before its column
// list where statement classification did not prove the table's name), never fewer; the guard and
// the store's tests follow only the names an earlier migration defines with CREATE FUNCTION or
// CREATE PROCEDURE. The SQL of an EXECUTE that the reader reads (a string literal, or format's
// literal template) is read for its calls too.
// A name followed by "(" is no call where statement classification proved it an object's name (a
// relation, index target, view, type, domain or CTE before its column or definition list), and a
// call everywhere else, a placeholder included. FROM and JOIN function calls and calls in a JOIN's
// ON expression remain calls, even when a placeholder names them.
func ReadStatementsAndCalls(sql string) ([]Statement, []RelationName, error) {
	var r statementReader
	if err := r.readSQL(sql); err != nil {
		return nil, nil, err
	}
	return r.statements, r.calls, nil
}

// ReadFunctionBody reads a CreateFunction's body with its parameter, routine qualifier and trigger context:
// a plpgsql body as the reader reads a do body, a sql body (begin atomic included) as SQL.
// A body of another language, or a plain string holding a backslash right before a quote
// (backslashBeforeQuote), gives DynamicSQL. It returns the body's statements and called names.
func ReadFunctionBody(f CreateFunction) ([]Statement, []RelationName, error) {
	r, err := readFunctionBody(f)
	if err != nil {
		return nil, nil, err
	}
	return r.statements, r.calls, nil
}

func readFunctionBody(f CreateFunction) (statementReader, error) {
	var r statementReader
	err := r.body(true, -1, func() error { return r.routineBody(f) })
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
// run: a PL/pgSQL reading also depends on its parameters, qualifying routine name and trigger context.
// The zero value is empty; it is not safe for concurrent use.
type FunctionBodies struct{ readings map[functionBody]bodyReading }

type functionBody struct {
	language, body string
	context        routineContext
}

type bodyReading struct {
	statements    []Statement
	templated     []bool
	dormant       []bool
	calls         []RelationName
	executedCalls []RelationName
	retainedCalls []RelationName
	err           error
}

func (b *FunctionBodies) read(f CreateFunction) bodyReading {
	key := functionBody{language: f.Language, body: f.Body, context: f.routineContext()}
	if r, ok := b.readings[key]; ok {
		return r
	}
	r, err := readFunctionBody(f)
	reading := bodyReading{err: err}
	if err == nil {
		reading.statements, reading.calls, reading.executedCalls = r.statements, r.calls, r.executedCalls
		reading.retainedCalls = r.retainedCalls
		for i := range r.statements {
			reading.templated = append(reading.templated, r.templated(i))
			reading.dormant = append(reading.dormant, within(r.dormant, i))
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
	followed, _, err := b.follow(calls, define, followAll)
	return followed, err
}

// FollowExecutedCalls follows calls through b without entering dormant declarations. Each reached
// body's possible definitions and type-name moves form one unordered ReadPossible unit. A trigger
// registration's future effects are included with Retained set; its definitions cannot affect
// immediate calls.
func (b *FunctionBodies) FollowExecutedCalls(calls []RelationName, define func(RelationName) []CreateFunction) ([]FollowedStatement, error) {
	followed, _, err := b.follow(calls, define, followExecuted)
	return followed, err
}

// FollowRetainedCalls follows the possible future effects of registered trigger functions,
// applying the same unordered execution-unit contract as FollowExecutedCalls.
func (b *FunctionBodies) FollowRetainedCalls(calls []RelationName, define func(RelationName) []CreateFunction) ([]FollowedStatement, error) {
	followed, _, err := b.follow(calls, define, followRetained)
	return followed, err
}

// FollowedRetainedCalls returns the trigger roots registered by executable bodies reached from
// calls, including registrations reached through those triggers' possible future calls.
func (b *FunctionBodies) FollowedRetainedCalls(calls []RelationName, define func(RelationName) []CreateFunction) ([]RelationName, error) {
	_, retained, err := b.follow(calls, define, followExecuted)
	return retained, err
}

type followMode uint8

const (
	followAll followMode = iota
	followExecuted
	followRetained
)

func (b *FunctionBodies) follow(calls []RelationName, define func(RelationName) []CreateFunction, mode followMode) ([]FollowedStatement, []RelationName, error) {
	var followed []FollowedStatement
	var retainedRoots []RelationName
	type visit struct {
		function CreateFunction
		mode     followMode
	}
	type callVisit struct {
		name RelationName
		mode followMode
	}
	read := map[visit]bool{}
	seenCalls := map[callVisit]bool{}
	var allCalls []callVisit
	var local, retained FunctionDefinitions
	resolve := func(call RelationName, current followMode) []CreateFunction {
		found := local.define(call, define(call))
		if current == followRetained {
			found = retained.define(call, found)
		}
		return found
	}
	var follow func([]RelationName, followMode) error
	follow = func(calls []RelationName, current followMode) error {
		for _, call := range calls {
			if call.Placeholder != "" {
				return fmt.Errorf("a call of a function an execute template names with %s, whose body no check can read", call.Placeholder)
			}
			key := callVisit{name: call, mode: current}
			if !seenCalls[key] {
				seenCalls[key] = true
				allCalls = append(allCalls, key)
			}
			for _, f := range resolve(call, current) {
				identity := visit{function: f, mode: current}
				if read[identity] {
					continue
				}
				read[identity] = true
				reading := b.read(f)
				if reading.err != nil {
					return fmt.Errorf("read the body of %s(%s): %w", f.Name.String(), f.Args, reading.err)
				}
				if mode != followAll {
					candidates := func(yield func(Statement) bool) {
						for i, st := range reading.statements {
							if !reading.dormant[i] && !yield(st) {
								return
							}
						}
					}
					if current == followRetained {
						retained.readPossible(candidates, 0)
					} else {
						local.readPossible(candidates, 0)
					}
				}
				for i, st := range reading.statements {
					if !reading.dormant[i] && mode == followAll {
						local.Read(st)
					}
					if current != followAll && reading.dormant[i] {
						continue
					}
					followed = append(followed, FollowedStatement{Function: f.Name, Statement: st, Template: reading.templated[i], Retained: current == followRetained})
				}
				nextCalls := reading.calls
				if current != followAll {
					nextCalls = reading.executedCalls
				}
				if err := follow(nextCalls, current); err != nil {
					return err
				}
				if current != followAll {
					for _, root := range reading.retainedCalls {
						if !slices.Contains(retainedRoots, root) {
							retainedRoots = append(retainedRoots, root)
						}
					}
					if err := follow(reading.retainedCalls, followRetained); err != nil {
						return err
					}
				}
			}
		}
		return nil
	}
	if err := follow(calls, mode); err != nil {
		return nil, nil, err
	}
	if mode != followAll && len(local.possible)+len(retained.possible) != 0 {
		for {
			before := len(local.possible) + len(retained.possible)
			for i := range allCalls {
				call := allCalls[i]
				if err := follow([]RelationName{call.name}, call.mode); err != nil {
					return nil, nil, err
				}
			}
			if len(local.possible)+len(retained.possible) == before {
				break
			}
		}
	}
	return followed, retainedRoots, nil
}

// String is n's schema and name or placeholder, with public left out.
func (n RelationName) String() string {
	switch {
	case n.SchemaPlaceholder != "":
		name := n.Name
		if name == "" {
			name = n.Placeholder
		}
		return n.SchemaPlaceholder + "." + name
	case n.Placeholder != "":
		if n.Schema != "" {
			return n.Schema + "." + n.Placeholder
		}
		return n.Placeholder
	case n.Schema != "":
		return n.Schema + "." + n.Name
	}
	return n.Name
}

// DefinedBelow is the define of offline text callers, including store's ReleaseOrderRefusals: for
// a called name, what Overloads gives once it has read each statement of each migration of set below
// version, in version order. Database-backed checks read catalog definitions instead. A migration
// whose text the reader refuses defines nothing here: Postgres refuses that text too, so no
// database holds what it defines.
func DefinedBelow(set []Migration, version int) func(RelationName) []CreateFunction {
	ordered := slices.Clone(set)
	slices.SortStableFunc(ordered, func(a, b Migration) int { return a.Version - b.Version })
	var overloads Overloads
	for _, m := range ordered {
		if m.Version >= version {
			break
		}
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
// a definition read after a move of a type name its Args writes (MovesATypeName), where that move
// follows the definition of the same name and Args it would replace, replaces nothing, and its
// Overload is its whole definition, so that nothing replaces it but a definition of its own text.
// PostgreSQL gives a type's array a free name, _t_1 where _t is taken, which a move of t moves
// though no name of the move names it, so a type Args writes whose own name starts with an
// underscore counts as moved by a move of any type name. The zero value holds none; it is not safe
// for concurrent use.
type Overloads struct {
	order     map[string][]Overload
	defined   map[Overload]definedAt
	moved     map[string]int
	movedType int
	movedAny  int
	read      int
}

type definedAt struct {
	function CreateFunction
	at       int
}

// Read reads st, the statement after those o has read: a CreateFunction of a known name defines its
// overload, and a statement that moves a type name (MovesATypeName) moves it for the definitions after
// it. Read the catalog's definitions before the statements of a run: PostgreSQL writes each under
// the names as they stand.
func (o *Overloads) Read(st Statement) {
	o.read++
	f, ok := st.(CreateFunction)
	if !ok {
		types, anyName := movedTypes(st)
		if anyName {
			o.movedAny = o.read
		}
		if len(types) > 0 {
			o.movedType = o.read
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
	if earlier, ok := o.defined[f.Overload()]; ok && !o.replaces(f, earlier) {
		f.moved = true
	}
	key := f.Overload()
	if o.defined == nil {
		o.defined = map[Overload]definedAt{}
		o.order = map[string][]Overload{}
	}
	if _, ok := o.defined[key]; !ok {
		o.order[f.Name.Name] = append(o.order[f.Name.Name], key)
	}
	o.defined[key] = definedAt{f, o.read}
}

func (o *Overloads) movedSince(f CreateFunction, at int) bool {
	if f.Args != "" && o.movedAny > at || f.underscoreArg && o.movedType > at {
		return true
	}
	for _, t := range f.argTypes() {
		if o.moved[t] > at {
			return true
		}
	}
	return false
}

// Define is FollowCalls' define over what o has read: every overload of call's name, matched by
// name as FollowCalls says, in the order each was first defined.
func (o *Overloads) Define(call RelationName) []CreateFunction {
	return o.define(call, nil)
}

// MovesATypeName reports whether st may make a type name, as CreateFunction.Args writes a type,
// denote another type: whether it renames or moves to another schema a type, a domain, a table, a
// view or a materialized view, creates or drops one, or alters a domain by a subcommand that may
// move it (AlterDomain), and so moves that name and the name PostgreSQL first tries for its array
// type, or does so to a name a placeholder stands for, which may be any name.
func MovesATypeName(st Statement) bool {
	types, anyName := movedTypes(st)
	return len(types) > 0 || anyName
}

func movedTypes(st Statement) (types []string, anyName bool) {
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
		if !s.movesNoName {
			names = []RelationName{s.Domain}
		}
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
