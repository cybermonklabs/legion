package keys

import (
	"maps"
	"slices"

	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/internal/store"
)

// The tests here ask of each edit which tests of a binary it can change. For that they give each test a key, of all that it reaches by
// mention. No program uses such a key: a test is kept by what ran in its process.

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

// reach lists what the test reaches by mention, and what runs before any test.
func reach(res *Result, uses []Use, t testNode) []int32 {
	from := slices.Clone(t.roots)
	for i, u := range uses {
		if u.Runs {
			from = append(from, int32(i))
		}
	}
	for _, s := range res.Summaries {
		if main, ok := res.Graph.byID[s.Path+".TestMain"]; ok {
			from = append(from, main)
		}
	}
	return Closure(uses, from...)
}

// keyOf hashes declarations with their source.
func keyOf(uses []Use, reached []int32, more ...string) string {
	for _, i := range reached {
		more = append(more, uses[i].ID, uses[i].Local)
	}
	return store.Key(more...)
}

// testKeys gives the key of every test of the binary.
func testKeys(res *Result) (out []testKey) {
	uses := res.Graph.Uses()
	for _, test := range testsOf(res) {
		if unknown := res.Graph.unknown; unknown != "" {
			out = append(out, testKey{Name: test.name, Unknown: unknown})
			continue
		}
		out = append(out, testKey{Name: test.name, Key: keyOf(uses, reach(res, uses, test), store.Key(res.Graph.settings...))})
	}
	return out
}

// parts is what a test's key is made of: the build settings and module versions of the binary, and each declaration the test reaches with
// the hash of its source. Unknown says why it has no key.
type parts struct {
	Settings []string
	Decls    map[string]string
	Unknown  string
}

// partsOf gives the parts of the named test's key, or nil when the binary has no such test.
func partsOf(res *Result, name string) *parts {
	tests, uses := testsOf(res), res.Graph.Uses()
	i := slices.IndexFunc(tests, func(t testNode) bool { return t.name == name })
	if i < 0 {
		return nil
	}
	p := &parts{Settings: res.Graph.settings, Decls: map[string]string{}, Unknown: res.Graph.unknown}
	for _, d := range reach(res, uses, tests[i]) {
		p.Decls[uses[d].ID] = uses[d].Local
	}
	return p
}

// declKeys gives the key of each declaration: the hash of its source and of all that it reaches.
func (g *Graph) declKeys() map[string]string {
	uses, out := g.Uses(), map[string]string{}
	for i, u := range uses {
		out[u.ID] = keyOf(uses, Closure(uses, int32(i)))
	}
	return out
}

// change is one difference between the parts of two keys of a test. Kind is "setting",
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
