// Package errortext keeps error text out of Dispatch refusals and their logs.
// Only a listed Dispatch-authored refusal may carry the text of an error.
package errortext

import (
	"go/ast"
	"go/token"
	"go/types"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/types/typeutil"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// Analyzer finds error text in refusal bodies and their log calls.
//
// It builds its own SSA (buildSSA) rather than requiring buildssa: a required analyzer runs on
// every package this one's facts are read from, the standard library and the module's
// dependencies included, and most of those the analyzer skips.
var Analyzer = &analysis.Analyzer{
	Name:      "errortext",
	Doc:       "reports raw error text written in a Dispatch refusal or its log",
	FactTypes: []analysis.Fact{new(errorTextFact), new(refusalWriterFact)},
	Run:       run,
}

type sink struct {
	message int
	code    int
	kind    sinkKind
	fixed   string
	writer  *refusalWriterFact
	returns uint64
}

type sinkKind uint8

const (
	messageSink sinkKind = iota
	formatSink
	builderSink
	wrapperSink
	logSink
)

func directSink(callee *types.Func, last int) (sink, bool) {
	if callee.Pkg() == nil {
		return sink{}, false
	}
	switch callee.Pkg().Path() {
	case report.APIRefusalPackage:
		switch callee.Name() {
		case "Write", "WriteAt":
			return sink{message: last, code: 3, kind: messageSink}, true
		case "Render":
			return sink{message: last, code: 1, kind: messageSink}, true
		case "WriteBody":
			return sink{message: last, code: 3, kind: builderSink}, true
		case "Relay":
			return sink{message: -1, code: -1, kind: messageSink}, true
		}
	case report.APIPackage:
		switch callee.Name() {
		case "writeError", "writeErrorAt":
			return sink{message: last, code: 2, kind: messageSink}, true
		case "writeBody":
			return sink{message: last, code: 2, kind: builderSink}, true
		case "errorf":
			return sink{message: 1, code: 0, kind: formatSink, returns: 1 << 0}, true
		case "testHookFailure":
			return sink{message: last, code: 0, kind: messageSink}, true
		case "writeHandlerError", "writeAuthenticationError":
			return sink{message: -1, code: -1, kind: messageSink}, true
		}
	case report.DispatchPrefix + "identity":
		if callee.Name() == "WriteError" {
			return sink{message: -1, code: -1, kind: messageSink}, true
		}
	}
	return sink{}, false
}

func (a *analysisState) refusalSink(call *ast.CallExpr, callee *types.Func) (sink, bool) {
	if callee == nil || callee.Pkg() == nil {
		return sink{}, false
	}
	if s, ok := directSink(callee, len(call.Args)-1); ok {
		return s, true
	}
	if w := a.writer(callee); w != nil {
		return w.sink(), true
	}
	return sink{}, false
}

type site struct {
	at     token.Pos
	call   *ast.CallExpr
	code   ast.Expr
	owner  string
	file   string
	sink   sink
	groups []ast.Node
}

const (
	apiErrorType    = "apiError"
	apiErrorMessage = "message"
	apiErrorCode    = "code"
)

var literalSink = sink{message: 0, code: 1, kind: messageSink, returns: 1 << 0}

func (a *analysisState) refusalSites() map[token.Pos]site {
	pass := a.pass
	sites := make(map[token.Pos]site)
	writers := make(map[ast.Node]bool)
	for _, file := range pass.Files {
		filename := filepath.Base(pass.Fset.File(file.Pos()).Name())
		if strings.HasSuffix(filename, "_test.go") {
			continue
		}
		ast.PreorderStack(file, nil, func(n ast.Node, stack []ast.Node) bool {
			var key token.Pos
			var s site
			switch n := n.(type) {
			case *ast.CallExpr:
				callee := typeutil.StaticCallee(pass.TypesInfo, n)
				if callee == nil || callee.Pkg() == nil {
					return true
				}
				kind, refusal := a.refusalSink(n, callee)
				if built, ok := a.calls[n.Lparen]; refusal && ok && dropped(built, kind) {
					return true
				}
				if !refusal {
					if callee.Pkg().Path() != "log/slog" || !isLogCall(callee.Name()) {
						return true
					}
					kind = sink{message: 0, code: -1, kind: logSink}
				}
				key, s = n.Lparen, site{at: n.Pos(), call: n, sink: kind}
				if kind.code >= 0 && kind.code < len(n.Args) {
					s.code = n.Args[kind.code]
				}
			case *ast.CompositeLit:
				var ok bool
				if key, s, ok = a.literalSite(n); !ok {
					return true
				}
			case *ast.SelectorExpr:
				var ok bool
				if key, s, ok = a.assignedSite(n, stack); !ok {
					return true
				}
			default:
				return true
			}
			s.file = filename
			for _, parent := range stack {
				switch parent := parent.(type) {
				case *ast.FuncDecl:
					s.owner = parent.Name.Name
				case *ast.FuncLit:
					s.groups = s.groups[:0]
				case *ast.BlockStmt, *ast.CaseClause, *ast.CommClause:
					s.groups = append(s.groups, parent)
				}
			}
			if s.sink.kind != logSink && len(s.groups) != 0 {
				writers[s.groups[len(s.groups)-1]] = true
			}
			sites[key] = s
			return true
		})
	}
	for pos, s := range sites {
		if s.sink.kind == logSink && !slices.ContainsFunc(s.groups, func(group ast.Node) bool { return writers[group] }) {
			delete(sites, pos)
		}
	}
	return sites
}

func (a *analysisState) literalSite(lit *ast.CompositeLit) (key token.Pos, s site, ok bool) {
	named, _ := types.Unalias(a.pass.TypesInfo.TypeOf(lit)).(*types.Named)
	if named == nil || named.Obj().Pkg() == nil || named.Obj().Pkg().Path() != report.APIPackage || named.Obj().Name() != apiErrorType {
		return token.NoPos, site{}, false
	}
	fields, _ := named.Underlying().(*types.Struct)
	if fields == nil {
		return token.NoPos, site{}, false
	}
	s = site{at: lit.Pos(), sink: literalSink}
	for i, element := range lit.Elts {
		name, value, pos := "", element, element.Pos()
		if pair, keyed := element.(*ast.KeyValueExpr); keyed {
			id, _ := pair.Key.(*ast.Ident)
			if id == nil {
				continue
			}
			name, value, pos = id.Name, pair.Value, pair.Colon
		} else if i < fields.NumFields() {
			name = fields.Field(i).Name()
		}
		switch name {
		case apiErrorMessage:
			key = pos
		case apiErrorCode:
			s.code = value
		}
	}
	if !key.IsValid() {
		return token.NoPos, site{}, false
	}
	if store, ok := a.stores[key]; ok && dropped(store, literalSink) {
		return token.NoPos, site{}, false
	}
	return key, s, true
}

func (a *analysisState) assignedSite(sel *ast.SelectorExpr, stack []ast.Node) (key token.Pos, s site, ok bool) {
	if len(stack) == 0 || !a.messageField(sel) {
		return token.NoPos, site{}, false
	}
	assign, _ := stack[len(stack)-1].(*ast.AssignStmt)
	if assign == nil || !slices.Contains(assign.Lhs, ast.Expr(sel)) {
		return token.NoPos, site{}, false
	}
	return sel.Sel.Pos(), site{at: sel.Pos(), sink: literalSink}, true
}

func (a *analysisState) messageField(sel *ast.SelectorExpr) bool {
	selection := a.pass.TypesInfo.Selections[sel]
	if selection == nil || selection.Kind() != types.FieldVal {
		return false
	}
	field := selection.Obj()
	if field.Pkg() == nil || field.Pkg().Path() != report.APIPackage || field.Name() != apiErrorMessage {
		return false
	}
	declared, _ := field.Pkg().Scope().Lookup(apiErrorType).(*types.TypeName)
	if declared == nil {
		return false
	}
	fields, _ := declared.Type().Underlying().(*types.Struct)
	if fields == nil {
		return false
	}
	for i := range fields.NumFields() {
		if fields.Field(i) == field {
			return true
		}
	}
	return false
}

func siteOf(inst ssa.Instruction, sites map[token.Pos]site) (site, []ssa.Value, bool) {
	switch inst := inst.(type) {
	case ssa.CallInstruction:
		s, ok := sites[inst.Pos()]
		if !ok || s.call == nil {
			return site{}, nil, false
		}
		common := inst.Common()
		args := common.Args
		if !common.IsInvoke() && common.Signature().Recv() != nil {
			args = args[1:]
		}
		return s, args, true
	case *ssa.Store:
		s, ok := sites[inst.Pos()]
		field, stored := inst.Addr.(*ssa.FieldAddr)
		if !ok || s.call != nil || !stored {
			return site{}, nil, false
		}
		return s, []ssa.Value{inst.Val, storedField(field.X, apiErrorCode)}, true
	}
	return site{}, nil, false
}

func storedField(base ssa.Value, name string) ssa.Value {
	uses := base.Referrers()
	if uses == nil {
		return nil
	}
	for _, use := range *uses {
		field, ok := use.(*ssa.FieldAddr)
		if !ok || field.X != base || fieldName(field) != name {
			continue
		}
		for _, write := range *field.Referrers() {
			if store, ok := write.(*ssa.Store); ok && store.Addr == field {
				return store.Val
			}
		}
	}
	return nil
}

func fieldName(field *ssa.FieldAddr) string {
	pointer, _ := field.X.Type().Underlying().(*types.Pointer)
	if pointer == nil {
		return ""
	}
	fields, _ := pointer.Elem().Underlying().(*types.Struct)
	if fields == nil || field.Field >= fields.NumFields() {
		return ""
	}
	return fields.Field(field.Field).Name()
}

func isLogCall(name string) bool {
	switch name {
	case "Debug", "Info", "Warn", "Error", "DebugContext", "InfoContext", "WarnContext", "ErrorContext", "Log", "LogAttrs":
		return true
	}
	return false
}

func run(pass *analysis.Pass) (any, error) {
	path := pass.Pkg.Path()
	dispatch := report.DispatchProduction(path)
	if !dispatch && (!report.InModule(path) || strings.HasPrefix(path, report.DispatchPrefix) || strings.HasSuffix(path, "test")) {
		return nil, nil
	}
	built, srcFuncs := buildSSA(pass)
	var functions []*ssa.Function
	for _, fn := range srcFuncs {
		if file := pass.Fset.File(fn.Pos()); file != nil && !strings.HasSuffix(file.Name(), "_test.go") {
			functions = append(functions, fn)
		}
	}
	a := analysisState{
		pass:          pass,
		returns:       make(map[*ssa.Function][]flow),
		imports:       make(map[*types.Func][]flow),
		writers:       make(map[*types.Func]*refusalWriterFact),
		writerImports: make(map[*types.Func]*refusalWriterFact),
	}
	a.summaries(functions)
	if !dispatch {
		return nil, nil
	}
	a.calls = make(map[token.Pos]*ssa.Call)
	a.stores = make(map[token.Pos]*ssa.Store)
	for _, fn := range functions {
		for _, block := range fn.Blocks {
			for _, inst := range block.Instrs {
				switch inst := inst.(type) {
				case *ssa.Call:
					a.calls[inst.Pos()] = inst
				case *ssa.Store:
					if _, field := inst.Addr.(*ssa.FieldAddr); field {
						a.stores[inst.Pos()] = inst
					}
				}
			}
		}
	}
	sites := a.refusalSites()
	for a.deriveWriters(functions, sites) {
		sites = a.refusalSites()
	}
	a.exportWriters()
	used := make(map[ownErrorSite]bool)
	if len(sites) != 0 {
		a.judge(built, functions, sites, used)
	}
	reportStale(pass, used)
	return nil, nil
}

func (a *analysisState) judge(built *ssa.Package, functions []*ssa.Function, sites map[token.Pos]site, used map[ownErrorSite]bool) {
	if init := built.Func("init"); init != nil {
		functions = append(functions, init)
	}
	a.closures = make(map[*ssa.Function]*ssa.MakeClosure)
	for _, fn := range functions {
		for _, block := range fn.Blocks {
			for _, inst := range block.Instrs {
				if closure, ok := inst.(*ssa.MakeClosure); ok {
					a.closures[closure.Fn.(*ssa.Function)] = closure
				}
			}
		}
	}
	for _, fn := range functions {
		for _, block := range fn.Blocks {
			for _, inst := range block.Instrs {
				s, args, ok := siteOf(inst, sites)
				if !ok || s.sink.message < 0 {
					continue
				}
				if a.sinkFlow(fn, args, s, true).Source {
					if entry, ok := allowed(a.pass, s, args, block); ok {
						used[entry] = true
					} else {
						reportAtSink(a.pass, s)
					}
				}
				delete(sites, inst.Pos())
			}
		}
	}
}

func buildSSA(pass *analysis.Pass) (*ssa.Package, []*ssa.Function) {
	prog := ssa.NewProgram(pass.Fset, 0)
	for _, p := range pass.Pkg.Imports() {
		prog.CreatePackage(p, nil, nil, true)
	}
	built := prog.CreatePackage(pass.Pkg, pass.Files, pass.TypesInfo, false)
	built.Build()
	var functions []*ssa.Function
	var add func(fn *ssa.Function)
	add = func(fn *ssa.Function) {
		functions = append(functions, fn)
		for _, anon := range fn.AnonFuncs {
			add(anon)
		}
	}
	for _, file := range pass.Files {
		for _, decl := range file.Decls {
			decl, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			if obj, ok := pass.TypesInfo.Defs[decl.Name].(*types.Func); ok {
				if fn := prog.FuncValue(obj); fn != nil {
					add(fn)
				}
			}
		}
	}
	return built, functions
}

func (a *analysisState) sinkFlow(fn *ssa.Function, args []ssa.Value, s site, concrete bool) flow {
	q := trace{analysis: a, fn: fn, seen: make(map[visit]bool), concrete: concrete}
	i := s.sink.message
	if i >= len(args) {
		return flow{}
	}
	var found flow
	switch s.sink.kind {
	case logSink:
		for _, arg := range args {
			found = found.or(q.arg(arg))
		}
	case formatSink:
		found = q.value(args[i])
		if !typeOnlyFormat(args[i]) && i+1 < len(args) {
			found = found.or(q.arg(args[i+1]))
		}
	case builderSink:
		found = q.builder(args[i])
	case wrapperSink:
		found = q.apply(s.sink.writer.Message, args, nil)
	default:
		found = q.value(args[i])
	}
	return found
}

func (q *trace) builder(value ssa.Value) (found flow) {
	switch value := value.(type) {
	case *ssa.Function:
		return q.apply(q.analysis.summary(value, 0), nil, value)
	case *ssa.MakeClosure:
		return q.apply(q.analysis.summary(value.Fn.(*ssa.Function), 0), nil, value)
	case *ssa.Phi:
		key := visit{value, false}
		if !q.seen[key] {
			q.seen[key] = true
			for _, edge := range value.Edges {
				found = found.or(q.builder(edge))
			}
		}
	}
	return found
}

func reportAtSink(pass *analysis.Pass, s site) {
	switch s.sink.kind {
	case logSink:
		report.Reportf(pass, s.at, "error text in a refusal log: log structured fields instead")
	case builderSink:
		report.Reportf(pass, s.at, "error text in a refusal body: use a fixed message")
	default:
		report.Reportf(pass, s.at, "error text in a refusal message: use a fixed message")
	}
}
