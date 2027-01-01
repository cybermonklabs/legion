package keys

import (
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"slices"

	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/internal/store"
)

// The tests here ask of each edit which tests of a binary it can change. For that they give each test a key, of all that it reaches by
// mention. No program uses such a key: a test is kept by what ran in its process.

const keyFormat = "testkeys/test-key/v5"

// testKey is the key of one test, or Unknown says why there is none.
type testKey struct{ Name, Key, Unknown string }

type testNode struct {
	name  string
	roots []int32
}

// testsOf lists the tests of a binary. The package under test and its external test package can both have one of a name.
func testsOf(res *Result) (out []testNode) {
	for _, s := range res.Summaries {
		for _, name := range s.Tests {
			root := res.Graph.byID[s.Path+"."+name]
			if i := slices.IndexFunc(out, func(t testNode) bool { return t.name == name }); i >= 0 {
				out[i].roots = append(out[i].roots, root)
			} else {
				out = append(out, testNode{name: name, roots: []int32{root}})
			}
		}
	}
	return out
}

func (g *Graph) reach(t testNode) bitset {
	reached := slices.Clone(g.base)
	g.walk(reached, g.refs, t.roots...)
	return reached
}

// testKeys gives the key of every test of the binary.
func testKeys(res *Result) []testKey {
	g, tests := res.Graph, testsOf(res)
	digests := make([][sha256.Size]byte, len(g.decls))
	for i, d := range g.decls {
		digests[i] = sha256.Sum256([]byte(store.Key(d.ID, d.Local)))
	}
	header := append([]string{keyFormat, "settings"}, g.settings...)
	header = append(append(header, "init"), g.order...)
	h := sha256.New()
	h.Write([]byte(store.Key(header...)))
	g.base.each(func(d int32) { h.Write(digests[d][:]) })
	common := h.Sum(nil)
	out := make([]testKey, len(tests))
	for i, test := range tests {
		out[i] = testKey{Name: test.name, Unknown: g.unknown}
		if g.unknown != "" {
			continue
		}
		h := sha256.New()
		h.Write(common)
		g.reach(test).each(func(d int32) {
			if !g.base.has(d) {
				h.Write(digests[d][:])
			}
		})
		out[i].Key = hex.EncodeToString(h.Sum(nil))
	}
	return out
}

// parts is what a test's key is made of: the build settings and module versions of the binary, the
// order in which its packages initialize, and each declaration the test reaches with the hash of
// its source. Unknown says why it has no key.
type parts struct {
	Settings []string
	Init     []string
	Decls    map[string]string
	Unknown  string
}

// partsOf gives the parts of the named test's key, or nil when the binary has no such test.
func partsOf(res *Result, name string) *parts {
	g, tests := res.Graph, testsOf(res)
	i := slices.IndexFunc(tests, func(t testNode) bool { return t.name == name })
	if i < 0 {
		return nil
	}
	p := &parts{Settings: g.settings, Init: g.order, Decls: map[string]string{}, Unknown: g.unknown}
	g.reach(tests[i]).each(func(d int32) { p.Decls[g.decls[d].ID] = g.decls[d].Local })
	return p
}

// declKeys gives the content key of each declaration: the hash of its syntax with the keys of
// the declarations it references. Declarations that reference each other share one key.
func (g *Graph) declKeys() map[string]string {
	keys := g.closedKeys("decl-key/v1", func(i int32) string { return g.decls[i].Local }, g.refs)
	out := make(map[string]string, len(g.decls))
	for i, d := range g.decls {
		out[d.ID] = keys[i]
	}
	return out
}

// change is one difference between the parts of two keys of a test. Kind is "setting", "init",
// "added", "removed" or "changed" (a declaration's source), or "unknown"; What names the setting,
// line or declaration, or gives the reason.
type change struct {
	Kind string
	What string
}

// diff lists what differs from before to after.
func diff(before, after *parts) []change {
	var out []change
	for _, reason := range []string{before.Unknown, after.Unknown} {
		if before.Unknown != after.Unknown && reason != "" {
			out = append(out, change{"unknown", reason})
		}
	}
	out = append(out, lineChanges("setting", before.Settings, after.Settings)...)
	if !slices.Equal(before.Init, after.Init) {
		out = append(out, lineChanges("init", before.Init, after.Init)...)
	}
	for _, id := range union(before.Decls, after.Decls) {
		b, inBefore := before.Decls[id]
		a, inAfter := after.Decls[id]
		switch {
		case !inBefore:
			out = append(out, change{"added", id})
		case !inAfter:
			out = append(out, change{"removed", id})
		case a != b:
			out = append(out, change{"changed", id})
		}
	}
	return out
}

func lineChanges(kind string, before, after []string) []change {
	in := func(list []string, s string) bool { return slices.Contains(list, s) }
	var out []change
	for _, s := range before {
		if !in(after, s) {
			out = append(out, change{kind, "- " + s})
		}
	}
	for _, s := range after {
		if !in(before, s) {
			out = append(out, change{kind, "+ " + s})
		}
	}
	if len(out) == 0 && !slices.Equal(before, after) {
		out = append(out, change{kind, "order"})
	}
	return out
}

func union(a, b map[string]string) []string {
	all := maps.Clone(a)
	maps.Copy(all, b)
	return slices.Sorted(maps.Keys(all))
}
