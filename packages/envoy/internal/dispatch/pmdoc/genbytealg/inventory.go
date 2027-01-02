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
	GoFiles, CgoFiles, SFiles, CFiles, CXXFiles                []string
	MFiles, HFiles, FFiles, SwigFiles, SwigCXXFiles, SysoFiles []string
	EmbedFiles                                                 []string
}

type stdSourceInventory struct {
	Files  []string
	Bodies bool
}

func inspectStdSources(p listedPackage) (stdSourceInventory, error) {
	native := slices.Concat(p.CgoFiles, p.SFiles, p.CFiles, p.CXXFiles, p.MFiles, p.HFiles,
		p.FFiles, p.SwigFiles, p.SwigCXXFiles, p.SysoFiles, p.EmbedFiles)
	inventory := stdSourceInventory{Files: slices.Concat(p.GoFiles, native)}
	slices.Sort(inventory.Files)
	for _, name := range slices.Concat(p.GoFiles, p.CgoFiles) {
		file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(p.Dir, name), nil, parser.SkipObjectResolution)
		if err != nil {
			return stdSourceInventory{}, fmt.Errorf("inventory %s: %w", p.ImportPath, err)
		}
		for _, declaration := range file.Decls {
			if function, ok := declaration.(*ast.FuncDecl); ok {
				inventory.Bodies = inventory.Bodies || function.Body != nil && function.Name.Name != "_"
			}
		}
		ast.Inspect(file, func(node ast.Node) bool {
			if _, ok := node.(*ast.FuncLit); ok {
				inventory.Bodies = true
			}
			return true
		})
	}
	return inventory, nil
}
