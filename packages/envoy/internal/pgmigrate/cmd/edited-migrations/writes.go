package main

import (
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	pg "github.com/pganalyze/pg_query_go/v6"
	"github.com/sjawhar/envoy/internal/dispatch/tables"
	"github.com/sjawhar/envoy/internal/dispatch/tables/sqltree"
	pgquery "github.com/wasilibs/go-pgquery"
	"google.golang.org/protobuf/reflect/protoreflect"
)

const (
	indexObject    = pg.ObjectType_OBJECT_INDEX
	sequenceObject = pg.ObjectType_OBJECT_SEQUENCE
)

// relation is a name as a statement writes it. Where the statement names no schema, schema is
// empty, and the name resolves as PostgreSQL resolves it: under the session's search_path.
type relation struct{ catalog, schema, name string }

func relationOf(rel *pg.RangeVar) relation {
	return relation{rel.GetCatalogname(), rel.GetSchemaname(), rel.GetRelname()}
}

// String names the relation in a diagnostic, without the public schema.
func (r relation) String() string {
	return sqltree.RelationName(&pg.RangeVar{Catalogname: r.catalog, Schemaname: r.schema, Relname: r.name})
}

// quoted is the name as a to_reg* function reads it.
func (r relation) quoted() string {
	if r.schema == "" {
		return pgx.Identifier{r.name}.Sanitize()
	}
	return pgx.Identifier{r.schema, r.name}.Sanitize()
}

// inSchema is name in r's schema.
func inSchema(r relation, name string) relation {
	r.name = name
	return r
}

// object is a database object as a rule reads it: its kind, its name as the catalog holds it, the
// owner ID of its mark ("" for none), and, for an index or a sequence that a column owns, the table
// it belongs to, whose owner it has. The zero object is a name that resolves to nothing.
type object struct {
	oid   uint32
	kind  pg.ObjectType // OBJECT_TABLE (a foreign or partitioned one too), _VIEW, _MATVIEW, _SEQUENCE, _INDEX, _TYPE, _DOMAIN or _FUNCTION.
	name  relation
	owner string
	table *object
}

func (o object) found() bool { return o.kind != 0 }

// freeSequence reports whether o is a sequence that no column owns.
func (o object) freeSequence() bool { return o.kind == sequenceObject && o.table == nil }

// routine is a function a call reaches: its language, the search_path its own settings give its
// body (empty for none), and whether it is a built-in, of pg_catalog or of an extension.
type routine struct {
	object
	language, searchPath string
	builtin              bool
}

// catalog is what a rule reads of the scratch database: each read runs in the session of the file
// being judged, before the statement runs.
type catalog interface {
	// relation reads the relation that name resolves to (to_regclass). want is the kind of relation
	// the statement names, 0 for any: a catalog that reads a database answers what the name holds
	// whatever it is, and only the grammar test's, which reads none, answers a relation of want.
	relation(name relation, want pg.ObjectType) (object, error)
	// createTarget reads the schema a statement that creates name, temporary or not, creates it in,
	// and the relation that already holds the name there.
	createTarget(name relation, temporary bool) (schema string, held object, err error)
	// inSchema reads the relation named name in schema.
	inSchema(schema, name string) (object, error)
	// children reads the inheritance children and partitions of table, at every depth, or its
	// partitions alone.
	children(table object, partitionsOnly bool) ([]object, error)
	// foreignKeyed reads the tables a foreign key of table references and the tables whose foreign
	// key references table.
	foreignKeyed(table object) ([]object, error)
	// typ reads the type or domain that name resolves to (to_regtype).
	typ(name relation) (object, error)
	// domain reads the first domain that the type ref names reaches: the type itself, or a domain it
	// is built on through the element type of an array, a field of a composite type, the subtype of
	// a range or the range of a multirange, at any depth.
	domain(ref typeRef) (domainUse, error)
	// function reads the function of name whose input argument types are args (to_regprocedure),
	// with its language and whether it is PostgreSQL's or an extension's.
	function(name relation, args []string) (routine, error)
	// functions reads the functions outside pg_catalog and every extension that a call of name can
	// reach.
	functions(name sqltree.FunctionName) ([]routine, error)
	// definition reads a function's CREATE FUNCTION statement (pg_get_functiondef).
	definition(r routine) (string, error)
	// trigger reads the function of table's trigger name.
	trigger(table object, name string) (function object, found bool, err error)
	// triggerFunctions reads the functions that owner owns of each enabled trigger that PostgreSQL
	// did not make for a constraint, on any table.
	triggerFunctions(owner string) ([]routine, error)
	// deferrableTriggers reads the functions of table's enabled deferrable triggers that PostgreSQL
	// did not make for a constraint, which can run at the commit.
	deferrableTriggers(table object) ([]routine, error)
	// writtenTables reads the tables the file's transaction has written rows of so far, by any path
	// (pg_stat_xact_user_tables).
	writtenTables() ([]object, error)
	// settingReaders reads the functions outside pg_catalog and every extension whose body names
	// the custom setting name.
	settingReaders(name string) ([]routine, error)
	// stored reads what PostgreSQL may run for a statement that reads the relation o or, where
	// written is set, writes it (storedRelation), as PostgreSQL deparses it under the session's
	// search_path. A relation of pg_catalog, of information_schema or of an extension has none.
	stored(o object, written bool) (storedRelation, error)
	// under runs read with the session's search_path at searchPath.
	under(searchPath string, read func() error) error
	// outside runs read with each relation name resolved as outside the file's session, with no
	// temporary object.
	outside(read func() error) error
	// persistent runs read with each name resolved in the file's session, and refuses one that
	// resolves there otherwise than after the file, under afterPath, with no temporary object.
	persistent(afterPath string, read func() error) error
	// holdsBody reads whether a function holds text as its body (pg_proc.prosrc).
	holdsBody(text string) (bool, error)
}

// writeReader judges what the statements of one added file change: each rule names the objects a
// statement changes, reads each one's owner in the scratch database, and refuses a change to an
// object of another owner. A change a rule admits on an object that the backstop reads as another
// owner's (the trigger exception's trigger, a publication of the owner's tables) is recorded in
// attributed, by the backstop's key of its catalog row.
type writeReader struct {
	owner            string
	baseSet, headSet *tables.Set
	catalog          catalog
	// functions are the functions baselines of the base and the head, whose writes of other owners'
	// tables the body of another owner's trigger function may make (readTrigger).
	functions functionBaselines
	// later holds the name of each public function that an added file after this one defines: a body
	// this file stores that calls one may run that later body.
	later map[string]bool
	// deferredCalls are the calls of the bodies this file stores, read at its end, when the functions
	// it defines after the body exist.
	deferredCalls []deferredCall
	// bodyPath is the search_path the function of the stored body being read sets, which its
	// deferred calls resolve under.
	bodyPath string
	// holder is the text of the stored body being read (storedText), which its deferred calls carry.
	holder string
	// lateBound is set while the check reads a body that can run after the file, in another session:
	// a function's, but one in the temporary schema (readBody). Its relation names resolve as they
	// will there (catalog.outside), and, for a body a statement of the file runs, also as they do in
	// the file's session; it may call no function of the temporary schema.
	lateBound bool
	// pass is how the body being read resolves its names (readBody): as the statement does, in the
	// file's session as a body that runs after the file too, or as after the file.
	pass readPass
	// ended is set while the file's end reads the bodies the file stored (end), which run after the
	// file, not in its session.
	ended bool
	// stored are the functions the file's CREATE FUNCTION statements stored, by name and argument
	// types, whose bodies the end of the file reads again (end).
	stored []storedFunction
	// mode is the SQL context of the node being checked (migrationFile, migrationBlock, storedBody, calledBody).
	mode       sqlMode
	attributed map[string]bool
	// read holds each body a call of the statement has read, by the search_path its names resolve
	// under and the trigger function whose owner the rules admit the changes of in it (readKey).
	read map[readKey]bool
	// readPath is the search_path that the innermost read under one (under) set: "" for the
	// session's own, which stays as it is while the check reads one statement.
	readPath string
	// triggers is what the statement being judged has read of the triggers a write fires.
	triggers triggerReads
	// acting is the function of another owner's trigger whose body the check is reading, whose
	// owner's changes the rules admit there (asOwner), or nil for the file's owner.
	acting *actingFunction
	// fetched is what the check has read of the catalog for the statement being judged, which
	// answers each read alike until the statement runs (statementReads).
	fetched statementReads
	// wrote is set once the file has a statement that writes rows: its triggers run at the end of
	// the file too, for a constraint trigger that fires at commit (end).
	wrote  bool
	report func(protoreflect.ProtoMessage, error) error
}

func ruleError(_ protoreflect.ProtoMessage, err error) error {
	return err
}

// attribute records a change of the backstop's catalog row key that a rule admitted.
func (w *writeReader) attribute(key string) {
	if w.attributed == nil {
		w.attributed = map[string]bool{}
	}
	w.attributed[key] = true
}

// check checks a write to, an alter, a rename or a drop of the table rel. In the body of another
// owner's trigger function, which writes rows and changes no object, a write of a table that the
// functions baselines list for that function is admitted (actingFunction.lists).
func (w *writeReader) check(rel relation) error {
	if rel.name == "" {
		return fmt.Errorf("cannot read the statement's table target")
	}
	if rel.catalog != "" {
		// A catalog-qualified name can be another name of any relation.
		return w.checkOwner("write or alter", "table", rel, "")
	}
	o, err := w.catalog.relation(rel, pg.ObjectType_OBJECT_TABLE)
	switch {
	case err != nil:
		return err
	case o.kind == pg.ObjectType_OBJECT_TABLE:
		if w.acting.lists(o) {
			return nil
		}
		return w.checkOwner("write or alter", "table", rel, o.owner)
	case o.found():
		// A write to a view runs rules and INSTEAD OF triggers whose writes the check does not read,
		// and a statement that renames or drops a table cannot name a view or a sequence.
		return fmt.Errorf("cannot attribute write or alter %s %q to one owner: it is not a table", objectKind(o.kind), rel)
	}
	if w.mode != migrationFile {
		return fmt.Errorf("table %q does not exist when the check reads the body: it reads each name of a body before the body's statements run", rel)
	}
	return fmt.Errorf("table %q has no owner record and is not created by this migration", rel)
}

func (w *writeReader) write(rel *pg.RangeVar) error {
	return w.check(relationOf(rel))
}

// createMode is what a statement that creates a relation does where a relation already holds the
// name in the schema it creates the relation in.
type createMode uint8

const (
	// createNew: PostgreSQL fails the statement. CREATE with neither IF NOT EXISTS nor OR REPLACE,
	// and the new name of a rename or a move.
	createNew createMode = iota
	// createIfNotExists: PostgreSQL leaves that relation as it is, whatever its kind, and creates
	// nothing. CREATE … IF NOT EXISTS.
	createIfNotExists
	// createOrReplace: PostgreSQL replaces a view of that name, and fails for a relation of any
	// other kind. CREATE OR REPLACE VIEW.
	createOrReplace
)

func ifNotExistsMode(ifNotExists bool) createMode {
	if ifNotExists {
		return createIfNotExists
	}
	return createNew
}

// createRelation checks a statement that creates a relation of kind (a table, a view, a materialized
// view or a sequence) named name, or gives a relation that name by a rename or a move, and reports
// whether it makes a new relation. It first reads what holds the name in the schema PostgreSQL makes
// the relation in (createTarget): a relation of any kind, since the tables, views, materialized
// views, sequences, indexes, composite types and foreign tables of a schema share one namespace, so
// an index or a sequence holds a name as a table does. Where one holds it, PostgreSQL's answer in
// the statement's mode (createMode) gives the judgment: under createIfNotExists the statement is a
// change of that relation, whatever its kind; under createNew and createOrReplace it is a change of
// a relation of the same kind, and is refused for one of another kind. Where none holds it, a new
// relation of public is the owner's whose record or owner file names it, the head's before the
// base's, of any kind (a table record, then a view list, then a sequence list), and one of another
// kind is refused: the head is what the pull request changes, so a base's record of a table does not
// outrank the head's view list. A new relation of another schema is the file's. ALTER SEQUENCE …
// OWNED BY NONE makes a sequence free without giving it a name, so it does not come here:
// alterSequence judges it by the owner file that names the sequence.
func (w *writeReader) createRelation(action string, kind pg.ObjectType, name relation, mode createMode, temporary bool) (bool, error) {
	if name.name == "" {
		return false, fmt.Errorf("cannot read the statement's table target")
	}
	if name.catalog != "" {
		// A catalog-qualified name can be another name of any relation, so it names no new one.
		return false, listedDiagnostic(w.checkOwner(action, objectKind(kind), name, ""), kind)
	}
	schema, held, err := w.catalog.createTarget(name, temporary)
	if err != nil {
		return false, err
	}
	switch {
	case !held.found():
	case mode == createIfNotExists:
		return false, w.checkHeld("create if not exists", name, held)
	case ownerKindOf(held.kind) != ownerKindOf(kind):
		return false, fmt.Errorf("cannot %s %s %q: %s %q holds the name", action, objectKind(kind), name, objectKind(held.kind), name)
	default:
		return false, w.checkHeld(action, name, held)
	}
	if schema != "public" {
		return true, nil
	}
	for _, set := range []*tables.Set{w.headSet, w.baseSet} {
		for _, declared := range relationKinds {
			owner := declared.owner(set, name.name)
			if owner == "" {
				continue
			}
			if declared != ownerKindOf(kind) {
				return false, fmt.Errorf("cannot %s %s %q: the records and owner files name %s %q", action, objectKind(kind), name, declared, name)
			}
			return true, listedDiagnostic(w.checkOwner(action, objectKind(kind), name, owner), kind)
		}
	}
	return true, nil
}

// relationKinds are the kinds of relation that the records and owner files name, in the order in
// which a new name reads them.
var relationKinds = [...]ownerKind{ownerTable, ownerView, ownerSequence}

// checkHeld refuses action on the relation held, which name names, unless the file's owner owns it.
func (w *writeReader) checkHeld(action string, name relation, held object) error {
	return w.checkRelation(action, objectKind(held.kind), name, name, held)
}

func (w *writeReader) checkOwner(action, kind string, object relation, owner string) error {
	admitted := w.admitted()
	if owner == "" || owner == unowned || object.name == "" || admitted == unowned {
		return fmt.Errorf("cannot attribute %s %s %q to one owner", action, kind, object)
	}
	if owner != admitted {
		return fmt.Errorf("owner %q cannot %s %s %q, owned by %q; put it in a migration of its own whose `-- owner:` line names %s", admitted, action, kind, object, owner, owner)
	}
	return nil
}

// tableChange checks a change to object, which is the relation table or a member of it.
func (w *writeReader) tableChange(action, kind string, object, table relation) error {
	if table.catalog != "" {
		return relationDiagnostic(w.checkOwner(action, kind, object, ""), object, table, 0)
	}
	o, err := w.catalog.relation(table, 0)
	if err != nil {
		return err
	}
	return w.checkRelation(action, kind, object, table, o)
}

// relationChange checks a change to the relation name, which the statement names as kind.
func (w *writeReader) relationChange(action string, kind pg.ObjectType, name relation) error {
	if name.catalog != "" {
		return w.checkOwner(action, objectKind(kind), name, "")
	}
	o, err := w.catalog.relation(name, kind)
	if err != nil {
		return err
	}
	return w.checkRelation(action, objectKind(kind), name, name, o)
}

// checkRelation refuses a change to object unless the file's owner owns o, the relation that table
// resolves to and object is or belongs to. A refusal names a relation by its kind, an index or a
// sequence a column owns by the table it belongs to, and a sequence no column owns as such.
func (w *writeReader) checkRelation(action, kind string, object, table relation, o object) error {
	if object == table && o.found() {
		kind = objectKind(o.kind)
	}
	err := w.checkOwner(action, kind, object, o.owner)
	switch {
	case o.table != nil:
		return relationDiagnostic(err, object, o.table.name, o.table.kind)
	case o.freeSequence():
		return listedDiagnostic(err, sequenceObject)
	}
	return relationDiagnostic(err, object, table, o.kind)
}

// relationDiagnostic names the relation, of the given kind, that holds the object a refusal names.
func relationDiagnostic(err error, object, table relation, kind pg.ObjectType) error {
	if err != nil && table.name != "" && object != table {
		err = fmt.Errorf("%w (on %s %q)", err, objectKind(kind), table)
	}
	return err
}

func listedDiagnostic(err error, kind pg.ObjectType) error {
	if err != nil && kind == sequenceObject {
		return fmt.Errorf("%w (sequence has no OWNED BY column)", err)
	}
	return err
}

// objectKind labels an object kind in a diagnostic.
func objectKind(kind pg.ObjectType) string {
	switch kind {
	case indexObject:
		return "index"
	case sequenceObject:
		return "sequence"
	case pg.ObjectType_OBJECT_VIEW:
		return "view"
	case pg.ObjectType_OBJECT_MATVIEW:
		return "materialized view"
	case pg.ObjectType_OBJECT_TYPE:
		return "type"
	case pg.ObjectType_OBJECT_DOMAIN:
		return "domain"
	case pg.ObjectType_OBJECT_COLUMN:
		return "column"
	case pg.ObjectType_OBJECT_TABCONSTRAINT:
		return "constraint"
	case pg.ObjectType_OBJECT_TRIGGER:
		return "trigger"
	case pg.ObjectType_OBJECT_RULE:
		return "rule"
	case pg.ObjectType_OBJECT_POLICY:
		return "policy"
	case pg.ObjectType_OBJECT_FUNCTION, pg.ObjectType_OBJECT_PROCEDURE, pg.ObjectType_OBJECT_ROUTINE:
		return "function"
	default:
		return "table"
	}
}

// objectChange checks a change to an index or a sequence, which belongs to its table, or, for a
// sequence no column owns, to its own owner.
func (w *writeReader) objectChange(action string, kind pg.ObjectType, name relation) error {
	if name.catalog != "" {
		return w.checkOwner(action, objectKind(kind), name, "")
	}
	o, err := w.catalog.relation(name, kind)
	if err != nil {
		return err
	}
	if o.kind != kind {
		return w.checkOwner(action, objectKind(kind), name, "")
	}
	return w.checkRelation(action, objectKind(kind), name, name, o)
}

// checkChildren checks a change that reaches each inheritance child or, with partitionsOnly, each
// partition of the table parent, which object is or belongs to.
func (w *writeReader) checkChildren(action, kind string, object, parent relation, partitionsOnly bool) error {
	table, err := w.catalog.relation(parent, pg.ObjectType_OBJECT_TABLE)
	if err != nil || table.kind != pg.ObjectType_OBJECT_TABLE {
		return err
	}
	children, err := w.catalog.children(table, partitionsOnly)
	if err != nil {
		return err
	}
	for _, child := range children {
		if err := relationDiagnostic(w.checkOwner(action, kind, object, child.owner), object, child.name, child.kind); err != nil {
			return err
		}
	}
	return nil
}

// triggerChange checks a change to trigger on table that runs function. A trigger on a table runs
// its function, so the function's owner may change it: the rule attributes the trigger to the file's
// owner. A view's INSTEAD OF trigger makes the view's writes, which belong to the view's owner, and
// a catalog-qualified name can name any table.
func (w *writeReader) triggerChange(action string, trigger, table relation, function object) error {
	if table.catalog != "" {
		return relationDiagnostic(w.checkOwner(action, "trigger", trigger, ""), trigger, table, 0)
	}
	o, err := w.catalog.relation(table, 0)
	if err != nil {
		return err
	}
	if o.kind == pg.ObjectType_OBJECT_TABLE && function.owner != "" && function.owner == w.owner {
		w.attribute(triggerKey(o.oid, trigger.name))
		return nil
	}
	return w.checkRelation(action, "trigger", trigger, table, o)
}

// priorTrigger reads the function of the trigger on table that a replace or a drop of trigger
// finds.
func (w *writeReader) priorTrigger(table, trigger relation) (object, error) {
	if table.catalog != "" {
		return object{}, nil
	}
	o, err := w.catalog.relation(table, 0)
	if err != nil || !o.found() {
		return object{}, err
	}
	function, _, err := w.catalog.trigger(o, trigger.name)
	return function, err
}

// readPass is how a read resolves its names: as the statement does (statementPass), in the file's
// session for a body that runs after the file too (sessionPass, catalog.persistent), or as after
// the file (outsidePass, catalog.outside). The reads a statement caches are keyed by it.
type readPass uint8

const (
	statementPass readPass = iota
	sessionPass
	outsidePass
)

// inPass runs read in pass.
func (w *writeReader) inPass(pass readPass, read func() error) error {
	outer := w.pass
	w.pass = pass
	defer func() { w.pass = outer }()
	return read()
}

type sqlMode uint8

const (
	// migrationFile is a statement of an added file.
	migrationFile sqlMode = iota
	// migrationBlock is a statement of a DO block, which runs as the file runs.
	migrationBlock
	// storedBody is a statement of a body the file stores, which runs when it is called: its calls
	// are read at the end of the file (deferredCalls).
	storedBody
	// calledBody is a statement of the body of a function a call reaches, read when the call is.
	calledBody
)

func (m sqlMode) body() bool { return m == storedBody || m == calledBody }

// statement judges one statement of the file before it runs, and answers what its rules attributed.
func (w *writeReader) statement(stmt *pg.RawStmt, sql string) (map[string]bool, error) {
	w.attributed = nil
	w.forget()
	err := w.judgeStatement(stmt, sql)
	return w.attributed, err
}

// end reads the calls of the bodies the file stored, and the triggers its writes fire, once its
// statements have run. It reads each body afresh: what the last statement read, it read under the
// search_path that statement started under, which the file's statements may have changed since. A
// constraint trigger that is deferrable and initially deferred runs at the file's commit, after
// every statement was judged, so the end of a file that wrote rows reads the triggers again, as the
// file left them. The stored bodies run after the file, so they are read outside its session alone
// (ended); a deferred trigger runs at the commit, in the file's session, so the owner's trigger
// functions and other owners' deferrable triggers of each table the transaction wrote, by any path,
// are read there too, afresh (forget).
func (w *writeReader) end() error {
	w.forget()
	w.ended = true
	if err := w.checkDeferred(); err != nil {
		return fmt.Errorf("cannot read SQL body: %w", err)
	}
	if err := w.readStored(); err != nil {
		return fmt.Errorf("cannot read SQL body: %w", err)
	}
	w.ended = false
	w.forget()
	if w.wrote {
		if err := w.readTriggers(); err != nil {
			return fmt.Errorf("cannot read SQL body: %w", err)
		}
	}
	written, err := w.catalog.writtenTables()
	if err != nil {
		return err
	}
	for _, o := range written {
		functions, err := w.catalog.deferrableTriggers(o)
		if err != nil {
			return err
		}
		for _, r := range functions {
			if r.builtin || r.owner == w.owner {
				continue
			}
			if err := w.readTrigger(o, r); err != nil {
				return fmt.Errorf("cannot read SQL body: %w", err)
			}
		}
	}
	return nil
}

// storedFunction is a function a CREATE FUNCTION of the file stored, by its name and the types of
// its input arguments.
type storedFunction struct {
	name relation
	args []string
}

// store records the function fn stores, whose body the end of the file reads again (readStored).
func (w *writeReader) store(fn *pg.CreateFunctionStmt) {
	w.stored = append(w.stored, storedFunction{qualifiedName(fn.Funcname), createArguments(fn)})
}

// readStored reads again, as a call of it, the body of each function the file stored that exists at
// the end of the file: the file may have changed what the body's names resolve to after it stored
// it, and the body runs after the file as the file left them. A body the file dropped, or replaced
// by one another of its statements stored, runs as that one does.
func (w *writeReader) readStored() error {
	for _, f := range w.stored {
		o, err := w.catalog.function(f.name, f.args)
		if err != nil {
			return err
		}
		if !o.found() {
			continue
		}
		name := sqltree.FunctionName{Schema: f.name.schema, Name: f.name.name}
		routines, err := w.catalog.functions(name)
		if err != nil {
			return err
		}
		routines = slices.DeleteFunc(routines, func(r routine) bool { return r.oid != o.oid })
		if err := w.readRoutines(name, routines, false); err != nil {
			return fmt.Errorf("%w (through function %s, as the file left it)", err, name)
		}
	}
	return nil
}

// forget drops what the check read for the statement it judged last: the next reads the catalog as
// the statements before it left it.
func (w *writeReader) forget() {
	w.read, w.triggers, w.fetched = nil, triggerReads{}, statementReads{}
}

// judgeStatement judges one statement of an added file, before it runs. A statement other than a
// CREATE FUNCTION or a DO is one command, whose calls, with those of what the relations it reads
// and writes run (command), are read as a command of a body is (resolveCalls).
func (w *writeReader) judgeStatement(stmt *pg.RawStmt, sql string) error {
	root := stmt.Stmt.ProtoReflect()
	if root.WhichOneof(root.Descriptor().Oneofs().Get(0)) == nil {
		return fmt.Errorf("statement kind <empty> has no rule")
	}
	switch n := stmt.Stmt.Node.(type) {
	case *pg.Node_CreateFunctionStmt:
		if err := w.visit(n.CreateFunctionStmt, migrationFile); err != nil {
			return err
		}
		w.store(n.CreateFunctionStmt)
		return w.readBody(stmt.Stmt, statementSource(stmt, sql), storedBody, functionSearchPath(n.CreateFunctionStmt))
	case *pg.Node_DoStmt:
		return w.readBody(stmt.Stmt, statementSource(stmt, sql), migrationBlock, "")
	}
	command, err := w.command(root)
	if err != nil {
		return err
	}
	if err := w.resolveCalls(&command, nil); err != nil {
		return err
	}
	return w.walk(root, migrationFile)
}

func (w *writeReader) readSQL(sql string, mode sqlMode) error {
	parsed, err := pgquery.Parse(sql)
	if err != nil {
		return fmt.Errorf("parse SQL: %w", err)
	}
	return w.readParsedSQL(sql, parsed, mode)
}

// readParsedSQL reads the statements of a body: a DO block's, or a function's.
func (w *writeReader) readParsedSQL(sql string, parsed *pg.ParseResult, mode sqlMode) error {
	for _, stmt := range parsed.Stmts {
		root := stmt.Stmt.ProtoReflect()
		if root.WhichOneof(root.Descriptor().Oneofs().Get(0)) == nil {
			return fmt.Errorf("statement kind <empty> has no rule")
		}
		if mode.body() {
			if err := w.walk(root, mode); err != nil {
				return err
			}
			continue
		}
		var err error
		switch n := stmt.Stmt.Node.(type) {
		case *pg.Node_CreateFunctionStmt:
			if err = w.visit(n.CreateFunctionStmt, mode); err == nil {
				w.store(n.CreateFunctionStmt)
				err = w.readBody(stmt.Stmt, statementSource(stmt, sql), storedBody, functionSearchPath(n.CreateFunctionStmt))
			}
		case *pg.Node_DoStmt:
			err = w.readBody(stmt.Stmt, statementSource(stmt, sql), migrationBlock, "")
		default:
			err = w.walk(root, mode)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func statementSource(stmt *pg.RawStmt, sql string) string {
	end := len(sql)
	if stmt.StmtLen > 0 {
		end = int(stmt.StmtLocation + stmt.StmtLen)
	}
	return sql[stmt.StmtLocation:end]
}

// Match statement targets rather than every RangeVar: a SELECT source or foreign-key
// reference is not a write. Recurse into expressions and CTEs for nested statements.
func (w *writeReader) walk(tree protoreflect.Message, mode sqlMode) error {
	node := tree.Interface()
	if err := w.visit(node, mode); err != nil {
		return err
	}
	var skip protoreflect.Name
	if _, ok := node.(*pg.CreateTableAsStmt); ok {
		skip = "into" // createTableAs checks the relation that the IntoClause names.
	}
	return sqltree.WalkChildren(tree, skip, func(child protoreflect.Message) error { return w.walk(child, mode) })
}

func (w *writeReader) visit(node protoreflect.ProtoMessage, mode sqlMode) error {
	if mode.body() {
		if err := sqltree.CheckStoredStatement(node); err != nil {
			return w.report(node, err)
		}
	}
	return w.report(node, w.checkNode(node, mode))
}

// checkNode judges node in mode by its rule (nodeRule), then what the relations it reads run
// (readRelations).
func (w *writeReader) checkNode(node protoreflect.ProtoMessage, mode sqlMode) error {
	prev := w.mode
	w.mode = mode
	defer func() { w.mode = prev }()
	if err := w.nodeRule(node, mode); err != nil {
		return err
	}
	return w.readRelations(node)
}

func (w *writeReader) nodeRule(node protoreflect.ProtoMessage, mode sqlMode) error {
	switch n := node.(type) {
	case *pg.DropOwnedStmt, *pg.ReassignOwnedStmt:
		return fmt.Errorf("DROP OWNED and REASSIGN OWNED have no statically readable targets")
	case *pg.CreateStmt:
		return w.createTable(n)
	case *pg.CreateForeignTableStmt:
		return w.createTable(n.BaseStmt)
	case *pg.CreateTableAsStmt:
		return w.createTableAs(n)
	case *pg.CreateSchemaStmt:
		return w.createSchema(n)
	case *pg.CreateExtensionStmt:
		return w.createExtension(n)
	case *pg.AlterExtensionStmt:
		return w.platformChange("alter", "extension", n.Extname)
	case *pg.CreateEventTrigStmt:
		if _, err := w.triggerFunction("event trigger", n.Trigname, qualifiedName(n.Funcname)); err != nil {
			return err
		}
		return w.platformChange("create", "event trigger", n.Trigname)
	case *pg.AlterEventTrigStmt:
		return w.platformChange("alter", "event trigger", n.Trigname)
	case *pg.AlterDefaultPrivilegesStmt:
		return nil // The nested GrantStmt checks cascade and the platform owner.
	case *pg.CreatePublicationStmt:
		return w.publication(n.Pubname, n.ForAllTables, n.Pubobjects)
	case *pg.AlterPublicationStmt:
		return w.publication(n.Pubname, n.ForAllTables, n.Pubobjects)
	case *pg.CreateDomainStmt:
		return domainRefusal("create", qualifiedName(n.Domainname))
	case *pg.CreateEnumStmt:
		return w.changeListed("create", pg.ObjectType_OBJECT_TYPE, qualifiedName(n.TypeName), true)
	case *pg.CreateRangeStmt:
		return w.createRange(n)
	case *pg.CompositeTypeStmt:
		return w.changeListed("create", pg.ObjectType_OBJECT_TYPE, relationOf(n.Typevar), true)
	case *pg.DefineStmt:
		return w.define(n)
	case *pg.AlterTypeStmt:
		return w.changeListed("alter", pg.ObjectType_OBJECT_TYPE, qualifiedName(n.TypeName), false)
	case *pg.AlterEnumStmt:
		return w.changeListed("alter", pg.ObjectType_OBJECT_TYPE, qualifiedName(n.TypeName), false)
	case *pg.AlterDomainStmt:
		return domainRefusal("alter", qualifiedName(n.TypeName))
	case *pg.IntoClause:
		return w.createInto(n)
	case *pg.ViewStmt:
		return w.createView(n)
	case *pg.TruncateStmt:
		return w.truncate(n)
	case *pg.AlterTableStmt:
		return w.alterTable(n)
	case *pg.IndexStmt:
		return w.createIndex(n)
	case *pg.CreateSeqStmt:
		return w.createSequence(n)
	case *pg.AlterSeqStmt:
		return w.alterSequence(n)
	case *pg.CreateFunctionStmt:
		return w.createFunction(n)
	case *pg.AlterFunctionStmt:
		return w.functionChange("alter", n.Func)
	case *pg.CreateTrigStmt:
		return w.createTrigger(n)
	case *pg.RuleStmt:
		return w.createRule(n)
	case *pg.CreateStatsStmt:
		return w.createStatistics(n)
	case *pg.CreatePolicyStmt:
		return w.tableChange("create", "policy", relation{name: n.PolicyName}, relationOf(n.Table))
	case *pg.AlterPolicyStmt:
		return w.tableChange("alter", "policy", relation{name: n.PolicyName}, relationOf(n.Table))
	case *pg.RefreshMatViewStmt:
		return w.relationChange("refresh", pg.ObjectType_OBJECT_MATVIEW, relationOf(n.Relation))
	case *pg.GrantStmt:
		return w.grant(n)
	case *pg.AlterTableMoveAllStmt:
		return fmt.Errorf("cannot attribute ALTER %s ALL IN TABLESPACE %q to one owner", objectKind(n.Objtype), n.OrigTablespacename)
	case *pg.ReindexStmt:
		return w.reindex(n)
	case *pg.ClusterStmt:
		return w.cluster(n)
	case *pg.RenameStmt:
		return w.rename(n)
	case *pg.AlterObjectSchemaStmt:
		return w.setSchema(n)
	case *pg.AlterOwnerStmt:
		if n.ObjectType == pg.ObjectType_OBJECT_DOMAIN {
			return domainRefusal("alter", nameTarget(n.Object))
		}
		return w.alterObject("alter owner of", n.ObjectType, n.Relation, n.Object)
	case *pg.AlterObjectDependsStmt:
		return w.alterObject("alter extension dependency of", n.ObjectType, n.Relation, n.Object)
	case *pg.AlterExtensionContentsStmt:
		return w.alterExtensionContents(n)
	case *pg.DropStmt:
		return w.drop(n)
	case *pg.CommentStmt:
		return w.namedChange("comment on", n.Objtype, n.Object)
	case *pg.SecLabelStmt:
		return w.namedChange("set security label on", n.Objtype, n.Object)
	case *pg.CopyStmt:
		if n.IsProgram {
			return fmt.Errorf("COPY PROGRAM is not allowed")
		}
		return w.writeTargets(n)
	case *pg.FuncCall:
		return w.call(n, mode)
	case *pg.VariableSetStmt:
		if mode != calledBody {
			return w.settingChange(n.Name, n.Kind == pg.VariableSetKind_VAR_RESET_ALL)
		}
	case *pg.TypeName:
		return w.typeName(n)
	case *pg.ExecuteStmt, *pg.CallStmt, *pg.DoStmt:
		return fmt.Errorf("cannot read the body executed by %s", sqltree.StatementKind(node))
	}
	if sqltree.IsStoredStatement(node) {
		return w.writeTargets(node)
	}
	if kind := sqltree.StatementKind(node); kind != "" {
		return fmt.Errorf("statement kind %s has no rule", kind)
	}
	return nil
}

// refusedBuiltins lists pg_catalog built-ins that run a query, cursor or relation chosen by their
// arguments, or build the partition key of a relation chosen by OID, so the check refuses each call
// by name instead of trusting its catalog volatility.
var refusedBuiltins = map[string]string{
	"table_to_xml":                   "reads rows of a relation chosen by its argument",
	"table_to_xmlschema":             "reads a relation chosen by its argument",
	"table_to_xml_and_xmlschema":     "reads rows of a relation chosen by its argument",
	"schema_to_xml":                  "reads rows of an unresolved set of relations in a schema",
	"schema_to_xmlschema":            "reads an unresolved set of relations in a schema",
	"schema_to_xml_and_xmlschema":    "reads rows of an unresolved set of relations in a schema",
	"database_to_xml":                "reads rows of an unresolved set of relations in the database",
	"database_to_xmlschema":          "reads an unresolved set of relations in the database",
	"database_to_xml_and_xmlschema":  "reads rows of an unresolved set of relations in the database",
	"query_to_xml":                   "runs a SQL query passed as text",
	"query_to_xmlschema":             "runs a SQL query passed as text",
	"query_to_xml_and_xmlschema":     "runs a SQL query passed as text",
	"cursor_to_xml":                  "fetches from a cursor whose query the check cannot read",
	"cursor_to_xmlschema":            "describes a cursor whose query the check cannot read",
	"ts_stat":                        "runs a SQL query passed as text",
	"ts_rewrite":                     "runs a SQL query passed as text",
	"satisfies_hash_partition":       "builds the partition key of a relation chosen by OID, evaluating constant partition-key expressions",
	"pg_get_partition_constraintdef": "builds the partition key of a relation chosen by OID, evaluating constant partition-key expressions",
}

func refusedBuiltin(name sqltree.FunctionName) error {
	if name.Schema != "" && name.Schema != "pg_catalog" {
		return nil
	}
	reason, refused := refusedBuiltins[name.Name]
	if !refused {
		return nil
	}
	return fmt.Errorf("built-in %s is not allowed: %s", name, reason)
}

// call checks a call of a function: a refused query/cursor/relation-reading built-in by name, a
// built-in that changes an index or a sequence by the owner of what it names, a function of a
// schema through its own body, any other built-in by its rule (sqltree.BuiltinCallRule). A body
// the file stores reads its calls of schema functions at the end of the file, since it may call
// one that the file defines after it. A body that runs after the file (lateBound) may call no
// function of the temporary schema, which no later session holds.
func (w *writeReader) call(fn *pg.FuncCall, mode sqlMode) error {
	name, ok := sqltree.CallName(fn)
	if !ok {
		return fmt.Errorf("unreadable SQL function name")
	}
	if err := refusedBuiltin(name); err != nil {
		return err
	}
	if mode != calledBody && name.Name == "set_config" && (name.Schema == "" || name.Schema == "pg_catalog") {
		setting := constantArgument(fn, 0).GetSval()
		if setting == nil {
			return fmt.Errorf("the file may not call set_config with a setting name it does not hold as a constant")
		}
		if err := w.settingChange(setting.GetSval(), false); err != nil {
			return err
		}
	}
	if w.lateBound && temporarySchema(name.Schema) {
		return fmt.Errorf("a body that runs after the file cannot call %s: its schema exists only in the file's session", name)
	}
	if targetKind := sqltree.ObjectCall(name); targetKind != pg.ObjectType_OBJECT_TYPE_UNDEFINED {
		return w.changeRelationArgument(name.Name, targetKind, fn)
	}
	routines, err := w.readFunctions(name)
	if err != nil {
		return err
	}
	if mode == storedBody && (len(routines) > 0 || !isBuiltin(name)) {
		w.deferCall(name)
		return nil
	}
	if len(routines) > 0 {
		return w.readRoutines(name, routines, mode != calledBody)
	}
	if builtin, ok := sqltree.LookupBuiltin(name); ok {
		_, err := sqltree.BuiltinCallRule(builtin)
		return err
	}
	return fmt.Errorf("unresolved SQL function %s", name)
}

// settingChange judges a change of the setting name (all for RESET ALL) that the file makes, by a
// SET, a RESET or a set_config of its own, in a DO block, or in a function it creates or alters: a
// body that runs in the file's session, another owner's trigger among them, would compute under the
// file's value there and under the runner's after the file. A file may change a setting that
// changes no result (changesNoResult), and a custom setting (a name with a dot) that no function of
// another owner reads, as a trigger function of an owner marks its transaction for its own triggers.
func (w *writeReader) settingChange(name string, all bool) error {
	refusal := fmt.Errorf("the file may not change setting %s: a body that runs in the file's session, another owner's trigger among them, would compute under the file's value there and under the runner's after the file", name)
	name = strings.ToLower(name)
	switch {
	case all:
		return fmt.Errorf("the file may not reset every setting: a body that runs in the file's session, another owner's trigger among them, would compute under the file's values there and under the runner's after the file")
	case changesNoResult(name):
		return nil
	case !strings.Contains(name, "."):
		return refusal
	}
	readers, err := w.catalog.settingReaders(name)
	if err != nil {
		return err
	}
	for _, reader := range readers {
		if reader.owner != w.owner {
			return fmt.Errorf("the file may not change setting %s, which function %s of owner %q reads: it would compute under the file's value in the file's session and under the runner's after the file", name, reader.name, reader.owner)
		}
	}
	return nil
}

func isBuiltin(name sqltree.FunctionName) bool {
	_, ok := sqltree.LookupBuiltin(name)
	return ok
}

func (w *writeReader) changeRelationArgument(action string, kind pg.ObjectType, fn *pg.FuncCall) error {
	if target := sqltree.RelationArgument(fn); target != nil {
		return w.objectChange(action+" on", kind, relationOf(target))
	}
	return fmt.Errorf("cannot attribute %s %s argument to one owner", action, objectKind(kind))
}

func functionObject(kind pg.ObjectType) bool {
	switch kind {
	case pg.ObjectType_OBJECT_FUNCTION, pg.ObjectType_OBJECT_PROCEDURE, pg.ObjectType_OBJECT_ROUTINE:
		return true
	}
	return false
}

func tableObject(kind pg.ObjectType) bool {
	switch kind {
	case pg.ObjectType_OBJECT_TABLE, pg.ObjectType_OBJECT_FOREIGN_TABLE,
		pg.ObjectType_OBJECT_VIEW, pg.ObjectType_OBJECT_MATVIEW:
		return true
	}
	return false
}

func tableMember(kind pg.ObjectType) bool {
	switch kind {
	case pg.ObjectType_OBJECT_COLUMN, pg.ObjectType_OBJECT_POLICY,
		pg.ObjectType_OBJECT_RULE, pg.ObjectType_OBJECT_TRIGGER,
		pg.ObjectType_OBJECT_TABCONSTRAINT:
		return true
	}
	return false
}

func objectRelation(node *pg.Node, member bool) relation {
	parts := node.GetList().GetItems()
	if member && len(parts) > 0 {
		parts = parts[:len(parts)-1]
	}
	return qualifiedName(parts)
}

func memberTarget(node *pg.Node) (relation, relation) {
	parts := node.GetList().GetItems()
	if len(parts) == 0 {
		return relation{}, relation{}
	}
	return qualifiedName(parts[:len(parts)-1]), relation{name: parts[len(parts)-1].GetString_().GetSval()}
}

func qualifiedName(parts []*pg.Node) relation {
	var rel relation
	switch len(parts) {
	case 3:
		rel.catalog = parts[0].GetString_().GetSval()
		parts = parts[1:]
		fallthrough
	case 2:
		rel.schema = parts[0].GetString_().GetSval()
		parts = parts[1:]
		fallthrough
	case 1:
		rel.name = parts[0].GetString_().GetSval()
	}
	return rel
}
