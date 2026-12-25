package keys

import (
	"context"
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
	pkg    *golist.Package
	deps   []*pkgState
	inputs string
	files  []summary.File
	embeds map[string]string
	others map[string]string
	err    error
	shape  string
	key    string
	sum    *summary.Summary
	check  check
	types  *types.Package
}

func (r *run) read() error {
	byID := map[string]*pkgState{}
	for _, p := range r.bin.Packages {
		st := &pkgState{pkg: p, embeds: map[string]string{}, others: map[string]string{}}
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
			for _, f := range p.Others {
				b, err := os.ReadFile(f)
				if err != nil {
					return err
				}
				st.others[filepath.Base(f)] = hashBytes(b)
				parts = append(parts, "other", filepath.Base(f), hashBytes(b))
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

func (r *run) summaries(ctx context.Context) ([]*summary.Summary, error) {
	fset := token.NewFileSet()
	r.each(func(*pkgState) bool { return true }, func(st *pkgState) {
		parts := []string{"shape/v1", r.bin.Env["GOVERSION"], st.pkg.ID, st.pkg.Path, st.pkg.Name, st.pkg.GoVersion, st.pkg.Module}
		if st.pkg.Own {
			if st.parse(fset, st.files); st.err != nil {
				return
			}
			parts = append(parts, summary.Shape(fset, st.files))
		}
		key := []string{fmt.Sprint("summary/v", summary.Format), r.e.Analyser, r.bin.Env["GOOS"], r.bin.Env["GOARCH"], st.inputs}
		for _, d := range st.deps {
			parts = append(parts, d.shape)
			key = append(key, d.shape)
		}
		st.shape, st.key = store.Key(parts...), store.Key(key...)
		if !st.pkg.Own {
			return
		}
		if b, ok := r.get(ctx, st.key); ok {
			if rec, err := decodeRecord(b, st.pkg.Path); err == nil {
				st.sum = rec.Summary
			}
		}
	})
	for _, st := range slices.Backward(r.states) {
		if st.err != nil {
			return nil, st.err
		}
		if st.pkg.Own && st.sum == nil {
			st.check = checkBodies
			r.stats.Analysed++
		} else if st.pkg.Own {
			r.stats.FromStore++
		}
		if st.check != checkNothing {
			for _, d := range st.deps {
				d.check = max(d.check, checkDecls)
			}
		}
	}
	r.each(func(st *pkgState) bool { return st.check != checkNothing }, func(st *pkgState) { r.typeCheck(ctx, fset, st) })
	var out []*summary.Summary
	for _, st := range r.states {
		if st.err != nil {
			return nil, st.err
		}
		if st.pkg.Own {
			out = append(out, st.sum)
		}
	}
	return out, nil
}

func (st *pkgState) parse(fset *token.FileSet, files []summary.File) {
	for i := range files {
		f, err := parser.ParseFile(fset, files[i].Name, files[i].Src, parser.ParseComments|parser.SkipObjectResolution)
		if err != nil && st.err == nil {
			st.err = err
		}
		files[i].AST = f
	}
}

func (r *run) typeCheck(ctx context.Context, fset *token.FileSet, st *pkgState) {
	p := st.pkg
	if p.Path == "unsafe" {
		st.types = types.Unsafe
		return
	}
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
		st.parse(fset, files)
	}
	var asts []*ast.File
	for _, f := range files {
		asts = append(asts, f.AST)
	}
	byPath := map[string]*types.Package{"unsafe": types.Unsafe}
	for path, id := range p.Imports {
		for _, d := range st.deps {
			if d.pkg.ID == id {
				byPath[path] = d.types
			}
		}
	}
	var broken error
	conf := types.Config{
		Importer: importer(func(path string) (*types.Package, error) {
			if dep := byPath[path]; dep != nil {
				return dep, nil
			}
			return nil, fmt.Errorf("%s imports %s, which has no type information", p.Path, path)
		}),
		Sizes:            types.SizesFor("gc", r.bin.Env["GOARCH"]),
		IgnoreFuncBodies: st.check == checkDecls,
		FakeImportC:      p.Cgo,
		Error: func(err error) {
			if broken == nil {
				broken = err
			}
		},
	}
	if p.GoVersion != "" {
		conf.GoVersion = "go" + p.GoVersion
	}
	if st.check == checkDecls {
		st.types, _ = conf.Check(p.Path, fset, asts, nil)
		return
	}
	info := &types.Info{
		Types:      map[ast.Expr]types.TypeAndValue{},
		Defs:       map[*ast.Ident]types.Object{},
		Uses:       map[*ast.Ident]types.Object{},
		Selections: map[*ast.SelectorExpr]*types.Selection{},
	}
	st.types, _ = conf.Check(p.Path, fset, asts, info)
	unknown := p.Unknown
	if unknown == "" && broken != nil {
		unknown = fmt.Sprintf("%s does not type-check: %v", p.Path, broken)
	}
	st.sum = summary.Analyze(&summary.Package{Path: p.Path, Name: p.Name, Language: p.GoVersion, Fset: fset, Files: files, Info: info,
		Embeds: st.embeds, Others: st.others, Own: func(path string) bool { return r.own[path] }, Unknown: unknown})
	if b, err := encode(&record{Format: recordFormat, Summary: st.sum}); err == nil {
		r.put(ctx, st.key, b)
	}
}

type importer func(string) (*types.Package, error)

func (f importer) Import(path string) (*types.Package, error) {
	return f(path)
}
