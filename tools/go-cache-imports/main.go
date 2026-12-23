package main

import (
	"bufio"
	"fmt"
	"go/build"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"golang.org/x/mod/modfile"
)

func main() {
	if len(os.Args) < 4 {
		fmt.Fprintln(os.Stderr, "usage: go-cache-imports <go.work> <import skeleton> <module dir>...")
		os.Exit(2)
	}
	imports, err := cacheImports(build.Default, os.Args[1], os.Args[2], os.Args[3:])
	if err != nil {
		fmt.Fprintln(os.Stderr, "go-cache-imports:", err)
		os.Exit(1)
	}
	out := bufio.NewWriter(os.Stdout)
	for _, path := range imports {
		fmt.Fprintln(out, path)
	}
	if err := out.Flush(); err != nil {
		fmt.Fprintln(os.Stderr, "go-cache-imports:", err)
		os.Exit(1)
	}
}

func cacheImports(ctx build.Context, work, skeleton string, dirs []string) ([]string, error) {
	modules, err := workspaceModules(work, skeleton)
	if err != nil {
		return nil, err
	}
	found := map[string]bool{}
	fset := token.NewFileSet()
	for _, dir := range dirs {
		root := filepath.Join(skeleton, dir)
		err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			name := entry.Name()
			if entry.IsDir() {
				if path == root {
					return nil
				}
				if name == "testdata" || name == "vendor" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
					return filepath.SkipDir
				}
				if _, err := os.Stat(filepath.Join(path, "go.mod")); err == nil {
					return filepath.SkipDir
				} else if !os.IsNotExist(err) {
					return err
				}
				return nil
			}
			if !strings.HasSuffix(name, ".go") {
				return nil
			}
			match, err := ctx.MatchFile(filepath.Dir(path), name)
			if err != nil || !match {
				return err
			}
			file, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
			if err != nil {
				return err
			}
			if !ctx.CgoEnabled {
				for _, spec := range file.Imports {
					if imported, _ := strconv.Unquote(spec.Path.Value); imported == "C" {
						return nil
					}
				}
			}
			for _, spec := range file.Imports {
				imported, err := strconv.Unquote(spec.Path.Value)
				if err != nil {
					return fmt.Errorf("%s: %w", fset.Position(spec.Pos()), err)
				}
				if imported != "C" && !inModule(imported, modules) {
					found[imported] = true
				}
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	imports := make([]string, 0, len(found))
	for path := range found {
		imports = append(imports, path)
	}
	sort.Strings(imports)
	return imports, nil
}

func workspaceModules(work, skeleton string) ([]string, error) {
	data, err := os.ReadFile(work)
	if err != nil {
		return nil, err
	}
	workspace, err := modfile.ParseWork(work, data, nil)
	if err != nil {
		return nil, err
	}
	if len(workspace.Use) == 0 {
		return nil, fmt.Errorf("%s uses no module", work)
	}
	modules := make([]string, 0, len(workspace.Use))
	for _, entry := range workspace.Use {
		if !filepath.IsLocal(entry.Path) {
			return nil, fmt.Errorf("%s names a module outside the workspace: %s", work, entry.Path)
		}
		gomod := filepath.Join(skeleton, entry.Path, "go.mod")
		data, err := os.ReadFile(gomod)
		if err != nil {
			return nil, err
		}
		path := modfile.ModulePath(data)
		if path == "" {
			return nil, fmt.Errorf("%s has no module directive", gomod)
		}
		modules = append(modules, path)
	}
	return modules, nil
}

func inModule(path string, modules []string) bool {
	for _, module := range modules {
		if path == module || strings.HasPrefix(path, module+"/") {
			return true
		}
	}
	return false
}
