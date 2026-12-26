package contractsource

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strconv"

	"golang.org/x/tools/go/packages"
)

type parseFile func(set *token.FileSet, name string, source []byte) (*ast.File, error)

// withoutBodies parses the functions of a library that does not import the driver without their
// bodies. Such a library can run no statement, and the analysis reads no body of one, while the
// standard library and the cloud clients are most of what a program loads.
func withoutBodies(selected []*packages.Package) parseFile {
	bare := map[string]*packages.Package{}
	packages.Visit(selected, nil, func(pkg *packages.Package) {
		if pkg.Module != nil && pkg.Module.Main || apiPackage(pkg.PkgPath) {
			return
		}
		for path := range pkg.Imports {
			if apiPackage(path) {
				return
			}
		}
		for _, file := range pkg.CompiledGoFiles {
			bare[file] = pkg
		}
	})
	return func(set *token.FileSet, name string, source []byte) (*ast.File, error) {
		pkg := bare[name]
		if pkg == nil {
			return parser.ParseFile(set, name, source, parser.AllErrors|parser.ParseComments)
		}
		file, err := parser.ParseFile(set, name, source, parser.AllErrors|parser.SkipObjectResolution)
		if err != nil {
			return file, err
		}
		for _, declaration := range file.Decls {
			function, ok := declaration.(*ast.FuncDecl)
			switch {
			case !ok || function.Body == nil || generic(function):
			case function.Recv == nil && function.Name.Name == "init":
				function.Body.List = nil
			default:
				function.Body = nil
			}
		}
		used := map[string]bool{}
		ast.Inspect(file, func(node ast.Node) bool {
			if selector, ok := node.(*ast.SelectorExpr); ok {
				if name, ok := selector.X.(*ast.Ident); ok {
					used[name.Name] = true
				}
			}
			return true
		})
		for _, imported := range file.Imports {
			path, err := strconv.Unquote(imported.Path.Value)
			if err != nil {
				return file, err
			}
			name := "unsafe"
			if imported.Name != nil {
				name = imported.Name.Name
			} else if dependency := pkg.Imports[path]; dependency != nil {
				name = dependency.Name
			}
			if name != "." && !used[name] {
				imported.Name = &ast.Ident{NamePos: imported.Path.Pos(), Name: "_"}
			}
		}
		return file, nil
	}
}

// generic reports a function whose type has parameters: the type checker refuses one with no body.
func generic(function *ast.FuncDecl) bool {
	if function.Type.TypeParams != nil {
		return true
	}
	if function.Recv == nil || len(function.Recv.List) == 0 {
		return false
	}
	receiver := function.Recv.List[0].Type
	if pointer, ok := receiver.(*ast.StarExpr); ok {
		receiver = pointer.X
	}
	switch receiver.(type) {
	case *ast.IndexExpr, *ast.IndexListExpr:
		return true
	}
	return false
}
