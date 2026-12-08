package pgmigrate

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	pg_query "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// codeScope carries the names and route under which one statement runs. A body's relations are
// resolved under its path; its output names are still the census's names, not the body's aliases.
// conditional says the statement runs in a DO block, in code, or below a view whose writes an
// instead of trigger or a do instead rule takes over, so a table it reaches is Conditional.
// definition says the scope is a definition Postgres stores, of which only the type modifier input
// functions of the types it names with modifiers (typmod) and the input functions of its literals
// run now (definitionLiterals).
type codeScope struct {
	path        []string
	runtimePath []string
	schemaPath  []string
	route       string
	body        bool
	conditional bool
	definition  bool
	line        int
}

func (s codeScope) step(words string) string {
	if strings.Count(s.route, " ") == 1 {
		return s.route + " " + words
	}
	return s.route + ", which " + words
}

type codeVisit struct {
	function   *codeFunction
	path       string
	generation uint64
}

// codeWriteVisit is one event of a relation a follower has read the code of, at a generation of
// the model and at a level of the write (writeLevel), whose code differs, and proven where the
// write passes over triggers the census proves run for none of its rows (codeWrite.unfired), whose
// code differs from every other write's; writeSeen holds the columns it has read that code for.
type codeWriteVisit struct {
	relation   *codeRelation
	event      rowWrite
	level      writeLevel
	generation uint64
	proven     bool
}

// codeViewVisit is one view whose query a follower has read, at a generation of the model.
type codeViewVisit struct {
	relation   *codeRelation
	generation uint64
}

// codeFollower reads the code one statement runs. typed holds the literals whose column's type it
// reads (columnLiterals), not as untyped ones, and literals the generations and paths it has read
// an untyped literal under (literal). err is its first fatal error (fail). proven is the statement
// itself where it is an insert whose rows the census proves the triggers of unfired run for none
// of (unfiredTriggers), and nil otherwise.
type codeFollower struct {
	c        *codeReader
	read     *censusReading
	seen     map[codeVisit]bool
	active   map[codeVisit]uint64
	writes   map[codeWriteVisit]*writeSeen
	views    map[codeViewVisit]bool
	typed    map[*pg_query.A_Const]bool
	literals map[string]bool
	locked   []lockedRoute
	why      string
	err      error
	proven   *pg_query.InsertStmt
	unfired  *unfiredTriggers
}

// follow reads the code statement number runs into read: its routes, the refusal of the first
// route it cannot read (unread), and each route whose stored expressions another session's lock
// kept it from reading (locked), which Census refuses only where it does not refuse the table for
// that lock. unfired, nil where the census proves nothing of the statement, holds the triggers of
// graph_tuples the census proves the statement, an insert into it, runs for none of the rows of
// (unfiredTriggers): the follower passes over them for that insert's own write of the table alone.
func (c *codeReader) follow(s statement, number int, read *censusReading, unfired *unfiredTriggers) error {
	f := &codeFollower{c: c, read: read, seen: map[codeVisit]bool{}, active: map[codeVisit]uint64{}, writes: map[codeWriteVisit]*writeSeen{}, views: map[codeViewVisit]bool{},
		typed: map[*pg_query.A_Const]bool{}, literals: map[string]bool{}}
	if unfired != nil {
		f.proven, f.unfired = s.tree.GetInsertStmt(), unfired
	}
	f.node(s.tree, codeScope{route: fmt.Sprintf("statement %d", number)}, s.text)
	if f.err != nil {
		return f.err
	}
	refusal := func(why string) string {
		return fmt.Sprintf("the census cannot read the code that statement %d of the migration (%q) runs: %s", number, firstLine(s.text), why)
	}
	if f.why != "" {
		read.unread = append(read.unread, refusal(f.why))
	}
	for _, locked := range f.locked {
		read.locked = append(read.locked, lockedRefusal{table: locked.table, refusal: refusal(locked.route + ": " + locked.why)})
	}
	return nil
}

// fail records err as the follower's fatal error where it has none yet, so the first error stands
// and no later step's error or nil replaces it; it says whether the follower has one.
func (f *codeFollower) fail(err error) bool {
	if f.err == nil {
		f.err = err
	}
	return f.err != nil
}

func (f *codeFollower) refuse(route, why string) {
	if f.why == "" {
		f.why = route + ": " + why
	}
}
func (f *codeFollower) path(s codeScope) []string {
	if s.path != nil {
		return s.path
	}
	path, err := f.c.searchPath()
	f.fail(err)
	return path
}

// message visits only expressions that run now. Definitions that store an expression for a later
// write, read or call (a function, a trigger, a view, a rule, a policy, a domain, a table's
// columns and constraints) are model updates, not calls; their type modifier input functions and
// the input functions of their literals run now as Postgres stores them (definitionLiterals).
// A write runs what writeCode gathers for it, and a read of a view its query (fromList); a write
// whose target the statement's own reading does not name, a merge's or a copy … from's, records it
// (target). Index definitions run their expressions now. A literal runs the input function of the
// type Postgres reads it as, and what that function reads and calls (typeInput): an explicit
// coercion's type (coercion), the type of the column a write gives it (columnLiterals) and, for an
// untyped literal elsewhere, every type's and every domain's checks (literal); a copy … from's data
// runs the input function of each column it fills (copiedValues). Nulls need only non-strict input
// functions. A type named with modifiers runs its type modifier input function (typmod), and a
// write to a column whose type modifier is set runs the length coercion cast of its type
// (columnLength). Other implicit operators and coercions absent from the raw tree are not followed.
func (f *codeFollower) node(n *pg_query.Node, s codeScope, text string) {
	if n == nil || f.err != nil {
		return
	}
	_, m, ok := nodeOf(n)
	if !ok {
		return
	}
	f.message(m, s, text)
}

func (f *codeFollower) children(m protoreflect.Message, s codeScope) {
	fields := m.Descriptor().Fields()
	for i := range fields.Len() {
		if f.err != nil {
			return
		}
		fd := fields.Get(i)
		if fd.Kind() != protoreflect.MessageKind || !m.Has(fd) {
			continue
		}
		v := m.Get(fd)
		if fd.IsList() {
			list := v.List()
			for j := range list.Len() {
				f.message(list.Get(j).Message(), s, "")
			}
		} else {
			f.message(v.Message(), s, "")
		}
	}
}

func (f *codeFollower) message(m protoreflect.Message, s codeScope, text string) {
	if m == nil || !m.IsValid() || f.err != nil {
		return
	}
	if s.definition {
		f.definitionLiterals(m, s)
		return
	}
	switch m.Interface().(type) {
	case *pg_query.CreateFunctionStmt, *pg_query.AlterFunctionStmt, *pg_query.CreateTrigStmt,
		*pg_query.DropStmt, *pg_query.RenameStmt, *pg_query.AlterObjectSchemaStmt,
		*pg_query.CreateStmt, *pg_query.AlterTableStmt, *pg_query.DefineStmt, *pg_query.CreateCastStmt,
		*pg_query.ViewStmt, *pg_query.RuleStmt, *pg_query.CreatePolicyStmt, *pg_query.AlterPolicyStmt,
		*pg_query.CreateDomainStmt, *pg_query.AlterDomainStmt, *pg_query.CreateTableAsStmt,
		*pg_query.CompositeTypeStmt, *pg_query.CreateEnumStmt, *pg_query.CreateRangeStmt, *pg_query.CreateExtensionStmt, *pg_query.AlterExtensionStmt,
		*pg_query.AlterExtensionContentsStmt:
		f.c.generation++
	}
	switch n := m.Interface().(type) {
	case *pg_query.Node:
		f.node(n, s, text)
		return
	case *pg_query.CreateFunctionStmt:
		body, err := f.c.createFunction(n, text, f.path(s))
		f.fail(err)
		f.definition(s, functionLiterals(n, body)...)
		return
	case *pg_query.AlterFunctionStmt:
		f.fail(f.c.alterFunction(n, f.path(s)))
		return
	case *pg_query.FuncCall:
		f.call(n, false, s)
	case *pg_query.CallStmt:
		f.call(n.GetFunccall(), true, s)
		for _, arg := range n.GetFunccall().GetArgs() {
			f.node(arg, s, "")
		}
		return
	case *pg_query.A_Expr:
		op := n.GetName()
		if len(op) > 0 {
			f.operator(op, s)
		}
		if n.GetKind() >= pg_query.A_Expr_Kind_AEXPR_BETWEEN && n.GetKind() <= pg_query.A_Expr_Kind_AEXPR_NOT_BETWEEN_SYM {
			for _, name := range []string{"<", ">", "=", "<=", ">="} {
				f.operator([]*pg_query.Node{pg_query.MakeStrNode(name)}, s)
			}
		}
	case *pg_query.SubLink:
		if len(n.GetOperName()) > 0 {
			f.operator(n.GetOperName(), s)
		} else if n.GetSubLinkType() == pg_query.SubLinkType_ANY_SUBLINK {
			f.operator([]*pg_query.Node{pg_query.MakeStrNode("=")}, s)
		}
	case *pg_query.SortBy:
		if len(n.GetUseOp()) > 0 {
			f.operator(n.GetUseOp(), s)
		}
	case *pg_query.TypeCast:
		f.cast(n.GetTypeName(), s)
		// The literal a coercion reads is the coercion's (coercion), not an untyped one.
		if n.GetArg().GetAConst() == nil {
			f.node(n.GetArg(), s, "")
		}
		return
	case *pg_query.A_Const:
		if n.GetIsnull() || n.GetSval() != nil && !f.typed[n] {
			f.literal(s, n.GetIsnull())
		}
		return
	case *pg_query.TypeName:
		f.namedTypmod(n, s)
		return
	case *pg_query.DefElem:
		// Option values are words Postgres reads, not expressions it runs.
		return
	case *pg_query.DoStmt:
		f.do(n, s)
		return
	case *pg_query.SelectStmt:
		f.fromList(n.GetFromClause(), s)
	case *pg_query.InsertStmt:
		w := codeWrite{events: insertsRows, insert: insertColumnsOf(n)}
		if n == f.proven {
			w.unfired = f.unfired
		}
		literals := insertLiterals(n)
		if n.GetOnConflictClause().GetAction() == pg_query.OnConflictAction_ONCONFLICT_UPDATE {
			w.events |= updatesRows
			w.set, w.setDefaults = setColumns(n.GetOnConflictClause().GetTargetList())
			literals = append(literals, setLiterals(n.GetOnConflictClause().GetTargetList())...)
		}
		// Postgres routes the rows of an insert, and of its do update, into the partitions of a
		// partitioned table, and into no inheritance child; an insert names no only.
		w.routes = w.events
		f.childrenTyped(m, f.write(n.GetRelation(), w, literals, s), s)
		return
	case *pg_query.UpdateStmt:
		w := codeWrite{events: updatesRows, inherits: inherited(n.GetRelation(), updatesRows)}
		w.set, w.setDefaults = setColumns(n.GetTargetList())
		typed := f.write(n.GetRelation(), w, setLiterals(n.GetTargetList()), s)
		f.fromList(n.GetFromClause(), s)
		f.childrenTyped(m, typed, s)
		return
	case *pg_query.DeleteStmt:
		f.write(n.GetRelation(), codeWrite{events: deletesRows, inherits: inherited(n.GetRelation(), deletesRows)}, nil, s)
		f.fromList(n.GetUsingClause(), s)
	case *pg_query.TruncateStmt:
		for _, r := range n.GetRelations() {
			f.write(r.GetRangeVar(), codeWrite{events: truncatesRows, inherits: inherited(r.GetRangeVar(), truncatesRows)}, nil, s)
		}
	case *pg_query.MergeStmt:
		// Each insert of a merge can leave out other columns, so every default can run.
		w := codeWrite{insert: insertColumns{}}
		for _, clause := range n.GetMergeWhenClauses() {
			c := clause.GetMergeWhenClause()
			switch c.GetCommandType() {
			case pg_query.CmdType_CMD_INSERT:
				w.events |= insertsRows
			case pg_query.CmdType_CMD_UPDATE:
				w.events |= updatesRows
				set, defaults := setColumns(c.GetTargetList())
				w.set.add(set)
				w.setDefaults.add(defaults)
			case pg_query.CmdType_CMD_DELETE:
				w.events |= deletesRows
			}
		}
		// Only keeps a merge's update and delete to the table it names, but its insert is routed
		// into the partitions all the same. Every merge locks its target, one whose actions write
		// nothing among them.
		w.routes, w.inherits = w.events&insertsRows, inherited(n.GetRelation(), w.events&^insertsRows)
		words := writeWords(w.events)
		if w.events == 0 {
			words = "locks"
		}
		f.target(n.GetRelation(), w.events, words, s)
		f.write(n.GetRelation(), w, nil, s)
		f.fromList([]*pg_query.Node{n.GetSourceRelation()}, s)
	case *pg_query.CopyStmt:
		if n.GetIsFrom() {
			f.copyFrom(n, s)
		}
	case *pg_query.RefreshMatViewStmt:
		if !n.GetSkipData() {
			f.readView(n.GetRelation(), true, s)
		}
		return
	case *pg_query.CreateTrigStmt:
		f.createTrigger(n, s)
		f.definition(s, n.GetWhenClause())
		return
	case *pg_query.DropStmt:
		f.drop(n, s)
		return
	case *pg_query.RenameStmt:
		f.rename(n, s)
		return
	case *pg_query.AlterObjectSchemaStmt:
		f.setSchema(n, s)
		return
	case *pg_query.CreateStmt:
		as := " as a child table of"
		if n.GetPartbound() != nil {
			as = " as a partition of"
		}
		for _, parent := range n.GetInhRelations() {
			words := "creates " + f.named(n.GetRelation(), s) + as
			if n.GetPartbound() != nil {
				f.defaultTarget(parent.GetRangeVar(), s)
			}
			f.target(parent.GetRangeVar(), 0, words, s)
		}
		f.createTable(n, s)
		// The new table holds no row: its column defaults and constraints are only stored.
		if n.GetPartbound() != nil {
			f.message(n.GetPartbound().ProtoReflect(), s, "")
		}
		f.definition(s, n.GetTableElts()...)
		if n.GetPartspec() != nil {
			definition := s
			definition.definition = true
			f.message(n.GetPartspec().ProtoReflect(), definition, "")
		}
		return
	case *pg_query.AlterTableStmt:
		f.alterTable(n, s)
		return
	case *pg_query.ViewStmt:
		f.fail(f.c.createView(n.GetView(), "v", n.GetReplace(), n.GetQuery(), f.path(s)))
		f.definition(s, n.GetQuery())
		return
	case *pg_query.RuleStmt:
		f.fail(f.c.createRule(n, f.path(s)))
		f.definition(s, append([]*pg_query.Node{n.GetWhereClause()}, n.GetActions()...)...)
		return
	case *pg_query.CreatePolicyStmt:
		f.fail(f.c.createPolicy(n, f.path(s)))
		f.definition(s, n.GetQual(), n.GetWithCheck())
		return
	case *pg_query.AlterPolicyStmt:
		f.fail(f.c.alterPolicy(n, f.path(s)))
		f.definition(s, n.GetQual(), n.GetWithCheck())
		return
	case *pg_query.CreateDomainStmt:
		f.fail(f.c.createDomain(n, f.path(s)))
		f.namedTypmod(n.GetTypeName(), s)
		f.definition(s, n.GetConstraints()...)
		return
	case *pg_query.AlterDomainStmt:
		f.alterDomain(n, s)
		return
	case *pg_query.DefineStmt:
		switch n.GetKind() {
		case pg_query.ObjectType_OBJECT_OPERATOR:
			f.fail(f.c.operator(n, f.path(s)))
		case pg_query.ObjectType_OBJECT_TYPE:
			f.fail(f.c.defineType(n, f.path(s)))
		case pg_query.ObjectType_OBJECT_AGGREGATE:
			fn, err := f.c.createAggregate(n, f.path(s))
			if f.fail(err) {
				return
			}
			f.initialStates(fn.aggregate, s.step("creates the aggregate "+fn.label()), false, s)
		}
		return
	case *pg_query.CompositeTypeStmt:
		f.c.createComposite(n, f.path(s))
		f.definition(s, n.GetColdeflist()...)
		return
	case *pg_query.CreateEnumStmt:
		f.c.createEnum(n, f.path(s))
		return
	case *pg_query.CreateRangeStmt:
		f.fail(f.c.createRange(n, f.path(s)))
		return
	case *pg_query.CreateExtensionStmt:
		installs, err := f.c.createExtension(n)
		if !f.fail(err) && installs {
			f.refuse(s.step("creates the extension "+n.GetExtname()), "the census cannot read the extension's install script")
		}
		return
	case *pg_query.AlterExtensionStmt:
		f.c.updateExtension(n.GetExtname())
		f.refuse(s.step("updates the extension "+n.GetExtname()), "the census cannot read the extension's update script")
		return
	case *pg_query.AlterExtensionContentsStmt:
		switch n.GetObjtype() {
		case pg_query.ObjectType_OBJECT_FUNCTION, pg_query.ObjectType_OBJECT_PROCEDURE, pg_query.ObjectType_OBJECT_ROUTINE, pg_query.ObjectType_OBJECT_AGGREGATE:
			f.fail(f.c.changeMembership(n, f.path(s)))
		}
		return
	case *pg_query.CreateCastStmt:
		path := f.path(s)
		source, _, err := f.c.typeOf(n.GetSourcetype(), path)
		if f.fail(err) {
			return
		}
		target, _, err := f.c.typeOf(n.GetTargettype(), path)
		if f.fail(err) {
			return
		}
		if f.fail(f.c.loadCasts(target)) {
			return
		}
		if n.GetFunc() != nil {
			f.c.casts[target] = append(f.c.casts[target], &codeCast{source: source, function: n.GetFunc(), path: slices.Clone(path)})
		}
		return
	case *pg_query.CreateTableAsStmt:
		f.createTableAs(n, s)
		if n.GetInto().GetSkipData() {
			f.definition(s, n.GetQuery())
		} else {
			f.node(n.GetQuery(), s, "")
		}
		return
	case *pg_query.ExplainStmt:
		analyze := false
		for _, option := range n.GetOptions() {
			d := option.GetDefElem()
			if d.GetDefname() == "analyze" && defBoolean(d) {
				analyze = true
				break
			}
		}
		// An explain without analyze plans its query, which reads its literals, and runs nothing.
		if analyze {
			f.node(n.GetQuery(), s, "")
		} else {
			f.definition(s, n.GetQuery())
		}
		return
	case *pg_query.PrepareStmt:
		f.c.prepared[n.GetName()] = n.GetQuery()
		f.definition(s, n.GetQuery())
		return
	case *pg_query.ExecuteStmt:
		if query := f.c.prepared[n.GetName()]; query != nil {
			if s.body {
				f.bodySQLNode(query, s)
			} else {
				f.node(query, s, "")
			}
		} else {
			f.refuse(s.step("executes "+namePart(n.GetName())), "a prepared statement whose code the census cannot read")
		}
	case *pg_query.VariableSetStmt:
		return
	}
	f.children(m, s)
}

// setColumns reads an update's set list (or a do update's): the columns it sets, and those it sets
// to DEFAULT, whose defaults it runs, a multiple-column assignment's DEFAULT among them.
func setColumns(targets []*pg_query.Node) (set, defaults columnSet) {
	for _, target := range targets {
		t := target.GetResTarget()
		set.names = append(set.names, t.GetName())
		if assignedValue(t).GetSetToDefault() != nil {
			defaults.names = append(defaults.names, t.GetName())
		}
	}
	return set, defaults
}

// assignedValue is the value a set list's target gives its column: a multiple-column
// assignment's value for the column, (a, b) = (1, DEFAULT) giving b its DEFAULT, where its source
// is a row of values; its own value otherwise.
func assignedValue(t *pg_query.ResTarget) *pg_query.Node {
	value := t.GetVal()
	if m := value.GetMultiAssignRef(); m != nil {
		if row := m.GetSource().GetRowExpr(); row != nil && m.GetColno() >= 1 && int(m.GetColno()) <= len(row.GetArgs()) {
			value = row.GetArgs()[m.GetColno()-1]
		}
	}
	return value
}

func (f *codeFollower) call(call *pg_query.FuncCall, procedure bool, s codeScope) {
	path := f.path(s)
	if f.err != nil {
		return
	}
	// A call with within group passes an ordered-set aggregate its aggregated arguments in that
	// order by, after its direct ones, and Postgres resolves it by both (ParseFuncOrColumn).
	count := len(call.GetArgs())
	if call.GetAggWithinGroup() {
		count += len(call.GetAggOrder())
	}
	found, err := f.c.candidates(call.GetFuncname(), count, procedure, path)
	if f.fail(err) {
		return
	}
	_, name := nameParts(call.GetFuncname())
	route := s.step("calls " + namePart(name) + "(...)")
	if len(found) == 0 {
		f.refuse(route, "a call it cannot resolve to one body")
		return
	}
	if len(found) > 1 {
		for _, candidate := range found {
			if !candidate.judgedNative() {
				f.refuse(route, "a call it cannot resolve to one body")
				return
			}
		}
		for _, candidate := range found {
			f.function(candidate, s.step("calls "+candidate.label()), s)
			if f.err != nil {
				return
			}
		}
		return
	}
	// Parameter defaults, like an SQL-standard body, bind their names at definition time.
	// They run in the caller only for arguments it leaves out.
	fn := found[0]
	if fn.defaults > 0 && len(call.GetArgs()) < len(fn.args) && (fn.language == "sql" || fn.language == "plpgsql") {
		if f.fail(f.c.body(fn)) {
			return
		}
	}
	if fn.node != nil && len(call.GetArgs()) < len(fn.args) {
		positional := 0
		named := map[string]bool{}
		for _, arg := range call.GetArgs() {
			if name := arg.GetNamedArgExpr(); name != nil {
				named[name.GetName()] = true
			} else {
				positional++
			}
		}
		position := 0
		for _, parameter := range fn.node.GetParameters() {
			p := parameter.GetFunctionParameter()
			if p.GetMode() == pg_query.FunctionParameterMode_FUNC_PARAM_OUT || p.GetMode() == pg_query.FunctionParameterMode_FUNC_PARAM_TABLE {
				continue
			}
			if position >= positional && !named[p.GetName()] && p.GetDefexpr() != nil {
				f.node(p.GetDefexpr(), codeScope{path: fn.boundPath, runtimePath: s.runtimePath, schemaPath: s.schemaPath, route: s.step("calls "+fn.label()) + ", whose argument default"}, "")
			}
			position++
		}
	}
	f.function(found[0], s.step("calls "+found[0].label()), s)
}

func (f *codeFollower) function(fn *codeFunction, route string, s codeScope) {
	if f.err != nil {
		return
	}
	if fn.dropped {
		f.refuse(route, "a call it cannot resolve to one body")
		return
	}
	if why := f.c.updatedFunction(fn); why != "" {
		f.refuse(route, why)
		return
	}
	if fn.aggregate != nil {
		f.aggregate(fn, route, s)
		return
	}
	if fn.judgedNative() {
		if why := f.c.nativeReason(fn); why != "" {
			f.refuse(route, why)
		}
		return
	}
	if fn.kind == "w" {
		f.refuse(route, "a window function whose code the census cannot read")
		return
	}
	if fn.language != "sql" && fn.language != "plpgsql" {
		f.refuse(route, fmt.Sprintf("its body is in the language %s, which the census cannot read", fn.language))
		return
	}
	if f.fail(f.c.body(fn)) {
		return
	}
	if fn.bodyWhy != "" {
		f.refuse(route, fn.bodyWhy)
		return
	}
	path := s.runtimePath
	if path == nil {
		path = f.path(s)
	}
	if fn.path != nil {
		path = fn.path
	}
	runtimePath := path
	schemaPath := s.schemaPath
	if fn.path != nil {
		schemaPath = fn.schemaPath
	}
	if fn.node.GetSqlBody() != nil {
		// Postgres binds an SQL-standard body at CREATE time. pg_get_functiondef deparses
		// catalog OIDs under the census's path, not the function's SET search_path.
		path = fn.boundPath
	}
	active := codeVisit{function: fn, path: strings.Join(path, "\x00") + "\x01" + strings.Join(runtimePath, "\x00")}
	if f.recursing(active, route) {
		return
	}
	key := active
	key.generation = f.c.generation
	if f.seen[key] {
		return
	}
	f.seen[key] = true
	f.active[active] = f.c.generation
	defer delete(f.active, active)
	body := codeScope{path: path, runtimePath: runtimePath, schemaPath: schemaPath, route: route, body: true}
	if fn.plpgsql != nil {
		f.plpgsql(fn.plpgsql, body)
		return
	}
	if atomic := fn.node.GetSqlBody(); atomic != nil {
		f.bodySQLNode(atomic, body)
		return
	}
	for _, statement := range fn.bodyStatements {
		f.bodySQL(statement, body)
	}
}

// recursing skips a back edge to a function the census is following, refusing it where a pending
// statement changed the model during that walk.
func (f *codeFollower) recursing(visit codeVisit, route string) bool {
	generation, running := f.active[visit]
	if running && generation != f.c.generation {
		f.refuse(route, "a recursive call whose definition changes while the census reads it")
	}
	return running
}

// followCalls follows each callback, with step naming the route up to its words.
func (f *codeFollower) followCalls(calls []codeInputCall, step string, s codeScope) {
	for _, call := range calls {
		if f.err != nil {
			return
		}
		fn, err := f.c.functionOf(call.function, call.oid)
		if f.fail(err) {
			return
		}
		if fn == nil {
			f.refuse(step+call.words, "a call it cannot resolve to one body")
			continue
		}
		f.function(fn, step+call.words+" "+fn.label(), s)
	}
}

// body memoizes parsing, not a partial reachable set. A fresh graph walk per statement follows
// each body once for its effective path; a back edge skips only that edge, never the rest of the
// caller's body. Mutual recursion therefore contributes the whole reachable union. A pending
// function's string body in sql is the one createFunction parsed (parsedBody).
func (c *codeReader) body(fn *codeFunction) error {
	if fn.bodyRead {
		return nil
	}
	fn.bodyRead = true
	if fn.node == nil {
		// An SQL-standard body is a stored tree, which pg_get_functiondef deparses (deparsed).
		locked, err := c.deparsed(func() error {
			return c.q.QueryRow(c.ctx, "select pg_get_functiondef($1::oid)", fn.oid).Scan(&fn.definition)
		})
		if err != nil {
			return err
		}
		if locked != "" {
			fn.bodyWhy = lockedWords(locked)
			return nil
		}
		statements, err := statementsOfText(fn.definition)
		if err != nil || len(statements) != 1 || statements[0].tree.GetCreateFunctionStmt() == nil {
			fn.bodyWhy = fmt.Sprintf("its body does not parse (%v)", err)
			return nil
		}
		fn.node = statements[0].tree.GetCreateFunctionStmt()
		fn.boundPath, err = c.searchPath()
		if err != nil {
			return err
		}
	}
	if fn.language == "plpgsql" {
		if fn.definition == "" {
			tree := &pg_query.ParseResult{Stmts: []*pg_query.RawStmt{{Stmt: &pg_query.Node{Node: &pg_query.Node_CreateFunctionStmt{CreateFunctionStmt: fn.node}}}}}
			text, err := guarded(fn.name, func(string) (string, error) { return pgquery.Deparse(tree) })
			if err != nil {
				fn.bodyWhy = fmt.Sprintf("its body does not parse (%v)", err)
				return nil
			}
			fn.definition = text
		}
		text, err := guarded(fn.definition, pgquery.ParsePlPgSqlToJSON)
		if err == nil {
			err = json.Unmarshal([]byte(text), &fn.plpgsql)
		}
		if err != nil {
			fn.bodyWhy = fmt.Sprintf("its body does not parse (%v)", err)
		}
		return nil
	}
	if fn.node.GetSqlBody() != nil {
		return nil
	}
	var err error
	if fn.parsedBody != nil {
		fn.bodyStatements, err = reparsed(*fn.parsedBody)
	} else {
		fn.bodyStatements, err = statementsOfText(functionBody(fn.node))
	}
	if err != nil {
		fn.bodyWhy = fmt.Sprintf("its body does not parse (%v)", err)
	}
	return nil
}

func (f *codeFollower) bodySQLNode(n *pg_query.Node, s codeScope) {
	if list := n.GetList(); list != nil {
		for _, part := range list.GetItems() {
			f.bodySQLNode(part, s)
		}
		return
	}
	kind, _, _ := nodeOf(n)
	f.bodySQL(statement{tree: n, node: kind}, s)
}

func (f *codeFollower) bodySQL(statement statement, s codeScope) {
	if f.err != nil {
		return
	}
	r := &reader{ctx: f.c.ctx, q: f.c.q, inDo: true, memo: f.c.memo, resolveName: func(schema, name string) (string, error) { return f.c.resolveName(schema, name, f.path(s)) }}
	if f.fail(r.readStatement(statement.tree)) {
		return
	}
	if r.why != "" {
		if r.whyParse {
			f.refuse(s.route, "its body does not parse ("+r.why+")")
		} else {
			f.refuse(s.route, "its body holds a statement the census cannot read ("+r.why+")")
		}
	}
	f.read.keys = append(f.read.keys, r.reading.keys...)
	for _, table := range r.reading.tables {
		table.route, table.via = s.step(writeWords(table.writes)+" "+table.name), "code"
		if table.references {
			table.route = s.step("references " + table.name)
		}
		if statement.node == "LockStmt" {
			table.route = s.step("locks " + table.name)
		}
		f.read.routeTables = append(f.read.routeTables, table)
	}
	for _, index := range r.reading.indexes {
		index.route, index.via = s.step("alters the index "+index.name), "code"
		f.read.routeIndexes = append(f.read.routeIndexes, index)
	}
	f.node(statement.tree, s, statement.text)
}

func writeWords(writes rowWrite) string {
	switch {
	case writes&insertsRows != 0:
		return "inserts into"
	case writes&updatesRows != 0:
		return "updates"
	case writes&deletesRows != 0:
		return "deletes from"
	case writes&truncatesRows != 0:
		return "truncates"
	case writes&dropsTable != 0:
		return "drops"
	default:
		return "alters"
	}
}

// do follows a DO block in PL/pgSQL (doArgs), whose body the reader parsed (parseMemo.plpgsql).
func (f *codeFollower) do(n *pg_query.DoStmt, s codeScope) {
	body, language := doArgs(n)
	if strings.ToLower(language) != "plpgsql" {
		return
	}
	tree, err := f.c.memo.plpgsql(body)
	if err != nil {
		if s.body {
			f.refuse(s.route, fmt.Sprintf("its body does not parse (%v)", err))
		}
		return
	}
	s.conditional = true
	f.plpgsql(tree, s)
}

func (f *codeFollower) plpgsql(v any, s codeScope) {
	if f.err != nil {
		return
	}
	switch v := v.(type) {
	case []any:
		for _, value := range v {
			f.plpgsql(value, s)
		}
	case map[string]any:
		if line, ok := v["lineno"].(float64); ok {
			s.line = int(line)
		}
		// Declarations run before the block's action. Statement arrays retain source order.
		keys := slices.Sorted(maps.Keys(v))
		if _, ok := v["datums"]; ok {
			keys = slices.DeleteFunc(keys, func(k string) bool { return k == "datums" })
			keys = append([]string{"datums"}, keys...)
		}
		for _, key := range keys {
			if kind, ok := strings.CutPrefix(key, "PLpgSQL_stmt_"); ok {
				stmt, _ := v[key].(map[string]any)
				inner := s
				if line, ok := stmt["lineno"].(float64); ok {
					inner.line = int(line)
				}
				if kind == "dynexecute" || kind == "dynfors" {
					f.generated(stmt["query"], inner)
				} else if !slices.Contains(plpgsqlStatements, kind) {
					if s.body {
						f.refuse(s.route, fmt.Sprintf("its body holds a %s at line %d, which the census cannot read", kind, inner.line))
					}
					continue
				}
				if dyn, ok := stmt["dynquery"]; ok {
					f.generated(dyn, inner)
				}
				for _, field := range slices.Sorted(maps.Keys(stmt)) {
					if (kind == "dynexecute" || kind == "dynfors") && field == "query" || field == "dynquery" {
						continue
					}
					f.plpgsql(stmt[field], inner)
				}
			} else if key == "PLpgSQL_expr" {
				f.expression(v[key], s)
			} else {
				f.plpgsql(v[key], s)
			}
		}
	}
}

// expression follows a PLpgSQL_expr: a whole SQL statement, which the reader parsed
// (parseMemo.take), or an expression, read as the one target of a select.
func (f *codeFollower) expression(v any, s codeScope) {
	if f.err != nil {
		return
	}
	expr, _ := v.(map[string]any)
	query, _ := expr["query"].(string)
	mode, _ := expr["parseMode"].(float64)
	if mode != 0 {
		if before, after, ok := strings.Cut(query, ":="); ok {
			query = before + " = " + after
		}
		query = "select " + query
	}
	statements, err := f.c.memo.take(query)
	if err != nil {
		f.refuse(s.route, fmt.Sprintf("its body does not parse (%v)", err))
		return
	}
	for _, statement := range statements {
		if s.body && mode == 0 {
			f.bodySQL(statement, s)
		} else {
			f.node(statement.tree, s, statement.text)
		}
	}
}

// generated follows the SQL an EXECUTE runs (reader.generatedStatements), under the current
// schema of the body's search path where the body has one (schemaOf).
func (f *codeFollower) generated(v any, s codeScope) {
	if f.err != nil {
		return
	}
	r := &reader{ctx: f.c.ctx, q: f.c.q, schema: f.c.schema, schemaRead: f.c.ready || f.c.schema != nil, memo: f.c.memo}
	if s.schemaPath != nil {
		schema, err := f.c.schemaOf(s.schemaPath)
		if f.fail(err) {
			return
		}
		r.schema, r.schemaRead = schema, true
	}
	statements, _, ok, err := r.generatedStatements(v, f.c.memo.take)
	if f.fail(err) {
		return
	}
	if !ok {
		if s.body {
			f.refuse(s.route, fmt.Sprintf("its body runs dynamic SQL (EXECUTE) at line %d of the body that the census cannot resolve", s.line))
		}
		return
	}
	for _, statement := range statements {
		if s.body {
			f.bodySQL(statement, s)
		} else {
			f.node(statement.tree, s, statement.text)
		}
	}
}

// write reads the code w, a statement's write of the relation r names, runs (writeCode), after
// what reading literals, the untyped literals it gives r's columns, runs (columnLiterals), which
// Postgres reads as it plans the write; it answers the literals whose column's type it read.
func (f *codeFollower) write(r *pg_query.RangeVar, w codeWrite, literals []columnLiteral, s codeScope) []*pg_query.A_Const {
	relation, route := f.written(r, w.events, s)
	if relation == nil {
		return nil
	}
	typed := f.columnLiterals(relation, literals, route, s)
	f.writeCode(relation, w, route, s)
	return typed
}

// written is the relation r names, which a statement in s writes events of, and the route of that
// write, which names the relation as the statement gives it, or, in a body, as the census names the
// relation it resolves to; nil where there is no write to read.
func (f *codeFollower) written(r *pg_query.RangeVar, events rowWrite, s codeScope) (*codeRelation, string) {
	if r == nil || events == 0 || f.err != nil {
		return nil, ""
	}
	path := f.path(s)
	relation, err := f.c.relation(r.GetSchemaname(), r.GetRelname(), path)
	if f.fail(err) {
		return nil, ""
	}
	name := rangeName(r)
	if s.body {
		name = f.c.relationName(relation)
	}
	return relation, s.step(writeWords(events) + " " + name)
}

// named is the census's name of the relation rv names in s, as written names a relation it writes,
// but read with no catalog outside a body, where it is rangeName's. Default partitions, which no
// RangeVar names, are resolved by defaultTarget.
func (f *codeFollower) named(rv *pg_query.RangeVar, s codeScope) string {
	if !s.body {
		return rangeName(rv)
	}
	name, err := f.c.resolveName(rv.GetSchemaname(), rv.GetRelname(), f.path(s))
	f.fail(err)
	return name
}

// target records the relation rv names, which the statement in s writes writes of, or, where writes
// is 0, only locks, and which the statement's direct reading (reader.readMessage) does not name:
// merge and copy … from targets and the additional relations a partition or inheritance statement
// locks. It is a census-only route, words naming the step (Via "the statement", or "code" in a
// body), so Census sizes it with no exemption and judges its holders without adding a runner first
// lock (firstLockNames). A lock-only target, one whose writes is 0, gives way to the first later
// route that is not a lock-only target, whether or not that route writes (touch.lock).
func (f *codeFollower) target(rv *pg_query.RangeVar, writes rowWrite, words string, s codeScope) {
	f.targetNamed(f.named(rv, s), writes, words, s)
}

// targetNamed records a target whose census name is already known, as target does for a RangeVar.
func (f *codeFollower) targetNamed(name string, writes rowWrite, words string, s codeScope) {
	if f.err != nil {
		return
	}
	via := "the statement"
	if s.body {
		via = "code"
	}
	f.read.routeTables = append(f.read.routeTables, touch{name: name, writes: writes, route: s.step(words + " " + name), via: via, conditional: s.conditional || s.body, lock: writes == 0})
}

// defaultTarget records the default partition the partition operation on rv locks ACCESS EXCLUSIVE.
// It reads the default partition from the links as the earlier statements leave them, before this
// operation changes them, as a descendant write reads the children (codeReader.loadChildren). That
// can read the parent's children from the catalog even where no later statement writes them, and
// a read that fails is the follower's fatal error (fail).
func (f *codeFollower) defaultTarget(rv *pg_query.RangeVar, s codeScope) {
	if f.err != nil {
		return
	}
	r, err := f.c.relation(rv.GetSchemaname(), rv.GetRelname(), f.path(s))
	if f.fail(err) || f.fail(f.c.loadChildren(r)) {
		return
	}
	if partition := r.defaultPartition; partition != nil && !partition.dropped && partition.oid != 0 {
		f.targetNamed(f.c.relationName(partition), 0, "locks the default partition of "+f.named(rv, s)+" named", s)
	}
}

// copyFrom reads a copy … from as the insert it makes (codeWrite), of the columns it lists or of
// every column, with every default to run where its default option writes a column's default for
// each field that matches the option's string, and records its target (target). Its data is no
// part of the statement: Postgres reads each value in the text or the csv format with the input
// function of its column's type, which the census follows (copiedValues). It refuses the binary
// format, whose values Postgres reads with each type's receive function, which the census does not
// read, and a copy from a program, which runs code it cannot read.
func (f *codeFollower) copyFrom(n *pg_query.CopyStmt, s codeScope) {
	var listed []string
	for _, column := range n.GetAttlist() {
		listed = append(listed, column.GetString_().GetSval())
	}
	w := codeWrite{events: insertsRows, routes: insertsRows, insert: insertColumns{known: true, every: listed == nil, listed: listed}}
	binary := false
	for _, option := range n.GetOptions() {
		switch d := option.GetDefElem(); d.GetDefname() {
		case "format":
			binary = strings.EqualFold(d.GetArg().GetString_().GetSval(), "binary")
		case "default":
			w.insert = insertColumns{}
		}
	}
	f.target(n.GetRelation(), insertsRows, "inserts into", s)
	relation, route := f.written(n.GetRelation(), insertsRows, s)
	if relation == nil {
		return
	}
	switch {
	case n.GetIsProgram():
		f.refuse(route, "its data comes from a program, which runs code the census cannot read")
	case binary:
		f.refuse(route, "its data is in the binary format, which Postgres reads with each column type's receive function, which the census does not read")
	default:
		f.copiedValues(relation, listed, route, s)
	}
	f.writeCode(relation, w, route, s)
}

func triggerEvent(events int32, writes rowWrite) bool {
	switch writes {
	case insertsRows:
		return events&triggerInsert != 0
	case updatesRows:
		return events&triggerUpdate != 0
	case deletesRows:
		return events&triggerDelete != 0
	case truncatesRows:
		return events&triggerTruncate != 0
	}
	return false
}

func (f *codeFollower) createTrigger(n *pg_query.CreateTrigStmt, s codeScope) {
	path := f.path(s)
	r, err := f.c.relation(n.GetRelation().GetSchemaname(), n.GetRelation().GetRelname(), path)
	if f.fail(err) {
		return
	}
	if f.fail(f.c.triggers(r)) {
		return
	}
	// tgtype's bits: the events, the timing (before or instead of) and, for a row trigger, 1.
	events := n.GetEvents() | n.GetTiming()
	if n.GetRow() {
		events |= triggerRow
	}
	t := &codeTrigger{name: n.GetTrigname(), enabled: "O", events: events, columns: names(n.GetColumns()), functionName: n.GetFuncname(), path: slices.Clone(path)}
	found, err := f.c.candidates(n.GetFuncname(), 0, false, path)
	if f.fail(err) {
		return
	}
	if len(found) == 1 {
		t.function = found[0]
	}
	r.triggers = slices.DeleteFunc(r.triggers, func(old *codeTrigger) bool { return old.name == t.name })
	r.triggers = append(r.triggers, t)
}

// alterTable reads an alter table: the triggers it enables or disables; the changes of its
// relation's columns, constraints, row security and rules (alterColumns), the foreign keys it adds
// (addKeys) and the links between a parent and a child it makes or ends (linkOf, onLink), each in
// order; and the code its subcommands run now on the rows the table holds: an added column's
// default and checks, an added check (but one not valid, which checks no row the table holds), a
// check it validates, a type change's using expression and a generation expression it sets. A
// default it sets, and a check not valid, are only stored, for later writes to run, but for the
// literals Postgres reads as it stores them (definition). An alter type of a composite type's
// attributes is read into the type-input model (alterTypeAttributes), with the literals and type
// modifiers of the definitions it gives (definition).
func (f *codeFollower) alterTable(n *pg_query.AlterTableStmt, s codeScope) {
	if n.GetObjtype() == pg_query.ObjectType_OBJECT_TYPE {
		f.fail(f.c.alterTypeAttributes(n, f.path(s)))
		for _, cmd := range n.GetCmds() {
			f.definition(s, cmd.GetAlterTableCmd().GetDef())
		}
		return
	}
	schema, name := n.GetRelation().GetSchemaname(), n.GetRelation().GetRelname()
	var r *codeRelation
	relation := func() *codeRelation {
		if path := f.path(s); r == nil && f.err == nil {
			var err error
			r, err = f.c.relation(schema, name, path)
			f.fail(err)
		}
		return r
	}
	for _, cmd := range n.GetCmds() {
		if f.err != nil {
			return
		}
		a := cmd.GetAlterTableCmd()
		switch a.GetSubtype() {
		case pg_query.AlterTableType_AT_EnableTrig, pg_query.AlterTableType_AT_EnableAlwaysTrig, pg_query.AlterTableType_AT_EnableReplicaTrig, pg_query.AlterTableType_AT_DisableTrig, pg_query.AlterTableType_AT_EnableTrigAll, pg_query.AlterTableType_AT_DisableTrigAll, pg_query.AlterTableType_AT_EnableTrigUser, pg_query.AlterTableType_AT_DisableTrigUser:
			r := relation()
			if r == nil {
				return
			}
			if f.fail(f.c.triggers(r)) {
				return
			}
			enabled := "O"
			switch a.GetSubtype() {
			case pg_query.AlterTableType_AT_EnableAlwaysTrig:
				enabled = "A"
			case pg_query.AlterTableType_AT_EnableReplicaTrig:
				enabled = "R"
			case pg_query.AlterTableType_AT_DisableTrig, pg_query.AlterTableType_AT_DisableTrigAll, pg_query.AlterTableType_AT_DisableTrigUser:
				enabled = "D"
			}
			for _, t := range r.triggers {
				if a.GetName() == "" || a.GetName() == t.name {
					t.enabled = enabled
				}
			}
			continue
		case pg_query.AlterTableType_AT_AddConstraint:
			if k := a.GetDef().GetConstraint(); k.GetContype() != pg_query.ConstrType_CONSTR_CHECK || !k.GetSkipValidation() {
				f.node(a.GetDef(), s, "")
			} else {
				f.definition(s, a.GetDef())
			}
		case pg_query.AlterTableType_AT_ValidateConstraint:
			if r := relation(); r != nil {
				f.validate(r, a.GetName(), s)
			}
		case pg_query.AlterTableType_AT_ColumnDefault:
			f.definition(s, a.GetDef())
		default:
			f.node(a.GetDef(), s, "")
		}
		if f.err != nil {
			return
		}
		if alterColumnsSubtypes[a.GetSubtype()] {
			f.fail(f.c.onRelation(schema, name, s.path, func(r *codeRelation, path []string) error { return f.c.alterColumns(r, a, path) }))
		}
		if parent, child, linked, ok := linkOf(n.GetRelation(), a); ok {
			if n.GetObjtype() == pg_query.ObjectType_OBJECT_TABLE {
				switch a.GetSubtype() {
				case pg_query.AlterTableType_AT_AttachPartition:
					f.target(child, 0, "attaches to "+f.named(parent, s)+" the partition", s)
					f.defaultTarget(parent, s)
				case pg_query.AlterTableType_AT_DetachPartition, pg_query.AlterTableType_AT_DetachPartitionFinalize:
					f.target(child, 0, "detaches from "+f.named(parent, s)+" the partition", s)
					f.defaultTarget(parent, s)
				case pg_query.AlterTableType_AT_AddInherit:
					f.target(parent, 0, "adds the child table "+f.named(child, s)+" to", s)
				}
			}
			change := f.c.unlink
			if linked {
				change = func(parent, child *codeRelation) error {
					if err := f.c.link(parent, child); err != nil {
						return err
					}
					if a.GetDef().GetPartitionCmd().GetBound().GetIsDefault() {
						parent.defaultPartition = child
					}
					return nil
				}
			}
			f.fail(f.c.onLink(parent, child, s.path, change))
		}
		hasKey := false
		if a.GetDef() != nil {
			walk(a.GetDef().ProtoReflect(), func(m protoreflect.Message) {
				if constraint, ok := m.Interface().(*pg_query.Constraint); ok && constraint.GetContype() == pg_query.ConstrType_CONSTR_FOREIGN {
					hasKey = true
				}
			})
		}
		if !hasKey {
			continue
		}
		if r := relation(); r != nil {
			f.fail(f.c.addKeys(a.GetDef(), r, f.path(s)))
		}
	}
}

// alterColumnsSubtypes are the alter table subcommands alterColumns reads into the model.
var alterColumnsSubtypes = map[pg_query.AlterTableType]bool{
	pg_query.AlterTableType_AT_AddColumn: true, pg_query.AlterTableType_AT_ColumnDefault: true,
	pg_query.AlterTableType_AT_AddConstraint: true, pg_query.AlterTableType_AT_DropConstraint: true,
	pg_query.AlterTableType_AT_AlterColumnType: true, pg_query.AlterTableType_AT_SetExpression: true,
	pg_query.AlterTableType_AT_DropExpression: true, pg_query.AlterTableType_AT_DropColumn: true,
	pg_query.AlterTableType_AT_EnableRowSecurity: true, pg_query.AlterTableType_AT_DisableRowSecurity: true,
	pg_query.AlterTableType_AT_EnableRule: true, pg_query.AlterTableType_AT_EnableAlwaysRule: true,
	pg_query.AlterTableType_AT_EnableReplicaRule: true, pg_query.AlterTableType_AT_DisableRule: true,
}

// linkOf reads the link between a parent and a child that the subcommand a of an alter table of
// rv makes (linked) or ends; ok is false for a subcommand that changes none. Attach partition and
// detach partition, with or without finalize, alter the parent; inherit and no inherit the child.
func linkOf(rv *pg_query.RangeVar, a *pg_query.AlterTableCmd) (parent, child *pg_query.RangeVar, linked, ok bool) {
	switch a.GetSubtype() {
	case pg_query.AlterTableType_AT_AttachPartition:
		return rv, a.GetDef().GetPartitionCmd().GetName(), true, true
	case pg_query.AlterTableType_AT_DetachPartition, pg_query.AlterTableType_AT_DetachPartitionFinalize:
		return rv, a.GetDef().GetPartitionCmd().GetName(), false, true
	case pg_query.AlterTableType_AT_AddInherit:
		return a.GetDef().GetRangeVar(), rv, true, true
	case pg_query.AlterTableType_AT_DropInherit:
		return a.GetDef().GetRangeVar(), rv, false, true
	}
	return nil, nil, false, false
}

// validate reads the code a validate constraint of r's check name runs now: its expression, for
// each row the table holds. A foreign key it validates runs no code the census reads.
func (f *codeFollower) validate(r *codeRelation, name string, s codeScope) {
	if f.fail(f.c.expressions(r)) {
		return
	}
	for _, check := range r.checks {
		if check.name == name {
			f.storedExpression(check.expr, s.step("validates the constraint "+namePart(name)), s)
		}
	}
}

// createTable reads a create table into the model. Under if not exists, a relation that exists
// stays as it is; otherwise the relation is a new one, with the columns, defaults, generation
// expressions and checks of each parent it inherits or is a partition of, then of its own
// elements and like clauses, and the foreign keys it adds; it is a child of each such parent
// (codeReader.link).
func (f *codeFollower) createTable(n *pg_query.CreateStmt, s codeScope) {
	path := f.path(s)
	r, err := f.c.relation(n.GetRelation().GetSchemaname(), n.GetRelation().GetRelname(), path)
	if f.fail(err) {
		return
	}
	if n.GetIfNotExists() && r.exists() {
		return
	}
	kind := "r"
	if n.GetPartspec() != nil {
		kind = "p"
	}
	r.fresh(kind)
	for _, parent := range n.GetInhRelations() {
		rv := parent.GetRangeVar()
		p, err := f.c.relation(rv.GetSchemaname(), rv.GetRelname(), path)
		if err == nil {
			err = f.c.inherit(r, p)
		}
		if err == nil {
			err = f.c.link(p, r)
		}
		if f.fail(err) {
			return
		}
		if n.GetPartbound().GetIsDefault() {
			p.defaultPartition = r
		}
	}
	if f.fail(f.c.tableElements(r, n.GetTableElts(), path)) {
		return
	}
	f.fail(f.c.addKeys(&pg_query.Node{Node: &pg_query.Node_CreateStmt{CreateStmt: n}}, r, path))
}

// createTableAs reads a create table as, a select into or a create materialized view into the
// model: a new table, whose columns come from its query and have no default, or a new
// materialized view with its query. Under if not exists, a relation that exists stays as it is.
func (f *codeFollower) createTableAs(n *pg_query.CreateTableAsStmt, s codeScope) {
	path := f.path(s)
	into := n.GetInto().GetRel()
	r, err := f.c.relation(into.GetSchemaname(), into.GetRelname(), path)
	if f.fail(err) {
		return
	}
	if n.GetIfNotExists() && r.exists() {
		return
	}
	if n.GetObjtype() == pg_query.ObjectType_OBJECT_MATVIEW {
		f.fail(f.c.createView(into, "m", false, n.GetQuery(), path))
		return
	}
	r.fresh("r")
}

// alterDomain reads an alter domain into the model: a default set or dropped, a check added or
// dropped. A check it adds is checked now against each value of the domain the database holds,
// unless it is not valid, and so is a check it validates. A default it sets, and a check not
// valid, are only stored, but for the literals Postgres reads as it stores them (definition).
func (f *codeFollower) alterDomain(n *pg_query.AlterDomainStmt, s codeScope) {
	path := f.path(s)
	d, err := f.c.domainNamed(n.GetTypeName(), path)
	if f.fail(err) {
		return
	}
	switch n.GetSubtype() {
	case "T":
		f.definition(s, n.GetDef())
		if d != nil {
			d.def = pendingExpr(n.GetDef(), path)
		}
	case "C":
		k := n.GetDef().GetConstraint()
		if !k.GetSkipValidation() {
			f.node(n.GetDef(), s, "")
		} else {
			f.definition(s, n.GetDef())
		}
		if d != nil && k.GetContype() == pg_query.ConstrType_CONSTR_CHECK {
			name := k.GetConname()
			if name == "" {
				name = d.name + "_check"
			}
			d.checks = append(d.checks, &codeCheck{name: name, expr: pendingExpr(k.GetRawExpr(), path)})
		}
	case "X":
		if d != nil {
			d.checks = slices.DeleteFunc(d.checks, func(check *codeCheck) bool { return check.name == n.GetName() })
		}
	case "V":
		if d != nil {
			for _, check := range d.checks {
				if check.name == n.GetName() {
					f.storedExpression(check.expr, s.step("validates the constraint "+namePart(check.name)+" of the domain "+d.label()), s)
				}
			}
		}
	}
}

func (f *codeFollower) drop(n *pg_query.DropStmt, s codeScope) {
	switch n.GetRemoveType() {
	case pg_query.ObjectType_OBJECT_FUNCTION, pg_query.ObjectType_OBJECT_PROCEDURE, pg_query.ObjectType_OBJECT_ROUTINE, pg_query.ObjectType_OBJECT_AGGREGATE:
		for _, o := range n.GetObjects() {
			found, err := f.c.objectFunctions(o.GetObjectWithArgs(), f.path(s))
			if f.fail(err) {
				return
			}
			for _, fn := range found {
				fn.dropped = true
			}
		}
	case pg_query.ObjectType_OBJECT_TRIGGER:
		for _, o := range n.GetObjects() {
			r, trigger, err := f.c.relationNamedBy(o.GetList().GetItems(), f.path(s))
			if f.fail(err) {
				return
			}
			if r == nil {
				continue
			}
			if f.fail(f.c.triggers(r)) {
				return
			}
			r.triggers = slices.DeleteFunc(r.triggers, func(t *codeTrigger) bool { return t.name == trigger })
		}
	case pg_query.ObjectType_OBJECT_TABLE, pg_query.ObjectType_OBJECT_VIEW, pg_query.ObjectType_OBJECT_MATVIEW:
		for _, o := range n.GetObjects() {
			schema, name := nameParts(o.GetList().GetItems())
			r, err := f.c.relation(schema, name, f.path(s))
			if f.fail(err) {
				return
			}
			r.dropped = true
			r.triggers = nil
			r.triggersRead = true
			f.c.forget(r)
		}
	case pg_query.ObjectType_OBJECT_RULE, pg_query.ObjectType_OBJECT_POLICY:
		for _, o := range n.GetObjects() {
			r, name, err := f.c.relationNamedBy(o.GetList().GetItems(), f.path(s))
			if err == nil && r != nil && n.GetRemoveType() == pg_query.ObjectType_OBJECT_RULE {
				if err = f.c.loadRules(r); err == nil {
					r.rules = slices.DeleteFunc(r.rules, func(rule *codeRule) bool { return rule.name == name })
				}
			} else if err == nil && r != nil {
				if err = f.c.expressions(r); err == nil {
					r.policies = slices.DeleteFunc(r.policies, func(p *codePolicy) bool { return p.name == name })
				}
			}
			if f.fail(err) {
				return
			}
		}
	case pg_query.ObjectType_OBJECT_DOMAIN:
		for _, o := range n.GetObjects() {
			d, err := f.c.domainNamed(o.GetTypeName().GetNames(), f.path(s))
			if f.fail(err) {
				return
			}
			if d != nil {
				d.dropped = true
			}
		}
	case pg_query.ObjectType_OBJECT_TYPE:
		for _, o := range n.GetObjects() {
			f.c.dropType(o.GetTypeName().GetNames(), f.path(s))
		}
	case pg_query.ObjectType_OBJECT_OPERATOR:
		for _, o := range n.GetObjects() {
			object := o.GetObjectWithArgs()
			schema, name := nameParts(object.GetObjname())
			path := f.path(s)
			if schema != "" {
				path = []string{schema}
			}
			signature := []string{"#0", "#0"}
			for i, arg := range object.GetObjargs() {
				if i >= len(signature) {
					break
				}
				if arg.GetTypeName() != nil {
					key, _, err := f.c.typeOf(arg.GetTypeName(), f.path(s))
					if f.fail(err) {
						return
					}
					signature[i] = key
				}
			}
			if f.fail(f.c.loadOperators(name)) {
				return
			}
			if op := f.c.operatorOf(name, strings.Join(signature, ","), path); op != nil {
				op.dropped = true
			}
		}
	case pg_query.ObjectType_OBJECT_CAST:
		for _, o := range n.GetObjects() {
			parts := o.GetList().GetItems()
			if len(parts) != 2 {
				continue
			}
			target, _, err := f.c.typeOf(parts[1].GetTypeName(), f.path(s))
			if f.fail(err) {
				return
			}
			source, _, err := f.c.typeOf(parts[0].GetTypeName(), f.path(s))
			if f.fail(err) {
				return
			}
			if f.fail(f.c.loadCasts(target)) {
				return
			}
			for _, cast := range f.c.casts[target] {
				if cast.source == source {
					cast.dropped = true
				}
			}
		}
	case pg_query.ObjectType_OBJECT_EXTENSION:
		for _, o := range n.GetObjects() {
			f.c.dropExtension(o.GetString_().GetSval())
		}
	}
}

func (f *codeFollower) rename(n *pg_query.RenameStmt, s codeScope) {
	switch n.GetRenameType() {
	case pg_query.ObjectType_OBJECT_FUNCTION, pg_query.ObjectType_OBJECT_PROCEDURE, pg_query.ObjectType_OBJECT_ROUTINE, pg_query.ObjectType_OBJECT_AGGREGATE:
		f.fail(f.c.moveFunction(n.GetObject().GetObjectWithArgs(), "", n.GetNewname(), f.path(s)))
	case pg_query.ObjectType_OBJECT_TABLE, pg_query.ObjectType_OBJECT_VIEW, pg_query.ObjectType_OBJECT_MATVIEW:
		f.moveRelation(n.GetRelation(), "", n.GetNewname(), s)
	case pg_query.ObjectType_OBJECT_TRIGGER:
		r, err := f.c.relation(n.GetRelation().GetSchemaname(), n.GetRelation().GetRelname(), f.path(s))
		if f.fail(err) {
			return
		}
		if f.fail(f.c.triggers(r)) {
			return
		}
		for _, t := range r.triggers {
			if t.name == n.GetSubname() {
				t.name = n.GetNewname()
			}
		}
	case pg_query.ObjectType_OBJECT_COLUMN, pg_query.ObjectType_OBJECT_TABCONSTRAINT, pg_query.ObjectType_OBJECT_RULE, pg_query.ObjectType_OBJECT_POLICY:
		r, err := f.c.relation(n.GetRelation().GetSchemaname(), n.GetRelation().GetRelname(), f.path(s))
		if f.fail(err) {
			return
		}
		old, name := n.GetSubname(), n.GetNewname()
		switch n.GetRenameType() {
		case pg_query.ObjectType_OBJECT_COLUMN:
			f.fail(f.c.renameColumn(r, old, name))
		case pg_query.ObjectType_OBJECT_TABCONSTRAINT:
			f.fail(f.c.renameConstraint(r, old, name))
		case pg_query.ObjectType_OBJECT_RULE:
			if !f.fail(f.c.loadRules(r)) {
				for _, rule := range r.rules {
					if rule.name == old {
						rule.name = name
					}
				}
			}
		case pg_query.ObjectType_OBJECT_POLICY:
			if !f.fail(f.c.expressions(r)) {
				for _, p := range r.policies {
					if p.name == old {
						p.name = name
					}
				}
			}
		}
	case pg_query.ObjectType_OBJECT_DOMAIN, pg_query.ObjectType_OBJECT_TYPE:
		f.moveType(n.GetObject().GetList().GetItems(), "", n.GetNewname(), s)
	}
}

// moveType renames the domain or the type parts names, or moves it to schema: a domain here, and
// any other type through codeReader.moveType.
func (f *codeFollower) moveType(parts []*pg_query.Node, schema, name string, s codeScope) {
	path := f.path(s)
	d, err := f.c.domainNamed(parts, path)
	if f.fail(err) {
		return
	}
	if d == nil {
		f.fail(f.c.moveType(parts, schema, name, path))
		return
	}
	delete(f.c.domainNames, codeName(d.schema, d.name))
	if schema != "" {
		d.schema = schema
	}
	if name != "" {
		d.name = name
	}
	f.c.domainNames[codeName(d.schema, d.name)] = d
}
func (f *codeFollower) setSchema(n *pg_query.AlterObjectSchemaStmt, s codeScope) {
	switch n.GetObjectType() {
	case pg_query.ObjectType_OBJECT_FUNCTION, pg_query.ObjectType_OBJECT_PROCEDURE, pg_query.ObjectType_OBJECT_ROUTINE, pg_query.ObjectType_OBJECT_AGGREGATE:
		f.fail(f.c.moveFunction(n.GetObject().GetObjectWithArgs(), n.GetNewschema(), "", f.path(s)))
	case pg_query.ObjectType_OBJECT_TABLE, pg_query.ObjectType_OBJECT_VIEW, pg_query.ObjectType_OBJECT_MATVIEW:
		f.moveRelation(n.GetRelation(), n.GetNewschema(), "", s)
	case pg_query.ObjectType_OBJECT_DOMAIN, pg_query.ObjectType_OBJECT_TYPE:
		f.moveType(n.GetObject().GetList().GetItems(), n.GetNewschema(), "", s)
	}
}
func (f *codeFollower) moveRelation(n *pg_query.RangeVar, schema, name string, s codeScope) {
	r, err := f.c.relation(n.GetSchemaname(), n.GetRelname(), f.path(s))
	if f.fail(err) {
		return
	}
	old := codeName(r.schema, r.name)
	if f.fail(f.c.loadRelations(name)) {
		return
	}
	delete(f.c.relations, old)
	f.c.relations[old] = &codeRelation{schema: r.schema, name: r.name, dropped: true}
	if schema != "" {
		r.schema = schema
	}
	if name != "" {
		r.name = name
	}
	f.c.relations[codeName(r.schema, r.name)] = r
}

// operator follows every candidate of the operator parts names: each visible on the search path,
// or in the schema parts names, once for each signature, its function judged or followed as a
// call (objectFunction).
func (f *codeFollower) operator(parts []*pg_query.Node, s codeScope) {
	if f.err != nil {
		return
	}
	schema, name := nameParts(parts)
	path := f.path(s)
	if f.fail(f.c.loadOperators(name)) {
		return
	}
	seen := map[string]bool{}
	if schema != "" {
		path = []string{schema}
	}
	var candidates []*codeOperator
	for _, schema := range path {
		for _, op := range f.c.operators[name] {
			if !op.dropped && op.schema == schema && !seen[op.signature] {
				candidates = append(candidates, op)
				seen[op.signature] = true
			}
		}
	}
	route := s.step("runs the operator " + strings.Join(names(parts), "."))
	for _, op := range candidates {
		if f.err != nil {
			return
		}
		fn, err := f.c.objectFunction(op.functionOID, op.function, op.path)
		if f.fail(err) {
			return
		}
		if fn == nil {
			f.refuse(route, "a call it cannot resolve to one body")
			continue
		}
		f.function(fn, route+", whose function "+fn.label(), s)
	}
}

// cast follows what an explicit coercion to the type n names runs: the type's input function and
// what that reads and calls (coercion), then every cast function to the type, without types to
// tell which one runs.
func (f *codeFollower) cast(n *pg_query.TypeName, s codeScope) {
	if f.err != nil {
		return
	}
	path := f.path(s)
	target, display, err := f.c.typeOf(n, path)
	if f.fail(err) {
		return
	}
	route := s.step("casts to " + display)
	f.typmod(n, path, display, route, s)
	f.coercion(n, path, display, route, true, s)
	if f.err != nil {
		return
	}
	if f.fail(f.c.loadCasts(target)) {
		return
	}
	for _, cast := range f.c.casts[target] {
		if f.err != nil {
			return
		}
		if cast.dropped {
			continue
		}
		f.castFunction(cast, route, s)
	}
}

// castFunction follows the function of cast, the step route names: a catalog cast's by its oid, a
// pending one's by the function it names (objectFunction); refused where the census cannot resolve
// it to one body.
func (f *codeFollower) castFunction(cast *codeCast, route string, s codeScope) {
	if f.err != nil {
		return
	}
	fn, err := f.c.objectFunction(cast.functionOID, cast.function, cast.path)
	if f.fail(err) {
		return
	}
	if fn == nil {
		f.refuse(route, "a call it cannot resolve to one body")
		return
	}
	f.function(fn, route+", whose cast function "+fn.label(), s)
}
