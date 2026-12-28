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

// StoreCalls is how many store calls a run makes at once where each waits on the network: the
// reads of the summaries and of the export data. ci compares the keys after the run with as many,
// storeWorkers, whose comment has the reason for twelve.
const StoreCalls = 12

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
	ofFiles shapeEntry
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

// asking calls f on each of states, StoreCalls at a time, for work that waits on the store.
func asking(states []*pkgState, f func(*pkgState)) {
	sem := make(chan struct{}, StoreCalls)
	var wg sync.WaitGroup
	for _, st := range states {
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			f(st)
		})
	}
	wg.Wait()
}

// summaries gives each of the repository's own packages its summary: from the store where the
// store holds one made from the package's files and the shapes of its imports, and from its
// source where it does not. The shape of each package of our own, which is in the keys of its
// importers, comes from one stored object under the hash of the package's files, or from parsing
// the files where that object has no shape of them. So the run knows every key before it asks
// the store, and asks for all of them at once: the reads do not wait one for another down the
// imports. A package whose summary the store holds is not type-checked, and the types its
// importers need come from its export data. So a commit parses or type-checks the packages it
// changes and those whose summaries depend on them, and no others.
func (r *run) summaries(ctx context.Context) ([]*summary.Summary, error) {
	fset := token.NewFileSet()
	var stored shapesRecord
	if !r.readRecord(ctx, r.shapesKey(), &stored) || stored.Format != shapesFormat {
		stored.Shapes = nil
	}
	r.each(func(*pkgState) bool { return true }, func(st *pkgState) { r.keyOf(fset, st, stored.Shapes) })
	kept := map[string]shapeEntry{}
	for _, st := range r.states {
		if st.err != nil {
			return nil, st.err
		}
		if st.pkg.Own {
			kept[st.inputs] = st.ofFiles
		}
	}
	if !maps.Equal(kept, stored.Shapes) {
		r.keepRecord(ctx, r.shapesKey(), &shapesRecord{Format: shapesFormat, Shapes: kept})
	}
	r.lookUp(ctx)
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
		if st.parsed || st.check != checkNothing {
			r.analysed = append(r.analysed, st.pkg.ID)
		}
		if st.pkg.Own && st.check == checkNothing {
			r.stats.FromStore++
		}
	}
	return out, nil
}

// keyOf names the record of a package by its files and the shapes of its imports, and gives the
// package its own shape. That of one of our own takes the shape of its files from shapes, where
// the entry under the hash of its files is for its path, and from parsing them where not.
func (r *run) keyOf(fset *token.FileSet, st *pkgState, shapes map[string]shapeEntry) {
	key := []string{packageFormat, r.e.Analyser, r.variant, st.inputs}
	parts := []string{"shape/v2", r.variant, st.pkg.ID, st.pkg.Path, st.pkg.Name, st.pkg.GoVersion, st.pkg.Module}
	for _, d := range st.deps {
		key, parts = append(key, d.shape), append(parts, d.shape)
	}
	st.key = store.Key(key...)
	if st.pkg.Own {
		st.ofFiles = shapes[st.inputs]
		if st.ofFiles.Path != st.pkg.Path || st.ofFiles.Shape == "" {
			if st.parse(fset, st.files); st.err != nil {
				return
			}
			st.ofFiles = shapeEntry{Path: st.pkg.Path, Shape: summary.Shape(fset, st.files)}
		}
		parts = append(parts, st.ofFiles.Shape)
	}
	st.shape = store.Key(parts...)
}

// shapesKey names the stored shapes of the binary's packages of our own: by the tool, the build
// settings that choose the files and the binary's test packages.
func (r *run) shapesKey() string {
	return store.Key(append([]string{shapesFormat, r.e.Analyser, r.variant}, r.testPaths()...)...)
}

// lookUp takes the summary of each of our own packages from the store where it holds one, under
// the package's key and of the package's shape.
func (r *run) lookUp(ctx context.Context) {
	var own []*pkgState
	for _, st := range r.states {
		if st.pkg.Own {
			own = append(own, st)
		}
	}
	asking(own, func(st *pkgState) {
		var rec record
		if r.readRecord(ctx, st.key, &rec) && soundRecord(&rec, st.pkg.Path, st.shape) {
			st.sum = rec.Summary
		}
	})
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
		asking(imports, func(st *pkgState) { st.exports = r.storedExports(ctx, st) })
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

func (st *pkgState) exportsKey() string { return store.Key(exportsFormat, st.key) }

func (r *run) storedExports(ctx context.Context, st *pkgState) *exportsRecord {
	var rec exportsRecord
	if !r.readRecord(ctx, st.exportsKey(), &rec) || rec.Format != exportsFormat ||
		rec.Path != st.pkg.Path || rec.Failed == "" && len(rec.Data) == 0 {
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
			Selections: map[*ast.SelectorExpr]*types.Selection{},
		}
	}
	pkg, _ := conf.Check(p.Path, fset, asts, info)
	st.exports = &exportsRecord{Format: exportsFormat, Path: p.Path}
	if data, err := exportData(fset, pkg); err != nil {
		st.exports.Failed = err.Error()
	} else {
		st.exports.Data = data
	}
	r.keepRecord(ctx, st.exportsKey(), st.exports)
	if st.check == checkDecls {
		return
	}
	unknown := p.Unknown
	if unknown == "" && broken != nil {
		unknown = fmt.Sprintf("%s does not type-check: %v", p.Path, broken)
	}
	st.sum = summary.Analyze(&summary.Package{Path: p.Path, Name: p.Name, Language: p.GoVersion, Fset: fset, Files: files, Info: info,
		Embeds: st.embeds, Own: func(path string) bool { return r.own[path] }, Unknown: unknown})
	r.keepRecord(ctx, st.key, &record{Format: packageFormat, Shape: st.shape, Summary: st.sum})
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
