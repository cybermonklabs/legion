package main

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	testingSource = `package testing

type T struct{}

func (*T) Run(name string, f func(t *T)) bool { return false }

type B struct{}

func (*B) Run(name string, f func(b *B)) bool { return false }

type F struct{}

type M struct{}

type TB interface{}
`
	givenName = "__legionTesting"
)

type testingStub struct {
	pkg     *types.Package
	t, f    types.Type
	run     types.Object
	subtest types.Type
}

func newTestingStub() (*testingStub, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "testing.go", testingSource, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	pkg, err := new(types.Config).Check("testing", fset, []*ast.File{file}, nil)
	if err != nil {
		return nil, err
	}
	stub := &testingStub{pkg: pkg}
	stub.t = types.NewPointer(pkg.Scope().Lookup("T").Type())
	stub.f = types.NewPointer(pkg.Scope().Lookup("F").Type())
	stub.run, _, _ = types.LookupFieldOrMethod(stub.t, false, pkg, "Run")
	stub.subtest = stub.run.Type().(*types.Signature).Params().At(1).Type()
	return stub, nil
}

func (stub *testingStub) Import(path string) (*types.Package, error) {
	if path == "testing" {
		return stub.pkg, nil
	}
	return nil, errors.New("the rewriter loads no package but testing")
}

func (stub *testingStub) check(fset *token.FileSet, p *pkg) *types.Info {
	info := &types.Info{
		Types:      map[ast.Expr]types.TypeAndValue{},
		Defs:       map[*ast.Ident]types.Object{},
		Uses:       map[*ast.Ident]types.Object{},
		Selections: map[*ast.SelectorExpr]*types.Selection{},
	}
	files := make([]*ast.File, 0, len(p.sources))
	for _, s := range p.sources {
		files = append(files, s.file)
	}
	config := types.Config{Importer: stub, FakeImportC: true, Error: func(error) {}}
	_, _ = config.Check(p.path, fset, files, info)
	return info
}

func (stub *testingStub) start(s *source, fn *ast.FuncDecl, variable string) (call string, named []splice) {
	var takes types.Type
	switch {
	case !strings.HasSuffix(s.base, "_test.go"):
		return "", nil
	case runsAs(fn.Name.Name, "Test"):
		takes = stub.t
	case runsAs(fn.Name.Name, "Fuzz"):
		takes = stub.f
	default:
		return "", nil
	}
	obj, ok := s.pkg.info.Defs[fn.Name].(*types.Func)
	if !ok {
		return "", nil
	}
	sig := obj.Signature()
	if sig.Recv() != nil || sig.TypeParams().Len() > 0 || sig.Results().Len() > 0 || sig.Params().Len() != 1 || !types.Identical(sig.Params().At(0).Type(), takes) {
		return "", nil
	}
	param := fn.Type.Params.List[0]
	name := givenName
	switch {
	case len(param.Names) == 0:
		named = append(named, s.insert(param.Type.Pos(), givenName+" "))
	case param.Names[0].Name == "_":
		named = append(named, s.replace(param.Names[0].Pos(), param.Names[0].End(), givenName))
	default:
		name = param.Names[0].Name
	}
	return testName + ".Start(" + variable + ", " + name + "); ", named
}

func isExample(s *source, fn *ast.FuncDecl) bool {
	return strings.HasSuffix(s.base, "_test.go") && fn.Recv == nil && runsAs(fn.Name.Name, "Example") &&
		fn.Type.Params.NumFields() == 0 && fn.Type.Results.NumFields() == 0
}

func runsAs(name, prefix string) bool {
	rest, ok := strings.CutPrefix(name, prefix)
	if !ok {
		return false
	}
	first, _ := utf8.DecodeRuneInString(rest)
	return rest == "" || !unicode.IsLower(first)
}

func (stub *testingStub) subtests(s *source, variable string, report *Report) []splice {
	var splices []splice
	calls := map[*ast.SelectorExpr]*ast.CallExpr{}
	ast.Inspect(s.file, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CallExpr:
			if sel, ok := n.Fun.(*ast.SelectorExpr); ok {
				calls[sel] = n
			}
		case *ast.SelectorExpr:
			if n.Sel.Name != "Run" {
				return true
			}
			call := calls[n]
			reason, isSubtest := stub.leaves(s, n, call)
			switch {
			case !isSubtest:
			case reason != "":
				text := string(s.src[s.tf.Offset(n.Pos()):s.tf.Offset(n.End())])
				report.Unintercepted = append(report.Unintercepted, RunReport{File: s.base, Line: s.line(n.Pos()), Call: text, Reason: reason})
			default:
				between := s.src[s.tf.Offset(n.X.End()):s.tf.Offset(call.Lparen)]
				splices = append(splices,
					s.insert(n.Pos(), testName+".Run("+variable+", "),
					s.replace(n.X.End(), call.Lparen+1, ", "+strings.Repeat("\n", strings.Count(string(between), "\n"))))
			}
		}
		return true
	})
	return splices
}

func (stub *testingStub) leaves(s *source, sel *ast.SelectorExpr, call *ast.CallExpr) (reason string, isSubtest bool) {
	info := s.pkg.info
	selection := info.Selections[sel]
	if selection == nil {
		if id, ok := sel.X.(*ast.Ident); ok {
			if _, isPackage := info.Uses[id].(*types.PkgName); isPackage {
				return "", false
			}
		}
		if call == nil || len(call.Args) != 2 || !mayBe(info.TypeOf(call.Args[0]), types.Typ[types.String]) || !mayBe(info.TypeOf(call.Args[1]), stub.subtest) {
			return "", false
		}
		return "the package's own sources do not show the type of the receiver", true
	}
	switch {
	case selection.Obj() != stub.run:
		return "", false
	case selection.Kind() == types.MethodExpr:
		return "Run is named through its type", true
	case call == nil:
		return "Run is used as a value", true
	case len(call.Args) != 2:
		return "one call gives Run both of its arguments", true
	case !types.Identical(info.TypeOf(sel.X), stub.t):
		return "the receiver is not itself a *testing.T", true
	}
	return "", true
}

func mayBe(t, want types.Type) bool {
	return t == nil || t == types.Typ[types.Invalid] || types.AssignableTo(t, want)
}
