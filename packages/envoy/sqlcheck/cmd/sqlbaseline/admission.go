package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

const envoyPath = "packages/envoy/"

type fileAdmission struct {
	pr    uint
	files map[string]bool
	out   io.Writer
}

func readPaths(file string) (map[string]bool, error) {
	if file == "" {
		return nil, nil
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	paths := make(map[string]bool)
	for name := range strings.SplitSeq(string(data), "\n") {
		if name == "" {
			continue
		}
		if !fs.ValidPath(name) || name == "." {
			return nil, fmt.Errorf("%s: not a repository-relative file: %q", file, name)
		}
		paths[name] = true
	}
	return paths, nil
}

func admitsRule(rule string) bool {
	switch rule {
	case "place", "dynamic", "owner":
		return true
	}
	return false
}

// changedHolders resolves baseline holders without loading packages or types.
// If a name has multiple declarations (e.g. init or a build-tagged definition),
// all must belong to changed files: a baseline line cannot distinguish them.
type changedHolders struct {
	repo  fs.FS
	files map[string]bool
	dirs  map[string]map[tables.Holder]bool
}

func (h *changedHolders) contains(baseline string, key tables.BaselineKey) (bool, error) {
	if len(h.files) == 0 || !admitsRule(key.Rule) || key.Kind == "function" {
		return false, nil
	}
	dir := path.Join(envoyPath, strings.TrimSuffix(baseline, ".txt"))
	if h.dirs == nil {
		h.dirs = make(map[string]map[tables.Holder]bool)
	}
	if _, ok := h.dirs[dir]; !ok {
		holders, err := h.readDir(dir)
		if err != nil {
			return false, err
		}
		h.dirs[dir] = holders
	}
	return h.dirs[dir][key.Holder], nil
}

func (h *changedHolders) readDir(dir string) (map[tables.Holder]bool, error) {
	changed := false
	for name := range h.files {
		if path.Dir(name) == dir && isNonTestGo(name) {
			changed = true
			break
		}
	}
	if !changed {
		return nil, nil
	}
	entries, err := fs.ReadDir(h.repo, dir)
	if err != nil {
		return nil, err
	}
	fset := token.NewFileSet()
	holders := make(map[tables.Holder]bool)
	for _, entry := range entries {
		if !entry.Type().IsRegular() || !isNonTestGo(entry.Name()) {
			continue
		}
		name := path.Join(dir, entry.Name())
		data, err := fs.ReadFile(h.repo, name)
		if err != nil {
			return nil, err
		}
		file, err := parser.ParseFile(fset, name, data, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		add := func(holder tables.Holder) {
			before, seen := holders[holder]
			holders[holder] = h.files[name] && (!seen || before)
		}
		for _, decl := range file.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				if d.Body == nil {
					continue
				}
				name := d.Name.Name
				if d.Recv != nil {
					if len(d.Recv.List) != 1 {
						continue
					}
					base := receiverName(d.Recv.List[0].Type)
					if base == "" {
						continue
					}
					name = base + "." + name
				}
				add(tables.Holder{Kind: "func", Name: name})
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					if values, ok := spec.(*ast.ValueSpec); ok {
						for _, ident := range values.Names {
							add(tables.Holder{Kind: "decl", Name: ident.Name})
						}
					}
				}
			}
		}
	}
	return holders, nil
}

func receiverName(receiver ast.Expr) string {
	switch r := ast.Unparen(receiver).(type) {
	case *ast.Ident:
		return r.Name
	case *ast.StarExpr:
		return receiverName(r.X)
	case *ast.IndexExpr:
		return receiverName(r.X)
	case *ast.IndexListExpr:
		return receiverName(r.X)
	}
	return ""
}

func isNonTestGo(name string) bool {
	return strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go")
}
