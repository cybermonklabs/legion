package keys

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/testkeys/internal/summary"
)

// registered is one registration of a constant name, with the names its closure registers.
type registered struct {
	Name  string
	Inner []string
}

// ordersIn names the environment variable that makes this binary name the orders of a directory.
const ordersIn = "TESTKEYS_ORDERS"

// nameOrders makes the registrations of each order in the file orders.json of dir with testing
// itself, each order under a parent of its own, and writes to names.json the names that testing
// gave each registration: its own, and then those of what its closure registers.
func nameOrders(t *testing.T, dir string) {
	raw, err := os.ReadFile(filepath.Join(dir, "orders.json"))
	if err != nil {
		t.Fatal(err)
	}
	var all [][]registered
	if err := json.Unmarshal(raw, &all); err != nil {
		t.Fatal(err)
	}
	out := make([][][]string, len(all))
	for i, order := range all {
		t.Run("order", func(t *testing.T) {
			under := t.Name() + "/"
			for _, r := range order {
				t.Run(r.Name, func(t *testing.T) {
					names := []string{strings.TrimPrefix(t.Name(), under)}
					for _, name := range r.Inner {
						t.Run(name, func(t *testing.T) { names = append(names, strings.TrimPrefix(t.Name(), under)) })
					}
					out[i] = append(out[i], names)
				})
			}
		})
	}
	if raw, err = json.Marshal(out); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "names.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
}

// graphOf is the graph of one test, TestX, that makes these registrations. The closure of the
// i-th has the ID run<i>, and the j-th that it registers run<i>.<j>.
func graphOf(t *testing.T, regs []registered) *Graph {
	t.Helper()
	root := summary.Decl{ID: "p.TestX", Kind: "func", Local: "root"}
	decls := []summary.Decl{{ID: "p.TestX#self", Kind: "self", Local: "self"}}
	for i, r := range regs {
		id := "run" + strconv.Itoa(i)
		item := summary.Item{Sub: id, Name: r.Name}
		decls = append(decls, summary.Decl{ID: id, Kind: "sub", Local: id})
		for j, name := range r.Inner {
			inner := id + "." + strconv.Itoa(j)
			item.Items = append(item.Items, summary.Item{Sub: inner, Name: name})
			decls = append(decls, summary.Decl{ID: inner, Kind: "sub", Local: inner})
		}
		if len(r.Inner) > 0 {
			decls = append(decls, summary.Decl{ID: id + "#self", Kind: "self", Local: id + "#self"})
		}
		root.Items = append(root.Items, item)
	}
	g, err := NewGraph([]*summary.Summary{{Path: "p", Decls: append(decls, root), Tests: []string{"TestX"}}}, nil, nil, []string{"p"}, "")
	if err != nil {
		t.Fatal(err)
	}
	return g
}

// choices are the selections of n of these, each as often as it likes, in the order of the list.
func choices(from []registered, n int) [][]registered {
	if n == 0 {
		return [][]registered{nil}
	}
	var out [][]registered
	for i, r := range from {
		for _, rest := range choices(from[i:], n-1) {
			out = append(out, append([]registered{r}, rest...))
		}
	}
	return out
}

func permutations(n int) [][]int {
	if n == 0 {
		return [][]int{nil}
	}
	var out [][]int
	for _, p := range permutations(n - 1) {
		for at := range n {
			out = append(out, slices.Insert(slices.Clone(p), at, n-1))
		}
	}
	return out
}

// A name has a key only where testing can give it to a registration, and its key holds each closure
// that can run under it. A name written in the source has a key where testing makes the same of it
// whichever way the code orders the registrations, and none where that order decides it. testing
// itself is the judge: a test runs every order of these registrations and says which name each got.
func TestTheNamesWithAKeyAreThoseThatTestingGives(t *testing.T) {
	if dir := os.Getenv(ordersIn); dir != "" {
		nameOrders(t, dir)
		return
	}
	t.Parallel()
	var sets [][]registered
	names := func(names ...string) (out []registered) {
		for _, name := range names {
			out = append(out, registered{Name: name})
		}
		return out
	}
	wide := append(names("a", "a#01", "a#02", "a#1", "a#001", "a#00", "a#4557", "", "#00", "#01", "a/", "a/#00", "a/#01", "a/b", "a#01/b"),
		registered{"a", []string{"b"}}, registered{"a", []string{""}}, registered{"a#01", []string{"b"}}, registered{"a", []string{"b", "b#01"}})
	for n := 1; n <= 3; n++ {
		sets = append(sets, choices(wide, n)...)
	}
	sets = append(sets, choices(names("a", "a#01", "a#02", "a#03", "a#01#01"), 4)...)
	sets = append(sets, choices(names("", "#00", "#01", "#02", "#00#01"), 4)...)
	sets = append(sets, choices(names("a", "a#01", "a#02", "a#03"), 5)...)

	var asked [][]registered
	first := make([]int, len(sets))
	for i, set := range sets {
		first[i] = len(asked)
		for _, p := range permutations(len(set)) {
			var order []registered
			for _, at := range p {
				order = append(order, set[at])
			}
			asked = append(asked, order)
		}
	}
	raw, err := json.Marshal(asked)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "orders.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	// This binary runs again for that. Its environment holds nothing of this run, so none of Bazel's
	// variables gives it a shard or a report of its own.
	run := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$", "-test.count=1")
	run.Env = []string{ordersIn + "=" + dir, "TMPDIR=" + dir}
	if out, err := run.CombinedOutput(); err != nil {
		t.Fatalf("the run that asks testing for the names failed: %v: %s", err, out)
	}
	if raw, err = os.ReadFile(filepath.Join(dir, "names.json")); err != nil {
		t.Fatal(err)
	}
	var given [][][]string
	if err := json.Unmarshal(raw, &given); err != nil {
		t.Fatal(err)
	}

	keyed, refused := 0, 0
	for i, set := range sets {
		g := graphOf(t, set)
		what := fmt.Sprintf("%q", set)
		// Where two closures register subtests under one name, the walk counts those of both for each
		// of its names. So it can number one further than testing does, under a name no run reports,
		// and see a number as used that is free.
		doubled := false
		for j, r := range set {
			doubled = doubled || len(r.Inner) > 0 && slices.ContainsFunc(slices.Delete(slices.Clone(set), j, j+1), func(o registered) bool { return o.Name == r.Name })
		}
		// ran holds, for each name, the closures that ran under it in some order. written holds, for
		// each full name the source writes, the names that its registrations got in each order.
		ran, written := map[string]map[string]bool{}, map[string]map[string]bool{}
		perms := permutations(len(set))
		for k, p := range perms {
			got := map[string][]string{}
			for at, names := range given[first[i]+k] {
				r := set[p[at]]
				for j, name := range names {
					id, full := "run"+strconv.Itoa(p[at]), r.Name
					if j > 0 {
						id, full = id+"."+strconv.Itoa(j-1), r.Name+"/"+r.Inner[j-1]
					}
					if ran[name] == nil {
						ran[name] = map[string]bool{}
					}
					ran[name][id] = true
					got[full] = append(got[full], name)
				}
			}
			for full, names := range got {
				slices.Sort(names)
				if written[full] == nil {
					written[full] = map[string]bool{}
				}
				written[full][strings.Join(names, " ")] = true
			}
		}
		without := map[string]bool{}
		for _, k := range g.Keys() {
			name, sub := strings.CutPrefix(k.Name, "TestX/")
			if !sub {
				continue
			}
			if k.Key == "" {
				refused++
				without[name] = true
				continue
			}
			keyed++
			if len(ran[name]) == 0 && !doubled {
				t.Errorf("%s: %q has a key, and testing gives that name in no order", what, name)
			}
			for id := range ran[name] {
				if _, held := g.Parts(k.Name).Decls[id]; !held {
					t.Errorf("%s: %s can run under %q, and its key does not hold it", what, id, name)
				}
			}
		}
		for full := range written {
			// testing numbers the empty name from #00.
			name := full
			if name == "" || strings.HasSuffix(name, "/") && !slices.ContainsFunc(set, func(r registered) bool { return r.Name == name }) {
				name += "#00"
			}
			_, has := g.test("TestX/" + name)
			if !has && !without[name] {
				t.Errorf("%s: %q stands in the source and has neither a key nor a reason why not", what, full)
			}
			if doubled {
				continue
			}
			settled := len(written[full]) == 1
			if without[name] && settled {
				t.Errorf("%s: %q has no key, and testing names it %v in every order", what, full, slices.Sorted(maps.Keys(written[full])))
			}
			if has && !settled {
				t.Errorf("%s: %q has a key, and the order decides whether testing names it %v", what, full, slices.Sorted(maps.Keys(written[full])))
			}
		}
		if t.Failed() {
			return
		}
	}
	// The rule is empty where one side of it never occurs.
	if keyed < 1000 || refused < 100 {
		t.Errorf("the sets gave %d names with a key and %d without, too few to judge either", keyed, refused)
	}
}

// counted is the fixture of the review of #14627 at a61a432cd67: the first "same" has no key, and
// testing counts it all the same, so the closure after it runs as same#01 and what that closure
// registers runs as same#01/deep.
const counted = `package subs

import "testing"

func TestMixed(t *testing.T) {
	body := func(t *testing.T) {}
	t.Run("same", body)
	t.Run("same", func(t *testing.T) {
		t.Run("deep", func(t *testing.T) { t.Log("nested") })
	})
	t.Run("same#01/deep", func(t *testing.T) { t.Log("slash") })
}
`

// A registration without a key takes its number as any other does, and the name that testing then
// gives the closures after it has a key that holds them.
func TestARegistrationWithoutAKeyIsCountedAsTestingCountsIt(t *testing.T) {
	t.Parallel()
	c := newCheckout(t, map[string]string{"subs/subs.go": "package subs\n", "subs/subs_test.go": counted})
	c.pkg = "./subs"
	c.turns(map[string]func(c *checkout) []string{
		"the closure that testing runs as same#01/deep": func(c *checkout) []string {
			c.edit("subs/subs_test.go", `t.Log("nested")`, `t.Error("nested")`)
			return []string{"TestMixed/same#01/deep"}
		},
	})
}

// uncounted are registrations that the source does not count, each beside a name that holds a
// number, so a closure after them runs under that number: the code computes a name, a loop
// registers the name, and a goto runs a registration again.
const uncounted = `package subs

import "testing"

func name() string { return "x" }

func TestComputed(t *testing.T) {
	t.Run(name(), func(t *testing.T) {})
	t.Run("x", func(t *testing.T) { t.Log("computed") })
	t.Run("x#01", func(t *testing.T) {})
}

func TestLooped(t *testing.T) {
	for range 2 {
		t.Run("x", func(t *testing.T) {})
	}
	t.Run("x", func(t *testing.T) { t.Log("looped") })
	t.Run("x#02", func(t *testing.T) {})
}

func TestAgain(t *testing.T) {
	n := 0
again:
	t.Run("x", func(t *testing.T) { t.Log("again") })
	if n++; n < 2 {
		goto again
	}
	t.Run("x#01", func(t *testing.T) {})
}
`

// What the source does not count can push a closure onto a name that another registration writes
// with its number, so that name has no key, and each name whose result an edit turns moves its key.
func TestWhatTheSourceDoesNotCountCostsANumberedNameItsKey(t *testing.T) {
	t.Parallel()
	c := newCheckout(t, map[string]string{"subs/subs.go": "package subs\n", "subs/subs_test.go": uncounted})
	c.pkg = "./subs"
	fails := func(text, test string) func(c *checkout) []string {
		return func(c *checkout) []string {
			c.edit("subs/subs_test.go", `t.Log("`+text+`")`, `t.Error("`+text+`")`)
			return []string{test}
		}
	}
	c.turns(map[string]func(c *checkout) []string{
		"a closure after a name that the code computes": fails("computed", "TestComputed"),
		"a closure after a loop":                        fails("looped", "TestLooped"),
		"a closure that a goto runs again":              fails("again", "TestAgain"),
	})
	keyed := keyedNames(c.run(engine()))
	for _, name := range []string{"TestComputed/x#01", "TestLooped/x#02", "TestAgain/x#01"} {
		if slices.Contains(keyed, name) {
			t.Errorf("%s has a key, and testing can give its name to the closure before it", name)
		}
	}
}
