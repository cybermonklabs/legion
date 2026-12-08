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
type codeScope struct {
	path        []string
	runtimePath []string
	schemaPath  []string
	route       string
	body        bool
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
type codeWriteVisit struct {
	relation   *codeRelation
	event      rowWrite
	columns    string
	generation uint64
}

type codeFollower struct {
	c      *codeReader
	read   *censusReading
	seen   map[codeVisit]bool
	active map[codeVisit]uint64
	writes map[codeWriteVisit]bool
	why    string
	err    error
}

func (c *codeReader) follow(s statement, number int, read *censusReading) error {
	f := &codeFollower{c: c, read: read, seen: map[codeVisit]bool{}, active: map[codeVisit]uint64{}, writes: map[codeWriteVisit]bool{}}
	f.node(s.tree, codeScope{route: fmt.Sprintf("statement %d", number)}, s.text)
	if f.err != nil {
		return f.err
	}
	if f.why != "" {
		read.unread = append(read.unread, fmt.Sprintf("the census cannot read the code that statement %d of the migration (%q) runs: %s", number, firstLine(s.text), f.why))
	}
	return nil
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
	if err != nil {
		f.err = err
	}
	return path
}

// message visits only expressions that run now. Definitions that store an expression for a later
// write or call are model updates, not calls. Index definitions run their expressions now; implicit
// operators and coercions absent from the raw parse tree are not followed.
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
	switch m.Interface().(type) {
	case *pg_query.CreateFunctionStmt, *pg_query.AlterFunctionStmt, *pg_query.CreateTrigStmt,
		*pg_query.DropStmt, *pg_query.RenameStmt, *pg_query.AlterObjectSchemaStmt,
		*pg_query.CreateStmt, *pg_query.AlterTableStmt, *pg_query.DefineStmt, *pg_query.CreateCastStmt:
		f.c.generation++
	}
	switch n := m.Interface().(type) {
	case *pg_query.Node:
		f.node(n, s, text)
		return
	case *pg_query.CreateFunctionStmt:
		f.err = f.c.createFunction(n, text, f.path(s))
		return
	case *pg_query.AlterFunctionStmt:
		f.err = f.c.alterFunction(n, f.path(s))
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
				f.operator([]*pg_query.Node{stringNode(name)}, s)
			}
		}
	case *pg_query.SubLink:
		if len(n.GetOperName()) > 0 {
			f.operator(n.GetOperName(), s)
		} else if n.GetSubLinkType() == pg_query.SubLinkType_ANY_SUBLINK {
			f.operator([]*pg_query.Node{stringNode("=")}, s)
		}
	case *pg_query.SortBy:
		if len(n.GetUseOp()) > 0 {
			f.operator(n.GetUseOp(), s)
		}
	case *pg_query.TypeCast:
		f.cast(n.GetTypeName(), s)
	case *pg_query.DoStmt:
		f.do(n, s)
		return
	case *pg_query.InsertStmt:
		writes := insertsRows
		if n.GetOnConflictClause().GetAction() == pg_query.OnConflictAction_ONCONFLICT_UPDATE {
			writes |= updatesRows
		}
		f.write(n.GetRelation(), writes, targetColumns(n.GetOnConflictClause().GetTargetList()), s)
	case *pg_query.UpdateStmt:
		f.write(n.GetRelation(), updatesRows, targetColumns(n.GetTargetList()), s)
	case *pg_query.DeleteStmt:
		f.write(n.GetRelation(), deletesRows, nil, s)
	case *pg_query.TruncateStmt:
		for _, r := range n.GetRelations() {
			f.write(r.GetRangeVar(), truncatesRows, nil, s)
		}
	case *pg_query.MergeStmt:
		var writes rowWrite
		var columns []string
		for _, clause := range n.GetMergeWhenClauses() {
			w := clause.GetMergeWhenClause()
			switch w.GetCommandType() {
			case pg_query.CmdType_CMD_INSERT:
				writes |= insertsRows
			case pg_query.CmdType_CMD_UPDATE:
				writes |= updatesRows
				columns = append(columns, targetColumns(w.GetTargetList())...)
			case pg_query.CmdType_CMD_DELETE:
				writes |= deletesRows
			}
		}
		f.write(n.GetRelation(), writes, columns, s)
	case *pg_query.CopyStmt:
		if n.GetIsFrom() {
			f.write(n.GetRelation(), insertsRows, nil, s)
		}
	case *pg_query.CreateTrigStmt:
		f.createTrigger(n, s)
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
		path := f.path(s)
		r, err := f.c.relation(n.GetRelation().GetSchemaname(), n.GetRelation().GetRelname(), path)
		if err != nil {
			f.err = err
			return
		}
		if !n.GetIfNotExists() || r.oid == 0 {
			r.pending = true
			r.dropped = false
			r.kind = "r"
			r.triggersRead = true
			r.triggers = nil
		}
		f.err = f.c.addKeys(&pg_query.Node{Node: &pg_query.Node_CreateStmt{CreateStmt: n}}, r, path)
		// The new table holds no row: its column defaults and constraints are only stored.
		if n.GetPartbound() != nil {
			f.message(n.GetPartbound().ProtoReflect(), s, "")
		}
		return
	case *pg_query.AlterTableStmt:
		f.alterTable(n, s)
		return
	case *pg_query.ViewStmt, *pg_query.RuleStmt, *pg_query.CreatePolicyStmt, *pg_query.AlterPolicyStmt, *pg_query.CreateDomainStmt:
		return
	case *pg_query.AlterDomainStmt:
		if n.GetSubtype() == "T" {
			return
		}
	case *pg_query.DefineStmt:
		if n.GetKind() == pg_query.ObjectType_OBJECT_OPERATOR {
			f.err = f.c.operator(n, f.path(s))
		}
		return
	case *pg_query.CreateCastStmt:
		path := f.path(s)
		source, _, err := f.c.typeOf(n.GetSourcetype(), path)
		if err != nil {
			f.err = err
			return
		}
		target, _, err := f.c.typeOf(n.GetTargettype(), path)
		if err != nil {
			f.err = err
			return
		}
		if err = f.c.loadCasts(target); err != nil {
			f.err = err
			return
		}
		if n.GetFunc() != nil {
			f.c.casts[target] = append(f.c.casts[target], &codeCast{source: source, target: target, function: n.GetFunc(), path: slices.Clone(path)})
		}
		return
	case *pg_query.CreateTableAsStmt:
		if !n.GetInto().GetSkipData() {
			f.node(n.GetQuery(), s, "")
		}
		return
	case *pg_query.ExplainStmt:
		for _, option := range n.GetOptions() {
			d := option.GetDefElem()
			if d.GetDefname() == "analyze" && (d.GetArg() == nil || d.GetArg().GetBoolean().GetBoolval() || d.GetArg().GetInteger().GetIval() != 0 || d.GetArg().GetString_().GetSval() == "true") {
				f.node(n.GetQuery(), s, "")
				break
			}
		}
		return
	case *pg_query.PrepareStmt:
		f.c.prepared[n.GetName()] = n.GetQuery()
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

func stringNode(s string) *pg_query.Node {
	return &pg_query.Node{Node: &pg_query.Node_String_{String_: &pg_query.String{Sval: s}}}
}
func targetColumns(targets []*pg_query.Node) []string {
	var columns []string
	for _, target := range targets {
		columns = append(columns, target.GetResTarget().GetName())
	}
	return columns
}

func (f *codeFollower) call(call *pg_query.FuncCall, procedure bool, s codeScope) {
	path := f.path(s)
	if f.err != nil {
		return
	}
	found, err := f.c.candidates(call.GetFuncname(), len(call.GetArgs()), procedure, path)
	if err != nil {
		f.err = err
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
			if !(candidate.native() || candidate.oid > 0 && candidate.oid < 16384 && !candidate.changed) {
				f.refuse(route, "a call it cannot resolve to one body")
				return
			}
		}
		for _, candidate := range found {
			f.function(candidate, s.step("calls "+candidate.label()), s)
		}
		return
	}
	// Parameter defaults, like an SQL-standard body, bind their names at definition time.
	// They run in the caller only for arguments it leaves out.
	fn := found[0]
	if fn.defaults > 0 && len(call.GetArgs()) < len(fn.args) && (fn.language == "sql" || fn.language == "plpgsql") {
		if err := f.c.body(fn); err != nil {
			f.err = err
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
	if fn.native() || fn.oid > 0 && fn.oid < 16384 && !fn.changed {
		why, err := f.c.nativeReason(fn)
		if err != nil {
			f.err = err
			return
		}
		if why != "" {
			f.refuse(route, why)
		}
		return
	}
	if fn.kind == "a" || fn.kind == "w" {
		f.refuse(route, "an aggregate or window function whose code the census cannot read")
		return
	}
	if fn.language != "sql" && fn.language != "plpgsql" {
		f.refuse(route, fmt.Sprintf("its body is in the language %s, which the census cannot read", fn.language))
		return
	}
	if err := f.c.body(fn); err != nil {
		f.err = err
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
	if generation, running := f.active[active]; running {
		if generation != f.c.generation {
			f.refuse(route, "a recursive call whose definition changes while the census reads it")
		}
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

// body memoizes parsing, not a partial reachable set. A fresh graph walk per statement follows
// each body once for its effective path; a back edge skips only that edge, never the rest of the
// caller's body. Mutual recursion therefore contributes the whole reachable union.
func (c *codeReader) body(fn *codeFunction) error {
	if fn.bodyRead {
		return nil
	}
	fn.bodyRead = true
	if fn.node == nil {
		if err := c.q.QueryRow(c.ctx, "select pg_get_functiondef($1::oid)", fn.oid).Scan(&fn.definition); err != nil {
			return err
		}
		parsed, err := statementsOfText(fn.definition)
		if err != nil || len(parsed) != 1 || parsed[0].tree.GetCreateFunctionStmt() == nil {
			fn.bodyWhy = fmt.Sprintf("its body does not parse (%v)", err)
			return nil
		}
		fn.node = parsed[0].tree.GetCreateFunctionStmt()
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
	var body string
	for _, option := range fn.node.GetOptions() {
		d := option.GetDefElem()
		if d.GetDefname() == "as" {
			parts := d.GetArg().GetList().GetItems()
			if len(parts) > 0 {
				body = parts[0].GetString_().GetSval()
			}
		}
	}
	var err error
	fn.bodyStatements, err = statementsOfText(body)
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
	r := &reader{ctx: f.c.ctx, q: f.c.q, inDo: true, resolveName: func(schema, name string) (string, error) { return f.c.resolveName(schema, name, f.path(s)) }}
	if err := r.readStatement(statement.tree); err != nil {
		f.err = err
		return
	}
	if r.why != "" {
		f.refuse(s.route, "its body does not parse ("+r.why+")")
	}
	f.read.keys = append(f.read.keys, r.reading.keys...)
	for _, table := range r.reading.tables {
		table.route = s.step(writeWords(table.writes) + " " + table.name)
		if table.references {
			table.route = s.step("references " + table.name)
		}
		if statement.node == "LockStmt" {
			table.route = s.step("locks " + table.name)
		}
		f.read.codeTables = append(f.read.codeTables, table)
	}
	for _, index := range r.reading.indexes {
		index.route = s.step("alters the index " + index.name)
		f.read.codeIndexes = append(f.read.codeIndexes, index)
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

func (f *codeFollower) do(n *pg_query.DoStmt, s codeScope) {
	var body string
	language := "plpgsql"
	for _, arg := range n.GetArgs() {
		d := arg.GetDefElem()
		switch d.GetDefname() {
		case "as":
			body = d.GetArg().GetString_().GetSval()
		case "language":
			language = strings.ToLower(d.GetArg().GetString_().GetSval())
		}
	}
	if language != "plpgsql" {
		return
	}
	text, err := parsePlpgsql(body)
	var tree any
	if err == nil {
		err = json.Unmarshal([]byte(text), &tree)
	}
	if err != nil {
		if s.body {
			f.refuse(s.route, fmt.Sprintf("its body does not parse (%v)", err))
		}
		return
	}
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

func (f *codeFollower) expression(v any, s codeScope) {
	expr, _ := v.(map[string]any)
	query, _ := expr["query"].(string)
	mode, _ := expr["parseMode"].(float64)
	if mode != 0 {
		if before, after, ok := strings.Cut(query, ":="); ok {
			query = before + " = " + after
		}
		query = "select " + query
	}
	statements, err := statementsOfText(query)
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

func (f *codeFollower) generated(v any, s codeScope) {
	field, _ := v.(map[string]any)
	expr, _ := field["PLpgSQL_expr"].(map[string]any)
	text, _ := expr["query"].(string)
	r := &reader{ctx: f.c.ctx, q: f.c.q, schema: f.c.schema, schemaRead: f.c.ready || f.c.schema != nil}
	if s.schemaPath != nil {
		if err := f.c.q.QueryRow(f.c.ctx, `select (select n.nspname::text from unnest($1::text[]) with ordinality p(name,ord) join pg_namespace n on n.nspname=p.name order by p.ord limit 1)`, s.schemaPath).Scan(&r.schema); err != nil {
			f.err = err
			return
		}
		r.schemaRead = true
	}
	sql, ok, err := r.generatedSQL(text)
	if err != nil {
		f.err = err
		return
	}
	var statements []statement
	if ok {
		statements, err = statementsOfText(sql)
		ok = err == nil && !slices.ContainsFunc(statements, func(s statement) bool { return holdsParameter(s.tree) })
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

func (f *codeFollower) write(r *pg_query.RangeVar, writes rowWrite, columns []string, s codeScope) {
	if r == nil || writes == 0 || f.err != nil {
		return
	}
	path := f.path(s)
	relation, err := f.c.relation(r.GetSchemaname(), r.GetRelname(), path)
	if err != nil {
		f.err = err
		return
	}
	name := rangeName(r)
	if s.body {
		name = f.c.relationName(relation)
	}
	f.writeCode(relation, writes, columns, s.step(writeWords(writes)+" "+name), s)
}

// writeCode gathers every route a write runs, including cascades from foreign-key actions. The
// stored-expression, view and rule readers extend this hook; callers do not gather routes alone.
func (f *codeFollower) writeCode(r *codeRelation, writes rowWrite, columns []string, route string, s codeScope) {
	if f.err != nil || r.dropped {
		return
	}
	if err := f.c.triggers(r); err != nil {
		f.err = err
		return
	}
	for _, event := range []rowWrite{insertsRows, updatesRows, deletesRows, truncatesRows} {
		if writes&event == 0 {
			continue
		}
		key := codeWriteVisit{relation: r, event: event, columns: strings.Join(columns, "\x00"), generation: f.c.generation}
		if f.writes[key] {
			continue
		}
		f.writes[key] = true
		for _, trigger := range r.triggers {
			if trigger.enabled != "O" && trigger.enabled != "A" || !triggerEvent(trigger.events, event) {
				continue
			}
			if event == updatesRows && len(trigger.columns) > 0 && len(columns) > 0 && !slices.ContainsFunc(columns, func(column string) bool { return slices.Contains(trigger.columns, column) }) {
				continue
			}
			fn, err := f.c.triggerFunction(trigger)
			if err != nil {
				f.err = err
				return
			}
			if fn == nil {
				f.refuse(route+", whose trigger "+namePart(trigger.name)+" runs "+strings.Join(names(trigger.functionName), ".")+"()", "a call it cannot resolve to one body")
				continue
			}
			f.function(fn, route+", whose trigger "+namePart(trigger.name)+" runs "+fn.label(), s)
		}
		if event != deletesRows && event != updatesRows && event != truncatesRows {
			continue
		}
		if err := f.c.incomingKeys(r); err != nil {
			f.err = err
			return
		}
		for _, key := range r.keys {
			var action rowWrite
			switch event {
			case truncatesRows:
				action = truncatesRows
			case deletesRows:
				switch key.onDelete {
				case "c":
					action = deletesRows
				case "n", "d":
					action = updatesRows
				}
			case updatesRows:
				if slices.Contains([]string{"c", "n", "d"}, key.onUpdate) {
					action = updatesRows
				}
			}
			if action == 0 {
				continue
			}
			next := route + ", whose foreign key " + namePart(key.name) + " " + writeWords(action) + " " + f.c.relationName(key.from)
			f.writeCode(key.from, action, key.columns, next, s)
		}
	}
}

func triggerEvent(events int32, writes rowWrite) bool {
	const (
		insert   = 4
		delete   = 8
		update   = 16
		truncate = 32
	)
	switch writes {
	case insertsRows:
		return events&insert != 0
	case updatesRows:
		return events&update != 0
	case deletesRows:
		return events&delete != 0
	case truncatesRows:
		return events&truncate != 0
	}
	return false
}

func (f *codeFollower) createTrigger(n *pg_query.CreateTrigStmt, s codeScope) {
	path := f.path(s)
	r, err := f.c.relation(n.GetRelation().GetSchemaname(), n.GetRelation().GetRelname(), path)
	if err != nil {
		f.err = err
		return
	}
	if err = f.c.triggers(r); err != nil {
		f.err = err
		return
	}
	t := &codeTrigger{name: n.GetTrigname(), enabled: "O", events: n.GetEvents(), columns: names(n.GetColumns()), functionName: n.GetFuncname(), path: slices.Clone(path)}
	found, err := f.c.candidates(n.GetFuncname(), 0, false, path)
	if err != nil {
		f.err = err
		return
	}
	if len(found) == 1 {
		t.function = found[0]
	}
	r.triggers = slices.DeleteFunc(r.triggers, func(old *codeTrigger) bool { return old.name == t.name })
	r.triggers = append(r.triggers, t)
}

func (f *codeFollower) alterTable(n *pg_query.AlterTableStmt, s codeScope) {
	for _, cmd := range n.GetCmds() {
		a := cmd.GetAlterTableCmd()
		switch a.GetSubtype() {
		case pg_query.AlterTableType_AT_EnableTrig, pg_query.AlterTableType_AT_EnableAlwaysTrig, pg_query.AlterTableType_AT_EnableReplicaTrig, pg_query.AlterTableType_AT_DisableTrig, pg_query.AlterTableType_AT_EnableTrigAll, pg_query.AlterTableType_AT_DisableTrigAll, pg_query.AlterTableType_AT_EnableTrigUser, pg_query.AlterTableType_AT_DisableTrigUser:
			r, err := f.c.relation(n.GetRelation().GetSchemaname(), n.GetRelation().GetRelname(), f.path(s))
			if err != nil {
				f.err = err
				return
			}
			if err = f.c.triggers(r); err != nil {
				f.err = err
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
		case pg_query.AlterTableType_AT_ColumnDefault:
			continue
		default:
			f.node(a.GetDef(), s, "")
		}
		hasKey := false
		if a.GetDef() != nil {
			walk(a.GetDef().ProtoReflect(), func(m protoreflect.Message) {
				if constraint, ok := m.Interface().(*pg_query.Constraint); ok && constraint.GetContype() == pg_query.ConstrType_CONSTR_FOREIGN {
					hasKey = true
				}
			})
		}
		if hasKey {
			r, err := f.c.relation(n.GetRelation().GetSchemaname(), n.GetRelation().GetRelname(), f.path(s))
			if err != nil {
				f.err = err
				return
			}
			f.err = f.c.addKeys(a.GetDef(), r, f.path(s))
		}
	}
}

func (f *codeFollower) drop(n *pg_query.DropStmt, s codeScope) {
	switch n.GetRemoveType() {
	case pg_query.ObjectType_OBJECT_FUNCTION, pg_query.ObjectType_OBJECT_PROCEDURE, pg_query.ObjectType_OBJECT_ROUTINE:
		for _, o := range n.GetObjects() {
			found, err := f.c.objectFunctions(o.GetObjectWithArgs(), f.path(s))
			if err != nil {
				f.err = err
				return
			}
			for _, fn := range found {
				fn.dropped = true
			}
		}
	case pg_query.ObjectType_OBJECT_TRIGGER:
		for _, o := range n.GetObjects() {
			parts := o.GetList().GetItems()
			if len(parts) < 2 {
				continue
			}
			schema, name := nameParts(parts[:len(parts)-1])
			r, err := f.c.relation(schema, name, f.path(s))
			if err != nil {
				f.err = err
				return
			}
			if err = f.c.triggers(r); err != nil {
				f.err = err
				return
			}
			trigger := parts[len(parts)-1].GetString_().GetSval()
			r.triggers = slices.DeleteFunc(r.triggers, func(t *codeTrigger) bool { return t.name == trigger })
		}
	case pg_query.ObjectType_OBJECT_TABLE, pg_query.ObjectType_OBJECT_VIEW, pg_query.ObjectType_OBJECT_MATVIEW:
		for _, o := range n.GetObjects() {
			schema, name := nameParts(o.GetList().GetItems())
			r, err := f.c.relation(schema, name, f.path(s))
			if err != nil {
				f.err = err
				return
			}
			r.dropped = true
			r.triggers = nil
			r.triggersRead = true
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
					if err != nil {
						f.err = err
						return
					}
					signature[i] = key
				}
			}
			if err := f.c.loadOperators(name); err != nil {
				f.err = err
				return
			}
			for _, schema := range path {
				found := false
				for _, op := range f.c.operators[name] {
					if !op.dropped && op.schema == schema && op.signature == strings.Join(signature, ",") {
						op.dropped = true
						found = true
					}
				}
				if found {
					break
				}
			}
		}
	case pg_query.ObjectType_OBJECT_CAST:
		for _, o := range n.GetObjects() {
			parts := o.GetList().GetItems()
			if len(parts) != 2 {
				continue
			}
			target, _, err := f.c.typeOf(parts[1].GetTypeName(), f.path(s))
			if err != nil {
				f.err = err
				return
			}
			source, _, err := f.c.typeOf(parts[0].GetTypeName(), f.path(s))
			if err != nil {
				f.err = err
				return
			}
			if err = f.c.loadCasts(target); err != nil {
				f.err = err
				return
			}
			for _, cast := range f.c.casts[target] {
				if cast.source == source {
					cast.dropped = true
				}
			}
		}
	}
}

func (f *codeFollower) rename(n *pg_query.RenameStmt, s codeScope) {
	switch n.GetRenameType() {
	case pg_query.ObjectType_OBJECT_FUNCTION, pg_query.ObjectType_OBJECT_PROCEDURE, pg_query.ObjectType_OBJECT_ROUTINE:
		f.err = f.c.moveFunction(n.GetObject().GetObjectWithArgs(), "", n.GetNewname(), f.path(s))
	case pg_query.ObjectType_OBJECT_TABLE, pg_query.ObjectType_OBJECT_VIEW, pg_query.ObjectType_OBJECT_MATVIEW:
		f.moveRelation(n.GetRelation(), "", n.GetNewname(), s)
	case pg_query.ObjectType_OBJECT_TRIGGER:
		r, err := f.c.relation(n.GetRelation().GetSchemaname(), n.GetRelation().GetRelname(), f.path(s))
		if err != nil {
			f.err = err
			return
		}
		if err = f.c.triggers(r); err != nil {
			f.err = err
			return
		}
		for _, t := range r.triggers {
			if t.name == n.GetSubname() {
				t.name = n.GetNewname()
			}
		}
	}
}
func (f *codeFollower) setSchema(n *pg_query.AlterObjectSchemaStmt, s codeScope) {
	switch n.GetObjectType() {
	case pg_query.ObjectType_OBJECT_FUNCTION, pg_query.ObjectType_OBJECT_PROCEDURE, pg_query.ObjectType_OBJECT_ROUTINE:
		f.err = f.c.moveFunction(n.GetObject().GetObjectWithArgs(), n.GetNewschema(), "", f.path(s))
	case pg_query.ObjectType_OBJECT_TABLE, pg_query.ObjectType_OBJECT_VIEW, pg_query.ObjectType_OBJECT_MATVIEW:
		f.moveRelation(n.GetRelation(), n.GetNewschema(), "", s)
	}
}
func (f *codeFollower) moveRelation(n *pg_query.RangeVar, schema, name string, s codeScope) {
	r, err := f.c.relation(n.GetSchemaname(), n.GetRelname(), f.path(s))
	if err != nil {
		f.err = err
		return
	}
	old := codeName(r.schema, r.name)
	if err = f.c.loadRelations(name); err != nil {
		f.err = err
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

func (f *codeFollower) operator(parts []*pg_query.Node, s codeScope) {
	schema, name := nameParts(parts)
	path := f.path(s)
	if err := f.c.loadOperators(name); err != nil {
		f.err = err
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
	for _, op := range candidates {
		var fn *codeFunction
		if op.functionOID != 0 {
			var err error
			fn, err = f.c.functionOID(op.functionOID)
			if err != nil {
				f.err = err
				return
			}
		} else {
			found, err := f.c.objectFunctions(op.function, op.path)
			if err != nil {
				f.err = err
				return
			}
			if len(found) == 1 {
				fn = found[0]
			}
		}
		route := s.step("runs the operator " + strings.Join(names(parts), "."))
		if fn == nil {
			f.refuse(route, "a call it cannot resolve to one body")
			continue
		}
		f.function(fn, route+", whose function "+fn.label(), s)
	}
}

func (f *codeFollower) cast(n *pg_query.TypeName, s codeScope) {
	path := f.path(s)
	target, display, err := f.c.typeOf(n, path)
	if err != nil {
		f.err = err
		return
	}
	if err = f.c.loadCasts(target); err != nil {
		f.err = err
		return
	}
	for _, cast := range f.c.casts[target] {
		if cast.dropped {
			continue
		}
		var fn *codeFunction
		if cast.functionOID != 0 {
			fn, err = f.c.functionOID(cast.functionOID)
		} else {
			var found []*codeFunction
			found, err = f.c.objectFunctions(cast.function, cast.path)
			if len(found) == 1 {
				fn = found[0]
			}
		}
		if err != nil {
			f.err = err
			return
		}
		route := s.step("casts to " + display)
		if fn == nil {
			f.refuse(route, "a call it cannot resolve to one body")
			continue
		}
		f.function(fn, route+", whose cast function "+fn.label(), s)
	}
}
