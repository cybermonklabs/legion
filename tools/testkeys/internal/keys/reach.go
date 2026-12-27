package keys

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"math/bits"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"

	"github.com/sjawhar/legion/tools/testkeys/internal/store"
	"github.com/sjawhar/legion/tools/testkeys/internal/summary"
)

// KeyFormat names how a test key is made. A change to what the parts of a key are or how they are
// hashed bumps it. A walk that only puts other declarations in a key does not: a key is the hash of
// the declarations it holds, each by its source (summary.Decl.Local), so a key that two versions of
// the walk both make holds the same code, and a result kept under it is a result of that code.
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
// a subtest leaves its state to the tests after it as its parent does. refused holds, by the name
// that the source gives it, each constant-named subtest that has no key, and walked the scopes that
// the walk over the registrations read. paths are the packages of decls, and packages those that
// hold the binary's tests.
type Graph struct {
	decls    []*summary.Decl
	paths    []string
	packages []string
	byID     map[string]int32
	refs     [][]int32
	writes   [][]int32
	tests    []testNode
	subs     []testNode
	subIndex map[string]int
	refused  map[string][]refusal
	walked   map[int32]bool
	// registrars is what leads gives, and registrar why another module can register a subtest with
	// any test of the binary.
	registrars map[int32]string
	registrar  string
	settings   []string
	order      []string
	base       bitset
	unknown    string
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
	g := &Graph{byID: map[string]int32{}, packages: tests, subIndex: map[string]int{}, refused: map[string][]refusal{}, walked: map[int32]bool{}, settings: settings, unknown: unknown}
	byPath, path := map[string]*summary.Summary{}, map[*summary.Decl]string{}
	for _, s := range sums {
		byPath[s.Path] = s
		g.registrar = cmp.Or(g.registrar, s.Registrar)
		if s.Unknown != "" && g.unknown == "" {
			g.unknown = s.Unknown
		}
		for i := range s.Decls {
			g.decls = append(g.decls, &s.Decls[i])
			path[&s.Decls[i]] = s.Path
		}
	}
	sort.Slice(g.decls, func(i, j int) bool { return g.decls[i].ID < g.decls[j].ID })
	for i, d := range g.decls {
		if _, twice := g.byID[d.ID]; twice {
			return nil, fmt.Errorf("two declarations have the ID %s", d.ID)
		}
		g.byID[d.ID] = int32(i)
		g.paths = append(g.paths, path[d])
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
		if s := byPath[path]; s == nil {
			return nil, fmt.Errorf("the binary has no summary of its test package %s", path)
		} else if main, ok := g.byID[s.TestMain]; ok {
			g.walk(g.base, g.refs, main)
		}
	}
	g.registrars = g.leads()
	g.base.each(func(d int32) { g.registrar = cmp.Or(g.registrar, g.registrars[d]) })
	// Several packages of a binary may hold a test of one name, as a package and its external test
	// package do. testing runs each of them under that name and numbers the names below them
	// against each other, so the walk reads them as one.
	registered := map[string][]registration{}
	for _, path := range tests {
		s := byPath[path]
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
			registered[name] = append(registered[name], registration{scope: g.scope(path+"."+name, root, g.decls[root].Scope), stack: []int32{root}})
		}
	}
	for _, t := range g.tests {
		regs, _, open := g.gather(registered[t.name])
		g.names(t.name, regs, open)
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

// Keys returns the key of every test and named subtest of the binary, and then each constant name
// that the source gives a subtest and that has no key, with the reason why.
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
	for _, name := range slices.Sorted(maps.Keys(g.refused)) {
		var places []refusal
		for _, r := range g.refused[name] {
			if !slices.ContainsFunc(places, func(p refusal) bool { return p.at == r.at }) {
				places = append(places, r)
			}
		}
		_, keyed := g.subIndex[name]
		if !keyed && len(places) == 1 {
			out = append(out, TestKey{Name: name, Unknown: cmp.Or(g.unknown, places[0].why)})
			continue
		}
		// The source does not say which name testing gives each place beside the others, so each
		// stands under its place, and one line never stands for two places.
		also := ", and " + name + " is the name of others as well"
		if keyed {
			also = ", and " + name + " is the key of others"
		}
		for _, r := range places {
			out = append(out, TestKey{Name: r.at, Unknown: cmp.Or(g.unknown, r.why+also)})
		}
	}
	return append(out, g.unnamed()...)
}

// NoTest begins the name that stands for a subtest whose name in a run the source does not say. No
// test has such a name.
const NoTest = "?"

// place is the name that stands for the registration of a constant name on a line of the file that
// holds a declaration, or a scope in it.
func (g *Graph) place(id string, line int, name string) string {
	around, _, _ := strings.Cut(id, "#run#")
	i := g.byID[around]
	return fmt.Sprintf("%s%s/%s:%d/%s", NoTest, g.paths[i], g.decls[i].File, line, rewriteSubtestName(name))
}

// unnamed lists the constant names that the source gives subtests without saying which test
// registers them, in the packages that hold the binary's tests and in each other declaration that
// a test reaches. The name that testing gives such a subtest is not known, so each stands under the
// place of its registration.
func (g *Graph) unnamed() []TestKey {
	reached := slices.Clone(g.base)
	for _, t := range g.tests {
		g.walk(reached, g.refs, t.roots...)
	}
	var out []TestKey
	for i, d := range g.decls {
		path := g.paths[i]
		if !reached.has(int32(i)) && !slices.Contains(g.packages, path) {
			continue
		}
		add := func(name string, line int, why string) {
			out = append(out, TestKey{Name: g.place(d.ID, line, name), Unknown: cmp.Or(g.unknown, why)})
		}
		for _, s := range d.Sites {
			add(s.Name, s.Line, s.Refused)
		}
		if g.walked[int32(i)] {
			continue
		}
		var each func(items []summary.Item)
		each = func(items []summary.Item) {
			for _, item := range items {
				if item.Call == "" {
					add(item.Name, item.Line, d.ID+" registers it, and the source does not say which test calls that")
				}
				each(item.Items)
			}
		}
		each(d.Items)
	}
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

// Parts returns the parts of the named test's key, or nil when the binary has no such test, or it
// is a subtest without a key of its own.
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

// leads says, for each node whose code or whose reach has a use of another module's code that can
// register a subtest, which use that is.
func (g *Graph) leads() map[int32]string {
	leads := map[int32]string{}
	var queue []int32
	for i, d := range g.decls {
		if d.Registrar != "" {
			leads[int32(i)] = "code that runs beside it " + d.Registrar
			queue = append(queue, int32(i))
		}
	}
	if len(queue) == 0 {
		return leads
	}
	users := make([][]int32, len(g.decls))
	for i, refs := range g.refs {
		for _, ref := range refs {
			users[ref] = append(users[ref], int32(i))
		}
	}
	for len(queue) > 0 {
		d := queue[0]
		queue = queue[1:]
		for _, user := range users[d] {
			if _, seen := leads[user]; !seen {
				leads[user] = leads[d]
				queue = append(queue, user)
			}
		}
	}
	return leads
}

// subtestScope is one body that registers subtests, as the walk over the registrations reads it:
// node holds the body whole, and self holds it without the closures it registers and is -1 where
// it registers none. Both are -1 for the body of a closure that has no node of its own, because its
// subtest has no key.
type subtestScope struct {
	id   string
	node int32
	self int32
	summary.Scope
}

func (g *Graph) scope(id string, node int32, registers summary.Scope) subtestScope {
	sc := subtestScope{id: id, node: node, self: -1, Scope: registers}
	if i, ok := g.byID[id+"#self"]; ok {
		sc.self = i
	}
	return sc
}

// registrarBeside is why another module can register a subtest beside those of a scope: code that
// runs for the scope leads to such code. The scope's own code mentions the functions that get its
// test. The closure of a subtest is no such code where nothing else of the scope can see that
// closure, since it has a test of its own, unless the test of the scope escapes to where it can.
func (g *Graph) registrarBeside(sc subtestScope) string {
	why := g.registrar
	if node := sc.runs(); node >= 0 && why == "" {
		why = g.registrars[node]
	}
	for _, item := range sc.Items {
		if node, ok := g.byID[item.Sub]; ok && sc.Escaping && why == "" {
			why = g.registrars[node]
		}
	}
	return why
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
// its code wrote was the empty one, why it has no key if it has none, whether the code can make it
// any number of times, the name that stands for its place in the source, the nodes whose code runs
// for it, the self node of the scope that registers it and the declarations the walk expanded to
// reach it. A name that holds a slash makes the same full name as a nesting of that depth, so a
// space reads one segment of it and what is left waits for the space of that segment.
type registration struct {
	name      string
	empty     bool
	why       string
	many      bool
	at        string
	inherited []int32
	owner     int32
	scope     subtestScope
	stack     []int32
}

// names gives each name of one name space a test of its own, and walks what the closures of that
// name register under it. parent is the name the space runs under and regs the registrations that
// land in it. open says that code that runs for the space can register names that regs do not
// list.
//
// testing numbers the registrations that make one full name, whatever path makes it (unique in
// src/testing/match.go counts by the whole name), so a registration whose name holds a slash
// joins the space of its first segment, where it meets what the closures of that segment
// register. Which closure runs under which of the names turns on the order in which the code
// registers them, so each name holds the closures of all of them. Where that order also decides
// which names there are, the registrations have no key (numberedByOrder).
//
// testing counts every registration, whether it has a key or not, so this does too. A
// registration without a key gives no name its code as a closure of its own: its code is in the
// self node of the scope that registers it, which every name of the space holds, and that self
// node reaches the closure where the walk refused a key to what the summary keyed. What the
// source does not count, a loop or a name it does not list, costs the names it can push their key
// (numberedByOrder).
func (g *Graph) names(parent string, regs []registration, open bool) {
	var heads []string
	here, deeper := map[string][]registration{}, map[string][]registration{}
	for _, r := range regs {
		head, rest, cut := strings.Cut(r.name, "/")
		if len(here[head])+len(deeper[head]) == 0 {
			heads = append(heads, head)
		}
		if cut {
			r.name = rest
			deeper[head] = append(deeper[head], r)
		} else {
			here[head] = append(here[head], r)
		}
	}
	refused, made := numberedByOrder(parent, heads, here, open), map[string]bool{}
	for _, head := range heads {
		if len(here[head]) == 0 || refused[head] != "" {
			continue
		}
		for _, name := range uniqueSubtestNames(head, len(here[head]), here[head][0].empty) {
			made[name] = true
		}
	}
	for _, head := range heads {
		if why := refused[head]; why != "" {
			for _, r := range deeper[head] {
				r.name = head + "/" + r.name
				here[head] = append(here[head], r)
			}
			for _, r := range here[head] {
				g.join(r.owner, r.scope.node)
				r.why = cmp.Or(r.why, why)
				g.refuse(parent, r)
			}
			continue
		}
		if len(here[head]) > 0 {
			var roots []int32
			for _, r := range here[head] {
				if r.why != "" {
					g.join(r.owner, r.scope.node)
					g.record(parent, r)
					continue
				}
				roots = append(append(roots, r.inherited...), r.scope.node)
			}
			under, chain, inside := g.gather(here[head])
			for _, name := range uniqueSubtestNames(head, len(here[head]), here[head][0].empty) {
				if roots != nil {
					g.addSubtest(parent+"/"+name, roots)
				}
				g.names(parent+"/"+name, slices.Concat(under, inherit(deeper[name], chain)), open || inside)
			}
		}
		if !made[head] {
			g.names(parent+"/"+head, deeper[head], open)
		}
	}
}

// gather reads what the closures of one name register. Every one of them may run under that name,
// so each registration inherits the nodes of all of them, which gather gives back as well, for the
// registrations that reach the same space by another path. What a closure without a key registers
// has no key either. open says that one of the closures can register names that the list does not
// hold.
func (g *Graph) gather(here []registration) ([]registration, []int32, bool) {
	var regs []registration
	var chain []int32
	open := false
	for _, r := range here {
		into, from, o := g.collect(r.scope, r.stack)
		if r.why != "" {
			why := r.why
			if !strings.HasPrefix(why, aroundIt) {
				why = aroundIt + why
			}
			for i := range into {
				into[i].why = cmp.Or(into[i].why, why)
			}
		}
		regs = append(regs, into...)
		chain = append(append(chain, r.inherited...), from...)
		open = open || o
	}
	for i := range regs {
		regs[i].inherited = chain
	}
	return regs, chain, open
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
// for each of them. Where the test of the scope escapes, the scope's self node reaches all that
// the scope registers and each function it hands the test to, so those nodes are none of the
// functions' own. A call the walk does not expand, because it is already on the walk's stack,
// names nothing, and the self node holds what it registers instead. The flag it returns says that
// the scope can register names that the list does not hold: its test escapes, its code computes a
// name or hands the test to code whose registrations the walk does not read, or another module
// can register a subtest beside them.
func (g *Graph) collect(sc subtestScope, stack []int32) ([]registration, []int32, bool) {
	if sc.node >= 0 {
		g.walked[sc.node] = true
	}
	var regs []registration
	var chain []int32
	if node := sc.runs(); node >= 0 {
		chain = append(chain, node)
	}
	why := g.registrarBeside(sc)
	open := sc.Escaping || sc.Open || why != ""
	for _, item := range sc.Items {
		id := cmp.Or(item.Sub, item.Call)
		node, ok := g.byID[id]
		if !ok && id != "" {
			g.undeclared(sc.id, id)
			continue
		}
		if item.Call != "" {
			again := slices.Contains(stack, node)
			if item.Refused == "" && (sc.Escaping || again) {
				g.join(sc.self, node)
			}
			if again {
				open = true
				continue
			}
			into, from, o := g.collect(g.scope(id, node, g.decls[node].Scope), append(slices.Clone(stack), node))
			for i := range into {
				into[i].why = cmp.Or(into[i].why, item.Refused, why)
				into[i].many = into[i].many || item.Many
			}
			regs = append(regs, into...)
			if item.Refused == "" && !sc.Escaping {
				chain = append(chain, from...)
			}
			open = open || o
			continue
		}
		// The code of a closure that has no node is in this scope's own file.
		r := registration{name: rewriteSubtestName(item.Name), empty: item.Name == "", why: cmp.Or(item.Refused, why), many: item.Many,
			at: g.place(sc.id, item.Line, item.Name), owner: sc.self, stack: stack, scope: subtestScope{id: sc.id, node: -1, self: -1, Scope: item.Scope}}
		switch {
		case id == "":
		case g.decls[node].Kind == "sub":
			r.scope = g.scope(id, node, item.Scope)
			if sc.Escaping {
				g.join(sc.self, node)
			}
		case slices.Contains(stack, node):
			// What it registers is not read again, so it is no list of all of that.
			r.why = cmp.Or(r.why, "its body registers itself")
			r.scope.Open = true
		default:
			r.scope, r.stack = g.scope(id, node, g.decls[node].Scope), append(slices.Clone(stack), node)
		}
		regs = append(regs, r)
	}
	return regs, chain, open
}

const aroundIt = "the subtest around it has no key: "

// refusal is a registration that has no key: the name that stands for its place in the source, and
// why.
type refusal struct{ at, why string }

// record notes that a name that stands in the source has no key, with the reason why. Another
// registration of the same name can still have a key.
func (g *Graph) record(parent string, r registration) string {
	name := parent + "/" + r.name
	if r.empty {
		name += "#00"
	}
	g.refused[name] = append(g.refused[name], refusal{r.at, r.why})
	return name
}

// refuse gives a name that stands in the source no key, with the reason why, and every name that
// its code registers, where the source does not say which name testing gives it.
func (g *Graph) refuse(parent string, r registration) {
	name := g.record(parent, r)
	why := r.why
	if !strings.HasPrefix(why, aroundIt) {
		why = aroundIt + why
	}
	regs, _, _ := g.collect(r.scope, r.stack)
	for _, inner := range regs {
		inner.why = cmp.Or(inner.why, why)
		g.refuse(name, inner)
	}
}

// join makes a self node reach what its own source does not hold: a closure it registers, or a
// function it hands its *testing.T to whose registrations the walk does not name.
func (g *Graph) join(self, node int32) {
	if self >= 0 && node >= 0 && !slices.Contains(g.refs[self], node) {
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

// subtestNumber splits a name into the "#%02d" suffix that testing would read in it and the name
// before it, or gives back the name itself. It is a copy of parseSubtestNumber in
// src/testing/match.go of the Go distribution.
func subtestNumber(s string) (string, int) {
	i := strings.LastIndex(s, "#")
	if i < 0 {
		return s, 0
	}
	prefix, suffix := s[:i], s[i+1:]
	if len(suffix) < 2 || len(suffix) > 2 && suffix[0] == '0' {
		return s, 0
	}
	if suffix == "00" && !strings.HasSuffix(prefix, "/") {
		return s, 0
	}
	n, err := strconv.ParseInt(suffix, 10, 32)
	if err != nil || n < 0 {
		return s, 0
	}
	return prefix, int(n)
}

// numberedByOrder gives why testing can give a name of one space, of those in heads, no name of its
// own in every order of the registrations. here holds the registrations that end at each name of
// the space, and open says that code that runs for the space can register names that they do not
// list.
//
// unique in src/testing/match.go of the Go distribution numbers the registrations of one name from
// #01, or from #00 where the name is the empty one, and it passes over a number that a
// registration before took by its own text, as "a#01" does. A registration with such a text takes
// a further number itself where the numbering has already used its own. So a number that stands in
// a name counts only where more registrations than that make the name before it: the first has no
// number, so "before #4557" keeps its name beside up to 4557 of "before ". A name "a/" and an empty
// name below "a" make one full name as well, and the first of the two decides whether the numbers
// start at #00.
//
// Where a loop or a function literal registers the name, or the space is open, the source does not
// say how often testing numbers it, so every number that stands in a name beside it can count.
func numberedByOrder(parent string, heads []string, here map[string][]registration, open bool) map[string]string {
	type numbered struct {
		head string
		n    int
	}
	explicit := map[string][]numbered{}
	for _, head := range heads {
		if prefix, n := subtestNumber(parent + "/" + head); len(prefix) < len(parent)+1+len(head) {
			prefix = prefix[len(parent)+1:]
			explicit[prefix] = append(explicit[prefix], numbered{head, n})
		}
	}
	out, pushed := map[string]string{}, map[string]bool{}
	// A name is shorter than each that adds a number to it, so it is settled first.
	for _, name := range slices.SortedStableFunc(slices.Values(heads), func(x, y string) int { return cmp.Compare(len(x), len(y)) }) {
		regs := here[name]
		if len(regs) == 0 {
			continue
		}
		empty := slices.ContainsFunc(regs, func(r registration) bool { return r.empty })
		if empty && slices.ContainsFunc(regs, func(r registration) bool { return !r.empty }) {
			out[name] = byOrder
		}
		// The numbers that testing can try for the name are those from first to below top, and any
		// where the source does not count its registrations.
		first, top := 1, len(regs)
		if empty {
			first = 0
		}
		if pushed[name] {
			top++
		}
		uncounted := open || slices.ContainsFunc(regs, func(r registration) bool { return r.many })
		why := byOrder
		if uncounted {
			why = notCounted
		}
		reaches := func(n int) bool { return uncounted || n < top }
		numbers := slices.SortedFunc(slices.Values(explicit[name]), func(x, y numbered) int { return cmp.Compare(x.n, y.n) })
		for _, e := range numbers {
			if len(here[e.head]) == 0 || !reaches(e.n) {
				continue
			}
			out[e.head], pushed[e.head] = cmp.Or(out[e.head], why), true
			if e.n >= first {
				out[name] = cmp.Or(out[name], why)
				top++
			}
		}
		// A name that only begins the names of deeper registrations takes no number from this one,
		// but this one can take the number that it holds, and any one where the source does not
		// count it.
		for _, e := range numbers {
			if e.n >= first && reaches(e.n) && (out[name] != "" || uncounted) {
				out[name], out[e.head] = cmp.Or(out[name], why), cmp.Or(out[e.head], why)
			}
		}
	}
	return out
}

const (
	byOrder    = "testing numbers it by the order in which it and another name are registered"
	notCounted = "testing numbers it beside a registration that the source does not count: a loop or a function literal makes it, or code that the walk does not read"
)

// uniqueSubtestNames are the names testing gives k registrations of one name in one space, in
// the order they run: unique in src/testing/match.go of the Go distribution leaves the first as it
// is and numbers the rest, and numbers every one of them when the name its code wrote was the
// empty one. Which closure runs under which of them turns on the order in which the code
// registers them, which an if can change, so each name holds the closures of all of them.
func uniqueSubtestNames(name string, k int, empty bool) []string {
	out := make([]string, k)
	for i := range k {
		out[i] = name
		if i > 0 || empty {
			out[i] = fmt.Sprintf("%s#%02d", name, i)
		}
	}
	return out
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
