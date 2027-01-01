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
	root, apiPath string
	ctx           build.Context
	fset          *token.FileSet
	baseline      types.Importer
	exports       map[string]string
	staged        map[string][]string
	changes       fileChanges
	overlay       map[string]*types.Package
	unchanged     map[string]bool
	failed        map[string]error
	stack         []string
	faults        []error
	blocked       []error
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

	staged := map[string][]string{l.path: nil}
	existing := map[string]bool{}
	for name := range output {
		if !outputGoFile(name) {
			continue
		}
		rel, err := filepath.Rel(root, filepath.Dir(name))
		if err != nil || !filepath.IsLocal(rel) {
			continue
		}
		path := l.path
		if rel != "." {
			path += "/" + filepath.ToSlash(rel)
		}
		staged[path] = append(staged[path], name)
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

	check := &outputChecker{
		root: root, apiPath: l.path, ctx: ctx, fset: l.fset,
		baseline: l.importer(), exports: l.exports, staged: staged, changes: output,
		overlay: map[string]*types.Package{}, unchanged: map[string]bool{}, failed: map[string]error{},
	}
	for _, path := range sorted(staged) {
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

	rel := "."
	if path != c.apiPath {
		var local bool
		rel, local = strings.CutPrefix(path, c.apiPath+"/")
		if !local || c.unchanged[path] {
			return c.importBaseline(path)
		}
	}
	dir, err := filepath.Localize(rel)
	if err != nil {
		return nil, fmt.Errorf("invalid API package path %q: %w", path, err)
	}
	c.stack = append(c.stack, path)
	defer func() { c.stack = c.stack[:len(c.stack)-1] }()
	pkg, err := c.checkPackage(path, filepath.Join(c.root, dir))
	if err != nil {
		c.failed[path] = err
	}
	return pkg, err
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
	pkg, err := conf.Check(path, c.fset, files, nil)
	if err != nil {
		return nil, errOutputIncomplete
	}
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
