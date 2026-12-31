package main

import (
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

var (
	errOutputIncomplete = errors.New("package is incomplete")
	errOutputNoGoFiles  = errors.New("no buildable program Go files")
)

type outputChecker struct {
	apiPath               string
	moduleDir, modulePath string // the whole module where the API is part of one, else the API alone
	ctx                   build.Context
	fset                  *token.FileSet
	baseline              types.Importer
	exports               map[string]string
	staged                map[string][]string
	changes               fileChanges
	overlay               map[string]*types.Package
	unchanged             map[string]bool
	moved                 map[string]bool // whether importsMoved holds, by package path
	failed                map[string]error
	imports               map[string][]string
	stack                 []string
	faults                []error
	blocked               []error
}

func (l *loader) checkOutput(root string, output fileChanges) error {
	ctx := l.ctx
	open := ctx.OpenFile
	if open == nil {
		open = func(name string) (io.ReadCloser, error) { return os.Open(name) }
	}
	ctx.OpenFile = func(name string) (io.ReadCloser, error) {
		src, staged := output[name]
		if !staged {
			return open(name)
		}
		if src == nil {
			return nil, &os.PathError{Op: "open", Path: name, Err: os.ErrNotExist}
		}
		return io.NopCloser(bytes.NewReader(src)), nil
	}

	apiPath := (&pkg{path: l.path}).apiPath()
	check := &outputChecker{
		apiPath: apiPath, moduleDir: root, modulePath: apiPath, ctx: ctx, fset: l.fset,
		staged: map[string][]string{l.path: nil}, changes: output,
		overlay: map[string]*types.Package{}, unchanged: map[string]bool{}, moved: map[string]bool{}, failed: map[string]error{},
		imports: map[string][]string{},
	}
	l.imports = check.imports
	if dir, module, ok := moduleOf(root, apiPath); ok {
		check.moduleDir, check.modulePath = dir, module
	}
	existing := map[string]bool{}
	for name := range output {
		if !outputGoFile(name) {
			continue
		}
		rel, err := filepath.Rel(check.moduleDir, filepath.Dir(name))
		if err != nil || !filepath.IsLocal(rel) {
			continue
		}
		path := check.modulePath
		if rel != "." {
			path += "/" + filepath.ToSlash(rel)
		}
		check.staged[path] = append(check.staged[path], name)
		if !check.inAPI(path) {
			continue
		}
		if path != l.path && l.exports[path] == "" {
			if _, err := os.Stat(name); err == nil {
				existing[path] = true
			} else if !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	if len(existing) != 0 {
		if err := l.loadExportPaths(sorted(existing)); err != nil {
			return err
		}
	}

	check.baseline, check.exports = l.importer(), l.exports
	paths := map[string]bool{}
	for path := range check.staged {
		paths[path] = l.module || check.inAPI(path)
	}
	if l.module {
		// A package that the move does not change can still use a name that is gone.
		for path := range l.exports {
			moved, err := check.importsMoved(path)
			if err != nil {
				return err
			}
			paths[path] = paths[path] || moved
		}
	}
	for _, path := range sorted(paths) {
		if !paths[path] {
			continue // checked where a package of the API imports it
		}
		_, err := check.Import(path)
		if err != nil && err != errOutputIncomplete && (err != errOutputNoGoFiles || path == l.path) {
			check.faults = append(check.faults, fmt.Errorf("%s: %w", path, err))
		}
	}
	return errors.Join(append(check.faults, check.blocked...)...)
}

func (c *outputChecker) Import(path string) (*types.Package, error) {
	if pkg := c.overlay[path]; pkg != nil {
		return pkg, nil
	}
	if err := c.failed[path]; err != nil {
		return nil, err
	}
	if start := slices.Index(c.stack, path); start >= 0 {
		return nil, fmt.Errorf("import cycle: %s -> %s", strings.Join(c.stack[start:], " -> "), path)
	}

	moved, err := c.importsMoved(path)
	if err != nil {
		return nil, err
	}
	if !moved || path != c.apiPath && c.unchanged[path] {
		return c.importBaseline(path)
	}
	dir, err := c.sourceDir(path)
	if err != nil {
		return nil, err
	}
	c.stack = append(c.stack, path)
	defer func() { c.stack = c.stack[:len(c.stack)-1] }()
	pkg, err := c.checkPackage(path, dir)
	if err != nil {
		c.failed[path] = err
	}
	return pkg, err
}

func (c *outputChecker) inAPI(path string) bool {
	return path == c.apiPath || strings.HasPrefix(path, c.apiPath+"/")
}

func (c *outputChecker) sourceDir(path string) (string, error) {
	rel := strings.TrimPrefix(strings.TrimPrefix(path, c.modulePath), "/")
	if rel == "" {
		return c.moduleDir, nil
	}
	dir, err := filepath.Localize(rel)
	if err != nil {
		return "", fmt.Errorf("invalid package path %q: %w", path, err)
	}
	return filepath.Join(c.moduleDir, dir), nil
}

// importsMoved says whether the package is of the API, is rewritten, or imports such a package. Its
// export data from before the move then names types that the moved API no longer has.
func (c *outputChecker) importsMoved(path string) (bool, error) {
	if _, staged := c.staged[path]; staged || c.inAPI(path) {
		return true, nil
	}
	if path != c.modulePath && !strings.HasPrefix(path, c.modulePath+"/") {
		return false, nil
	}
	if moved, known := c.moved[path]; known {
		return moved, nil
	}
	c.moved[path] = false
	dir, err := c.sourceDir(path)
	if err != nil {
		return false, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false, fmt.Errorf("%s: %w", path, err)
	}
	for _, entry := range entries {
		if entry.IsDir() || !outputGoFile(entry.Name()) {
			continue
		}
		if match, err := c.ctx.MatchFile(dir, entry.Name()); err != nil {
			return false, fmt.Errorf("%s: %w", path, err)
		} else if !match {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, entry.Name()), nil, parser.ImportsOnly|parser.SkipObjectResolution)
		if err != nil {
			return false, fmt.Errorf("%s: %w", path, err)
		}
		for _, spec := range file.Imports {
			dependency, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return false, fmt.Errorf("%s: %w", path, err)
			}
			moved, err := c.importsMoved(dependency)
			if err != nil {
				return false, err
			}
			if moved {
				c.moved[path] = true
				return true, nil
			}
		}
	}
	return false, nil
}

func (c *outputChecker) importBaseline(path string) (*types.Package, error) {
	pkg, err := c.baseline.Import(path)
	if err != nil {
		return nil, fmt.Errorf("load %q from baseline export data: %w", path, err)
	}
	return pkg, nil
}

func (c *outputChecker) checkPackage(path, dir string) (*types.Package, error) {
	files, faults := c.readFiles(path, dir)
	if len(files) == 0 && len(faults) == 0 {
		return nil, errOutputNoGoFiles
	}
	c.faults = append(c.faults, faults...)
	_, changed := c.staged[path]
	fromSource := changed || c.exports[path] == ""
	incomplete := len(faults) != 0
	seen := map[string]bool{}
	for _, file := range files {
		for _, spec := range file.Imports {
			dependency, err := strconv.Unquote(spec.Path.Value)
			if err != nil || seen[dependency] {
				continue
			}
			seen[dependency] = true
			c.imports[path] = append(c.imports[path], dependency)
			if _, err := c.Import(dependency); err != nil {
				incomplete = true
				pos := c.fset.Position(spec.Path.Pos())
				if err == errOutputIncomplete {
					c.blocked = append(c.blocked, fmt.Errorf("%s: %s: type check blocked by incomplete package %q", path, pos, dependency))
				} else {
					c.faults = append(c.faults, fmt.Errorf("%s: %s: import %q: %w", path, pos, dependency, err))
				}
			}
			fromSource = fromSource || c.overlay[dependency] != nil
		}
	}
	if incomplete {
		return nil, errOutputIncomplete
	}
	if !fromSource {
		pkg, err := c.importBaseline(path)
		c.unchanged[path] = err == nil
		return pkg, err
	}

	conf := types.Config{
		Importer: c,
		Sizes:    types.SizesFor("gc", c.ctx.GOARCH),
		Error: func(err error) {
			c.faults = append(c.faults, fmt.Errorf("%s: %w", path, err))
		},
	}
	// Error keeps each fault, so a package with one still serves those that import it: one run then
	// shows the faults of all of them.
	pkg, _ := conf.Check(path, c.fset, files, nil)
	c.overlay[path] = pkg
	return pkg, nil
}

func (c *outputChecker) readFiles(path, dir string) ([]*ast.File, []error) {
	entries, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, []error{fmt.Errorf("%s: %w", path, err)}
	}
	names := map[string]bool{}
	for _, entry := range entries {
		if name := entry.Name(); !entry.IsDir() && outputGoFile(name) {
			names[name] = true
		}
	}
	for _, filename := range c.staged[path] {
		name := filepath.Base(filename)
		if c.changes[filename] == nil {
			delete(names, name)
		} else {
			names[name] = true
		}
	}

	var files []*ast.File
	var faults []error
	for _, name := range sorted(names) {
		file, err := c.parseFile(dir, name)
		if err != nil {
			faults = append(faults, fmt.Errorf("%s: %w", path, err))
		} else if file != nil {
			files = append(files, file)
		}
	}
	return files, faults
}

func (c *outputChecker) parseFile(dir, name string) (*ast.File, error) {
	match, err := c.ctx.MatchFile(dir, name)
	if err != nil || !match {
		return nil, err
	}
	filename := filepath.Join(dir, name)
	src, err := c.ctx.OpenFile(filename)
	if err != nil {
		return nil, err
	}
	defer src.Close()
	file, err := parser.ParseFile(c.fset, filename, src, parser.ParseComments|parser.SkipObjectResolution)
	if file != nil {
		for _, spec := range file.Imports {
			if dependency, _ := strconv.Unquote(spec.Path.Value); dependency == "C" {
				if !c.ctx.CgoEnabled {
					return nil, nil
				}
				return nil, fmt.Errorf("%s: cannot type-check cgo source without generated Go files", c.fset.Position(spec.Path.Pos()))
			}
		}
	}
	return file, err
}

func outputGoFile(name string) bool {
	return strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go")
}
