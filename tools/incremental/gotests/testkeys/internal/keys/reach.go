package keys

import (
	"fmt"
	"math/bits"
	"slices"
	"sort"
	"strings"

	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/internal/store"
	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/internal/summary"
)

// Graph is the declarations of the repository's own packages in one test binary, resolved for
// walks. Declarations are numbered in the order of their IDs, so a walk lists what it reached in
// that order.
type Graph struct {
	decls    []*summary.Decl
	byID     map[string]int32
	pathOf   map[string]string
	refs     [][]int32
	settings []string
	order    []string
	starts   []Start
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
// packages that hold its tests. unknown, when set, says why nothing about the binary can be trusted, for a reason that
// no summary gives.
func NewGraph(sums []*summary.Summary, settings []string, pkgs []Package, tests []string, unknown string) (*Graph, error) {
	g := &Graph{byID: map[string]int32{}, pathOf: map[string]string{}, settings: settings, unknown: unknown}
	byPath := map[string]*summary.Summary{}
	for _, s := range sums {
		byPath[s.Path] = s
		if s.Unknown != "" && g.unknown == "" {
			g.unknown = s.Unknown
		}
		for i := range s.Decls {
			g.decls = append(g.decls, &s.Decls[i])
			g.pathOf[s.Decls[i].ID] = s.Path
		}
	}
	sort.Slice(g.decls, func(i, j int) bool { return g.decls[i].ID < g.decls[j].ID })
	for i, d := range g.decls {
		if _, twice := g.byID[d.ID]; twice {
			return nil, fmt.Errorf("two declarations have the ID %s", d.ID)
		}
		g.byID[d.ID] = int32(i)
	}
	g.refs = make([][]int32, len(g.decls))
	for i, d := range g.decls {
		for _, ref := range d.Refs {
			j, ok := g.byID[ref]
			if !ok && g.unknown == "" {
				g.unknown = d.ID + " mentions " + ref + ", which no package of the binary declares"
			} else if ok {
				g.refs[i] = append(g.refs[i], j)
			}
		}
	}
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
			if _, ok := g.byID[path+"."+name]; !ok {
				return nil, fmt.Errorf("no declaration holds the test %s of %s", name, path)
			}
		}
	}
	g.order = g.initLines(pkgs, byPath)
	return g, nil
}

// Start is one package of a binary as the order of its start needs it: its ID, the IDs of the packages it imports, and of an own
// package the declarations that its initialization runs, in order.
type Start struct {
	ID      string   `json:"id"`
	Own     bool     `json:"own,omitempty"`
	Imports []string `json:"imports,omitempty"`
	Decls   []string `json:"decls,omitempty"`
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
		start := Start{ID: p.ID, Imports: p.Imports}
		if s := byPath[p.Path]; s != nil {
			var line string
			line, start.Decls = g.initLine(p, s)
			start.Own, out = true, append(out, line)
		}
		g.starts = append(g.starts, start)
		out = append(out, strings.Join(append([]string{"imports", p.ID}, p.Imports...), " "))
	}
	return out
}

func (g *Graph) initLine(p Package, s *summary.Summary) (line string, runs []string) {
	line = "init " + p.ID + " none"
	listed := map[string]bool{}
	if s.Task {
		line = "init " + p.ID + " task"
	}
	for _, id := range s.Order {
		if i, ok := g.byID[id]; ok && (g.base.has(i) || g.decls[i].Task) {
			listed[id], runs = true, append(runs, id)
		}
	}
	for _, d := range s.Decls {
		if d.Task && !listed[d.ID] {
			runs = append(runs, d.ID)
		}
	}
	for _, id := range runs {
		line += " " + strings.TrimPrefix(id, p.Path+".")
	}
	return line, runs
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

// closedKeys gives each declaration the hash of its own part, which local names, with the keys of
// the declarations that its edges lead to. Declarations that lead to each other share one key.
func (g *Graph) closedKeys(format string, local func(int32) string, edges [][]int32) []string {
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
		for _, w := range edges[v] {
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
			parts = append(parts, "member "+g.decls[m].ID+" "+local(m))
			for _, ref := range edges[m] {
				if !in[ref] {
					parts = append(parts, "ref "+g.decls[ref].ID+" "+keys[ref])
				}
			}
		}
		sort.Strings(parts)
		key := store.Key(append([]string{format}, parts...)...)
		for _, m := range members {
			keys[m] = key
		}
	}
	for i := range n {
		if index[i] < 0 {
			strong(int32(i))
		}
	}
	return keys
}
