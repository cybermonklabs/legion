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
// security policy of each table it reads; for each table it writes, and each child and partition
// the write reaches, it also runs each column default and generated column, each check constraint,
// each check constraint and default of its columns' domains, each index expression and predicate,
// each rule's action and each trigger, with its WHEN condition. The catalog holds each of them
// (catalog.stored), bound to the objects it names. The check reads them before the statement, as
// PostgreSQL deparses them under the session's search_path, so each name they hold resolves as
// PostgreSQL resolves it when they run, and judges each as part of the statement: each query,
// rule's action, policy and expression by the rules of the file (judgeStored), each call it makes
// as a call of the statement's command for the rules of a body's order (addStored), and the
// function of each trigger another owner owns as that owner's (readTrigger).

// storedKind is how the check reads a stored text: as a statement (a view's query), as a rule
// (CREATE RULE, whose condition and actions run), as a trigger (CREATE TRIGGER, whose WHEN
// condition runs), or as an expression.
type storedKind uint8

const (
	storedQuery storedKind = iota
	storedRule
	storedTrigger
	storedExpression
)

// storedKinds names each storedKind as the catalog's read of them does (session.stored).
var storedKinds = map[string]storedKind{"query": storedQuery, "rule": storedRule, "trigger": storedTrigger, "expression": storedExpression}

// storedSQL is one stored query or expression of a relation: how it is read, what it is ("the
// query", "policy p", "the default of column x", …), and its text.
type storedSQL struct {
	kind  storedKind
	label string
	text  string
}

// storedRelation is what PostgreSQL may run for a statement that reads or writes one relation: its
// stored queries and expressions, and, for a table it writes, the functions of its enabled triggers
// that PostgreSQL did not make for a constraint.
type storedRelation struct {
	sql      []storedSQL
	triggers []routine
}

// storedTree is a tree of a stored text, with what the text is.
type storedTree struct {
	label string
	tree  protoreflect.Message
}

// storedReads is a storedRelation whose texts are parsed.
type storedReads struct {
	trees    []storedTree
	triggers []routine
}

// storedKey is a read of what a statement that reads a relation, or writes it, runs (storedOf):
// the relation's OID, whether it is written, and the search_path its texts are deparsed under
// (readPath).
type storedKey struct {
	oid     uint32
	written bool
	path    string
}

// storedWalk is a judgment of what a relation runs (judgeStored): the read, the owner it is judged
// as (asOwner), and the SQL mode of the node that reaches the relation.
type storedWalk struct {
	storedKey
	owner string
	mode  sqlMode
}

// statementReads holds what the check has read of the catalog for the statement it judges, which
// answers each read alike until the statement runs: what the relations the statement reads and
// writes run (storedOf) and each judgment of it (judgeStored), the relation each name of those
// reads resolves to and the children of each table they write, by search_path (readRelation,
// readChildren), the functions each call's name reaches, by search_path (readFunctions), each
// function's definition (definition), and the commands of each body, by its text (bodyCommands).
type statementReads struct {
	stored      map[storedKey]storedReads
	walked      map[storedWalk]bool
	relations   map[relationRead]object
	children    map[childrenRead][]object
	functions   map[functionsRead][]routine
	definitions map[uint32]routineDefinition
	bodies      map[string]bodyTrees
}

// functionsRead is a read of the functions a call of name can reach, under the search_path that
// path names (readPath).
type functionsRead struct {
	name sqltree.FunctionName
	path string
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
	if s.kind == storedExpression {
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
	switch s.kind {
	case storedRule:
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
	case storedTrigger:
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
	reads := storedReads{triggers: relation.triggers}
	for _, sql := range relation.sql {
		trees, err := sql.parse()
		if err != nil {
			return storedReads{}, fmt.Errorf("cannot read %s of %s %q: %w", sql.label, objectKind(o.kind), o.name, err)
		}
		for _, tree := range trees {
			reads.trees = append(reads.trees, storedTree{sql.label, tree})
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

// writtenTables reads the tables that a write of node to targets reaches: each table it names, and
// the inheritance children and partitions its rows reach (writeReach), or, for a TRUNCATE without
// ONLY, the children it truncates. A target that is not a table is left to the rule that refuses
// a write of it (check).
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
	return tables, nil
}

// readRelations judges what PostgreSQL runs for each relation node reads (relationsRead): the query
// of a view and the policies of a table (judgeStored).
func (w *writeReader) readRelations(node proto.Message) error {
	for _, rel := range relationsRead(node) {
		o, err := w.readRelation(relationOf(rel), 0)
		if err != nil {
			return err
		}
		if o.found() {
			if err := w.judgeStored(o, false); err != nil {
				return err
			}
		}
	}
	return nil
}

// judgeStored judges what PostgreSQL runs for a statement that reads the relation o, or with
// written writes it, by the rules of the file in the SQL mode of the node that reaches it: each
// stored tree as a statement or an expression of the statement (walk), so each call it makes is a
// call of the statement, and the function of each trigger of a written table that another owner
// owns as that owner's (readFired). A body the file stores runs after the file, with the triggers
// the file left, so its writes read them at the end of the file (checkDeferred). A statement judges
// what a relation runs once for each search_path, owner and mode it reaches it under, so a view
// whose query reads itself through a function ends the read.
func (w *writeReader) judgeStored(o object, written bool) error {
	key := storedWalk{storedKey{o.oid, written, w.readPath}, w.admitted(), w.mode}
	if w.fetched.walked[key] {
		return nil
	}
	if w.fetched.walked == nil {
		w.fetched.walked = map[storedWalk]bool{}
	}
	w.fetched.walked[key] = true
	reads, err := w.storedOf(o, written)
	if err != nil {
		return err
	}
	mode := w.mode
	for _, stored := range reads.trees {
		if err := w.walk(stored.tree, mode); err != nil {
			return fmt.Errorf("%w (through %s of %s %q)", err, stored.label, objectKind(o.kind), o.name)
		}
	}
	if !written {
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

// readTrigger judges the body of r, the function of a trigger of table, by the rule of a trigger's
// function: everything it changes belongs to the function's owner, so the check reads it as a call
// of r in which the rules admit the changes of r's owner (asOwner), and of no owner where no record
// or owner file names r. A function the rules cannot read, of a language other than SQL and
// PL/pgSQL, is refused by its name.
func (w *writeReader) readTrigger(table object, r routine) error {
	owner := r.owner
	if owner == "" {
		owner = unowned
	}
	err := w.asOwner(owner, func() error { return w.readRoutines(r.callName(), []routine{r}, true) })
	if err != nil {
		return fmt.Errorf("%w (through a trigger of %s %q)", err, objectKind(table.kind), table.name)
	}
	return nil
}

// asOwner runs read with owner as the owner whose changes the rules admit (admitted), or the file's
// owner for "".
func (w *writeReader) asOwner(owner string, read func() error) error {
	outer := w.acting
	w.acting = owner
	defer func() { w.acting = outer }()
	return read()
}

// admitted is the owner whose changes the rules admit: the file's, or, in the body of another
// owner's trigger function, that function's owner (readTrigger).
func (w *writeReader) admitted() string {
	if w.acting != "" {
		return w.acting
	}
	return w.owner
}

// command reads one command (readCommand) with what PostgreSQL runs for the relations it reads and
// writes (addStored).
func (w *writeReader) command(tree protoreflect.Message) (bodyCommand, error) {
	c := readCommand(tree)
	return c, w.addStored(&c, tree)
}

// addStored adds to c, the command of tree, what PostgreSQL runs for the relations the command
// reads and writes, and for those the stored trees read and write in turn: each call of a stored
// tree, with the change of search_path a set_config among them makes (readCommand), the writes of
// a rule's action, which fire triggers, and the function of each trigger of a written table that
// another owner owns (fired). The rules of a body's order then read each of them as a call of the
// command (resolveCalls). A stored tree names the relations it reads by their OIDs, not by their
// names, so the names it holds are not the command's.
func (w *writeReader) addStored(c *bodyCommand, tree protoreflect.Message) error {
	seen := map[storedKey]bool{}
	var add func(protoreflect.Message) error
	reach := func(o object, written bool) error {
		key := storedKey{oid: o.oid, written: written}
		if seen[key] {
			return nil
		}
		seen[key] = true
		reads, err := w.storedOf(o, written)
		if err != nil {
			return err
		}
		for _, stored := range reads.trees {
			inner := readCommand(stored.tree)
			c.calls = append(c.calls, inner.calls...)
			c.writes = c.writes || inner.writes
			if err := add(stored.tree); err != nil {
				return err
			}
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
					if err := reach(o, false); err != nil {
						return err
					}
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
				if err := reach(table, true); err != nil {
					return err
				}
			}
			return nil
		})
	}
	return add(tree)
}
