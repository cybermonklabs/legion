package pgmigrate

import (
	"fmt"
	"slices"
	"strings"

	pg_query "github.com/pganalyze/pg_query_go/v6"
)

// lockedRoute is a route a follower could not read because another session's lock on table ended
// the read of the code it runs (deparsed), with why.
type lockedRoute struct {
	table, route, why string
}

// The bits of pg_trigger.tgtype: a row trigger, its timing (before, instead of) and its events,
// which triggerEvent reads.
const (
	triggerRow      = 1
	triggerBefore   = 2
	triggerInsert   = 4
	triggerDelete   = 8
	triggerUpdate   = 16
	triggerTruncate = 32
	triggerInstead  = 64
)

// columnSet is a set of a relation's columns; all stands for every column, ones the census cannot
// name among them.
type columnSet struct {
	all   bool
	names []string
}

func (s columnSet) has(column string) bool { return s.all || slices.Contains(s.names, column) }

// meets says whether s holds any of columns; nil columns are ones the census cannot tell, which
// s can hold.
func (s columnSet) meets(columns []string) bool {
	return s.all || columns == nil || slices.ContainsFunc(columns, s.has)
}

func (s columnSet) empty() bool { return !s.all && len(s.names) == 0 }

// add adds o to s and says whether s grew.
func (s *columnSet) add(o columnSet) bool {
	switch {
	case s.all:
		return false
	case o.all:
		s.all, s.names = true, nil
		return true
	}
	grew := false
	for _, name := range o.names {
		if !slices.Contains(s.names, name) {
			s.names = append(s.names, name)
			grew = true
		}
	}
	return grew
}

// codeWrite is one write of a relation a route makes: its events; for an insert, the columns it
// gives a value (insert), which decide the defaults it runs; for an update, the columns it sets
// (set), which decide the update of triggers that fire and the foreign-key actions it runs, and
// those it sets to DEFAULT (setDefaults), whose defaults it runs. inherits holds the events that
// reach every descendant of the relation, those of an update, a delete or a truncate that names it
// without only, and routes those Postgres routes into the partitions of a partitioned table, only
// or not, those of an insert, its do update and a copy (descendants). level is how the write
// reaches the relation (writeLevel). unfired, for a statement's own insert alone, holds the
// triggers of graph_tuples the census proves run for none of its rows (unfiredTriggers); nil for
// every other write.
type codeWrite struct {
	events           rowWrite
	insert           insertColumns
	set              columnSet
	setDefaults      columnSet
	inherits, routes rowWrite
	level            writeLevel
	unfired          *unfiredTriggers
}

// writeLevel is how a write reaches a relation, which decides what of the relation's code runs. A
// statement, a view's base table write or a foreign key's action that names the relation
// (namedWrite) runs all of it. Postgres fires statement triggers and applies rules only for the
// relation a statement names, so a write that reaches a descendant of that relation
// (descendantWrite) runs the descendant's row triggers, a truncate's triggers, which fire on each
// table a truncate empties, its stored expressions and the actions of the foreign keys that
// reference it. An update that moves a row between partitions runs, on each (movedRow), the row
// triggers of the delete from the one it leaves and of the insert into the one it enters alone.
type writeLevel int

const (
	namedWrite writeLevel = iota
	descendantWrite
	movedRow
)

// inherited is events where rv names its relation without only, so they reach each of its
// descendants, and none under only.
func inherited(rv *pg_query.RangeVar, events rowWrite) rowWrite {
	if rv.GetInh() {
		return events
	}
	return 0
}

// insertColumns are the columns an insert gives a value other than DEFAULT: those of its column
// list (listed) or, with none, the first width columns of the relation, but those at a position
// (of the list, or of the relation) where a row of its values writes DEFAULT (defaultAt). known is
// false where the census cannot tell, so every default can run; every is true where the insert
// gives every column (a copy with no column list).
type insertColumns struct {
	known, every bool
	listed       []string
	width        int
	defaultAt    []bool
}

// insertColumnsOf reads an insert's insertColumns: its column list, and its values rows or its
// query's width, which is unknown where the query selects a *.
func insertColumnsOf(n *pg_query.InsertStmt) insertColumns {
	i := insertColumns{known: true}
	for _, column := range n.GetCols() {
		i.listed = append(i.listed, column.GetResTarget().GetName())
	}
	query := n.GetSelectStmt().GetSelectStmt()
	switch {
	case n.GetSelectStmt() == nil:
		// default values gives no column a value.
	case query != nil && len(query.GetValuesLists()) > 0:
		for _, row := range query.GetValuesLists() {
			items := row.GetList().GetItems()
			i.width = max(i.width, len(items))
			for at, item := range items {
				if item.GetSetToDefault() != nil {
					for len(i.defaultAt) <= at {
						i.defaultAt = append(i.defaultAt, false)
					}
					i.defaultAt[at] = true
				}
			}
		}
	case query != nil:
		i.width = selectWidth(query)
		i.known = i.width >= 0 || i.listed != nil
	default:
		i.known = i.listed != nil
	}
	return i
}

// selectWidth is how many columns query gives, -1 where it selects a * or the census cannot tell.
func selectWidth(query *pg_query.SelectStmt) int {
	if query.GetOp() != pg_query.SetOperation_SETOP_NONE {
		if query.GetLarg() == nil {
			return -1
		}
		return selectWidth(query.GetLarg())
	}
	if rows := query.GetValuesLists(); len(rows) > 0 {
		return len(rows[0].GetList().GetItems())
	}
	for _, target := range query.GetTargetList() {
		for _, field := range target.GetResTarget().GetVal().GetColumnRef().GetFields() {
			if field.GetAStar() != nil {
				return -1
			}
		}
	}
	return len(query.GetTargetList())
}

// defaults is the columns of a relation, columns in order, whose defaults the insert runs: each it
// gives no value, or writes DEFAULT for.
func (i insertColumns) defaults(columns []*codeColumn) columnSet {
	if !i.known {
		return columnSet{all: true}
	}
	if i.every {
		return columnSet{}
	}
	given := map[string]bool{}
	defaultAt := func(at int) bool { return at < len(i.defaultAt) && i.defaultAt[at] }
	if i.listed != nil {
		for at, name := range i.listed {
			if !defaultAt(at) {
				given[name] = true
			}
		}
	} else {
		for at := 0; at < i.width && at < len(columns); at++ {
			if !defaultAt(at) {
				given[columns[at].name] = true
			}
		}
	}
	var set columnSet
	for _, column := range columns {
		if !given[column.name] {
			set.names = append(set.names, column.name)
		}
	}
	return set
}

// writeSeen is what a follower has read of one event of a relation (codeWriteVisit): the columns
// of the writes it read it for, and the defaults they run.
type writeSeen struct {
	set, defaults columnSet
}

// writeCode gathers every route a write runs. For each event of w, it reads the relation's code
// once for each level of the write (writeLevel) and again whenever the columns the event writes
// grow, until no event of any relation grows: the triggers that fire (an update of trigger only
// where the write sets one of its columns or a generated column), the rules of the event, the
// stored expressions of the rows it writes (storedCode), the base tables of a view (throughView),
// and the actions of the foreign keys that reference the relation (keyActions); then the writes it
// makes of the relation's descendants (descendants). A relation no statement the census read
// defines, one an EXECUTE it cannot resolve creates among them, is refused: it can be a view, whose
// base tables the census cannot read. The insert event of a statement's own insert into
// graph_tuples passes over the triggers the census proves run for none of its rows (w.unfired),
// and its code is read apart from that of every other write of the table, which runs them.
func (f *codeFollower) writeCode(r *codeRelation, w codeWrite, route string, s codeScope) {
	if f.err != nil || r.dropped || w.events == 0 {
		return
	}
	if r.kind == "" {
		f.refuse(route, "the census reads no definition of "+f.c.relationName(r)+", so it cannot read what a write to it runs, nor, where it is a view, which tables the write writes")
		return
	}
	if f.fail(f.c.triggers(r)) {
		return
	}
	if w.level != movedRow && f.fail(f.c.expressions(r)) {
		return
	}
	if w.level == namedWrite && f.fail(f.c.loadRules(r)) {
		return
	}
	for _, event := range []rowWrite{insertsRows, updatesRows, deletesRows, truncatesRows} {
		if w.events&event == 0 {
			continue
		}
		var unfired []string
		if event == insertsRows && w.level == namedWrite && w.unfired != nil && r.oid == w.unfired.oid {
			unfired = w.unfired.triggers
		}
		key := codeWriteVisit{relation: r, event: event, level: w.level, generation: f.c.generation, proven: unfired != nil}
		seen := f.writes[key]
		first := seen == nil
		if first {
			seen = &writeSeen{}
			f.writes[key] = seen
		}
		grew := false
		switch event {
		case insertsRows:
			grew = seen.defaults.add(w.insert.defaults(r.columns))
		case updatesRows:
			grew = seen.set.add(w.set)
			grew = seen.defaults.add(w.setDefaults) || grew
		}
		if first || grew {
			f.eventCode(r, event, w.level, unfired, *seen, route, s)
		}
		if f.err != nil {
			return
		}
	}
	// Only an inherited event, or a routed one of a partitioned table, reaches a descendant
	// (descendants).
	if w.inherits != 0 || (w.routes != 0 && r.kind == "p") {
		f.descendants(r, w, route, s)
	}
}

// eventCode reads the code one event of a write of r at level runs, seen being the columns of the
// writes read for it so far, but the triggers of r that unfired names, which the census proves run
// for none of the write's rows (codeWrite.unfired). The row triggers of each partitioned table r is
// a partition of fire too (partitionAncestors), on the clones Postgres makes of them.
func (f *codeFollower) eventCode(r *codeRelation, event rowWrite, level writeLevel, unfired []string, seen writeSeen, route string, s codeScope) {
	set := columnSet{all: seen.set.all, names: slices.Clone(seen.set.names)}
	changed := set
	if event == updatesRows && !set.empty() {
		for _, column := range r.columns {
			if column.generated != nil {
				set.add(columnSet{names: []string{column.name}})
			}
		}
		changed = set
	}
	ancestors, err := f.c.partitionAncestors(r)
	if f.fail(err) {
		return
	}
	instead := false
	fire := func(trigger *codeTrigger, of string) {
		if trigger.enabled != "O" && trigger.enabled != "A" || !triggerEvent(trigger.events, event) {
			return
		}
		// A statement trigger fires only on the relation the statement names, but a truncate's,
		// which fires on each table the truncate empties.
		if trigger.events&triggerRow == 0 && level != namedWrite && event != truncatesRows {
			return
		}
		if event == updatesRows && len(trigger.columns) > 0 && !set.meets(trigger.columns) {
			return
		}
		if trigger.events&triggerInstead != 0 {
			instead = true
		}
		// A before row trigger can change any column of the row it returns, which a foreign key
		// that references the table compares.
		if event == updatesRows && trigger.events&(triggerRow|triggerBefore) == triggerRow|triggerBefore {
			changed = columnSet{all: true}
		}
		fn, err := f.c.triggerFunction(trigger)
		if f.fail(err) {
			return
		}
		step := route + ", whose trigger " + namePart(trigger.name) + of
		if fn == nil {
			f.refuse(step+" runs "+strings.Join(names(trigger.functionName), ".")+"()", "a call it cannot resolve to one body")
			return
		}
		f.function(fn, step+" runs "+fn.label(), s)
	}
	for _, trigger := range r.triggers {
		if f.err != nil {
			return
		}
		if !slices.Contains(unfired, trigger.name) {
			fire(trigger, "")
		}
	}
	for _, ancestor := range ancestors {
		if f.fail(f.c.triggers(ancestor)) {
			return
		}
		for _, trigger := range ancestor.triggers {
			if f.err != nil {
				return
			}
			if trigger.events&triggerRow != 0 {
				fire(trigger, " of its partitioned table "+f.c.relationName(ancestor))
			}
		}
	}
	if f.err != nil || level == movedRow {
		return
	}
	if level == namedWrite {
		for _, rule := range r.rules {
			if f.err != nil {
				return
			}
			if rule.enabled != "O" && rule.enabled != "A" || !ruleEvent(rule.event, event) {
				continue
			}
			instead = instead || rule.instead
			f.ruleCode(rule, route+", which runs the rule "+namePart(rule.name), s)
		}
	}
	f.storedCode(r, event, seen, route, s)
	if r.kind == "v" && event != truncatesRows {
		f.throughView(r, event, instead, route, s)
	}
	f.keyActions(r, event, changed, route, s)
}

// descendants reads the writes w, a write of r, makes of r's descendants, through descendants of
// descendants: each event of w.inherits reaches every child of r (an inheritance child or a
// partition, codeReader.loadChildren), and each of w.routes every partition of a partitioned
// table, which Postgres routes the rows into. The census evaluates no partition bound, so it reads
// every partition. An update that reaches the partitions of a partitioned table can move a row from
// one to another, whatever it sets, since a before update trigger can change the partition key:
// Postgres runs that as a delete from the one and an insert into the other (movedRow). Each
// descendant the catalog holds is recorded as a table the statement writes, with a route that
// names r, the descendant and the write kind (Via "an ancestor"), Conditional, since Postgres
// writes it only where a row reaches it; one a pending migration creates holds no row when the
// census is taken, as for a foreign key's action (keyActions), while the code its write runs is
// still followed. A cycle of links, which only pending statements Postgres refuses can make, is
// read once around.
func (f *codeFollower) descendants(r *codeRelation, w codeWrite, route string, s codeScope) {
	record := func(descendant *codeRelation, events rowWrite, route string) {
		if descendant.oid != 0 {
			f.read.routeTables = append(f.read.routeTables, touch{name: f.c.relationName(descendant), writes: events, route: route, via: "an ancestor", conditional: true})
		}
	}
	seen := map[*codeRelation]bool{r: true}
	var moved []*codeRelation
	var walk func(parent *codeRelation, route string)
	walk = func(parent *codeRelation, route string) {
		events, words := w.inherits, " its child table "
		if parent.kind == "p" {
			events, words = events|w.routes, " its partition "
		}
		if events == 0 || f.fail(f.c.loadChildren(parent)) {
			return
		}
		// A child's write can change the links, so the walk reads the children as they stand here.
		for _, child := range slices.Clone(parent.children) {
			if f.err != nil {
				return
			}
			if child.dropped || seen[child] {
				continue
			}
			seen[child] = true
			if parent.kind == "p" && w.inherits&updatesRows != 0 {
				moved = append(moved, child)
			}
			next := route + ", which " + writeWords(events) + words + f.c.relationName(child)
			record(child, events, next)
			f.writeCode(child, codeWrite{events: events, insert: w.insert, set: w.set, setDefaults: w.setDefaults, level: descendantWrite}, next, s)
			walk(child, next)
		}
	}
	walk(r, route)
	for _, partition := range moved {
		if f.err != nil {
			return
		}
		next := route + ", which can move a row between its partitions, deleting it from and inserting it into " + f.c.relationName(partition)
		record(partition, deletesRows|insertsRows, next)
		f.writeCode(partition, codeWrite{events: deletesRows | insertsRows, insert: insertColumns{known: true, every: true}, level: movedRow}, next, s)
	}
}

// ruleEvent says whether a rule of event fires for writes.
func ruleEvent(event pg_query.CmdType, writes rowWrite) bool {
	switch writes {
	case insertsRows:
		return event == pg_query.CmdType_CMD_INSERT
	case updatesRows:
		return event == pg_query.CmdType_CMD_UPDATE
	case deletesRows:
		return event == pg_query.CmdType_CMD_DELETE
	}
	return false
}

// ruleCode reads the code a rule runs, do also and do instead alike: its condition, and each of
// its actions as a statement the write runs, with the writes, calls, triggers and rules it runs.
func (f *codeFollower) ruleCode(rule *codeRule, route string, s codeScope) {
	if rule.why != "" {
		f.refuse(route, rule.why)
		return
	}
	scope := f.storedScope(rule.path, route, s)
	f.node(rule.where, scope, "")
	for _, action := range rule.actions {
		f.bodySQLNode(action, scope)
	}
	f.dependedCalls(rule.calls, scope)
}

// storedScope is the scope of a stored expression, a view's query or a rule's actions that a
// statement in s runs: names bound under path, and calls run under s's runtime path.
func (f *codeFollower) storedScope(path []string, route string, s codeScope) codeScope {
	runtimePath := s.runtimePath
	if runtimePath == nil {
		runtimePath = f.path(s)
	}
	if path == nil {
		path = runtimePath
	}
	return codeScope{path: path, runtimePath: runtimePath, schemaPath: s.schemaPath, route: route, body: true, conditional: true}
}

// storedExpression reads the calls, operators and casts of e, which the step route names runs,
// with each function outside pg_catalog pg_depend records for it.
func (f *codeFollower) storedExpression(e *codeExpr, route string, s codeScope) {
	if e == nil || f.err != nil {
		return
	}
	node, why := e.tree()
	if why != "" {
		f.refuse(route, why)
		return
	}
	scope := f.storedScope(e.path, route, s)
	f.node(node, scope, "")
	f.dependedCalls(e.calls, scope)
}

// dependedCalls follows each function of oids as a call in s.
func (f *codeFollower) dependedCalls(oids []uint32, s codeScope) {
	for _, oid := range oids {
		if f.err != nil {
			return
		}
		fn, err := f.c.functionOID(oid)
		if f.fail(err) {
			return
		}
		f.function(fn, s.step("calls "+fn.label()), s)
	}
}

// storedCode reads the stored expressions one event of a write of r runs on the rows it writes:
// for an insert or an update, the default of each column it leaves out or sets to DEFAULT (or,
// where the column has none, its domain's), each generation expression, each check, and, for each
// column it gives a value (every column for an insert; for an update, each column it sets and
// each generated column), the length coercion cast of its type where its modifier is set
// (columnLength) and each domain check; for an insert, an update or a delete, where r has
// row-level security on, each policy of the command, of all commands, and of select, which
// Postgres applies where the write reads the rows. Where another session's lock on r ended the
// read of its expressions (codeRelation.exprsLocked), the route is one the census cannot read
// (lockedRoute).
func (f *codeFollower) storedCode(r *codeRelation, event rowWrite, seen writeSeen, route string, s codeScope) {
	if f.err != nil {
		return
	}
	if r.exprsLocked != "" && event != truncatesRows {
		f.locked = append(f.locked, lockedRoute{table: f.c.relationName(r), route: route,
			why: fmt.Sprintf("the census cannot read its stored expressions within the lock and statement timeouts (SQLSTATE %s), since another session holds a lock on %s", r.exprsLocked, f.c.relationName(r))})
		return
	}
	if event == insertsRows || event == updatesRows {
		for _, column := range r.columns {
			if f.err != nil {
				return
			}
			if !seen.defaults.has(column.name) {
				continue
			}
			if column.def != nil {
				f.storedExpression(column.def, route+", which runs the default of "+namePart(column.name), s)
				continue
			}
			domains, err := f.c.columnDomains(column)
			if f.fail(err) {
				return
			}
			for _, d := range domains {
				f.storedExpression(d.def, route+", which runs the default of "+namePart(column.name)+", of the domain "+d.label(), s)
			}
		}
		for _, column := range r.columns {
			f.storedExpression(column.generated, route+", which computes the generated column "+namePart(column.name), s)
		}
		for _, check := range r.checks {
			f.storedExpression(check.expr, route+", which checks the constraint "+namePart(check.name), s)
		}
		for _, column := range r.columns {
			if f.err != nil {
				return
			}
			if event == updatesRows && !seen.set.has(column.name) && column.generated == nil {
				continue
			}
			f.columnLength(column, route, s)
			if f.err != nil {
				return
			}
			domains, err := f.c.columnDomains(column)
			if f.fail(err) {
				return
			}
			for _, d := range domains {
				for _, check := range d.checks {
					f.storedExpression(check.expr, route+", which checks the constraint "+namePart(check.name)+" of the domain "+d.label()+" of "+namePart(column.name), s)
				}
			}
		}
	}
	if !r.rowSecurity || event == truncatesRows {
		return
	}
	command := map[rowWrite]string{insertsRows: "a", updatesRows: "w", deletesRows: "d"}[event]
	for _, p := range r.policies {
		if p.command == command || p.command == "*" || p.command == "r" {
			f.storedExpression(p.using, route+", which applies the policy "+namePart(p.name), s)
			f.storedExpression(p.check, route+", which applies the policy "+namePart(p.name), s)
		}
	}
}

// throughView reads a write of r, a view, as the same write of each relation in the from list of
// its query, through views over views, after the code of the query itself, whose conditions an
// update or a delete evaluates. Postgres writes such a base table where the view is
// automatically updatable and locks it as it plans the write, so the table is one the statement
// names; where an instead of trigger or a do instead rule takes the write over (instead), Postgres
// writes no base table, and the census still reads each, reading more tables than Postgres
// writes, never fewer, but as Conditional. The write reaches the base table's descendants as the
// view's query names it, with or without only (descendants). A view whose query the census cannot
// read is refused.
func (f *codeFollower) throughView(r *codeRelation, event rowWrite, instead bool, route string, s codeScope) {
	if f.err != nil {
		return
	}
	view, err := f.c.viewDefinition(r)
	if f.fail(err) {
		return
	}
	if view.why != "" {
		f.refuse(route, view.why)
		return
	}
	f.viewQuery(r, route+", which runs the view's query", s)
	conditional := s.conditional || s.body || instead
	for _, rv := range fromRelations(view.query.GetSelectStmt()) {
		if f.err != nil {
			return
		}
		base, err := f.c.relation(rv.GetSchemaname(), rv.GetRelname(), view.path)
		if f.fail(err) {
			return
		}
		name := f.c.relationName(base)
		baseRoute := route + ", a view whose query reads " + name
		f.read.routeTables = append(f.read.routeTables, touch{name: name, writes: event, route: baseRoute, via: "a view", conditional: conditional})
		inner := s
		inner.conditional = conditional
		w := codeWrite{events: event, set: columnSet{all: true}, inherits: inherited(rv, event)}
		if event == insertsRows {
			w.inherits, w.routes = 0, insertsRows
		}
		f.writeCode(base, w, baseRoute, inner)
	}
}

// fromRelations is each relation the from list of query names, through its joins, and through the
// queries of a set operation; a subquery's are not, nor a common table expression's name.
func fromRelations(query *pg_query.SelectStmt) []*pg_query.RangeVar {
	if query == nil {
		return nil
	}
	var ctes []string
	for _, cte := range query.GetWithClause().GetCtes() {
		ctes = append(ctes, cte.GetCommonTableExpr().GetCtename())
	}
	var out []*pg_query.RangeVar
	var items func([]*pg_query.Node)
	items = func(list []*pg_query.Node) {
		for _, item := range list {
			if rv := item.GetRangeVar(); rv != nil && (rv.GetSchemaname() != "" || !slices.Contains(ctes, rv.GetRelname())) {
				out = append(out, rv)
			}
			if join := item.GetJoinExpr(); join != nil {
				items([]*pg_query.Node{join.GetLarg(), join.GetRarg()})
			}
		}
	}
	items(query.GetFromClause())
	return append(append(out, fromRelations(query.GetLarg())...), fromRelations(query.GetRarg())...)
}

// fromList follows the query of each view a from list reads (a select's, an update's from, a
// delete's using, a merge's source), through its joins.
func (f *codeFollower) fromList(items []*pg_query.Node, s codeScope) {
	for _, item := range items {
		switch n := item.GetNode().(type) {
		case *pg_query.Node_RangeVar:
			f.readView(n.RangeVar, false, s)
		case *pg_query.Node_JoinExpr:
			f.fromList([]*pg_query.Node{n.JoinExpr.GetLarg(), n.JoinExpr.GetRarg()}, s)
		}
	}
}

// readView follows the query of the view rv names, which a statement reads: a view (relkind v),
// or, for a refresh materialized view, the materialized view whose query it runs.
func (f *codeFollower) readView(rv *pg_query.RangeVar, refresh bool, s codeScope) {
	if rv == nil || f.err != nil {
		return
	}
	path := f.path(s)
	r, err := f.c.lookupRelation(rv.GetSchemaname(), rv.GetRelname(), path)
	if f.fail(err) {
		return
	}
	if r == nil || r.kind != "v" && (!refresh || r.kind != "m") {
		return
	}
	name := rangeName(rv)
	if s.body {
		name = f.c.relationName(r)
	}
	words := "reads the view " + name
	if refresh {
		words = "refreshes the materialized view " + name
	}
	f.viewQuery(r, s.step(words), s)
}

// viewQuery follows the calls of r's query, and the queries of the views it reads, once for each
// generation of the model. A query the census cannot read is refused.
func (f *codeFollower) viewQuery(r *codeRelation, route string, s codeScope) {
	key := codeViewVisit{relation: r, generation: f.c.generation}
	if f.views[key] {
		return
	}
	f.views[key] = true
	view, err := f.c.viewDefinition(r)
	if f.fail(err) {
		return
	}
	if view.why != "" {
		f.refuse(route, view.why)
		return
	}
	scope := f.storedScope(view.path, route, s)
	f.node(view.query, scope, "")
	f.dependedCalls(view.calls, scope)
}

// keyActions reads the writes the actions of the foreign keys that reference r run for one event
// of a write of r: a delete runs each key's on delete action, and an update each key's on update
// action where it changes a column the key references (changed; every key where the census cannot
// tell). Cascade deletes the referencing rows; cascade on update, set null and set default update
// the key's columns there (set default running their defaults), and each such write goes on
// through the keys that reference that table, its triggers, checks, policies and rules (writeCode).
// Postgres runs the action on the table alone (only), but on a partitioned table's partitions
// (descendants). Each table an action writes that the database holds is recorded with a route that
// names the key, as a table the migration writes, Conditional, since Postgres writes it only where
// a referencing row exists. A table a pending migration creates holds no row and has no size to
// judge when the census is taken, so it keeps the reading of a table the key reaches
// (TouchedTable.Through), while the code its write runs is still followed. No action and
// restrict write no row. A truncate fires the truncate triggers of the tables a truncate …
// cascade empties, whose reading stays the foreign key's (TouchedTable.Through).
func (f *codeFollower) keyActions(r *codeRelation, event rowWrite, changed columnSet, route string, s codeScope) {
	if f.err != nil || event != deletesRows && event != updatesRows && event != truncatesRows {
		return
	}
	if f.fail(f.c.incomingKeys(r)) {
		return
	}
	for _, key := range r.keys {
		if f.err != nil {
			return
		}
		if key.from.dropped {
			continue
		}
		name := f.c.relationName(key.from)
		if event == truncatesRows {
			f.writeCode(key.from, codeWrite{events: truncatesRows}, route+", whose foreign key "+namePart(key.name)+" truncates "+name, s)
			continue
		}
		action, on := key.onDelete, "on delete "
		if event == updatesRows {
			action, on = key.onUpdate, "on update "
			if !changed.meets(key.refColumns) {
				continue
			}
		}
		columns := columnSet{names: key.columns, all: key.columns == nil}
		if event == deletesRows && key.setColumns != nil {
			columns = columnSet{names: key.setColumns}
		}
		var w codeWrite
		switch action {
		case "c":
			on += "cascade"
			w = codeWrite{events: updatesRows, set: columns}
			if event == deletesRows {
				w = codeWrite{events: deletesRows}
			}
		case "n":
			on += "set null"
			w = codeWrite{events: updatesRows, set: columns}
		case "d":
			on += "set default"
			w = codeWrite{events: updatesRows, set: columns, setDefaults: columns}
		default:
			continue
		}
		next := route + ", whose foreign key " + namePart(key.name) + " " + writeWords(w.events) + " " + name + " " + on
		if key.from.kind == "p" {
			w.inherits = w.events
		}
		if key.from.oid != 0 {
			f.read.routeTables = append(f.read.routeTables, touch{name: name, writes: w.events, route: next, via: "a key", conditional: true})
		}
		f.writeCode(key.from, w, next, s)
		if f.err != nil {
			return
		}
	}
}
