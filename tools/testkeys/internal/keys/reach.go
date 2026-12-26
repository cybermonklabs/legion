package keys

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math/bits"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/sjawhar/legion/tools/testkeys/internal/store"
	"github.com/sjawhar/legion/tools/testkeys/internal/summary"
)

// KeyFormat names how a test key is made. A change to the walk or to the parts of a key bumps it.
const KeyFormat = "testkeys/test-key/v4"

type testNode struct {
	name  string
	roots []int32
}

// Graph is the declarations of the repository's own packages in one test binary, resolved for
// walks. Declarations are numbered in the order of their IDs, so a walk lists what it reached in
// that order.
type Graph struct {
	decls    []*summary.Decl
	byID     map[string]int32
	refs     [][]int32
	writes   [][]int32
	tests    []testNode
	settings []string
	order    []string
	base     bitset
	unknown  string
}

// Package is one package of a test binary as the initialization order sees it: the go command's
// ID for it, the path it compiles under, and the IDs of the packages it imports.
type Package struct {
	ID      string
	Path    string
	Imports []string
}

// NewGraph resolves the summaries of a binary's own packages. pkgs are all the packages of the
// binary, which decide the order in which they initialize, and tests are the paths of the
// packages that hold its tests. unknown, when set, says why no test has a key, for a reason that
// no summary gives.
func NewGraph(sums []*summary.Summary, settings []string, pkgs []Package, tests []string, unknown string) (*Graph, error) {
	g := &Graph{byID: map[string]int32{}, settings: settings, unknown: unknown}
	byPath := map[string]*summary.Summary{}
	for _, s := range sums {
		byPath[s.Path] = s
		if s.Unknown != "" && g.unknown == "" {
			g.unknown = s.Unknown
		}
		for i := range s.Decls {
			g.decls = append(g.decls, &s.Decls[i])
		}
	}
	sort.Slice(g.decls, func(i, j int) bool { return g.decls[i].ID < g.decls[j].ID })
	for i, d := range g.decls {
		if _, twice := g.byID[d.ID]; twice {
			return nil, fmt.Errorf("two declarations have the ID %s", d.ID)
		}
		g.byID[d.ID] = int32(i)
	}
	g.refs, g.writes = make([][]int32, len(g.decls)), make([][]int32, len(g.decls))
	for i, d := range g.decls {
		for _, ref := range d.Refs {
			j, ok := g.byID[ref]
			if !ok && g.unknown == "" {
				g.unknown = d.ID + " mentions " + ref + ", which no package of the binary declares"
			} else if ok {
				g.refs[i] = append(g.refs[i], j)
			}
		}
		for _, v := range d.Writes {
			if j, ok := g.byID[v]; ok {
				g.writes[i] = append(g.writes[i], j)
			}
		}
	}
	g.writeThroughMethods()
	g.base = g.newSet()
	for i, d := range g.decls {
		if d.Runs {
			g.walk(g.base, g.refs, int32(i))
		}
	}
	for _, path := range tests {
		s := byPath[path]
		if s == nil {
			return nil, fmt.Errorf("the binary has no summary of its test package %s", path)
		}
		if main, ok := g.byID[s.TestMain]; ok {
			g.walk(g.base, g.refs, main)
		}
		for _, name := range s.Tests {
			root, ok := g.byID[path+"."+name]
			if !ok {
				return nil, fmt.Errorf("no declaration holds the test %s of %s", name, path)
			}
			if i := slices.IndexFunc(g.tests, func(t testNode) bool { return t.name == name }); i >= 0 {
				g.tests[i].roots = append(g.tests[i].roots, root)
			} else {
				g.tests = append(g.tests, testNode{name: name, roots: []int32{root}})
			}
		}
	}
	g.order = g.initLines(pkgs, byPath)
	return g, nil
}

// initLines are the parts of the key that decide when each package's initialization code runs:
// every package of the binary with what it imports, and of the repository's own packages also
// whether the compiler gives the package a task of its own and which of its declarations the
// initialization runs, in order. Go's linker takes, at each step, of the packages whose imports
// are all initialized and that have a task, the one whose symbol name sorts first
// (cmd/link/internal/ld/inittask.go), so these are what its order is made of. Whether a package
// of the standard library or of a module has a task is fixed by the Go version and the module's
// version and checksum, which are settings of every key, so the lines leave it out rather than
// guess it from code that testkeys does not read.
func (g *Graph) initLines(pkgs []Package, byPath map[string]*summary.Summary) []string {
	out := make([]string, 0, 2*len(pkgs))
	for _, p := range slices.SortedFunc(slices.Values(pkgs), func(x, y Package) int { return strings.Compare(x.ID, y.ID) }) {
		if s := byPath[p.Path]; s != nil {
			out = append(out, g.initLine(p, s))
		}
		out = append(out, strings.Join(append([]string{"imports", p.ID}, p.Imports...), " "))
	}
	return out
}

func (g *Graph) initLine(p Package, s *summary.Summary) string {
	line, listed := "init "+p.ID+" none", map[string]bool{}
	if s.Task {
		line = "init " + p.ID + " task"
	}
	for _, id := range s.Order {
		if i, ok := g.byID[id]; ok && (g.base.has(i) || g.decls[i].Task) {
			listed[id] = true
			line += " " + strings.TrimPrefix(id, p.Path+".")
		}
	}
	for _, d := range s.Decls {
		if d.Task && !listed[d.ID] {
			line += " " + strings.TrimPrefix(d.ID, p.Path+".")
		}
	}
	return line
}

type bitset []uint64

func (g *Graph) newSet() bitset { return make(bitset, (len(g.decls)+63)/64) }

func (b bitset) has(i int32) bool { return b[i/64]&(1<<(i%64)) != 0 }

func (b bitset) add(i int32) bool {
	if b.has(i) {
		return false
	}
	b[i/64] |= 1 << (i % 64)
	return true
}

func (b bitset) each(f func(int32)) {
	for wi, word := range b {
		for word != 0 {
			f(int32(wi*64 + bits.TrailingZeros64(word)))
			word &= word - 1
		}
	}
}

func (g *Graph) walk(reached bitset, edges [][]int32, from ...int32) {
	queue := slices.DeleteFunc(slices.Clone(from), func(d int32) bool { return !reached.add(d) })
	for len(queue) > 0 {
		d := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		for _, next := range edges[d] {
			if reached.add(next) {
				queue = append(queue, next)
			}
		}
	}
}

func (g *Graph) reach(t testNode) bitset {
	reached := slices.Clone(g.base)
	g.walk(reached, g.refs, t.roots...)
	return reached
}

// Keys returns the key of every test of the binary.
func (g *Graph) Keys() []TestKey {
	digests := make([][sha256.Size]byte, len(g.decls))
	for i, d := range g.decls {
		digests[i] = sha256.Sum256([]byte(store.Key(d.ID, d.Local)))
	}
	header := append([]string{KeyFormat, "settings"}, g.settings...)
	header = append(append(header, "init"), g.order...)
	h := sha256.New()
	h.Write([]byte(store.Key(header...)))
	g.base.each(func(d int32) { h.Write(digests[d][:]) })
	common := h.Sum(nil)
	out := make([]TestKey, len(g.tests))
	g.forTests(func(i int) {
		out[i] = TestKey{Name: g.tests[i].name, Unknown: g.unknown}
		if g.unknown != "" {
			return
		}
		h := sha256.New()
		h.Write(common)
		g.reach(g.tests[i]).each(func(d int32) {
			if !g.base.has(d) {
				h.Write(digests[d][:])
			}
		})
		out[i].Key = hex.EncodeToString(h.Sum(nil))
	})
	return out
}

func (g *Graph) forTests(f func(i int)) {
	next := make(chan int)
	var wg sync.WaitGroup
	for range runtime.GOMAXPROCS(0) {
		wg.Go(func() {
			for i := range next {
				f(i)
			}
		})
	}
	for i := range g.tests {
		next <- i
	}
	close(next)
	wg.Wait()
}

// Parts is what a test's key is made of: the build settings and module versions of the binary, the
// order in which its packages initialize, and each declaration the test reaches with the hash of
// its source. Unknown says why it has no key.
type Parts struct {
	Settings []string
	Init     []string
	Decls    map[string]string
	Unknown  string
}

// Parts returns the parts of the named test's key, or nil when the binary has no such test.
func (g *Graph) Parts(name string) *Parts {
	i := slices.IndexFunc(g.tests, func(t testNode) bool { return t.name == name })
	if i < 0 {
		return nil
	}
	p := &Parts{Settings: g.settings, Init: g.order, Decls: map[string]string{}, Unknown: g.unknown}
	g.reach(g.tests[i]).each(func(d int32) { p.Decls[g.decls[d].ID] = g.decls[d].Local })
	return p
}

// Decl returns the declaration of an ID, or nil.
func (g *Graph) Decl(id string) *summary.Decl {
	if i, ok := g.byID[id]; ok {
		return g.decls[i]
	}
	return nil
}

// DeclKeys returns the content key of each declaration: the hash of its syntax with the keys of
// the declarations it references. Declarations that reference each other share one key.
func (g *Graph) DeclKeys() map[string]string {
	n := len(g.decls)
	index, low := make([]int32, n), make([]int32, n)
	for i := range index {
		index[i] = -1
	}
	onStack := make([]bool, n)
	keys := make([]string, n)
	var stack []int32
	next := int32(0)
	var strong func(v int32)
	strong = func(v int32) {
		index[v], low[v] = next, next
		next++
		stack = append(stack, v)
		onStack[v] = true
		for _, w := range g.refs[v] {
			if index[w] < 0 {
				strong(w)
				low[v] = min(low[v], low[w])
			} else if onStack[w] {
				low[v] = min(low[v], index[w])
			}
		}
		if low[v] != index[v] {
			return
		}
		var members []int32
		for {
			w := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			onStack[w] = false
			members = append(members, w)
			if w == v {
				break
			}
		}
		in := map[int32]bool{}
		for _, m := range members {
			in[m] = true
		}
		var parts []string
		for _, m := range members {
			parts = append(parts, "member "+g.decls[m].ID+" "+g.decls[m].Local)
			for _, ref := range g.refs[m] {
				if !in[ref] {
					parts = append(parts, "ref "+g.decls[ref].ID+" "+keys[ref])
				}
			}
		}
		sort.Strings(parts)
		key := store.Key(append([]string{"decl-key/v1"}, parts...)...)
		for _, m := range members {
			keys[m] = key
		}
	}
	for i := range n {
		if index[i] < 0 {
			strong(int32(i))
		}
	}
	out := make(map[string]string, n)
	for i, d := range g.decls {
		out[d.ID] = keys[i]
	}
	return out
}
