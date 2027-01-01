package keys

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math/bits"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/internal/store"
	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/internal/summary"
)

// KeyFormat names how a test key is made. A change to the walk or to the parts of a key bumps it.
const KeyFormat = "testkeys/test-key/v5"

type testNode struct {
	name  string
	roots []int32
}

// Graph is the declarations of the repository's own packages in one test binary, resolved for
// walks. Declarations are numbered in the order of their IDs, so a walk lists what it reached in
// that order.
//
// tests are the binary's top-level tests and subs its constant-named subtests, each named as a go
// test run reports it. The report of tests that share state is over top-level tests alone, since
// a subtest leaves its state to the tests after it as its parent does.
type Graph struct {
	decls    []*summary.Decl
	byID     map[string]int32
	pathOf   map[string]string
	refs     [][]int32
	writes   [][]int32
	tests    []testNode
	subs     []testNode
	subIndex map[string]int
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
// packages that hold its tests. unknown, when set, says why no test has a key, for a reason that
// no summary gives.
func NewGraph(sums []*summary.Summary, settings []string, pkgs []Package, tests []string, unknown string) (*Graph, error) {
	g := &Graph{byID: map[string]int32{}, pathOf: map[string]string{}, subIndex: map[string]int{}, settings: settings, unknown: unknown}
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
	// Several packages of a binary may hold a test of one name, as a package and its external test
	// package do. testing runs each of them under that name and numbers the names below them
	// against each other, so the walk reads them as one.
	registered := map[string][]registration{}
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
			// Every test of the name joins the space below it, also one whose registrations the
			// walk cannot name: testing numbers the names of all of them against each other, and
			// the code of each runs for whichever name it takes.
			d := g.decls[root]
			registered[name] = append(registered[name],
				registration{scope: g.scope(path+"."+name, root, d.Items, d.Escaping), stack: []int32{root}})
		}
	}
	for _, t := range g.tests {
		regs, _ := g.gather(registered[t.name])
		g.names(t.name, regs)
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

func (g *Graph) reach(t testNode) bitset {
	reached := slices.Clone(g.base)
	g.walk(reached, g.refs, t.roots...)
	return reached
}

// Keys returns the key of every test and named subtest of the binary.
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
	all := append(slices.Clone(g.tests), g.subs...)
	out := make([]TestKey, len(all))
	g.each(len(all), func(i int) {
		out[i] = TestKey{Name: all[i].name, Unknown: g.unknown}
		if g.unknown != "" {
			return
		}
		h := sha256.New()
		h.Write(common)
		g.reach(all[i]).each(func(d int32) {
			if !g.base.has(d) {
				h.Write(digests[d][:])
			}
		})
		out[i].Key = hex.EncodeToString(h.Sum(nil))
	})
	return out
}

// forTests runs f for each top-level test of the binary, by its index in g.tests.
func (g *Graph) forTests(f func(i int)) { g.each(len(g.tests), f) }

func (g *Graph) each(n int, f func(i int)) {
	next := make(chan int)
	var wg sync.WaitGroup
	for range runtime.GOMAXPROCS(0) {
		wg.Go(func() {
			for i := range next {
				f(i)
			}
		})
	}
	for i := range n {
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
	node, ok := g.test(name)
	if !ok {
		return nil
	}
	p := &Parts{Settings: g.settings, Init: g.order, Decls: map[string]string{}, Unknown: g.unknown}
	g.reach(node).each(func(d int32) { p.Decls[g.decls[d].ID] = g.decls[d].Local })
	return p
}

func (g *Graph) test(name string) (testNode, bool) {
	if i := slices.IndexFunc(g.tests, func(t testNode) bool { return t.name == name }); i >= 0 {
		return g.tests[i], true
	}
	if i, ok := g.subIndex[name]; ok {
		return g.subs[i], true
	}
	return testNode{}, false
}

// Decl returns the declaration of an ID, or nil.
func (g *Graph) Decl(id string) *summary.Decl {
	if i, ok := g.byID[id]; ok {
		return g.decls[i]
	}
	return nil
}

// subtestScope is one body that registers subtests, as the walk over the registrations reads it:
// node holds the body whole, self holds it without the closures it registers and is -1 where it
// registers none, items are its registrations and esc says that its *testing.T reaches code the
// summary cannot follow.
type subtestScope struct {
	id    string
	node  int32
	self  int32
	items []summary.Item
	esc   bool
}

func (g *Graph) scope(id string, node int32, items []summary.Item, esc bool) subtestScope {
	self := int32(-1)
	if i, ok := g.byID[id+"#self"]; ok {
		self = i
	}
	return subtestScope{id: id, node: node, self: self, items: items, esc: esc}
}

// runs is the node whose code runs for each subtest the scope registers: the self node, and where
// the scope registers no closure of its own the node that holds it whole, since that node is then
// the same code.
func (sc subtestScope) runs() int32 {
	if sc.self >= 0 {
		return sc.self
	}
	return sc.node
}

// registration is one constant-named subtest: the name it is still to be given, whether the name
// its code wrote was the empty one, the nodes whose code runs for it, the self node of the scope
// that registers it and the declarations the walk expanded to reach it. A name that holds a slash
// makes the same full name as a nesting of that depth, so a space reads one segment of it and
// what is left waits for the space of that segment.
type registration struct {
	name      string
	empty     bool
	inherited []int32
	owner     int32
	scope     subtestScope
	stack     []int32
}

// names gives each name of one name space a test of its own, and walks what the closures of that
// name register under it. parent is the name the space runs under and regs the registrations that
// land in it.
//
// testing numbers the registrations that make one full name, whatever path makes it (unique in
// src/testing/match.go counts by the whole name), so a registration whose name holds a slash
// joins the space of its first segment, where it meets what the closures of that segment
// register. Which closure runs under which of the names turns on the order in which the code
// registers them, so each name holds the closures of all of them.
func (g *Graph) names(parent string, regs []registration) {
	if len(regs) == 0 {
		return
	}
	var order []string
	spaces := map[string][]registration{}
	for _, r := range regs {
		head, _, _ := strings.Cut(r.name, "/")
		if _, seen := spaces[head]; !seen {
			order = append(order, head)
		}
		spaces[head] = append(spaces[head], r)
	}
	for _, head := range order {
		if base := parent + "/" + head; subtestNumbered(base) != base {
			g.escape(regs)
			return
		}
	}
	for _, head := range order {
		base := parent + "/" + head
		var here, deeper []registration
		for _, r := range spaces[head] {
			if _, rest, cut := strings.Cut(r.name, "/"); cut {
				r.name = rest
				deeper = append(deeper, r)
				continue
			}
			here = append(here, r)
		}
		// testing leaves the first registration of a name unnumbered unless the name its code
		// wrote was the empty one, which it numbers from #00. Registrations that make one name
		// and disagree there take their names from the order in which they run, which the source
		// does not say, so the space gets no name at all.
		empty := len(here) > 0 && here[0].empty
		for _, r := range here {
			if r.empty != empty {
				g.escape(regs)
				return
			}
		}
		var roots []int32
		for _, r := range here {
			roots = append(append(roots, r.inherited...), r.scope.node)
		}
		under, chain := g.gather(here)
		named := false
		for _, full := range uniqueSubtestNames(parent, head, len(here), empty) {
			g.addSubtest(full, roots)
			kids := under
			if full == base {
				named, kids = true, slices.Concat(under, inherit(deeper, chain))
			}
			g.names(full, kids)
		}
		if !named {
			g.names(base, deeper)
		}
	}
}

// gather reads what the closures of one name register. Every one of them may run under that name,
// so each registration inherits the nodes of all of them, which gather gives back as well, for the
// registrations that reach the same space by another path.
func (g *Graph) gather(here []registration) ([]registration, []int32) {
	var regs []registration
	var chain []int32
	for _, r := range here {
		into, from := g.collect(r.scope, r.stack)
		regs = append(regs, into...)
		chain = append(append(chain, r.inherited...), from...)
	}
	for i := range regs {
		regs[i].inherited = chain
	}
	return regs, chain
}

// inherit gives registrations that descend into a name space the nodes whose code runs for it. A
// registration whose name holds a slash is written outside that space, so the nodes of its own
// level are not those of the space its name reaches.
func inherit(regs []registration, chain []int32) []registration {
	if len(chain) == 0 {
		return regs
	}
	out := make([]registration, len(regs))
	for i, r := range regs {
		r.inherited = slices.Concat(chain, r.inherited)
		out[i] = r
	}
	return out
}

// collect reads the registrations of one scope: those it makes itself and those the functions it
// hands its *testing.T to make for it. The nodes it returns beside them are those whose code runs
// for each of them. A scope whose *testing.T escapes registers no name, and a call the walk does
// not expand, because it is already on the walk's stack, names nothing either: the self node of
// such a scope keeps what it registers instead, which is in the key of each name that reaches it.
func (g *Graph) collect(sc subtestScope, stack []int32) ([]registration, []int32) {
	var regs []registration
	chain := []int32{sc.runs()}
	for _, item := range sc.items {
		id := cmp.Or(item.Sub, item.Call)
		node, ok := g.byID[id]
		if !ok {
			g.undeclared(sc.id, id)
			continue
		}
		if item.Call == "" {
			if sc.esc {
				g.join(sc.self, node)
				continue
			}
			regs = append(regs, registration{name: rewriteSubtestName(item.Name), empty: item.Name == "",
				owner: sc.self, stack: stack, scope: g.scope(id, node, item.Items, item.Escaping)})
			continue
		}
		if sc.esc || slices.Contains(stack, node) {
			g.join(sc.self, node)
			continue
		}
		d := g.decls[node]
		into, from := g.collect(g.scope(id, node, d.Items, d.Escaping), append(slices.Clone(stack), node))
		regs, chain = append(regs, into...), append(chain, from...)
	}
	return regs, chain
}

// escape leaves a name space without names, and keeps each closure of it in the key of every name
// that reaches the scope which registers it.
func (g *Graph) escape(regs []registration) {
	for _, r := range regs {
		g.join(r.owner, r.scope.node)
	}
}

// join makes a self node reach what its own source does not hold: a closure it registers, or a
// function it hands its *testing.T to whose registrations the walk does not name.
func (g *Graph) join(self, node int32) {
	if self >= 0 && !slices.Contains(g.refs[self], node) {
		g.refs[self] = append(g.refs[self], node)
	}
}

func (g *Graph) undeclared(id, missing string) {
	if g.unknown == "" {
		g.unknown = id + " registers " + missing + ", which no package of the binary declares"
	}
}

// addSubtest gives a subtest the nodes whose code runs for it. Several packages of one binary may
// hold a test of one name, as a package and its external test package do, and then the name
// covers both.
func (g *Graph) addSubtest(name string, roots []int32) {
	roots = slices.Compact(slices.Sorted(slices.Values(roots)))
	if i, ok := g.subIndex[name]; ok {
		g.subs[i].roots = append(g.subs[i].roots, roots...)
		return
	}
	g.subIndex[name] = len(g.subs)
	g.subs = append(g.subs, testNode{name: name, roots: roots})
}

// rewriteSubtestName is the name testing gives a subtest registered under a name: a space becomes
// an underscore and a character that is not printable its quoted form. It is a copy of rewrite in
// src/testing/match.go of the Go distribution, which testing applies to every name given to Run.
func rewriteSubtestName(s string) string {
	var b []byte
	for _, r := range s {
		switch {
		case isSubtestSpace(r):
			b = append(b, '_')
		case !strconv.IsPrint(r):
			quoted := strconv.QuoteRune(r)
			b = append(b, quoted[1:len(quoted)-1]...)
		default:
			b = append(b, string(r)...)
		}
	}
	return string(b)
}

// isSubtestSpace is a copy of isSpace in src/testing/match.go of the Go distribution, which is not
// Unicode's Z class.
func isSubtestSpace(r rune) bool {
	if r < 0x2000 {
		switch r {
		case '\t', '\n', '\v', '\f', '\r', ' ', 0x85, 0xA0, 0x1680:
			return true
		}
		return false
	}
	if r <= 0x200a {
		return true
	}
	switch r {
	case 0x2028, 0x2029, 0x202f, 0x205f, 0x3000:
		return true
	}
	return false
}

// subtestNumbered is the name without the "#%02d" suffix that testing would read in it, a copy of
// parseSubtestNumber in src/testing/match.go of the Go distribution. A name of that shape makes
// the name testing gives each of its siblings turn on the order in which they run, so the walk
// gives no name under such a parent.
func subtestNumbered(s string) string {
	i := strings.LastIndex(s, "#")
	if i < 0 {
		return s
	}
	prefix, suffix := s[:i], s[i+1:]
	if len(suffix) < 2 || len(suffix) > 2 && suffix[0] == '0' {
		return s
	}
	if suffix == "00" && !strings.HasSuffix(prefix, "/") {
		return s
	}
	if n, err := strconv.ParseInt(suffix, 10, 32); err != nil || n < 0 {
		return s
	}
	return prefix
}

// uniqueSubtestNames are the names testing gives k registrations of one name under one parent, in
// the order they run: unique in src/testing/match.go of the Go distribution leaves the first as it
// is and numbers the rest, and numbers every one of them when the name its code wrote was the
// empty one. Which closure runs under which of them turns on the order in which the code
// registers them, which an if can change, so each name holds the closures of all of them.
func uniqueSubtestNames(parent, name string, k int, empty bool) []string {
	base := parent + "/" + name
	out := make([]string, k)
	for i := range k {
		out[i] = base
		if i > 0 || empty {
			out[i] = fmt.Sprintf("%s#%02d", base, i)
		}
	}
	return out
}

// DeclKeys returns the content key of each declaration: the hash of its syntax with the keys of
// the declarations it references. Declarations that reference each other share one key.
func (g *Graph) DeclKeys() map[string]string {
	keys := g.closedKeys("decl-key/v1", func(i int32) string { return g.decls[i].Local }, g.refs)
	out := make(map[string]string, len(g.decls))
	for i, d := range g.decls {
		out[d.ID] = keys[i]
	}
	return out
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
