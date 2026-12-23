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

// A sink is a call that writes a refusal, or logs beside one. message and code count the call's
// arguments, not including a method's receiver.
type sink struct {
	message int // first message argument; -1 where the call writes but carries no raw message
	code    int // code argument; -1 where the writer takes no code argument
	kind    sinkKind
	fixed   string             // name of the code a wrapperSink writes where code is -1
	writer  *refusalWriterFact // the wrapper a wrapperSink calls
	// returns holds the results of a call that builds a refusal rather than writes it: bit i is
	// result i. 0 where the call writes the refusal itself.
	returns uint64
}

type sinkKind uint8

const (
	messageSink sinkKind = iota
	formatSink
	builderSink
	wrapperSink // a function that passes its parameters on to a refusal writer (refusalWriterFact)
	logSink
)

// directSink is the sink of a call to callee where the shared writers and the Dispatch helpers
// that answer for them are named. last is the index of the call's last argument.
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
			// Its result is the refusal a handler returns, which writeHandlerError writes.
			return sink{message: 1, code: 0, kind: formatSink, returns: 1 << 0}, true
		case "testHookFailure":
			return sink{message: last, code: 0, kind: messageSink}, true
		case "writeHandlerError", "writeAuthenticationError":
			return sink{message: -1, code: -1, kind: messageSink}, true
		}
	case report.DispatchPrefix + "identity":
		if callee.Name() == "WriteError" {
			// It maps an error to fixed text.
			return sink{message: -1, code: -1, kind: messageSink}, true
		}
	}
	return sink{}, false
}

// refusalSink is the sink of a call to callee: one of the shared writers, or a function that
// writes a refusal from its parameters.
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

// A site is a refusal written or built, or a log beside one: a call of a sink, an apiError
// literal (literalSite), or a store into an apiError's message after its literal (assignedSite).
type site struct {
	at   token.Pos     // where it is reported: its call, its literal, or the field it stores into
	call *ast.CallExpr // nil for an apiError literal or a store into one's message
	// code is the expression that names the refusal's code: the call's argument the sink names,
	// or the code field of the literal, or of the literal that defines the apiError a store's
	// message goes into; nil where there is none.
	code   ast.Expr
	owner  string
	file   string
	sink   sink
	groups []ast.Node // the lexical blocks in this function, outermost first
}

// apiErrorType is api's apiError, the refusal a handler returns, which writeHandlerError writes
// with the message and the code its fields hold.
const (
	apiErrorType    = "apiError"
	apiErrorMessage = "message"
	apiErrorCode    = "code"
)

// literalSink is the sink of an apiError literal, and of a store into an apiError's message: it
// builds the refusal, as errorf does, and siteOf counts the message it stores as its argument 0
// and the code as its argument 1.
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
					s.groups = s.groups[:0] // a closure has its own log and refusal sites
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

// literalSite is the site of lit where it is an apiError literal that sets the message, keyed by
// the position of its message field, where SSA stores the message (siteOf). ok is false for any
// other literal, and for one whose refusal goes nowhere (dropped).
func (a *analysisState) literalSite(lit *ast.CompositeLit) (key token.Pos, s site, ok bool) {
	key, code, ok := a.apiErrorFields(lit)
	if !ok || !key.IsValid() {
		return token.NoPos, site{}, false
	}
	if store, ok := a.stores[key]; ok && dropped(store, literalSink) {
		return token.NoPos, site{}, false
	}
	return key, site{at: lit.Pos(), sink: literalSink, code: code}, true
}

// apiErrorFields reads lit where it is an apiError literal: the position of its message field,
// token.NoPos where it sets none, and the expression of its code field, nil where it sets none.
// ok is false for any other literal.
func (a *analysisState) apiErrorFields(lit *ast.CompositeLit) (message token.Pos, code ast.Expr, ok bool) {
	named, _ := types.Unalias(a.pass.TypesInfo.TypeOf(lit)).(*types.Named)
	if named == nil || named.Obj().Pkg() == nil || named.Obj().Pkg().Path() != report.APIPackage || named.Obj().Name() != apiErrorType {
		return token.NoPos, nil, false
	}
	fields, _ := named.Underlying().(*types.Struct)
	if fields == nil {
		return token.NoPos, nil, false
	}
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
			message = pos
		case apiErrorCode:
			code = value
		}
	}
	return message, code, true
}

// assignedSite is the site of sel where it is the message field of an apiError that an
// assignment stores into, keyed by the position of the field's name, where SSA stores the message
// (siteOf). Its code is that of the literal that defines the apiError's variable
// (definingLiteral), nil where none does. ok is false for any other selector. Unlike a literal, a
// store is judged whatever becomes of its apiError, which another function may have built.
func (a *analysisState) assignedSite(sel *ast.SelectorExpr, stack []ast.Node) (key token.Pos, s site, ok bool) {
	if len(stack) == 0 || !a.messageField(sel) {
		return token.NoPos, site{}, false
	}
	assign, _ := stack[len(stack)-1].(*ast.AssignStmt)
	if assign == nil || !slices.Contains(assign.Lhs, ast.Expr(sel)) {
		return token.NoPos, site{}, false
	}
	s = site{at: sel.Pos(), sink: literalSink}
	if lit := a.definingLiteral(sel.X, stack); lit != nil {
		_, s.code, _ = a.apiErrorFields(lit)
	}
	return sel.Sel.Pos(), s, true
}

// messageField reports whether sel selects the message field of api's apiError, through whatever
// struct embeds it.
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

// definingLiteral is the composite literal that defines the variable base names, with := or var,
// where base is an identifier of a variable of the function in stack that nothing else assigns and
// whose address is never taken; nil otherwise.
func (a *analysisState) definingLiteral(base ast.Expr, stack []ast.Node) *ast.CompositeLit {
	id, _ := ast.Unparen(base).(*ast.Ident)
	if id == nil {
		return nil
	}
	v, _ := a.pass.TypesInfo.Uses[id].(*types.Var)
	var scope ast.Node
	for _, node := range stack {
		if f, ok := node.(*ast.FuncDecl); ok {
			scope = f
			break
		}
	}
	if v == nil || scope == nil {
		return nil
	}
	var lit *ast.CompositeLit
	defined, other := 0, false
	define := func(value ast.Expr) {
		defined++
		value = ast.Unparen(value)
		if pointer, ok := value.(*ast.UnaryExpr); ok && pointer.Op == token.AND {
			value = ast.Unparen(pointer.X)
		}
		lit, _ = value.(*ast.CompositeLit)
	}
	names := func(e ast.Expr) bool {
		name, ok := ast.Unparen(e).(*ast.Ident)
		return ok && a.pass.TypesInfo.ObjectOf(name) == v
	}
	ast.Inspect(scope, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.ValueSpec:
			for i, name := range node.Names {
				switch {
				case a.pass.TypesInfo.Defs[name] != v:
				case len(node.Values) == len(node.Names):
					define(node.Values[i])
				default:
					other = true
				}
			}
		case *ast.AssignStmt:
			for i, lhs := range node.Lhs {
				switch {
				case !names(lhs):
				case node.Tok == token.DEFINE && len(node.Lhs) == len(node.Rhs) && a.pass.TypesInfo.Defs[lhs.(*ast.Ident)] == v:
					define(node.Rhs[i])
				default:
					other = true
				}
			}
		case *ast.UnaryExpr:
			other = other || node.Op == token.AND && names(node.X)
		case *ast.RangeStmt:
			other = other || node.Key != nil && names(node.Key) || node.Value != nil && names(node.Value)
		}
		return true
	})
	if defined != 1 || other {
		return nil
	}
	return lit
}

// siteOf is the site inst makes, if any, and the values its sink counts: a call's arguments, less
// a method's receiver, or the message an apiError literal or a later store writes and the code
// stored into the same apiError (literalSink).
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

// storedField is the value stored into the field named name of the struct base points to, and nil
// where none is.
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

// fieldName is the name of the field field addresses.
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
	// Helpers elsewhere in the module can provide facts, but cannot report
	// diagnostics. Only Dispatch writes the refusals checked here.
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
		// A function that passes its parameters to a wrapper is a wrapper too, and the
		// calls to a wrapper found so far are sites of their own.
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

// judge reports each site whose refusal or log carries error text that no entry of the allow list
// allows, and records in used each entry that allows one.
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

// buildSSA builds the SSA of the package the way buildssa.Analyzer does, and answers it with the
// package's source functions, anonymous ones included, in source order.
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

// sinkFlow is the error text that the site s, whose sink counts args, writes into its refusal or
// log: a source in the function itself, and the parameters of fn from which the text comes.
// concrete reads the closure bindings fn was made with, so it finds the text of a closure's
// captured variable.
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
