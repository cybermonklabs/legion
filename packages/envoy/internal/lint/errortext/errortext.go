// Package errortext keeps error text out of Dispatch refusals and their logs.
// Only a listed Dispatch-authored refusal may carry the text of an error.
package errortext

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/passes/buildssa"
	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/types/typeutil"

	"github.com/sjawhar/envoy/internal/lint/errorbody"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// Analyzer finds error text in refusal bodies and their log calls.
var Analyzer = &analysis.Analyzer{
	Name:      "errortext",
	Doc:       "reports raw error text written in a Dispatch refusal or its log",
	Requires:  []*analysis.Analyzer{buildssa.Analyzer},
	FactTypes: []analysis.Fact{new(errorTextFact)},
	Run:       run,
}

const (
	dispatchPrefix = report.ModulePath + "/internal/dispatch/"
	apiPackage     = dispatchPrefix + "api"
	writerPackage  = dispatchPrefix + "apirefusal"
)

type sink struct {
	message int // first message argument; -1 where the call writes but carries no raw message
	code    int // code argument; -1 where the writer takes no code argument
	kind    sinkKind
}

type sinkKind uint8

const (
	messageSink sinkKind = iota
	formatSink
	builderSink
	legacyBodySink
	logSink
)

func refusalSink(pass *analysis.Pass, call *ast.CallExpr, callee *types.Func) (sink, bool) {
	if callee == nil || callee.Pkg() == nil {
		return sink{}, false
	}
	last := len(call.Args) - 1
	switch callee.Pkg().Path() {
	case writerPackage:
		switch callee.Name() {
		case "Write", "WriteAt":
			return sink{last, 3, messageSink}, true
		case "Render":
			return sink{last, 1, messageSink}, true
		case "WriteBody":
			return sink{last, 3, builderSink}, true
		case "Relay":
			return sink{-1, -1, messageSink}, true
		}
	case apiPackage:
		switch callee.Name() {
		case "writeError", "writeErrorAt", "writeVersionedError":
			return sink{last, 2, messageSink}, true
		case "errorf":
			return sink{1, 0, formatSink}, true
		case "testHookFailure":
			return sink{last, 1, messageSink}, true
		case "writeHandlerError", "writeAuthenticationError":
			return sink{-1, -1, messageSink}, true
		case "WriteJSON":
			// Before migration, a few rich refusals still use WriteJSON.
			if len(call.Args) == 3 && legacyRefusal(pass, call.Args[1], call.Args[2]) {
				return sink{2, -1, legacyBodySink}, true
			}
		}
	case dispatchPrefix + "identity":
		if callee.Name() == "WriteError" {
			// The original API maps an error to fixed text. A writer taking
			// an explicit message instead is checked like the other writers.
			if last > 0 && isString(pass.TypesInfo.TypeOf(call.Args[last])) {
				return sink{last, last - 1, messageSink}, true
			}
			return sink{-1, -1, messageSink}, true
		}
	case dispatchPrefix + "routes":
		switch callee.Name() {
		case "writeCodeError":
			return sink{2, 3, messageSink}, true
		case "writeAPIRefusal":
			return sink{last, 2, messageSink}, true
		}
	}
	return sink{}, false
}

func legacyRefusal(pass *analysis.Pass, status, body ast.Expr) bool {
	if errorbody.HasRefusalFields(pass.TypesInfo.TypeOf(body)) {
		return true
	}
	if lit, ok := ast.Unparen(body).(*ast.CompositeLit); ok && errorbody.IsRefusalMap(pass, lit) {
		return true
	}
	if v := pass.TypesInfo.Types[status].Value; v != nil && v.Kind() == constant.Int {
		n, ok := constant.Int64Val(v)
		return ok && n >= 400 && n < 600
	}
	return false
}

type site struct {
	call   *ast.CallExpr
	owner  string
	file   string
	sink   sink
	groups []ast.Node // the lexical blocks in this function, outermost first
}

func refusalSites(pass *analysis.Pass) map[token.Pos]site {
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
			kind, refusal := refusalSink(pass, call, callee)
			if !refusal {
				if callee.Pkg().Path() != "log/slog" || !isLogCall(callee.Name()) {
					return true
				}
				kind = sink{0, -1, logSink}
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
	built := pass.ResultOf[buildssa.Analyzer].(*buildssa.SSA)
	var functions []*ssa.Function
	for _, fn := range built.SrcFuncs {
		if file := pass.Fset.File(fn.Pos()); file != nil && !strings.HasSuffix(file.Name(), "_test.go") {
			functions = append(functions, fn)
		}
	}
	a := analysisState{pass: pass, returns: make(map[*ssa.Function][]flow), imports: make(map[*types.Func][]flow)}
	a.summaries(functions)
	// Helpers elsewhere in the module can provide facts, but cannot report
	// diagnostics. Only Dispatch writes the refusals checked here.
	if !dispatch {
		return nil, nil
	}
	sites := refusalSites(pass)
	if len(sites) == 0 {
		return nil, nil
	}
	if init := built.Pkg.Func("init"); init != nil {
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
				if a.sinkText(fn, call.Common(), s) && !allowed(pass, s) {
					reportAtSink(pass, s)
				}
				delete(sites, call.Pos())
			}
		}
	}
	return nil, nil
}

func (a *analysisState) sinkText(fn *ssa.Function, call *ssa.CallCommon, s site) bool {
	q := trace{analysis: a, fn: fn, seen: make(map[visit]bool), concrete: true}
	args := call.Args
	if !call.IsInvoke() && call.Signature().Recv() != nil {
		args = args[1:]
	}
	i := s.sink.message
	if i >= len(args) {
		return false
	}
	switch s.sink.kind {
	case logSink:
		for _, arg := range args {
			if q.arg(arg).Source {
				return true
			}
		}
		return false
	case formatSink:
		return q.value(args[i]).Source || !typeOnlyFormat(args[i]) && i+1 < len(args) && q.arg(args[i+1]).Source
	case builderSink:
		return q.builder(args[i]).Source
	default:
		return q.value(args[i]).Source
	}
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
	case builderSink, legacyBodySink:
		report.Reportf(pass, s.call.Pos(), "error text in a refusal body: use a fixed message")
	default:
		report.Reportf(pass, s.call.Pos(), "error text in a refusal message: use a fixed message")
	}
}
