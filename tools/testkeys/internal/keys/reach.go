package keys

import (
	"container/heap"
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
const KeyFormat = "testkeys/test-key/v2"

type testNode struct {
	name string
	root int32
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
	whole    string
	unknown  string
}

// NewGraph resolves the summaries of a binary's own packages. order is the order in which all its
// packages initialize, and tests are the paths of the packages that hold its tests. whole and
// unknown, when set, say why every key takes the whole binary and why no test has a key, for a
// reason that no summary gives.
func NewGraph(sums []*summary.Summary, settings, order, tests []string, whole, unknown string) (*Graph, error) {
	g := &Graph{byID: map[string]int32{}, settings: slices.Clone(settings), whole: whole, unknown: unknown}
	byPath := map[string]*summary.Summary{}
	for _, s := range sums {
		byPath[s.Path] = s
		if s.Unknown != "" && g.unknown == "" {
			g.unknown = s.Unknown
		}
		if s.Whole != "" && g.whole == "" {
			g.whole = s.Whole
		}
		for _, f := range s.Others {
			g.settings = append(g.settings, "file "+s.Path+" "+f)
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
	g.base = g.newSet()
	for i, d := range g.decls {
		if d.Runs {
			g.walk(g.base, int32(i), g.refs)
		}
	}
	for _, path := range tests {
		s := byPath[path]
		if s == nil {
			return nil, fmt.Errorf("the binary has no summary of its test package %s", path)
		}
		if main, ok := g.byID[s.TestMain]; ok {
			g.walk(g.base, main, g.refs)
		}
		for _, name := range s.Tests {
			root, ok := g.byID[path+"."+name]
			if !ok {
				return nil, fmt.Errorf("no declaration holds the test %s of %s", name, path)
			}
			g.tests = append(g.tests, testNode{name: name, root: root})
		}
	}
	sort.Slice(g.tests, func(i, j int) bool { return g.tests[i].name < g.tests[j].name })
	g.order = g.initOrder(order, byPath)
	return g, nil
}

func (g *Graph) initOrder(order []string, byPath map[string]*summary.Summary) []string {
	var out []string
	for _, path := range order {
		s := byPath[path]
		if s == nil {
			out = append(out, path)
			continue
		}
		line, runs := path, false
		for _, id := range s.Order {
			if i := g.byID[id]; g.base.has(i) {
				line += " " + strings.TrimPrefix(id, path+".")
				runs = runs || g.decls[i].Runs
			}
		}
		if runs {
			out = append(out, line)
		}
	}
	return out
}

func (r *run) schedule() []string {
	waiting := map[*pkgState]int{}
	importers := map[*pkgState][]*pkgState{}
	ready := &symbolHeap{}
	for _, st := range r.states {
		waiting[st] = len(st.deps)
		for _, d := range st.deps {
			importers[d] = append(importers[d], st)
		}
		if len(st.deps) == 0 {
			heap.Push(ready, st)
		}
	}
	var out []string
	for ready.Len() > 0 {
		st := heap.Pop(ready).(*pkgState)
		out = append(out, st.pkg.Path)
		for _, imp := range importers[st] {
			if waiting[imp]--; waiting[imp] == 0 {
				heap.Push(ready, imp)
			}
		}
	}
	return out
}

type symbolHeap []*pkgState

func (h symbolHeap) Len() int           { return len(h) }
func (h symbolHeap) Less(i, j int) bool { return initSymbol(h[i].pkg.Path) < initSymbol(h[j].pkg.Path) }
func (h symbolHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *symbolHeap) Push(x any)        { *h = append(*h, x.(*pkgState)) }
func (h *symbolHeap) Pop() any {
	old := *h
	st := old[len(old)-1]
	*h = old[:len(old)-1]
	return st
}

func initSymbol(path string) string {
	slash := strings.LastIndex(path, "/")
	var b strings.Builder
	for i := range len(path) {
		if c := path[i]; c <= ' ' || c == '.' && i > slash || c == '%' || c == '"' || c >= 0x7F {
			fmt.Fprintf(&b, "%%%02x", c)
		} else {
			b.WriteByte(c)
		}
	}
	return b.String() + "..inittask"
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

func (g *Graph) walk(reached bitset, from int32, edges [][]int32) {
	if !reached.add(from) {
		return
	}
	queue := []int32{from}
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
	if g.whole != "" {
		for i := range g.decls {
			reached.add(int32(i))
		}
		return reached
	}
	g.walk(reached, t.root, g.refs)
	return reached
}

// Keys returns the key of every top-level test of the binary.
func (g *Graph) Keys() []TestKey {
	digests := make([][sha256.Size]byte, len(g.decls))
	for i, d := range g.decls {
		digests[i] = sha256.Sum256([]byte(store.Key(d.ID, d.Local)))
	}
	header := append([]string{KeyFormat, g.whole, "settings"}, g.settings...)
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
		out[i].Key, out[i].Whole = hex.EncodeToString(h.Sum(nil)), g.whole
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
// its source. Whole says why the test takes every declaration of the binary, and Unknown why it has
// no key.
type Parts struct {
	Settings []string
	Init     []string
	Decls    map[string]string
	Whole    string
	Unknown  string
}

// Parts returns the parts of the named test's key, or nil when the binary has no such test.
func (g *Graph) Parts(name string) *Parts {
	i := slices.IndexFunc(g.tests, func(t testNode) bool { return t.name == name })
	if i < 0 {
		return nil
	}
	p := &Parts{Settings: g.settings, Init: g.order, Decls: map[string]string{}, Whole: g.whole, Unknown: g.unknown}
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
