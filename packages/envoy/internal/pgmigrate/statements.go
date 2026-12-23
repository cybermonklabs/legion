package pgmigrate

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"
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

// Statement is one statement the guard or the edit check reads: every statement reads as a kind; a
// head the reader does not know reads as Unclassified, which the guard refuses at any size and the
// set's classification test refuses.
type Statement interface{ isStatement() }

// DML is an INSERT, UPDATE, DELETE, MERGE, SELECT (but a top-level SELECT … INTO, a CreateTable),
// VALUES or TABLE (a WITH of them included), a body's PERFORM, SELECT … INTO, FOR … IN, RETURN
// QUERY or OPEN … FOR static query, and a CALL (its procedure among CalledNames): it builds no
// index. Writes is each relation it inserts into, updates, deletes from or merges into, a
// data-modifying WITH's included. Reads, where it writes, is each relation its query reads, by
// which CheckAdded tells a table the change fills from a table of its base: every relation the
// statement names but its own insert's or delete's target, an update's and a merge's target among
// them, a WITH's name never but its query's relations always. Each is listed once, in the order
// written.
type DML struct {
	Writes []RelationName
	Reads  []RelationName
	// partial is why the reader may have missed a relation the statement reads (ReadInPart).
	partial string
	// refusal is a rule of AnySizeRefusal the statement's text meets: an execute template's on
	// conflict table, target or constraint is a placeholder.
	refusal string
}

// TableStatement is a statement that builds no index and rewrites none (the allow-list's
// TableStatement row): admitted whatever its tables. A statement naming several tables gives one
// for each.
type TableStatement struct {
	Kind        TableKind
	Table       RelationName // the table it acts on, for Touches alone
	Column      string       // the column a column subcommand changes (drop column, set default, …), for Touches and bodyMove
	Constraint  string       // the constraint a constraint subcommand adds, validates or renames, for Touches alone
	RenamedTo   string       // the name a rename constraint gives the constraint, and so its index
	Detached    RelationName // the partition a detach partition subcommand takes out of Table's tree
	DropsColumn bool         // a drop column of Column
	// partial is why the reader read an alter table subcommand only in part (ReadInPart).
	partial string
}

// NoTable is a statement that names no existing table's storage (the allow-list's NoTable row).
type NoTable struct {
	Head     string         // its first words, lower case
	DropKind DropKind       // for a drop, the type of the objects it drops; zero for any other statement
	Dropped  []RelationName // for a drop of a DropKind that names its objects, the objects it drops
	// role says it is a role's statement, which names no relation: a create role, user or group,
	// an alter of one, or a grant or revoke of one.
	role bool
	// refusal is a rule of AnySizeRefusal its text meets: a change of a guarded setting
	// (settingRefusal), a view, materialized view or sequence outside public or temporary, a
	// schema it creates, or an operator, an operator class or family, a cast, an aggregate or a
	// type that names a function (functionObjectRefusal).
	refusal string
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
// nothing); read for Touches, so an attach after it is refused.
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
// AlterIndexOther); the guard resolves its table from pg_index or an earlier build of the run,
// else cannot.
type AlterIndexOther struct{ Index RelationName }

// Unclassified is a statement whose head the reader does not know.
type Unclassified struct{ Head string }

// CreateTable is CREATE [UNLOGGED | TEMPORARY] TABLE, CREATE TABLE … AS and a top-level SELECT …
// INTO, whose Reads are the relations its query reads, as DML.Reads says; a WITH NO DATA writes
// no row and reads nothing.
type CreateTable struct {
	Table       RelationName
	Partitioned bool // PARTITION BY
	IfNotExists bool // IF NOT EXISTS: where the name already names a table, the guard's and CheckAdded's maps leave that table as it is (not created in the run)
	Temporary   bool // TEMP or TEMPORARY, or a name written in pg_temp: the session's table, beside any other of its name
	Reads       []RelationName
	PartitionOf RelationName   // the parent a PARTITION OF names, which the new table becomes a partition of
	Inherits    []RelationName // the parents an INHERITS names, which the new table becomes a child of
	// partial is why the reader read the statement only in part (ReadInPart).
	partial string
}

// RenameRelation is ALTER TABLE | INDEX | VIEW | MATERIALIZED VIEW | FOREIGN TABLE | SEQUENCE …
// RENAME TO (To: the relation's own schema, the new name), and the same … SET SCHEMA (To: the new
// schema, the same name). It builds nothing; whatever the spelling, the guard and the edit check
// read what Relation names (pg_class.relkind, or their own map of the run's names): a table's
// rename moves the table, its size and its created mark to To; any other relation's moves no
// table.
type RenameRelation struct{ Relation, To RelationName }

// IndexBuildStatement is CREATE [UNIQUE] INDEX.
type IndexBuildStatement struct {
	Table                    RelationName
	Index                    RelationName // Name empty where unnamed; Placeholder set where an execute template leaves it
	Unique, Concurrent, Only bool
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
// CLUSTER <index> ON <table>; Table is the table in each.
type ClusterTable struct{ Table RelationName }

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
	Table   RelationName
	Column  string
	Type    string // the target type's last name as PostgreSQL's grammar reads it, with its modifier (varchar(20))
	Collate string // the COLLATE clause's name, empty where none
	Using   bool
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
	Words    string       // the subcommand's first three words, lower case, for an error and for bodyMove's no inherit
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
	refusal string
}

// AlterDomain is CREATE, ALTER or DROP DOMAIN: a later added column of it, or of a domain over it,
// is judged as of a type the catalog cannot describe.
type AlterDomain struct {
	Domain RelationName
	// refusal is the rule of AnySizeRefusal the calls of its check and default meet (domainRefusal).
	refusal string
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
	Args     string // the type of each in, inout or variadic parameter as the grammar reads it (int reads int4), with its schema where written and [] for an array, comma-separated, names, defaults and out columns left out: an overload's identity
	Language string // lower case: plpgsql and sql are read; another language is not
	Body     string
	// refusal is a rule of AnySizeRefusal its text meets: its own set option of
	// standard_conforming_strings.
	refusal string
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
	Name                                          string
	Type                                          string // the type's last name as PostgreSQL's grammar reads it: int and integer read int4, bigint int8, boolean bool; serial, bigserial, smallserial and their aliases serial2, serial4 and serial8, and a domain's name, as written, with [] kept for an array, which is its own type (a nullable array column with no default rewrites nothing, whatever its element)
	Catalog                                       bool   // the type is pg_catalog's whatever the search_path: a keyword type (int, varchar, timestamp, …) or one written pg_catalog-qualified; another name may name a type of any schema
	Unique, PrimaryKey, StoredGenerated, Identity bool
	DefaultCalls                                  []string // each function the default calls, lower case, unqualified, in the order written
}

// TouchKind is the kind of a Touch.
type TouchKind int

const (
	TouchRelation TouchKind = iota + 1
	TouchColumn
	TouchIndexes
	TouchConstraint
	TouchPartitions
	TouchType
	TouchFunction
)

// Touch is one thing a statement changes that a conditional entry may read.
type Touch struct {
	Kind     TouchKind
	Relation RelationName // the table (TouchRelation, TouchColumn, TouchIndexes, TouchConstraint, TouchPartitions), or the type or function
	Index    RelationName // for TouchIndexes given by an index's own name (a drop or a rename of it): the guard resolves its table from pg_index or the run's builds; one it cannot place matches every table
	Object   string       // the column (TouchColumn) or the constraint (TouchConstraint)
	Any      bool         // a placeholder stood for the name: matches every object of its kind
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

func (k TouchKind) String() string {
	switch k {
	case TouchRelation:
		return "relation"
	case TouchColumn:
		return "column"
	case TouchIndexes:
		return "indexes"
	case TouchConstraint:
		return "constraint"
	case TouchPartitions:
		return "partitions"
	case TouchType:
		return "type"
	case TouchFunction:
		return "function"
	}
	return "TouchKind(" + strconv.Itoa(int(k)) + ")"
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
		return s.role && s.refusal == ""
	}
	return false
}

// bodyForm is st's form as a body refusal names it: bodyRebuild's or bodyMove's where either names
// one, else the statement's kind and table.
func bodyForm(st Statement) string {
	if form := cmp.Or(bodyRebuild(st), bodyMove(st)); form != "" {
		return form
	}
	switch s := st.(type) {
	case AddColumn:
		return "add column " + s.Column.Name + " on " + qualifiedName(s.Table)
	case CreateTable:
		return "create table " + qualifiedName(s.Table)
	case TableStatement:
		return s.Kind.String() + " on " + qualifiedName(s.Table)
	case NoTable:
		return s.Head
	case Unclassified:
		return cmp.Or(s.Head, "a statement the reader does not know")
	}
	return strings.TrimPrefix(fmt.Sprintf("%T", st), "pgmigrate.")
}

// bodyMove is st's form where it takes a relation away from its name or its tree, or drops a
// column or a constraint, else "": a rename or a schema move, a drop (a schema's among them), a
// detach partition, a no inherit, a drop column and a drop constraint.
func bodyMove(st Statement) string {
	names := func(relations []RelationName) string {
		written := make([]string, len(relations))
		for i, relation := range relations {
			written[i] = qualifiedName(relation)
		}
		return strings.Join(written, ", ")
	}
	switch s := st.(type) {
	case RenameRelation:
		return "a rename or schema move of " + qualifiedName(s.Relation) + " to " + qualifiedName(s.To)
	case IndexDropStatement:
		return "drop index " + names(s.Indexes)
	case NoTable:
		switch s.DropKind {
		case DropTable, DropView, DropMaterializedView, DropForeignTable, DropSequence, DropSchema:
			return "drop " + s.DropKind.String() + " " + names(s.Dropped)
		}
	case TableStatement:
		switch {
		case s.Detached != (RelationName{}):
			return "detach partition " + qualifiedName(s.Detached) + " from " + qualifiedName(s.Table)
		case s.DropsColumn:
			return "drop column " + s.Column + " on " + qualifiedName(s.Table)
		}
	case DropConstraint:
		return "drop constraint " + s.Name + " on " + qualifiedName(s.Table)
	case UnclassifiedAlter:
		if strings.HasPrefix(s.Words, "no inherit ") {
			return "alter table " + qualifiedName(s.Table) + " " + s.Words
		}
	}
	return ""
}

// bodyRebuild is st's form where it builds an index, runs reindex or cluster, or changes a table or
// an index by a form the guard refuses on a large table, else "": an index build, a reindex, a
// cluster, an alter index other than of its storage parameters, a constraint a placeholder stands
// for, and each alter table subcommand the guard's allow-list does not admit outright, an added
// column only where it builds an index or its own text says it rewrites the table (columnRewrite).
func bodyRebuild(st Statement) string {
	switch s := st.(type) {
	case IndexBuildStatement:
		return buildForm(s)
	case ReindexTable:
		return "reindex table " + qualifiedName(s.Table)
	case ReindexIndex:
		return "reindex index " + qualifiedName(s.Index)
	case ClusterTable:
		return "cluster " + qualifiedName(s.Table)
	case AlterIndexOther:
		return "alter index " + qualifiedName(s.Index)
	case AddIndexConstraint:
		return "add " + s.Kind.String() + " constraint on " + qualifiedName(s.Table)
	case PlaceholderConstraint:
		return "add constraint " + s.Name + " " + s.Placeholder + " on " + qualifiedName(s.Table)
	case TableRewrite:
		return s.Kind.String() + " on " + qualifiedName(s.Table)
	case AlterColumnType:
		return "alter column " + s.Column + " type " + s.Type + " on " + qualifiedName(s.Table)
	case AttachPartition:
		return "attach partition " + qualifiedName(s.Partition)
	case UnclassifiedAlter:
		return "alter table " + qualifiedName(s.Table) + " " + s.Words
	case AddColumn:
		switch form := columnRewrite(s.Column); {
		case s.Column.Unique:
			return "add column " + s.Column.Name + " with an inline unique on " + qualifiedName(s.Table)
		case form != "":
			return "add column " + s.Column.Name + " " + form + " on " + qualifiedName(s.Table)
		}
	}
	return ""
}

// columnRewrite is why the text of an added column says it rewrites its table, or builds a
// primary key's index, else "": it is a primary key, stored generated, identity, of a serial type,
// or has a default calling a function other than now, statement_timestamp and
// transaction_timestamp. A domain type is no such form here: text cannot tell one from a base type.
func columnRewrite(column AddedColumn) string {
	switch {
	case column.PrimaryKey:
		return "a primary key"
	case column.StoredGenerated:
		return "stored generated"
	case column.Identity:
		return "an identity"
	case slices.Contains([]string{"serial", "serial4", "bigserial", "serial8", "smallserial", "serial2"}, column.Type):
		return "of the serial type " + column.Type
	}
	for _, call := range column.DefaultCalls {
		if !slices.Contains([]string{"now", "statement_timestamp", "transaction_timestamp"}, call) {
			return "with a default that calls " + call
		}
	}
	return ""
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

// Touches gives what a statement changes, typed so a rename of a table and a change to one of its
// parts never read alike: a CreateTable and a drop table give TouchRelation (a CreateTable with
// IfNotExists gives none: a table it really creates is new and small, so no conditional entry
// judges it, and over an existing table it changes nothing); a RenameRelation, whatever its
// spelling, gives TouchRelation of both names, which the guard re-types by what Relation names
// (its map of the run's names, else pg_class.relkind), as it moves tables: a table's stays
// TouchRelation of both names; an index's becomes TouchIndexes of that index's table
// (pg_index.indrelid, or the run's build of that name) under both names, so the new name is placed
// too; a view's, a materialized view's, a foreign table's or a sequence's gives none; one it cannot
// resolve also gives a TouchIndexes it cannot place. A RenameColumn gives TouchColumn of both
// names, a DropConstraint and a constraint subcommand TouchConstraint, a RenameType, AlterDomain,
// AlterTypeAttribute or drop type TouchType, whatever the spelling (a CreateType gives none: a type
// the run creates is new, and the rules that read the run's CreateTypes judge an added column or a
// type change of it); an AddColumn and a column subcommand (drop column, set default, …)
// TouchColumn of that column alone; an AttachPartition TouchPartitions of the parent; an
// IndexBuildStatement and an AlterColumnType TouchIndexes of the table (a type change also
// TouchColumn), and so do the kinds refused on a large table that rebuild its indexes
// (ReindexTable, ClusterTable, AddIndexConstraint, which also gives TouchConstraint where named,
// PlaceholderConstraint, TableRewrite, UnclassifiedAlter); an IndexDropStatement, a ReindexIndex
// and an AlterIndexOther TouchIndexes by the index; a CreateFunction, AlterFunction, drop function,
// procedure or routine, or RenameFunction TouchFunction; a placeholder name sets Any. DML,
// Truncate, triggers, policies, COMMENT, GRANT, REVOKE, LOCK, ANALYZE, the other NoTable
// statements (a role and default privileges among them), RenameSchema, Unclassified and DynamicSQL
// give none. The guard's conditional entries refuse where an earlier statement of the run touched
// what they read.
func Touches(st Statement) []Touch {
	var touches []Touch
	on := func(kind TouchKind, relation RelationName, object string) {
		touches = append(touches, Touch{Kind: kind, Relation: relation, Object: object, Any: relation.Placeholder != ""})
	}
	byIndex := func(index RelationName) {
		touches = append(touches, Touch{Kind: TouchIndexes, Index: index, Any: index.Placeholder != ""})
	}
	switch s := st.(type) {
	case CreateTable:
		if !s.IfNotExists {
			on(TouchRelation, s.Table, "")
		}
	case NoTable:
		kind := map[DropKind]TouchKind{
			DropTable: TouchRelation, DropType: TouchType,
			DropFunction: TouchFunction, DropProcedure: TouchFunction, DropRoutine: TouchFunction,
		}[s.DropKind]
		if kind != 0 {
			for _, dropped := range s.Dropped {
				on(kind, dropped, "")
			}
		}
	case RenameRelation:
		on(TouchRelation, s.Relation, "")
		on(TouchRelation, s.To, "")
	case RenameColumn:
		on(TouchColumn, s.Table, s.From)
		on(TouchColumn, s.Table, s.To)
	case DropConstraint:
		on(TouchConstraint, s.Table, s.Name)
	case TableStatement:
		if s.Kind != TableSafeAlter && s.Kind != TableRename {
			break
		}
		switch {
		case s.Constraint != "":
			on(TouchConstraint, s.Table, s.Constraint)
		case s.Column != "":
			on(TouchColumn, s.Table, s.Column)
		}
	case RenameType:
		on(TouchType, s.From, "")
		on(TouchType, s.To, "")
	case AlterDomain:
		on(TouchType, s.Domain, "")
	case AlterTypeAttribute:
		on(TouchType, s.Type, "")
	case AddColumn:
		on(TouchColumn, s.Table, s.Column.Name)
	case AlterColumnType:
		on(TouchIndexes, s.Table, "")
		on(TouchColumn, s.Table, s.Column)
	case AttachPartition:
		on(TouchPartitions, s.Table, "")
	case IndexBuildStatement:
		on(TouchIndexes, s.Table, "")
	case ReindexTable:
		on(TouchIndexes, s.Table, "")
	case ClusterTable:
		on(TouchIndexes, s.Table, "")
	case TableRewrite:
		on(TouchIndexes, s.Table, "")
	case UnclassifiedAlter:
		on(TouchIndexes, s.Table, "")
	case AddIndexConstraint:
		on(TouchIndexes, s.Table, "")
		if s.Name != "" {
			on(TouchConstraint, s.Table, s.Name)
		}
	case PlaceholderConstraint:
		on(TouchIndexes, s.Table, "")
	case IndexDropStatement:
		for _, index := range s.Indexes {
			byIndex(index)
		}
	case ReindexIndex:
		byIndex(s.Index)
	case AlterIndexOther:
		byIndex(s.Index)
	case CreateFunction:
		on(TouchFunction, s.Name, "")
	case AlterFunction:
		on(TouchFunction, s.Function, "")
	case RenameFunction:
		on(TouchFunction, s.Function, "")
		on(TouchFunction, s.To, "")
	}
	return touches
}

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
// argument, so the refusal names the statement. It runs on this package's own scanner, not
// libpg_query; TestReadStatementsReadsEachMigrationAsLibpgQueryDoes holds it to libpg_query's
// reading. A text the lexer refuses, and a PL/pgSQL body whose structure it cannot follow, is an
// error.
func ReadStatements(sql string) ([]Statement, error) {
	statements, _, err := ReadStatementsAndCalls(sql)
	return statements, err
}

// CalledNames is each name sql calls as a function, at any depth (do bodies and function bodies
// included): each qualified identifier followed by "(" (whitespace or a comment may come between),
// leaving out the name a create [or replace] function|procedure header defines and the name of
// each function, procedure or routine a drop, alter, comment on, grant, revoke or security label
// … on function|procedure|routine names, and of an alter extension … add|drop function, outside a
// string or a comment, and leaving out each unquoted word PostgreSQL reserves that does not follow
// "." (pg_get_keywords() catcode R on 18.7: `when (`, `or (`, `and (`, `in (`, `any (`, which a
// stored body's deparse writes and its source may not). It may name more than PostgreSQL calls (a
// column list's table, a type's modifier, a default a signature declares), never fewer; the guard
// and the edit check follow only the names an earlier migration defines with CREATE FUNCTION or
// CREATE PROCEDURE. The SQL of an EXECUTE that the reader reads (a string literal, or format's
// literal template) is read for its calls too. A placeholder the reader reads as a relation (after
// on, only, exists, into, table, references or update, alone or qualified as %I.%I) is no call;
// after from or join a name followed by "(" is a function call, placeholder or not.
func CalledNames(sql string) ([]RelationName, error) {
	_, calls, err := ReadStatementsAndCalls(sql)
	return calls, err
}

// ReadStatementsAndCalls is ReadStatements and CalledNames of sql from one reading of it, for a
// caller that needs both.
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
// of each Args), and none for a name no earlier migration defines, which is not read. A call whose
// name is a placeholder is returned as an error, which every caller (the guard, CheckAdded and
// store's later-migrations rule) refuses.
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
	read := map[CreateFunction]bool{}
	var follow func([]RelationName) error
	follow = func(calls []RelationName) error {
		for _, call := range calls {
			if call.Placeholder != "" {
				return fmt.Errorf("a call of a function an execute template names with %s, whose body no check can read", call.Placeholder)
			}
			for _, f := range define(call) {
				identity := CreateFunction{Name: f.Name, Args: f.Args}
				if read[identity] {
					continue
				}
				read[identity] = true
				reading := b.read(f)
				if reading.err != nil {
					return fmt.Errorf("read the body of %s(%s): %w", qualifiedName(f.Name), f.Args, reading.err)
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

func qualifiedName(n RelationName) string {
	switch {
	case n.Placeholder != "":
		return n.Placeholder
	case n.Schema != "":
		return n.Schema + "." + n.Name
	}
	return n.Name
}

// DefinedBelow is the define of the text callers (CheckAdded and store's later-migrations rule):
// for a called name, the last CreateFunction of each Args that a migration of set below version
// defines, matched by name as FollowCalls says. The guard's define reads the catalog and the run's
// pending text instead. A migration whose text the reader refuses defines nothing here: Postgres
// refuses that text too, so no database holds what it defines.
func DefinedBelow(set []Migration, version int) func(RelationName) []CreateFunction {
	ordered := slices.Clone(set)
	slices.SortStableFunc(ordered, func(a, b Migration) int { return a.Version - b.Version })
	type overload struct{ schema, name, args string }
	last := map[overload]CreateFunction{}
	var order []overload
	for _, m := range ordered {
		if m.Version >= version {
			break
		}
		statements, err := ReadStatements(m.SQL)
		if err != nil {
			continue
		}
		for _, st := range statements {
			f, ok := st.(CreateFunction)
			if !ok || !f.Name.Known() {
				continue
			}
			key := overload{f.Name.Schema, f.Name.Name, f.Args}
			if _, seen := last[key]; !seen {
				order = append(order, key)
			}
			last[key] = f
		}
	}
	return func(call RelationName) []CreateFunction {
		var found []CreateFunction
		for _, key := range order {
			if key.name == call.Name && (call.Schema == "" || key.schema == "" || key.schema == call.Schema) {
				found = append(found, last[key])
			}
		}
		return found
	}
}

// statementReader reads texts into statements and the names they call.
type statementReader struct {
	statements []Statement
	calls      []RelationName
	// template is set while the reader reads the SQL of a format template, whose placeholders it
	// wrote as quoted names (templatePlaceholder).
	template bool
	// templates holds the statements each execute's format template gave, nameTemplates those of
	// each template that holds a %I, valued those of each template whose format call's arguments are
	// each a variable or a literal (valueArguments), usings those of each template whose execute
	// has a using clause, bodies those each do body or body of a function or procedure the text
	// defines gave, functions those of a function's or procedure's body alone, and handled those of
	// each PL/pgSQL block with an exception clause.
	templates     []statementRange
	nameTemplates []statementRange
	valued        []statementRange
	usings        []statementRange
	bodies        []statementRange
	functions     []statementRange
	handled       []statementRange
	// at holds the Placed.At of each statement the reader has placed (settle), current the At of
	// the statement it reads now, and offset where the text it reads starts in the text it read
	// first, or -1 where no offset of that text maps there.
	at      []int
	current int
	offset  int
	// named holds, by statement, the functions it names in an expression (namedFunctions).
	named map[int][]string
}

// statementRange is the statements from up to to of a reader.
type statementRange struct{ from, to int }

// within says whether the reader's statement i is one of ranges'.
func within(ranges []statementRange, i int) bool {
	return slices.ContainsFunc(ranges, func(t statementRange) bool { return t.from <= i && i < t.to })
}

// body reads a body with read, keeping the statements it gives as a body's, and as a function's
// or procedure's where function is set; offset is where the body starts in the text the reader
// read first, or -1 (bodyOffset). A statement the body gives with no statement of its own, such as
// the DynamicSQL of a body the reader does not read, stands at no statement's place.
func (r *statementReader) body(function bool, offset int, read func() error) error {
	from := len(r.statements)
	r.settle(r.current)
	outer := r.offset
	r.offset = offset
	err := read()
	r.settle(-1)
	r.offset = outer
	held := statementRange{from: from, to: len(r.statements)}
	r.bodies = append(r.bodies, held)
	if function {
		r.functions = append(r.functions, held)
	}
	return err
}

// templated says whether a format template gave the reader's statement i.
func (r *statementReader) templated(i int) bool { return within(r.templates, i) }

// statementAt is the Placed.At of a statement whose first token starts at start in the text the
// reader reads: a template's statement runs at the statement of its execute.
func (r *statementReader) statementAt(start int) int {
	switch {
	case r.template:
		return r.current
	case r.offset < 0:
		return -1
	}
	return r.offset + start
}

// reading makes at the At of the statements the reader gives until the func it returns runs,
// which places them there; each statement it gave before keeps the At it was given under.
func (r *statementReader) reading(at int) (done func()) {
	r.settle(r.current)
	outer := r.current
	r.current = at
	return func() {
		r.settle(r.current)
		r.current = outer
	}
}

// settle places at each statement the reader has given and not placed.
func (r *statementReader) settle(at int) {
	for len(r.at) < len(r.statements) {
		r.at = append(r.at, at)
	}
}

// bodyOffset is where the PL/pgSQL body that token, a do's literal in sql, holds starts in the
// text the reader read first, or -1. Only a dollar quote holds its body as written: a '…' or E'…'
// literal's doubled quotes and escapes move each offset of its value, so the runner could not
// write a measure into it at a statement's place.
func (r *statementReader) bodyOffset(sql string, token sqlToken) int {
	if r.template || r.offset < 0 || token.kind != sqlDollarString {
		return -1
	}
	return r.offset + token.start + strings.IndexByte(sql[token.start+1:token.end], '$') + 2
}

// significantTokens is text's tokens but space and comments, as Postgres reads it with
// standard_conforming_strings on; a text the lexer refuses is an error.
func significantTokens(text string) ([]sqlToken, error) {
	read := readingOf(text, true)
	if read.failure >= 0 {
		return nil, fmt.Errorf("PostgreSQL's lexer refuses the text at byte %d, whose line begins %q", read.failure, firstLine(text[read.failure:]))
	}
	var tokens []sqlToken
	for _, token := range read.tokens {
		if token.kind != sqlSpace && token.kind != sqlComment {
			tokens = append(tokens, token)
		}
	}
	return tokens, nil
}

// TokenKind is the kind of a Token.
type TokenKind int

const (
	TokenWord             TokenKind = iota + 1 // a keyword or an unquoted identifier
	TokenQuotedIdentifier                      // "…"
	TokenLiteral                               // '…', E'…', B'…', X'…', N'…', $$…$$ or $tag$…$tag$
	TokenUnicodeEscape                         // U&'…' or U&"…", whose escapes the lexer does not decode
	TokenNumber
	TokenParam // $1
	TokenOther // punctuation, an operator, or any other byte
)

// Token is one token of a text as PostgreSQL's lexer reads it (SignificantTokens): its kind, its
// text as written and, for a word or a quoted identifier, the name PostgreSQL reads, as the reader
// reads a name's part: a word downcased, a quoted name with each doubled quote one, each cut to 63
// bytes.
type Token struct {
	Kind  TokenKind
	Text  string
	Value string
}

// SignificantTokens is sql's tokens but space and comments, as the lexer the statement reader runs
// on reads them (significantTokens): PostgreSQL 18's scan.l with standard_conforming_strings on. A
// text the lexer refuses is an error.
func SignificantTokens(sql string) ([]Token, error) {
	read, err := significantTokens(sql)
	if err != nil {
		return nil, err
	}
	tokens := make([]Token, len(read))
	for i, t := range read {
		token := Token{Kind: TokenOther, Text: sql[t.start:t.end]}
		switch t.kind {
		case sqlWord:
			token.Kind, token.Value = TokenWord, truncateIdentifier(downcaseIdentifier(token.Text))
		case sqlQuotedIdentifier:
			token.Kind, token.Value = TokenQuotedIdentifier, truncateIdentifier(t.identifier)
		case sqlString, sqlDollarString:
			token.Kind = TokenLiteral
		case sqlUnicodeEscape:
			token.Kind = TokenUnicodeEscape
		case sqlNumber:
			token.Kind = TokenNumber
		case sqlParam:
			token.Kind = TokenParam
		}
		tokens[i] = token
	}
	return tokens, nil
}

func (r *statementReader) readSQL(text string) error {
	tokens, err := significantTokens(text)
	if err != nil {
		return err
	}
	return r.readTokens(text, tokens)
}

// readTokens reads each statement of text, whose significant tokens are tokens, and then the
// names text calls. A set_config's statement (settingCalls) stands at no statement's place.
func (r *statementReader) readTokens(text string, tokens []sqlToken) error {
	skip := map[int]bool{}
	for from := 0; from < len(tokens); {
		to := statementEnd(text, tokens, from)
		if to > from {
			s := &stmt{r: r, sql: text, toks: tokens[from:to], base: from}
			s.headerSkips(skip)
			done := r.reading(r.statementAt(tokens[from].start))
			err := s.classify()
			done()
			if err != nil {
				return err
			}
		}
		from = to + 1
	}
	r.collectCalls(text, tokens, skip)
	r.settingCalls(text, tokens, skip)
	r.settle(-1)
	return nil
}

// readTemplate reads the SQL a format template gives, its placeholders written as quoted names
// (templatePlaceholder), keeping the statements it gives as a template's, as a valued template's
// where values is set, and as one whose execute has a using clause where using is set. SQL the
// lexer refuses is DynamicSQL.
func (r *statementReader) readTemplate(text string, values, using bool) error {
	from := len(r.statements)
	defer func() {
		held := statementRange{from: from, to: len(r.statements)}
		r.templates = append(r.templates, held)
		if strings.Contains(text, templatePlaceholder("%I")) {
			r.nameTemplates = append(r.nameTemplates, held)
		}
		if values {
			r.valued = append(r.valued, held)
		}
		if using {
			r.usings = append(r.usings, held)
		}
	}()
	tokens, err := significantTokens(text)
	if err != nil {
		r.statements = append(r.statements, DynamicSQL{why: dynamicUnlexed})
		return nil
	}
	outer := r.template
	r.template = true
	err = r.readTokens(text, tokens)
	r.template = outer
	return err
}

// dynamic reads the SQL expression of an execute, whose tokens are tokens: format of a string
// literal as a template, or as the PlaceholderConstraint it is (placeholderConstraint), anything
// else, a string literal among it, as DynamicSQL, since its SQL is read only when it runs, with
// the settings of that moment. variable says whether a name is a variable an enclosing block or
// loop declares where the execute stands, and whether it declares it with an integer type
// (plBody.variable), and using that the execute has a using clause.
func (r *statementReader) dynamic(sql string, tokens []sqlToken, variable func(name string) (declared, integer bool), using bool) error {
	switch {
	case len(tokens) == 1 && (tokens[0].kind == sqlString || tokens[0].kind == sqlDollarString || tokens[0].kind == sqlUnicodeEscape):
		r.statements = append(r.statements, DynamicSQL{why: dynamicLiteral})
		return nil
	case len(tokens) >= 4 && wordAt(sql, tokens, 0) == "format" && punctAt(sql, tokens, 1, "(") &&
		closingIndex(sql, tokens, 1) == len(tokens)-1 && (punctAt(sql, tokens, 3, ",") || len(tokens) == 4):
		value, ok := literalValue(sql, tokens[2])
		if !ok {
			break
		}
		arguments := (&stmt{sql: sql, toks: tokens}).items(4, len(tokens)-1)
		integerArgument := func(k int) bool {
			if k >= len(arguments) {
				return false
			}
			a := arguments[k]
			if a.to != a.from+1 || !isNamePart(tokens[a.from].kind) {
				return false
			}
			_, integer := variable(identifierAt(sql, tokens, a.from))
			return integer
		}
		if text, ok := formatTemplate(value, templatePlaceholder, integerArgument); ok {
			return r.readTemplate(text, valueArguments(sql, tokens, arguments, variable), using)
		}
		if st, ok := placeholderConstraint(value); ok {
			r.statements = append(r.statements, st)
			return nil
		}
		r.statements = append(r.statements, DynamicSQL{why: dynamicTemplate})
		return nil
	}
	r.statements = append(r.statements, DynamicSQL{})
	return nil
}

// valueArguments says whether each of arguments, a format call's after its template, is a
// variable or a literal: a single name an enclosing block or loop declares (variable), or a single
// string or number constant, with no type name, `::`, cast or collate. Any other argument can call
// a function, as a.f calls f(a), a typed constant its type's input function and a domain's check,
// and a bare word such as current_user is a function, so the execute runs it between the runner's
// measure and its statement.
func valueArguments(sql string, tokens []sqlToken, arguments []span, variable func(name string) (declared, integer bool)) bool {
	for _, a := range arguments {
		if a.to != a.from+1 {
			return false
		}
		token := tokens[a.from]
		switch token.kind {
		case sqlWord, sqlQuotedIdentifier:
			if declared, _ := variable(identifierAt(sql, tokens, a.from)); !declared {
				return false
			}
		case sqlString:
			if quote := strings.TrimPrefix(strings.TrimPrefix(sql[token.start:token.end], "E"), "e"); quote[0] != '\'' {
				return false
			}
		case sqlDollarString, sqlNumber:
		default:
			return false
		}
	}
	return true
}

// placeholderConstraint reads format, a template formatTemplate refuses, with each %s a name as a
// %I is, and gives the PlaceholderConstraint it reads where that is the template's one statement:
// a %s may stand for any SQL, so the reader takes nothing else from such a template.
func placeholderConstraint(format string) (PlaceholderConstraint, bool) {
	text, ok := formatTemplate(format, templatePlaceholder, nil)
	if !ok {
		return PlaceholderConstraint{}, false
	}
	r := statementReader{template: true}
	if err := r.readSQL(text); err != nil || len(r.statements) != 1 {
		return PlaceholderConstraint{}, false
	}
	st, ok := r.statements[0].(PlaceholderConstraint)
	return st, ok
}

// formatTemplate is format, the literal template of a format call, with each %I or %L replaced by
// name(placeholder), each %s whose argument integer says is an integer variable by the number 0
// (where integer is nil, each %s as a %I is), and each %% by a %. integer is asked with the index
// of the %s's argument after the template, each placeholder taking the next one. ok is false
// unless the template has the one shape the reader reads as PostgreSQL will: it holds no quote of
// either kind, no backslash, no comment and no dollar quote, and each placeholder is a plain %I,
// %L or such a %s that stands between a space, a (, a , or a . and a space, a ), a ,, a . or the
// template's end. A %s of any other value inserts raw SQL, a placeholder with a position, a flag or
// a width (%1$I, %-s, %*s) or a lone % can stand for anything, and a placeholder beside a quote or
// an identifier's character, or a negative integer after a -, can join or end a token of the
// template, so the reader reads no other template.
func formatTemplate(format string, name func(placeholder string) string, integer func(argument int) bool) (string, bool) {
	if strings.ContainsAny(format, `'"\`) {
		return "", false
	}
	space := func(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' }
	var b strings.Builder
	argument := 0
	for i := 0; i < len(format); i++ {
		if format[i] != '%' {
			b.WriteByte(format[i])
			continue
		}
		if i+1 == len(format) {
			return "", false
		}
		c := format[i+1]
		if c == '%' {
			b.WriteByte('%')
			i++
			continue
		}
		if c != 'I' && c != 'L' && c != 's' || i == 0 ||
			!space(format[i-1]) && strings.IndexByte("(,.", format[i-1]) < 0 ||
			i+2 < len(format) && !space(format[i+2]) && strings.IndexByte("),.", format[i+2]) < 0 {
			return "", false
		}
		switch {
		case c != 's' || integer == nil:
			b.WriteString(name(format[i : i+2]))
		case integer(argument):
			b.WriteByte('0')
		default:
			return "", false
		}
		argument++
		i++
	}
	text := b.String()
	for _, token := range readingOf(text, true).tokens {
		if token.kind == sqlComment || token.kind == sqlDollarString {
			return "", false
		}
	}
	return text, true
}

// backslashBeforeQuote says whether text, read with standard_conforming_strings on, holds a plain
// string (neither E'…' nor a dollar quote) with a backslash right before a quote. PostgreSQL reads
// a body or an execute string when it runs, with the standard_conforming_strings of that moment,
// which a statement of the migration can turn off, and then such a backslash ends the string at
// another place.
func backslashBeforeQuote(text string) bool {
	// A literal that holds a backslash before a quote is part of text, so text holds one too.
	if !strings.Contains(text, `\'`) {
		return false
	}
	for _, token := range readingOf(text, true).tokens {
		literal := text[token.start:token.end]
		if token.kind == sqlString && literal[0] != 'e' && literal[0] != 'E' && strings.Contains(literal, `\'`) {
			return true
		}
	}
	return false
}

// templatePlaceholder is the quoted name the reader writes for a placeholder: a byte no migration's
// name holds, then the placeholder's letter.
func templatePlaceholder(placeholder string) string { return "\"\x01" + placeholder[1:] + "\"" }

// literalValue is the value of a string literal token: a dollar quote's body, or a plain or E'…'
// literal holding no backslash, each doubled quote one quote and a literal continued on the next
// line joined to it. ok is false for any other token, a U&'…', an E'…' holding a backslash and a
// B'…', X'…' or N'…' among them, whose escapes the reader does not decode.
func literalValue(sql string, token sqlToken) (string, bool) {
	text := sql[token.start:token.end]
	switch token.kind {
	case sqlDollarString:
		open := strings.IndexByte(text[1:], '$') + 2
		return text[open : len(text)-open], true
	case sqlString:
		if text[0] == 'e' || text[0] == 'E' {
			if strings.IndexByte(text, '\\') >= 0 {
				return "", false
			}
			text = text[1:]
		}
		if text[0] != '\'' {
			return "", false
		}
		var b strings.Builder
		for i := 1; i < len(text); i++ {
			if text[i] != '\'' {
				b.WriteByte(text[i])
				continue
			}
			if i+1 < len(text) && text[i+1] == '\'' {
				b.WriteByte('\'')
				i++
				continue
			}
			next := strings.IndexByte(text[i+1:], '\'')
			if next < 0 {
				break
			}
			i += next + 1
		}
		return b.String(), true
	}
	return "", false
}

// statementEnd is the index of the semicolon that ends the statement of tokens starting at from,
// or len(tokens): the first semicolon but one inside the begin atomic … end body of a create
// function or procedure, whose end the reader finds by counting each case … end inside it.
func statementEnd(sql string, tokens []sqlToken, from int) int {
	i := from + 1
	if wordAt(sql, tokens, i) == "or" && wordAt(sql, tokens, i+1) == "replace" {
		i += 2
	}
	defines := wordAt(sql, tokens, from) == "create" && (wordAt(sql, tokens, i) == "function" || wordAt(sql, tokens, i) == "procedure")
	atomic := 0
	for i := from; i < len(tokens); i++ {
		switch {
		case atomic > 0:
			switch wordAt(sql, tokens, i) {
			case "case":
				atomic++
			case "end":
				atomic--
			}
		case defines && wordAt(sql, tokens, i) == "begin" && wordAt(sql, tokens, i+1) == "atomic":
			atomic = 1
			i++
		case punctAt(sql, tokens, i, ";"):
			return i
		}
	}
	return len(tokens)
}

// wordAt is the unquoted word tokens[i] is, lower case, or "".
func wordAt(sql string, tokens []sqlToken, i int) string {
	if i < 0 || i >= len(tokens) || tokens[i].kind != sqlWord {
		return ""
	}
	return downcaseIdentifier(sql[tokens[i].start:tokens[i].end])
}

// punctAt says whether tokens[i] is the punctuation or operator mark.
func punctAt(sql string, tokens []sqlToken, i int, mark string) bool {
	return i >= 0 && i < len(tokens) && tokens[i].kind == sqlOther && sql[tokens[i].start:tokens[i].end] == mark
}

// closingIndex is the index of the ) or ] that closes the ( or [ at i, or len(tokens).
func closingIndex(sql string, tokens []sqlToken, i int) int {
	depth := 0
	for j := i; j < len(tokens); j++ {
		switch {
		case punctAt(sql, tokens, j, "("), punctAt(sql, tokens, j, "["):
			depth++
		case punctAt(sql, tokens, j, ")"), punctAt(sql, tokens, j, "]"):
			depth--
			if depth == 0 {
				return j
			}
		}
	}
	return len(tokens)
}

func isNamePart(kind sqlTokenKind) bool { return kind == sqlWord || kind == sqlQuotedIdentifier }

// nameRef is a qualified name the reader read: the name, the value of each part, and the tokens it
// spans.
type nameRef struct {
	name     RelationName
	parts    []string
	from, to int
	ok       bool
}

// placeholderAt is the placeholder tokens[i] stands for in a template, or "".
func (r *statementReader) placeholderAt(tokens []sqlToken, i int) string {
	if !r.template || i < 0 || i >= len(tokens) || tokens[i].kind != sqlQuotedIdentifier {
		return ""
	}
	switch tokens[i].identifier {
	case "\x01I":
		return "%I"
	case "\x01L":
		return "%L"
	case "\x01s":
		return "%s"
	}
	return ""
}

// nameAt reads the qualified name at tokens[i], each part as Postgres reads an identifier: a word
// downcased, a quoted name as written, each cut to 63 bytes. A name of three parts keeps the last
// two, a schema written public reads as empty, and a name a placeholder stands in is that
// placeholder alone.
func (r *statementReader) nameAt(sql string, tokens []sqlToken, i int) nameRef {
	n := nameRef{from: i, to: i}
	placeholder := ""
	for j := i; j < len(tokens) && isNamePart(tokens[j].kind); {
		token := tokens[j]
		part := token.identifier
		if token.kind == sqlWord {
			part = downcaseIdentifier(sql[token.start:token.end])
		}
		if p := r.placeholderAt(tokens, j); p != "" && placeholder == "" {
			placeholder = p
		}
		n.parts = append(n.parts, truncateIdentifier(part))
		n.to = j + 1
		if !punctAt(sql, tokens, j+1, ".") || j+2 >= len(tokens) || !isNamePart(tokens[j+2].kind) {
			break
		}
		j += 2
	}
	if len(n.parts) == 0 {
		return n
	}
	n.ok = true
	n.name = nameOfParts(n.parts, placeholder)
	return n
}

// nameOfParts is the RelationName of a name's parts.
func nameOfParts(parts []string, placeholder string) RelationName {
	if placeholder != "" {
		return RelationName{Placeholder: placeholder}
	}
	if len(parts) == 0 {
		return RelationName{}
	}
	n := RelationName{Name: parts[len(parts)-1]}
	if len(parts) > 1 {
		n.Schema = parts[len(parts)-2]
	}
	if n.Schema == "public" {
		n.Schema = ""
	}
	return n
}

// reservedKeywords are the words PostgreSQL 18 reserves (pg_get_keywords() catcode R): none is a
// function's name unquoted, so none followed by "(" is a call.
var reservedKeywords = map[string]bool{}

func init() {
	for _, word := range strings.Fields(`all analyse analyze and any array as asc asymmetric both case cast check
		collate column constraint create current_catalog current_date current_role current_time
		current_timestamp current_user default deferrable desc distinct do else end except false fetch for
		foreign from grant group having in initially intersect into lateral leading limit localtime
		localtimestamp not null offset on only or order placing primary references returning select
		session_user some symmetric system_user table then to trailing true union unique user using
		variadic when where window with`) {
		reservedKeywords[word] = true
	}
}

// relationWords are the words after which a placeholder followed by "(" names a relation, not a
// function.
var relationWords = map[string]bool{"on": true, "only": true, "exists": true, "into": true, "table": true, "references": true, "update": true}

// collectCalls adds each name text, whose significant tokens are tokens, calls (CalledNames), but
// the names at the indexes skip holds.
func (r *statementReader) collectCalls(sql string, tokens []sqlToken, skip map[int]bool) {
	for i := 0; i < len(tokens); {
		if !isNamePart(tokens[i].kind) || punctAt(sql, tokens, i-1, ".") {
			i++
			continue
		}
		n := r.nameAt(sql, tokens, i)
		if punctAt(sql, tokens, n.to, "(") && !skip[i] {
			switch {
			case n.name.Placeholder != "":
				if !relationWords[wordAt(sql, tokens, i-1)] {
					r.calls = append(r.calls, n.name)
				}
			case len(n.parts) == 1 && tokens[i].kind == sqlWord && reservedKeywords[n.parts[0]]:
			default:
				r.calls = append(r.calls, n.name)
			}
		}
		i = n.to
	}
}

// settingCalls adds, for each call of set_config in text, whose significant tokens are tokens, but
// the names at the indexes skip holds, whose first argument is a guarded setting's name or other
// than one plain single-quoted string constant, a NoTable that changes that setting, or any: it may
// run in any read, a default, a check or a PL/pgSQL expression, so the reader gives it a statement
// of its own. An E'…', a U&'…', a dollar quote or joined constants can spell a guarded name the
// reader would not match, so they count as any setting.
func (r *statementReader) settingCalls(sql string, tokens []sqlToken, skip map[int]bool) {
	for i := 0; i < len(tokens); {
		if !isNamePart(tokens[i].kind) || punctAt(sql, tokens, i-1, ".") {
			i++
			continue
		}
		n := r.nameAt(sql, tokens, i)
		if n.name.Name == "set_config" && punctAt(sql, tokens, n.to, "(") && !skip[i] {
			first, setting := n.to+1, eitherSetting
			if first+1 < len(tokens) && (punctAt(sql, tokens, first+1, ",") || punctAt(sql, tokens, first+1, ")")) {
				if value, ok := plainStringValue(sql[tokens[first].start:tokens[first].end]); ok && tokens[first].kind == sqlString {
					setting = strings.ToLower(value)
				}
			}
			if refusal := settingRefusal("a set_config", setting); refusal != "" {
				r.statements = append(r.statements, NoTable{Head: "set_config", refusal: refusal})
			}
		}
		i = n.to
	}
}

// plainStringValue is the value of literal, a string constant's text, where it is one plain
// single-quoted constant: no E'…', U&'…' or dollar quote, and not two constants joined across a
// line, each doubled quote one quote.
func plainStringValue(literal string) (string, bool) {
	if len(literal) < 2 || literal[0] != '\'' || literal[len(literal)-1] != '\'' {
		return "", false
	}
	inner := literal[1 : len(literal)-1]
	if strings.Contains(strings.ReplaceAll(inner, "''", ""), "'") {
		return "", false
	}
	return strings.ReplaceAll(inner, "''", "'"), true
}

// stmt is one SQL statement the reader classifies: its significant tokens, the index base of the
// first in its text's tokens, and whether a PL/pgSQL body holds it, where a SELECT's INTO names
// variables, not a table.
type stmt struct {
	r    *statementReader
	sql  string
	toks []sqlToken
	base int
	pl   bool
}

// span is the tokens from up to to of a stmt.
type span struct{ from, to int }

func (s *stmt) word(i int) string             { return wordAt(s.sql, s.toks, i) }
func (s *stmt) punct(i int, mark string) bool { return punctAt(s.sql, s.toks, i, mark) }
func (s *stmt) closing(i int) int             { return closingIndex(s.sql, s.toks, i) }
func (s *stmt) name(i int) nameRef            { return s.r.nameAt(s.sql, s.toks, i) }
func (s *stmt) all() []span                   { return []span{{0, len(s.toks)}} }
func (r nameRef) span() span                  { return span{r.from, r.to} }

// is says whether the tokens from i are the unquoted words words.
func (s *stmt) is(i int, words ...string) bool {
	for k, word := range words {
		if s.word(i+k) != word {
			return false
		}
	}
	return true
}

// find is the index of the first token from from, outside parentheses and brackets, from which
// the unquoted words words begin, or -1.
func (s *stmt) find(from int, words ...string) int {
	depth := 0
	for i := from; i < len(s.toks); i++ {
		switch {
		case s.punct(i, "("), s.punct(i, "["):
			depth++
		case s.punct(i, ")"), s.punct(i, "]"):
			depth--
		case depth == 0 && s.is(i, words...):
			return i
		}
	}
	return -1
}

// items splits the tokens from up to to at each comma outside parentheses and brackets.
func (s *stmt) items(from, to int) []span {
	var items []span
	depth, start := 0, from
	for i := from; i < to; i++ {
		switch {
		case s.punct(i, "("), s.punct(i, "["):
			depth++
		case s.punct(i, ")"), s.punct(i, "]"):
			depth--
		case depth == 0 && s.punct(i, ","):
			items = append(items, span{start, i})
			start = i + 1
		}
	}
	if start < to {
		items = append(items, span{start, to})
	}
	return items
}

// words is the lower-case text of the first three tokens from from up to to, for an error.
func (s *stmt) words(from, to int) string {
	var words []string
	for i := from; i < to && i < from+3; i++ {
		words = append(words, strings.ToLower(s.sql[s.toks[i].start:s.toks[i].end]))
	}
	return strings.Join(words, " ")
}

// head is the statement's first words, lower case.
func (s *stmt) head() string { return s.words(0, min(2, len(s.toks))) }

// single is the one identifier at i, as Postgres reads it, or "".
func (s *stmt) single(i int) string { return identifierAt(s.sql, s.toks, i) }

// identifierAt is the one identifier tokens[i] is, as Postgres reads it, or "".
func identifierAt(sql string, tokens []sqlToken, i int) string {
	if i >= len(tokens) || !isNamePart(tokens[i].kind) {
		return ""
	}
	if tokens[i].kind == sqlQuotedIdentifier {
		return truncateIdentifier(tokens[i].identifier)
	}
	return truncateIdentifier(downcaseIdentifier(sql[tokens[i].start:tokens[i].end]))
}

// judged says whether a placeholder of st's statement decides what the guard or CI judges, so
// that one anywhere but the names st's kind keeps makes it DynamicSQL.
func judged(st Statement) bool {
	switch st.(type) {
	case DML, TableStatement, Truncate, NoTable, CreateType, DynamicSQL:
		return false
	}
	return true
}

// emit adds st, read from the tokens of scope. In a template, a statement of a judged kind with a
// placeholder in scope outside the names allowed is DynamicSQL. A statement keeps the functions it
// names in an expression of scope (namedFunctions).
func (s *stmt) emit(st Statement, scope []span, allowed ...span) {
	if s.r.template && judged(st) {
		for _, sp := range scope {
			for i := sp.from; i < sp.to; i++ {
				if s.r.placeholderAt(s.toks, i) != "" && !slices.ContainsFunc(allowed, func(a span) bool { return a.from <= i && i < a.to }) {
					st = DynamicSQL{}
				}
			}
		}
	}
	s.r.statements = append(s.r.statements, st)
	if calls := s.namedFunctions(st, scope); len(calls) > 0 {
		if s.r.named == nil {
			s.r.named = map[int][]string{}
		}
		s.r.named[len(s.r.statements)-1] = calls
	}
}

// callSkips are the words that a "(" follows other than as a call's name: a type's that takes a
// modifier, an index method's, and a clause's that takes a list of columns or of options. An
// alter column's using takes an expression, so an index method is known by its name, not by the
// using before it.
var callSkips = wordSet(`varying character char nchar national decimal dec float numeric bit time timestamp interval
	varchar key include identity exclude set reset btree hash gist gin spgist brin hnsw ivfflat bloom`)

// callFollows are the words after which a name followed by "(" is a relation's, a partition
// strategy's or a type's, and no call.
var callFollows = wordSet("on only into table references by as type exists update of")

// operandWords are the words that are no reserved keyword and after which an operand stands: the
// right side of like, ilike, similar to, escape, between, overlaps and at time zone.
var operandWords = wordSet("like ilike similar escape between overlaps zone")

// namedFunctions is each function outside pg_catalog, or of pg_catalog's that runs a query or
// reads a relation given to it (queryFunctions), that st names in an expression of scope, where st
// is a statement that holds an expression PostgreSQL stores and runs again, or runs inside the
// statement: an index's expression or predicate, an exclusion element, a constraint, a default, a
// generated column, a using, a set expression, and a partition's bound or key. A create table … as
// and a select … into store their query nowhere. An unqualified name is outside pg_catalog where
// pg_catalog holds no function of that name, since no migration defines a function under a
// pg_catalog function's name (definitionRefusal). A name followed by "(" is no call where it is
// syntax or a reserved word, a word of callSkips, follows :: or a word of callFollows, stands right
// after an operand, as a column's type or an operator class does (juxtaposed), or is a typed
// literal's type.
func (s *stmt) namedFunctions(st Statement, scope []span) []string {
	switch st := st.(type) {
	case IndexBuildStatement, AddIndexConstraint, AddColumn, AlterColumnType, TableRewrite, AttachPartition, UnclassifiedAlter:
	case TableStatement:
		if st.Kind != TableSafeAlter {
			return nil
		}
	case CreateTable:
		if s.word(0) != "create" || s.find(0, "as") >= 0 {
			return nil
		}
	default:
		return nil
	}
	var calls []string
	for _, sp := range scope {
		for i := sp.from; i < sp.to; i++ {
			if !isNamePart(s.toks[i].kind) || s.punct(i-1, ".") {
				continue
			}
			n := s.name(i)
			outside := n.name.Schema != "" && n.name.Schema != "pg_catalog" || n.name.Schema == "" && !catalogFunctionNames[n.name.Name]
			if n.to < sp.to && s.punct(n.to, "(") && s.callAt(i, n) && (outside || queryFunctions[n.name.Name]) {
				calls = append(calls, qualifiedName(n.name))
			}
			i = n.to - 1
		}
	}
	return calls
}

// callAt says whether the name n at i, which "(" follows, is a call's (namedFunctions).
func (s *stmt) callAt(i int, n nameRef) bool {
	name := strings.ToLower(n.parts[len(n.parts)-1])
	keyword := len(n.parts) == 1 && s.toks[i].kind == sqlWord
	end := s.closing(n.to)
	switch {
	case n.name.Placeholder != "", s.punct(i-1, "::"), callFollows[s.word(i-1)], s.juxtaposed(i):
		return false
	case keyword && (reservedKeywords[name] || syntaxCalls[name] || callSkips[name]):
		return false
	}
	return end+1 >= len(s.toks) || s.toks[end+1].kind != sqlString
}

// juxtaposed says whether the token at i stands right after an operand, with no operator or
// keyword between: after a ) or a ], a literal, a parameter, a quoted name, or a word that is no
// reserved keyword and no word of operandWords. Only a column's type, an index element's
// operator class or collation, or a clause's word (include, filter, over) stands there, and no
// operand: a typed literal's type or a call.
func (s *stmt) juxtaposed(i int) bool {
	if i < 1 {
		return false
	}
	switch prev := s.toks[i-1]; prev.kind {
	case sqlString, sqlDollarString, sqlUnicodeEscape, sqlNumber, sqlParam, sqlQuotedIdentifier:
		return true
	case sqlWord:
		word := s.word(i - 1)
		return !reservedKeywords[word] && !operandWords[word]
	}
	return s.punct(i-1, ")") || s.punct(i-1, "]")
}

func (s *stmt) unclassified() { s.emit(Unclassified{Head: s.head()}, s.all()) }
func (s *stmt) noTable()      { s.emit(NoTable{Head: s.head()}, s.all()) }

// headerSkips adds to skip the name of the function a create function or procedure defines, and of
// each function, procedure or routine a drop, alter, comment, grant, revoke or security label
// names, which no statement calls.
func (s *stmt) headerSkips(skip map[int]bool) {
	switch s.word(0) {
	case "create":
		i := 1
		if s.is(i, "or", "replace") {
			i += 2
		}
		if s.is(i, "function") || s.is(i, "procedure") {
			skip[s.base+i+1] = true
		}
	case "drop", "alter", "comment", "grant", "revoke", "security":
		for i := range s.toks {
			if !s.is(i, "function") && !s.is(i, "procedure") && !s.is(i, "routine") {
				continue
			}
			j := i + 1
			if s.is(j, "if", "exists") {
				j += 2
			}
			for j < len(s.toks) && isNamePart(s.toks[j].kind) {
				n := s.name(j)
				if !s.punct(n.to, "(") {
					break
				}
				skip[s.base+j] = true
				j = s.closing(n.to) + 1
				if !s.punct(j, ",") {
					break
				}
				j++
			}
		}
	}
}

func (s *stmt) classify() error {
	// format's %I writes an unreserved keyword unquoted, so a placeholder after the head word may
	// stand for the kind of object the statement is about.
	if s.r.template && slices.Contains([]string{"create", "alter", "drop", "reindex"}, s.word(0)) && s.r.placeholderAt(s.toks, 1) != "" {
		s.r.statements = append(s.r.statements, DynamicSQL{why: dynamicKeyword})
		return nil
	}
	switch s.word(0) {
	case "select", "insert", "update", "delete", "merge", "values", "with", "table", "call":
		s.dml()
	case "create":
		return s.create()
	case "alter":
		s.alter()
	case "drop":
		s.drop()
	case "do":
		return s.do()
	case "truncate":
		s.truncate()
	case "reindex":
		s.reindex()
	case "cluster":
		s.cluster()
	case "lock":
		s.lock()
	case "analyze", "analyse":
		s.analyze()
	case "comment":
		s.comment()
	case "grant", "revoke":
		s.grant()
	case "set", "reset":
		s.setting()
	default:
		if s.punct(0, "(") {
			s.dml()
			return nil
		}
		s.unclassified()
	}
	return nil
}

// setting reads a set or a reset: a set [session | local] of a guarded setting (set schema
// among them), a reset of one or a reset all is a NoTable with that refusal.
func (s *stmt) setting() {
	how, i := "a "+s.word(0), 1
	if s.word(0) == "set" && (s.is(i, "local") || s.is(i, "session") && !s.is(i+1, "authorization") && !s.is(i+1, "characteristics")) {
		how += " " + s.word(i)
		i++
	}
	setting := s.settingAt(i)
	switch {
	case s.word(0) == "set" && s.is(i, "schema"):
		setting = "search_path"
	case s.word(0) == "reset" && s.is(i, "all"):
		how, setting = "a reset all", eitherSetting
	}
	s.emit(NoTable{Head: s.head(), refusal: settingRefusal(how, setting)}, s.all())
}

// settingAt is the name of the setting at i, lower case as PostgreSQL reads a setting's name, or
// eitherSetting where a template's placeholder stands for it or the name is not one plain unquoted
// identifier: a quoted name or a qualified one can spell a guarded setting the reader would not
// match.
func (s *stmt) settingAt(i int) string {
	if s.r.placeholderAt(s.toks, i) != "" || i >= len(s.toks) || s.toks[i].kind != sqlWord || s.punct(i+1, ".") {
		return eitherSetting
	}
	return strings.ToLower(s.single(i))
}

// settingsChange is the refusal of an alter role's or an alter database's subcommand from i, how
// being its words: a set or a reset of a guarded setting, a reset all, or a placeholder where the
// subcommand's word or its setting's name goes; else "".
func (s *stmt) settingsChange(how string, i int) string {
	switch {
	case s.r.placeholderAt(s.toks, i) != "":
		return settingRefusal(how, eitherSetting)
	case s.is(i, "reset", "all"):
		return settingRefusal(how+" … reset all", eitherSetting)
	case s.is(i, "set"), s.is(i, "reset"):
		return settingRefusal(how+" … "+s.word(i), s.settingAt(i+1))
	}
	return ""
}

// alterRole reads an alter role, user or group: a role's statement, refused where it sets or
// resets a guarded setting, for every database or one.
func (s *stmt) alterRole() {
	role := s.name(2)
	if !role.ok {
		s.unclassified()
		return
	}
	i := role.to
	if s.is(i, "in", "database") {
		i += 3
	}
	s.emit(NoTable{Head: s.head(), role: true, refusal: s.settingsChange("an alter role", i)}, s.all())
}

// alterDatabase reads an alter database, refused where it sets or resets a guarded setting.
func (s *stmt) alterDatabase() {
	database := s.name(2)
	if !database.ok {
		s.unclassified()
		return
	}
	s.emit(NoTable{Head: s.head(), refusal: s.settingsChange("an alter database", database.to)}, s.all())
}

// dml reads a statement whose head is a query's or a row write's: a top-level select … into is a
// CreateTable of its into's table, every other a DML.
func (s *stmt) dml() {
	q := s.readQuery(0, len(s.toks))
	if q.into.ok {
		table := q.into.name
		s.emit(CreateTable{Table: table, Temporary: q.intoTemporary || table.Schema == "pg_temp", Reads: q.relations(), partial: q.partial}, s.all(), q.into.span())
		return
	}
	st := DML{Writes: q.writes, partial: q.partial}
	if len(st.Writes) > 0 {
		st.Reads = q.relations()
	}
	if q.conflictPlaceholder {
		st.refusal = conflictRefusal
	}
	s.emit(st, s.all())
}

// queryRead is what readQuery reads of a statement's query or row write: each relation it writes,
// each it reads (DML.Reads), a top-level select's into, and why it read the query only in part.
type queryRead struct {
	writes              []RelationName
	reads               []RelationName
	into                nameRef
	intoTemporary       bool
	conflictPlaceholder bool // a template's insert whose on conflict table, target or constraint a placeholder stands for
	partial             string
}

// relations is q's reads, each once, in the order read.
func (q *queryRead) relations() []RelationName {
	var once []RelationName
	for _, n := range q.reads {
		if !slices.Contains(once, n) {
			once = append(once, n)
		}
	}
	return once
}

func (q *queryRead) inPart(why string) {
	if q.partial == "" {
		q.partial = why
	}
}

// withNames is the names of the with lists a query sees, innermost last.
type withNames []map[string]bool

// holds says whether n, a relation a from list names, is a with's name the query sees.
func (w withNames) holds(n RelationName) bool {
	return n.Schema == "" && n.Placeholder == "" && slices.ContainsFunc(w, func(names map[string]bool) bool { return names[n.Name] })
}

// readQuery reads the query or row write from a up to b (DML.Writes and Reads).
func (s *stmt) readQuery(a, b int) *queryRead {
	q := &queryRead{}
	s.query(q, a, b, nil, true)
	return q
}

// startsQuery says whether a query begins at i: a select, a values, a table or a with, or one in
// parentheses.
func (s *stmt) startsQuery(i int) bool {
	switch {
	case s.is(i, "select"), s.is(i, "values"), s.is(i, "table"), s.is(i, "with"):
		return true
	case s.punct(i, "("):
		return s.startsQuery(i + 1)
	}
	return false
}

// query reads the query or row write from a up to b, whose with names are scope. top says it is
// the statement's own, whose insert's or delete's target is no relation it reads; an update's or
// a merge's target is, whose rows it writes again, and so is a data-modifying with's, since its
// returning rows are that table's.
func (s *stmt) query(q *queryRead, a, b int, scope withNames, top bool) {
	i := a
	if s.is(i, "with") {
		i, scope = s.withList(q, i+1, b, scope)
	}
	head, target := i, RelationName{}
	write := func(at int, reads bool) int {
		if s.is(at, "only") {
			at++
		}
		n := s.name(at)
		if !n.ok {
			q.inPart("a row write whose table the reader does not read")
			return at
		}
		target = n.name
		q.writes = append(q.writes, target)
		if reads || !top {
			q.reads = append(q.reads, target)
		}
		if at = n.to; s.punct(at, "*") {
			at++
		}
		return at
	}
	switch {
	case s.is(head, "insert", "into"), s.is(head, "delete", "from"):
		i = write(head+2, false)
	case s.is(head, "merge", "into"):
		i = write(head+2, true)
	case s.is(head, "update"):
		i = write(head+1, true)
	case s.is(head, "table"):
		i = s.fromItem(q, head+1, b, scope)
	case s.is(head, "select"), s.is(head, "values"), s.is(head, "call"), s.punct(head, "("):
	default:
		q.inPart("a query whose head the reader does not read")
	}
	s.clauses(q, i, b, scope, s.word(head), target, top)
}

// withList reads a with list from i, after its with, and gives where it ends and the with names
// the query after it sees. A body sees the names before it, a recursive list's every name.
func (s *stmt) withList(q *queryRead, i, b int, scope withNames) (int, withNames) {
	recursive := s.is(i, "recursive")
	if recursive {
		i++
	}
	names := map[string]bool{}
	scope = append(slices.Clone(scope), names)
	type body struct {
		name     string
		from, to int
	}
	var bodies []body
	for {
		n := s.name(i)
		if !n.ok || len(n.parts) != 1 {
			q.inPart("a with list the reader does not read")
			return b, scope
		}
		if i = n.to; s.punct(i, "(") {
			i = s.closing(i) + 1
		}
		if !s.is(i, "as") {
			q.inPart("a with list the reader does not read")
			return b, scope
		}
		i++
		if s.is(i, "not", "materialized") {
			i += 2
		} else if s.is(i, "materialized") {
			i++
		}
		if !s.punct(i, "(") {
			q.inPart("a with list the reader does not read")
			return b, scope
		}
		end := s.closing(i)
		if recursive {
			names[n.name.Name] = true
			bodies = append(bodies, body{n.name.Name, i + 1, end})
		} else {
			s.query(q, i+1, end, scope, false)
			names[n.name.Name] = true
		}
		i = end + 1
		if s.is(i, "search") || s.is(i, "cycle") {
			q.inPart("a with query's search or cycle clause, which the reader does not read")
		}
		if !s.punct(i, ",") {
			break
		}
		i++
	}
	for _, body := range bodies {
		s.query(q, body.from, body.to, scope, false)
	}
	return i, scope
}

// fromListEnds are the words that end a from list.
var fromListEnds = map[string]bool{
	"where": true, "group": true, "having": true, "window": true, "order": true, "limit": true, "offset": true,
	"fetch": true, "for": true, "union": true, "intersect": true, "except": true, "returning": true, "into": true,
	"when": true, "with": true,
}

// joinWords are the words of a join's operator.
var joinWords = map[string]bool{"cross": true, "natural": true, "inner": true, "left": true, "right": true, "full": true, "outer": true, "join": true}

// aliasStops are the words a from item's alias cannot be, which follow the item.
var aliasStops = map[string]bool{"on": true, "using": true, "tablesample": true, "set": true, "then": true, "do": true, "lateral": true}

// clauses reads the rest of a query from i up to b, whose head is head: each parenthesised query
// in it, each from list, a delete's or a merge's using list, the with list of an insert's query,
// a top-level select's into, and a template insert's on conflict, of target.
func (s *stmt) clauses(q *queryRead, i, b int, scope withNames, head string, target RelationName, top bool) {
	for i < b {
		switch {
		case s.punct(i, "("):
			end := s.closing(i)
			s.parenthesised(q, i, end, scope)
			i = end + 1
		case s.is(i, "with") && head == "insert":
			i, scope = s.withList(q, i+1, b, scope)
		case s.is(i, "from") && !s.is(i-2, "is", "distinct") && !s.is(i-3, "is", "not", "distinct"):
			i = s.fromList(q, i+1, b, scope)
		case s.is(i, "using") && (head == "delete" || head == "merge"):
			i = s.fromList(q, i+1, b, scope)
		case s.is(i, "into") && head == "select" && top && !s.pl && !q.into.ok:
			i = s.selectInto(q, i+1)
		case s.is(i, "on", "conflict") && head == "insert":
			if s.r.template && target.Placeholder != "" {
				q.conflictPlaceholder = true
			}
			for i += 2; i < b && !s.is(i, "do"); i++ {
				if s.r.template && s.r.placeholderAt(s.toks, i) != "" {
					q.conflictPlaceholder = true
				}
			}
		default:
			i++
		}
	}
}

// parenthesised reads the parentheses from open to end: a query, or an expression whose
// parenthesised queries it reads.
func (s *stmt) parenthesised(q *queryRead, open, end int, scope withNames) {
	if s.startsQuery(open + 1) {
		s.query(q, open+1, end, scope, false)
		return
	}
	s.expression(q, open+1, end, scope)
}

// expression reads each parenthesised query of the expression from a up to b.
func (s *stmt) expression(q *queryRead, a, b int, scope withNames) {
	for i := a; i < b; i++ {
		if s.punct(i, "(") {
			end := s.closing(i)
			s.parenthesised(q, i, end, scope)
			i = end
		}
	}
}

// selectInto reads a top-level select's into [temporary | temp | unlogged] [table] name from i.
func (s *stmt) selectInto(q *queryRead, i int) int {
	for s.is(i, "temporary") || s.is(i, "temp") || s.is(i, "unlogged") || s.is(i, "local") || s.is(i, "global") {
		q.intoTemporary = q.intoTemporary || s.is(i, "temporary") || s.is(i, "temp")
		i++
	}
	if s.is(i, "table") {
		i++
	}
	if q.into = s.name(i); !q.into.ok {
		q.inPart("a select … into whose table the reader does not read")
		return i
	}
	return q.into.to
}

// fromList reads the from list from i, and gives where it ends: at a word of fromListEnds, an on
// conflict, or b.
func (s *stmt) fromList(q *queryRead, i, b int, scope withNames) int {
	expect := true
	for i < b {
		if expect {
			i, expect = s.fromItem(q, i, b, scope), false
			continue
		}
		switch {
		case s.punct(i, ","):
			i, expect = i+1, true
		case joinWords[s.word(i)]:
			for i < b && joinWords[s.word(i)] && !s.is(i, "join") {
				i++
			}
			if !s.is(i, "join") {
				q.inPart("a join the reader does not read")
				return i
			}
			i, expect = i+1, true
		case s.is(i, "on") && !s.is(i+1, "conflict"):
			i = s.condition(q, i+1, b, scope)
		case s.is(i, "using") && s.punct(i+1, "("):
			if i = s.closing(i+1) + 1; s.is(i, "as") {
				i += 2
			}
		case fromListEnds[s.word(i)], s.is(i, "on", "conflict"):
			return i
		default:
			q.inPart("a token of a from list the reader does not place: " + s.words(i, i+1))
			return i
		}
	}
	return i
}

// condition reads a join's condition from i, and gives where it ends: at a comma, a join's word or
// a from list's end outside parentheses and case … end.
func (s *stmt) condition(q *queryRead, i, b int, scope withNames) int {
	cases := 0
	for ; i < b; i++ {
		switch word := s.word(i); {
		case s.punct(i, "("):
			end := s.closing(i)
			s.parenthesised(q, i, end, scope)
			i = end
		case word == "case":
			cases++
		case word == "end" && cases > 0:
			cases--
		case cases > 0:
		case s.punct(i, ","), joinWords[word] && !s.punct(i+1, "("), fromListEnds[word], s.is(i, "on", "conflict"):
			return i
		}
	}
	return i
}

// fromItem reads the from item at i, its alias, ordinality and sample included, and gives where it
// ends.
func (s *stmt) fromItem(q *queryRead, i, b int, scope withNames) int {
	if s.is(i, "lateral") {
		i++
	}
	switch {
	case s.punct(i, "("):
		end := s.closing(i)
		if s.startsQuery(i + 1) {
			s.query(q, i+1, end, scope, false)
		} else if s.fromList(q, i+1, end, scope) != end {
			q.inPart("a parenthesised from item the reader does not read")
		}
		i = end + 1
	case s.is(i, "rows", "from") && s.punct(i+2, "("):
		end := s.closing(i + 2)
		for _, item := range s.items(i+3, end) {
			if n := s.name(item.from); n.ok && s.punct(n.to, "(") {
				s.expression(q, n.to+1, s.closing(n.to), scope)
			} else {
				q.inPart("a rows from item the reader does not read")
			}
		}
		i = end + 1
	default:
		if s.is(i, "only") {
			i++
		}
		n := s.name(i)
		if !n.ok {
			q.inPart("a from item the reader does not read: " + s.words(i, min(i+1, b)))
			return min(i+1, b)
		}
		if s.punct(n.to, "(") {
			end := s.closing(n.to)
			s.expression(q, n.to+1, end, scope)
			i = end + 1
			break
		}
		if !scope.holds(n.name) {
			q.reads = append(q.reads, n.name)
		}
		if i = n.to; s.punct(i, "*") {
			i++
		}
	}
	if s.is(i, "with", "ordinality") {
		i += 2
	}
	switch {
	case s.is(i, "as"):
		if i++; i < b && isNamePart(s.toks[i].kind) {
			i++
		}
		if s.punct(i, "(") {
			i = s.closing(i) + 1
		}
	case i < b && isNamePart(s.toks[i].kind) && !aliasStops[s.word(i)] && !fromListEnds[s.word(i)] && !joinWords[s.word(i)]:
		if i++; s.punct(i, "(") {
			i = s.closing(i) + 1
		}
	}
	if s.is(i, "tablesample") {
		if i = s.name(i + 1).to; s.punct(i, "(") {
			i = s.closing(i) + 1
		}
		if s.is(i, "repeatable") && s.punct(i+1, "(") {
			i = s.closing(i+1) + 1
		}
	}
	return i
}

func (s *stmt) create() error {
	i := 1
	if s.is(i, "or", "replace") {
		i += 2
	}
	temporary := false
	for s.is(i, "global") || s.is(i, "local") || s.is(i, "temp") || s.is(i, "temporary") || s.is(i, "unlogged") {
		temporary = temporary || s.is(i, "temp") || s.is(i, "temporary")
		i++
	}
	switch {
	case s.is(i, "table"):
		s.createTable(i+1, temporary)
	case s.is(i, "materialized", "view"):
		// PostgreSQL runs the view's query, then builds its indexes, inside the statement, so it
		// stays a statement the reader does not classify, as refresh materialized view does.
		s.unclassified()
	case s.is(i, "view"), s.is(i, "recursive", "view"):
		if i = s.find(i, "view") + 1; s.is(i, "if", "not", "exists") {
			i += 3
		}
		s.emit(NoTable{Head: s.head(), refusal: relationRefusal("creates", s.name(i).name, temporary)}, s.all())
	case s.is(i, "unique"), s.is(i, "index"):
		s.createIndex(i)
	case s.is(i, "function"), s.is(i, "procedure"):
		return s.createFunction(i + 1)
	case s.is(i, "trigger"), s.is(i, "constraint", "trigger"):
		s.onTable(TableCreateTrigger, i+1)
	case s.is(i, "policy"):
		s.onTable(TablePolicy, i+1)
	case s.is(i, "type"):
		n := s.name(i + 1)
		switch {
		case s.punct(n.to, "("):
			s.functionObject("create type", "creates a base type, whose input and output functions run wherever a value of it is read or written")
		case s.is(n.to, "as", "range") && s.punct(n.to+2, "(") && s.rangeFunctions(n.to+2):
			s.functionObject("create type", "creates a range type whose canonical or subtype_diff function runs wherever a value of it is built or an index of it compares two")
		case s.is(n.to, "as") && (s.punct(n.to+1, "(") || s.is(n.to+1, "enum") || s.is(n.to+1, "range")):
			s.emit(CreateType{Type: n.name}, s.all())
		default:
			s.unclassified()
		}
	case s.is(i, "domain"):
		n := s.name(i + 1)
		from := n.to
		if s.is(from, "as") {
			from++
		}
		if _, end, ok := s.typeAt(from); ok {
			from = end
		}
		s.emit(AlterDomain{Domain: n.name, refusal: domainRefusal(s.appliedFunctions(from, len(s.toks)))}, s.all())
	case s.is(i, "schema"):
		// A schema element is a statement of its own, which the reader would not read.
		if s.find(i+1, "create") >= 0 || s.find(i+1, "grant") >= 0 {
			s.unclassified()
			return nil
		}
		if i++; s.is(i, "if", "not", "exists") {
			i += 3
		}
		refusal := ""
		if s.is(i, "authorization") || s.single(i) != "public" {
			refusal = schemaRefusal
		}
		s.emit(NoTable{Head: s.head(), refusal: refusal}, s.all())
	case s.is(i, "sequence"):
		if i++; s.is(i, "if", "not", "exists") {
			i += 3
		}
		s.emit(NoTable{Head: s.head(), refusal: relationRefusal("creates", s.name(i).name, temporary)}, s.all())
	case s.is(i, "role"), s.is(i, "group"), s.is(i, "user") && !s.is(i+1, "mapping"):
		s.emit(NoTable{Head: s.head(), role: true}, s.all())
	case s.is(i, "extension"):
		s.noTable()
	case s.is(i, "operator", "class"):
		s.functionObject("create operator class", "creates an operator class, whose operators and support functions an index of it runs")
	case s.is(i, "operator", "family"):
		s.functionObject("create operator family", "creates an operator family, whose operators and support functions an index runs")
	case s.is(i, "operator"):
		s.functionObject("create operator", "creates an operator, which runs its function wherever an expression applies it")
	case s.is(i, "cast"):
		s.functionObject("create cast", "creates a cast, which runs its function wherever a value is converted")
	case s.is(i, "aggregate"):
		s.functionObject("create aggregate", "creates an aggregate, which runs its state and final functions wherever a query applies it")
	default:
		s.unclassified()
	}
	return nil
}

// functionObject emits the statement, whose form head writes, that what says it does: it makes or
// changes an object through which a later statement runs a function it does not name
// (functionObjectRefusal).
func (s *stmt) functionObject(head, what string) {
	s.emit(NoTable{Head: head, refusal: functionObjectRefusal(what)}, s.all())
}

// rangeFunctions says whether the options of a create type … as range, in the parentheses that
// open at i, name a function: a canonical or a subtype_diff one.
func (s *stmt) rangeFunctions(i int) bool {
	return slices.ContainsFunc(s.items(i+1, s.closing(i)), func(item span) bool {
		return s.is(item.from, "canonical") || s.is(item.from, "subtype_diff")
	})
}

// tableQuery reads the query of a create table … as from i up to its optional with [no] data,
// which ends the statement: the relations it reads, none where with no data writes no row, and why
// it read the query only in part.
func (s *stmt) tableQuery(i int) ([]RelationName, string) {
	end := len(s.toks)
	noData := s.is(end-3, "with", "no", "data")
	switch {
	case noData:
		end -= 3
	case s.is(end-2, "with", "data"):
		end -= 2
	}
	q := s.readQuery(i, end)
	if !s.startsQuery(i) {
		q.inPart("a create table … as of a query the reader does not read")
	}
	if noData {
		return nil, q.partial
	}
	return q.relations(), q.partial
}

// onTable reads a statement that names its table after its first on, from i: a trigger's or a
// policy's.
func (s *stmt) onTable(kind TableKind, i int) {
	on := s.find(i, "on")
	if on < 0 {
		s.unclassified()
		return
	}
	if kind == TableRename && s.find(on, "depends") >= 0 {
		s.unclassified()
		return
	}
	s.emit(TableStatement{Kind: kind, Table: s.name(on + 1).name}, s.all())
}

// createTable reads a create table whose name may begin at i: its columns' list, of a type or
// partition of a parent with its bound, then its inherits, partition by, using, with, on commit
// and tablespace; or as a query (tableQuery).
func (s *stmt) createTable(i int, temporary bool) {
	ifNotExists := s.is(i, "if", "not", "exists")
	if ifNotExists {
		i += 3
	}
	table := s.name(i)
	if !table.ok {
		s.unclassified()
		return
	}
	st := CreateTable{Table: table.name, IfNotExists: ifNotExists, Temporary: temporary || table.name.Schema == "pg_temp"}
	if as := s.find(table.to, "as"); as >= 0 {
		st.Reads, st.partial = s.tableQuery(as + 1)
		s.emit(st, s.all(), table.span())
		return
	}
	partial := func(why string) {
		if st.partial == "" {
			st.partial = why
		}
	}
	// bound is the partition's bound, where a template's placeholder stands for a value.
	var bound span
	i = table.to
	switch {
	case s.punct(i, "("):
		i = s.closing(i) + 1
	case s.is(i, "of"):
		if i = s.name(i + 1).to; s.punct(i, "(") {
			i = s.closing(i) + 1
		}
	case s.is(i, "partition", "of"):
		parent := s.name(i + 2)
		st.PartitionOf = parent.name
		if i = parent.to; s.punct(i, "(") {
			i = s.closing(i) + 1
		}
		switch end, ok := s.partitionBound(i); {
		case ok:
			bound = span{i, end}
			i = end
		case s.is(i, "default"):
			i++
		default:
			partial("a partition of whose bound the reader does not read")
		}
	default:
		partial("a create table whose columns the reader does not read")
	}
	for i < len(s.toks) && st.partial == "" {
		switch {
		case s.is(i, "inherits") && s.punct(i+1, "("):
			end := s.closing(i + 1)
			for _, item := range s.items(i+2, end) {
				parent := s.name(item.from)
				if parent.to != item.to {
					partial("an inherits the reader does not read")
				}
				st.Inherits = append(st.Inherits, parent.name)
			}
			i = end + 1
		case s.is(i, "partition", "by") && s.punct(i+3, "("):
			st.Partitioned = true
			i = s.closing(i+3) + 1
		case s.is(i, "using"), s.is(i, "tablespace"):
			i = s.name(i + 1).to
		case s.is(i, "with") && s.punct(i+1, "("):
			i = s.closing(i+1) + 1
		case s.is(i, "without", "oids"):
			i += 2
		case s.is(i, "on", "commit", "drop"):
			i += 3
		case s.is(i, "on", "commit", "preserve", "rows"), s.is(i, "on", "commit", "delete", "rows"):
			i += 4
		default:
			partial("a token of a create table the reader does not place: " + s.words(i, i+1))
		}
	}
	s.emit(st, s.all(), table.span(), bound)
}

// partitionBound reads the bound of a partition after its for values, from i: in (…), from (…)
// to (…) or with (…), and gives where it ends.
func (s *stmt) partitionBound(i int) (int, bool) {
	switch {
	case s.is(i, "for", "values"):
		return s.partitionBound(i + 2)
	case s.is(i, "in") && s.punct(i+1, "("), s.is(i, "with") && s.punct(i+1, "("):
		return s.closing(i+1) + 1, true
	case s.is(i, "from") && s.punct(i+1, "("):
		if to := s.closing(i+1) + 1; s.is(to, "to") && s.punct(to+1, "(") {
			return s.closing(to+1) + 1, true
		}
	}
	return i, false
}

func (s *stmt) createIndex(i int) {
	st := IndexBuildStatement{Unique: s.is(i, "unique")}
	if st.Unique {
		i++
	}
	if !s.is(i, "index") {
		s.unclassified()
		return
	}
	i++
	if st.Concurrent = s.is(i, "concurrently"); st.Concurrent {
		i++
	}
	if s.is(i, "if", "not", "exists") {
		i += 3
	}
	var index nameRef
	if !s.is(i, "on") {
		index = s.name(i)
		st.Index = index.name
		i = index.to
	}
	if !s.is(i, "on") {
		s.unclassified()
		return
	}
	i++
	if st.Only = s.is(i, "only"); st.Only {
		i++
	}
	parenthesised := s.punct(i, "(")
	if parenthesised {
		i++
	}
	table := s.name(i)
	if !table.ok {
		s.unclassified()
		return
	}
	st.Table = table.name
	if i = table.to; parenthesised && s.punct(i, ")") {
		i++
	}
	if s.is(i, "using") {
		i = s.name(i + 1).to
	}
	if s.punct(i, "(") {
		i = s.closing(i) + 1
	} else {
		st.partial = "an index build whose columns the reader does not read"
	}
	if s.is(i, "include") && s.punct(i+1, "(") {
		i = s.closing(i+1) + 1
	}
	if s.is(i, "nulls", "not", "distinct") {
		i += 3
	} else if s.is(i, "nulls", "distinct") {
		i += 2
	}
	if s.is(i, "with") && s.punct(i+1, "(") {
		i = s.closing(i+1) + 1
	}
	if s.is(i, "tablespace") {
		i = s.name(i + 1).to
	}
	if s.is(i, "where") {
		i = len(s.toks)
	}
	if i != len(s.toks) && st.partial == "" {
		st.partial = "a token of an index build the reader does not place: " + s.words(i, i+1)
	}
	s.emit(st, s.all(), table.span(), index.span())
}

// languageAt is the language name at i, lower case: a word, a quoted name or a string literal.
func (s *stmt) languageAt(i int) string {
	if i >= len(s.toks) {
		return ""
	}
	switch s.toks[i].kind {
	case sqlWord, sqlQuotedIdentifier:
		return strings.ToLower(s.single(i))
	}
	value, _ := literalValue(s.sql, s.toks[i])
	return strings.ToLower(value)
}

// createFunction reads a create function or procedure whose name is at i: its CreateFunction, and
// then the statements of its body, if its language is plpgsql or sql, as a body's; a body of
// another language, and one the reader does not decode, is DynamicSQL.
func (s *stmt) createFunction(i int) error {
	fn := s.name(i)
	if !fn.ok || !s.punct(fn.to, "(") {
		s.unclassified()
		return nil
	}
	closeArgs := s.closing(fn.to)
	f := CreateFunction{Name: fn.name, Args: s.functionArgs(fn.to+1, closeArgs)}
	body, parsedBody := -1, false
	for j := closeArgs + 1; j < len(s.toks); j++ {
		switch {
		case s.punct(j, "("):
			j = s.closing(j)
		case s.is(j, "language"):
			f.Language = s.languageAt(j + 1)
			j++
		case s.is(j, "set"):
			f.refusal = cmp.Or(f.refusal, functionSettingRefusal(s.settingAt(j+1)))
			j++
		case s.is(j, "as") && body < 0:
			body = j + 1
			j++
		case s.is(j, "begin", "atomic"):
			end, depth := j+2, 1
			for ; end < len(s.toks); end++ {
				switch s.word(end) {
				case "case":
					depth++
				case "end":
					depth--
				}
				if depth == 0 {
					break
				}
			}
			bodyEnd := len(s.sql)
			if end < len(s.toks) {
				bodyEnd = s.toks[end].start
			}
			f.Body = strings.TrimSpace(s.sql[s.toks[j+1].end:bodyEnd])
			parsedBody = true
			j = end
		case s.is(j, "return"):
			// A RETURN body returns its expression as a select of it does.
			f.Body = "select " + strings.TrimSpace(s.sql[s.toks[j].end:s.toks[len(s.toks)-1].end])
			parsedBody = true
			j = len(s.toks)
		}
	}
	if parsedBody && f.Language == "" {
		f.Language = "sql"
	}
	decoded := false
	if body >= 0 && body < len(s.toks) {
		f.Body, decoded = literalValue(s.sql, s.toks[body])
	}
	s.emit(f, s.all())
	if body < 0 {
		return nil
	}
	return s.r.body(true, -1, func() error {
		switch {
		case f.Language != "plpgsql" && f.Language != "sql":
			s.r.statements = append(s.r.statements, DynamicSQL{why: dynamicLanguage})
		case !decoded:
			s.r.statements = append(s.r.statements, DynamicSQL{why: dynamicEscape})
		case backslashBeforeQuote(f.Body):
			s.r.statements = append(s.r.statements, DynamicSQL{why: dynamicBackslash})
		case f.Language == "plpgsql":
			return s.r.readPlpgsql(f.Body)
		default:
			return s.r.readSQL(f.Body)
		}
		return nil
	})
}

// functionArgs is CreateFunction.Args of the parameters from up to to.
func (s *stmt) functionArgs(from, to int) string {
	modes := map[string]bool{"in": true, "out": true, "inout": true, "variadic": true}
	var args []string
	for _, item := range s.items(from, to) {
		end := item.to
		for i := item.from; i < item.to; i++ {
			if s.punct(i, "(") || s.punct(i, "[") {
				i = s.closing(i)
				continue
			}
			if s.is(i, "default") || s.punct(i, "=") {
				end = i
				break
			}
		}
		i, mode := item.from, ""
		if modes[s.word(i)] && i+1 < end {
			mode = s.word(i)
			i++
		}
		t, next, ok := s.typeAt(i)
		if !ok || next != end {
			i++
			if modes[s.word(i)] && i+1 < end {
				mode = s.word(i)
				i++
			}
			t, _, _ = s.typeAt(i)
		}
		if mode == "out" {
			continue
		}
		args = append(args, t.identity())
	}
	return strings.Join(args, ", ")
}

// pgType is a type name as PostgreSQL's grammar reads it: int reads int4, double precision float8.
type pgType struct {
	parts []string // a written schema, then the name
	mods  []string
	array bool
	pct   bool // %type
}

// identity is the type as CreateFunction.Args writes it: its schema where written, but the
// pg_catalog and public a type name may carry, and [] for an array.
func (t pgType) identity() string {
	parts := t.parts
	if len(parts) == 2 && (parts[0] == "pg_catalog" || parts[0] == "public") {
		parts = parts[1:]
	}
	name := strings.Join(parts, ".")
	if t.pct {
		name += "%type"
	}
	if t.array {
		name += "[]"
	}
	return name
}

// last is the type's last name, with its modifier where modifier says, and [] for an array.
func (t pgType) last(modifier bool) string {
	if len(t.parts) == 0 {
		return ""
	}
	name := t.parts[len(t.parts)-1]
	if modifier && len(t.mods) != 0 {
		name += "(" + strings.Join(t.mods, ",") + ")"
	}
	if t.array {
		name += "[]"
	}
	return name
}

// catalog says whether the type is pg_catalog's whatever the search_path: a keyword type, which
// typeAt writes pg_catalog-qualified as the grammar does, or one written so.
func (t pgType) catalog() bool { return len(t.parts) == 2 && t.parts[0] == "pg_catalog" }

// typeAt reads the type name at i, and says where it ends.
func (s *stmt) typeAt(i int) (pgType, int, bool) {
	var t pgType
	system := func(name string, next int) { t.parts, i = []string{"pg_catalog", name}, next }
	modifiers := func() {
		if s.punct(i, "(") {
			end := s.closing(i)
			for _, item := range s.items(i+1, end) {
				var text []string
				for k := item.from; k < item.to; k++ {
					text = append(text, s.sql[s.toks[k].start:s.toks[k].end])
				}
				t.mods = append(t.mods, strings.Join(text, ""))
			}
			i = end + 1
		}
	}
	switch s.word(i) {
	case "double":
		if !s.is(i+1, "precision") {
			return t, i, false
		}
		system("float8", i+2)
	case "int", "integer":
		system("int4", i+1)
	case "smallint":
		system("int2", i+1)
	case "bigint":
		system("int8", i+1)
	case "real":
		system("float4", i+1)
	case "boolean":
		system("bool", i+1)
	case "float":
		system("float8", i+1)
		if s.punct(i, "(") {
			if i+1 < len(s.toks) {
				if precision, err := strconv.Atoi(s.sql[s.toks[i+1].start:s.toks[i+1].end]); err == nil && precision <= 24 {
					t.parts = []string{"pg_catalog", "float4"}
				}
			}
			i = s.closing(i) + 1
		}
	case "decimal", "dec", "numeric":
		system("numeric", i+1)
		modifiers()
	case "national", "character", "char", "nchar":
		j := i
		if s.is(j, "national") {
			j++
		}
		j++
		if s.is(j, "varying") {
			system("varchar", j+1)
			modifiers()
			break
		}
		system("bpchar", j)
		if modifiers(); len(t.mods) == 0 {
			t.mods = []string{"1"}
		}
	case "varchar":
		system("varchar", i+1)
		modifiers()
	case "bit":
		if s.is(i+1, "varying") {
			system("varbit", i+2)
			modifiers()
			break
		}
		system("bit", i+1)
		if modifiers(); len(t.mods) == 0 {
			t.mods = []string{"1"}
		}
	case "timestamp", "time":
		name := s.word(i)
		i++
		modifiers()
		switch {
		case s.is(i, "with", "time", "zone"):
			name += "tz"
			i += 3
		case s.is(i, "without", "time", "zone"):
			i += 3
		}
		t.parts = []string{"pg_catalog", name}
	case "interval":
		i++
		for s.is(i, "year") || s.is(i, "month") || s.is(i, "day") || s.is(i, "hour") || s.is(i, "minute") || s.is(i, "second") || s.is(i, "to") {
			i++
		}
		t.parts = []string{"pg_catalog", "interval"}
		modifiers()
	default:
		n := s.name(i)
		if !n.ok {
			return t, i, false
		}
		t.parts, i = n.parts, n.to
		if len(t.parts) > 2 {
			t.parts = t.parts[len(t.parts)-2:]
		}
		if s.punct(i, "%") && s.is(i+1, "type") {
			t.pct = true
			i += 2
		}
		modifiers()
	}
	for {
		switch {
		case s.punct(i, "["):
			t.array = true
			i = s.closing(i) + 1
			continue
		case s.is(i, "array"):
			t.array = true
			i++
			if s.punct(i, "[") {
				i = s.closing(i) + 1
			}
			continue
		}
		break
	}
	return t, i, true
}

// renamedTo is the name a rename to the name at i gives from: from's schema, the new name.
func (s *stmt) renamedTo(from nameRef, i int) RelationName {
	if p := s.r.placeholderAt(s.toks, i); p != "" {
		return RelationName{Placeholder: p}
	}
	if from.name.Placeholder != "" {
		return RelationName{Name: s.single(i)}
	}
	return RelationName{Schema: from.name.Schema, Name: s.single(i)}
}

// movedTo is the name a set schema to the schema at i gives from: the new schema, the same name.
func (s *stmt) movedTo(from nameRef, i int) RelationName {
	if from.name.Placeholder != "" {
		return from.name
	}
	return nameOfParts([]string{s.single(i), from.name.Name}, s.r.placeholderAt(s.toks, i))
}

func (s *stmt) alter() {
	switch {
	case s.is(1, "table"):
		s.alterTable()
	case s.is(1, "index"):
		s.alterIndex()
	case s.is(1, "view"):
		s.alterRelation(2, true, true)
	case s.is(1, "sequence"):
		s.alterRelation(2, false, true)
	case s.is(1, "materialized", "view"):
		s.alterRelation(3, true, false)
	case s.is(1, "foreign", "table"):
		s.alterRelation(3, true, false)
	case s.is(1, "type"):
		s.alterType()
	case s.is(1, "domain"):
		n := s.name(2)
		switch {
		case s.is(n.to, "rename", "to"):
			s.emit(RenameType{From: n.name, To: s.renamedTo(n, n.to+2)}, s.all())
		case s.is(n.to, "set", "schema"):
			s.emit(RenameType{From: n.name, To: s.movedTo(n, n.to+2)}, s.all())
		default:
			s.emit(AlterDomain{Domain: n.name, refusal: domainRefusal(s.appliedFunctions(n.to, len(s.toks)))}, s.all())
		}
	case s.is(1, "operator", "family"):
		s.functionObject("alter operator family", "alters an operator family, whose operators and support functions an index runs")
	case s.is(1, "operator") && !s.is(2, "class"):
		s.functionObject("alter operator", "alters an operator, which runs its function wherever an expression applies it")
	case s.is(1, "function"), s.is(1, "procedure"), s.is(1, "routine"):
		n := s.name(2)
		next := n.to
		if s.punct(next, "(") {
			next = s.closing(next) + 1
		}
		switch {
		case s.is(next, "rename", "to"):
			s.emit(RenameFunction{Function: n.name, To: s.renamedTo(n, next+2)}, s.all())
		case s.is(next, "set", "schema"):
			s.emit(RenameFunction{Function: n.name, To: s.movedTo(n, next+2)}, s.all())
		case s.is(next, "depends"), s.is(next, "no", "depends"):
			s.unclassified()
		default:
			f := AlterFunction{Function: n.name}
			for j := next; j < len(s.toks); j++ {
				// A routine's reset all removes only its own set options, and the guard admits
				// none of a guarded setting but search_path, so it moves no setting the guard keeps.
				if (s.is(j, "set") || s.is(j, "reset")) && !s.is(j, "reset", "all") {
					f.refusal = cmp.Or(f.refusal, functionSettingRefusal(s.settingAt(j+1)))
				}
			}
			s.emit(f, s.all())
		}
	case s.is(1, "schema"):
		if s.is(3, "rename", "to") {
			s.emit(RenameSchema{Schema: s.single(2), To: s.single(5)}, s.all())
			return
		}
		s.noTable()
	case s.is(1, "trigger"):
		s.onTable(TableRename, 2)
	case s.is(1, "policy"):
		s.onTable(TablePolicy, 2)
	case s.is(1, "user", "mapping"), s.is(1, "system"):
		s.unclassified()
	case s.is(1, "role"), s.is(1, "user"), s.is(1, "group"):
		s.alterRole()
	case s.is(1, "database"):
		s.alterDatabase()
	case s.is(1, "extension"), s.is(1, "default", "privileges"):
		s.noTable()
	case s.word(1) != "" && (s.find(2, "rename", "to") >= 0 || s.find(2, "owner", "to") >= 0):
		s.noTable()
	default:
		s.unclassified()
	}
}

// alterRelation reads an alter view, materialized view, foreign table or sequence whose name may
// begin at i: a rename or a set schema, a rename of a column where columns says the relation has
// them, and else a NoTable where classified says, refused where it alters a relation outside
// public or a temporary one, or an Unclassified.
func (s *stmt) alterRelation(i int, columns, classified bool) {
	if s.is(i, "if", "exists") {
		i += 2
	}
	n := s.name(i)
	switch {
	case !n.ok:
		s.unclassified()
	case s.is(n.to, "rename", "to"):
		s.emit(RenameRelation{Relation: n.name, To: s.renamedTo(n, n.to+2)}, s.all())
	case s.is(n.to, "set", "schema"):
		s.emit(RenameRelation{Relation: n.name, To: s.movedTo(n, n.to+2)}, s.all())
	case columns && s.is(n.to, "rename"):
		s.renameColumn(n, n.to+1)
	case classified:
		s.emit(NoTable{Head: s.head(), refusal: relationRefusal("alters", n.name, false)}, s.all())
	default:
		s.unclassified()
	}
}

// renameColumn reads the rename [column] a to b from i of the relation table.
func (s *stmt) renameColumn(table nameRef, i int) {
	if s.is(i, "column") {
		i++
	}
	s.emit(RenameColumn{Table: table.name, From: s.single(i), To: s.single(i + 2)}, s.all())
}

func (s *stmt) alterTable() {
	i := 2
	if s.is(i, "all", "in") {
		s.unclassified()
		return
	}
	if s.is(i, "if", "exists") {
		i += 2
	}
	if s.is(i, "only") {
		i++
	}
	table := s.name(i)
	if !table.ok {
		s.unclassified()
		return
	}
	next := table.to
	if s.punct(next, "*") {
		next++
	}
	switch {
	case s.is(next, "rename", "to"):
		s.emit(RenameRelation{Relation: table.name, To: s.renamedTo(table, next+2)}, s.all())
	case s.is(next, "rename", "constraint"):
		renamed := TableStatement{Kind: TableRename, Table: table.name, Constraint: s.single(next + 2)}
		if s.is(next+3, "to") {
			renamed.RenamedTo = s.single(next + 4)
		}
		s.emit(renamed, s.all())
	case s.is(next, "rename"):
		s.renameColumn(table, next+1)
	case s.is(next, "set", "schema"):
		s.emit(RenameRelation{Relation: table.name, To: s.movedTo(table, next+2)}, s.all())
	default:
		for _, item := range s.items(next, len(s.toks)) {
			s.subcommand(table, item.from, item.to)
		}
	}
}

// subcommand reads the alter table subcommand from a up to b of table. A subcommand of a form the
// guard admits on a large table is read whole, each token placed in a part of its form, or read
// only in part (ReadInPart).
func (s *stmt) subcommand(table nameRef, a, b int) {
	scope := []span{table.span(), {a, b}}
	t := table.name
	unclassified := func() { s.emit(UnclassifiedAlter{Table: t, Words: s.words(a, b)}, scope, table.span()) }
	// safe emits a subcommand of form, which the reader read up to end.
	safe := func(form, column, constraint string, end int) {
		if !slices.Contains(noBuildSubcommands, form) {
			unclassified()
			return
		}
		s.emit(TableStatement{Kind: TableSafeAlter, Table: t, Column: column, Constraint: constraint, partial: s.unplaced(end, b, form)}, scope)
	}
	switch s.word(a) {
	case "add":
		i := a + 1
		if !s.is(i, "column") && (s.is(i, "constraint") || s.is(i, "check") || s.is(i, "unique") || s.is(i, "primary") ||
			s.is(i, "foreign") || s.is(i, "exclude") && (s.punct(i+1, "(") || s.is(i+1, "using"))) {
			s.addConstraint(table, a, b, safe, unclassified)
			return
		}
		if s.is(i, "column") {
			i++
		}
		if s.is(i, "if", "not", "exists") {
			i += 3
		}
		column, partial, ok := s.columnDefinition(i, b)
		if !ok {
			unclassified()
			return
		}
		s.emit(AddColumn{Table: t, Column: column, partial: partial}, scope, table.span())
	case "drop":
		if s.is(a+1, "constraint") {
			i := a + 2
			if s.is(i, "if", "exists") {
				i += 2
			}
			s.emit(DropConstraint{Table: t, Name: s.single(i)}, scope)
			return
		}
		i := a + 1
		if s.is(i, "column") {
			i++
		}
		if s.is(i, "if", "exists") {
			i += 2
		}
		end := i + 1
		if s.is(end, "restrict") || s.is(end, "cascade") {
			end++
		}
		s.emit(TableStatement{Kind: TableSafeAlter, Table: t, Column: s.single(i), DropsColumn: true, partial: s.unplaced(end, b, "drop column")}, scope)
	case "alter":
		s.alterColumn(table, a, b, safe, unclassified)
	case "validate":
		if s.is(a+1, "constraint") {
			safe("validate constraint", "", s.single(a+2), a+3)
			return
		}
		unclassified()
	case "set":
		switch {
		case s.punct(a+1, "("):
			safe("set (...)", "", "", s.closing(a+1)+1)
		case s.is(a+1, "logged"), s.is(a+1, "unlogged"):
			s.emit(TableRewrite{Table: t, Kind: RewriteSetLogged}, scope, table.span())
		case s.is(a+1, "access", "method"):
			s.emit(TableRewrite{Table: t, Kind: RewriteSetAccessMethod}, scope, table.span())
		default:
			unclassified()
		}
	case "reset":
		if s.punct(a+1, "(") {
			safe("reset (...)", "", "", s.closing(a+1)+1)
			return
		}
		unclassified()
	case "enable", "disable":
		form, j := s.word(a), a+1
		if form == "enable" && (s.is(j, "always") || s.is(j, "replica")) {
			form += " " + s.word(j)
			j++
		}
		switch {
		case s.is(j, "trigger"), s.is(j, "rule"):
			safe(form+" "+s.word(j), "", "", j+2)
		case j == a+1 && s.is(j, "row", "level", "security"):
			safe(form+" row level security", "", "", j+3)
		default:
			unclassified()
		}
	case "force", "no", "owner", "replica":
		switch {
		case s.is(a, "force", "row", "level", "security"):
			safe("force row level security", "", "", a+4)
		case s.is(a, "no", "force", "row", "level", "security"):
			safe("no force row level security", "", "", a+5)
		case s.is(a, "owner", "to"):
			safe("owner to", "", "", a+3)
		case s.is(a, "replica", "identity", "using", "index"):
			safe("replica identity", "", "", a+5)
		case s.is(a, "replica", "identity"):
			safe("replica identity", "", "", a+3)
		default:
			unclassified()
		}
	case "detach":
		if partition := s.name(a + 2); s.is(a+1, "partition") && partition.ok {
			end := partition.to
			if s.is(end, "concurrently") || s.is(end, "finalize") {
				end++
			}
			s.emit(TableStatement{Kind: TableSafeAlter, Table: t, Detached: partition.name, partial: s.unplaced(end, b, "detach partition")}, scope)
			return
		}
		unclassified()
	case "attach":
		if s.is(a+1, "partition") {
			partition := s.name(a + 2)
			st := AttachPartition{Table: t, Partition: partition.name}
			end, ok := s.partitionBound(partition.to)
			if s.is(partition.to, "default") {
				end, ok = partition.to+1, true
			}
			if !ok {
				end = partition.to
			}
			st.partial = s.unplaced(end, b, "attach partition")
			s.emit(st, scope, table.span(), span{partition.to, end})
			return
		}
		unclassified()
	case "inherit":
		if parent := s.name(a + 1); parent.ok {
			s.emit(UnclassifiedAlter{Table: t, Words: s.words(a, b), Inherits: parent.name}, scope, table.span())
			return
		}
		unclassified()
	default:
		unclassified()
	}
}

// unplaced is why the reader read a form whose tokens run up to b only up to end, or "".
func (s *stmt) unplaced(end, b int, form string) string {
	if end >= b {
		return ""
	}
	return "a token of " + form + " the reader does not place: " + s.words(end, end+1)
}

// addConstraint reads an add [constraint n] check | foreign key | unique | primary key | exclude
// subcommand from a up to b of table, or an add constraint n whose whole constraint a template's
// placeholder stands for.
func (s *stmt) addConstraint(table nameRef, a, b int, safe func(form, column, constraint string, end int), unclassified func()) {
	scope := []span{table.span(), {a, b}}
	i, name := a+1, ""
	if s.is(i, "constraint") {
		name = s.single(i + 1)
		i += 2
	}
	switch placeholder := s.r.placeholderAt(s.toks, i); {
	case placeholder != "" && name != "":
		named := cmp.Or(s.r.placeholderAt(s.toks, i-1), name)
		s.emit(PlaceholderConstraint{Table: table.name, Name: named, Placeholder: placeholder}, scope, table.span(), span{i - 1, i + 1})
	case s.is(i, "check") && s.punct(i+1, "("):
		i = s.closing(i+1) + 1
		if s.is(i, "no", "inherit") {
			i += 2
		}
		safe("add check", "", name, s.constraintAttributes(i))
	case s.is(i, "foreign", "key") && s.punct(i+2, "("):
		i = s.closing(i+2) + 1
		if !s.is(i, "references") {
			safe("add foreign key", "", name, i)
			return
		}
		safe("add foreign key", "", name, s.constraintAttributes(s.references(i)))
	case s.is(i, "unique"), s.is(i, "primary", "key"):
		form, kind, j := "add unique using index", ConstraintUnique, i+1
		if s.is(i, "primary") {
			form, kind, j = "add primary key using index", ConstraintPrimaryKey, i+2
		}
		if s.is(j, "nulls", "not", "distinct") {
			j += 3
		} else if s.is(j, "nulls", "distinct") {
			j += 2
		}
		if s.is(j, "using", "index") {
			safe(form, "", name, s.constraintAttributes(s.name(j+2).to))
			return
		}
		s.emit(AddIndexConstraint{Table: table.name, Kind: kind, Name: name}, scope, table.span())
	case s.is(i, "exclude"):
		s.emit(AddIndexConstraint{Table: table.name, Kind: ConstraintExclusion, Name: name}, scope, table.span())
	default:
		unclassified()
	}
}

// references reads a references t [(columns)] [match …] [on delete | update action …] from i, and
// gives where it ends.
func (s *stmt) references(i int) int {
	if i = s.name(i + 1).to; s.punct(i, "(") {
		i = s.closing(i) + 1
	}
	if s.is(i, "match") {
		i += 2
	}
	for s.is(i, "on", "delete") || s.is(i, "on", "update") {
		switch i += 2; {
		case s.is(i, "no", "action"):
			i += 2
		case s.is(i, "restrict"), s.is(i, "cascade"):
			i++
		case s.is(i, "set", "null"), s.is(i, "set", "default"):
			if i += 2; s.punct(i, "(") {
				i = s.closing(i) + 1
			}
		}
	}
	return i
}

// constraintAttributes reads a constraint's [not] deferrable, initially deferred | immediate,
// [not] enforced and not valid from i, and gives where they end.
func (s *stmt) constraintAttributes(i int) int {
	for {
		switch {
		case s.is(i, "deferrable"), s.is(i, "enforced"):
			i++
		case s.is(i, "not", "deferrable"), s.is(i, "not", "enforced"), s.is(i, "not", "valid"),
			s.is(i, "initially", "deferred"), s.is(i, "initially", "immediate"):
			i += 2
		default:
			return i
		}
	}
}

// alterColumn reads an alter [column] c … subcommand from a up to b of table.
func (s *stmt) alterColumn(table nameRef, a, b int, safe func(form, column, constraint string, end int), unclassified func()) {
	scope := []span{table.span(), {a, b}}
	if s.is(a+1, "constraint") {
		unclassified()
		return
	}
	i := a + 1
	if s.is(i, "column") {
		i++
	}
	column := s.single(i)
	i++
	switch {
	case s.is(i, "type"), s.is(i, "set", "data", "type"):
		if s.is(i, "set") {
			i += 2
		}
		typ, next, ok := s.typeAt(i + 1)
		if !ok {
			unclassified()
			return
		}
		st := AlterColumnType{Table: table.name, Column: column, Type: typ.last(true)}
		if s.is(next, "collate") {
			collation := s.name(next + 1)
			if collation.ok {
				st.Collate = collation.parts[len(collation.parts)-1]
				next = collation.to
			}
		}
		if st.Using = s.is(next, "using"); st.Using {
			next = b
		}
		st.partial = s.unplaced(next, b, "alter column … type")
		s.emit(st, scope, table.span())
	case s.is(i, "set", "default"):
		safe("alter column set default", column, "", b)
	case s.is(i, "drop", "default"), s.is(i, "set", "not", "null"), s.is(i, "drop", "not", "null"):
		form := "alter column " + s.word(i) + " not null"
		end := i + 3
		if s.is(i+1, "default") {
			form, end = "alter column drop default", i+2
		}
		safe(form, column, "", end)
	case s.is(i, "set", "statistics"), s.is(i, "set", "storage"), s.is(i, "set", "compression"):
		end := i + 3
		if s.punct(i+2, "-") {
			end++
		}
		safe("alter column set "+s.word(i+1), column, "", end)
	case s.is(i, "drop", "identity"), s.is(i, "drop", "expression"):
		end := i + 2
		if s.is(end, "if", "exists") {
			end += 2
		}
		safe("alter column drop "+s.word(i+1), column, "", end)
	case s.is(i, "add", "generated"):
		end := i + 2
		if s.is(end, "always") {
			end++
		} else if s.is(end, "by", "default") {
			end += 2
		}
		if s.is(end, "as", "identity") {
			if end += 2; s.punct(end, "(") {
				end = s.closing(end) + 1
			}
		}
		safe("alter column add generated as identity", column, "", end)
	case s.is(i, "set", "expression"):
		s.emit(TableRewrite{Table: table.name, Kind: RewriteSetExpression}, scope, table.span())
	case s.is(i, "set", "generated"), s.is(i, "restart"):
		// Each option of the identity's list must be set generated or restart: a sequence option is
		// not on the closed list.
		form, end := "alter column set generated", i
		if s.is(i, "restart") {
			form = "alter column restart"
		}
		for end < b {
			switch {
			case s.is(end, "set", "generated", "always"):
				end += 3
			case s.is(end, "set", "generated", "by", "default"):
				end += 4
			case s.is(end, "restart", "with") && end+2 < b && s.toks[end+2].kind == sqlNumber:
				end += 3
			case s.is(end, "restart") && end+1 < b && s.toks[end+1].kind == sqlNumber:
				end += 2
			case s.is(end, "restart"):
				end++
			case s.is(end, "set"):
				unclassified()
				return
			default:
				safe(form, column, "", end)
				return
			}
		}
		safe(form, column, "", end)
	default:
		unclassified()
	}
}

// columnDefinition reads an added column's definition from i up to b: its name, its type, its
// storage, compression and options, and each constraint, its default the whole b_expr
// PostgreSQL's grammar reads (bExpr). It gives the column, why it read the definition only in part
// where a token is placed in no part, and false where no name and type begin it.
func (s *stmt) columnDefinition(i, b int) (AddedColumn, string, bool) {
	column := AddedColumn{Name: s.single(i)}
	typ, next, ok := s.typeAt(i + 1)
	if column.Name == "" || !ok {
		return column, "", false
	}
	column.Type, column.Catalog = typ.last(false), typ.catalog()
	i = next
	if s.is(i, "storage") {
		i += 2
	}
	if s.is(i, "compression") {
		i += 2
	}
	if s.is(i, "options") && s.punct(i+1, "(") {
		i = s.closing(i+1) + 1
	}
	for i < b {
		if s.is(i, "constraint") {
			i += 2
		}
		switch {
		case s.is(i, "not", "null"), s.is(i, "null"):
			if s.is(i, "not") {
				i++
			}
			if i++; s.is(i, "no", "inherit") {
				i += 2
			}
		case s.is(i, "check") && s.punct(i+1, "("):
			if i = s.closing(i+1) + 1; s.is(i, "no", "inherit") {
				i += 2
			}
		case s.is(i, "default"):
			end, ok := s.bExpr(i+1, b)
			if !ok {
				return column, "a default the reader does not read whole", true
			}
			column.DefaultCalls = append(column.DefaultCalls, s.defaultCalls(i+1, end)...)
			i = end
		case s.is(i, "generated", "always", "as"), s.is(i, "generated", "by", "default", "as"):
			if i += 3; s.is(i-1, "default") {
				i++
			}
			switch {
			case s.is(i, "identity"):
				column.Identity = true
				if i++; s.punct(i, "(") {
					i = s.closing(i) + 1
				}
			case s.punct(i, "("):
				column.StoredGenerated = true
				if i = s.closing(i) + 1; s.is(i, "stored") || s.is(i, "virtual") {
					i++
				}
			default:
				return column, s.unplaced(i, b, "a generated column"), true
			}
		case s.is(i, "unique"), s.is(i, "primary", "key"):
			if s.is(i, "unique") {
				column.Unique = true
				i++
			} else {
				column.PrimaryKey = true
				i += 2
			}
			if s.is(i, "nulls", "not", "distinct") {
				i += 3
			} else if s.is(i, "nulls", "distinct") {
				i += 2
			}
			if s.is(i, "with") && s.punct(i+1, "(") {
				i = s.closing(i+1) + 1
			}
			if s.is(i, "using", "index", "tablespace") {
				i = s.name(i + 3).to
			}
		case s.is(i, "references"):
			i = s.references(i)
		case s.is(i, "collate"):
			i = s.name(i + 1).to
		default:
			if end := s.constraintAttributes(i); end > i {
				i = end
				continue
			}
			return column, s.unplaced(i, b, "a column's definition"), true
		}
	}
	return column, "", true
}

// bExpr reads the b_expr from i, the expression PostgreSQL's grammar takes as a column's default,
// up to b: operands joined by operators and is [not] distinct from, each with its casts and
// subscripts. It gives where it ends, and false where an operand it does not read stands.
func (s *stmt) bExpr(i, b int) (int, bool) {
	i, ok := s.bOperand(i, b)
	for ok && i < b {
		switch {
		case s.is(i, "is", "distinct", "from"):
			i, ok = s.bOperand(i+3, b)
		case s.is(i, "is", "not", "distinct", "from"):
			i, ok = s.bOperand(i+4, b)
		case s.is(i, "is", "document"):
			i += 2
		case s.is(i, "is", "not", "document"):
			i += 3
		case s.is(i, "operator") && s.punct(i+1, "("):
			i, ok = s.bOperand(s.closing(i+1)+1, b)
		case s.operator(i):
			i, ok = s.bOperand(i+1, b)
		default:
			return i, true
		}
	}
	return i, ok
}

// operator says whether tokens[i] is an operator: punctuation but parentheses, brackets, a comma,
// a semicolon, a dot and a cast.
func (s *stmt) operator(i int) bool {
	if i >= len(s.toks) || s.toks[i].kind != sqlOther {
		return false
	}
	switch s.sql[s.toks[i].start:s.toks[i].end] {
	case "(", ")", "[", "]", ",", ";", ".", "::", ":":
		return false
	}
	return true
}

// bConstants are the words a b_expr's operand may be: constants and the SQL value functions.
var bConstants = map[string]bool{
	"true": true, "false": true, "null": true, "current_date": true, "current_time": true, "current_timestamp": true,
	"localtime": true, "localtimestamp": true, "current_user": true, "current_role": true, "session_user": true,
	"user": true, "current_catalog": true, "current_schema": true, "system_user": true,
}

// bOperand reads one operand of a b_expr from i: its prefix operators, then a literal, a parameter,
// a parenthesised expression, a case … end, an array, a row, a cast, an exists, a constant, a
// typed literal, or a name or a call, then its casts, subscripts and fields.
func (s *stmt) bOperand(i, b int) (int, bool) {
	for s.operator(i) {
		i++
	}
	if i >= b {
		return i, false
	}
	switch word := s.word(i); {
	case s.toks[i].kind == sqlString, s.toks[i].kind == sqlDollarString, s.toks[i].kind == sqlUnicodeEscape,
		s.toks[i].kind == sqlNumber, s.toks[i].kind == sqlParam:
		i++
	case s.punct(i, "("):
		i = s.closing(i) + 1
	case word == "case":
		depth := 0
		for ; i < b; i++ {
			switch s.word(i) {
			case "case":
				depth++
			case "end":
				depth--
			}
			if depth == 0 {
				break
			}
		}
		i++
	case word == "array" && (s.punct(i+1, "[") || s.punct(i+1, "(")), (word == "row" || word == "cast" || word == "exists") && s.punct(i+1, "("):
		i = s.closing(i+1) + 1
	case bConstants[word]:
		if i++; s.punct(i, "(") && word != "true" && word != "false" && word != "null" {
			i = s.closing(i) + 1
		}
	case s.toks[i].kind == sqlWord && reservedKeywords[word]:
		return i, false
	default:
		if typ, next, ok := s.typeAt(i); ok && next < b && s.toks[next].kind == sqlString && !typ.array {
			i = next + 1
			if typ.last(false) == "interval" {
				for s.is(i, "year") || s.is(i, "month") || s.is(i, "day") || s.is(i, "hour") || s.is(i, "minute") || s.is(i, "second") || s.is(i, "to") {
					i++
				}
				if s.punct(i, "(") {
					i = s.closing(i) + 1
				}
			}
			break
		}
		n := s.name(i)
		if !n.ok {
			return i, false
		}
		if i = n.to; s.punct(i, "(") {
			i = s.closing(i) + 1
			if s.is(i, "within", "group") && s.punct(i+2, "(") {
				i = s.closing(i+2) + 1
			}
			if s.is(i, "filter") && s.punct(i+1, "(") {
				i = s.closing(i+1) + 1
			}
			if s.is(i, "over") {
				if i++; s.punct(i, "(") {
					i = s.closing(i) + 1
				} else {
					i++
				}
			}
		}
	}
	for i < b {
		switch {
		case s.punct(i, "::"):
			_, next, ok := s.typeAt(i + 1)
			if !ok {
				return i, false
			}
			i = next
		case s.punct(i, "["):
			i = s.closing(i) + 1
		case s.punct(i, ".") && i+1 < b && (isNamePart(s.toks[i+1].kind) || s.punct(i+1, "*")):
			i += 2
		default:
			return i, true
		}
	}
	return i, true
}

// syntaxCalls are the names followed by "(" that PostgreSQL's grammar reads as syntax rather than
// as a call of a function by its name: an expression of its own (coalesce, greatest, exists, …), a
// call it marks as SQL syntax (extract, position, trim, …), or an operator(…), which names an
// operator.
var syntaxCalls = map[string]bool{
	"coalesce": true, "nullif": true, "greatest": true, "least": true, "exists": true, "extract": true,
	"position": true, "trim": true, "normalize": true, "grouping": true, "row": true, "collation": true,
	"xmlconcat": true, "xmlelement": true, "xmlexists": true, "xmlforest": true, "xmlparse": true, "xmlpi": true,
	"xmlroot": true, "xmlserialize": true, "json_object": true, "json_array": true, "json_objectagg": true,
	"json_arrayagg": true, "json_scalar": true, "json_serialize": true, "json_query": true, "json_value": true,
	"json_exists": true, "json_table": true, "json": true, "merge_action": true, "operator": true,
}

// defaultCalls is each function a column's default, from up to to, calls, lower case and
// unqualified, in the order written: a name followed by "(" but a reserved word, a type's name
// (after :: or a cast's as, or a typed literal's, whose parentheses a string follows) and syntax
// (syntaxCalls, and substring or overlay written with from, for, similar or placing).
func (s *stmt) defaultCalls(from, to int) []string {
	var calls []string
	for i := from; i < to; i++ {
		if !isNamePart(s.toks[i].kind) || s.punct(i-1, ".") {
			continue
		}
		n := s.name(i)
		if n.to < to && s.punct(n.to, "(") {
			name := strings.ToLower(n.parts[len(n.parts)-1])
			keyword := len(n.parts) == 1 && s.toks[i].kind == sqlWord
			syntax := keyword && (reservedKeywords[name] || syntaxCalls[name])
			end := s.closing(n.to)
			if keyword && (name == "substring" || name == "overlay") {
				for _, word := range []string{"from", "for", "similar", "placing"} {
					if k := s.find(n.to+1, word); k >= 0 && k < end {
						syntax = true
					}
				}
			}
			typed := end+1 < len(s.toks) && s.toks[end+1].kind == sqlString
			if !syntax && !typed && !s.punct(i-1, "::") && !s.is(i-1, "as") {
				calls = append(calls, name)
			}
		}
		i = n.to - 1
	}
	return calls
}

// appliedFunctions is each function the expression from up to to, a domain's check or default,
// applies outside pg_catalog or among queryFunctions, as domainRefusal writes it: by a call
// (defaultCalls); by an operator, bare or written operator(…), of a name pg_catalog holds no
// operator of, or written with another schema; and by a cast, written :: or with an as, or as a
// typed literal, to a type pg_catalog does not hold, whose input and cast functions are that type's
// own. No migration defines an operator or a cast (functionObjectRefusal), so an operator of a
// name pg_catalog holds and a cast to a type of pg_catalog apply pg_catalog's functions; a type
// the reader cannot read counts as one pg_catalog does not hold.
func (s *stmt) appliedFunctions(from, to int) []string {
	var applied []string
	for _, call := range s.defaultCalls(from, to) {
		if !catalogFunctionNames[call] || queryFunctions[call] {
			applied = append(applied, "calls "+call+", a function outside pg_catalog or one that runs a query or reads a relation given to it")
		}
	}
	// castTo reads the type of a cast at at, and says where it ends.
	castTo := func(at int) int {
		t, end, ok := s.typeAt(at)
		switch {
		case !ok:
			applied = append(applied, "casts to a type the reader cannot read, so it may be a type outside pg_catalog, whose input and cast functions are its own")
			return at
		case !t.catalog() && (len(t.parts) != 1 || !catalogTypeNames[t.parts[0]]):
			applied = append(applied, "casts to "+strings.Join(t.parts, ".")+", a type pg_catalog does not hold, whose input and cast functions are its own")
		}
		return end
	}
	for i := from; i < to; i++ {
		switch kind := s.toks[i].kind; {
		case s.is(i, "operator") && s.punct(i+1, "("):
			end := s.closing(i + 1)
			symbol, schema := s.sql[s.toks[end-1].start:s.toks[end-1].end], ""
			if end-3 > i+1 && s.punct(end-2, ".") {
				schema = s.single(end - 3)
			}
			if schema != "" && schema != "pg_catalog" || schema == "" && !catalogOperator(symbol) {
				applied = append(applied, "applies the operator "+strings.TrimPrefix(schema+"."+symbol, ".")+", which pg_catalog does not hold")
			}
			i = end
		case s.punct(i, "::"), s.is(i, "as"):
			i = castTo(i+1) - 1
		case s.operator(i) && !s.punct(i, "=>") && !s.punct(i, ":="):
			if symbol := s.sql[s.toks[i].start:s.toks[i].end]; !catalogOperator(symbol) {
				applied = append(applied, "applies the operator "+symbol+", which pg_catalog does not hold")
			}
		case isNamePart(kind) && !s.punct(i-1, ".") && !s.juxtaposed(i) && !(kind == sqlWord && reservedKeywords[s.word(i)]):
			if t, end, ok := s.typeAt(i); ok && !t.array && end < to && (s.toks[end].kind == sqlString || s.toks[end].kind == sqlDollarString || s.toks[end].kind == sqlUnicodeEscape) {
				i = castTo(i) - 1
			}
		}
	}
	return applied
}

// catalogOperator says whether pg_catalog holds an operator named symbol; PostgreSQL's lexer reads
// != as <>.
func catalogOperator(symbol string) bool { return symbol == "!=" || catalogOperatorNames[symbol] }

func (s *stmt) alterIndex() {
	i := 2
	if s.is(i, "all", "in") {
		s.unclassified()
		return
	}
	if s.is(i, "if", "exists") {
		i += 2
	}
	index := s.name(i)
	switch {
	case !index.ok:
		s.unclassified()
	case s.is(index.to, "rename", "to"):
		s.emit(RenameRelation{Relation: index.name, To: s.renamedTo(index, index.to+2)}, s.all())
	case s.is(index.to, "set", "schema"):
		s.emit(RenameRelation{Relation: index.name, To: s.movedTo(index, index.to+2)}, s.all())
	case s.is(index.to, "depends"), s.is(index.to, "no", "depends"):
		s.unclassified()
	default:
		items := s.items(index.to, len(s.toks))
		setOnly := len(items) != 0
		for _, item := range items {
			if !(s.is(item.from, "set") || s.is(item.from, "reset")) || !s.punct(item.from+1, "(") {
				setOnly = false
			}
		}
		if !setOnly {
			s.emit(AlterIndexOther{Index: index.name}, s.all(), index.span())
			return
		}
		s.emit(TableStatement{Kind: TableAlterIndexSet, Table: index.name}, s.all())
	}
}

func (s *stmt) alterType() {
	n := s.name(2)
	switch {
	case !n.ok:
		s.unclassified()
	case s.is(n.to, "rename", "to"):
		s.emit(RenameType{From: n.name, To: s.renamedTo(n, n.to+2)}, s.all())
	case s.is(n.to, "set", "schema"):
		s.emit(RenameType{From: n.name, To: s.movedTo(n, n.to+2)}, s.all())
	case s.is(n.to, "rename", "attribute"):
		s.emit(AlterTypeAttribute{Type: n.name}, s.all())
	case s.is(n.to, "owner", "to"), s.is(n.to, "add", "value"), s.is(n.to, "rename", "value"):
		s.noTable()
	default:
		for _, item := range s.items(n.to, len(s.toks)) {
			if s.is(item.from+1, "attribute") && (s.is(item.from, "add") || s.is(item.from, "drop") || s.is(item.from, "alter")) {
				s.emit(AlterTypeAttribute{Type: n.name}, s.all())
				return
			}
		}
		s.unclassified()
	}
}

// names reads the comma-separated names from i, after an optional if exists, each perhaps
// followed by an argument list or a column list.
func (s *stmt) names(i int) []nameRef {
	if s.is(i, "if", "exists") {
		i += 2
	}
	var names []nameRef
	for {
		n := s.name(i)
		if !n.ok {
			return names
		}
		names = append(names, n)
		i = n.to
		if s.punct(i, "(") {
			i = s.closing(i) + 1
		}
		if !s.punct(i, ",") {
			return names
		}
		i++
	}
}

// dropOthers are the drop object words of a NoTable that keeps no names (DropOther).
var dropOthers = []string{
	"rule", "cast", "operator", "collation", "conversion", "statistics", "text", "access", "event", "foreign",
	"server", "publication", "transform", "language", "procedural",
}

func (s *stmt) drop() {
	switch {
	case s.is(1, "index"):
		i := 2
		if s.is(i, "concurrently") {
			i++
		}
		st := IndexDropStatement{}
		var allowed []span
		for _, n := range s.names(i) {
			st.Indexes = append(st.Indexes, n.name)
			allowed = append(allowed, n.span())
		}
		s.emit(st, s.all(), allowed...)
		return
	case s.is(1, "trigger"):
		s.onTable(TableDropTrigger, 2)
		return
	case s.is(1, "policy"):
		s.onTable(TablePolicy, 2)
		return
	case s.is(1, "domain"):
		for _, n := range s.names(2) {
			s.emit(AlterDomain{Domain: n.name}, s.all())
		}
		return
	}
	for words, kind := range dropKinds {
		if fields := strings.Fields(words); s.is(1, fields...) {
			st := NoTable{Head: s.head(), DropKind: kind}
			for _, n := range s.names(1 + len(fields)) {
				st.Dropped = append(st.Dropped, n.name)
			}
			s.emit(st, s.all())
			return
		}
	}
	if slices.Contains(dropOthers, s.word(1)) {
		s.emit(NoTable{Head: s.head(), DropKind: DropOther}, s.all())
		return
	}
	s.unclassified()
}

// do reads a do block: its body, written as a string literal the reader decodes, in language
// plpgsql or sql, as a body's; any other, and a body a plain string of which holds a backslash
// right before a quote (backslashBeforeQuote), is DynamicSQL. Only a PL/pgSQL body in a dollar
// quote places its statements (bodyOffset), since the runner writes a measure in PL/pgSQL.
func (s *stmt) do() error {
	language, body := "plpgsql", -1
	for i := 1; i < len(s.toks); i++ {
		switch {
		case s.is(i, "language") && i+1 < len(s.toks):
			language = s.languageAt(i + 1)
			i++
		case body < 0 && (s.toks[i].kind == sqlString || s.toks[i].kind == sqlDollarString || s.toks[i].kind == sqlUnicodeEscape):
			body = i
		default:
			s.r.statements = append(s.r.statements, DynamicSQL{})
			return nil
		}
	}
	if body < 0 {
		s.r.statements = append(s.r.statements, DynamicSQL{})
		return nil
	}
	value, ok := literalValue(s.sql, s.toks[body])
	offset := -1
	if language == "plpgsql" {
		offset = s.r.bodyOffset(s.sql, s.toks[body])
	}
	return s.r.body(false, offset, func() error {
		switch {
		case language != "plpgsql" && language != "sql":
			s.r.statements = append(s.r.statements, DynamicSQL{why: dynamicLanguage})
		case !ok:
			s.r.statements = append(s.r.statements, DynamicSQL{why: dynamicEscape})
		case backslashBeforeQuote(value):
			s.r.statements = append(s.r.statements, DynamicSQL{why: dynamicBackslash})
		case language == "plpgsql":
			return s.r.readPlpgsql(value)
		default:
			return s.r.readSQL(value)
		}
		return nil
	})
}

// eachTable reads the comma-separated tables from i of a truncate or a lock, each perhaps after
// only or followed by *.
func (s *stmt) eachTable(i int, read func(nameRef)) {
	for {
		if s.is(i, "only") {
			i++
		}
		n := s.name(i)
		if !n.ok {
			return
		}
		read(n)
		i = n.to
		if s.punct(i, "*") {
			i++
		}
		if !s.punct(i, ",") {
			return
		}
		i++
	}
}

func (s *stmt) truncate() {
	i := 1
	if s.is(i, "table") {
		i++
	}
	s.eachTable(i, func(n nameRef) { s.emit(Truncate{Table: n.name}, s.all()) })
}

func (s *stmt) lock() {
	i := 1
	if s.is(i, "table") {
		i++
	}
	s.eachTable(i, func(n nameRef) { s.emit(TableStatement{Kind: TableLock, Table: n.name}, s.all()) })
}

func (s *stmt) reindex() {
	i := 1
	if s.punct(i, "(") {
		i = s.closing(i) + 1
	}
	kind := s.word(i)
	i++
	if s.is(i, "concurrently") {
		i++
	}
	n := s.name(i)
	switch {
	case n.ok && kind == "table":
		s.emit(ReindexTable{Table: n.name}, s.all(), n.span())
	case n.ok && kind == "index":
		s.emit(ReindexIndex{Index: n.name}, s.all(), n.span())
	default:
		s.unclassified()
	}
}

func (s *stmt) cluster() {
	i := 1
	if s.punct(i, "(") {
		i = s.closing(i) + 1
	} else if s.is(i, "verbose") {
		i++
	}
	table := s.name(i)
	if !table.ok {
		s.unclassified()
		return
	}
	if s.is(table.to, "on") {
		table = s.name(table.to + 1)
	}
	s.emit(ClusterTable{Table: table.name}, s.all(), table.span())
}

func (s *stmt) analyze() {
	i := 1
	if s.punct(i, "(") {
		i = s.closing(i) + 1
	} else if s.is(i, "verbose") {
		i++
	}
	if i >= len(s.toks) {
		s.emit(TableStatement{Kind: TableAnalyze}, s.all())
		return
	}
	for _, n := range s.names(i) {
		s.emit(TableStatement{Kind: TableAnalyze, Table: n.name}, s.all())
	}
}

func (s *stmt) comment() {
	st := TableStatement{Kind: TableComment}
	switch {
	case s.is(1, "on", "table"):
		st.Table = s.name(3).name
	case s.is(1, "on", "column"):
		if n := s.name(3); len(n.parts) > 1 {
			st.Table, st.Column = nameOfParts(n.parts[:len(n.parts)-1], n.name.Placeholder), n.parts[len(n.parts)-1]
		}
	}
	s.emit(st, s.all())
}

// grantObjects are the words after a grant's on that name objects other than tables.
var grantObjects = map[string]bool{
	"sequence": true, "database": true, "domain": true, "foreign": true, "function": true, "procedure": true,
	"routine": true, "language": true, "large": true, "parameter": true, "schema": true, "tablespace": true,
	"type": true, "all": true,
}

func (s *stmt) grant() {
	kind := TableGrant
	if s.is(0, "revoke") {
		kind = TableRevoke
	}
	on := s.find(1, "on")
	if on < 0 {
		s.emit(NoTable{Head: s.head(), role: true}, s.all())
		return
	}
	i := on + 1
	switch {
	case s.is(i, "table"):
		i++
	case grantObjects[s.word(i)]:
		s.emit(TableStatement{Kind: kind}, s.all())
		return
	}
	for _, n := range s.names(i) {
		s.emit(TableStatement{Kind: kind, Table: n.name}, s.all())
	}
}

// plBody reads a PL/pgSQL body, statement by statement, as PL/pgSQL's grammar splits it: a
// statement's head is the body's first token or the token after a semicolon, or after begin, then,
// else, loop or a label, and never a then or an else inside a statement, which runs to its
// semicolon, nor inside an SQL case … end of a condition.
type plBody struct {
	r    *statementReader
	sql  string
	toks []sqlToken
	at   int
	skip map[int]bool
	// cursors holds the body's cursor variables, which a for loop over one reads no query of.
	cursors map[string]bool
	// executes holds each execute keyword the reader read: one that runs dynamic SQL, a trigger's
	// execute function and a grant's execute privilege.
	executes map[int]bool
	// scopes holds the names each enclosing block or for loop declares, innermost last, each true
	// where its declaration names an integer type (integerTypes).
	scopes []map[string]bool
}

// plTerminators are the words that end a list of statements where a statement's head would go.
var plTerminators = map[string]bool{"end": true, "elsif": true, "elseif": true, "else": true, "when": true, "exception": true}

// plSimple are the heads of the PL/pgSQL statements that run no SQL statement: their expressions
// are read for calls alone.
var plSimple = map[string]bool{
	"exit": true, "continue": true, "raise": true, "assert": true, "get": true, "fetch": true, "move": true,
	"close": true, "null": true, "commit": true, "rollback": true,
}

// integerTypes are the keyword types a declaration names an integer by. A keyword always names
// pg_catalog's type, where a name such as int4 can name a type, a domain or a relation's row type
// of any schema, a temporary one included, whose text a %s writes as raw SQL.
var integerTypes = map[string]bool{"smallint": true, "integer": true, "int": true, "bigint": true}

func (r *statementReader) readPlpgsql(body string) error {
	tokens, err := significantTokens(body)
	if err != nil {
		return err
	}
	p := &plBody{r: r, sql: body, toks: tokens, skip: map[int]bool{}, cursors: map[string]bool{}, executes: map[int]bool{}}
	if err := p.statements(); err != nil {
		return err
	}
	if p.at < len(p.toks) {
		return p.refusal("a statement")
	}
	for i := range p.toks {
		if p.word(i) == "execute" && !p.executes[i] {
			r.statements = append(r.statements, DynamicSQL{})
		}
	}
	r.collectCalls(body, tokens, p.skip)
	r.settingCalls(body, tokens, p.skip)
	r.settle(-1)
	return nil
}

// query reads the static query from up to to of the body as the DML it is.
func (p *plBody) query(from, to int) {
	(&stmt{r: p.r, sql: p.sql, toks: p.toks[from:to], base: from, pl: true}).dml()
}

func (p *plBody) word(i int) string             { return wordAt(p.sql, p.toks, i) }
func (p *plBody) punct(i int, mark string) bool { return punctAt(p.sql, p.toks, i, mark) }

func (p *plBody) is(i int, words ...string) bool {
	for k, word := range words {
		if p.word(i+k) != word {
			return false
		}
	}
	return true
}

// refusal is the error of a body whose structure has another token, or none, where want goes.
func (p *plBody) refusal(want string) error {
	found := "its end"
	if p.at < len(p.toks) {
		found = fmt.Sprintf("%q", p.sql[p.toks[p.at].start:p.toks[p.at].end])
	}
	return fmt.Errorf("the reader cannot follow the PL/pgSQL body whose first line is %q: it has %s where %s goes", firstLine(p.sql), found, want)
}

// expect reads the words words at the reader's token.
func (p *plBody) expect(words ...string) error {
	if !p.is(p.at, words...) {
		return p.refusal(strings.Join(words, " "))
	}
	p.at += len(words)
	return nil
}

// endOf is the index of the first token from from, outside parentheses, brackets and an SQL case …
// end, that is one of words or a semicolon, or len(p.toks).
func (p *plBody) endOf(from int, words ...string) int {
	depth, cases := 0, 0
	for i := from; i < len(p.toks); i++ {
		switch {
		case p.punct(i, "("), p.punct(i, "["):
			depth++
		case p.punct(i, ")"), p.punct(i, "]"):
			depth--
		case depth != 0:
		case p.punct(i, ";"):
			return i
		case p.word(i) == "case":
			cases++
		case p.word(i) == "end" && cases > 0:
			cases--
		case cases == 0 && slices.Contains(words, p.word(i)):
			return i
		}
	}
	return len(p.toks)
}

// until moves the reader to the first of words that ends the expression it is at (endOf).
func (p *plBody) until(words ...string) error {
	end := p.endOf(p.at, words...)
	if end == len(p.toks) || !slices.Contains(words, p.word(end)) {
		p.at = end
		return p.refusal(strings.Join(words, " or "))
	}
	p.at = end
	return nil
}

// skipStatement moves the reader past the semicolon that ends its statement.
func (p *plBody) skipStatement() {
	p.at = p.endOf(p.at) + 1
}

// statements reads statements up to one of plTerminators or the body's end.
func (p *plBody) statements() error {
	for p.at < len(p.toks) && !plTerminators[p.word(p.at)] {
		if err := p.statement(); err != nil {
			return err
		}
	}
	return nil
}

// statement reads the statement at the reader's token, its label included, which belongs to the
// block or loop after it, so the statement's place (Placed.At) is the label's.
func (p *plBody) statement() error {
	defer p.r.reading(p.r.statementAt(p.toks[p.at].start))()
	if p.punct(p.at, "<<") {
		for p.at < len(p.toks) && !p.punct(p.at, ">>") {
			p.at++
		}
		p.at++
		if p.at >= len(p.toks) || plTerminators[p.word(p.at)] {
			return nil
		}
	}
	head := p.word(p.at)
	switch {
	case p.punct(p.at, ";"):
		p.at++
	case head == "declare":
		return p.block(p.declarations())
	case head == "begin":
		return p.block(nil)
	case head == "if":
		return p.ifStatement()
	case head == "case":
		return p.caseStatement()
	case head == "loop":
		p.at++
		return p.loopBody()
	case head == "while", head == "foreach":
		p.at++
		if err := p.until("loop"); err != nil {
			return err
		}
		p.at++
		return p.loopBody()
	case head == "for":
		return p.forStatement()
	case head == "return" && p.is(p.at+1, "query"):
		p.at += 2
		if p.is(p.at, "execute") {
			if err := p.execute("using"); err != nil {
				return err
			}
		} else {
			p.query(p.at, p.endOf(p.at))
		}
		p.skipStatement()
	case head == "perform":
		p.r.statements = append(p.r.statements, DML{})
		p.skipStatement()
	case head == "execute":
		if err := p.execute("into", "using"); err != nil {
			return err
		}
		p.skipStatement()
	case head == "open":
		return p.open()
	case head == "return", plSimple[head], p.assignment():
		p.skipStatement()
	default:
		return p.sqlStatement()
	}
	return nil
}

// declarations reads a declare section up to its begin, keeping each cursor variable's name, and
// gives each name it declares, true where its declaration names an integer type: one of
// integerTypes after an optional constant, followed by ;, :=, =, default or not, which leaves out
// an array, a %type and a qualified type name.
func (p *plBody) declarations() map[string]bool {
	declared := map[string]bool{}
	for p.at < len(p.toks) && !p.is(p.at, "begin") {
		switch {
		case p.is(p.at, "declare"), p.punct(p.at, ";"):
			p.at++
			continue
		case p.punct(p.at, "<<"):
			for p.at < len(p.toks) && !p.punct(p.at, ">>") {
				p.at++
			}
			p.at++
			continue
		}
		end := p.endOf(p.at)
		for k := p.at + 1; k < end && k < p.at+5; k++ {
			if w := p.word(k); w == "cursor" || w == "refcursor" {
				p.cursors[p.r.nameAt(p.sql, p.toks, p.at).name.Name] = true
			}
		}
		if name := identifierAt(p.sql, p.toks, p.at); name != "" {
			i := p.at + 1
			if p.is(i, "constant") {
				i++
			}
			declared[name] = integerTypes[p.word(i)] &&
				(p.punct(i+1, ";") || p.punct(i+1, ":=") || p.punct(i+1, "=") || p.is(i+1, "default") || p.is(i+1, "not"))
		}
		p.at = end + 1
	}
	return declared
}

// block reads a begin … [exception when … then …] end [label]: its statements and each handler's,
// with the names its declare section declared in scope, each kept as a handled block's statement
// where the block has an exception clause.
func (p *plBody) block(declared map[string]bool) error {
	if err := p.expect("begin"); err != nil {
		return err
	}
	defer p.enter(declared)()
	from := len(p.r.statements)
	if err := p.statements(); err != nil {
		return err
	}
	if p.is(p.at, "exception") {
		p.at++
		for p.is(p.at, "when") {
			p.at++
			if err := p.until("then"); err != nil {
				return err
			}
			p.at++
			if err := p.statements(); err != nil {
				return err
			}
		}
		p.r.handled = append(p.r.handled, statementRange{from: from, to: len(p.r.statements)})
	}
	return p.end()
}

// enter makes declared the innermost scope until the func it returns runs.
func (p *plBody) enter(declared map[string]bool) (leave func()) {
	p.scopes = append(p.scopes, declared)
	return func() { p.scopes = p.scopes[:len(p.scopes)-1] }
}

// variable says whether name is a variable where the reader is, one the innermost enclosing block
// or for loop that declares name declares, or found, and whether that declaration names an integer
// type. sqlstate and sqlerrm are no integers, since an exception handler declares them as text.
func (p *plBody) variable(name string) (declared, integer bool) {
	if name == "sqlstate" || name == "sqlerrm" {
		return true, false
	}
	for k := len(p.scopes) - 1; k >= 0; k-- {
		if integer, ok := p.scopes[k][name]; ok {
			return true, integer
		}
	}
	return name == "found", false
}

// end reads an end, then the words after it, an optional label and the semicolon, which the body's
// last statement may leave out.
func (p *plBody) end(words ...string) error {
	if err := p.expect(append([]string{"end"}, words...)...); err != nil {
		return err
	}
	if p.at < len(p.toks) && isNamePart(p.toks[p.at].kind) {
		p.at++
	}
	if p.punct(p.at, ";") {
		p.at++
	}
	return nil
}

func (p *plBody) ifStatement() error {
	for first := true; first || p.is(p.at, "elsif") || p.is(p.at, "elseif"); first = false {
		p.at++
		if err := p.until("then"); err != nil {
			return err
		}
		p.at++
		if err := p.statements(); err != nil {
			return err
		}
	}
	if p.is(p.at, "else") {
		p.at++
		if err := p.statements(); err != nil {
			return err
		}
	}
	return p.end("if")
}

func (p *plBody) caseStatement() error {
	p.at++
	if !p.is(p.at, "when") {
		if err := p.until("when"); err != nil {
			return err
		}
	}
	for p.is(p.at, "when") {
		p.at++
		if err := p.until("then"); err != nil {
			return err
		}
		p.at++
		if err := p.statements(); err != nil {
			return err
		}
	}
	if p.is(p.at, "else") {
		p.at++
		if err := p.statements(); err != nil {
			return err
		}
	}
	return p.end("case")
}

// loopBody reads a loop's statements and its end loop [label].
func (p *plBody) loopBody() error {
	if err := p.statements(); err != nil {
		return err
	}
	return p.end("loop")
}

// forStatement reads a for loop: over execute's SQL, over an integer range (reverse, or ..), which
// reads no query, over a cursor variable, or over a static query, which is DML. A loop over a range
// or a cursor declares its variable for its body, and the reader reads that variable as no integer
// variable: it reads an integer type only in a declare section.
func (p *plBody) forStatement() error {
	p.at++
	target := p.at
	if err := p.until("in"); err != nil {
		return err
	}
	p.at++
	start := p.at
	if p.is(start, "execute") {
		if err := p.execute("using", "loop"); err != nil {
			return err
		}
	}
	if err := p.until("loop"); err != nil {
		return err
	}
	dynamic := p.is(start, "execute")
	declares := !dynamic && (p.is(start, "reverse") || p.cursorLoop(start, p.at))
	if !dynamic && !declares {
		for i, depth := start, 0; i < p.at; i++ {
			switch {
			case p.punct(i, "("), p.punct(i, "["):
				depth++
			case p.punct(i, ")"), p.punct(i, "]"):
				depth--
			case depth == 0 && p.punct(i, ".."):
				declares = true
			}
		}
		if !declares {
			p.query(start, p.at)
		}
	}
	var declared map[string]bool
	if declares {
		declared = map[string]bool{identifierAt(p.sql, p.toks, target): false}
	}
	defer p.enter(declared)()
	p.at++
	return p.loopBody()
}

// cursorLoop says whether the tokens from start up to end name a cursor variable, with its
// arguments.
func (p *plBody) cursorLoop(start, end int) bool {
	if start >= end || p.toks[start].kind != sqlWord || !p.cursors[p.r.nameAt(p.sql, p.toks, start).name.Name] {
		return false
	}
	return start+1 == end || p.punct(start+1, "(") && closingIndex(p.sql, p.toks, start+1) == end-1
}

// execute reads the execute at the reader's token and its SQL expression, which ends at one of
// stops or the statement's semicolon, and leaves the reader there.
func (p *plBody) execute(stops ...string) error {
	p.executes[p.at] = true
	p.at++
	end := p.endOf(p.at, stops...)
	using := p.word(p.endOf(end, "using", "loop")) == "using"
	if err := p.r.dynamic(p.sql, p.toks[p.at:end], p.variable, using); err != nil {
		return err
	}
	p.at = end
	return nil
}

// open reads open c [[no] scroll] for <query | execute …>, or the open of a bound cursor.
func (p *plBody) open() error {
	p.at += 2
	if p.is(p.at, "no") {
		p.at++
	}
	if p.is(p.at, "scroll") {
		p.at++
	}
	if p.is(p.at, "for") {
		p.at++
		if p.is(p.at, "execute") {
			if err := p.execute("using"); err != nil {
				return err
			}
		} else {
			p.query(p.at, p.endOf(p.at))
		}
	}
	p.skipStatement()
	return nil
}

// assignment says whether the reader's statement assigns to a variable, a field or an element:
// its target followed by := or =.
func (p *plBody) assignment() bool {
	i := p.at
	if i >= len(p.toks) || !isNamePart(p.toks[i].kind) {
		return false
	}
	for i++; ; {
		switch {
		case p.punct(i, ".") && i+1 < len(p.toks) && isNamePart(p.toks[i+1].kind):
			i += 2
		case p.punct(i, "["):
			i = closingIndex(p.sql, p.toks, i) + 1
		default:
			return p.punct(i, ":=") || p.punct(i, "=")
		}
	}
}

// sqlStatement reads an SQL statement of the body, which runs to its semicolon, a begin atomic
// body's kept whole.
func (p *plBody) sqlStatement() error {
	from := p.at
	to := statementEnd(p.sql, p.toks, from)
	s := &stmt{r: p.r, sql: p.sql, toks: p.toks[from:to], base: from, pl: true}
	s.headerSkips(p.skip)
	trigger := s.word(0) == "create" && s.find(1, "trigger") >= 0
	privilege := s.word(0) == "grant" || s.word(0) == "revoke" || s.is(0, "alter", "default")
	for i := range s.toks {
		if s.is(i, "execute") && (privilege || trigger && (s.is(i+1, "function") || s.is(i+1, "procedure"))) {
			p.executes[from+i] = true
		}
	}
	p.at = to + 1
	return s.classify()
}
