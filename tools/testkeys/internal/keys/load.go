package keys

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"

	"golang.org/x/tools/go/gcexportdata"

	"github.com/sjawhar/legion/tools/testkeys/internal/golist"
	"github.com/sjawhar/legion/tools/testkeys/internal/store"
	"github.com/sjawhar/legion/tools/testkeys/internal/summary"
)

type check int

const (
	checkNothing check = iota
	checkDecls
	checkBodies
)

type pkgState struct {
	pkg     *golist.Package
	deps    []*pkgState
	inputs  string
	files   []summary.File
	embeds  map[string]string
	reads   []string
	outside []string
	err     error
	shape   string
	key     string
	sum     *summary.Summary
	parsed  bool
	check   check
	exports *exportsRecord
	types   *types.Package
}

func (r *run) read() error {
	byID := map[string]*pkgState{}
	for _, p := range r.bin.Packages {
		st := &pkgState{pkg: p, embeds: map[string]string{}}
		for _, path := range slices.Sorted(maps.Keys(p.Imports)) {
			dep := byID[p.Imports[path]]
			if dep == nil {
				return fmt.Errorf("%s imports %s, which the binary lists after it or not at all", p.ID, p.Imports[path])
			}
			if !slices.Contains(st.deps, dep) {
				st.deps = append(st.deps, dep)
			}
		}
		parts := []string{p.ID, p.Path, p.Name, p.GoVersion, p.Module, p.Unknown}
		if p.Own {
			r.own[p.Path] = true
			for _, f := range p.GoFiles {
				src, err := os.ReadFile(f)
				if err != nil {
					return err
				}
				st.files = append(st.files, summary.File{Name: filepath.Base(f), Src: src})
				parts = append(parts, "go", filepath.Base(f), hashBytes(src))
			}
			for _, f := range p.Embeds {
				b, err := os.ReadFile(filepath.Join(p.Dir, filepath.FromSlash(f)))
				if err != nil {
					return err
				}
				st.embeds[f] = hashBytes(b)
				parts = append(parts, "embed", f, st.embeds[f])
			}
		}
		st.inputs = store.Key(parts...)
		r.tests[p.Path] = r.tests[p.Path] || p.Path == "testing" || slices.ContainsFunc(st.deps, func(d *pkgState) bool { return r.tests[d.pkg.Path] })
		byID[p.ID] = st
		r.states = append(r.states, st)
	}
	return nil
}

func (r *run) each(keep func(*pkgState) bool, f func(*pkgState)) {
	sem := make(chan struct{}, runtime.GOMAXPROCS(0))
	done := map[*pkgState]chan struct{}{}
	var wg sync.WaitGroup
	for _, st := range r.states {
		if !keep(st) {
			continue
		}
		var wait []chan struct{}
		for _, d := range st.deps {
			if c := done[d]; c != nil {
				wait = append(wait, c)
			}
		}
		mine := make(chan struct{})
		done[st] = mine
		wg.Go(func() {
			defer close(mine)
			for _, c := range wait {
				<-c
			}
			sem <- struct{}{}
			defer func() { <-sem }()
			f(st)
		})
	}
	wg.Wait()
}

// summaries gives each of the repository's own packages its summary: from the store where the
// store holds one made from the package's files and the shapes of its imports, and from its
// source where it does not. A package the run does not analyse is neither parsed nor type-checked:
// its shape comes from its record, and the types its importers need come from its export data. So
// a commit parses or type-checks the packages it changes and those that depend on them, and no
// others. Reading a file to hash it is not analysis: every package is hashed on every run.
func (r *run) summaries(ctx context.Context) ([]*summary.Summary, error) {
	fset := token.NewFileSet()
	r.each(func(*pkgState) bool { return true }, func(st *pkgState) { r.lookUp(ctx, fset, st) })
	for _, st := range r.states {
		if st.err != nil {
			return nil, st.err
		}
	}
	r.plan(ctx)
	r.each(func(st *pkgState) bool { return st.check != checkNothing }, func(st *pkgState) { r.typeCheck(ctx, fset, st) })
	var out []*summary.Summary
	for _, st := range r.states {
		if st.err != nil {
			return nil, st.err
		}
		if st.pkg.Own {
			out = append(out, st.sum)
		}
		if st.parsed {
			r.analysed = append(r.analysed, st.pkg.ID)
		} else if st.pkg.Own {
			r.stats.FromStore++
		}
	}
	return out, nil
}

func (r *run) lookUp(ctx context.Context, fset *token.FileSet, st *pkgState) {
	key := []string{fmt.Sprint("package/v", summary.Format), r.e.Analyser, r.variant, st.inputs}
	parts := []string{"shape/v2", r.variant, st.pkg.ID, st.pkg.Path, st.pkg.Name, st.pkg.GoVersion, st.pkg.Module}
	for _, d := range st.deps {
		key, parts = append(key, d.shape), append(parts, d.shape)
	}
	st.key = store.Key(key...)
	if st.pkg.Own {
		if b, ok := r.get(ctx, st.key); ok {
			if rec, err := decodeRecord(b, st.pkg.Path); err == nil {
				st.shape, st.sum = rec.Shape, rec.Summary
				return
			}
		}
		if st.parse(fset, st.files); st.err != nil {
			return
		}
		parts = append(parts, summary.Shape(fset, st.files))
	}
	st.shape = store.Key(parts...)
}

// plan marks what the run type-checks: with function bodies, each of the repository's own packages
// that the store holds no summary of; and without them, each package that one the run type-checks
// imports and that the store holds no export data of.
func (r *run) plan(ctx context.Context) {
	var imports []*pkgState
	for _, st := range r.states {
		if st.pkg.Own && st.sum == nil {
			st.check = checkBodies
			imports = append(imports, st.deps...)
		}
	}
	asked := map[*pkgState]bool{}
	for len(imports) > 0 {
		imports = slices.DeleteFunc(imports, func(st *pkgState) bool {
			skip := asked[st] || st.check != checkNothing || st.pkg.Path == "unsafe"
			asked[st] = true
			return skip
		})
		sem := make(chan struct{}, runtime.GOMAXPROCS(0))
		var wg sync.WaitGroup
		for _, st := range imports {
			sem <- struct{}{}
			wg.Go(func() {
				defer func() { <-sem }()
				st.exports = r.storedExports(ctx, st)
			})
		}
		wg.Wait()
		var next []*pkgState
		for _, st := range imports {
			if st.exports == nil {
				st.check = checkDecls
				next = append(next, st.deps...)
			}
		}
		imports = next
	}
}

func (st *pkgState) exportsKey() string { return store.Key("exports/v1", st.key) }

func (r *run) storedExports(ctx context.Context, st *pkgState) *exportsRecord {
	b, ok := r.get(ctx, st.exportsKey())
	if !ok {
		return nil
	}
	var rec exportsRecord
	if err := decode(b, &rec); err != nil || rec.Format != recordFormat || rec.Path != st.pkg.Path || rec.Failed == "" && len(rec.Data) == 0 {
		return nil
	}
	return &rec
}

func (st *pkgState) parse(fset *token.FileSet, files []summary.File) {
	st.parsed = true
	for i := range files {
		f, err := parser.ParseFile(fset, files[i].Name, files[i].Src, parser.ParseComments|parser.SkipObjectResolution)
		if err != nil && st.err == nil {
			st.err = err
		}
		files[i].AST = f
	}
}

// imported gives the types of a package to one that imports it. They come from its export data
// also when this run type-checked it, so an importer sees the same types whether or not the store
// held them, and a summary cannot turn on what the store held. All export data is read into one
// set of packages, one at a time, because reading a package adds to it the packages it mentions.
func (r *run) imported(st *pkgState) (*types.Package, error) {
	if st.pkg.Path == "unsafe" {
		return types.Unsafe, nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if st.types != nil {
		return st.types, nil
	}
	if st.exports.Failed != "" {
		return nil, errors.New(st.exports.Failed)
	}
	pkg, err := gcexportdata.Read(bytes.NewReader(st.exports.Data), r.exported, r.imports, st.pkg.Path)
	if err != nil {
		return nil, err
	}
	st.types, st.exports.Data = pkg, nil
	return pkg, nil
}

func (r *run) typeCheck(ctx context.Context, fset *token.FileSet, st *pkgState) {
	p := st.pkg
	files := st.files
	if !p.Own {
		for _, name := range p.GoFiles {
			src, err := os.ReadFile(name)
			if err != nil {
				st.err = err
				return
			}
			files = append(files, summary.File{Name: filepath.Base(name), Src: src})
		}
	}
	if !st.parsed {
		if st.parse(fset, files); st.err != nil {
			return
		}
	}
	var asts []*ast.File
	for _, f := range files {
		asts = append(asts, f.AST)
	}
	byID := map[string]*pkgState{}
	for _, d := range st.deps {
		byID[d.pkg.ID] = d
	}
	var broken error
	conf := types.Config{
		Importer: importer(func(path string) (*types.Package, error) {
			if path == "unsafe" {
				return types.Unsafe, nil
			}
			if d := byID[p.Imports[path]]; d != nil {
				return r.imported(d)
			}
			return nil, fmt.Errorf("%s imports %s, which has no type information", p.Path, path)
		}),
		Sizes:            types.SizesFor("gc", r.bin.Env["GOARCH"]),
		IgnoreFuncBodies: st.check == checkDecls,
		FakeImportC:      true,
		Error: func(err error) {
			if broken == nil {
				broken = err
			}
		},
	}
	if p.GoVersion != "" {
		conf.GoVersion = "go" + p.GoVersion
	}
	var info *types.Info
	if st.check == checkBodies {
		info = &types.Info{
			Types:      map[ast.Expr]types.TypeAndValue{},
			Defs:       map[*ast.Ident]types.Object{},
			Uses:       map[*ast.Ident]types.Object{},
			Implicits:  map[ast.Node]types.Object{},
			Selections: map[*ast.SelectorExpr]*types.Selection{},
		}
	}
	pkg, _ := conf.Check(p.Path, fset, asts, info)
	st.exports = &exportsRecord{Format: recordFormat, Path: p.Path}
	if data, err := exportData(fset, pkg); err != nil {
		st.exports.Failed = err.Error()
	} else {
		st.exports.Data = data
	}
	if !p.Own && summary.TakesTest(pkg) {
		st.exports.Handed = st.handed(conf, fset, files, asts)
	}
	if b, err := encode(st.exports); err == nil {
		r.put(ctx, st.exportsKey(), b)
	}
	if st.check == checkDecls {
		return
	}
	unknown := p.Unknown
	if unknown == "" && broken != nil {
		unknown = fmt.Sprintf("%s does not type-check: %v", p.Path, broken)
	}
	st.sum = summary.Analyze(&summary.Package{Path: p.Path, Name: p.Name, Language: p.GoVersion, Fset: fset, Files: files, Types: pkg, Info: info,
		Embeds: st.embeds, Own: func(path string) bool { return r.own[path] }, Tests: func(path string) bool { return r.tests[path] },
		Handed: st.handedBy, Unknown: unknown})
	if b, err := encode(&record{Format: recordFormat, Shape: st.shape, Summary: st.sum}); err == nil {
		r.put(ctx, st.key, b)
	}
}

// handed reads the function bodies of a package outside the repository's own modules, for what its
// functions do with a test that they are given (summary.Handed). conf type-checks the package,
// which is not read where that fails.
func (st *pkgState) handed(conf types.Config, fset *token.FileSet, files []summary.File, asts []*ast.File) map[string]summary.Handing {
	info := &types.Info{
		Types:      map[ast.Expr]types.TypeAndValue{},
		Defs:       map[*ast.Ident]types.Object{},
		Uses:       map[*ast.Ident]types.Object{},
		Implicits:  map[ast.Node]types.Object{},
		Selections: map[*ast.SelectorExpr]*types.Selection{},
	}
	conf.IgnoreFuncBodies = false
	if _, err := conf.Check(st.pkg.Path, fset, asts, info); err != nil {
		return nil
	}
	return summary.Handed(&summary.Package{Path: st.pkg.Path, Fset: fset, Files: files, Info: info, Handed: st.handedBy})
}

// handedBy is what summary.Handed says of a parameter of a function of a package that this one
// imports. The shape of this package holds the version of that one, so it is the same whatever the
// store holds.
func (st *pkgState) handedBy(fn *types.Func, param int) summary.Handing {
	for _, d := range st.deps {
		if d.pkg.Path != fn.Pkg().Path() {
			continue
		}
		if h, read := d.exports.Handed[summary.HandedKey(fn, param)]; read {
			return h
		}
		return summary.Handing{Why: "the analysis does not read"}
	}
	return summary.Handing{Why: "the package that calls it does not import"}
}

// exportData recovers because gcexportdata panics on a package it cannot write.
func exportData(fset *token.FileSet, pkg *types.Package) (data []byte, err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("no export data for %s: %v", pkg.Path(), p)
		}
	}()
	var buf bytes.Buffer
	err = gcexportdata.Write(&buf, fset, pkg)
	return buf.Bytes(), err
}

type importer func(string) (*types.Package, error)

func (f importer) Import(path string) (*types.Package, error) {
	return f(path)
}
