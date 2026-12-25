// Package keys computes the key of each test function of a Go test binary from the summaries of
// its packages, keeping each layer in a store: the summary of each package under the hash of its
// files and of what it imports, and the keys of a binary under the hashes of all its packages.
//
// A test's key covers what it can reach from its own declaration and from what runs in every
// test of the binary: each package's initialization and TestMain. The walk follows each reference,
// and a call through an interface or a type parameter to each method of that name on each type
// whose values reach an interface, as Go's linker keeps methods. A type found in one package can
// open a call in another, so the walk repeats until nothing new is reached. When the walk reaches
// a function through which reflection calls a method chosen at run time, it keeps every exported
// method of those types and the types of their signatures, as the linker does. A //go:linkname is
// an edge between the two declarations it joins, and assembly reaches the functions of its package
// that it names. A subtest's key covers its parent's own code and the subtests before it, which run
// first and can set what it reads.
package keys

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/tools/go/gcexportdata"

	"github.com/sjawhar/legion/tools/testkeys/internal/golist"
	"github.com/sjawhar/legion/tools/testkeys/internal/store"
	"github.com/sjawhar/legion/tools/testkeys/internal/summary"
)

// Engine computes test keys. Analyser names the analysis, so summaries and keys another analyser
// wrote never mix with this one's. Settings are build settings the go command does not see, such
// as the tags or link-time values a Bazel target sets; each joins every key. With Fresh, the
// engine reads nothing from the store, analyses every package from its source and stores nothing.
// With NeedGraph, it computes the keys from the summaries even when the store holds them, so the
// result has the graph that explains them.
type Engine struct {
	Store     store.Store
	Analyser  string
	Settings  []string
	Fresh     bool
	NeedGraph bool
}

// Stats counts the work of a run: the packages of the binary, the summaries it computed, the
// summaries it read from the store, the store calls that failed, whether the keys themselves came
// from the store, and the run's seconds.
type Stats struct {
	Packages      int     `json:"packages"`
	Analysed      int     `json:"analysed"`
	FromStore     int     `json:"from_store"`
	StoreErrors   int     `json:"store_errors"`
	KeysFromStore bool    `json:"keys_from_store"`
	Seconds       float64 `json:"seconds"`
}

// TestKey is the key of one test function or subtest. Unknown says why the test has no key: a
// test with no key is never reusable. Reflect says the test reaches a call of a method chosen by
// reflection, so its key holds every exported method of each type whose values reach an interface.
type TestKey struct {
	Name    string `json:"name"`
	Key     string `json:"key,omitempty"`
	Unknown string `json:"unknown,omitempty"`
	Reflect bool   `json:"reflect,omitempty"`
}

// Result is the keys of one binary's tests and the groups of its top-level tests that share state.
// Binary names the binary by the hash of its settings and of all its packages' inputs. Graph and
// Summaries are what made the keys, when the run computed them rather than read them.
type Result struct {
	Tests     []TestKey
	Groups    []Group
	Stats     Stats
	Binary    string
	Graph     *Graph
	Summaries []*summary.Summary
}

// AnalyserVersion identifies the running binary by the hash of its bytes.
func AnalyserVersion() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	f, err := os.Open(exe)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

type pkgState struct {
	pkg        *golist.Package
	deps       []*pkgState
	parts      []string
	fileHashes map[string]string
	others     map[string][]byte
	embeds     map[string]string
	inputKey   string
	rec        *record
	exportHash string
	types      *types.Package
	once       sync.Once
	typesErr   error
	err        error
	done       chan struct{}
}

type run struct {
	e      *Engine
	bin    *golist.Binary
	states []*pkgState
	fset   *token.FileSet
	mu     sync.Mutex
	shared map[string]*types.Package
	stats  Stats
	errs   atomic.Int64
}

// Run computes the keys of bin's tests.
func (e *Engine) Run(ctx context.Context, bin *golist.Binary) (*Result, error) {
	start := time.Now()
	r := &run{e: e, bin: bin, fset: token.NewFileSet(), shared: map[string]*types.Package{}}
	if err := r.inputs(); err != nil {
		return nil, err
	}
	settings := settingsOf(bin, e.Settings)
	keysetKey := r.keysetKey(settings)
	if !e.Fresh && !e.NeedGraph {
		if ks, ok := r.storedKeys(ctx, keysetKey); ok {
			r.stats.KeysFromStore = true
			return r.result(keysetKey, ks, nil, nil, start), nil
		}
	}
	r.prefetch(ctx)
	r.summaries(ctx)
	sums := make([]*summary.Summary, len(r.states))
	imports := map[string][]string{}
	for i, st := range r.states {
		if st.err != nil {
			return nil, st.err
		}
		sums[i] = st.rec.Summary
		for _, d := range st.deps {
			imports[st.pkg.Path] = append(imports[st.pkg.Path], d.pkg.Path)
		}
	}
	own := map[string]bool{}
	for _, p := range bin.Packages {
		if !p.Std && p.Module == "" {
			own[p.Path] = true
		}
	}
	g, err := NewGraph(sums, imports, settings, testIDs(bin), own)
	if err != nil {
		return nil, err
	}
	ks := &keysetRecord{Format: recordFormat, Tests: g.Keys(), Groups: g.Groups()}
	if !e.Fresh {
		if b, err := encode(ks); err == nil {
			r.put(ctx, keysetKey, b)
		}
	}
	return r.result(keysetKey, ks, g, sums, start), nil
}

func (r *run) result(binary string, ks *keysetRecord, g *Graph, sums []*summary.Summary, start time.Time) *Result {
	r.stats.Packages = len(r.states)
	r.stats.StoreErrors = int(r.errs.Load())
	r.stats.Seconds = time.Since(start).Seconds()
	return &Result{Tests: ks.Tests, Groups: ks.Groups, Stats: r.stats, Binary: binary, Graph: g, Summaries: sums}
}

func testIDs(bin *golist.Binary) []string {
	var out []string
	for _, p := range bin.Tests {
		out = append(out, p.Path)
	}
	return out
}

func settingsOf(bin *golist.Binary, extra []string) []string {
	var out []string
	for _, name := range golist.EnvNames {
		if name == "GOWORK" {
			continue
		}
		out = append(out, "env "+name+"="+bin.Env[name])
	}
	for _, line := range bin.Workspace {
		out = append(out, "workspace "+line)
	}
	out = append(out, "godebug "+bin.GODEBUG)
	for _, p := range bin.Packages {
		if p.GoVersion != "" {
			out = append(out, "language "+p.Path+" "+p.GoVersion)
		}
	}
	for _, s := range extra {
		out = append(out, "setting "+s)
	}
	modules := map[string]bool{}
	for _, p := range bin.Packages {
		if p.Module != "" {
			modules[p.Module] = true
		}
	}
	for m := range modules {
		out = append(out, "module "+m)
	}
	sort.Strings(out)
	return out
}

func (r *run) inputs() error {
	byID := map[string]*pkgState{}
	for _, p := range r.bin.Packages {
		st := &pkgState{pkg: p, done: make(chan struct{}), fileHashes: map[string]string{}, others: map[string][]byte{}, embeds: map[string]string{}}
		seen := map[string]bool{}
		paths := make([]string, 0, len(p.Imports))
		for path := range p.Imports {
			paths = append(paths, path)
		}
		sort.Strings(paths)
		for _, path := range paths {
			id := p.Imports[path]
			dep := byID[id]
			if dep == nil {
				return fmt.Errorf("%s imports %s, which the binary lists after it or not at all", p.ID, id)
			}
			if !seen[id] {
				seen[id] = true
				st.deps = append(st.deps, dep)
			}
		}
		parts := []string{"analyser", r.e.Analyser, "env", r.bin.Env["GOOS"], r.bin.Env["GOARCH"],
			"package", p.Path, p.Name, fmt.Sprint(p.Std), fmt.Sprint(p.Cgo), p.GoVersion, p.Unknown, "files"}
		for _, f := range p.GoFiles {
			sum, err := fileHash(f)
			if err != nil {
				return err
			}
			st.fileHashes[f] = sum
			parts = append(parts, filepath.Base(f), sum)
		}
		parts = append(parts, "embeds")
		for _, f := range p.Embeds {
			sum, err := fileHash(filepath.Join(p.Dir, filepath.FromSlash(f)))
			if err != nil {
				return err
			}
			st.embeds[f] = sum
			parts = append(parts, f, sum)
		}
		parts = append(parts, "others")
		for _, f := range p.Others {
			b, err := os.ReadFile(f)
			if err != nil {
				return err
			}
			st.others[filepath.Base(f)] = b
			parts = append(parts, filepath.Base(f), hashBytes(b))
		}
		st.parts = parts
		depParts := []string{"input/v1"}
		depParts = append(depParts, parts...)
		depParts = append(depParts, "imports")
		for _, path := range paths {
			depParts = append(depParts, path, byID[p.Imports[path]].inputKey)
		}
		st.inputKey = store.Key(depParts...)
		byID[p.ID] = st
		r.states = append(r.states, st)
	}
	return nil
}

func fileHash(path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return hashBytes(b), nil
}

func (r *run) keysetKey(settings []string) string {
	parts := []string{"keyset/v1", r.e.Analyser}
	parts = append(parts, settings...)
	parts = append(parts, "tests")
	parts = append(parts, testIDs(r.bin)...)
	parts = append(parts, "packages")
	for _, st := range r.states {
		parts = append(parts, st.inputKey)
	}
	return store.Key(parts...)
}

func (r *run) storedKeys(ctx context.Context, key string) (*keysetRecord, bool) {
	b, ok := r.get(ctx, key)
	if !ok {
		return nil, false
	}
	var ks keysetRecord
	if err := decode(b, &ks); err != nil || ks.Format != recordFormat {
		return nil, false
	}
	return &ks, true
}

func (r *run) get(ctx context.Context, key string) ([]byte, bool) {
	b, ok, err := r.e.Store.Get(ctx, key)
	if err != nil {
		r.errs.Add(1)
		return nil, false
	}
	return b, ok
}

func (r *run) put(ctx context.Context, key string, value []byte) {
	if err := r.e.Store.Put(ctx, key, value); err != nil {
		r.errs.Add(1)
	}
}

func (r *run) prefetch(ctx context.Context) {
	if r.e.Fresh {
		return
	}
	var wg sync.WaitGroup
	sem := make(chan struct{}, 32)
	for _, st := range r.states {
		if st.pkg.Path == "unsafe" {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			if b, ok := r.get(ctx, st.inputKey); ok {
				if rec, err := decodeRecord(b, st.pkg.Path); err == nil {
					st.rec = rec
				}
			}
		}()
	}
	wg.Wait()
}

func (r *run) summaries(ctx context.Context) {
	sem := make(chan struct{}, runtime.GOMAXPROCS(0))
	var wg sync.WaitGroup
	var analysed, stored atomic.Int64
	for _, st := range r.states {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer close(st.done)
			for _, d := range st.deps {
				<-d.done
			}
			sem <- struct{}{}
			defer func() { <-sem }()
			switch from, err := r.process(ctx, st); {
			case err != nil:
				st.err = err
			case from == fromStore:
				stored.Add(1)
			case from == fromAnalysis:
				analysed.Add(1)
			}
		}()
	}
	wg.Wait()
	r.stats.Analysed = int(analysed.Load())
	r.stats.FromStore = int(stored.Load())
}

type source int

const (
	builtIn source = iota
	fromStore
	fromAnalysis
)

func (r *run) process(ctx context.Context, st *pkgState) (source, error) {
	for _, d := range st.deps {
		if d.err != nil {
			return builtIn, d.err
		}
	}
	if st.pkg.Path == "unsafe" {
		st.types = types.Unsafe
		st.rec = &record{Format: recordFormat, Summary: &summary.Summary{Format: summary.Format, Path: "unsafe", Name: "unsafe", Std: true}}
		st.exportHash = "unsafe"
		return builtIn, nil
	}
	if st.rec != nil {
		st.exportHash = hashBytes(st.rec.Export)
		return fromStore, nil
	}
	parts := []string{"cutoff/v1"}
	parts = append(parts, st.parts...)
	parts = append(parts, "imports")
	paths := make([]string, 0, len(st.pkg.Imports))
	for path := range st.pkg.Imports {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	byID := map[string]*pkgState{}
	for _, d := range st.deps {
		byID[d.pkg.ID] = d
	}
	for _, path := range paths {
		parts = append(parts, path, byID[st.pkg.Imports[path]].exportHash)
	}
	cutoffKey := store.Key(parts...)
	if !r.e.Fresh {
		if b, ok := r.get(ctx, cutoffKey); ok {
			if rec, err := decodeRecord(b, st.pkg.Path); err == nil {
				st.rec = rec
				st.exportHash = hashBytes(rec.Export)
				r.put(ctx, st.inputKey, b)
				return fromStore, nil
			}
		}
	}
	tpkg, rec, err := r.analyse(st, byID)
	if err != nil {
		return fromAnalysis, err
	}
	st.types, st.rec, st.exportHash = tpkg, rec, hashBytes(rec.Export)
	if !r.e.Fresh {
		if b, err := encode(st.rec); err == nil {
			r.put(ctx, cutoffKey, b)
			r.put(ctx, st.inputKey, b)
		}
	}
	return fromAnalysis, nil
}

func (r *run) materialize(st *pkgState) error {
	st.once.Do(func() {
		if st.types != nil {
			return
		}
		for _, d := range st.deps {
			if err := r.materialize(d); err != nil {
				st.typesErr = err
				return
			}
		}
		if tpkg, err := r.readExport(st); err == nil {
			st.types = tpkg
			return
		}
		byID := map[string]*pkgState{}
		for _, d := range st.deps {
			byID[d.pkg.ID] = d
		}
		st.types, _, st.typesErr = r.analyse(st, byID)
	})
	return st.typesErr
}

func (r *run) readExport(st *pkgState) (*types.Package, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(st.rec.Export) == 0 {
		return nil, fmt.Errorf("the stored summary of %s holds no type information", st.pkg.Path)
	}
	return gcexportdata.Read(bytes.NewReader(st.rec.Export), r.fset, r.shared, st.pkg.Path)
}

func (r *run) analyse(st *pkgState, byID map[string]*pkgState) (*types.Package, *record, error) {
	p := st.pkg
	for _, d := range st.deps {
		if err := r.materialize(d); err != nil {
			return nil, nil, err
		}
	}
	var files []*ast.File
	var names []string
	var errs []error
	for _, path := range p.GoFiles {
		src, err := os.ReadFile(path)
		if err != nil {
			return nil, nil, err
		}
		if hashBytes(src) != st.fileHashes[path] {
			return nil, nil, fmt.Errorf("%s changed while testkeys read it", path)
		}
		f, err := parser.ParseFile(r.fset, path, src, parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		files = append(files, f)
		names = append(names, filepath.Base(path))
	}
	conf := types.Config{
		Importer: importer(func(path string) (*types.Package, error) {
			if path == "unsafe" {
				return types.Unsafe, nil
			}
			dep := byID[p.Imports[path]]
			if dep == nil || dep.types == nil {
				return nil, fmt.Errorf("%s imports %s, which has no type information", p.Path, path)
			}
			return dep.types, nil
		}),
		Sizes:       types.SizesFor("gc", r.bin.Env["GOARCH"]),
		Error:       func(err error) { errs = append(errs, err) },
		FakeImportC: p.Cgo,
	}
	if p.GoVersion != "" {
		conf.GoVersion = "go" + p.GoVersion
	}
	info := &types.Info{
		Types:      map[ast.Expr]types.TypeAndValue{},
		Defs:       map[*ast.Ident]types.Object{},
		Uses:       map[*ast.Ident]types.Object{},
		Selections: map[*ast.SelectorExpr]*types.Selection{},
		Instances:  map[*ast.Ident]types.Instance{},
	}
	tpkg, _ := conf.Check(p.Path, r.fset, files, info)
	unknown := p.Unknown
	if unknown == "" && len(errs) > 0 {
		unknown = fmt.Sprintf("%s does not type-check: %v", p.Path, errs[0])
	}
	sum := summary.Analyze(&summary.Package{
		Path: p.Path, Name: p.Name, Std: p.Std, Cgo: p.Cgo, Fset: r.fset, Files: files, FileNames: names,
		Types: tpkg, Info: info, Embeds: st.embeds, Others: st.others, Unknown: unknown,
	})
	export, err := writeExport(tpkg)
	if err != nil && sum.Unknown == "" {
		sum.Unknown = fmt.Sprintf("%s: %v", p.Path, err)
	}
	r.mu.Lock()
	r.shared[p.Path] = tpkg
	r.mu.Unlock()
	return tpkg, &record{Format: recordFormat, Summary: sum, Export: export}, nil
}

func writeExport(pkg *types.Package) (b []byte, err error) {
	defer func() {
		if v := recover(); v != nil {
			b, err = nil, fmt.Errorf("export its types: %v", v)
		}
	}()
	var buf bytes.Buffer
	if err := gcexportdata.Write(&buf, token.NewFileSet(), pkg); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

type importer func(string) (*types.Package, error)

func (f importer) Import(path string) (*types.Package, error) {
	return f(path)
}
