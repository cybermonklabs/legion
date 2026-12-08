package main

import (
	"fmt"
	"slices"

	pg "github.com/pganalyze/pg_query_go/v6"
	"github.com/sjawhar/envoy/internal/dispatch/tables/sqltree"
	pgquery "github.com/wasilibs/go-pgquery"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// A statement runs more than the calls its text spells. PostgreSQL runs the query of each view and
// materialized view it reads, and of each view that query reads in turn, and each row-level
// security policy of each table it reads; for each table it writes, each child and partition the
// write reaches, and each table a foreign key cascades the write to, it also runs each column
// default and generated column, each check constraint, each check constraint and default of its
// columns' domains, each index expression and predicate, each rule's action and each trigger, with
// its WHEN condition; and a statement that rewrites, rebuilds or validates a table evaluates its
// column, check and index expressions over its rows (rebuiltTables). The catalog holds each of them
// (catalog.stored), bound to the objects it names. The check reads them before the statement, as
// PostgreSQL deparses them under the session's search_path, so each name they hold resolves as
// PostgreSQL resolves it when they run, and judges each as part of the statement: each query,
// rule's action, policy and expression by the rules of the file (judgeStored), each call it makes
// as a call of the statement's command for the rules of a body's order (addStored), and the
// function of each trigger another owner owns as that owner's (readTrigger).

// storedSource is what a stored text of a relation is, which says when PostgreSQL runs it (runs)
// and how the check reads it (parse).
type storedSource uint8

const (
	sourceQuery   storedSource = iota // A view's or a materialized view's query.
	sourcePolicy                      // A row-level security policy's expression.
	sourceColumn                      // A column's default or generation expression, or a check constraint or default of its domain.
	sourceCheck                       // A check constraint of the table.
	sourceIndex                       // An index's expression or predicate.
	sourceRule                        // A rule: CREATE RULE, whose condition and actions run.
	sourceTrigger                     // A trigger: CREATE TRIGGER, whose WHEN condition runs.
)

// storedSources names each storedSource as the catalog's read of them does (session.stored).
var storedSources = map[string]storedSource{"query": sourceQuery, "policy": sourcePolicy, "column": sourceColumn,
	"check": sourceCheck, "index": sourceIndex, "rule": sourceRule, "trigger": sourceTrigger}

// storedReach is how a statement reaches a relation: it reads its rows, writes them, or rewrites,
// rebuilds or validates the table, which evaluates its stored expressions over its rows and fires
// none of its triggers or rules (rebuiltTables).
type storedReach uint8

const (
	reachRead storedReach = iota
	reachWrite
	reachRebuild
)

// runs reports whether a statement that reaches a relation so runs a stored text of source.
func (r storedReach) runs(source storedSource) bool {
	switch r {
	case reachRead:
		return source == sourceQuery || source == sourcePolicy
	case reachRebuild:
		return source == sourceColumn || source == sourceCheck || source == sourceIndex
	}
	return true
}

// storedSQL is one stored query or expression of a relation: what it is (source, and a label such
// as "policy p" or "the default of column x"), and its text.
type storedSQL struct {
	source storedSource
	label  string
	text   string
}

// storedRelation is what PostgreSQL may run for a statement that reads or writes one relation: its
// stored queries and expressions, and, for a table it writes, the functions of its enabled triggers
// that PostgreSQL did not make for a constraint, and the tables a foreign key with a referential
// action (CASCADE, SET NULL or SET DEFAULT) on its rows reaches from it.
type storedRelation struct {
	sql      []storedSQL
	triggers []routine
	cascades []object
}

// storedTree is a tree of a stored text, with what the text is.
type storedTree struct {
	source storedSource
	label  string
	tree   protoreflect.Message
}

// storedReads is a storedRelation whose texts are parsed.
type storedReads struct {
	trees    []storedTree
	triggers []routine
	cascades []object
}

// storedKey is a read of what a statement that reads a relation, or writes it, runs (storedOf):
// the relation's OID, whether it is written, and the search_path its texts are deparsed under
// (readPath).
type storedKey struct {
	oid     uint32
	written bool
	path    string
}

// storedWalk is a judgment of what a relation runs (judgeStored): the relation's OID, how the
// statement reaches it, the search_path, the trigger function whose owner the rules admit the
// changes of (acting), and the SQL mode of the node that reaches the relation.
type storedWalk struct {
	oid    uint32
	reach  storedReach
	path   string
	acting uint32
	mode   sqlMode
}

// statementReads holds what the check has read of the catalog for the statement it judges, which
// answers each read alike until the statement runs: what the relations the statement reads and
// writes run (storedOf) and each judgment of it (judgeStored), the relation each name of those
// reads resolves to and the children of each table they write, by search_path (readRelation,
// readChildren), the functions each call's name reaches, by search_path (readFunctions), the domain
// each type name resolves to, by search_path (readDomain), each function's definition (definition),
// and the commands of each body, by its text (bodyCommands).
type statementReads struct {
	stored      map[storedKey]storedReads
	walked      map[storedWalk]bool
	relations   map[relationRead]object
	children    map[childrenRead][]object
	functions   map[functionsRead][]routine
	domains     map[domainRead]object
	definitions map[uint32]routineDefinition
	bodies      map[string]bodyTrees
}

// functionsRead is a read of the functions a call of name can reach, under the search_path that
// path names (readPath).
type functionsRead struct {
	name sqltree.FunctionName
	path string
}

// domainRead is a read of the domain that the type name name resolves to, or whose array it is,
// under the search_path that path names (readPath).
type domainRead struct {
	name, path string
}

// relationRead is a read of the relation that name resolves to, of kind want, under the search_path
// that path names (readPath).
type relationRead struct {
	name relation
	want pg.ObjectType
	path string
}

// childrenRead is a read of the inheritance children or the partitions of the table of OID oid.
type childrenRead struct {
	oid            uint32
	partitionsOnly bool
}

// routineDefinition is a function's CREATE FUNCTION statement (catalog.definition), and its tree.
type routineDefinition struct {
	text string
	stmt *pg.Node
}

// readRelation reads the relation that name resolves to (catalog.relation), once for each search_path
// a statement reads it under.
func (w *writeReader) readRelation(name relation, want pg.ObjectType) (object, error) {
	key := relationRead{name, want, w.readPath}
	if o, ok := w.fetched.relations[key]; ok {
		return o, nil
	}
	o, err := w.catalog.relation(name, want)
	if err != nil {
		return object{}, err
	}
	if w.fetched.relations == nil {
		w.fetched.relations = map[relationRead]object{}
	}
	w.fetched.relations[key] = o
	return o, nil
}

// readChildren reads the inheritance children or the partitions of table (catalog.children) once in
// a statement.
func (w *writeReader) readChildren(table object, partitionsOnly bool) ([]object, error) {
	key := childrenRead{table.oid, partitionsOnly}
	if children, ok := w.fetched.children[key]; ok {
		return children, nil
	}
	children, err := w.catalog.children(table, partitionsOnly)
	if err != nil {
		return nil, err
	}
	if w.fetched.children == nil {
		w.fetched.children = map[childrenRead][]object{}
	}
	w.fetched.children[key] = children
	return children, nil
}

// readFunctions reads the functions a call of name can reach (catalog.functions), once for each
// search_path a statement reads it under.
func (w *writeReader) readFunctions(name sqltree.FunctionName) ([]routine, error) {
	key := functionsRead{name, w.readPath}
	if routines, ok := w.fetched.functions[key]; ok {
		return routines, nil
	}
	routines, err := w.catalog.functions(name)
	if err != nil {
		return nil, err
	}
	if w.fetched.functions == nil {
		w.fetched.functions = map[functionsRead][]routine{}
	}
	w.fetched.functions[key] = routines
	return routines, nil
}

// readDomain reads the domain that the type name resolves to, or whose array it is
// (catalog.domain), once for each search_path a statement reads it under.
func (w *writeReader) readDomain(name string) (object, error) {
	key := domainRead{name, w.readPath}
	if o, ok := w.fetched.domains[key]; ok {
		return o, nil
	}
	o, err := w.catalog.domain(name)
	if err != nil {
		return object{}, err
	}
	if w.fetched.domains == nil {
		w.fetched.domains = map[domainRead]object{}
	}
	w.fetched.domains[key] = o
	return o, nil
}

// definition reads the CREATE FUNCTION statement of r (catalog.definition) and parses it, once in a
// statement.
func (w *writeReader) definition(r routine) (routineDefinition, error) {
	if definition, ok := w.fetched.definitions[r.oid]; ok {
		return definition, nil
	}
	text, err := w.catalog.definition(r)
	if err != nil {
		return routineDefinition{}, err
	}
	parsed, err := pgquery.Parse(text)
	if err != nil {
		return routineDefinition{}, err
	}
	if len(parsed.Stmts) != 1 || parsed.Stmts[0].Stmt.GetCreateFunctionStmt() == nil {
		return routineDefinition{}, fmt.Errorf("expected one CREATE FUNCTION")
	}
	definition := routineDefinition{text, parsed.Stmts[0].Stmt}
	if w.fetched.definitions == nil {
		w.fetched.definitions = map[uint32]routineDefinition{}
	}
	w.fetched.definitions[r.oid] = definition
	return definition, nil
}

// parse reads the trees of s that PostgreSQL runs: a view's query, a rule's condition and actions,
// a trigger's WHEN condition, or an expression.
func (s storedSQL) parse() ([]protoreflect.Message, error) {
	text := s.text
	switch s.source {
	case sourcePolicy, sourceColumn, sourceCheck, sourceIndex:
		text = "select " + text
	}
	parsed, err := pgquery.Parse(text)
	if err != nil {
		return nil, err
	}
	if len(parsed.Stmts) != 1 {
		return nil, fmt.Errorf("expected one statement")
	}
	stmt := parsed.Stmts[0].Stmt
	switch s.source {
	case sourceRule:
		rule := stmt.GetRuleStmt()
		if rule == nil {
			return nil, fmt.Errorf("expected one CREATE RULE")
		}
		var trees []protoreflect.Message
		if rule.WhereClause != nil {
			trees = append(trees, rule.WhereClause.ProtoReflect())
		}
		for _, action := range rule.Actions {
			trees = append(trees, action.ProtoReflect())
		}
		return trees, nil
	case sourceTrigger:
		trigger := stmt.GetCreateTrigStmt()
		if trigger == nil {
			return nil, fmt.Errorf("expected one CREATE TRIGGER")
		}
		if trigger.WhenClause == nil {
			return nil, nil
		}
		return []protoreflect.Message{trigger.WhenClause.ProtoReflect()}, nil
	}
	return []protoreflect.Message{stmt.ProtoReflect()}, nil
}

// storedOf reads what a statement that reads the relation o, or with written writes it, runs
// (catalog.stored), and parses it, once for each search_path a statement reads it under.
func (w *writeReader) storedOf(o object, written bool) (storedReads, error) {
	key := storedKey{o.oid, written, w.readPath}
	if reads, ok := w.fetched.stored[key]; ok {
		return reads, nil
	}
	relation, err := w.catalog.stored(o, written)
	if err != nil {
		return storedReads{}, err
	}
	reads := storedReads{triggers: relation.triggers, cascades: relation.cascades}
	for _, sql := range relation.sql {
		trees, err := sql.parse()
		if err != nil {
			return storedReads{}, fmt.Errorf("cannot read %s of %s %q: %w", sql.label, objectKind(o.kind), o.name, err)
		}
		for _, tree := range trees {
			reads.trees = append(reads.trees, storedTree{sql.source, sql.label, tree})
		}
	}
	if w.fetched.stored == nil {
		w.fetched.stored = map[storedKey]storedReads{}
	}
	w.fetched.stored[key] = reads
	return reads, nil
}

// relationsRead is each relation node reads rows of: each relation of its FROM, of a join in it and
// of a MERGE's source, the table a COPY TO copies, and the materialized view a REFRESH runs the
// query of. A subquery and a CTE are statements of their own, whose relations a walk reads.
func relationsRead(node proto.Message) []*pg.RangeVar {
	var from []*pg.Node
	switch n := node.(type) {
	case *pg.SelectStmt:
		from = n.FromClause
	case *pg.UpdateStmt:
		from = n.FromClause
	case *pg.DeleteStmt:
		from = n.UsingClause
	case *pg.MergeStmt:
		from = []*pg.Node{n.SourceRelation}
	case *pg.CopyStmt:
		if !n.IsFrom && n.Relation.GetRelname() != "" {
			return []*pg.RangeVar{n.Relation}
		}
	case *pg.RefreshMatViewStmt:
		if n.Relation.GetRelname() != "" {
			return []*pg.RangeVar{n.Relation}
		}
	}
	var relations []*pg.RangeVar
	var add func(items []*pg.Node)
	add = func(items []*pg.Node) {
		for _, item := range items {
			switch {
			case item.GetRangeVar().GetRelname() != "":
				relations = append(relations, item.GetRangeVar())
			case item.GetJoinExpr() != nil:
				add([]*pg.Node{item.GetJoinExpr().Larg, item.GetJoinExpr().Rarg})
			case item.GetRangeTableSample() != nil:
				add([]*pg.Node{item.GetRangeTableSample().Relation})
			}
		}
	}
	add(from)
	return relations
}

// writeReach is whether a write of node reaches the inheritance children of the table it names
// without ONLY (an UPDATE, a DELETE and a MERGE that updates or deletes), and whether it routes
// rows to the partitions of a partitioned table (an INSERT, a COPY FROM and a MERGE that inserts).
func writeReach(node proto.Message) (inherited, routed bool) {
	switch n := node.(type) {
	case *pg.UpdateStmt, *pg.DeleteStmt:
		inherited = true
	case *pg.InsertStmt, *pg.CopyStmt:
		routed = true
	case *pg.MergeStmt:
		for _, clause := range n.MergeWhenClauses {
			switch clause.GetMergeWhenClause().GetCommandType() {
			case pg.CmdType_CMD_UPDATE, pg.CmdType_CMD_DELETE:
				inherited = true
			case pg.CmdType_CMD_INSERT:
				routed = true
			}
		}
	}
	return inherited, routed
}

// writtenTables reads the tables that a write of node to targets reaches: each table it names, the
// inheritance children and partitions its rows reach (writeReach), or, for a TRUNCATE without ONLY,
// the children it truncates, and, for a write that updates or deletes rows (changesRows), each
// table a foreign key's referential action reaches from them (cascaded). A target that is not a
// table is left to the rule that refuses a write of it (check).
func (w *writeReader) writtenTables(node proto.Message, targets []*pg.RangeVar) ([]object, error) {
	inherited, routed := writeReach(node)
	_, truncate := node.(*pg.TruncateStmt)
	var tables []object
	for _, target := range targets {
		if target.GetRelname() == "" {
			continue
		}
		table, err := w.readRelation(relationOf(target), pg.ObjectType_OBJECT_TABLE)
		if err != nil {
			return nil, err
		}
		if table.kind != pg.ObjectType_OBJECT_TABLE {
			continue
		}
		tables = append(tables, table)
		all := (inherited || truncate) && target.GetInh()
		if !all && !inherited && !routed {
			continue
		}
		children, err := w.readChildren(table, !all)
		if err != nil {
			return nil, err
		}
		tables = append(tables, children...)
	}
	if !changesRows(node) {
		return tables, nil
	}
	return w.cascaded(tables)
}

// changesRows reports whether a write of node updates or deletes rows, which a foreign key's
// referential action carries to the rows that reference them: an UPDATE, a DELETE, a MERGE that
// updates or deletes, and an INSERT … ON CONFLICT DO UPDATE.
func changesRows(node proto.Message) bool {
	if insert, ok := node.(*pg.InsertStmt); ok {
		return insert.GetOnConflictClause().GetAction() == pg.OnConflictAction_ONCONFLICT_UPDATE
	}
	inherited, _ := writeReach(node)
	return inherited
}

// cascaded adds to tables each table that a foreign key's referential action (CASCADE, SET NULL or
// SET DEFAULT) reaches from one of them, and from each table it adds in turn, since the action
// deletes or updates that table's rows (storedRelation.cascades).
func (w *writeReader) cascaded(tables []object) ([]object, error) {
	seen := map[uint32]bool{}
	for _, table := range tables {
		seen[table.oid] = true
	}
	for pending := slices.Clone(tables); len(pending) > 0; pending = pending[1:] {
		reads, err := w.storedOf(pending[0], true)
		if err != nil {
			return nil, err
		}
		for _, reached := range reads.cascades {
			if !seen[reached.oid] {
				seen[reached.oid] = true
				tables = append(tables, reached)
				pending = append(pending, reached)
			}
		}
	}
	return tables, nil
}

// rebuiltTables reads the tables whose column, check and index expressions node evaluates over their
// rows, firing none of their triggers or rules (reachRebuild): the table of an ALTER TABLE that
// rewrites or validates it (rewrites), with each child it reaches without ONLY; the table of a
// REINDEX of the table or of one of its indexes, and of a CLUSTER, with its partitions; and the
// materialized view a REFRESH fills, whose indexes it rebuilds. VACUUM FULL rewrites a table too, and
// VACUUM has no rule.
func (w *writeReader) rebuiltTables(node proto.Message) ([]object, error) {
	var name relation
	want, partitionsOnly, children := pg.ObjectType(0), true, false
	switch n := node.(type) {
	case *pg.AlterTableStmt:
		if !tableObject(n.Objtype) || !rewrites(n) {
			return nil, nil
		}
		name, partitionsOnly, children = relationOf(n.Relation), false, n.Relation.GetInh()
	case *pg.ReindexStmt:
		switch n.Kind {
		case pg.ReindexObjectType_REINDEX_OBJECT_INDEX:
			name, want = relationOf(n.Relation), indexObject
		case pg.ReindexObjectType_REINDEX_OBJECT_TABLE:
			name, children = relationOf(n.Relation), true
		default:
			return nil, nil
		}
	case *pg.ClusterStmt:
		name, children = relationOf(n.Relation), true
	case *pg.RefreshMatViewStmt:
		name = relationOf(n.Relation)
	default:
		return nil, nil
	}
	if name.name == "" || name.catalog != "" {
		return nil, nil // The rule of the statement refuses a name it cannot read.
	}
	o, err := w.readRelation(name, want)
	if err != nil {
		return nil, err
	}
	if want == indexObject {
		if o.kind != indexObject || o.table == nil {
			return nil, nil
		}
		o = *o.table
	}
	if !o.found() {
		return nil, nil
	}
	tables := []object{o}
	if children && o.kind == pg.ObjectType_OBJECT_TABLE {
		reached, err := w.readChildren(o, partitionsOnly)
		if err != nil {
			return nil, err
		}
		tables = append(tables, reached...)
	}
	return tables, nil
}

// rewrites reports whether an ALTER TABLE has a subcommand that evaluates the table's column, check
// and index expressions over its rows: a change of a column's type or generation expression, a new
// column with a generation expression, an identity or a default, which PostgreSQL may rewrite the
// table to fill, the validation of a constraint, and a change of the table's persistence or access
// method, which rewrites it and rebuilds its indexes.
func rewrites(n *pg.AlterTableStmt) bool {
	for _, item := range n.Cmds {
		cmd := item.GetAlterTableCmd()
		switch cmd.GetSubtype() {
		case pg.AlterTableType_AT_AlterColumnType, pg.AlterTableType_AT_SetExpression, pg.AlterTableType_AT_ValidateConstraint,
			pg.AlterTableType_AT_SetLogged, pg.AlterTableType_AT_SetUnLogged, pg.AlterTableType_AT_SetAccessMethod:
			return true
		case pg.AlterTableType_AT_AddColumn:
			for _, constraint := range cmd.GetDef().GetColumnDef().GetConstraints() {
				switch constraint.GetConstraint().GetContype() {
				case pg.ConstrType_CONSTR_GENERATED, pg.ConstrType_CONSTR_IDENTITY, pg.ConstrType_CONSTR_DEFAULT:
					return true
				}
			}
		}
	}
	return false
}

// readRelations judges what PostgreSQL runs for each relation node reads (relationsRead), and for
// each table it rewrites, rebuilds or validates (rebuiltTables).
func (w *writeReader) readRelations(node proto.Message) error {
	for _, rel := range relationsRead(node) {
		o, err := w.readRelation(relationOf(rel), 0)
		if err != nil {
			return err
		}
		if o.found() {
			if err := w.judgeStored(o, reachRead); err != nil {
				return err
			}
		}
	}
	rebuilt, err := w.rebuiltTables(node)
	if err != nil {
		return err
	}
	for _, table := range rebuilt {
		if err := w.judgeStored(table, reachRebuild); err != nil {
			return err
		}
	}
	return nil
}

// judgeStored judges what PostgreSQL runs for a statement that reaches the relation o so, by the
// rules of the file in the SQL mode of the node that reaches it: each stored tree it runs (runs) as
// a statement or an expression of the statement (walk), so each call it makes is a call of the
// statement, and, for a write, the function of each trigger of the table that another owner owns as
// that owner's (readFired). A body the file stores runs after the file, with the triggers the file
// left, so its writes read them at the end of the file (checkDeferred). A statement judges what a
// relation runs once for each reach, search_path, trigger function read as its owner's and mode it
// reaches it under, so a view whose query reads itself through a function ends the read.
func (w *writeReader) judgeStored(o object, reach storedReach) error {
	key := storedWalk{o.oid, reach, w.readPath, w.acting.id(), w.mode}
	if w.fetched.walked[key] {
		return nil
	}
	if w.fetched.walked == nil {
		w.fetched.walked = map[storedWalk]bool{}
	}
	w.fetched.walked[key] = true
	reads, err := w.storedOf(o, reach != reachRead)
	if err != nil {
		return err
	}
	mode := w.mode
	for _, stored := range reads.trees {
		if !reach.runs(stored.source) {
			continue
		}
		if err := w.walk(stored.tree, mode); err != nil {
			return fmt.Errorf("%w (through %s of %s %q)", err, stored.label, objectKind(o.kind), o.name)
		}
	}
	if reach != reachWrite {
		return nil
	}
	if mode == storedBody {
		call := deferredCall{searchPath: w.bodyPath, fired: o}
		if !slices.Contains(w.deferredCalls, call) {
			w.deferredCalls = append(w.deferredCalls, call)
		}
		return nil
	}
	return w.readFired(o)
}

// readFired judges the function of each trigger of the table o that another owner than the file's
// owns: the file owner's are each read wherever their trigger is (readTriggers). A built-in's or an
// extension's keeps the rules of a built-in, which read no body.
func (w *writeReader) readFired(o object) error {
	reads, err := w.storedOf(o, true)
	if err != nil {
		return err
	}
	for _, r := range reads.triggers {
		if r.builtin || r.owner == w.owner {
			continue
		}
		if err := w.readTrigger(o, r); err != nil {
			return err
		}
	}
	return nil
}

// actingFunction is the function of another owner's trigger whose body the check reads as that
// owner's (readTrigger): its OID, its owner, and the tables of other owners it writes that both
// functions baselines list for it (functionBaselines.known), which the rules admit there.
type actingFunction struct {
	oid    uint32
	owner  string
	writes []string
}

// id is the OID of the function a, or 0 outside one: the file's owner's changes.
func (a *actingFunction) id() uint32 {
	if a == nil {
		return 0
	}
	return a.oid
}

// lists reports whether the functions baselines list a write of the table o for the function a.
func (a *actingFunction) lists(o object) bool {
	return a != nil && o.name.schema == "public" && slices.Contains(a.writes, o.name.name)
}

// readTrigger judges the body of r, the function of a trigger of table, by the rule of a trigger's
// function: everything it changes belongs to the function's owner, so the check reads it as a call
// of r in which the rules admit the changes of r's owner (asOwner), and of no owner where no record
// or owner file names r, and a write of another owner's table that both functions baselines list
// for r. A function the rules cannot read, of a language other than SQL and PL/pgSQL, is refused
// by its name.
func (w *writeReader) readTrigger(table object, r routine) error {
	acting := &actingFunction{oid: r.oid, owner: r.owner, writes: w.functions.known(r)}
	if acting.owner == "" {
		acting.owner = unowned
	}
	err := w.asOwner(acting, func() error { return w.readRoutines(r.callName(), []routine{r}, true) })
	if err != nil {
		return fmt.Errorf("%w (through a trigger of %s %q)", err, objectKind(table.kind), table.name)
	}
	return nil
}

// asOwner runs read with the rules admitting the changes of acting's owner (admitted), or of the
// file's owner for nil.
func (w *writeReader) asOwner(acting *actingFunction, read func() error) error {
	outer := w.acting
	w.acting = acting
	defer func() { w.acting = outer }()
	return read()
}

// admitted is the owner whose changes the rules admit: the file's, or, in the body of another
// owner's trigger function, that function's owner (readTrigger).
func (w *writeReader) admitted() string {
	if w.acting != nil {
		return w.acting.owner
	}
	return w.owner
}

// command reads one command (readCommand) with what PostgreSQL runs for the relations it reads,
// writes and rebuilds (addStored).
func (w *writeReader) command(tree protoreflect.Message) (bodyCommand, error) {
	c := readCommand(tree)
	return c, w.addStored(&c, tree)
}

// addStored adds to c, the command of tree, what PostgreSQL runs for the relations the command
// reads, writes and rebuilds, and for those the stored trees read and write in turn: each call of a
// stored tree it runs, with the change of search_path a set_config among them makes (readCommand),
// the writes of a rule's action, which fire triggers, and the function of each trigger of a written
// table that another owner owns (fired). The rules of a body's order then read each of them as a
// call of the command (resolveCalls). A stored tree names the relations it reads by their OIDs, not
// by their names, so the names it holds are not the command's.
func (w *writeReader) addStored(c *bodyCommand, tree protoreflect.Message) error {
	type reached struct {
		oid   uint32
		reach storedReach
	}
	seen := map[reached]bool{}
	var add func(protoreflect.Message) error
	reach := func(o object, how storedReach) error {
		if seen[reached{o.oid, how}] {
			return nil
		}
		seen[reached{o.oid, how}] = true
		reads, err := w.storedOf(o, how != reachRead)
		if err != nil {
			return err
		}
		for _, stored := range reads.trees {
			if !how.runs(stored.source) {
				continue
			}
			inner := readCommand(stored.tree)
			c.calls = append(c.calls, inner.calls...)
			c.writes = c.writes || inner.writes
			if err := add(stored.tree); err != nil {
				return err
			}
		}
		if how != reachWrite {
			return nil
		}
		for _, r := range reads.triggers {
			if !r.builtin && r.owner != w.owner {
				c.fired = append(c.fired, r)
			}
		}
		return nil
	}
	add = func(tree protoreflect.Message) error {
		return sqltree.Walk(tree, func(m protoreflect.Message) error {
			node := m.Interface()
			for _, rel := range relationsRead(node) {
				o, err := w.readRelation(relationOf(rel), 0)
				if err != nil {
					return err
				}
				if o.found() {
					if err := reach(o, reachRead); err != nil {
						return err
					}
				}
			}
			rebuilt, err := w.rebuiltTables(node)
			if err != nil {
				return err
			}
			for _, table := range rebuilt {
				if err := reach(table, reachRebuild); err != nil {
					return err
				}
			}
			targets, _ := sqltree.WriteTargets(node)
			if len(targets) == 0 {
				return nil
			}
			tables, err := w.writtenTables(node, targets)
			if err != nil {
				return err
			}
			for _, table := range tables {
				if err := reach(table, reachWrite); err != nil {
					return err
				}
			}
			return nil
		})
	}
	return add(tree)
}
