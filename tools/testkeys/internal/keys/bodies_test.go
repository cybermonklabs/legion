package keys

import (
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

var bodies = map[string]string{
	"reg/reg.go": `package reg

import "testing"

func Order() int { return 1 }

func Contract(t *testing.T) {
	if Order() != 1 {
		t.Fatal("contract")
	}
	t.Run("nested", func(t *testing.T) {
		if Order() != 1 {
			t.Fatal("nested")
		}
	})
}
`,
	"subs/subs.go": `package subs

func order() int { return 1 }

func start() int { return 1 }

func raised() int { return 2 }

func changed() int { return 3 }

func quiet() int { return 1 }

func kinds() int { return 1 }

func unrelated() int { return 1 }
`,
	"subs/subs_test.go": `package subs

import (
	"testing"

	"example.com/fixture/reg"
)

func requireOrder(t *testing.T) {
	if order() != 1 {
		t.Fatal("order")
	}
}

func requireKind[T int | string](t *testing.T) {
	if kinds() != 1 {
		t.Fatal("kinds")
	}
}

func TestNamed(t *testing.T) {
	t.Run("order", requireOrder)
	t.Run("contract", reg.Contract)
	t.Run("generic", (requireKind[int]))
	t.Run("literal", func(t *testing.T) {
		if quiet() != 1 {
			t.Fatal("quiet")
		}
	})
}

type rig struct{ n int }

func newRig() *rig { return &rig{n: start()} }

func (r *rig) raise(t *testing.T) { r.n = raised() }

func (r *rig) one(t *testing.T) {
	if r.n != 1 {
		t.Fatal("one", r.n)
	}
}

func (r *rig) two(t *testing.T) {
	if r.n != 2 {
		t.Fatal("two", r.n)
	}
}

func (r rig) three(t *testing.T) {
	if r.n != 3 {
		t.Fatal("three", r.n)
	}
}

type wider struct{ *rig }

func TestReceiver(t *testing.T) {
	r := newRig()
	t.Run("one", r.one)
	t.Run("raise", r.raise)
	t.Run("two", r.two)
	t.Run("change", func(t *testing.T) { r.n = changed() })
	t.Run("three", r.three)
	r.n = 1
	t.Run("promoted", wider{r}.one)
}

func TestApart(t *testing.T) {
	t.Run("made at the call", newRig().one)
}
`,
}

var bodyNames = []string{
	"TestApart", "TestApart/made_at_the_call",
	"TestNamed", "TestNamed/contract", "TestNamed/contract/nested", "TestNamed/generic", "TestNamed/literal", "TestNamed/order",
	"TestReceiver", "TestReceiver/change", "TestReceiver/one", "TestReceiver/promoted", "TestReceiver/raise", "TestReceiver/three", "TestReceiver/two",
}

// under are the names of bodyNames that a top-level test and its subtests have.
func under(test string) []string {
	return slices.DeleteFunc(slices.Clone(bodyNames), func(name string) bool { return name != test && !strings.HasPrefix(name, test+"/") })
}

func TestASubtestThatRunsANamedFunctionHasAKeyOfIt(t *testing.T) {
	t.Parallel()
	c := newCheckout(t, bodies)
	c.pkg = "./subs"
	in := func(file, old, replacement string) func() { return func() { c.edit(file, old, replacement) } }
	last := c.steps(bodyNames, []step{
		{"what a named function uses", in("subs/subs.go", "order() int { return 1", "order() int { return 0"), under("TestNamed")},
		{"what a function of another package uses", in("reg/reg.go", "return 1", "return 0"), under("TestNamed")},
		{"what a generic function uses", in("subs/subs.go", "kinds() int { return 1", "kinds() int { return 0"), under("TestNamed")},
		{"what a closure beside them uses", in("subs/subs.go", "quiet() int { return 1", "quiet() int { return 0"), []string{"TestNamed", "TestNamed/literal"}},
		{"a method value that changes its receiver", in("subs/subs.go", "raised() int { return 2", "raised() int { return 0"),
			append(under("TestApart"), under("TestReceiver")...)},
		{"a closure that changes the receiver of the next one", in("subs/subs.go", "changed() int { return 3", "changed() int { return 0"), under("TestReceiver")},
		{"what the receiver is made from", in("subs/subs.go", "start() int { return 1", "start() int { return 0"),
			append(under("TestApart"), under("TestReceiver")...)},
		{"the code between two of them", in("subs/subs_test.go", "r.n = 1\n", "r.n = 0\n"), under("TestReceiver")},
		{"a function that no test uses", in("subs/subs.go", "unrelated() int { return 1", "unrelated() int { return 0"), nil},
	})
	if got := withoutKey(last); len(got) != 0 {
		t.Errorf("the names without a key are %v, want none", got)
	}
}

// results are what a go test run of the checkout's package says of each test: PASS, FAIL or SKIP.
func results(t *testing.T, c *checkout) map[string]string {
	t.Helper()
	run := exec.Command("go", "test", "-count=1", "-v", c.pkg)
	run.Dir, run.Env = c.dir, c.goEnv()
	raw, err := run.CombinedOutput()
	out := map[string]string{}
	for _, m := range regexp.MustCompile(`(?m)^\s*--- (PASS|FAIL|SKIP): (\S+)`).FindAllStringSubmatch(string(raw), -1) {
		out[m[2]] = m[1]
	}
	if len(out) == 0 {
		t.Fatalf("the run of %s in %s reported no test: %v: %s", c.pkg, c.dir, err, raw)
	}
	return out
}

// turns makes each edit on a copy of its own and requires that it turns each named subtest from a
// pass to a failure, by a run of the tests, that each of those had a key before, and that it moves
// the key of every test whose result it turns.
func (c *checkout) turns(edits map[string]func(c *checkout) []string) {
	c.t.Helper()
	before, passed := c.run(engine()), results(c.t, c)
	keys := byName(before)
	for _, name := range slices.Sorted(maps.Keys(edits)) {
		again := *c
		again.dir = filepath.Join(c.t.TempDir(), "copy")
		if err := os.CopyFS(again.dir, os.DirFS(c.dir)); err != nil {
			c.t.Fatal(err)
		}
		want := edits[name](&again)
		after, failed := byName(again.run(engine())), results(c.t, &again)
		for _, sub := range want {
			if passed[sub] != "PASS" || failed[sub] != "FAIL" {
				c.t.Errorf("%s: %s is %q before the edit and %q after it, want a pass and a failure", name, sub, passed[sub], failed[sub])
			}
			if !slices.Contains(keyedNames(before), sub) {
				c.t.Errorf("%s: %s has no key before the edit, so nothing of it can move", name, sub)
			}
		}
		for _, test := range keyedNames(before) {
			if failed[test] != passed[test] && keys[test] == after[test] {
				c.t.Errorf("%s: %s is %q before the edit and %q after it, and its key stays %s", name, test, passed[test], failed[test], keys[test])
			}
		}
	}
}

// The runs of both fixtures share one build cache here, so the standard library is compiled once.
func TestAnEditThatFailsASubtestMovesItsKey(t *testing.T) {
	t.Parallel()
	named := newCheckout(t, bodies)
	named.pkg = "./subs"
	in := func(old, replacement string, fails ...string) func(c *checkout) []string {
		return func(c *checkout) []string {
			c.edit("subs/subs.go", old, replacement)
			return fails
		}
	}
	named.turns(map[string]func(c *checkout) []string{
		"what a named function uses":                          in("order() int { return 1", "order() int { return 0", "TestNamed/order"),
		"a method value that changes its receiver":            in("raised() int { return 2", "raised() int { return 0", "TestReceiver/two"),
		"a closure that changes the receiver of the next one": in("changed() int { return 3", "changed() int { return 0", "TestReceiver/three"),
		"what the receiver is made from":                      in("start() int { return 1", "start() int { return 0", "TestReceiver/one", "TestApart/made_at_the_call"),
	})

	proxy := t.TempDir()
	module(t, proxy, "v1.0.0", handedModule)
	stricter := maps.Clone(handedModule)
	stricter["third.go"] = strings.Replace(checks, "want != got", "want == got", 1)
	module(t, proxy, "v1.1.0", stricter)
	newUser(t, proxy, handedUser).turns(map[string]func(c *checkout) []string{
		"what a call of another module is given": func(c *checkout) []string {
			c.edit("use/use.go", "own() int { return 1", "own() int { return 2")
			return []string{"TestReports/own"}
		},
		"the version of that module": func(c *checkout) []string {
			c.edit("use/use.go", "beside() int { return 1", "beside() int { return 2")
			c.edit("go.mod", "v1.0.0", "v1.1.0")
			return []string{"TestReports/own", "TestReports/next"}
		},
	})
}

const refusals = `package subs

import "testing"

func one(t *testing.T) { t.Log("one") }

func made(n int) func(t *testing.T) { return func(t *testing.T) { t.Log(n) } }

type checker interface{ check(t *testing.T) }

type exact struct{ body func(t *testing.T) }

func (exact) check(t *testing.T) { t.Log("check") }

func (exact) registers(t *testing.T) { t.Run("by type", one) }

type held struct{ t *testing.T }

func (h held) again() { h.t.Run("held", one) }

func again(t *testing.T) { t.Run("again", again) }

func helper(t *testing.T) { t.Run("helped", one) }

func pair(t, other *testing.T) { t.Run("paired", one) }

func unused(t *testing.T) { t.Run("unused", one) }

var table = []func(t *testing.T){func(t *testing.T) { t.Run("in a table", one) }}

func TestRefused(t *testing.T) {
	body := func(t *testing.T) { t.Run("in a variable", one) }
	t.Run("variable", body)
	t.Run("field", exact{body: one}.body)
	t.Run("made", made(1))
	var c checker = exact{}
	t.Run("interface", c.check)
	t.Run("nothing", nil)
	for range 2 {
		t.Run("looped", func(t *testing.T) {
			t.Run("below", one)
		})
	}
	func() { t.Run("literal", one) }()
	func() { helper(t) }()
	exact.registers(exact{}, t)
	held{t}.again()
	pair(t, t)
	run := t.Run
	run("value", one)
	table[0](t)
	t.Run(t.Name(), func(t *testing.T) { t.Run("below computed", one) })
	t.Run("own", one)
}

func TestAgain(t *testing.T) {
	if t.Name() == "TestAgain" {
		t.Run("again", again)
	}
}
`

// Each constant name in the source is there with its key or with the reason why it has none, and the
// code of one without a key is in the keys of the names beside it.
func TestAConstantNameWithoutAKeySaysWhy(t *testing.T) {
	t.Parallel()
	c := newCheckout(t, map[string]string{"subs/subs.go": "package subs\n", "subs/subs_test.go": refusals})
	c.pkg = "./subs"
	line := func(text string) string {
		n := strings.Count(refusals[:strings.Index(refusals, text)], "\n") + 1
		return "?example.com/fixture/subs/subs_test.go:" + strconv.Itoa(n) + "/"
	}
	const literal = "a function literal registers it, so the source does not say when or how often"
	want := map[string]string{
		"TestAgain/again/again":                     "its body registers itself",
		"TestRefused/variable":                      "its body is the value of body",
		"TestRefused/field":                         "its body is the value of exact{…}.body",
		"TestRefused/made":                          "its body is what made returns",
		"TestRefused/interface":                     "its body is c.check, a method of an interface",
		"TestRefused/nothing":                       "its body is an expression that names no function",
		"TestRefused/looped":                        "a loop registers it, so the source does not say how often",
		"TestRefused/looped/below":                  "the subtest around it has no key: a loop registers it, so the source does not say how often",
		"TestRefused/literal":                       literal,
		"TestRefused/helped":                        literal,
		"TestRefused/by_type":                       "the method that registers it is called by the name of its type",
		line(`"held"`) + "held":                     "it is registered with h.t, and the source does not say which test that is",
		line(`"paired"`) + "paired":                 "it is registered with t, and the source does not say which test that is",
		line(`"unused"`) + "unused":                 "example.com/fixture/subs.unused registers it, and the source does not say which test calls that",
		line(`"below computed"`) + "below_computed": "it is below a subtest whose name the code computes",
		line(`"in a table"`) + "in_a_table":         "it is registered with the parameter of a function literal, and the source does not say which test that is",
		line(`"in a variable"`) + "in_a_variable":   "it is registered with the parameter of a function literal, and the source does not say which test that is",
		line(`"value"`) + "value":                   "a value of the method Run registers it, and the source does not say of which test",
	}
	keyed := []string{"TestAgain", "TestAgain/again", "TestRefused", "TestRefused/own"}
	res := c.steps(keyed, []step{
		{"the code of the names without a key", func() { c.edit("subs/subs_test.go", `t.Log(n)`, `t.Error(n)`) }, []string{"TestRefused", "TestRefused/own"}},
		{"the code of a name without a key in a loop", func() { c.edit("subs/subs_test.go", `t.Run("below", one)`, `t.Run("below", one); t.Log(2)`) },
			[]string{"TestRefused", "TestRefused/own"}},
	})
	if got := withoutKey(res); !maps.Equal(got, want) {
		for name, why := range got {
			if want[name] != why {
				t.Errorf("%s has no key because %q, want %q", name, why, want[name])
			}
		}
		for name := range want {
			if _, listed := got[name]; !listed {
				t.Errorf("%s is not among the names without a key", name)
			}
		}
	}
	names := map[string]bool{}
	for name := range byName(res) {
		names[name[strings.LastIndex(name, "/")+1:]] = true
	}
	for _, m := range regexp.MustCompile(`[rR]un\("([^"]*)"`).FindAllStringSubmatch(refusals, -1) {
		if !names[rewriteSubtestName(m[1])] {
			t.Errorf("%q stands in the source and in no line of the tool", m[1])
		}
	}
}
