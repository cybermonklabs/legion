package textcheck

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// statementSource keeps syntax only until its directory has been judged. Its origins come
// from factWalk's existing site decisions, not a second SQL recognizer or path listing.
// Listed delegates alone survive until finishStatements joins their callers' obligations.
type statementSource struct {
	read      fileReader
	decl      *ast.FuncDecl
	sites     map[ast.Node]string
	calls     map[*ast.CallExpr]string
	index     map[string][]*funcFacts
	imports   map[string]string
	directory *statementDirectory
}

func newStatementSource(read fileReader, decl *ast.FuncDecl) *statementSource {
	source := &statementSource{read: read, decl: decl, sites: map[ast.Node]string{}, calls: map[*ast.CallExpr]string{}, imports: map[string]string{}}
	if read.syntax != nil {
		for _, spec := range read.syntax.Imports {
			imported, _ := strconv.Unquote(spec.Path.Value)
			name := filepath.Base(imported)
			if spec.Name != nil {
				name = spec.Name.Name
			}
			source.imports[name] = imported
		}
	}
	return source
}

func (f *funcFacts) keepStatementSite(node ast.Node, kind string) {
	if f.statement != nil {
		f.statement.sites[node] = kind
	}
}

func (f *funcFacts) keepStatementCall(call *ast.CallExpr, name string) {
	if f.statement != nil {
		f.statement.calls[call] = name
	}
}

// statementSite is one M2 origin. Every use must resolve, even after another use ran wrapped.
type statementSite struct {
	at, kind string
	runs     int
}

type statementSpan struct {
	kind string
	db   string
}

type statementValue struct {
	sites      []*statementSite
	spans      []*statementSpan
	names      []string
	closure    *statementClosure
	command    bool
	typ        string
	fields     map[string]statementValue
	references []statementField
	function   *statementSource
}

type statementClosure struct {
	lit    *ast.FuncLit
	env    *statementScope
	source *statementSource
}

func joinStatementValues(values ...statementValue) statementValue {
	var out statementValue
	for _, value := range values {
		for _, site := range value.sites {
			if !slices.Contains(out.sites, site) {
				out.sites = append(out.sites, site)
			}
		}
		for _, span := range value.spans {
			if !slices.Contains(out.spans, span) {
				out.spans = append(out.spans, span)
			}
		}
		for _, name := range value.names {
			if !slices.Contains(out.names, name) {
				out.names = append(out.names, name)
			}
		}
		if value.closure != nil {
			out.closure = value.closure
		}
		out.command = out.command || value.command
		if out.typ == "" {
			out.typ = value.typ
		}
		if value.function != nil {
			out.function = value.function
		}
		for key, field := range value.fields {
			if out.fields == nil {
				out.fields = map[string]statementValue{}
			}
			out.fields[key] = joinStatementValues(out.fields[key], field)
		}
		for _, ref := range value.references {
			if !slices.Contains(out.references, ref) {
				out.references = append(out.references, ref)
			}
		}
	}
	return out
}

// Each block owns its declarations; assignment finds the enclosing binding. Union on
// reassignment preserves all possible carriers without trying to evaluate Go conditions.
type statementScope struct {
	parent *statementScope
	values map[string]statementValue
}

func newStatementScope(parent *statementScope) *statementScope {
	return &statementScope{parent: parent, values: map[string]statementValue{}}
}

func (s *statementScope) lookup(name string) (statementValue, bool) {
	for at := s; at != nil; at = at.parent {
		if value, ok := at.values[name]; ok {
			return value, true
		}
	}
	return statementValue{}, false
}

func (s *statementScope) get(name string) statementValue {
	for at := s; at != nil; at = at.parent {
		if value, ok := at.values[name]; ok {
			return value
		}
	}
	return statementValue{names: []string{name}}
}

func (s *statementScope) put(name string, value statementValue, declare bool) {
	if name == "_" {
		return
	}
	if !declare {
		for at := s; at != nil; at = at.parent {
			if old, ok := at.values[name]; ok {
				at.values[name] = joinStatementValues(old, value)
				return
			}
		}
	}
	s.values[name] = value
}

type statementRecording struct {
	span *statementSpan
	loop int
	runs int
}

type statementDelegateUse struct {
	entry, at string
	args      []statementValue
	owner     *statementSpan
}

type statementJudge struct {
	inventory *workInventory
	source    *statementSource
	origins   map[ast.Node]*statementSite
	stack     map[*ast.BlockStmt]bool
	recording *statementRecording
	loop      int
	closed    map[*statementSpan]bool
	stored    map[statementField]statementValue
	probe     bool
}

func (w *workWalk) judgeStatements(facts []*funcFacts) {
	index := byPlainName(facts)
	if w.statementRoots == nil {
		w.statementRoots = statementModuleRoots(w.root)
	}
	directory := newStatementDirectory(facts, &statementPackages{modules: w.statementRoots, directories: map[string]*statementDirectory{}})
	for _, f := range facts {
		source := f.statement
		source.index = index
		source.directory = directory
		for call, name := range source.calls {
			for _, builder := range index[name] {
				if builder.builder != "" && w.statementDelegate(builder) == "" {
					source.sites[call] = builder.builder
				}
			}
		}
	}
	for _, f := range facts {
		if f.builder != "" && w.statementDelegate(f) == "" || w.statementExempt(f) {
			continue
		}
		source := f.statement
		if entry := w.statementDelegate(f); entry != "" {
			if w.inventory.statementDefs == nil {
				w.inventory.statementDefs = map[string]*statementSource{}
			}
			w.inventory.statementDefs[entry] = source
			continue
		}
		if len(source.sites) == 0 {
			continue
		}
		judge := newStatementJudge(w.inventory, source)
		judge.function(source, nil, nil)
		judge.finish()
	}
}

func newStatementJudge(inventory *workInventory, source *statementSource) *statementJudge {
	return &statementJudge{inventory: inventory, source: source, origins: map[ast.Node]*statementSite{},
		stack: map[*ast.BlockStmt]bool{}, closed: map[*statementSpan]bool{}, stored: map[statementField]statementValue{}}
}

func (j *statementJudge) at(node ast.Node) string {
	return fmt.Sprintf("%s:%d %s", j.source.read.at, j.source.read.fileSet.Position(node.Pos()).Line, j.source.decl.Name.Name)
}

func (j *statementJudge) offence(at, reason string) {
	text := at + ": " + reason
	if !slices.Contains(j.inventory.statementOffences, text) {
		j.inventory.statementOffences = append(j.inventory.statementOffences, text)
	}
}

func (j *statementJudge) finish() {
	for _, site := range j.origins {
		if site.runs == 0 {
			j.offence(site.at, "cannot establish an execution of this "+site.kind+" carrier")
		}
	}
}

func (j *statementJudge) function(source *statementSource, args []statementValue, captured *statementScope) statementValue {
	previous := j.source
	j.source = source
	defer func() { j.source = previous }()
	if j.stack[source.decl.Body] {
		for _, arg := range args {
			j.unsupported(source.decl, arg, "recursive carrier path")
		}
		return statementValue{}
	}
	j.stack[source.decl.Body] = true
	defer delete(j.stack, source.decl.Body)
	for node, kind := range source.sites {
		if !j.probe && (kind == "create" || kind == "drop") && node.Pos() >= source.decl.Body.Pos() && node.End() <= source.decl.Body.End() && j.origins[node] == nil {
			j.origins[node] = &statementSite{at: j.at(node), kind: kind}
		}
	}
	env := newStatementScope(captured)
	if source.decl.Recv != nil {
		for _, field := range source.decl.Recv.List {
			for _, name := range field.Names {
				value := source.typeValue(field.Type, map[string]bool{})
				if bound, found := captured.lookup(name.Name); found {
					value = bound
				}
				env.put(name.Name, value, true)
			}
		}
	}
	i := 0
	for _, field := range source.decl.Type.Params.List {
		for _, name := range field.Names {
			value := source.typeValue(field.Type, map[string]bool{})
			value.names = []string{name.Name}
			if i < len(args) {
				value = args[i]
				if _, variadic := field.Type.(*ast.Ellipsis); variadic {
					value = joinStatementValues(args[i:]...)
				}
				if value.typ == "" {
					value.typ = source.typeValue(field.Type, map[string]bool{}).typ
				}
			}
			env.put(name.Name, value, true)
			i++
		}
	}
	return joinStatementValues(j.block(source.decl.Body, env), source.resultValue())
}

// resultValue keeps the declared shape even when the returned expression has no tracked carrier.
// Multiple results stay unresolved rather than merging distinct result positions.
func (s *statementSource) resultValue() statementValue {
	results := s.decl.Type.Results
	if results == nil || len(results.List) != 1 || len(results.List[0].Names) > 1 {
		return statementValue{}
	}
	return s.typeValue(results.List[0].Type, map[string]bool{})
}

func (j *statementJudge) block(block *ast.BlockStmt, parent *statementScope) statementValue {
	if block == nil {
		return statementValue{}
	}
	env := newStatementScope(parent)
	var returned statementValue
	for _, stmt := range block.List {
		returned = joinStatementValues(returned, j.stmt(stmt, env))
	}
	return returned
}

func (j *statementJudge) stmt(stmt ast.Stmt, env *statementScope) statementValue {
	switch stmt := stmt.(type) {
	case *ast.BlockStmt:
		return j.block(stmt, env)
	case *ast.ExprStmt:
		j.expr(stmt.X, env)
	case *ast.AssignStmt:
		values := make([]statementValue, len(stmt.Rhs))
		for i, rhs := range stmt.Rhs {
			values[i] = j.expr(rhs, env)
		}
		if len(stmt.Rhs) == 1 && len(stmt.Lhs) != 1 {
			j.unsupported(stmt.Rhs[0], values[0], "carrier returned through multiple assignment values")
		}
		for i, lhs := range stmt.Lhs {
			var value statementValue
			if i < len(values) {
				value = values[i]
			}
			if name, ok := lhs.(*ast.Ident); ok {
				if _, local := env.lookup(name.Name); stmt.Tok != token.DEFINE && !local {
					if _, global := j.source.directory.globals[j.source.read.pkg+"."+name.Name]; global {
						j.store(lhs, value, env)
						continue
					}
				}
				_, exists := env.values[name.Name]
				if old := env.get(name.Name); (stmt.Tok != token.DEFINE || exists) && old.closure != nil && value.closure != nil && old.closure.lit != value.closure.lit {
					j.unsupported(lhs, joinStatementValues(j.closureValue(old.closure), j.closureValue(value.closure)), "reassigned callback has several possible bodies")
				}
				env.put(name.Name, value, stmt.Tok == token.DEFINE && !exists)
			} else {
				j.store(lhs, value, env)
			}
		}
	case *ast.DeclStmt:
		if decl, ok := stmt.Decl.(*ast.GenDecl); ok {
			for _, spec := range decl.Specs {
				if spec, ok := spec.(*ast.ValueSpec); ok {
					for i, name := range spec.Names {
						value := j.source.typeValue(spec.Type, map[string]bool{})
						if i < len(spec.Values) {
							value = j.expr(spec.Values[i], env)
						}
						env.put(name.Name, value, true)
					}
				}
			}
		}
	case *ast.ReturnStmt:
		var values []statementValue
		for _, result := range stmt.Results {
			values = append(values, j.expr(result, env))
		}
		return joinStatementValues(values...)
	case *ast.IfStmt:
		local := newStatementScope(env)
		if stmt.Init != nil {
			j.stmt(stmt.Init, local)
		}
		j.expr(stmt.Cond, local)
		closed := j.closed
		j.closed = cloneStatementClosed(closed)
		a := j.block(stmt.Body, local)
		j.closed = cloneStatementClosed(closed)
		var b statementValue
		if stmt.Else != nil {
			b = j.stmt(stmt.Else, local)
		}
		j.closed = closed
		return joinStatementValues(a, b)
	case *ast.RangeStmt:
		local := newStatementScope(env)
		value := j.expr(stmt.X, local)
		if name, ok := stmt.Value.(*ast.Ident); ok {
			local.put(name.Name, value, true)
		}
		j.loop++
		returned := j.block(stmt.Body, local)
		j.loop--
		return returned
	case *ast.ForStmt:
		local := newStatementScope(env)
		if stmt.Init != nil {
			j.stmt(stmt.Init, local)
		}
		j.expr(stmt.Cond, local)
		j.loop++
		returned := j.block(stmt.Body, local)
		if stmt.Post != nil {
			j.stmt(stmt.Post, local)
		}
		j.loop--
		return returned
	case *ast.GoStmt:
		recording := j.recording
		j.recording = nil // A launched goroutine is not inside its parent's callback interval.
		j.expr(stmt.Call, env)
		j.recording = recording
	case *ast.DeferStmt:
		// A deferred callback is executed, but ending a span later must not hide the
		// span from the statements preceding that deferred call at runtime.
		closed := j.closed
		j.closed = cloneStatementClosed(closed)
		j.expr(stmt.Call, env)
		j.closed = closed
	case *ast.SwitchStmt:
		local := newStatementScope(env)
		if stmt.Init != nil {
			j.stmt(stmt.Init, local)
		}
		j.expr(stmt.Tag, local)
		return j.block(stmt.Body, local)
	case *ast.TypeSwitchStmt:
		local := newStatementScope(env)
		if stmt.Init != nil {
			j.stmt(stmt.Init, local)
		}
		j.stmt(stmt.Assign, local)
		return j.block(stmt.Body, local)
	case *ast.SelectStmt:
		return j.block(stmt.Body, env)
	case *ast.CaseClause:
		for _, expr := range stmt.List {
			j.expr(expr, env)
		}
		return j.block(&ast.BlockStmt{List: stmt.Body}, env)
	case *ast.CommClause:
		if stmt.Comm != nil {
			j.stmt(stmt.Comm, env)
		}
		return j.block(&ast.BlockStmt{List: stmt.Body}, env)
	case *ast.LabeledStmt:
		return j.stmt(stmt.Stmt, env)
	case *ast.SendStmt:
		j.unsupported(stmt, j.expr(stmt.Value, env), "carrier sent through a channel")
	}
	return statementValue{}
}

func cloneStatementClosed(old map[*statementSpan]bool) map[*statementSpan]bool {
	out := map[*statementSpan]bool{}
	for span, closed := range old {
		out[span] = closed
	}
	return out
}

func (j *statementJudge) expr(expr ast.Expr, env *statementScope) statementValue {
	if expr == nil {
		return statementValue{}
	}
	var value statementValue
	switch expr := expr.(type) {
	case *ast.Ident:
		value = j.identifier(expr.Name, env)
	case *ast.ParenExpr:
		value = j.expr(expr.X, env)
	case *ast.BinaryExpr:
		value = joinStatementValues(j.expr(expr.X, env), j.expr(expr.Y, env))
	case *ast.UnaryExpr:
		value = j.expr(expr.X, env)
	case *ast.CallExpr:
		value = j.call(expr, env)
	case *ast.FuncLit:
		value.closure = &statementClosure{lit: expr, env: env, source: j.source}
	case *ast.CompositeLit:
		value = j.source.typeValue(expr.Type, map[string]bool{})
		_, mapLiteral := expr.Type.(*ast.MapType)
		_, arrayLiteral := expr.Type.(*ast.ArrayType)
		for _, elt := range expr.Elts {
			pair, keyed := elt.(*ast.KeyValueExpr)
			if keyed && !mapLiteral && !arrayLiteral {
				if key, named := pair.Key.(*ast.Ident); named {
					if value.fields == nil {
						value.fields = map[string]statementValue{}
					}
					value.fields[key.Name] = j.expr(pair.Value, env)
					continue
				}
			}
			value = joinStatementValues(value, j.expr(elt, env))
		}
	case *ast.KeyValueExpr:
		value = joinStatementValues(j.expr(expr.Key, env), j.expr(expr.Value, env))
	case *ast.IndexExpr:
		value = j.contents(j.expr(expr.X, env))
		j.expr(expr.Index, env)
	case *ast.SliceExpr:
		value = j.expr(expr.X, env)
	case *ast.SelectorExpr:
		value = j.selectField(expr, j.expr(expr.X, env))
	case *ast.TypeAssertExpr:
		value = j.expr(expr.X, env)
	}
	if kind := j.source.sites[expr]; !j.probe && (kind == "create" || kind == "drop") {
		site := j.origins[expr]
		if site == nil {
			site = &statementSite{at: j.at(expr), kind: kind}
			j.origins[expr] = site
		}
		value.sites = append(value.sites, site)
	}
	return value
}

func (j *statementJudge) selectField(expr *ast.SelectorExpr, receiver statementValue) statementValue {
	value := receiver.fields[expr.Sel.Name]
	for _, ref := range receiver.references {
		if stored, whole := j.stored[ref]; whole {
			j.unsupported(expr, stored, "stored aggregate has an unresolved field projection")
		}
		ref.name += "." + expr.Sel.Name
		value.references = append(value.references, ref)
		value = joinStatementValues(value, j.stored[ref])
	}
	value.names = append(value.names, receiver.names...)
	if len(receiver.sites) > 0 || receiver.closure != nil {
		j.unsupported(expr, receiver, "unresolved field selection")
	}
	return value
}

func (j *statementJudge) invoke(value statementValue, args []statementValue) statementValue {
	if value.function != nil {
		return j.function(value.function, args, nil)
	}
	if value.closure == nil {
		return statementValue{}
	}
	closure := value.closure
	decl := &ast.FuncDecl{Name: closure.source.decl.Name, Type: closure.lit.Type, Body: closure.lit.Body}
	source := *closure.source
	source.decl = decl
	return j.function(&source, args, closure.env)
}

func (j *statementJudge) owner(value statementValue, env *statementScope) *statementSpan {
	var candidates []*statementSpan
	for at := env; at != nil; at = at.parent {
		for _, bound := range at.values {
			for _, span := range bound.spans {
				if j.closed[span] || slices.Contains(candidates, span) {
					continue
				}
				matches := false
				for _, site := range value.sites {
					matches = matches || span.kind == site.kind
				}
				if matches && (span.db == "" || slices.Contains(value.names, span.db)) {
					candidates = append(candidates, span)
				}
			}
		}
	}
	if len(candidates) == 1 {
		return candidates[0]
	}
	return nil
}

func (j *statementJudge) run(node ast.Node, value statementValue, env *statementScope) {
	if len(value.sites) == 0 {
		return
	}
	if j.probe {
		j.unsupported(node, value, "stored carrier reaches a statement execution")
		return
	}
	owner := j.owner(value, env)
	for _, site := range value.sites {
		site.runs++
		if j.recording == nil || owner == nil || j.recording.span != owner {
			j.offence(j.at(node), site.kind+" execution from "+site.at+" is outside Statement of its recording span (or that span is ambiguous)")
		}
	}
	if j.recording != nil {
		j.recording.runs++
		if j.loop > j.recording.loop {
			j.offence(j.at(node), "a loop can execute several physical statements in one Statement callback")
		}
	}
}

func (j *statementJudge) unsupported(node ast.Node, value statementValue, reason string) {
	value = j.carriers(value, map[ast.Node]bool{})
	for _, site := range value.sites {
		j.offence(j.at(node), reason+" from "+site.at)
	}
}

func (j *statementJudge) closureValue(closure *statementClosure) statementValue {
	previous := j.source
	j.source = closure.source
	defer func() { j.source = previous }()
	value := statementValue{}
	ast.Inspect(closure.lit.Body, func(node ast.Node) bool {
		if ident, ok := node.(*ast.Ident); ok {
			value = joinStatementValues(value, j.identifier(ident.Name, closure.env))
		}
		if site := j.origins[node]; site != nil {
			value.sites = append(value.sites, site)
		}
		return true
	})
	return value
}

func (j *statementJudge) call(call *ast.CallExpr, env *statementScope) statementValue {
	name, qualifier := callee(call.Fun)
	pkg := j.importedName(qualifier, env)
	var receiver statementValue
	fieldCall := false
	if selected, ok := call.Fun.(*ast.SelectorExpr); ok {
		receiver = j.expr(selected.X, env)
		if _, field := receiver.fields[name]; field {
			// A function field reads that field, not every sibling of its struct.
			receiver = j.selectField(selected, receiver)
			fieldCall = true
		}
	}
	if name == "Statement" {
		var span *statementSpan
		for _, candidate := range receiver.spans {
			if j.closed[candidate] {
				continue
			}
			if span != nil {
				span = nil // Two live bindings cannot establish the recording span.
				break
			}
			span = candidate
		}
		previous := j.recording
		recording := &statementRecording{span: span, loop: j.loop}
		j.recording = recording
		for _, arg := range call.Args {
			j.invoke(j.expr(arg, env), nil)
		}
		j.recording = previous
		if recording.runs > 1 {
			j.offence(j.at(call), "one Statement callback executes more than one physical statement")
		}
		return statementValue{}
	}
	var args []statementValue
	for _, arg := range call.Args {
		args = append(args, j.expr(arg, env))
	}
	all := joinStatementValues(args...)
	if pkg == testdbcostImport && name == "Start" {
		span := &statementSpan{}
		if len(call.Args) > 1 {
			span.kind, _ = stringLiteral(call.Args[1])
		}
		for _, arg := range call.Args {
			if attr, ok := arg.(*ast.CallExpr); ok {
				if attrName, q := callee(attr.Fun); attrName == "DB" && j.importedName(q, env) == testdbcostImport && len(attr.Args) == 1 {
					names := j.expr(attr.Args[0], env).names
					if len(names) == 1 {
						span.db = names[0]
					}
				}
			}
		}
		return statementValue{spans: []*statementSpan{span}}
	}
	if name == "End" && len(receiver.spans) > 0 {
		for _, span := range receiver.spans {
			j.closed[span] = true
		}
		return statementValue{}
	}
	if statementTesting(receiver) && slices.Contains([]string{"Error", "Errorf", "Fatal", "Fatalf", "Log", "Logf", "Skip", "Skipf"}, name) {
		return statementValue{}
	}
	if receiver.command {
		if slices.Contains([]string{"Run", "Output", "CombinedOutput"}, name) {
			j.run(call, receiver, env)
		} else {
			j.unsupported(call, receiver, "unresolved process execution/control "+name)
		}
		return statementValue{}
	}
	if kind := j.source.sites[call]; kind != "" && kind != "create" && kind != "drop" && kind != "rename" {
		value := all
		value.sites = []*statementSite{{at: j.at(call), kind: "drop", runs: 1}}
		j.inventory.statementUses = append(j.inventory.statementUses, statementDelegateUse{entry: kind, at: j.at(call), args: args, owner: j.owner(value, env)})
		return statementValue{}
	}
	if pkg == "os/exec" && (name == "Command" || name == "CommandContext") {
		program := 0
		if name == "CommandContext" {
			program = 1
		}
		executable := ""
		if program < len(call.Args) {
			executable, _ = stringLiteral(call.Args[program])
		}
		if filepath.Base(executable) != "psql" {
			j.unsupported(call, all, "SQL carrier passed to an unrecognized process")
		}
		all.command = true
		return all
	}
	if statementSenders[name] {
		if len(args) > 1 {
			j.run(call, args[1], env)
		}
		return statementValue{}
	}
	if pkg == "fmt" && slices.Contains([]string{"Sprintf", "Sprint", "Sprintln"}, name) || (pkg == "strings" || pkg == "bytes") && (name == "TrimPrefix" || name == "CutPrefix") {
		return all
	}
	if textReaders[pkg+"."+name] || pkg == "fmt" && slices.Contains([]string{"Printf", "Print", "Println", "Fprintf", "Fprint", "Fprintln"}, name) || pkg == "maps" && name == "Keys" {
		return statementValue{}
	}
	if _, bare := call.Fun.(*ast.Ident); bare {
		if value, bound := env.lookup(name); bound {
			if value.closure != nil || value.function != nil {
				return j.invoke(value, args)
			}
			for _, arg := range args {
				j.unsupported(call, arg, "unresolved bound function "+name)
			}
			return statementValue{}
		}
		if name == "append" || name == "string" {
			return all
		}
		if name == "len" || name == "cap" || name == "delete" {
			return statementValue{}
		}
	}
	if kind := j.source.sites[call]; kind == "create" || kind == "drop" {
		return all
	}
	if literal, ok := call.Fun.(*ast.FuncLit); ok {
		return j.invoke(j.expr(literal, env), args)
	}
	if fieldCall {
		if receiver.closure != nil || receiver.function != nil {
			return j.invoke(receiver, args)
		}
		for _, arg := range args {
			j.unsupported(call, arg, "unresolved function field call "+types.ExprString(call.Fun))
		}
		j.unsupported(call, receiver, "unresolved function field "+types.ExprString(call.Fun))
		return statementValue{names: receiver.names}
	}
	runner := statementTesting(receiver) && (name == "Cleanup" || name == "Run") || receiver.typ == "sync.WaitGroup" && name == "Go" || receiver.typ == "sync.Once" && name == "Do"
	if runner {
		previous := j.recording
		if name == "Cleanup" || name == "Go" {
			j.recording = nil
		}
		for _, arg := range args {
			if arg.closure != nil || arg.function != nil {
				j.invoke(arg, nil)
			}
		}
		j.recording = previous
		return statementValue{}
	}
	if j.relevant(all) || j.relevant(receiver) {
		if source := j.resolve(call, receiver, pkg); source != nil {
			parent := env
			if source.decl.Recv != nil {
				parent = newStatementScope(env)
				for _, field := range source.decl.Recv.List {
					for _, name := range field.Names {
						parent.put(name.Name, receiver, true)
					}
				}
			}
			return j.function(source, args, parent)
		}
		for _, arg := range args {
			j.unsupported(call, arg, "unresolved carrier call "+types.ExprString(call.Fun))
		}
		j.unsupported(call, receiver, "unresolved carrier receiver "+types.ExprString(call.Fun))
	}
	if pkg == "" {
		if source := j.resolve(call, receiver, pkg); source != nil {
			return joinStatementValues(statementValue{names: receiver.names}, source.resultValue())
		}
	}
	return statementValue{names: receiver.names}
}

func (w *workWalk) finishStatements() {
	for entry, source := range w.inventory.statementDefs {
		judge := newStatementJudge(w.inventory, source)
		var args []statementValue
		var formal *statementSpan
		for _, field := range source.decl.Type.Params.List {
			for range field.Names {
				value := statementValue{}
				if strings.Contains(types.ExprString(field.Type), ".Span") {
					formal = &statementSpan{kind: "drop"}
					value.spans = []*statementSpan{formal}
				}
				args = append(args, value)
			}
		}
		judge.function(source, args, nil)
		judge.finish()
		for _, use := range w.inventory.statementUses {
			if use.entry != entry {
				continue
			}
			passed := false
			for i, arg := range args {
				if len(arg.spans) > 0 && i < len(use.args) {
					passed = use.owner != nil && slices.Contains(use.args[i].spans, use.owner)
				}
			}
			if formal == nil || !passed {
				judge.offence(use.at, "listed delegate "+entry+" is not passed the span that records this site")
			}
		}
	}
	for _, use := range w.inventory.statementUses {
		if w.inventory.statementDefs[use.entry] == nil {
			w.inventory.statementOffences = append(w.inventory.statementOffences, use.at+": no source for listed delegate "+use.entry)
		}
	}
	slices.Sort(w.inventory.statementOffences)
}

func TestEveryDatabaseStatementRecordsItsOutcome(t *testing.T) {
	t.Parallel()
	inventory, err := databaseWork()
	if err != nil {
		t.Fatal(err)
	}
	if len(inventory.statementOffences) > 0 {
		t.Fatalf("database statement outcomes are not established:\n\t%s", strings.Join(inventory.statementOffences, "\n\t"))
	}
}

// These controls exercise the same parsed population as M2. SQL is substituted only when
// writing the fixture, so fixture source strings are not sites of the module's own walk.
func TestStatementInventoryFollowsExecutionsAndSpanBindings(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, body, helpers string
		want                []string
	}{
		{"literal", `span.Statement(func() error { _, err := conn.Exec(ctx, "DROP_DATABASE "+name); return err })`, "", nil},
		{"carrier", `sql := "DROP_DATABASE "+name; span.Statement(func() error { _, err := conn.Exec(ctx, sql); return err })`, "", nil},
		{"builder", `sql := build(name); span.Statement(func() error { _, err := conn.Exec(ctx, sql); return err })`, `func build(name string) string { return "DROP_DATABASE "+name }`, nil},
		{"forwarded retry", `sql := "DROP_DATABASE "+name; retry(ctx, conn, sql, span)`, `func retry(ctx any, conn any, sql string, span *testdbcost.Span) { for { span.Statement(func() error { _, err := conn.Exec(ctx, sql); return err }); break }; span.Statement(func() error { _, err := conn.Exec(ctx, sql+" with (force)"); return err }) }`, nil},
		{"retry moved out with wrapped call remaining", `sql := "DROP_DATABASE "+name; retry(ctx, conn, sql, span)`, `func retry(ctx any, conn any, sql string, span *testdbcost.Span) { for { _, _ = conn.Exec(ctx, sql); break }; span.Statement(func() error { _, err := conn.Exec(ctx, sql+" with (force)"); return err }) }`, []string{"retry"}},
		{"moved out with callback remaining", `sql := "DROP_DATABASE "+name; span.Statement(func() error { return nil }); _, _ = conn.Exec(ctx, sql)`, "", []string{"work"}},
		{"stored inside callback only", `span.Statement(func() error { sql := "DROP_DATABASE "+name; _ = sql; return nil })`, "", []string{"work"}},
		{"unrelated receiver", `other := testdbcost.Start(nil, "drop", "other", testdbcost.DB(otherName)); sql := "DROP_DATABASE "+name; other.Statement(func() error { _, err := conn.Exec(ctx, sql); return err }); other.End(nil)`, "", []string{"work"}},
		{"span shadow restored", `sql := "DROP_DATABASE "+name; { span := testdbcost.Start(nil, "drop", "other", testdbcost.DB(otherName)); span.End(nil) }; span.Statement(func() error { _, err := conn.Exec(ctx, sql); return err })`, "", nil},
		{"carrier shadow restored", `sql := "DROP_DATABASE "+name; { sql := "select 1"; _, _ = conn.Exec(ctx, sql) }; span.Statement(func() error { _, err := conn.Exec(ctx, sql); return err })`, "", nil},
		{"unresolved second path", `sql := "DROP_DATABASE "+name; span.Statement(func() error { _, err := conn.Exec(ctx, sql); return err }); unknown(sql)`, "", []string{"work"}},
		{"loop inside callback", `sql := "DROP_DATABASE "+name; span.Statement(func() error { for { _, _ = conn.Exec(ctx, sql); break }; return nil })`, "", []string{"work"}},
		{"two executions in callback", `sql := "DROP_DATABASE "+name; span.Statement(func() error { _, _ = conn.Exec(ctx, sql); _, err := conn.Exec(ctx, sql); return err })`, "", []string{"work"}},
		{"command construction outside execution inside", `sql := "DROP_DATABASE "+name; cmd := exec.Command("psql", "-c", sql); span.Statement(func() error { return cmd.Run() })`, "", nil},
		{"command construction inside execution outside", `sql := "DROP_DATABASE "+name; var cmd any; span.Statement(func() error { cmd = exec.Command("psql", "-c", sql); return nil }); cmd.Run()`, "", []string{"work"}},
		{"command never run", `sql := "DROP_DATABASE "+name; _ = exec.Command("psql", "-c", sql)`, "", []string{"work"}},
		{"diagnostic argument", `sql := "DROP_DATABASE "+name; span.Statement(func() error { _, err := conn.Exec(ctx, sql); return failed(sql, err) })`, `func failed(what string, err error) error { return fmt.Errorf("%s: %w", what, err) }`, nil},
		{"recorder outcome without SQL", `span.Statement(func() error { return &pgconn.PgError{Code: "55006"} })`, "", nil},
		{"uninvoked callback", `saved := func() { span.Statement(func() error { _, _ = conn.Exec(ctx, "DROP_DATABASE "+name); return nil }) }; _ = saved`, "", []string{"work"}},
		{"goroutine execution outlives callback", `sql := "DROP_DATABASE "+name; span.Statement(func() error { go func() { _, _ = conn.Exec(ctx, sql) }(); return nil })`, "", []string{"work"}},
		{"create literal", `made := testdbcost.Start(nil, "create", "make", testdbcost.DB(name)); made.Statement(func() error { _, err := conn.Exec(ctx, "CREATE_DATABASE "+name+" strategy file_copy"); return err }); made.End(nil)`, "", nil},
		{"create in drop receiver", `made := testdbcost.Start(nil, "create", "make", testdbcost.DB(name)); span.Statement(func() error { _, err := conn.Exec(ctx, "CREATE_DATABASE "+name+" strategy file_copy"); return err }); made.End(nil)`, "", []string{"work"}},
		{"unresolved stored second path", `sql := "DROP_DATABASE "+name; span.Statement(func() error { _, err := conn.Exec(ctx, sql); return err }); state.pending = sql`, "", []string{"work"}},
		{"unresolved callback second path", `sql := "DROP_DATABASE "+name; span.Statement(func() error { _, err := conn.Exec(ctx, sql); return err }); hold(func() { _, _ = conn.Exec(ctx, sql) })`, "", []string{"work"}},
		{"testing TB diagnostics through an alias", `sql := "DROP_DATABASE "+name; span.Statement(func() error { _, err := conn.Exec(ctx, sql); return err }); parent := t; parent.Errorf("%s", sql); parent.Fatalf("%s", sql)`, "", nil},
		{"similarly named diagnostic method executes SQL", `sql := "DROP_DATABASE "+name; span.Statement(func() error { _, err := conn.Exec(ctx, sql); return err }); other.Errorf(ctx, conn, sql)`, `func (other otherTB) Errorf(ctx any, conn any, sql string) { _, _ = conn.Exec(ctx, sql) }`, []string{"Errorf"}},
		{"shadowed testing binding is not diagnostic", `sql := "DROP_DATABASE "+name; span.Statement(func() error { _, err := conn.Exec(ctx, sql); return err }); { t := other; t.Errorf(ctx, conn, sql) }`, `func (other otherTB) Errorf(ctx any, conn any, sql string) { _, _ = conn.Exec(ctx, sql) }`, []string{"Errorf"}},
		{"import alias retains a text reader", `sql := "DROP_DATABASE "+name; span.Statement(func() error { _, err := conn.Exec(ctx, sql); return err }); diagnostic.Errorf("%s", sql)`, "", nil},
		{"stored map values are diagnostic", `sql := "DROP_DATABASE "+name; span.Statement(func() error { _, err := conn.Exec(ctx, sql); return err }); shared.pending[name] = sql`, statementDiagnosticStorage, nil},
		{"stored map also executes an unwrapped value", `sql := "DROP_DATABASE "+name; span.Statement(func() error { _, err := conn.Exec(ctx, sql); return err }); shared.pending[name] = sql`, statementDiagnosticStorage + `func escaped(conn any) { copy := shared.pending; _, _ = conn.Exec(nil, copy["db"]) }`, []string{"work"}},
		{"stored map also has an unresolved consumer", `sql := "DROP_DATABASE "+name; span.Statement(func() error { _, err := conn.Exec(ctx, sql); return err }); shared.pending[name] = sql`, statementDiagnosticStorage + `func escaped() { unknown(shared.pending["db"]) }`, []string{"work"}},
		{"returned entry runs its once callback", `entry := templateEntry(); entry.once.Do(func() { span.Statement(func() error { _, err := conn.Exec(ctx, "DROP_DATABASE "+name); return err }) })`, `type templateDatabase struct { once sync.Once }; func templateEntry() *templateDatabase { return nil }`, nil},
		{"returned entry does not wrap its once callback", `entry := templateEntry(); entry.once.Do(func() { _, _ = conn.Exec(ctx, "DROP_DATABASE "+name) })`, `type templateDatabase struct { once sync.Once }; func templateEntry() *templateDatabase { return nil }`, []string{"work"}},
		{"returned entry resolves an executing method", `sql := "DROP_DATABASE "+name; entry := templateEntry(); entry.send(ctx, conn, sql)`, `type templateDatabase struct { once sync.Once }; func templateEntry() *templateDatabase { return nil }; func (entry *templateDatabase) send(ctx any, conn any, sql string) { _, _ = conn.Exec(ctx, sql) }`, []string{"send"}},
		{"stored map has an unrelated function field", `sql := "DROP_DATABASE "+name; span.Statement(func() error { _, err := conn.Exec(ctx, sql); return err }); shared.pending[name] = sql`, statementDiagnosticStorage + `func openAdmin() { if shared.pools != nil { shared.pools(nil) } }`, nil},
		{"function field consumes the stored projection", `sql := "DROP_DATABASE "+name; span.Statement(func() error { _, err := conn.Exec(ctx, sql); return err }); shared.pending[name] = sql`, statementDiagnosticStorage + `func openAdmin() { shared.pools(shared.pending["db"]) }`, []string{"work"}},
		{"function field consumes the stored aggregate", `sql := "DROP_DATABASE "+name; span.Statement(func() error { _, err := conn.Exec(ctx, sql); return err }); shared.pending[name] = sql`, statementDiagnosticStorage + `func openAdmin() { shared.pools(shared) }`, []string{"work"}},
		{"reassigned span has one live binding", `sql := "DROP_DATABASE "+name; span.End(nil); span = testdbcost.Start(nil, "drop", "retry", testdbcost.DB(name)); span.Statement(func() error { _, err := conn.Exec(ctx, sql); return err })`, "", nil},
		{"reassigned span has two live bindings", `sql := "DROP_DATABASE "+name; span = testdbcost.Start(nil, "drop", "other", testdbcost.DB(name)); span.Statement(func() error { _, err := conn.Exec(ctx, sql); return err })`, "", []string{"work"}},
		{"scenario field reaches an aliased runner", `compared.Run(t, compared.Scenario{Run: func(t check.TB) { span.Statement(func() error { _, err := conn.Exec(ctx, "DROP_DATABASE "+name); return err }) }})`, "", nil},
		{"scenario callback is only stored", `compared.Store(t, compared.Scenario{Run: func(t check.TB) { span.Statement(func() error { _, err := conn.Exec(ctx, "DROP_DATABASE "+name); return err }) }})`, "", []string{"work"}},
		{"unresolved struct-wrapped consumer retains a wrapped path", `sql := "DROP_DATABASE "+name; span.Statement(func() error { _, err := conn.Exec(ctx, sql); return err }); opaque.Run(t, compared.Scenario{Run: func(t check.TB) { _, _ = conn.Exec(ctx, sql) }})`, "", []string{"work"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			text := `package fixture
import (
 "github.com/sjawhar/envoy/testdbcost"
 compared "github.com/sjawhar/envoy/testdbcost/setunset"
 observe "github.com/sjawhar/envoy/internal/effects"
 opaque "example.invalid/unknown"
 "fmt"
 diagnostic "fmt"
 "maps"
 "slices"
 "os"
 "os/exec"
 check "testing"
 "sync"
)
type otherTB struct{}
func work(ctx any, conn any, name, otherName string, t check.TB, other otherTB) {
 span := testdbcost.Start(nil, "drop", "work", testdbcost.DB(name))
 ` + row.body + `
 span.End(nil)
}
` + row.helpers
			text = strings.ReplaceAll(text, "DROP_DATABASE", siteOpenings["drop"])
			text = strings.ReplaceAll(text, "CREATE_DATABASE", siteOpenings["create"])
			writeStatementFixture(t, root, text)
			inventory, err := readDatabaseWork(root, workExemptions{})
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, offence := range inventory.statementOffences {
				who := statementOffender(offence)
				if !slices.Contains(got, who) {
					got = append(got, who)
				}
			}
			slices.Sort(got)
			if !slices.Equal(got, row.want) {
				t.Fatalf("offending functions = %v, want %v:\n%s", got, row.want, strings.Join(inventory.statementOffences, "\n"))
			}
			for _, kind := range siteKinds {
				if len(inventory.unrecorded[kind]) != 0 {
					t.Errorf("statement control changed M2's %s verdict: %v", kind, inventory.unrecorded[kind])
				}
			}
		})
	}
}

// Effect summaries read the same parsed functions. Imports are followed only to local
// module sources, including explicit local replacements, without loading or compiling Go.
type statementField struct {
	directory *statementDirectory
	name      string
}

type statementDeclaration struct {
	source *statementSource
	typ    ast.Expr
	values []ast.Expr
}

type statementPackages struct {
	modules     map[string]string
	directories map[string]*statementDirectory
}

type statementDirectory struct {
	facts                    []*funcFacts
	index                    map[string][]*funcFacts
	globals                  map[string]statementDeclaration
	types                    map[string]statementDeclaration
	root, module, importPath string
	packages                 *statementPackages
	storageChecks            map[string][]string
	storageBusy              map[string]bool
}

func statementModuleRoots(root string) map[string]string {
	module := strings.TrimSuffix(testdbcostImport, "/testdbcost")
	roots := map[string]string{}
	if data, err := os.ReadFile(filepath.Join(root, "go.mod")); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			line, _, _ = strings.Cut(line, "//")
			fields := strings.Fields(line)
			if len(fields) == 2 && fields[0] == "module" {
				module = fields[1]
			}
			if len(fields) > 0 && fields[0] == "replace" {
				fields = fields[1:]
			}
			for i, field := range fields {
				if field == "=>" && i > 0 && i+1 < len(fields) {
					local := strings.Trim(fields[i+1], "\"")
					if strings.HasPrefix(local, ".") || filepath.IsAbs(local) {
						if !filepath.IsAbs(local) {
							local = filepath.Join(root, local)
						}
						roots[fields[0]] = filepath.Clean(local)
					}
				}
			}
		}
	}
	roots[module] = filepath.Clean(root)
	return roots
}

func newStatementDirectory(facts []*funcFacts, packages *statementPackages) *statementDirectory {
	d := &statementDirectory{facts: facts, index: byPlainName(facts), globals: map[string]statementDeclaration{},
		types: map[string]statementDeclaration{}, storageChecks: map[string][]string{}, storageBusy: map[string]bool{}}
	if len(facts) == 0 {
		return d
	}
	d.root = facts[0].statement.read.root
	if packages == nil {
		packages = &statementPackages{modules: statementModuleRoots(d.root), directories: map[string]*statementDirectory{}}
	}
	d.packages = packages
	for module, root := range packages.modules {
		if filepath.Clean(root) == filepath.Clean(d.root) {
			d.module = module
		}
	}
	d.importPath = strings.TrimSuffix(d.module+"/"+filepath.ToSlash(filepath.Dir(facts[0].relative)), "/.")
	packages.directories[filepath.Clean(filepath.Dir(facts[0].file))] = d
	seen := map[*ast.File]bool{}
	for _, f := range facts {
		source := f.statement
		source.directory, source.index = d, d.index
		if seen[source.read.syntax] || source.read.syntax == nil {
			continue
		}
		seen[source.read.syntax] = true
		for _, decl := range source.read.syntax.Decls {
			if decl, ok := decl.(*ast.GenDecl); ok {
				for _, spec := range decl.Specs {
					switch spec := spec.(type) {
					case *ast.TypeSpec:
						d.types[source.read.pkg+"."+spec.Name.Name] = statementDeclaration{source: source, typ: spec.Type}
					case *ast.ValueSpec:
						typ := spec.Type
						if typ == nil && len(spec.Values) == 1 {
							value := spec.Values[0]
							if pointer, ok := value.(*ast.UnaryExpr); ok {
								value = pointer.X
							}
							if literal, ok := value.(*ast.CompositeLit); ok {
								typ = literal.Type
							}
						}
						for _, name := range spec.Names {
							d.globals[source.read.pkg+"."+name.Name] = statementDeclaration{source: source, typ: typ, values: spec.Values}
						}
					}
				}
			}
		}
	}
	return d
}

func (d *statementDirectory) imported(importPath string) (*statementDirectory, error) {
	module, root := "", ""
	for prefix, candidate := range d.packages.modules {
		if (importPath == prefix || strings.HasPrefix(importPath, prefix+"/")) && len(prefix) > len(module) {
			module, root = prefix, candidate
		}
	}
	if root == "" {
		return nil, fmt.Errorf("no local source for %s", importPath)
	}
	dir := filepath.Clean(filepath.Join(root, strings.TrimPrefix(strings.TrimPrefix(importPath, module), "/")))
	if cached := d.packages.directories[dir]; cached != nil {
		return cached, nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var facts []*funcFacts
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") {
			continue
		}
		at := filepath.Join(dir, entry.Name())
		set := token.NewFileSet()
		file, err := parser.ParseFile(set, at, nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		relative, err := filepath.Rel(root, at)
		if err != nil {
			return nil, err
		}
		read := fileReader{fileSet: set, at: filepath.ToSlash(at), relative: filepath.ToSlash(relative),
			pkg: file.Name.Name, root: root, syntax: file, dbcost: importNames(file, testdbcostImport)}
		for _, decl := range file.Decls {
			if function, ok := decl.(*ast.FuncDecl); ok && function.Body != nil {
				facts = append(facts, read.function(function))
			}
		}
	}
	if len(facts) == 0 {
		return nil, fmt.Errorf("%s has no function bodies", importPath)
	}
	found := newStatementDirectory(facts, d.packages)
	for _, f := range facts {
		for call, name := range f.statement.calls {
			for _, builder := range found.index[name] {
				if builder.builder != "" {
					f.statement.sites[call] = builder.builder
				}
			}
		}
	}
	return found, nil
}

func (s *statementSource) typeValue(expr ast.Expr, seen map[string]bool) statementValue {
	switch expr := expr.(type) {
	case *ast.StarExpr:
		return s.typeValue(expr.X, seen)
	case *ast.SelectorExpr:
		if pkg, ok := expr.X.(*ast.Ident); ok {
			return statementValue{typ: s.imports[pkg.Name] + "." + expr.Sel.Name}
		}
	case *ast.Ident:
		key := s.read.pkg + "." + expr.Name
		value := statementValue{typ: s.directory.importPath + "." + expr.Name}
		if declaration, ok := s.directory.types[key]; ok && !seen[key] {
			seen[key] = true
			value.fields = declaration.source.typeValue(declaration.typ, seen).fields
			delete(seen, key)
		}
		return value
	case *ast.StructType:
		value := statementValue{fields: map[string]statementValue{}}
		for _, field := range expr.Fields.List {
			for _, name := range field.Names {
				value.fields[name.Name] = s.typeValue(field.Type, seen)
			}
		}
		return value
	}
	return statementValue{}
}

func (j *statementJudge) identifier(name string, env *statementScope) statementValue {
	if value, found := env.lookup(name); found {
		return value
	}
	key := j.source.read.pkg + "." + name
	if declaration, ok := j.source.directory.globals[key]; ok {
		value := declaration.source.typeValue(declaration.typ, map[string]bool{})
		value.names = []string{name}
		value.references = []statementField{{directory: j.source.directory, name: key}}
		return value
	}
	for _, f := range j.source.index[name] {
		if f.statement.read.pkg == j.source.read.pkg && f.statement.decl.Recv == nil {
			return statementValue{function: f.statement}
		}
	}
	return statementValue{names: []string{name}}
}

func (j *statementJudge) contents(value statementValue) statementValue {
	for _, ref := range value.references {
		for field, stored := range j.stored {
			if ref.directory == field.directory && (ref.name == field.name || strings.HasPrefix(field.name, ref.name+".")) {
				value = joinStatementValues(value, stored)
			}
		}
	}
	return value
}

func (j *statementJudge) relevant(value statementValue) bool {
	value = j.contents(value)
	if len(value.sites) > 0 || len(value.spans) > 0 || value.closure != nil || value.function != nil && len(value.function.sites) > 0 {
		return true
	}
	for _, field := range value.fields {
		if j.relevant(field) {
			return true
		}
	}
	return false
}

func (j *statementJudge) importedName(qualifier string, env *statementScope) string {
	if _, bound := env.lookup(qualifier); bound {
		return ""
	}
	return j.source.imports[qualifier]
}

func statementTesting(value statementValue) bool {
	return slices.Contains([]string{"testing.T", "testing.B", "testing.F", "testing.TB"}, value.typ)
}

// storageDiagnostic checks every package-level use, not just one recognized reader.
// A probe injects only the stored value; unrelated SQL origins do not supply coverage.
func (d *statementDirectory) storageDiagnostic(field statementField) []string {
	if errors, ok := d.storageChecks[field.name]; ok {
		return errors
	}
	if d.storageBusy[field.name] {
		return []string{"recursive storage effect for " + field.name}
	}
	d.storageBusy[field.name] = true
	defer delete(d.storageBusy, field.name)
	pkg, rest, _ := strings.Cut(field.name, ".")
	root, _, _ := strings.Cut(rest, ".")
	var errors []string
	for _, f := range d.facts {
		if f.statement.read.pkg != pkg {
			continue
		}
		uses := false
		ast.Inspect(f.statement.decl.Body, func(node ast.Node) bool {
			if ident, ok := node.(*ast.Ident); ok && ident.Name == root {
				uses = true
			}
			return true
		})
		if !uses {
			continue
		}
		inventory := &workInventory{}
		probe := newStatementJudge(inventory, f.statement)
		probe.probe = true
		probe.stored[field] = statementValue{sites: []*statementSite{{at: "stored value", kind: "drop"}}}
		probe.function(f.statement, nil, nil)
		errors = append(errors, inventory.statementOffences...)
	}
	for _, declaration := range d.globals {
		if declaration.source.read.pkg != pkg {
			continue
		}
		for _, value := range declaration.values {
			ast.Inspect(value, func(node ast.Node) bool {
				if ident, ok := node.(*ast.Ident); ok && ident.Name == root {
					errors = append(errors, fmt.Sprintf("%s:%d: stored carrier reaches a package initializer", declaration.source.read.at, declaration.source.read.fileSet.Position(node.Pos()).Line))
				}
				return true
			})
		}
	}
	d.storageChecks[field.name] = errors
	return errors
}

func (j *statementJudge) store(node ast.Expr, value statementValue, env *statementScope) {
	if !j.relevant(value) {
		return
	}
	target := node
	if index, ok := node.(*ast.IndexExpr); ok {
		target = index.X
	}
	storage := j.expr(target, env)
	if len(storage.references) != 1 {
		j.unsupported(node, value, "carrier stored outside a resolved package field: "+types.ExprString(node))
		return
	}
	field := storage.references[0]
	for _, problem := range field.directory.storageDiagnostic(field) {
		j.unsupported(node, value, "stored carrier has an unresolved use: "+problem)
	}
}

func statementOffender(offence string) string {
	at, _, _ := strings.Cut(offence, ": ")
	words := strings.Fields(at)
	if len(words) < 2 {
		return at
	}
	return words[len(words)-1]
}

func (j *statementJudge) carriers(value statementValue, seen map[ast.Node]bool) statementValue {
	value = j.contents(value)
	out := statementValue{sites: value.sites}
	for _, field := range value.fields {
		out = joinStatementValues(out, j.carriers(field, seen))
	}
	if closure := value.closure; closure != nil && !seen[closure.lit] {
		seen[closure.lit] = true
		out = joinStatementValues(out, j.carriers(j.closureValue(closure), seen))
	}
	if source := value.function; source != nil && !seen[source.decl] {
		seen[source.decl] = true
		for node, kind := range source.sites {
			if kind == "create" || kind == "drop" {
				out.sites = append(out.sites, &statementSite{kind: kind, at: fmt.Sprintf("%s:%d %s", source.read.at, source.read.fileSet.Position(node.Pos()).Line, source.decl.Name.Name)})
			}
		}
	}
	return out
}

func (j *statementJudge) resolve(call *ast.CallExpr, receiver statementValue, imported string) *statementSource {
	name, _ := callee(call.Fun)
	directory := j.source.directory
	if imported != "" {
		var err error
		directory, err = directory.imported(imported)
		if err != nil {
			return nil
		}
	}
	var found []*statementSource
	_, selected := call.Fun.(*ast.SelectorExpr)
	for _, f := range directory.index[name] {
		source := f.statement
		if imported != "" {
			if source.decl.Recv == nil && !strings.HasSuffix(source.read.pkg, "_test") {
				found = append(found, source)
			}
			continue
		}
		if source.read.pkg != j.source.read.pkg {
			continue
		}
		if selected {
			if source.decl.Recv == nil || receiver.typ == "" {
				continue
			}
			for _, field := range source.decl.Recv.List {
				if source.typeValue(field.Type, map[string]bool{}).typ == receiver.typ {
					found = append(found, source)
				}
			}
		} else if source.decl.Recv == nil {
			found = append(found, source)
		}
	}
	if len(found) == 1 {
		return found[0]
	}
	return nil
}

const statementDiagnosticStorage = `
var shared struct { pending map[string]string; pools func(any) }
func report() {
	names := slices.Sorted(maps.Keys(shared.pending))
	var statements []string
	for _, name := range names { statements = append(statements, shared.pending[name]) }
	for _, sql := range statements { diagnostic.Fprintf(os.Stderr, "%s", sql) }
	observe.WaitingOn(nil, statements...)
}
`

func writeStatementFixture(t *testing.T, root, text string) {
	t.Helper()
	files := map[string]string{
		"go.mod":          "module github.com/sjawhar/envoy\n",
		"fixture_test.go": text,
		"internal/effects/effects.go": `package effects
func WaitingOn(conn any, statements ...string) {
	_, _ = conn.Query(nil, "select $1", statements)
}
`,
		"testdbcost/setunset/runner.go": `package setunset
import "testing"
type Scenario struct { Run func(testing.TB) }
func Run(t testing.TB, scenario Scenario) { runInCopy(t, scenario) }
func runInCopy(t testing.TB, scenario Scenario) { scenario.Run(t) }
func Store(t testing.TB, scenario Scenario) { _ = scenario }
`,
	}
	for name, content := range files {
		at := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(at), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(at, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}
