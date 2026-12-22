package capabilitycensus

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// The error writers' mappings as the census reads them (readMappings): each branch that tests an
// error with errors.As or errors.Is, directly or through a helper, maps what it tests to the codes
// it writes, read in the branch and in the helpers it calls, to two helpers deep.

// readMappings reads which error types and package-level errors writeHandlerError and the
// forwarding writers map to a 4xx code: each branch of theirs, and of the helpers of package api
// they call, that tests an error with errors.As or errors.Is, directly or through a helper
// (refusalWords[T], widerThanParentWords, docs.IsTooLarge), maps what it tests to the codes it
// writes, read in the branch and in the helpers it calls (editPreconditionBody,
// preconditionBody). It keeps each such mapping of an error declared outside the module, and each
// branch that maps by a test it cannot read, for the census table to name (mappingFaults).
func (r *reader) readMappings() {
	mappers := map[*node]bool{}
	for _, name := range r.errorWriters {
		for _, writer := range r.named[name] {
			if !writer.api {
				continue
			}
			mappers[writer] = true
			for _, c := range writer.calls {
				if helper := r.helper(c.expr); helper != nil && helper.api {
					mappers[helper] = true
				}
			}
		}
	}
	for mapper := range mappers {
		ast.Inspect(mapper.body, func(visited ast.Node) bool {
			switch x := visited.(type) {
			case *ast.IfStmt:
				tests := r.errorTests(x.Init, 0, nil)
				r.mapBranch(mapper, x.Pos(), append(tests, r.errorTests(x.Cond, 0, nil)...), x.Body)
			case *ast.SwitchStmt:
				for _, clause := range x.Body.List {
					var tests []tested
					for _, expression := range clause.(*ast.CaseClause).List {
						if x.Tag != nil {
							tests = append(tests, r.caseTests(x.Tag, expression)...)
							continue
						}
						tests = append(tests, r.errorTests(expression, 0, nil)...)
					}
					r.mapBranch(mapper, clause.Pos(), tests, &ast.BlockStmt{List: clause.(*ast.CaseClause).Body})
				}
			case *ast.TypeSwitchStmt:
				onError := r.switchesOnError(x)
				for _, clause := range x.Body.List {
					var tests []tested
					for _, expression := range clause.(*ast.CaseClause).List {
						name := r.typeName(expression)
						switch {
						case name != nil && !(onError && types.IsInterface(name.Type())):
							tests = append(tests, tested{name: objectKey(name), isType: true})
						case onError && !r.pass.TypesInfo.Types[expression].IsNil():
							tests = append(tests, tested{unread: "a type switch case " + types.ExprString(expression)})
						}
					}
					r.mapBranch(mapper, clause.Pos(), tests, &ast.BlockStmt{List: clause.(*ast.CaseClause).Body})
				}
			}
			return true
		})
	}
}

// tested is a type or a package-level variable an error is tested for, by "<path>.<name>"; or,
// where unread is set, a test the census cannot read, as the source writes it.
type tested struct {
	name   string
	isType bool
	unread string
}

// mapBranch maps each error tests names to the refusal codes body, a branch of in's at at,
// writes; the codes it maps pgx.ErrNoRows to are notFound. A mapping of an error declared outside
// the module, and a branch with a test the census cannot read, are kept for mappingFaults.
func (r *reader) mapBranch(in *node, at token.Pos, tests []tested, body ast.Node) {
	if len(tests) == 0 {
		return
	}
	var codes []code
	for _, each := range r.branchCodes(in, body, 0, map[*node]bool{}) {
		if each.refuses() && !slices.Contains(codes, each) {
			codes = append(codes, each)
		}
	}
	if len(codes) == 0 {
		return
	}
	var unread []string
	for _, test := range tests {
		switch {
		case test.unread != "":
			unread = append(unread, test.unread)
			continue
		case test.isType:
			r.mappedTypes[test.name] = unionCodes(r.mappedTypes[test.name], codes)
		case test.name == notFoundName:
			r.notFound = unionCodes(r.notFound, codes)
		default:
			r.mappedVars[test.name] = unionCodes(r.mappedVars[test.name], codes)
		}
		if !report.InModule(packageOf(test.name)) {
			r.mappingReads = append(r.mappingReads, mappingRead{in: in, at: at, err: test.name, codes: codes})
		}
	}
	if len(unread) > 0 {
		r.mappingUnread = append(r.mappingUnread, mappingUnread{in: in, at: at, tests: slices.Compact(slices.Sorted(slices.Values(unread))), codes: codes})
	}
}

// errorTests is what root tests an error for: the type errors.As reads into or a type assertion
// asserts, the package-level error errors.Is or == compares with, and, for any other call, its
// type arguments, its package-level error arguments and the tests of the helper it calls, to two
// helpers deep. Each test of an error it cannot read is an unread test: errors.Is against any
// other value, errors.As into an interface or any other target, == or != between an error and any
// other value than nil, an assertion of an error to an interface; and a call given an error of a
// helper past that depth, of a method of an interface, through a func value, or of a function
// outside the module that answers a bool. In a helper's body, whose parameters are params, an
// errors.Is against a parameter, and an errors.As or an assertion into a type parameter, are read
// at each call of the helper, by the argument it passes there (targetParams) and by its type
// arguments.
func (r *reader) errorTests(root ast.Node, depth int, params []*types.Var) []tested {
	if root == nil {
		return nil
	}
	info := r.pass.TypesInfo
	var tests []tested
	unread := func(expression ast.Expr, why string) {
		tests = append(tests, tested{unread: types.ExprString(expression) + why})
	}
	ast.Inspect(root, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.BinaryExpr:
			if x.Op != token.EQL && x.Op != token.NEQ {
				return true
			}
			named := false
			for _, operand := range []ast.Expr{x.X, x.Y} {
				if variable := r.objectVar(operand); packageLevel(variable) && isErrorType(variable.Type()) {
					tests = append(tests, tested{name: objectKey(variable)})
					named = true
				}
			}
			if !named && r.comparesError(x) {
				unread(x, "")
			}
			return true
		case *ast.TypeAssertExpr:
			if x.Type == nil || !r.errorValue(x.X) || typeParameter(info.TypeOf(x.Type)) {
				return true
			}
			if name := r.typeName(x.Type); name != nil && !types.IsInterface(name.Type()) {
				if key := objectKey(name); key != apiErrorName {
					tests = append(tests, tested{name: key, isType: true})
				}
			} else {
				unread(x, ", an assertion to an interface")
			}
			return true
		}
		c, ok := visited.(*ast.CallExpr)
		if !ok {
			return true
		}
		fn := r.calledFunc(c)
		switch {
		case fn != nil && fn.Pkg().Path() == "errors" && fn.Name() == "As" && len(c.Args) == 2:
			var variable *types.Var
			if target, ok := ast.Unparen(c.Args[1]).(*ast.UnaryExpr); ok && target.Op == token.AND {
				variable = r.objectVar(target.X)
			}
			key := ""
			if variable != nil && !types.IsInterface(variable.Type()) {
				key = namedKey(variable.Type())
			}
			switch {
			case variable != nil && typeParameter(variable.Type()):
			case key == "":
				unread(c, ", errors.As into an interface or a target the census cannot name")
			case key != apiErrorName:
				tests = append(tests, tested{name: key, isType: true})
			}
		case fn != nil && fn.Pkg().Path() == "errors" && fn.Name() == "Is" && len(c.Args) == 2:
			variable := r.objectVar(c.Args[1])
			switch {
			case packageLevel(variable):
				tests = append(tests, tested{name: objectKey(variable)})
			case variable != nil && slices.Contains(params, variable), info.Types[c.Args[1]].IsNil():
			default:
				unread(c, ", errors.Is against no package-level error")
			}
		default:
			var arguments []ast.Expr
			switch generic := ast.Unparen(c.Fun).(type) {
			case *ast.IndexExpr:
				arguments = []ast.Expr{generic.Index}
			case *ast.IndexListExpr:
				arguments = generic.Indices
			}
			for _, argument := range arguments {
				if name := r.typeName(argument); name != nil {
					tests = append(tests, tested{name: objectKey(name), isType: true})
				}
			}
			for _, argument := range c.Args {
				if variable := r.objectVar(argument); packageLevel(variable) && isErrorType(variable.Type()) && objectKey(variable) != notFoundName {
					tests = append(tests, tested{name: objectKey(variable)})
				}
			}
			given := slices.ContainsFunc(c.Args, r.errorValue)
			switch {
			case fn == nil:
				if given && r.callsValue(c) {
					unread(c, ", a call through a func value")
				}
			case program.Rendering(fn):
			case fn.Signature().Recv() != nil && types.IsInterface(fn.Signature().Recv().Type()):
				if given {
					unread(c, ", a method of an interface")
				}
			case !report.InModule(fn.Pkg().Path()):
				if given && answersBool(fn) {
					unread(c, ", a function outside the module")
				}
			case depth < 2:
				if helper := r.helper(c); helper != nil {
					tests = append(tests, r.helperTests(helper, depth+1)...)
					for _, index := range r.targetParams(helper) {
						if index >= len(c.Args) {
							continue
						}
						variable := r.objectVar(c.Args[index])
						if !packageLevel(variable) && !info.Types[c.Args[index]].IsNil() {
							unread(c.Args[index], ", the error "+helper.name+" tests with errors.Is")
						}
					}
				}
			case given:
				unread(c, ", a helper past the census's depth of two calls")
			}
		}
		return true
	})
	return tests
}

// helperTests is errorTests of helper's whole body: package api's from its syntax, any other's
// from the summaries of it and of the literals it declares, where a call given an error that
// resolves to no one function of the module, or one past the census's depth, is an unread test.
func (r *reader) helperTests(helper *node, depth int) []tested {
	if helper.api {
		return r.errorTests(helper.body, depth, helper.params)
	}
	var tests []tested
	for _, held := range r.bodyOf(helper) {
		for _, site := range held.Function.Census {
			name := held.Package.Strings[site.Name]
			switch {
			case site.Kind == program.TestsType && name != apiErrorName:
				tests = append(tests, tested{name: name, isType: true})
			case site.Kind == program.TestsVar && name != notFoundName:
				tests = append(tests, tested{name: name})
			}
		}
		for _, site := range held.Calls {
			callee := r.summaryHelper(site)
			switch {
			case len(site.Call.Errors) == 0:
				if callee != nil && depth < 2 {
					tests = append(tests, r.helperTests(callee, depth+1)...)
				}
			case callee == nil && (site.Call.Var > 0 || len(site.Named) > 1):
				tests = append(tests, tested{unread: "a call of " + calledText(site) + " in " + helper.name + ", which runs no one function of the module"})
			case callee != nil && depth < 2:
				tests = append(tests, r.helperTests(callee, depth+1)...)
			case callee != nil:
				tests = append(tests, tested{unread: "a call of " + callee.name + " in " + helper.name + ", a helper past the census's depth of two calls"})
			}
		}
	}
	return tests
}

// bodyOf is the summary of n, a function of another package, and of each literal it declares: what
// its whole body holds.
func (r *reader) bodyOf(n *node) []*program.Func {
	if n.fn == nil {
		return nil
	}
	return append([]*program.Func{n.fn}, r.declares[n.fn]...)
}

// helper is the body a call runs as a helper: the function or concrete method it names, and none
// for an interface method or a method that renders a value, whose implementations map nothing of
// the writer's.
func (r *reader) helper(c *ast.CallExpr) *node {
	fn := r.calledFunc(c)
	if fn == nil || program.Rendering(fn) {
		return nil
	}
	if receiver := fn.Signature().Recv(); receiver != nil && types.IsInterface(receiver.Type()) {
		return nil
	}
	return r.nodeOf(fn)
}

// summaryHelper is helper for a call of another package's function, read from its summary.
func (r *reader) summaryHelper(site *program.CallSite) *node {
	if site.Call.Names.Func == 0 || site.Call.Var > 0 || len(site.Named) != 1 {
		return nil
	}
	callee := r.nodes[site.Named[0]]
	if callee == nil || callee.renders {
		return nil
	}
	return callee
}

// branchCodes is every code body, a branch of in's, names, and the helpers it calls name, but a
// function that writes a status or a code it is given (forwards), whose refusal is the code its
// argument names, read as sink.go reads it, and the error writers, which write every code.
func (r *reader) branchCodes(in *node, body ast.Node, depth int, seen map[*node]bool) []code {
	var codes []code
	ast.Inspect(body, func(visited ast.Node) bool {
		switch x := visited.(type) {
		case *ast.Ident:
			if variable, ok := r.pass.TypesInfo.Uses[x].(*types.Var); ok {
				if each, ok := r.codeOf(variable); ok {
					codes = append(codes, each)
				}
			}
		case *ast.CallExpr:
			helper := r.helper(x)
			if helper != nil && len(r.forwards[helper]) > 0 {
				for _, f := range r.forwards[helper] {
					written, passed := r.passedArgs(in, x.Args, f)
					codes = append(codes, written...)
					if len(passed) > 0 {
						codes = append(codes, unreadable)
					}
				}
				return true
			}
			if depth >= 2 || slices.Contains(r.errorWriters, r.calledName(x)) {
				return true
			}
			if helper != nil && !seen[helper] {
				seen[helper] = true
				codes = append(codes, r.helperCodes(helper, depth+1, seen)...)
			}
		}
		return true
	})
	return codes
}

// helperCodes is branchCodes of helper's whole body: package api's from its syntax, any other's
// from the codes its summaries name.
func (r *reader) helperCodes(helper *node, depth int, seen map[*node]bool) []code {
	if helper.api {
		return r.branchCodes(helper, helper.body, depth, seen)
	}
	var codes []code
	for _, held := range r.bodyOf(helper) {
		for _, site := range held.Function.Census {
			if site.Kind != program.NamesCode {
				continue
			}
			if each, ok := r.codes[held.Package.Strings[site.Name]]; ok {
				codes = append(codes, each)
			}
		}
		if depth >= 2 {
			continue
		}
		for _, site := range held.Calls {
			if callee := r.summaryHelper(site); callee != nil && !seen[callee] && !slices.Contains(r.errorWriters, callee.name) {
				seen[callee] = true
				codes = append(codes, r.helperCodes(callee, depth+1, seen)...)
			}
		}
	}
	return codes
}
