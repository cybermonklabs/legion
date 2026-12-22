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

// DML is an INSERT, UPDATE, DELETE, MERGE, SELECT, VALUES or TABLE (a WITH of them included), a
// body's PERFORM, SELECT … INTO and FOR … IN, RETURN QUERY or OPEN … FOR static query, and a
// CALL (its procedure among CalledNames): it builds no index. Writes is each relation it inserts
// into, updates, deletes from or merges into; Reads, where it writes, each relation its query reads,
// which a table the run creates and fills counts the size of.
type DML struct {
	Writes []RelationName
	Reads  []RelationName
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
}

// NoTable is a statement that names no existing table's storage (the allow-list's NoTable row).
type NoTable struct {
	Head     string         // its first words, lower case
	DropKind DropKind       // for a drop, the type of the objects it drops; zero for any other statement
	Dropped  []RelationName // for a drop of a DropKind that names its objects, the objects it drops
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

// CreateTable is CREATE [UNLOGGED | TEMPORARY] TABLE, or CREATE TABLE … AS, whose Reads are the
// relations its query reads, which the new table counts the size of.
type CreateTable struct {
	Table       RelationName
	Partitioned bool // PARTITION BY
	IfNotExists bool // IF NOT EXISTS: where the name already names a table, the guard's and CheckAdded's maps leave that table as it is (not created in the run)
	Temporary   bool // TEMP or TEMPORARY, or a name written in pg_temp: the session's table, beside any other of its name
	Reads       []RelationName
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
}

// AlterColumnType is ALTER [COLUMN] c [SET DATA] TYPE t [COLLATE x] [USING …].
type AlterColumnType struct {
	Table   RelationName
	Column  string
	Type    string // the target type's last name as PostgreSQL's grammar reads it, with its modifier (varchar(20))
	Collate string // the COLLATE clause's name, empty where none
	Using   bool
}

// TableRewrite is a subcommand that rebuilds the table's indexes.
type TableRewrite struct {
	Table RelationName
	Kind  RewriteKind
}

// AttachPartition is ALTER TABLE … ATTACH PARTITION.
type AttachPartition struct{ Table, Partition RelationName }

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
type AlterFunction struct{ Function RelationName }

// AlterDomain is CREATE, ALTER or DROP DOMAIN: a later added column of it, or of a domain over it,
// is judged as of a type the catalog cannot describe.
type AlterDomain struct{ Domain RelationName }

// RenameSchema is ALTER SCHEMA … RENAME TO: a call qualified by the new name would run a body no
// check reads.
type RenameSchema struct{ Schema, To string }

// DynamicSQL is EXECUTE in a do body or a function body of SQL the reader cannot read: neither a
// string literal nor a format template it reads (formatTemplate), or a template whose format call a
// function outside pg_catalog may take (Shadows.Read).
type DynamicSQL struct {
	Format string // the schema-qualified name of that function, or ""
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

// Shadows is what a database, a base, a change or a run holds outside pg_catalog under a name the
// checks resolve, which PostgreSQL may take in place of pg_catalog's object of that name: a type,
// a domain or a table, whose row type is a type, and a function. PostgreSQL resolves a type name
// along the search_path, pg_temp first for a type, and format('…', h) to the candidate with the
// most exact argument types, whatever its schema, so the checks judge these names across schemas,
// as they judge a relation's. Each map holds, by last name, the schema-qualified name of the first
// such object.
type Shadows struct {
	Types, Functions map[string]string
}

// Note adds what st, a statement of the base, the change or the run, defines or renames to outside
// pg_catalog: a type, a domain, a table or a function. The reader reads a written public as empty,
// and an unqualified definition lands in public unless the search_path says otherwise.
func (s *Shadows) Note(st Statement) {
	add := func(held *map[string]string, n RelationName, schema string) {
		if !n.Known() || n.Schema == "pg_catalog" {
			return
		}
		if *held == nil {
			*held = map[string]string{}
		}
		if _, ok := (*held)[n.Name]; !ok {
			(*held)[n.Name] = cmp.Or(schema, n.Schema, "public") + "." + n.Name
		}
	}
	switch t := st.(type) {
	case CreateFunction:
		add(&s.Functions, t.Name, "")
	case RenameFunction:
		add(&s.Functions, t.To, "")
	case CreateType:
		add(&s.Types, t.Type, "")
	case AlterDomain:
		add(&s.Types, t.Domain, "")
	case RenameType:
		add(&s.Types, t.To, "")
	case CreateTable:
		temporary := ""
		if t.Temporary {
			temporary = "pg_temp"
		}
		add(&s.Types, t.Table, temporary)
	case RenameRelation:
		add(&s.Types, t.To, "")
	}
}

// Read is st as the checks judge it: where a format template gave st (template) and s holds a
// function named format outside pg_catalog, SQL the reader cannot read, which names it.
func (s Shadows) Read(st Statement, template bool) Statement {
	if format := s.Functions["format"]; template && format != "" {
		return DynamicSQL{Format: format}
	}
	return st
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
	Catalog                                       bool   // the type is pg_catalog's whatever the search_path: a keyword type (int, varchar, timestamp, …) or one written pg_catalog-qualified; another name may name a type of any schema (Shadows)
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

// RefusedAtAnySize names the kinds refused whatever a table's size: Unclassified, DynamicSQL,
// PlaceholderConstraint, AlterTypeAttribute, RenameFunction and RenameSchema. The store's
// largeTableRule and CheckAdded both call it, so the two lists cannot drift.
func RefusedAtAnySize(st Statement) bool {
	switch st.(type) {
	case Unclassified, DynamicSQL, PlaceholderConstraint, AlterTypeAttribute, RenameFunction, RenameSchema:
		return true
	}
	return false
}

// DefinitionRefusals is the form of each statement of f's body (ReadFunctionBody) that is not a data
// statement (dataStatement), whose form bodyForm gives; a body of a language the reader does not
// read is one such form. The guard and CheckAdded refuse, at any size, a migration that defines a
// function or procedure with such a body, whether or not anything calls it: neither follows a
// trigger's or a default's run of it, so it could run on a table neither judged, and each reads a
// body's branches and loops as one straight line, so a change of a name, a tree, a column or a
// constraint it follows may never run, or run after a statement it judged. SQL of an execute the
// reader cannot read is no form here: a plpgsql or sql body's own statements already hold it as
// DynamicSQL, which both refuse at any size.
func DefinitionRefusals(f CreateFunction) ([]string, error) {
	if f.Language != "plpgsql" && f.Language != "sql" {
		return []string{"a body of language " + cmp.Or(f.Language, "none written") + ", which the reader does not read"}, nil
	}
	statements, _, err := ReadFunctionBody(f)
	if err != nil {
		return nil, err
	}
	var forms []string
	for _, st := range statements {
		if _, dynamic := st.(DynamicSQL); !dynamic && !dataStatement(st) {
			forms = append(forms, bodyForm(st))
		}
	}
	return forms, nil
}

// NameEffect is what a statement of a text does to the names the guard and CheckAdded know
// (store/README.md, "Migration guardrails"). Neither refuses a do body for what it changes: a
// branch, an exception block or an early return can keep a statement of it from running, and a
// loop can run a later statement before an earlier one, so each judges a do body's statement at
// its point with the facts known there and then counts the names it touches as unknown
// (KnownNames), judging a later statement on an unknown name as on a table above the bound.
type NameEffect struct {
	// Before is each name unknown from before this statement is judged: each name a statement inside
	// a do body's loop that is not a data statement touches, at the loop's first statement.
	Before []RelationName
	// After is each name unknown once this statement is judged: each name a do body's statement
	// that is not a data statement touches, but a plain create table's (no if not exists), which
	// takes nothing away. A placeholder among Before and After stands for every name.
	After []RelationName
	// Unfollowed says the statement is one of After's, which neither check follows as done.
	Unfollowed bool
	// Recreates is the table of a plain create table (no if not exists, not temporary, its schema
	// written, its name no placeholder) outside a do body's loop: PostgreSQL refuses it while that
	// schema holds the name, so for later statements within Arms (its statement list and the arms
	// inside it, never its block's exception handlers, which run once it is rolled back) the name
	// is a table the run creates again. One inside a loop recreates nothing: a later iteration runs
	// the loop's earlier statements after it.
	Recreates *RelationName
	// Arms is the do body, block, exception handler and if or case arm that hold the statement,
	// outermost first, each a number no other arm of the text has; nil outside a do body.
	Arms []int
	// Template says an execute's format template gave the statement, whose reading takes format
	// as pg_catalog's (Shadows).
	Template bool
}

// ReadWithEffects reads sql as ReadStatementsAndCalls does, with the NameEffect of each statement.
func ReadWithEffects(sql string) ([]Statement, []RelationName, []NameEffect, error) {
	r := effectsReader()
	if err := r.readSQL(sql); err != nil {
		return nil, nil, nil, err
	}
	return r.statements, r.calls, r.nameEffects(), nil
}

// effectsReader is a statementReader that keeps the places nameEffects reads.
func effectsReader() statementReader {
	return statementReader{places: map[int]bodyPlace{}, loop: -1, qualified: map[int]bool{}}
}

// bodyPlace is where a statement of a do body stands: the arms that hold it, outermost first, and
// the index of the first statement of the outermost loop that holds it, or -1.
type bodyPlace struct {
	arms []int
	loop int
}

// place gives each statement the reader read since the last place its bodyPlace: the reader's arms
// and loop where a do body holds it, none outside one. Each arm and loop boundary calls it.
func (r *statementReader) place() {
	if r.places == nil {
		return
	}
	for ; r.placed < len(r.statements); r.placed++ {
		if r.inDo > 0 {
			r.places[r.placed] = bodyPlace{arms: slices.Clone(r.arms), loop: r.loop}
		}
	}
}

// enterArm places what the reader read before an arm and opens it; the func it returns places the
// arm's statements and closes it.
func (r *statementReader) enterArm() (leave func()) {
	r.place()
	r.lastArm++
	r.arms = append(r.arms, r.lastArm)
	return func() {
		r.place()
		r.arms = r.arms[:len(r.arms)-1]
	}
}

// nameEffects is the NameEffect of each of the reader's statements, from the places it kept.
func (r *statementReader) nameEffects() []NameEffect {
	effects := make([]NameEffect, len(r.statements))
	for i, st := range r.statements {
		place, inDo := r.places[i]
		created, plain := st.(CreateTable)
		plain = plain && !created.IfNotExists
		if plain && !created.Temporary && r.qualified[i] && (!inDo || place.loop < 0) {
			effects[i].Recreates = &created.Table
		}
		_, dynamic := st.(DynamicSQL)
		if !inDo || dynamic || dataStatement(st) {
			continue
		}
		if place.loop >= 0 {
			effects[place.loop].Before = append(effects[place.loop].Before, bodyNames(st)...)
		}
		if !plain {
			effects[i].After = bodyNames(st)
			effects[i].Unfollowed = true
		}
	}
	for i, place := range r.places {
		effects[i].Arms = place.arms
	}
	for i := range effects {
		effects[i].Template = r.templated(i)
	}
	return effects
}

// bodyNames is each relation name st touches: a table's, an index's, a partition's or a parent's.
// A drop of a schema gives a placeholder, which stands for every name.
func bodyNames(st Statement) []RelationName {
	var names []RelationName
	for _, touch := range Touches(st) {
		switch {
		case touch.Kind == TouchType, touch.Kind == TouchFunction:
		case touch.Index != (RelationName{}):
			names = append(names, touch.Index)
		default:
			names = append(names, touch.Relation)
		}
	}
	switch s := st.(type) {
	case NoTable:
		if s.DropKind == DropSchema {
			return append(names, RelationName{Placeholder: "a dropped schema's relations"})
		}
		if s.DropKind != DropType && s.DropKind != DropFunction && s.DropKind != DropProcedure && s.DropKind != DropRoutine {
			names = append(names, s.Dropped...)
		}
	case TableStatement:
		if s.Detached != (RelationName{}) {
			names = append(names, s.Table, s.Detached)
		}
	case AttachPartition:
		names = append(names, s.Partition)
	case IndexBuildStatement:
		names = append(names, s.Index)
	case UnclassifiedAlter:
		if s.Inherits != (RelationName{}) {
			names = append(names, s.Inherits)
		}
	}
	return slices.DeleteFunc(names, func(name RelationName) bool { return name == (RelationName{}) })
}

// KnownNames follows, over a run's statements in order, the names its do bodies leave unknown
// (NameEffect), by last name, as the guard and CheckAdded judge a name against every relation of
// its last name.
type KnownNames struct {
	seq       int
	marked    map[string]int // a last name's latest mark, by statement number
	all       int            // the latest mark of every name, by a placeholder
	latest    int            // the latest mark of any name
	recreated []recreation
}

// recreation is a plain create table's table, the arms within which it holds, and its statement
// number.
type recreation struct {
	table RelationName
	arms  []int
	seq   int
}

// NextText starts a text whose arms are numbered afresh: a recreation within a do body's arms holds
// no further than that do block.
func (k *KnownNames) NextText() {
	k.recreated = slices.DeleteFunc(k.recreated, func(r recreation) bool { return len(r.arms) > 0 })
}

// Apply moves k to a statement whose effect is e, before the statement is judged: its Before
// names are unknown from here.
func (k *KnownNames) Apply(e NameEffect) {
	k.seq++
	k.mark(e.Before)
}

// Settle moves k past the statement Apply moved it to, once it is judged: its After names are
// unknown from here, and its recreation holds.
func (k *KnownNames) Settle(e NameEffect) {
	k.mark(e.After)
	if e.Recreates != nil {
		k.recreated = append(k.recreated, recreation{table: *e.Recreates, arms: e.Arms, seq: k.seq})
	}
}

func (k *KnownNames) mark(names []RelationName) {
	for _, name := range names {
		k.latest = k.seq
		if name.Placeholder != "" {
			k.all = k.seq
			continue
		}
		if k.marked == nil {
			k.marked = map[string]int{}
		}
		k.marked[name.Name] = k.seq
	}
}

// Seq is the number of the statement k was last moved to.
func (k *KnownNames) Seq() int { return k.seq }

// Carry makes to unknown where from is unknown for a statement within arms: a rename either check
// follows moves the relation a do body left unknown to its new name.
func (k *KnownNames) Carry(from, to RelationName, arms []int) {
	if to.Known() && k.Unknown(from, arms) {
		k.mark([]RelationName{to})
	}
}

// Mark is the number of the statement that last made name unknown, 0 for none; a placeholder
// counts every mark.
func (k *KnownNames) Mark(name RelationName) int {
	if name.Placeholder != "" {
		return k.latest
	}
	return max(k.all, k.marked[name.Name])
}

// Recreated is the number of the latest plain create table of name's schema and name that holds
// for a statement within arms (the create's arms a prefix of arms), and whether one does.
func (k *KnownNames) Recreated(name RelationName, arms []int) (int, bool) {
	for i := len(k.recreated) - 1; i >= 0; i-- {
		r := k.recreated[i]
		if name.Known() && r.table.Name == name.Name && r.table.Schema == name.Schema && len(r.arms) <= len(arms) && slices.Equal(r.arms, arms[:len(r.arms)]) {
			return r.seq, true
		}
	}
	return 0, false
}

// Unknown says whether name is unknown for a statement within arms: a do body made it, or every
// name, unknown, and no plain create of it since holds there.
func (k *KnownNames) Unknown(name RelationName, arms []int) bool {
	mark := k.Mark(name)
	if mark == 0 {
		return false
	}
	seq, ok := k.Recreated(name, arms)
	return !ok || seq < mark
}

// dataStatement says whether st is a statement a body may run at any size: a row write or a read
// (DML, a call and a perform among them), a truncate, or a lock of tables, which changes no fact
// either check reads. PL/pgSQL's control, assignments and messages (if, case, loop, return, raise,
// exit, continue, null, get diagnostics) give the reader no statement.
func dataStatement(st Statement) bool {
	switch s := st.(type) {
	case DML, Truncate:
		return true
	case TableStatement:
		return s.Kind == TableLock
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
	var err error
	switch {
	case f.Language != "plpgsql" && f.Language != "sql", backslashBeforeQuote(f.Body):
		r.statements = append(r.statements, DynamicSQL{})
	case f.Language == "plpgsql":
		err = r.readPlpgsql(f.Body)
	default:
		err = r.readSQL(f.Body)
	}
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
	// places, where set (ReadWithEffects), holds the bodyPlace of each statement a do body holds, by
	// index; placed is how many statements place has seen, inDo how many do bodies enclose the
	// reader, arms the arms that do (enterArm), lastArm the last arm number given, loop the index of
	// the first statement of the outermost loop enclosing the reader, or -1, and qualified the index
	// of each create table that writes its table's schema.
	places    map[int]bodyPlace
	placed    int
	inDo      int
	arms      []int
	lastArm   int
	loop      int
	qualified map[int]bool
	// templates holds the statements each execute's format template gave.
	templates []templateRange
}

// templateRange is the statements from up to to of a reader, which one format template gave.
type templateRange struct{ from, to int }

// templated says whether a format template gave the reader's statement i.
func (r *statementReader) templated(i int) bool {
	for _, t := range r.templates {
		if t.from <= i && i < t.to {
			return true
		}
	}
	return false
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
// names text calls.
func (r *statementReader) readTokens(text string, tokens []sqlToken) error {
	skip := map[int]bool{}
	for from := 0; from < len(tokens); {
		to := statementEnd(text, tokens, from)
		if to > from {
			s := &stmt{r: r, sql: text, toks: tokens[from:to], base: from}
			s.headerSkips(skip)
			if err := s.classify(); err != nil {
				return err
			}
		}
		from = to + 1
	}
	r.collectCalls(text, tokens, skip)
	return nil
}

// readDynamicText reads the SQL of an execute; template says its placeholders were written as
// quoted names. SQL the lexer refuses is DynamicSQL.
func (r *statementReader) readDynamicText(text string, template bool) error {
	tokens, err := significantTokens(text)
	if err != nil {
		r.statements = append(r.statements, DynamicSQL{})
		return nil
	}
	outer := r.template
	r.template = r.template || template
	err = r.readTokens(text, tokens)
	r.template = outer
	return err
}

// dynamic reads the SQL expression of an execute, whose tokens are tokens: a string literal as SQL
// where no plain string of it holds a backslash right before a quote (backslashBeforeQuote),
// format of a string literal as a template, or as the PlaceholderConstraint it is
// (placeholderConstraint), anything else as DynamicSQL; it keeps which statements a template gave
// (templated). integer says whether a name is an integer variable where the execute stands
// (plBody.integer).
func (r *statementReader) dynamic(sql string, tokens []sqlToken, integer func(name string) bool) error {
	switch {
	case len(tokens) == 1:
		if value, ok := literalValue(sql, tokens[0]); ok && !backslashBeforeQuote(value) {
			return r.readDynamicText(value, false)
		}
	case len(tokens) >= 4 && wordAt(sql, tokens, 0) == "format" && punctAt(sql, tokens, 1, "(") &&
		closingIndex(sql, tokens, 1) == len(tokens)-1 && (punctAt(sql, tokens, 3, ",") || len(tokens) == 4):
		if value, ok := literalValue(sql, tokens[2]); ok {
			arguments := (&stmt{sql: sql, toks: tokens}).items(4, len(tokens)-1)
			integerArgument := func(k int) bool {
				if k >= len(arguments) {
					return false
				}
				a := arguments[k]
				return a.to == a.from+1 && isNamePart(tokens[a.from].kind) && integer(identifierAt(sql, tokens, a.from))
			}
			if text, ok := formatTemplate(value, templatePlaceholder, integerArgument); ok {
				from := len(r.statements)
				err := r.readDynamicText(text, true)
				r.templates = append(r.templates, templateRange{from: from, to: len(r.statements)})
				return err
			}
			if st, ok := placeholderConstraint(value); ok {
				r.statements = append(r.statements, st)
				return nil
			}
		}
	}
	r.statements = append(r.statements, DynamicSQL{})
	return nil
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

// stmt is one SQL statement the reader classifies: its significant tokens, the index base of the
// first in its text's tokens.
type stmt struct {
	r    *statementReader
	sql  string
	toks []sqlToken
	base int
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
// placeholder in scope outside the names allowed is DynamicSQL.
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
	switch s.word(0) {
	case "select", "insert", "update", "delete", "merge", "values", "with", "table", "call":
		s.emit(DML{}, s.all())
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
		s.noTable()
	default:
		if s.punct(0, "(") {
			s.emit(DML{}, s.all())
			return nil
		}
		s.unclassified()
	}
	return nil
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
		if s.is(n.to, "as") && (s.punct(n.to+1, "(") || s.is(n.to+1, "enum") || s.is(n.to+1, "range")) {
			s.emit(CreateType{Type: n.name}, s.all())
			return nil
		}
		s.unclassified()
	case s.is(i, "domain"):
		s.emit(AlterDomain{Domain: s.name(i + 1).name}, s.all())
	case s.is(i, "schema"):
		// A schema element is a statement of its own, which the reader would not read.
		if s.find(i+1, "create") >= 0 || s.find(i+1, "grant") >= 0 {
			s.unclassified()
			return nil
		}
		s.noTable()
	case s.is(i, "sequence"), s.is(i, "extension"), s.is(i, "view"), s.is(i, "recursive", "view"), s.is(i, "materialized", "view"),
		s.is(i, "role"), s.is(i, "group"), s.is(i, "user") && !s.is(i+1, "mapping"):
		s.noTable()
	default:
		s.unclassified()
	}
	return nil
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
	if s.r.places != nil && len(table.parts) > 1 {
		s.r.qualified[len(s.r.statements)] = true
	}
	if s.find(table.to, "as") < 0 {
		st.Partitioned = s.find(table.to, "partition", "by") >= 0
	}
	s.emit(st, s.all(), table.span())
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
	if s.punct(i, "(") {
		i++
	}
	table := s.name(i)
	if !table.ok {
		s.unclassified()
		return
	}
	st.Table = table.name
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
// then the statements of its body, if its language is plpgsql or sql.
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
	if body < 0 || f.Language != "plpgsql" && f.Language != "sql" {
		return nil
	}
	switch {
	case !decoded, backslashBeforeQuote(f.Body):
		s.r.statements = append(s.r.statements, DynamicSQL{})
		return nil
	case f.Language == "plpgsql":
		return s.r.readPlpgsql(f.Body)
	}
	return s.r.readSQL(f.Body)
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
		s.alterRelation(2, true, s.noTable)
	case s.is(1, "sequence"):
		s.alterRelation(2, false, s.noTable)
	case s.is(1, "materialized", "view"):
		s.alterRelation(3, true, s.unclassified)
	case s.is(1, "foreign", "table"):
		s.alterRelation(3, true, s.unclassified)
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
			s.emit(AlterDomain{Domain: n.name}, s.all())
		}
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
			s.emit(AlterFunction{Function: n.name}, s.all())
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
	case s.is(1, "extension"), s.is(1, "role"), s.is(1, "user"), s.is(1, "group"), s.is(1, "default", "privileges"):
		s.noTable()
	case s.find(2, "rename", "to") >= 0, s.find(2, "owner", "to") >= 0:
		s.noTable()
	default:
		s.unclassified()
	}
}

// alterRelation reads an alter view, materialized view, foreign table or sequence whose name may
// begin at i: a rename or a set schema, a rename of a column where columns says the relation has
// them, and else what other reads.
func (s *stmt) alterRelation(i int, columns bool, other func()) {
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
	default:
		other()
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

// subcommand reads the alter table subcommand from a up to b of table.
func (s *stmt) subcommand(table nameRef, a, b int) {
	scope := []span{table.span(), {a, b}}
	t := table.name
	unclassified := func() { s.emit(UnclassifiedAlter{Table: t, Words: s.words(a, b)}, scope, table.span()) }
	safe := func(form, column, constraint string) {
		if !slices.Contains(noBuildSubcommands, form) {
			unclassified()
			return
		}
		s.emit(TableStatement{Kind: TableSafeAlter, Table: t, Column: column, Constraint: constraint}, scope)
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
		column := AddedColumn{Name: s.single(i)}
		typ, next, ok := s.typeAt(i + 1)
		if column.Name == "" || !ok {
			unclassified()
			return
		}
		column.Type, column.Catalog = typ.last(false), typ.catalog()
		s.columnConstraints(&column, next, b)
		s.emit(AddColumn{Table: t, Column: column}, scope, table.span())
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
		s.emit(TableStatement{Kind: TableSafeAlter, Table: t, Column: s.single(i), DropsColumn: true}, scope)
	case "alter":
		s.alterColumn(table, a, b, safe, unclassified)
	case "validate":
		if s.is(a+1, "constraint") {
			safe("validate constraint", "", s.single(a+2))
			return
		}
		unclassified()
	case "set":
		switch {
		case s.punct(a+1, "("):
			safe("set (...)", "", "")
		case s.is(a+1, "logged"), s.is(a+1, "unlogged"):
			s.emit(TableRewrite{Table: t, Kind: RewriteSetLogged}, scope, table.span())
		case s.is(a+1, "access", "method"):
			s.emit(TableRewrite{Table: t, Kind: RewriteSetAccessMethod}, scope, table.span())
		default:
			unclassified()
		}
	case "reset":
		if s.punct(a+1, "(") {
			safe("reset (...)", "", "")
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
			safe(form+" "+s.word(j), "", "")
		case j == a+1 && s.is(j, "row", "level", "security"):
			safe(form+" row level security", "", "")
		default:
			unclassified()
		}
	case "force", "no", "owner", "replica":
		for _, form := range []string{"force row level security", "no force row level security", "owner to", "replica identity"} {
			if s.is(a, strings.Fields(form)...) {
				safe(form, "", "")
				return
			}
		}
		unclassified()
	case "detach":
		if partition := s.name(a + 2); s.is(a+1, "partition") && partition.ok {
			s.emit(TableStatement{Kind: TableSafeAlter, Table: t, Detached: partition.name}, scope)
			return
		}
		unclassified()
	case "attach":
		if s.is(a+1, "partition") {
			s.emit(AttachPartition{Table: t, Partition: s.name(a + 2).name}, scope, table.span())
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

// addConstraint reads an add [constraint n] check | foreign key | unique | primary key | exclude
// subcommand from a up to b of table, or an add constraint n whose whole constraint a template's
// placeholder stands for.
func (s *stmt) addConstraint(table nameRef, a, b int, safe func(form, column, constraint string), unclassified func()) {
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
	case s.is(i, "check"):
		safe("add check", "", name)
	case s.is(i, "foreign"):
		safe("add foreign key", "", name)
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
			safe(form, "", name)
			return
		}
		s.emit(AddIndexConstraint{Table: table.name, Kind: kind, Name: name}, scope, table.span())
	case s.is(i, "exclude"):
		s.emit(AddIndexConstraint{Table: table.name, Kind: ConstraintExclusion, Name: name}, scope, table.span())
	default:
		unclassified()
	}
}

// alterColumn reads an alter [column] c … subcommand from a up to b of table.
func (s *stmt) alterColumn(table nameRef, a, b int, safe func(form, column, constraint string), unclassified func()) {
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
		st.Using = s.is(next, "using")
		s.emit(st, scope, table.span())
	case s.is(i, "set", "default"), s.is(i, "drop", "default"), s.is(i, "set", "statistics"), s.is(i, "set", "storage"),
		s.is(i, "set", "compression"), s.is(i, "drop", "identity"), s.is(i, "drop", "expression"):
		safe("alter column "+s.word(i)+" "+s.word(i+1), column, "")
	case s.is(i, "set", "not", "null"), s.is(i, "drop", "not", "null"):
		safe("alter column "+s.word(i)+" not null", column, "")
	case s.is(i, "add", "generated"):
		safe("alter column add generated as identity", column, "")
	case s.is(i, "set", "expression"):
		s.emit(TableRewrite{Table: table.name, Kind: RewriteSetExpression}, scope, table.span())
	case s.is(i, "set", "generated"), s.is(i, "restart"):
		// Each option of the identity's list must be set generated or restart: a sequence option is
		// not on the closed list.
		for j := i; j < b; j++ {
			if s.is(j, "set") && !s.is(j+1, "generated") {
				unclassified()
				return
			}
		}
		form := "alter column restart"
		if s.is(i, "set") {
			form = "alter column set generated"
		}
		safe(form, column, "")
	default:
		unclassified()
	}
}

// columnConstraintWords are the words that begin a column constraint, which end a column's
// default (a b_expr, which takes none of them).
var columnConstraintWords = map[string]bool{
	"constraint": true, "not": true, "null": true, "unique": true, "primary": true, "references": true, "check": true,
	"generated": true, "collate": true, "deferrable": true, "initially": true, "compression": true, "storage": true,
}

// columnConstraints reads the constraints of an added column, from up to to, into c.
func (s *stmt) columnConstraints(c *AddedColumn, from, to int) {
	for i := from; i < to; i++ {
		switch {
		case s.punct(i, "("):
			i = s.closing(i)
		case s.is(i, "unique"):
			c.Unique = true
		case s.is(i, "primary", "key"):
			c.PrimaryKey = true
			i++
		case s.is(i, "generated"):
			j := i + 1
			for j < to && !s.is(j, "as") {
				j++
			}
			switch {
			case s.is(j+1, "identity"):
				c.Identity = true
			case s.punct(j+1, "("):
				c.StoredGenerated = true
			}
			i = j
		case s.is(i, "default") && !s.is(i-1, "set"):
			end := s.defaultEnd(i+2, to)
			c.DefaultCalls = append(c.DefaultCalls, s.defaultCalls(i+1, end)...)
			i = end - 1
		}
	}
}

// defaultEnd is where a column's default that runs on from from ends: at the first column
// constraint's word outside parentheses, or at to.
func (s *stmt) defaultEnd(from, to int) int {
	depth := 0
	for i := from; i < to; i++ {
		switch {
		case s.punct(i, "("), s.punct(i, "["):
			depth++
		case s.punct(i, ")"), s.punct(i, "]"):
			depth--
		case depth == 0 && columnConstraintWords[s.word(i)]:
			return i
		}
	}
	return to
}

// syntaxCalls are the names followed by "(" that PostgreSQL's grammar reads as syntax rather than
// as a call of a function by its name: an expression of its own (coalesce, greatest, exists, …) or
// a call it marks as SQL syntax (extract, position, trim, …).
var syntaxCalls = map[string]bool{
	"coalesce": true, "nullif": true, "greatest": true, "least": true, "exists": true, "extract": true,
	"position": true, "trim": true, "normalize": true, "grouping": true, "row": true, "collation": true,
	"xmlconcat": true, "xmlelement": true, "xmlexists": true, "xmlforest": true, "xmlparse": true, "xmlpi": true,
	"xmlroot": true, "xmlserialize": true, "json_object": true, "json_array": true, "json_objectagg": true,
	"json_arrayagg": true, "json_scalar": true, "json_serialize": true, "json_query": true, "json_value": true,
	"json_exists": true, "json_table": true, "json": true, "merge_action": true,
}

// defaultCalls is each function a column's default, from up to to, calls, lower case and
// unqualified, in the order written: a name followed by "(" but a reserved word, a type's name
// (after :: or a cast's as) and syntax (syntaxCalls, and substring or overlay written with from,
// for, similar or placing).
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
			if keyword && (name == "substring" || name == "overlay") {
				end := s.closing(n.to)
				for _, word := range []string{"from", "for", "similar", "placing"} {
					if k := s.find(n.to+1, word); k >= 0 && k < end {
						syntax = true
					}
				}
			}
			if !syntax && !s.punct(i-1, "::") && !s.is(i-1, "as") {
				calls = append(calls, name)
			}
		}
		i = n.to - 1
	}
	return calls
}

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
// plpgsql or sql; any other, and a body a plain string of which holds a backslash right before a
// quote (backslashBeforeQuote), is DynamicSQL.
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
	ok = ok && !backslashBeforeQuote(value)
	if ok && (language == "plpgsql" || language == "sql") && s.r.places != nil {
		s.r.place()
		s.r.inDo++
		defer func() { s.r.inDo-- }()
		defer s.r.enterArm()()
	}
	switch {
	case ok && language == "plpgsql":
		return s.r.readPlpgsql(value)
	case ok && language == "sql":
		return s.r.readSQL(value)
	}
	s.r.statements = append(s.r.statements, DynamicSQL{})
	return nil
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
		s.noTable()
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
	return nil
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

func (p *plBody) statement() error {
	head := p.word(p.at)
	switch {
	case p.punct(p.at, ";"):
		p.at++
	case p.punct(p.at, "<<"):
		for p.at < len(p.toks) && !p.punct(p.at, ">>") {
			p.at++
		}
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
			p.r.statements = append(p.r.statements, DML{})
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

// block reads a begin … [exception when … then …] end [label]; with the names its declare section
// declared in scope, its statements and each handler's an arm.
func (p *plBody) block(declared map[string]bool) error {
	if err := p.expect("begin"); err != nil {
		return err
	}
	defer p.enter(declared)()
	if err := p.arm(); err != nil {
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
			if err := p.arm(); err != nil {
				return err
			}
		}
	}
	return p.end()
}

// arm reads statements up to one of plTerminators as an arm of their own: a branch, a block or an
// exception handler, which may not run, or not to its end (statementReader.enterArm).
func (p *plBody) arm() error {
	if p.r.places != nil {
		defer p.r.enterArm()()
	}
	return p.statements()
}

// enter makes declared the innermost scope until the func it returns runs.
func (p *plBody) enter(declared map[string]bool) (leave func()) {
	p.scopes = append(p.scopes, declared)
	return func() { p.scopes = p.scopes[:len(p.scopes)-1] }
}

// integer says whether name is an integer variable where the reader is: whether the innermost
// enclosing block or for loop that declares name declares it with an integer type. sqlstate and
// sqlerrm never are, since an exception handler declares them as text.
func (p *plBody) integer(name string) bool {
	if name == "sqlstate" || name == "sqlerrm" {
		return false
	}
	for k := len(p.scopes) - 1; k >= 0; k-- {
		if integer, ok := p.scopes[k][name]; ok {
			return integer
		}
	}
	return false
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
		if err := p.arm(); err != nil {
			return err
		}
	}
	if p.is(p.at, "else") {
		p.at++
		if err := p.arm(); err != nil {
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
		if err := p.arm(); err != nil {
			return err
		}
	}
	if p.is(p.at, "else") {
		p.at++
		if err := p.arm(); err != nil {
			return err
		}
	}
	return p.end("case")
}

// loopBody reads a loop's statements and its end loop [label]; where the reader keeps places and
// no loop encloses this one, its statements' loop is the index of its first statement.
func (p *plBody) loopBody() error {
	if r := p.r; r.places != nil && r.loop < 0 {
		r.place()
		r.loop = len(r.statements)
		defer func() {
			r.place()
			r.loop = -1
		}()
	}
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
			p.r.statements = append(p.r.statements, DML{})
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
	if err := p.r.dynamic(p.sql, p.toks[p.at:end], p.integer); err != nil {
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
			p.r.statements = append(p.r.statements, DML{})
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
	s := &stmt{r: p.r, sql: p.sql, toks: p.toks[from:to], base: from}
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
