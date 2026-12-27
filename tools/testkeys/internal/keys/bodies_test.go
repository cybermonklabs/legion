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

func late() int { return 2 }

func aliased() int { return 3 }

func depth() int { return 1 }

func slashed() int { return 1 }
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

type rig struct {
	n, left int
	done    chan bool
}

func newRig() *rig { return &rig{n: start(), done: make(chan bool, 1)} }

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

func (r *rig) lateOn(done chan<- bool) {
	r.n = late()
	done <- true
}

func (r *rig) starts(t *testing.T) { go r.lateOn(r.done) }

func TestGoroutine(t *testing.T) {
	r := newRig()
	go r.lateOn(r.done)
	<-r.done
	t.Run("after the test's", r.two)
	t.Run("closure", func(t *testing.T) {
		r.n = 1
		go func() { r.lateOn(r.done) }()
	})
	<-r.done
	t.Run("after a closure's", r.two)
	r.n = 1
	t.Run("method", r.starts)
	<-r.done
	t.Run("after a method's", r.two)
}

type sameRig = rig

func TestAliased(t *testing.T) {
	r := newRig()
	var same *sameRig = r
	t.Run("change", func(t *testing.T) { same.n = aliased() })
	t.Run("three", r.three)
	t.Run("of an alias", (*sameRig)(r).three)
}

func (r *rig) deeper(t *testing.T) {
	if r.left--; r.left > 0 {
		t.Run("deeper", r.deeper)
		return
	}
	if depth() != 1 {
		t.Fatal("deeper")
	}
}

func (r *rig) ping(t *testing.T) { t.Run("pong", r.pong) }

func (r *rig) pong(t *testing.T) {
	if r.left--; r.left > 0 {
		t.Run("ping", r.ping)
		return
	}
	if depth() != 1 {
		t.Fatal("pong")
	}
}

func TestRecursive(t *testing.T) {
	r := newRig()
	r.left = 3
	t.Run("deeper", r.deeper)
	r.left = 2
	t.Run("ping", r.ping)
}

type keeper struct {
	t *testing.T
	r *rig
}

func (k *keeper) look() {
	if k.t.Failed() {
		k.r.n = 0
	}
}

func TestSlashed(t *testing.T) {
	k := &keeper{t: t, r: newRig()}
	k.r.n = 1
	t.Run("a/b", func(t *testing.T) {
		if slashed() != 1 {
			t.Fatal("slashed")
		}
	})
	k.look()
	t.Run("a/c", k.r.one)
	t.Run("a", func(t *testing.T) {
		t.Run("b", k.r.one)
	})
}
`,
}

var bodyNames = []string{
	"TestAliased", "TestAliased/change", "TestAliased/of_an_alias", "TestAliased/three",
	"TestApart", "TestApart/made_at_the_call",
	"TestGoroutine", "TestGoroutine/after_a_closure's", "TestGoroutine/after_a_method's", "TestGoroutine/after_the_test's",
	"TestGoroutine/closure", "TestGoroutine/method",
	"TestNamed", "TestNamed/contract", "TestNamed/contract/nested", "TestNamed/generic", "TestNamed/literal", "TestNamed/order",
	"TestReceiver", "TestReceiver/change", "TestReceiver/one", "TestReceiver/promoted", "TestReceiver/raise", "TestReceiver/three", "TestReceiver/two",
	"TestRecursive", "TestRecursive/deeper", "TestRecursive/ping", "TestRecursive/ping/pong",
	"TestSlashed", "TestSlashed/a", "TestSlashed/a/b", "TestSlashed/a/b#01", "TestSlashed/a/c",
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
	// The type of a receiver counts with all its methods, since an interface may call any of them.
	rigs := slices.Concat(under("TestAliased"), under("TestApart"), under("TestGoroutine"), under("TestReceiver"), under("TestRecursive"), under("TestSlashed"))
	last := c.steps(bodyNames, []step{
		{"what a named function uses", in("subs/subs.go", "order() int { return 1", "order() int { return 0"), under("TestNamed")},
		{"what a function of another package uses", in("reg/reg.go", "return 1", "return 0"), under("TestNamed")},
		{"what a generic function uses", in("subs/subs.go", "kinds() int { return 1", "kinds() int { return 0"), under("TestNamed")},
		{"what a closure beside them uses", in("subs/subs.go", "quiet() int { return 1", "quiet() int { return 0"), []string{"TestNamed", "TestNamed/literal"}},
		{"a method value that changes its receiver", in("subs/subs.go", "raised() int { return 2", "raised() int { return 0"), rigs},
		{"a closure that changes the receiver of the next one", in("subs/subs.go", "changed() int { return 3", "changed() int { return 0"), under("TestReceiver")},
		{"what the receiver is made from", in("subs/subs.go", "start() int { return 1", "start() int { return 0"), rigs},
		{"the code between two of them", in("subs/subs_test.go", "r.n = 1\n", "r.n = 0\n"), under("TestReceiver")},
		{"a function that no test uses", in("subs/subs.go", "unrelated() int { return 1", "unrelated() int { return 0"), nil},
		{"a method that runs itself", in("subs/subs.go", "depth() int { return 1", "depth() int { return 0"),
			slices.Concat(under("TestAliased"), under("TestApart"), under("TestGoroutine"), under("TestReceiver"), under("TestRecursive"), under("TestSlashed"))},
	})
	const itself = "its body registers itself"
	if got, want := withoutKey(last), map[string]string{"TestRecursive/deeper/deeper": itself, "TestRecursive/ping/pong/ping": itself}; !maps.Equal(got, want) {
		t.Errorf("the names without a key are %v, want %v", got, want)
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
		"a goroutine that changes the receiver of the next one": in("late() int { return 2", "late() int { return 0",
			"TestGoroutine/after_the_test's", "TestGoroutine/after_a_closure's", "TestGoroutine/after_a_method's"),
		"a change through an alias of the receiver": in("aliased() int { return 3", "aliased() int { return 0", "TestAliased/three", "TestAliased/of_an_alias"),
		"what a method that runs itself uses":       in("depth() int { return 1", "depth() int { return 0", "TestRecursive/deeper", "TestRecursive/ping"),
		"a subtest whose result code that keeps the test reads": in("slashed() int { return 1", "slashed() int { return 0",
			"TestSlashed/a/b", "TestSlashed/a/c", "TestSlashed/a"),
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

var _ = func(t *testing.T) { t.Run("in a blank", one) }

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
	wrap := func(name string, f func(t *testing.T)) { t.Run(name, f) }
	wrap("wrapped", one)
	testWrap(t, "given", one)
	valueWrap(t, "valued", func(t *testing.T) int { return 1 })
	table[0](t)
	t.Run(t.Name(), func(t *testing.T) { t.Run("below computed", one) })
	t.Run("own", one)
}

func TestAgain(t *testing.T) {
	if t.Name() == "TestAgain" {
		t.Run("again", again)
	}
}

func testWrap(t *testing.T, name string, f func(t *testing.T)) { t.Run(name, f) }

type label string

func valueWrap(t *testing.T, name label, f func(t *testing.T) int) {
	t.Run(string(name), func(t *testing.T) { t.Log(f(t)) })
}

func TestBeside(t *testing.T) {
	for range 2 {
		t.Run("same", one) // in the loop
	}
	t.Run("same", func(t *testing.T) {})
	t.Run("same", func(t *testing.T) {})
}

func TestTwice(t *testing.T) {
	body := func(t *testing.T) {}
	t.Run("twice", body) // first
	t.Run("twice", body) // second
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
		line(`"in a blank"`) + "in_a_blank":         "it is registered with the parameter of a function literal, and the source does not say which test that is",
		line(`"in a variable"`) + "in_a_variable":   "it is registered with the parameter of a function literal, and the source does not say which test that is",
		line(`"value"`) + "value":                   "a value of the method Run registers it, and the source does not say of which test",
		line(`"wrapped"`) + "wrapped":               "it is given to wrap with the code of a subtest, and the source does not say what that registers",
		line(`"given"`) + "given":                   "it is given to testWrap with the code of a subtest, and the source does not say what that registers",
		line(`"valued"`) + "valued":                 "it is given to valueWrap with the code of a subtest, and the source does not say what that registers",
		// Two registrations beside the loop have the name, so the loop's stands under its place. It
		// counts as testing counts it, so a literal beside it can run as same#02.
		line(`"same", one) // in the loop`) + "same": "a loop registers it, so the source does not say how often, and TestBeside/same is the key of others",
		// Two places make one name without a key, so each stands under its place.
		line(`"twice", body) // first`) + "twice":  "its body is the value of body, and TestTwice/twice is the name of others as well",
		line(`"twice", body) // second`) + "twice": "its body is the value of body, and TestTwice/twice is the name of others as well",
	}
	keyed := []string{"TestAgain", "TestAgain/again", "TestBeside", "TestBeside/same", "TestBeside/same#01", "TestBeside/same#02", "TestRefused", "TestRefused/own", "TestTwice"}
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
	// One line never stands for two places: each name has as many lines as places that write it.
	lines := map[string]int{}
	for _, k := range res.Tests {
		lines[regexp.MustCompile(`(#[0-9]{2,})+$`).ReplaceAllString(k.Name[strings.LastIndex(k.Name, "/")+1:], "")]++
	}
	places := map[string]int{}
	for _, m := range regexp.MustCompile(`(?:[rR]un|[wW]rap)\((?:t, )?"([^"]*)"`).FindAllStringSubmatch(refusals, -1) {
		places[rewriteSubtestName(m[1])]++
	}
	for name, n := range places {
		if lines[name] < n {
			t.Errorf("%q stands in the source %d times and in %d lines of the tool", name, n, lines[name])
		}
	}
}
