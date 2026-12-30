package main

import (
	"bytes"
	"encoding/json"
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
	stack                 []string
	faults                []error
	blocked               []error
	affected              map[string]bool
	sources               map[string]outputSource
}

type outputSource struct {
	files  []*ast.File
	faults []error
}

type outputListPackage struct {
	ImportPath                string
	Imports, TestImports      []string
	XTestImports              []string
	TestGoFiles, XTestGoFiles []string
	Module                    *struct{ Dir, Path string }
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

	check := &outputChecker{
		apiPath: l.path, moduleDir: root, modulePath: l.path, ctx: ctx, fset: l.fset,
		staged: map[string][]string{l.path: nil}, changes: output,
		overlay: map[string]*types.Package{}, unchanged: map[string]bool{}, moved: map[string]bool{}, failed: map[string]error{},
	}
	if strings.HasSuffix(l.path, "/internal/dispatch/api/core") {
		return l.checkCoreOutput(check)
	}
	if module, ok := strings.CutSuffix(l.path, "/internal/dispatch/api"); ok {
		check.moduleDir, check.modulePath = filepath.Join(root, "..", "..", ".."), module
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
	var paths []string
	for _, path := range sorted(check.staged) {
		if check.inAPI(path) {
			paths = append(paths, path)
		}
	}
	return check.checkPaths(paths)
}

func (l *loader) checkCoreOutput(c *outputChecker) error {
	out, err := l.golist("-json=Module", ".")
	if err != nil {
		return err
	}
	var source outputListPackage
	if err := json.Unmarshal(out, &source); err != nil {
		return fmt.Errorf("read Go module of %s: %w", l.path, err)
	}
	if source.Module == nil || source.Module.Dir == "" || source.Module.Path == "" {
		return fmt.Errorf("no Go module found for %s", l.path)
	}
	c.moduleDir, c.modulePath = source.Module.Dir, source.Module.Path
	moduleLoader := *l
	moduleLoader.dir = c.moduleDir
	out, err = moduleLoader.golist("-e", "-deps", "-json=ImportPath,Imports,Module,TestGoFiles,XTestGoFiles,TestImports,XTestImports", "./...")
	if err != nil {
		return err
	}
	members := map[string]bool{}
	testImports := map[string][]string{}
	importers := map[string][]string{}
	packages := json.NewDecoder(bytes.NewReader(out))
	for {
		var listed outputListPackage
		if err := packages.Decode(&listed); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return fmt.Errorf("read Go package list for %s: %w", c.modulePath, err)
		}
		if listed.Module != nil && *listed.Module == *source.Module {
			members[listed.ImportPath] = true
			if len(listed.TestGoFiles)+len(listed.XTestGoFiles) != 0 {
				testImports[listed.ImportPath] = slices.Concat(listed.TestImports, listed.XTestImports)
			}
		}
		for _, dependency := range listed.Imports {
			importers[dependency] = append(importers[dependency], listed.ImportPath)
		}
	}
	if !members[c.apiPath] {
		return fmt.Errorf("Go package list for %s did not include %s", c.modulePath, c.apiPath)
	}
	tests := map[string]bool{}
	for filename := range c.changes {
		if !externalGoFile(filepath.Base(filename)) {
			continue
		}
		path, err := c.stagedModulePath(filename)
		if err != nil {
			return err
		}
		if path != "" {
			if strings.HasSuffix(filename, "_test.go") {
				tests[path] = true
				continue
			}
			c.staged[path] = append(c.staged[path], filename)
			members[path] = true
		}
	}

	queue := sorted(c.staged)
	c.affected = map[string]bool{}
	for len(queue) != 0 {
		path := queue[0]
		queue = queue[1:]
		if !c.affected[path] {
			c.affected[path] = true
			queue = append(queue, importers[path]...)
		}
	}

	missing := map[string]bool{}
	c.sources = map[string]outputSource{}
	for _, path := range sorted(c.affected) {
		if !members[path] {
			continue
		}
		dir, err := c.sourceDir(path)
		if err != nil {
			return err
		}
		files, faults := c.readFiles(path, dir)
		c.sources[path] = outputSource{files: files, faults: faults}
		for _, file := range files {
			for _, spec := range file.Imports {
				dependency, err := strconv.Unquote(spec.Path.Value)
				if err == nil && dependency != "unsafe" && !c.affected[dependency] && l.exports[dependency] == "" {
					missing[dependency] = true
				}
			}
		}
	}
	if len(missing) != 0 {
		if err := l.loadExportPaths(sorted(missing)); err != nil {
			return err
		}
	}
	c.baseline, c.exports = l.importer(), l.exports
	if err := c.checkPaths(sorted(c.sources)); err != nil {
		return err
	}
	for path, imports := range testImports {
		if c.affected[path] || slices.ContainsFunc(imports, func(dep string) bool { return c.affected[dep] }) {
			tests[path] = true
		}
	}
	return moduleLoader.checkOutputTests(c.changes, sorted(tests))
}

func (l *loader) checkOutputTests(changes fileChanges, tests []string) error {
	if len(tests) == 0 {
		return nil
	}
	tmp, err := os.MkdirTemp("", "apimove-tests-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)

	overlay := struct{ Replace map[string]string }{Replace: make(map[string]string, len(changes))}
	for i, path := range sorted(changes) {
		content := changes[path]
		backing := ""
		if content != nil {
			backing = filepath.Join(tmp, strconv.Itoa(i)+filepath.Ext(path))
			if err := os.WriteFile(backing, content, 0o600); err != nil {
				return err
			}
		}
		overlay.Replace[path] = backing
	}
	manifest := filepath.Join(tmp, "overlay.json")
	config, err := json.Marshal(overlay)
	if err != nil {
		return err
	}
	if err := os.WriteFile(manifest, config, 0o600); err != nil {
		return err
	}
	args := append([]string{"-overlay", manifest, "-test", "-export", "-f", "{{.ImportPath}}"}, tests...)
	if _, err := l.golist(args...); err != nil {
		return fmt.Errorf("type-check staged tests in %s: %w", l.dir, err)
	}
	return nil
}

func (c *outputChecker) stagedModulePath(filename string) (string, error) {
	rel, err := filepath.Rel(c.moduleDir, filepath.Dir(filename))
	if err != nil || !filepath.IsLocal(rel) {
		return "", nil
	}
	if rel == "." {
		return c.modulePath, nil
	}
	dir := c.moduleDir
	for part := range strings.SplitSeq(filepath.ToSlash(rel), "/") {
		if part == "vendor" || part == "testdata" || strings.HasPrefix(part, ".") || strings.HasPrefix(part, "_") {
			return "", nil
		}
		dir = filepath.Join(dir, part)
		if info, err := os.Lstat(dir); err == nil && info.Mode()&os.ModeSymlink != 0 {
			return "", nil
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		goMod := filepath.Join(dir, "go.mod")
		if info, err := os.Stat(goMod); err == nil && !info.IsDir() {
			return "", nil
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
	}
	return c.modulePath + "/" + filepath.ToSlash(rel), nil
}

func (c *outputChecker) checkPaths(paths []string) error {
	for _, path := range paths {
		_, err := c.Import(path)
		if err != nil && err != errOutputIncomplete && (err != errOutputNoGoFiles || path == c.apiPath) {
			c.faults = append(c.faults, fmt.Errorf("%s: %w", path, err))
		}
	}
	return errors.Join(append(c.faults, c.blocked...)...)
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
	if path == c.modulePath {
		return c.moduleDir, nil
	}
	rel, ok := strings.CutPrefix(path, c.modulePath+"/")
	if !ok {
		return "", fmt.Errorf("package %q is outside module %q", path, c.modulePath)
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
	if c.affected != nil {
		if _, inModule := c.sources[path]; c.affected[path] && !inModule {
			return false, fmt.Errorf("cannot use baseline export data for affected package %q outside module %q", path, c.modulePath)
		}
		return c.affected[path], nil
	}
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
	source, cached := c.sources[path]
	if !cached {
		source.files, source.faults = c.readFiles(path, dir)
	}
	files, faults := source.files, source.faults
	if len(files) == 0 && len(faults) == 0 {
		return nil, errOutputNoGoFiles
	}
	c.faults = append(c.faults, faults...)
	_, changed := c.staged[path]
	fromSource := changed || c.affected[path] || c.exports[path] == ""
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
