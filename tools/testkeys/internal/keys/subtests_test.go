package keys

import (
	"context"
	"maps"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/testkeys/internal/golist"
)

var subtestFixture = map[string]string{
	"reg/reg.go": `package reg

import "testing"

var Count int

func Prepare() int { return 20 }

func Shared() int { return 21 }

func Checked() int { return 23 }

func Ready(tb testing.TB) {
	tb.Helper()
	if Checked() != 23 {
		tb.Fatal("checked")
	}
}

func Setup(t *testing.T) {
	Count++
	if Prepare() != 20 {
		t.Fatal("prepare")
	}
	t.Run("shared", func(t *testing.T) {
		if Shared() != 21 {
			t.Fatal("shared")
		}
	})
}

type holder struct{ t *testing.T }

func Keep(t *testing.T) {
	box := &holder{t: t}
	t.Run("kept", func(t *testing.T) {
		if box.t == nil {
			t.Fatal("kept")
		}
	})
}
`,
	"subs/subs.go": `package subs

func first() int { return 1 }

func second() int { return 2 }

func base() int { return 3 }

func slow() int { return 4 }

func quick() int { return 5 }

func mid() int { return 6 }

func deep() int { return 7 }

func wide() int { return 8 }

func alpha() int { return 9 }

func beta() int { return 10 }

func varied() int { return 11 }

func looped() int { return 12 }

func plain() int { return 13 }

func here() int { return 14 }

func ready() int { return 15 }

func own() int { return 16 }

func slash() int { return 17 }

func spaced() int { return 18 }

func nested() int { return 19 }

func rooted() int { return 20 }

func trailing() int { return 21 }

func bare() int { return 22 }

func after() int { return 24 }
`,
	"subs/subs_test.go": `package subs

import (
	"testing"

	"example.com/fixture/reg"
)

func TestSiblings(t *testing.T) {
	t.Run("first", func(t *testing.T) {
		if first() != 1 {
			t.Fatal("first")
		}
	})
	t.Run("second", func(t *testing.T) {
		if second() != 2 {
			t.Fatal("second")
		}
	})
}

func TestSetup(t *testing.T) {
	n := base()
	t.Run("low", func(t *testing.T) {
		if n > 3 {
			t.Fatal("low")
		}
	})
	t.Run("high", func(t *testing.T) {
		if n < 3 {
			t.Fatal("high")
		}
	})
	t.Cleanup(func() { _ = n })
}

func TestParallelSub(t *testing.T) {
	t.Run("parallel", func(t *testing.T) {
		t.Parallel()
		if slow() != 4 {
			t.Fatal("slow")
		}
	})
	t.Run("serial", func(t *testing.T) {
		if quick() != 5 {
			t.Fatal("quick")
		}
	})
}

func TestDeep(t *testing.T) {
	t.Run("one", func(t *testing.T) {
		if mid() != 6 {
			t.Fatal("mid")
		}
		t.Run("two", func(t *testing.T) {
			t.Run("three", func(t *testing.T) {
				if deep() != 7 {
					t.Fatal("deep")
				}
			})
			t.Run("four", func(t *testing.T) {
				if wide() != 8 {
					t.Fatal("wide")
				}
			})
		})
	})
}

func TestTwice(t *testing.T) {
	t.Run("same", func(t *testing.T) {
		if alpha() != 9 {
			t.Fatal("alpha")
		}
	})
	t.Run("same", func(t *testing.T) {
		if beta() != 10 {
			t.Fatal("beta")
		}
	})
}

func TestNames(t *testing.T) {
	t.Run("a", func(t *testing.T) {
		t.Run("b", func(t *testing.T) {
			if nested() != 19 {
				t.Fatal("nested")
			}
		})
	})
	t.Run("a/b", func(t *testing.T) {
		if slash() != 17 {
			t.Fatal("slash")
		}
	})
	t.Run("/healthz", func(t *testing.T) {
		if rooted() != 20 {
			t.Fatal("rooted")
		}
	})
	t.Run("tail/", func(t *testing.T) {
		if trailing() != 21 {
			t.Fatal("trailing")
		}
	})
	t.Run("", func(t *testing.T) {
		if bare() != 22 {
			t.Fatal("bare")
		}
	})
	t.Run("two words", func(t *testing.T) {
		if spaced() != 18 {
			t.Fatal("spaced")
		}
	})
}

func TestDynamic(t *testing.T) {
	name := "chosen"
	t.Run(name, func(t *testing.T) {
		if varied() != 11 {
			t.Fatal("varied")
		}
	})
	for range 2 {
		t.Run("looped", func(t *testing.T) {
			if looped() != 12 {
				t.Fatal("looped")
			}
		})
	}
	t.Run("named", func(t *testing.T) {
		if plain() != 13 {
			t.Fatal("plain")
		}
	})
}

func withLocal(t *testing.T) {
	if ready() != 15 {
		t.Fatal("ready")
	}
	t.Run("local", func(t *testing.T) {
		if here() != 14 {
			t.Fatal("here")
		}
	})
}

func TestHelperOne(t *testing.T) {
	withLocal(t)
	reg.Setup(t)
}

func TestHelperTwo(t *testing.T) {
	withLocal(t)
	reg.Setup(t)
}

func TestEscape(t *testing.T) {
	reg.Keep(t)
	t.Run("own", func(t *testing.T) {
		if own() != 16 {
			t.Fatal("own")
		}
	})
}

func TestThroughTB(t *testing.T) {
	reg.Ready(t)
	t.Run("after", func(t *testing.T) {
		if after() != 24 {
			t.Fatal("after")
		}
	})
}
`,
}

var subtestNames = []string{
	"TestDeep", "TestDeep/one", "TestDeep/one/two", "TestDeep/one/two/four", "TestDeep/one/two/three",
	"TestDynamic", "TestDynamic/named",
	"TestEscape", "TestEscape/kept", "TestEscape/own",
	"TestHelperOne", "TestHelperOne/local", "TestHelperOne/shared",
	"TestHelperTwo", "TestHelperTwo/local", "TestHelperTwo/shared",
	"TestNames", "TestNames/#00", "TestNames//healthz", "TestNames/a", "TestNames/a/b", "TestNames/a/b#01",
	"TestNames/tail/", "TestNames/two_words",
	"TestParallelSub", "TestParallelSub/parallel", "TestParallelSub/serial",
	"TestSetup", "TestSetup/high", "TestSetup/low",
	"TestSiblings", "TestSiblings/first", "TestSiblings/second",
	"TestThroughTB", "TestThroughTB/after",
	"TestTwice", "TestTwice/same", "TestTwice/same#01",
}

func TestEachConstantNamedSubtestHasAKeyOfWhatItRuns(t *testing.T) {
	t.Parallel()
	c := newCheckout(t, subtestFixture)
	c.pkg = "./subs"
	tests := func(old, replacement string) func() {
		return func() { c.edit("subs/subs_test.go", old, replacement) }
	}
	helper := func(old, replacement string) func() {
		return func() { c.edit("reg/reg.go", old, replacement) }
	}
	both := []string{"TestHelperOne", "TestHelperOne/local", "TestHelperOne/shared",
		"TestHelperTwo", "TestHelperTwo/local", "TestHelperTwo/shared"}
	last := c.steps(subtestNames, []step{
		{"the closure of one of two siblings", tests("first() != 1", "first() != 0"),
			[]string{"TestSiblings", "TestSiblings/first"}},
		{"the code before the registrations", tests("n := base()", "n := base() + 0"),
			[]string{"TestSetup", "TestSetup/high", "TestSetup/low"}},
		{"a cleanup after them", tests("t.Cleanup(func() { _ = n })", "t.Cleanup(func() { _ = n + 1 })"),
			[]string{"TestSetup", "TestSetup/high", "TestSetup/low"}},
		{"the closure of a subtest that runs in parallel", tests("slow() != 4", "slow() != 0"),
			[]string{"TestParallelSub", "TestParallelSub/parallel"}},
		{"the closure of a subtest three levels deep", tests("deep() != 7", "deep() != 0"),
			[]string{"TestDeep", "TestDeep/one", "TestDeep/one/two", "TestDeep/one/two/three"}},
		{"the code of the level above it", tests("mid() != 6", "mid() != 0"),
			[]string{"TestDeep", "TestDeep/one", "TestDeep/one/two", "TestDeep/one/two/four", "TestDeep/one/two/three"}},
		{"one of two registrations of one name", tests("alpha() != 9", "alpha() != 0"),
			[]string{"TestTwice", "TestTwice/same", "TestTwice/same#01"}},
		{"the other of them", tests("beta() != 10", "beta() != 0"),
			[]string{"TestTwice", "TestTwice/same", "TestTwice/same#01"}},
		{"the closure of a subtest a loop registers", tests("looped() != 12", "looped() != 0"),
			[]string{"TestDynamic", "TestDynamic/named"}},
		{"the closure of a subtest whose name a variable holds", tests("varied() != 11", "varied() != 0"),
			[]string{"TestDynamic", "TestDynamic/named"}},
		{"the closure of a subtest whose name holds a slash", tests("slash() != 17", "slash() != 0"),
			[]string{"TestNames", "TestNames/a/b", "TestNames/a/b#01"}},
		{"the closure of a subtest whose full name another registration also makes", tests("nested() != 19", "nested() != 0"),
			[]string{"TestNames", "TestNames/a", "TestNames/a/b", "TestNames/a/b#01"}},
		{"the closure of a subtest whose name begins with a slash", tests("rooted() != 20", "rooted() != 0"),
			[]string{"TestNames", "TestNames//healthz"}},
		{"the closure of a subtest whose name ends with a slash", tests("trailing() != 21", "trailing() != 0"),
			[]string{"TestNames", "TestNames/tail/"}},
		{"the closure of a subtest whose name is empty", tests("bare() != 22", "bare() != 0"),
			[]string{"TestNames", "TestNames/#00"}},
		{"the closure of a subtest whose name holds a space", tests("spaced() != 18", "spaced() != 0"),
			[]string{"TestNames", "TestNames/two_words"}},
		{"the setup of a helper of the test's own package", tests("ready() != 15", "ready() != 0"), both},
		// A scope that gives its test to a helper holds every name of it together: the helper can
		// read how any subtest of that scope went, at a time the source does not say.
		{"the closure that helper registers", tests("here() != 14", "here() != 0"), both},
		{"the setup of a helper of another package", helper("Prepare() != 20", "Prepare() != 0"), both},
		{"the closure that helper registers", helper("Shared() != 21", "Shared() != 0"), both},
		{"the closure a helper that keeps the *testing.T registers", helper("box.t == nil", "box.t != nil"),
			[]string{"TestEscape", "TestEscape/kept", "TestEscape/own"}},
		{"the code of a helper the test hands its testing.TB to", helper("Checked() != 23", "Checked() != 0"),
			[]string{"TestThroughTB", "TestThroughTB/after"}},
	})
	keys := byName(last)
	for _, pair := range [][2]string{{"TestTwice/same", "TestTwice/same#01"}, {"TestNames/a/b", "TestNames/a/b#01"}} {
		if keys[pair[0]] != keys[pair[1]] {
			t.Errorf("%s and %s have the keys %s and %s, want one key: which closure runs under which name is not what the source says",
				pair[0], pair[1], keys[pair[0]], keys[pair[1]])
		}
	}
	var groups []string
	for _, g := range last.Groups {
		groups = append(groups, strings.Join(g.Tests, " "))
	}
	if want := []string{"TestHelperOne TestHelperTwo"}; !slices.Equal(groups, want) {
		t.Errorf("the tests that share a written variable are %v, want %v: the report is over top-level tests alone", groups, want)
	}
}

// ranNames are the names a go test run of the checkout's package reports, sorted. A test of the
// fixture that fails is named as one that passes: the names are what this reads, not the results.
func ranNames(t *testing.T, c *checkout) []string {
	t.Helper()
	run := exec.Command("go", "test", "-count=1", "-vet=off", "-v", c.pkg)
	run.Dir, run.Env = c.dir, c.goEnv()
	out, err := run.CombinedOutput()
	var ran []string
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		for _, prefix := range []string{"--- PASS: ", "--- FAIL: "} {
			if name, ok := strings.CutPrefix(line, prefix); ok {
				ran = append(ran, strings.Fields(name)[0])
			}
		}
	}
	slices.Sort(ran)
	if len(ran) == 0 {
		t.Fatalf("the run of %s in %s reported no test: %v: %s", c.pkg, c.dir, err, out)
	}
	return ran
}

// Each name with a key is one that a run of the package reports, and the run reports no other but
// those that the analysis leaves out. The runs share this test's build cache, in which only the
// first compiles the standard library.
func TestTheNamesOfTheSubtestsAreTheNamesGoReports(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		what         string
		files        map[string]string
		keyed, other []string
	}{
		{"closures", subtestFixture, subtestNames, []string{"TestDynamic/chosen", "TestDynamic/looped", "TestDynamic/looped#01"}},
		{"two packages with a test of one name", twoPackages, twoPackagesKeyed, nil},
		{"helpers", helperRegistrations, helperKeyed, []string{"TestMethod/runtime"}},
		{"code that registers without a name", unnamedCode, unnamedKeyed, []string{"TestFunctionValue/reg", "TestInClosure/reg",
			"TestInterface/reg", "TestLoopReads/one#01", "TestMethodExpression/reg"}},
	} {
		c := newCheckout(t, tc.files)
		c.pkg = "./subs"
		if got := keyedNames(c.run(engine())); !slices.Equal(got, tc.keyed) {
			t.Errorf("%s: the names with a key are %v, want %v", tc.what, got, tc.keyed)
		}
		want := slices.Sorted(slices.Values(slices.Concat(tc.keyed, tc.other)))
		if got := slices.Compact(ranNames(t, c)); !slices.Equal(got, want) {
			t.Errorf("%s: a run reports %v, want the names with a key and %v: %v", tc.what, got, tc.other, want)
		}
	}
}

// variant runs the engine over the binary that opt builds, where c.run builds the plain one.
func (c *checkout) variant(e *Engine, opt golist.Options) *Result {
	c.t.Helper()
	res, err := e.Run(context.Background(), c.load(opt))
	if err != nil {
		c.t.Fatal(err)
	}
	return res
}

func TestEveryBuildVariantKeysEverySubtest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		opt  golist.Options
	}{
		{"another build tag", golist.Options{Tags: []string{"fixturetag"}}},
		{"the race detector", golist.Options{Race: true, Env: []string{"CGO_ENABLED=1"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := newCheckout(t, subtestFixture)
			c.pkg = "./subs"
			e := engine()
			plain, before := c.run(e), c.variant(e, tc.opt)
			if got := keyedNames(before); !slices.Equal(got, subtestNames) {
				t.Fatalf("the build with %s keys %v, want one key for each of %v", tc.name, got, subtestNames)
			}
			if got := changedTests(plain, before); !slices.Equal(got, subtestNames) {
				t.Errorf("the build with %s shares the keys of the plain build for every test but %v, want a key of its own for each", tc.name, got)
			}
			c.edit("subs/subs_test.go", "first() != 1", "first() != 0")
			want := []string{"TestSiblings", "TestSiblings/first"}
			if got := changedTests(before, c.variant(e, tc.opt)); !slices.Equal(got, want) {
				t.Errorf("in the build with %s an edit to the closure of one of two siblings changed %v, want %v", tc.name, got, want)
			}
		})
	}
}

var twoPackages = map[string]string{
	"subs/subs.go":         "package subs\n\nfunc first() int { return 1 }\n",
	"subs/subs_test.go":    "package subs\n\nimport \"testing\"\n\nfunc TestSiblings(t *testing.T) {\n\tt.Run(\"first\", func(t *testing.T) {\n\t\tif first() != 1 {\n\t\t\tt.Fatal(\"first\")\n\t\t}\n\t})\n}\n",
	"subs/outside_test.go": "package subs_test\n\nimport \"testing\"\n\nfunc TestSiblings(t *testing.T) {\n\tt.Run(\"first\", func(t *testing.T) {\n\t\tt.Log(\"outside\")\n\t})\n}\n",
}

// testing runs the tests of both packages under the one name and numbers the names below them against
// each other, so the second package's subtest is first#01.
var twoPackagesKeyed = []string{"TestSiblings", "TestSiblings/first", "TestSiblings/first#01"}

func TestASubtestOfATestOfTwoPackagesCoversBoth(t *testing.T) {
	t.Parallel()
	c := newCheckout(t, twoPackages)
	c.pkg = "./subs"
	both := twoPackagesKeyed
	last := c.steps(both, []step{
		{"the closure of the test of the package itself", func() { c.edit("subs/subs_test.go", "first() != 1", "first() != 0") }, both},
		{"the closure of the test of the external test package", func() { c.edit("subs/outside_test.go", "\"outside\"", "\"other\"") }, both},
	})
	if keys := byName(last); keys["TestSiblings/first"] != keys["TestSiblings/first#01"] {
		t.Errorf("the subtests of the two tests of one name have the keys %s and %s, want one key: which test runs under which name is not what the source says",
			keys["TestSiblings/first"], keys["TestSiblings/first#01"])
	}
}

func TestTheWalkNamesWhatItReadsBeforeAHelperCallsItselfAgain(t *testing.T) {
	t.Parallel()
	c := newCheckout(t, map[string]string{
		"subs/subs.go": "package subs\n\nfunc first() int { return 1 }\n",
		"subs/subs_test.go": `package subs

import "testing"

func inner(t *testing.T) {
	outer(t)
	t.Run("inner", func(t *testing.T) {
		if first() != 1 {
			t.Fatal("first")
		}
	})
}

func outer(t *testing.T) {
	inner(t)
}

func TestCycle(t *testing.T) {
	outer(t)
}
`,
	})
	c.pkg = "./subs"
	res := c.run(engine())
	want := []string{"TestCycle", "TestCycle/inner"}
	if got := keyedNames(res); !slices.Equal(got, want) {
		t.Fatalf("the tests of a binary whose helpers call each other are %v, want %v: a run of them registers that name again under a number, and a numbered name has no key", got, want)
	}
	c.edit("subs/subs_test.go", "first() != 1", "first() != 0")
	if got := changedTests(res, c.run(engine())); !slices.Equal(got, want) {
		t.Fatalf("an edit in the closure a helper of a cycle registers changed %v, want %v", got, want)
	}
}

// A number that a name holds is its own while testing numbers no other registration so far. Where it
// does, the order of the registrations decides which of them takes the name, so neither has a key;
// what else the test registers keeps its own.
func TestANumberInANameCostsAKeyOnlyWhereTestingCanGiveItToAnother(t *testing.T) {
	t.Parallel()
	c := newCheckout(t, map[string]string{
		"subs/subs.go": "package subs\n\nfunc first() int { return 1 }\n\nfunc unrelated() int { return 1 }\n",
		"subs/subs_test.go": `package subs

import "testing"

func TestNumbers(t *testing.T) {
	t.Run("the branch was made before #4557", func(t *testing.T) {
		if first() != 1 {
			t.Fatal("first")
		}
	})
	t.Run("same", func(t *testing.T) { t.Log("same") })
	t.Run("same#01", func(t *testing.T) { t.Log("explicit") })
}

func TestTaken(t *testing.T) {
	t.Run("same", func(t *testing.T) { t.Log("one") })
	t.Run("same", func(t *testing.T) { t.Log("two") })
	t.Run("same#01", func(t *testing.T) {
		t.Run("below", func(t *testing.T) { t.Log("three") })
	})
	t.Run("other", func(t *testing.T) { t.Log("four") })
}
`,
	})
	c.pkg = "./subs"
	last := c.steps([]string{"TestNumbers", "TestNumbers/same", "TestNumbers/same#01",
		"TestNumbers/the_branch_was_made_before_#4557", "TestTaken", "TestTaken/other"}, []step{
		{"a closure whose name holds a number", func() { c.edit("subs/subs.go", "return 1", "return 2") },
			[]string{"TestNumbers", "TestNumbers/the_branch_was_made_before_#4557"}},
		{"a function that no test uses", func() { c.edit("subs/subs.go", "unrelated() int { return 1", "unrelated() int { return 2") }, nil},
		{"a closure whose name holds the number of no other", func() { c.edit("subs/subs_test.go", `"explicit"`, `"written"`) },
			[]string{"TestNumbers", "TestNumbers/same#01"}},
	})
	const why = "testing numbers it by the order in which it and another name are registered"
	// Both places make TestTaken/same, so each has a line of its own.
	const place, also = "?example.com/fixture/subs/subs_test.go:", ", and TestTaken/same is the name of others as well"
	if got, want := withoutKey(last), map[string]string{place + "16/same": why + also, place + "17/same": why + also, "TestTaken/same#01": why,
		"TestTaken/same#01/below": "the subtest around it has no key: " + why}; !maps.Equal(got, want) {
		t.Errorf("the names without a key are %v, want %v", got, want)
	}
	c.edit("subs/subs_test.go", `"two"`, `"second"`)
	if got := changedTests(last, c.run(engine())); !slices.Contains(got, "TestTaken") {
		t.Errorf("an edit in a closure without a key changed the keys of %v, want its test's among them", got)
	}
}

func TestTheGraphNamesTheSubtestsOfABinaryOnce(t *testing.T) {
	t.Parallel()
	c := newCheckout(t, subtestFixture)
	c.pkg = "./subs"
	res := c.run(engine())
	bin := c.load(golist.Options{})
	if len(bin.Tests) == 0 {
		t.Fatal("the binary holds no test package")
	}
	seen := map[string]bool{}
	for _, k := range res.Tests {
		if seen[k.Name] {
			t.Errorf("%s is listed twice", k.Name)
		}
		seen[k.Name] = true
		if len(k.Key) != 64 && k.Name != "TestDynamic/looped" {
			t.Errorf("%s has no key: %q %q", k.Name, k.Key, k.Unknown)
		}
	}
}

func TestASubtestThatCanSeeAnotherHoldsItsKey(t *testing.T) {
	t.Parallel()
	c := newCheckout(t, map[string]string{
		"subs/subs.go": `package subs

type server struct{ items []string }

func newServer() *server { return &server{} }

func (s *server) add(name string) { s.items = append(s.items, name) }

func alone() int { return 1 }
`,
		"subs/subs_test.go": `package subs

import "testing"

func TestShared(t *testing.T) {
	srv := newServer()
	t.Run("create", func(t *testing.T) {
		srv.add("one")
	})
	t.Run("list", func(t *testing.T) {
		if len(srv.items) != 1 {
			t.Fatal("list")
		}
	})
}

func TestDecides(t *testing.T) {
	if !t.Run("open", func(t *testing.T) {
		if alone() != 1 {
			t.Fatal("open")
		}
	}) {
		return
	}
	t.Run("next", func(t *testing.T) {})
}

func TestReads(t *testing.T) {
	t.Run("one", func(t *testing.T) {
		if alone() != 1 {
			t.Fatal("one")
		}
	})
	if t.Failed() {
		return
	}
	t.Run("two", func(t *testing.T) {})
}

func TestApart(t *testing.T) {
	t.Run("first", func(t *testing.T) {
		if alone() != 1 {
			t.Fatal("first")
		}
	})
	t.Run("second", func(t *testing.T) {})
}
`,
	})
	c.pkg = "./subs"
	code := func(old, replacement string) func() { return func() { c.edit("subs/subs_test.go", old, replacement) } }
	c.steps([]string{"TestApart", "TestApart/first", "TestApart/second", "TestDecides", "TestDecides/next",
		"TestDecides/open", "TestReads", "TestReads/one", "TestReads/two", "TestShared", "TestShared/create",
		"TestShared/list"}, []step{
		{"a closure that uses what a later one reads", code(`srv.add("one")`, `srv.add("two")`),
			[]string{"TestShared", "TestShared/create", "TestShared/list"}},
		{"a closure whose result decides whether the next one runs", code(`t.Fatal("open")`, `t.Fatal("shut")`),
			[]string{"TestDecides", "TestDecides/next", "TestDecides/open"}},
		{"a closure whose test the code reads after it", code(`t.Fatal("one")`, `t.Fatal("first one")`),
			[]string{"TestReads", "TestReads/one", "TestReads/two"}},
		{"a closure that no other one can see", code(`t.Fatal("first")`, `t.Fatal("one")`),
			[]string{"TestApart", "TestApart/first"}},
	})
}

func TestAClosureTheWalkCannotNameIsInTheKeyOfTheNameItTakes(t *testing.T) {
	t.Parallel()
	c := newCheckout(t, map[string]string{
		"subs/subs.go": "package subs\n\nfunc inner() int { return 1 }\n",
		"subs/subs_test.go": `package subs

import "testing"

func TestCollide(t *testing.T) {
	t.Run("a", func(t *testing.T) {
		for range 1 {
			t.Run("b", func(t *testing.T) {
				if inner() != 1 {
					t.Fatal("inner")
				}
			})
		}
	})
	t.Run("a/b", func(t *testing.T) {})
}

func TestBoth(t *testing.T) {
	for range 1 {
		t.Run("looped", func(t *testing.T) {
			if inner() != 1 {
				t.Fatal("looped")
			}
		})
	}
}
`,
		"subs/outside_test.go": `package subs_test

import "testing"

func TestBoth(t *testing.T) {
	t.Run("first", func(t *testing.T) {})
}
`,
	})
	c.pkg = "./subs"
	// A run gives TestCollide/a/b to whichever of the two closures registers it first and
	// TestCollide/a/b#01 to the other, so both names hold both closures, and TestBoth/first stands
	// beside the loop's names.
	c.steps([]string{"TestBoth", "TestBoth/first", "TestCollide", "TestCollide/a", "TestCollide/a/b", "TestCollide/a/b#01"}, []step{
		{"the closure a loop registers under the name a sibling also makes", func() { c.edit("subs/subs_test.go", `t.Fatal("inner")`, `t.Fatal("deep")`) },
			[]string{"TestCollide", "TestCollide/a", "TestCollide/a/b", "TestCollide/a/b#01"}},
		{"the closure a loop of the other test package's namesake registers", func() { c.edit("subs/subs_test.go", `t.Fatal("looped")`, `t.Fatal("again")`) },
			[]string{"TestBoth", "TestBoth/first"}},
	})
}

// A helper that takes the test back out of a testing.TB registers a name the walk cannot read.
// Its caller keeps the names it writes itself, and the helper's whole declaration runs for each of
// them, so an edit in the closure it registers moves their keys.
func TestAHelperThatTakesTheTestOutOfATestingTBNamesNothingOfItsOwn(t *testing.T) {
	t.Parallel()
	c := newCheckout(t, map[string]string{
		"subs/subs.go": "package subs\n\nfunc inner() int { return 1 }\n",
		"subs/subs_test.go": `package subs

import "testing"

func hidden(tb testing.TB) {
	tb.(*testing.T).Run("kept", func(t *testing.T) {
		if inner() != 1 {
			t.Fatal("inner")
		}
	})
}

func TestHidden(t *testing.T) {
	hidden(t)
	t.Run("own", func(t *testing.T) {})
}
`,
	})
	c.pkg = "./subs"
	c.steps([]string{"TestHidden", "TestHidden/own"}, []step{
		{"the closure such a helper registers", func() { c.edit("subs/subs_test.go", `t.Fatal("inner")`, `t.Fatal("deep")`) },
			[]string{"TestHidden", "TestHidden/own"}},
	})
}

var helperRegistrations = map[string]string{
	"subs/subs.go": `package subs

import "testing"

func inner() int { return 1 }

func Helper(t *testing.T) {
	t.Run("x", func(t *testing.T) {
		if inner() != 1 {
			t.Fatal("inner")
		}
	})
}

type fixture struct{}

func New() fixture { return fixture{} }

func (fixture) Query(t *testing.T, name string) {
	t.Run(name, func(t *testing.T) {
		if inner() != 1 {
			t.Fatal("query")
		}
	})
}

func (fixture) Check(t *testing.T) {
	t.Run("one", func(t *testing.T) {
		if inner() != 1 {
			t.Fatal("check")
		}
	})
}
`,
	"subs/subs_test.go": `package subs

import "testing"

func TestGate(t *testing.T) {
	Helper(t)
	if t.Failed() {
		t.Skip("gate")
	}
	t.Run("second", func(t *testing.T) {})
}

func TestMethod(t *testing.T) {
	New().Query(t, "runtime")
	New().Check(t)
	t.Run("sub", func(t *testing.T) {})
}
`,
}

var helperKeyed = []string{"TestGate", "TestGate/second", "TestGate/x", "TestMethod", "TestMethod/one", "TestMethod/sub"}

func TestAHelperRegistrationIsSeenBySiblingsAndByAMethod(t *testing.T) {
	t.Parallel()
	c := newCheckout(t, helperRegistrations)
	c.pkg = "./subs"
	// The method registering a constant name gives TestMethod/one, and the one registering a name
	// its caller decides gives none, as a loop does.
	c.steps(helperKeyed, []step{
		{"the closure a helper registers before the code reads the test",
			func() { c.edit("subs/subs.go", `t.Fatal("inner")`, `t.Fatal("deep")`) },
			[]string{"TestGate", "TestGate/second", "TestGate/x"}},
		{"the closure a method of a fixture registers under a name its caller decides",
			func() { c.edit("subs/subs.go", `t.Fatal("query")`, `t.Fatal("asked")`) },
			[]string{"TestMethod", "TestMethod/one", "TestMethod/sub"}},
		{"the closure a method of a fixture registers under a constant name",
			func() { c.edit("subs/subs.go", `t.Fatal("check")`, `t.Fatal("read")`) },
			[]string{"TestMethod", "TestMethod/one", "TestMethod/sub"}},
	})
}

var unnamedCode = map[string]string{
	"subs/subs.go": "package subs\n\nfunc ok() bool { return true }\n",
	"subs/subs_test.go": `package subs

import "testing"

type direct struct{}

func (direct) Reg(t *testing.T) { t.Run("reg", func(t *testing.T) { t.Log("expression") }) }

type behind struct{}

func (behind) Reg(t *testing.T) { t.Run("reg", func(t *testing.T) { t.Log("interface") }) }

type registrar interface{ Reg(t *testing.T) }

func declared(t *testing.T) { t.Run("reg", func(t *testing.T) { t.Log("closure") }) }

func one(t *testing.T) { t.Run("one", func(t *testing.T) { t.Log("looped") }) }

func TestFunctionValue(t *testing.T) {
	reg := func(t *testing.T) { t.Run("reg", func(t *testing.T) { t.Log("value") }) }
	reg(t)
	t.Run("own", func(t *testing.T) {})
}

func TestMethodExpression(t *testing.T) {
	direct.Reg(direct{}, t)
	t.Run("own", func(t *testing.T) {})
}

func TestInterface(t *testing.T) {
	var r registrar = behind{}
	r.Reg(t)
	t.Run("own", func(t *testing.T) {})
}

func TestInClosure(t *testing.T) {
	func() { declared(t) }()
	t.Run("own", func(t *testing.T) {})
}

func TestLoopReads(t *testing.T) {
	for range 2 {
		if t.Failed() {
			return
		}
		one(t)
	}
	t.Run("own", func(t *testing.T) {})
}

func TestLoopReadsAfter(t *testing.T) {
	t.Run("a", func(t *testing.T) { t.Log("after") })
	for range 1 {
		if t.Failed() {
			return
		}
	}
	t.Run("own", func(t *testing.T) {})
}
`,
}

var unnamedKeyed = []string{"TestFunctionValue", "TestFunctionValue/own", "TestInClosure", "TestInClosure/own",
	"TestInterface", "TestInterface/own", "TestLoopReads", "TestLoopReads/one", "TestLoopReads/own",
	"TestLoopReadsAfter", "TestLoopReadsAfter/a", "TestLoopReadsAfter/own",
	"TestMethodExpression", "TestMethodExpression/own"}

func TestCodeThatRegistersWithoutANameIsInTheKeysOfTheNamesBesideIt(t *testing.T) {
	t.Parallel()
	c := newCheckout(t, unnamedCode)
	c.pkg = "./subs"
	fails := func(word string) func() {
		return func() { c.edit("subs/subs_test.go", `t.Log("`+word+`")`, `t.Error("`+word+`")`) }
	}
	c.steps(unnamedKeyed, []step{
		{"what a function value registers", fails("value"), []string{"TestFunctionValue", "TestFunctionValue/own"}},
		{"what a method expression registers", fails("expression"), []string{"TestMethodExpression", "TestMethodExpression/own"}},
		{"what an interface method registers", fails("interface"), []string{"TestInterface", "TestInterface/own"}},
		{"what a helper called in a closure registers", fails("closure"), []string{"TestInClosure", "TestInClosure/own"}},
		{"a subtest whose outcome a loop reads before the next one", fails("looped"),
			[]string{"TestLoopReads", "TestLoopReads/one", "TestLoopReads/own"}},
		{"a subtest whose outcome a loop after it reads", fails("after"),
			[]string{"TestLoopReadsAfter", "TestLoopReadsAfter/a", "TestLoopReadsAfter/own"}},
	})
}

func TestTheCodeAfterASubtestCanReadHowItWent(t *testing.T) {
	t.Parallel()
	c := newCheckout(t, map[string]string{
		"subs/subs.go": "package subs\n\nfunc ok() bool { return true }\n",
		"subs/subs_test.go": `package subs

import "testing"

func gate(t *testing.T) {
	if t.Failed() {
		t.SkipNow()
	}
}

type held struct{ t *testing.T }

func hold(t *testing.T) *held { return &held{t: t} }

func (h *held) gate() {
	if h.t.Failed() {
		h.t.SkipNow()
	}
}

func TestHelperReads(t *testing.T) {
	t.Run("a", func(t *testing.T) { t.Log("helper") })
	gate(t)
	t.Run("b", func(t *testing.T) {})
}

func TestClosureReads(t *testing.T) {
	check := func() {
		if t.Failed() {
			t.SkipNow()
		}
	}
	t.Run("a", func(t *testing.T) { t.Log("closure") })
	check()
	t.Run("b", func(t *testing.T) {})
}

func TestHeldReads(t *testing.T) {
	h := hold(t)
	t.Run("a", func(t *testing.T) { t.Log("held") })
	h.gate()
	t.Run("b", func(t *testing.T) {})
}
func TestVariableReads(t *testing.T) {
	stop := func(t *testing.T) {
		if t.Failed() {
			t.SkipNow()
		}
	}
	t.Run("a", func(t *testing.T) { t.Log("variable") })
	stop(t)
	t.Run("b", func(t *testing.T) {})
}

func TestInClosureReads(t *testing.T) {
	stop := func() { gate(t) }
	t.Run("a", func(t *testing.T) { t.Log("inclosure") })
	stop()
	t.Run("b", func(t *testing.T) {})
}

func TestLiteralReads(t *testing.T) {
	h := &held{t: t}
	t.Run("a", func(t *testing.T) { t.Log("literal") })
	h.gate()
	t.Run("b", func(t *testing.T) {})
}

type helper interface{ Helper() }

func asserted(h helper) {
	if t, ok := h.(interface {
		Failed() bool
		SkipNow()
	}); ok && t.Failed() {
		t.SkipNow()
	}
}

func TestAssertedReads(t *testing.T) {
	t.Run("a", func(t *testing.T) { t.Log("asserted") })
	asserted(t)
	t.Run("b", func(t *testing.T) {})
}

func TestApart(t *testing.T) {
	t.Run("a", func(t *testing.T) { t.Log("apart") })
	t.Run("b", func(t *testing.T) {})
}
`,
	})
	c.pkg = "./subs"
	// Each edit turns the first subtest of a test from passing to failing. Where the code of the
	// test can read that, by a helper it gave the test to, by a closure of its own or by a value
	// holding the test, the second subtest runs or skips by it, so its key must move as well.
	fails := func(word string) func() {
		return func() { c.edit("subs/subs_test.go", `t.Log("`+word+`")`, `t.Error("`+word+`")`) }
	}
	c.steps([]string{"TestApart", "TestApart/a", "TestApart/b",
		"TestAssertedReads", "TestAssertedReads/a", "TestAssertedReads/b",
		"TestClosureReads", "TestClosureReads/a", "TestClosureReads/b",
		"TestHeldReads", "TestHeldReads/a", "TestHeldReads/b",
		"TestHelperReads", "TestHelperReads/a", "TestHelperReads/b",
		"TestInClosureReads", "TestInClosureReads/a", "TestInClosureReads/b",
		"TestLiteralReads", "TestLiteralReads/a", "TestLiteralReads/b",
		"TestVariableReads", "TestVariableReads/a", "TestVariableReads/b"}, []step{
		{"a subtest whose outcome a helper of its test reads", fails("helper"),
			[]string{"TestHelperReads", "TestHelperReads/a", "TestHelperReads/b"}},
		{"a subtest whose outcome a closure of its test reads", fails("closure"),
			[]string{"TestClosureReads", "TestClosureReads/a", "TestClosureReads/b"}},
		{"a subtest whose outcome a value holding the test reads", fails("held"),
			[]string{"TestHeldReads", "TestHeldReads/a", "TestHeldReads/b"}},
		{"a subtest whose outcome a function value of its test reads", fails("variable"),
			[]string{"TestVariableReads", "TestVariableReads/a", "TestVariableReads/b"}},
		{"a subtest whose outcome a helper called from a closure reads", fails("inclosure"),
			[]string{"TestInClosureReads", "TestInClosureReads/a", "TestInClosureReads/b"}},
		{"a subtest whose outcome a value that the test itself makes reads", fails("literal"),
			[]string{"TestLiteralReads", "TestLiteralReads/a", "TestLiteralReads/b"}},
		{"a subtest whose outcome a helper reads that takes the test as another interface", fails("asserted"),
			[]string{"TestAssertedReads", "TestAssertedReads/a", "TestAssertedReads/b"}},
		{"a subtest that no other code of its test can see", fails("apart"),
			[]string{"TestApart", "TestApart/a"}},
	})
}
