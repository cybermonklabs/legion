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
// nothing from the store, analyses every package from its source and stores nothing. BazelRoot names the workspace when Bazel builds the binary,
// using its pinned C toolchain instead of the compiler that the go command names.
type Engine struct {
	Store     store.Store
	Analyser  string
	Settings  []string
	BazelRoot string
	Fresh     bool
}

// Stats counts the work of a run: the packages of the binary, those of the repository's own
// modules, the packages it parsed or type-checked, the summaries it read from the store, the
// store calls that failed, and the run's seconds.
type Stats struct {
	Packages    int     `json:"packages"`
	Own         int     `json:"own"`
	Analysed    int     `json:"analysed"`
	FromStore   int     `json:"from_store"`
	StoreErrors int     `json:"store_errors"`
	Seconds     float64 `json:"seconds"`
}

// Result is the graph of one binary's declarations. Analysed names every package the run parsed or type-checked, by the go
// command's ID for it, and Summaries are what made the graph.
type Result struct {
	Stats     Stats
	Analysed  []string
	Graph     *Graph
	Summaries []*summary.Summary
	// Repository is a directory of the repository whose list of files the analysis looked through, or empty.
	Repository string
	// Included are the names for which it looked there, in order (StandsIn).
	Included []string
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
	included   map[string]bool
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
	r.stats.Packages, r.stats.Analysed = len(r.states), len(r.analysed)
	r.stats.Own = len(r.own)
	r.stats.StoreErrors = int(r.errs.Load())
	r.stats.Seconds = time.Since(start).Seconds()
	return &Result{Stats: r.stats, Analysed: r.analysed, Graph: g, Summaries: sums, Repository: r.searched, Included: slices.Sorted(maps.Keys(r.included))}, nil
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
