// Package storereads holds the source half of the visibility census of package
// internal/dispatch/refs (TestEveryNodeKindAnswersAVisibilityPredicate,
// internal/dispatch/refs/visibility_census_test.go): every exported read of the store the package
// declares is either a read of the graph for a viewer, which the census calls, or a read that
// takes no acting person, which readsWithoutAViewer names with the reason it binds no visibility
// predicate.
//
// A read of the store is an exported function or method of a non-test file of refs that takes the
// Queryer it reads on, or the *pgx.Batch it queues its statement in. One that takes a model.Actor
// beside it, or a *model.Actor where nil is no person, reads the graph for a viewer: the census
// runs it against Postgres and holds every statement it issues to the predicates of the
// visibility registry (visibility.go), so a viewer read the census never calls has no statement
// checked, and answers every node to everyone unnoticed. A read that takes no acting person can
// bind no predicate, since the predicate binds the acting credential, so it must say why it
// answers no reader. The rule reports:
//
//   - a viewer read that no record("<name>", ...) call of graphReads names;
//   - a read that takes no acting person that readsWithoutAViewer does not name;
//   - an entry of readsWithoutAViewer, in its literal or in a readsWithoutAViewer[<name>] =
//     <reason> assignment of an init of a test file, that names no read that takes no acting
//     person;
//   - a package that declares no viewer read at all, since the census then checks none.
//
// A parameter's type is read as it is written (model.Actor, *model.Actor, Queryer, *pgx.Batch),
// and a method is named by its receiver's type and its own name. The census is a test file's, so
// the rule is judged in the pass of package refs whose files hold its test files, and reads the
// package's non-test files as the source; the package's plain pass reports nothing. The Postgres
// half of the census, which runs each viewer read and reads its statements, stays a test.
package storereads

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// Analyzer reports each exported read of the store in package refs that neither the census's
// viewer reads call nor readsWithoutAViewer names, each entry of readsWithoutAViewer that names no
// read taking no acting person, and a package with no viewer read.
var Analyzer = &analysis.Analyzer{
	Name: "storereads",
	Doc:  "reports, in internal/dispatch/refs, an exported read of the store taking a viewer that no record call of graphReads names, one taking no acting person that readsWithoutAViewer does not name, an entry of readsWithoutAViewer that names no such read, and a package with no read for a viewer",
	Run:  run,
}

const (
	// refsPackage is the package whose source and test files the rule reads.
	refsPackage = "github.com/sjawhar/envoy/internal/dispatch/refs"
	// census is the test files' variable that names each read taking no acting person.
	census = "readsWithoutAViewer"
	// families is the test files' function whose record calls name the viewer reads the census
	// runs, and record the name of the function each of its calls is made through.
	families = "graphReads"
	record   = "record"
)

// read is one exported read of the store the package declares: its name, as the census names it,
// where it is declared, and whether it takes an acting person.
type read struct {
	name   string
	at     token.Pos
	viewer bool
}

// entry is one name readsWithoutAViewer holds, and where it holds it.
type entry struct {
	name string
	at   token.Pos
}

func run(pass *analysis.Pass) (any, error) {
	if pass.Pkg.Path() != refsPackage {
		return nil, nil
	}
	var source, tests []*ast.File
	for _, file := range pass.Files {
		if strings.HasSuffix(pass.Fset.File(file.Pos()).Name(), "_test.go") {
			tests = append(tests, file)
		} else {
			source = append(source, file)
		}
	}
	if len(tests) == 0 {
		return nil, nil
	}
	listed, ok := censusEntries(pass, tests)
	if !ok {
		return nil, nil
	}
	recorded := recordedReads(pass, tests)

	reads := storeReads(source)
	if !slices.ContainsFunc(reads, func(r read) bool { return r.viewer }) {
		report.Absence(pass, token.NoPos, "the package's source holds no read of the graph that takes a viewer, so the census could check none")
	}
	var without []string
	for _, r := range reads {
		if r.viewer {
			if !recorded[r.name] {
				report.Reportf(pass, r.at, "%s reads the graph for a viewer and the census records no call of it (a record call of %s), so no statement it issues is checked", r.name, families)
			}
			continue
		}
		without = append(without, r.name)
		if !slices.ContainsFunc(listed, func(e entry) bool { return e.name == r.name }) {
			report.Reportf(pass, r.at, "%s reads the store and takes no acting person, so it can bind no visibility predicate: give it the acting person and bind the registry's predicate of each kind it answers, or name it in %s with the reason it answers no reader",
				r.name, census)
		}
	}
	for _, e := range listed {
		if !slices.Contains(without, e.name) {
			report.Reportf(pass, e.at, "%s names %s, which is no exported read of this package that takes no acting person: a read that takes one is held to the predicates of the registry, and a read that is gone needs no reason",
				census, e.name)
		}
	}
	return nil, nil
}

// storeReads is every exported function and method of the non-test files that takes a Queryer or a
// *pgx.Batch, each a viewer read where it also takes a model.Actor or a *model.Actor.
func storeReads(source []*ast.File) []read {
	var reads []read
	for _, file := range source {
		for _, declaration := range file.Decls {
			function, ok := declaration.(*ast.FuncDecl)
			if !ok || !function.Name.IsExported() {
				continue
			}
			var viewer, queries bool
			for _, parameter := range function.Type.Params.List {
				switch types.ExprString(parameter.Type) {
				case "model.Actor", "*model.Actor":
					viewer = true
				case "Queryer", "*pgx.Batch":
					queries = true
				}
			}
			if !queries {
				continue
			}
			name := function.Name.Name
			if function.Recv != nil {
				name = strings.TrimPrefix(types.ExprString(function.Recv.List[0].Type), "*") + "." + name
			}
			reads = append(reads, read{name: name, at: function.Pos(), viewer: viewer})
		}
	}
	return reads
}

// censusEntries is each name readsWithoutAViewer holds: each key of its literal, and the key of
// each readsWithoutAViewer[<name>] = <reason> assignment of an init function of a test file. A
// census or a key in a form the rule cannot read is reported where it is, never passed over, and
// ok is false when the census itself is such.
func censusEntries(pass *analysis.Pass, tests []*ast.File) (listed []entry, ok bool) {
	variable, _ := pass.Pkg.Scope().Lookup(census).(*types.Var)
	if variable == nil {
		return nil, true
	}
	key := func(expression ast.Expr) {
		value := pass.TypesInfo.Types[expression].Value
		if value == nil || value.Kind() != constant.String {
			report.Reportf(pass, expression.Pos(), "a name of %s the rule cannot read as a string constant", census)
			return
		}
		listed = append(listed, entry{name: constant.StringVal(value), at: expression.Pos()})
	}
	for _, file := range pass.Files {
		value := packageValue(pass, file, variable)
		if value == nil {
			continue
		}
		literal, isLiteral := value.(*ast.CompositeLit)
		if !isLiteral {
			report.Reportf(pass, value.Pos(), "%s is no composite literal, so the rule cannot read the reads it names", census)
			return nil, false
		}
		for _, element := range literal.Elts {
			pair, isPair := element.(*ast.KeyValueExpr)
			if !isPair {
				report.Reportf(pass, element.Pos(), "an entry of %s the rule cannot read as a read's name and its reason", census)
				continue
			}
			key(pair.Key)
		}
	}
	for _, file := range tests {
		for _, declaration := range file.Decls {
			function, isFunction := declaration.(*ast.FuncDecl)
			if !isFunction || function.Recv != nil || function.Name.Name != "init" || function.Body == nil {
				continue
			}
			ast.Inspect(function.Body, func(node ast.Node) bool {
				assignment, isAssignment := node.(*ast.AssignStmt)
				if !isAssignment || assignment.Tok != token.ASSIGN {
					return true
				}
				for _, left := range assignment.Lhs {
					index, isIndex := left.(*ast.IndexExpr)
					if !isIndex {
						continue
					}
					if name, isName := index.X.(*ast.Ident); isName && pass.TypesInfo.Uses[name] == variable {
						key(index.Index)
					}
				}
				return true
			})
		}
	}
	return listed, true
}

// packageValue is the value file declares variable with at the package level, or nil.
func packageValue(pass *analysis.Pass, file *ast.File, variable *types.Var) ast.Expr {
	for _, declaration := range file.Decls {
		general, ok := declaration.(*ast.GenDecl)
		if !ok || general.Tok != token.VAR {
			continue
		}
		for _, spec := range general.Specs {
			value, ok := spec.(*ast.ValueSpec)
			if !ok || len(value.Names) != len(value.Values) {
				continue
			}
			for index, declared := range value.Names {
				if pass.TypesInfo.Defs[declared] == variable {
					return value.Values[index]
				}
			}
		}
	}
	return nil
}

// recordedReads is the name each record("<name>", ...) call of graphReads gives the read it
// records: the viewer reads the census runs. A call whose name the rule cannot read as a string
// constant is reported where it is.
func recordedReads(pass *analysis.Pass, tests []*ast.File) map[string]bool {
	recorded := map[string]bool{}
	for _, file := range tests {
		for _, declaration := range file.Decls {
			function, ok := declaration.(*ast.FuncDecl)
			if !ok || function.Recv != nil || function.Name.Name != families || function.Body == nil {
				continue
			}
			ast.Inspect(function.Body, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok {
					return true
				}
				if name, ok := call.Fun.(*ast.Ident); !ok || name.Name != record || len(call.Args) == 0 {
					return true
				}
				value := pass.TypesInfo.Types[call.Args[0]].Value
				if value == nil || value.Kind() != constant.String {
					report.Reportf(pass, call.Args[0].Pos(), "a %s call of %s whose read the rule cannot read as a string constant", record, families)
					return true
				}
				recorded[constant.StringVal(value)] = true
				return true
			})
		}
	}
	return recorded
}
