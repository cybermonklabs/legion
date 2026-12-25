package keys

import (
	"crypto/sha256"
	"fmt"
	"hash"
	"math/bits"
	"runtime"
	"sort"
	"strings"
	"sync"

	"github.com/sjawhar/legion/tools/testkeys/internal/store"
	"github.com/sjawhar/legion/tools/testkeys/internal/summary"
)

// KeyFormat names how a test key is made. A change to the walk or to the parts of a key bumps it.
const KeyFormat = "testkeys/test-key/v1"

var reflectMethods = []string{
	"reflect.(rtype).Method", "reflect.(rtype).MethodByName", "reflect.(rtype).Methods",
	"reflect.(Value).Method", "reflect.(Value).MethodByName", "reflect.(Value).Methods",
	"reflect.(interfaceType).Method", "reflect.(interfaceType).MethodByName",
}

type method struct {
	other int32
	decl  int32
}

type testNode struct {
	name  string
	roots []int32
}

// Graph is the declarations of one test binary, resolved for walks. Declarations are numbered in
// the order of their IDs, so a walk lists what it reached in that order.
type Graph struct {
	decls         []*summary.Decl
	byID          map[string]int32
	refs          [][]int32
	unresolved    map[int32]string
	unknown       []uint64
	dyn           [][]int32
	iface         [][]int32
	elems         [][]int32
	pushers       map[int32][]int32
	names         map[string]int32
	exported      []bool
	methodsByName map[int32][]method
	methodsOfType map[int32][]method
	triggers      map[int32]bool
	declDigest    [][sha256.Size]byte
	typeDigest    [][sha256.Size]byte
	roots         []int32
	tests         []testNode
	settings      []string
	init          []string
	binaryUnknown string
	base          *walk
}

// NewGraph resolves the summaries of a binary's packages. imports maps each package path to the
// paths it imports; tests are the paths of the packages that hold the binary's tests.
func NewGraph(sums []*summary.Summary, imports map[string][]string, settings []string, tests []string) (*Graph, error) {
	g := &Graph{byID: map[string]int32{}, unresolved: map[int32]string{}, pushers: map[int32][]int32{}, names: map[string]int32{},
		methodsByName: map[int32][]method{}, methodsOfType: map[int32][]method{}, triggers: map[int32]bool{}, settings: settings}
	type entry struct {
		decl *summary.Decl
		std  bool
	}
	var entries []entry
	hasReflect := false
	for _, s := range sums {
		if s.Unknown != "" && g.binaryUnknown == "" {
			g.binaryUnknown = s.Unknown
		}
		if s.Path == "reflect" {
			hasReflect = true
		}
		for i := range s.Decls {
			entries = append(entries, entry{&s.Decls[i], s.Std})
		}
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].decl.ID < entries[j].decl.ID })
	n := len(entries)
	g.decls = make([]*summary.Decl, n)
	std := make([]bool, n)
	for i, e := range entries {
		if i > 0 && e.decl.ID == entries[i-1].decl.ID {
			return nil, fmt.Errorf("two declarations have the ID %s", e.decl.ID)
		}
		g.decls[i], std[i] = e.decl, e.std
		g.byID[e.decl.ID] = int32(i)
	}
	g.refs, g.dyn, g.iface, g.elems = make([][]int32, n), make([][]int32, n), make([][]int32, n), make([][]int32, n)
	g.declDigest, g.typeDigest = make([][sha256.Size]byte, n), make([][sha256.Size]byte, n)
	g.unknown = make([]uint64, (n+63)/64)
	for i, d := range g.decls {
		at := int32(i)
		g.declDigest[i] = digest(d.ID, d.Local)
		g.typeDigest[i] = digest(d.ID, d.MethodSet)
		for _, ref := range d.Refs {
			if j, ok := g.byID[ref]; ok {
				g.refs[i] = append(g.refs[i], j)
			} else if !std[i] {
				if _, seen := g.unresolved[at]; !seen {
					g.unresolved[at] = d.ID + " refers to " + ref + ", which no package of the binary declares"
				}
			}
		}
		if d.Unknown != "" || g.unresolved[at] != "" {
			set(g.unknown, at)
		}
		for _, name := range d.Dyn {
			g.dyn[i] = append(g.dyn[i], g.name(name))
		}
		g.iface[i] = g.resolve(d.Iface)
		g.elems[i] = g.resolve(d.Elems)
		for _, target := range d.Provides {
			if j, ok := g.byID[target]; ok {
				g.pushers[j] = append(g.pushers[j], at)
			}
		}
		if d.Recv != "" && d.Method != "" {
			if t, ok := g.byID[d.Recv]; ok {
				name := g.name(d.Method)
				g.methodsOfType[t] = append(g.methodsOfType[t], method{other: name, decl: at})
				g.methodsByName[name] = append(g.methodsByName[name], method{other: t, decl: at})
			}
		}
	}
	for _, id := range reflectMethods {
		if j, ok := g.byID[id]; ok {
			g.triggers[j] = true
		}
	}
	if hasReflect && (!g.has("reflect.(rtype).Method") || !g.has("reflect.(Value).Method")) && g.binaryUnknown == "" {
		g.binaryUnknown = "the walk does not know where this Go's reflect package calls methods"
	}
	isTest := map[string]bool{}
	for _, t := range tests {
		isTest[t] = true
	}
	for _, s := range sums {
		for _, id := range s.Init {
			g.roots = append(g.roots, g.byID[id])
		}
		if isTest[s.Path] {
			if s.TestMain != "" {
				g.roots = append(g.roots, g.byID[s.TestMain])
			}
			for _, t := range s.Tests {
				g.addTest(t, nil)
			}
		}
	}
	sort.Slice(g.tests, func(i, j int) bool { return g.tests[i].name < g.tests[j].name })
	g.init = initParts(sums, imports)
	return g, nil
}

func digest(id, value string) [sha256.Size]byte {
	return sha256.Sum256([]byte(id + "\x00" + value))
}

func (g *Graph) has(id string) bool {
	_, ok := g.byID[id]
	return ok
}

func (g *Graph) name(name string) int32 {
	if i, ok := g.names[name]; ok {
		return i
	}
	i := int32(len(g.exported))
	g.names[name] = i
	g.exported = append(g.exported, summary.Exported(name))
	return i
}

func (g *Graph) resolve(ids []string) []int32 {
	var out []int32
	for _, id := range ids {
		if j, ok := g.byID[id]; ok {
			out = append(out, j)
		}
	}
	return out
}

func (g *Graph) addTest(t summary.Test, ancestors []string) {
	var roots []int32
	for _, a := range ancestors {
		if j, ok := g.byID[a+summary.OwnSuffix]; ok {
			roots = append(roots, j)
		}
	}
	if j, ok := g.byID[t.ID]; ok {
		roots = append(roots, j)
	}
	g.tests = append(g.tests, testNode{name: t.Name, roots: roots})
	for _, sub := range t.Subtests {
		g.addTest(sub, append(append([]string(nil), ancestors...), t.ID))
	}
}

func initParts(sums []*summary.Summary, imports map[string][]string) []string {
	byPath := map[string]*summary.Summary{}
	var paths []string
	for _, s := range sums {
		byPath[s.Path] = s
		paths = append(paths, s.Path)
	}
	sort.Strings(paths)
	done := map[string]bool{}
	var out []string
	for len(done) < len(paths) {
		next := ""
		for _, p := range paths {
			if done[p] {
				continue
			}
			ready := true
			for _, imp := range imports[p] {
				if !done[imp] {
					ready = false
					break
				}
			}
			if ready {
				next = p
				break
			}
		}
		if next == "" {
			return append(out, "init cycle")
		}
		done[next] = true
		if s := byPath[next]; len(s.Init) > 0 {
			out = append(out, "init "+next+" "+strings.Join(s.Init, " "))
		}
	}
	return out
}

type walk struct {
	g       *Graph
	reached []uint64
	types   []uint64
	dyn     []uint64
	reflect bool
	queue   []int32
}

func set(b []uint64, i int32) bool {
	w, m := i/64, uint64(1)<<(i%64)
	if b[w]&m != 0 {
		return false
	}
	b[w] |= m
	return true
}

func isSet(b []uint64, i int32) bool {
	return b[i/64]&(uint64(1)<<(i%64)) != 0
}

func each(b []uint64, f func(int32)) {
	for wi, word := range b {
		for word != 0 {
			f(int32(wi*64 + bits.TrailingZeros64(word)))
			word &= word - 1
		}
	}
}

func (g *Graph) newWalk() *walk {
	words := (len(g.decls) + 63) / 64
	return &walk{g: g, reached: make([]uint64, words), types: make([]uint64, words), dyn: make([]uint64, (len(g.exported)+63)/64)}
}

func (w *walk) clone() *walk {
	return &walk{g: w.g, reached: append([]uint64(nil), w.reached...), types: append([]uint64(nil), w.types...),
		dyn: append([]uint64(nil), w.dyn...), reflect: w.reflect}
}

func (w *walk) reach(d int32) {
	if set(w.reached, d) {
		w.queue = append(w.queue, d)
	}
}

func (w *walk) run() {
	g := w.g
	for len(w.queue) > 0 {
		d := w.queue[len(w.queue)-1]
		w.queue = w.queue[:len(w.queue)-1]
		for _, r := range g.refs[d] {
			w.reach(r)
		}
		for _, p := range g.pushers[d] {
			w.reach(p)
		}
		for _, n := range g.dyn[d] {
			w.addDyn(n)
		}
		for _, t := range g.iface[d] {
			w.addType(t)
		}
		if g.triggers[d] && !w.reflect {
			w.reflect = true
			each(w.types, func(t int32) {
				for _, m := range g.methodsOfType[t] {
					if g.exported[m.other] {
						w.reach(m.decl)
					}
				}
			})
		}
	}
}

func (w *walk) addDyn(n int32) {
	if !set(w.dyn, n) {
		return
	}
	for _, m := range w.g.methodsByName[n] {
		if isSet(w.types, m.other) {
			w.reach(m.decl)
		}
	}
}

func (w *walk) addType(t int32) {
	if !set(w.types, t) {
		return
	}
	w.reach(t)
	for _, m := range w.g.methodsOfType[t] {
		if isSet(w.dyn, m.other) || (w.reflect && w.g.exported[m.other]) {
			w.reach(m.decl)
		}
	}
	for _, e := range w.g.elems[t] {
		w.addType(e)
	}
}

func (g *Graph) baseWalk() *walk {
	if g.base == nil {
		g.base = g.newWalk()
		for _, r := range g.roots {
			g.base.reach(r)
		}
		g.base.run()
	}
	return g.base
}

func (g *Graph) walkTest(node testNode) *walk {
	w := g.baseWalk().clone()
	for _, r := range node.roots {
		w.reach(r)
	}
	w.run()
	return w
}

func (g *Graph) unknownOf(node testNode, w *walk) string {
	if g.binaryUnknown != "" {
		return g.binaryUnknown
	}
	if len(node.roots) == 0 {
		return "no declaration holds the test " + node.name
	}
	for i, word := range w.reached {
		if hit := word & g.unknown[i]; hit != 0 {
			d := int32(i*64 + bits.TrailingZeros64(hit))
			if u := g.unresolved[d]; u != "" {
				return u
			}
			return g.decls[d].ID + ": " + g.decls[d].Unknown
		}
	}
	return ""
}

func keyHash(settings, init []string) hash.Hash {
	h := sha256.New()
	header := []string{KeyFormat, "settings"}
	header = append(header, settings...)
	header = append(header, "init")
	header = append(header, init...)
	h.Write([]byte(store.Key(header...)))
	return h
}

func (g *Graph) key(w *walk) string {
	h := keyHash(g.settings, g.init)
	h.Write([]byte("decls"))
	each(w.reached, func(d int32) { h.Write(g.declDigest[d][:]) })
	h.Write([]byte("types"))
	each(w.types, func(d int32) { h.Write(g.typeDigest[d][:]) })
	fmt.Fprintf(h, "reflect %t", w.reflect)
	return fmt.Sprintf("%x", h.Sum(nil))
}

// Keys returns the key of every test and subtest of the binary.
func (g *Graph) Keys() []TestKey {
	g.baseWalk()
	out := make([]TestKey, len(g.tests))
	next := make(chan int)
	var wg sync.WaitGroup
	for range runtime.GOMAXPROCS(0) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range next {
				t := g.tests[i]
				w := g.walkTest(t)
				out[i] = TestKey{Name: t.name, Reflect: w.reflect}
				if u := g.unknownOf(t, w); u != "" {
					out[i].Unknown = u
				} else {
					out[i].Key = g.key(w)
				}
			}
		}()
	}
	for i := range g.tests {
		next <- i
	}
	close(next)
	wg.Wait()
	return out
}

// Parts is what a test's key is made of: the build settings and module versions of the binary,
// the order in which its packages initialize, each declaration the test reaches with the hash of
// its syntax, each type whose values reach an interface with the hash of its method set, and
// whether the test reaches a call of a method chosen by reflection. Unknown says why the test has
// no key.
type Parts struct {
	Settings []string
	Init     []string
	Decls    map[string]string
	Types    map[string]string
	Reflect  bool
	Unknown  string
}

// Key hashes p as Graph.Keys does, or returns "" for parts with Unknown set.
func (p *Parts) Key() string {
	if p.Unknown != "" {
		return ""
	}
	h := keyHash(p.Settings, p.Init)
	h.Write([]byte("decls"))
	for _, id := range sortedKeys(p.Decls) {
		d := digest(id, p.Decls[id])
		h.Write(d[:])
	}
	h.Write([]byte("types"))
	for _, id := range sortedKeys(p.Types) {
		d := digest(id, p.Types[id])
		h.Write(d[:])
	}
	fmt.Fprintf(h, "reflect %t", p.Reflect)
	return fmt.Sprintf("%x", h.Sum(nil))
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Parts returns the parts of the named test's key, or nil when the binary has no such test.
func (g *Graph) Parts(name string) *Parts {
	for _, t := range g.tests {
		if t.name != name {
			continue
		}
		w := g.walkTest(t)
		p := &Parts{Settings: g.settings, Init: g.init, Decls: map[string]string{}, Types: map[string]string{}, Reflect: w.reflect, Unknown: g.unknownOf(t, w)}
		each(w.reached, func(d int32) { p.Decls[g.decls[d].ID] = g.decls[d].Local })
		each(w.types, func(d int32) { p.Types[g.decls[d].ID] = g.decls[d].MethodSet })
		return p
	}
	return nil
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
			d := g.decls[m]
			parts = append(parts, "member "+d.ID+" "+d.Local)
			for _, ref := range d.Refs {
				if j, ok := g.byID[ref]; !ok {
					parts = append(parts, "unresolved "+ref)
				} else if !in[j] {
					parts = append(parts, "ref "+ref+" "+keys[j])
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
