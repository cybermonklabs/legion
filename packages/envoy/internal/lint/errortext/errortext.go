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

	"github.com/sjawhar/envoy/internal/lint/errorbody"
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

const (
	dispatchPrefix = report.ModulePath + "/internal/dispatch/"
	apiPackage     = dispatchPrefix + "api"
	writerPackage  = dispatchPrefix + "apirefusal"
)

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
	case writerPackage:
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
	case apiPackage:
		switch callee.Name() {
		case "writeError", "writeErrorAt":
			return sink{message: last, code: 2, kind: messageSink}, true
		case "writeVersionedError":
			return sink{message: last, code: 3, kind: messageSink}, true
		case "errorf":
			// Its result is the refusal a handler returns, which writeHandlerError writes.
			return sink{message: 1, code: 0, kind: formatSink, returns: 1 << 0}, true
		case "testHookFailure":
			return sink{message: last, code: 0, kind: messageSink}, true
		case "writeHandlerError", "writeAuthenticationError":
			return sink{message: -1, code: -1, kind: messageSink}, true
		}
	case dispatchPrefix + "identity":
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

type site struct {
	call   *ast.CallExpr
	owner  string
	file   string
	sink   sink
	groups []ast.Node // the lexical blocks in this function, outermost first
}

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
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			callee := typeutil.StaticCallee(pass.TypesInfo, call)
			if callee == nil || callee.Pkg() == nil {
				return true
			}
			kind, refusal := a.refusalSink(call, callee)
			if refusal && a.dropped(call, kind) {
				return true
			}
			if !refusal {
				if callee.Pkg().Path() != "log/slog" || !isLogCall(callee.Name()) {
					return true
				}
				kind = sink{message: 0, code: -1, kind: logSink}
			}
			s := site{call: call, file: filename, sink: kind}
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
			if refusal && len(s.groups) != 0 {
				writers[s.groups[len(s.groups)-1]] = true
			}
			sites[call.Lparen] = s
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

func isLogCall(name string) bool {
	switch name {
	case "Debug", "Info", "Warn", "Error", "DebugContext", "InfoContext", "WarnContext", "ErrorContext", "Log", "LogAttrs":
		return true
	}
	return false
}

func run(pass *analysis.Pass) (any, error) {
	path := pass.Pkg.Path()
	dispatch := errorbody.ReadsPackage(path)
	if !dispatch && (!report.InModule(path) || strings.HasPrefix(path, dispatchPrefix) || strings.HasSuffix(path, "test")) {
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
	for _, fn := range functions {
		for _, block := range fn.Blocks {
			for _, inst := range block.Instrs {
				if call, ok := inst.(*ssa.Call); ok {
					a.calls[call.Pos()] = call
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
	if len(sites) == 0 {
		return nil, nil
	}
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
				call, ok := inst.(ssa.CallInstruction)
				if !ok {
					continue
				}
				s, ok := sites[call.Pos()]
				if !ok || s.sink.message < 0 {
					continue
				}
				if a.sinkFlow(fn, call.Common(), s, true).Source && !allowed(pass, s) {
					reportAtSink(pass, s)
				}
				delete(sites, call.Pos())
			}
		}
	}
	return nil, nil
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

// sinkFlow is the error text that call, the call at s, writes into its refusal or log: a source
// in the function itself, and the parameters of fn from which the text comes. concrete reads the
// closure bindings fn was made with, so it finds the text of a closure's captured variable.
func (a *analysisState) sinkFlow(fn *ssa.Function, call *ssa.CallCommon, s site, concrete bool) flow {
	q := trace{analysis: a, fn: fn, seen: make(map[visit]bool), concrete: concrete}
	args := call.Args
	if !call.IsInvoke() && call.Signature().Recv() != nil {
		args = args[1:]
	}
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
		report.Reportf(pass, s.call.Pos(), "error text in a refusal log: log structured fields instead")
	case builderSink:
		report.Reportf(pass, s.call.Pos(), "error text in a refusal body: use a fixed message")
	default:
		report.Reportf(pass, s.call.Pos(), "error text in a refusal message: use a fixed message")
	}
}
