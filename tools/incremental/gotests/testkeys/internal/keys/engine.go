// Package keys computes the key of each test, fuzz target and example of a Go test binary from the
// summaries of the repository's own packages it links, keeping each layer in a store: the summary
// of each package under the hash of its files and of the shapes of what it imports, and the keys of
// a binary under the hashes of all its packages.
//
// A test's key holds every declaration that the test or package initialization can use: the walk
// starts at the test's function, TestMain and each declaration that runs when a package
// initializes, and follows what each declaration mentions, as package summary defines it. The code
// of the standard library and of the module cache is fixed by the Go version and the modules'
// versions and checksums, which every key holds. That code can run code of the repository only
// through a function or a value that the repository's code hands it, so a walk over the
// repository's declarations is enough.
//
// Where that does not hold, no test of the binary has a key. A module dependency breaks it when it
// imports a package of the repository, names one of its symbols in a //go:linkname, in assembly or
// in C, compiles a file whose contents nothing here reads (.syso, SWIG, Fortran), compiles native
// Go assembly or Bazel C from a module that auditC has not passed, compiles other C for which
// the build's compiler cannot say what it reads (preprocess also puts in every key each outside
// header's bytes), or links into the runtime other than to the functions harmlessLinks holds, through which it
// could find a type that nothing mentions. One version of one module is excepted from the last: its code was read, and it reads
// the runtime's table of types only in two functions it exports, so it counts when their names
// stand in any source of the binary. What the dependencies link to is stored under their modules
// and the names of the files that the build tags and the cgo mode chose.
//
// The key also holds what fixes when each package's initialization code runs: every package of the
// binary with the packages it imports, and for each of the repository's own packages whether the
// compiler gives it an initialization task and which of its declarations that task runs, in order.
// It records these inputs rather than the order Go's linker derives from them
// (cmd/link/internal/ld/inittask.go), because whether a standard-library or dependency package has
// a task is fixed by the Go version and the modules' checksums that every key already holds, and a
// guess about code testkeys does not read could hide a change as easily as add one.
//
// The shape of a package is its source without the bodies of its functions, with the shapes of
// what it imports, and is all that the summaries of its importers depend on. So an edit to a body
// analyses its own package again and no other.
package keys

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"go/token"
	"go/types"
	"io"
	"maps"
	"os"
	"slices"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/internal/golist"
	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/internal/store"
	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/internal/summary"
)

// Engine computes test keys. Analyser names the analysis, so summaries and keys another analyser
// wrote never mix with this one's. Settings are build settings the go command does not see, such
// as the link-time values a Bazel target sets; each joins every key. With Fresh, the engine reads
// nothing from the store, analyses every package from its source and stores nothing. With
// NeedGraph, it computes the keys from the summaries even when the store holds them, so the result
// has the graph that explains them. With OnlyGraph, it gives the graph and no keys: a walk for each of 7,000 tests takes
// seconds. BazelRoot names the workspace when Bazel builds the binary,
// using its pinned C toolchain instead of the compiler that the go command names.
type Engine struct {
	Store     store.Store
	Analyser  string
	Settings  []string
	BazelRoot string
	Fresh     bool
	NeedGraph bool
	OnlyGraph bool
}

// Stats counts the work of a run: the packages of the binary, those of the repository's own
// modules, the packages it parsed or type-checked, the summaries it read from the store, the
// store calls that failed, whether the keys themselves came from the store, and the run's seconds.
type Stats struct {
	Packages      int     `json:"packages"`
	Own           int     `json:"own"`
	Analysed      int     `json:"analysed"`
	FromStore     int     `json:"from_store"`
	StoreErrors   int     `json:"store_errors"`
	KeysFromStore bool    `json:"keys_from_store"`
	Seconds       float64 `json:"seconds"`
}

// TestKey is the key of one test, fuzz target or example. When the package under test and its
// external test package both have a function of that name, the key covers both. Unknown says why
// there is no key: a test with no key is never reusable.
type TestKey struct {
	Name    string `json:"name"`
	Key     string `json:"key,omitempty"`
	Unknown string `json:"unknown,omitempty"`
}

// Result is the keys of one binary's tests and the groups of its tests that share state. Binary
// names the binary by the hash of its settings and of all its packages' inputs. Analysed names
// every package the run parsed or type-checked, by the go command's ID for it. Graph and
// Summaries are what made the keys, when the run computed them rather than read them.
type Result struct {
	Tests     []TestKey
	Groups    []Group
	Stats     Stats
	Binary    string
	Analysed  []string
	Graph     *Graph
	Summaries []*summary.Summary
	// Repository is a directory of the repository whose list of files the analysis looked through, or empty.
	Repository string
	// Sources hashes each file of the repository's own packages that the go command hashes for them, comments too, and names
	// every other package. Two binaries with the same Sources and settings have the same bytes.
	Sources string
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

type run struct {
	e          *Engine
	bin        *golist.Binary
	states     []*pkgState
	own        map[string]bool
	headers    map[string]string
	compiled   []string
	unfollowed string
	audited    []link
	repo       []string
	searched   string
	sources    string
	variant    string
	analysed   []string
	mu         sync.Mutex
	imports    map[string]*types.Package
	exported   *token.FileSet
	stats      Stats
	errs       atomic.Int64
}

// variantOf names the build settings that choose the files of a package and decide how they
// type-check. A package of the standard library or of a module is named by its version alone, so
// without them a build with another tag, or with the race detector, would read its record.
func variantOf(bin *golist.Binary) string {
	parts := []string{"race " + strconv.FormatBool(bin.Race)}
	for name, value := range bin.Env {
		parts = append(parts, "env "+name+"="+value)
	}
	for _, tag := range bin.Tags {
		parts = append(parts, "tag "+tag)
	}
	for _, line := range bin.Workspace {
		parts = append(parts, "workspace "+line)
	}
	sort.Strings(parts)
	return store.Key(parts...)
}

// Run computes the keys of bin's tests.
func (e *Engine) Run(ctx context.Context, bin *golist.Binary) (*Result, error) {
	start := time.Now()
	r := &run{e: e, bin: bin, own: map[string]bool{}, headers: map[string]string{}, variant: variantOf(bin),
		imports: map[string]*types.Package{}, exported: token.NewFileSet()}
	if err := r.read(); err != nil {
		return nil, err
	}
	if err := r.preprocess(ctx); err != nil {
		return nil, err
	}
	settings := settingsOf(bin, e.Settings)
	if e.BazelRoot != "" {
		settings = append(settings, "builder bazel")
	}
	// Which headers of its module a dependency's C file reads joins every key: the module's
	// checksum fixes what each header holds and not which of them the compiler takes, and a file
	// outside the build can decide that. A header outside every module joins by its bytes.
	settings = append(settings, slices.Sorted(slices.Values(r.compiled))...)
	for _, path := range slices.Sorted(maps.Keys(r.headers)) {
		settings = append(settings, "header "+path+" "+r.headers[path])
	}
	binary := r.binaryKey(settings)
	if !e.Fresh && !e.NeedGraph && !e.OnlyGraph {
		if ks, ok := r.storedKeys(ctx, binary); ok {
			r.stats.KeysFromStore = true
			return r.result(binary, ks, nil, nil, start), nil
		}
	}
	sums, err := r.summaries(ctx)
	if err != nil {
		return nil, err
	}
	unknown := bin.Unknown
	for _, p := range bin.Packages {
		unknown = cmp.Or(unknown, p.Unknown)
	}
	unknown = cmp.Or(unknown, r.unfollowed)
	g, err := NewGraph(sums, settings, r.packages(), r.testPaths(), cmp.Or(unknown, r.dependencyReason(ctx)))
	if err != nil {
		return nil, err
	}
	if e.OnlyGraph {
		return r.result(binary, &keysetRecord{}, g, sums, start), nil
	}
	ks := &keysetRecord{Format: keysetFormat, Tests: g.Keys(), Groups: g.Groups()}
	r.keepRecord(ctx, binary, ks)
	return r.result(binary, ks, g, sums, start), nil
}

func (r *run) result(binary string, ks *keysetRecord, g *Graph, sums []*summary.Summary, start time.Time) *Result {
	r.stats.Packages, r.stats.Analysed = len(r.states), len(r.analysed)
	r.stats.Own = len(r.own)
	r.stats.StoreErrors = int(r.errs.Load())
	r.stats.Seconds = time.Since(start).Seconds()
	return &Result{Tests: ks.Tests, Groups: ks.Groups, Stats: r.stats, Binary: binary, Analysed: r.analysed, Graph: g, Summaries: sums, Repository: r.searched, Sources: r.sources}
}

func (r *run) packages() []Package {
	out := make([]Package, 0, len(r.states))
	for _, st := range r.states {
		p := Package{ID: st.pkg.ID, Path: st.pkg.Path}
		for _, d := range st.deps {
			p.Imports = append(p.Imports, d.pkg.ID)
		}
		sort.Strings(p.Imports)
		out = append(out, p)
	}
	return out
}

func (r *run) testPaths() []string {
	var out []string
	for _, p := range r.bin.Tests {
		out = append(out, p.Path)
	}
	return out
}

func settingsOf(bin *golist.Binary, extra []string) []string {
	var out []string
	for name, value := range bin.Env {
		out = append(out, "env "+name+"="+value)
	}
	if bin.Race {
		out = append(out, "race on")
	}
	for _, tag := range bin.Tags {
		out = append(out, "tag "+tag)
	}
	for _, line := range bin.Workspace {
		out = append(out, "workspace "+line)
	}
	out = append(out, "godebug "+bin.GODEBUG)
	for _, s := range extra {
		out = append(out, "setting "+s)
	}
	for _, p := range bin.Packages {
		if p.Module != "" {
			out = append(out, "module "+p.Module)
		}
	}
	sort.Strings(out)
	return slices.Compact(out)
}

func (r *run) binaryKey(settings []string) string {
	parts := append([]string{keysetFormat, r.e.Analyser, r.bin.Unknown, r.unfollowed, "settings"}, settings...)
	parts = append(append(parts, "tests"), r.testPaths()...)
	parts = append(parts, "packages")
	for _, st := range r.states {
		parts = append(parts, st.inputs)
		for _, d := range st.deps {
			parts = append(parts, "imports", d.pkg.ID)
		}
	}
	return store.Key(parts...)
}

func (r *run) storedKeys(ctx context.Context, key string) (*keysetRecord, bool) {
	var ks keysetRecord
	if !r.readRecord(ctx, key, &ks) || ks.Format != keysetFormat {
		return nil, false
	}
	return &ks, true
}
