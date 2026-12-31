package main

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Two things can change while everything still compiles: whether a value meets an interface that the
// code asks for at run time, and whether the server imports the package that registers something. The
// mover names each place, and a person judges it.

// interfacesOfMovedMethods names each interface of the module that has a method with the name of a
// server method that moves, before or after the move. An assertion of the old server on it fails
// after the move, and one of the new server may hold.
func (rw *rewriter) interfacesOfMovedMethods(moduleDir string) ([]string, error) {
	moved := map[string]bool{}
	for _, d := range rw.p.decls {
		fn, ok := d.node.(*ast.FuncDecl)
		if !ok || d.recv != rw.p.serverName() || rw.dest[d] == rw.p.home() {
			continue
		}
		moved[fn.Name.Name] = true
		if obj := rw.p.info.Defs[fn.Name]; obj != nil {
			moved[rw.renamed(obj)] = true
		}
	}
	var found []string
	err := eachModuleFile(moduleDir, func(filename string) error {
		src, err := os.ReadFile(filename)
		if err != nil || !bytes.Contains(src, []byte("interface")) {
			return err
		}
		fset := token.NewFileSet()
		parsed, err := parser.ParseFile(fset, filename, src, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		ast.Inspect(parsed, func(node ast.Node) bool {
			face, ok := node.(*ast.InterfaceType)
			if !ok {
				return true
			}
			var names []string
			for _, method := range face.Methods.List {
				for _, name := range method.Names {
					if moved[name.Name] {
						names = append(names, name.Name)
					}
				}
			}
			if len(names) != 0 {
				found = append(found, fmt.Sprintf("interface with the name of a server method that moves: %s:%d: %s", filename, fset.Position(face.Pos()).Line, strings.Join(names, ", ")))
			}
			return true
		})
		return nil
	})
	return found, err
}

// lostRegistrations names each package that gets an init function or a "var _ = f(...)" and that the
// api package does not import after the move, itself or through others. imports holds what each
// package of the moved tree imports.
func (rw *rewriter) lostRegistrations(imports map[string][]string) []string {
	server := map[string]bool{}
	var reach func(string)
	reach = func(path string) {
		if server[path] {
			return
		}
		server[path] = true
		for _, dependency := range imports[path] {
			reach(dependency)
		}
	}
	reach(rw.p.apiPath())
	var lost []string
	for _, d := range rw.p.decls {
		if !rw.p.registers(d) {
			continue
		}
		for _, dest := range rw.destinations(d) {
			if path := rw.packagePath(dest); dest != rw.p.home() && !server[path] {
				lost = append(lost, fmt.Sprintf("registration in a package that the server does not import: %s:%d (%s) goes to %s", d.file.name, rw.fset.Position(d.node.Pos()).Line, d.name(), path))
			}
		}
	}
	return lost
}

// registers says whether the declaration does its work when its package starts.
func (p *pkg) registers(d *decl) bool {
	if d.kind == "init" {
		return true
	}
	if d.kind != "var" || slices.ContainsFunc(d.names, func(name string) bool { return name != "_" }) {
		return false
	}
	called := false
	ast.Inspect(d.node, func(node ast.Node) bool {
		if call, ok := node.(*ast.CallExpr); ok && !p.info.Types[call.Fun].IsType() {
			called = true
		}
		return !called
	})
	return called
}

// eachModuleFile calls visit for each Go file of the module, whatever build holds it.
func eachModuleFile(moduleDir string, visit func(filename string) error) error {
	return filepath.WalkDir(moduleDir, func(filename string, entry fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case !entry.IsDir():
			if !externalGoFile(entry.Name()) {
				return nil
			}
			return visit(filename)
		case filename == moduleDir:
			return nil
		}
		if name := entry.Name(); name == "vendor" || name == "testdata" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
			return filepath.SkipDir
		}
		if _, err := os.Stat(filepath.Join(filename, "go.mod")); err == nil {
			return filepath.SkipDir
		}
		return nil
	})
}
