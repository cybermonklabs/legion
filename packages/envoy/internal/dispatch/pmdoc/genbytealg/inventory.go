package genbytealg

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
)

type listedPackage struct {
	ImportPath, Name, Dir                                      string
	Standard                                                   bool
	Imports, GoFiles, CgoFiles, SFiles, CFiles, CXXFiles       []string
	MFiles, HFiles, FFiles, SwigFiles, SwigCXXFiles, SysoFiles []string
	EmbedFiles                                                 []string
}

type stdSourceInventory struct {
	Files  []string
	Inert  bool
	Bodies bool
}

func inspectStdSources(p listedPackage) (stdSourceInventory, error) {
	native := slices.Concat(p.CgoFiles, p.SFiles, p.CFiles, p.CXXFiles, p.MFiles, p.HFiles,
		p.FFiles, p.SwigFiles, p.SwigCXXFiles, p.SysoFiles, p.EmbedFiles)
	inventory := stdSourceInventory{
		Files: slices.Concat(p.GoFiles, native),
		Inert: len(p.GoFiles) != 0 && len(native) == 0,
	}
	slices.Sort(inventory.Files)
	for _, name := range slices.Concat(p.GoFiles, p.CgoFiles) {
		file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(p.Dir, name), nil, parser.SkipObjectResolution)
		if err != nil {
			return stdSourceInventory{}, fmt.Errorf("inventory %s: %w", p.ImportPath, err)
		}
		for _, declaration := range file.Decls {
			switch declaration := declaration.(type) {
			case *ast.FuncDecl:
				inventory.Inert = false
				inventory.Bodies = inventory.Bodies || declaration.Body != nil && declaration.Name.Name != "_"
			case *ast.GenDecl:
				if declaration.Tok == token.VAR {
					inventory.Inert = false
				}
			}
		}
		ast.Inspect(file, func(node ast.Node) bool {
			if _, ok := node.(*ast.FuncLit); ok {
				inventory.Inert, inventory.Bodies = false, true
			}
			return true
		})
	}
	return inventory, nil
}
