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
`,
}

var subtestNames = []string{
	"TestDeep", "TestDeep/one", "TestDeep/one/two", "TestDeep/one/two/four", "TestDeep/one/two/three",
	"TestDynamic", "TestDynamic/named",
	"TestEscape", "TestEscape/own",
	"TestHelperOne", "TestHelperOne/local", "TestHelperOne/shared",
	"TestHelperTwo", "TestHelperTwo/local", "TestHelperTwo/shared",
	"TestNames", "TestNames/a", "TestNames/a/b", "TestNames/two_words",
	"TestParallelSub", "TestParallelSub/parallel", "TestParallelSub/serial",
	"TestSetup", "TestSetup/high", "TestSetup/low",
	"TestSiblings", "TestSiblings/first", "TestSiblings/second",
	"TestTwice", "TestTwice/same", "TestTwice/same#01",
}

func TestEachConstantNamedSubtestHasAKeyOfWhatItRuns(t *testing.T) {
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
			[]string{"TestNames", "TestNames/a/b"}},
		{"the closure of a subtest whose full name another registration also makes", tests("nested() != 19", "nested() != 0"),
			[]string{"TestNames", "TestNames/a", "TestNames/a/b"}},
		{"the closure of a subtest whose name holds a space", tests("spaced() != 18", "spaced() != 0"),
			[]string{"TestNames", "TestNames/two_words"}},
		{"the setup of a helper of the test's own package", tests("ready() != 15", "ready() != 0"), both},
		{"the closure that helper registers", tests("here() != 14", "here() != 0"),
			[]string{"TestHelperOne", "TestHelperOne/local", "TestHelperTwo", "TestHelperTwo/local"}},
		{"the setup of a helper of another package", helper("Prepare() != 20", "Prepare() != 0"), both},
		{"the closure that helper registers", helper("Shared() != 21", "Shared() != 0"),
			[]string{"TestHelperOne", "TestHelperOne/shared", "TestHelperTwo", "TestHelperTwo/shared"}},
		{"the closure a helper that keeps the *testing.T registers", helper("box.t == nil", "box.t != nil"),
			[]string{"TestEscape", "TestEscape/own"}},
	})
	keys := byName(last)
	if keys["TestTwice/same"] != keys["TestTwice/same#01"] {
		t.Errorf("the two registrations of one name have the keys %s and %s, want one key: which closure runs under which name is not what the source says",
			keys["TestTwice/same"], keys["TestTwice/same#01"])
	}
	var groups []string
	for _, g := range last.Groups {
		groups = append(groups, strings.Join(g.Tests, " "))
	}
	if want := []string{"TestHelperOne TestHelperTwo"}; !slices.Equal(groups, want) {
		t.Errorf("the tests that share a written variable are %v, want %v: the report is over top-level tests alone", groups, want)
	}
}

func TestTheNamesOfTheSubtestsAreTheNamesGoReports(t *testing.T) {
	c := newCheckout(t, subtestFixture)
	c.pkg = "./subs"
	keyed := slices.Sorted(maps.Keys(byName(c.run(engine()))))
	run := exec.Command("go", "test", "-count=1", "-v", c.pkg)
	run.Dir = c.dir
	out, err := run.Output()
	if err != nil {
		t.Fatalf("go test %s in %s: %v: %s", c.pkg, c.dir, err, out)
	}
	var ran []string
	for _, line := range strings.Split(string(out), "\n") {
		if name, ok := strings.CutPrefix(strings.TrimSpace(line), "--- PASS: "); ok {
			ran = append(ran, strings.Fields(name)[0])
		}
	}
	slices.Sort(ran)
	if len(ran) == 0 {
		t.Fatalf("the run of %s reported no test:\n%s", c.pkg, out)
	}
	unnamed := []string{"TestDynamic/chosen", "TestDynamic/looped", "TestDynamic/looped#01", "TestEscape/kept", "TestNames/a/b#01"}
	for _, name := range keyed {
		if !slices.Contains(ran, name) {
			t.Errorf("%s has a key, and the run of the package reports no test of that name: %v", name, ran)
		}
	}
	for _, name := range ran {
		if !slices.Contains(keyed, name) && !slices.Contains(unnamed, name) {
			t.Errorf("the run reports %s, which has no key and is not one the analysis leaves out (%v)", name, unnamed)
		}
	}
	for _, name := range unnamed {
		if !slices.Contains(ran, name) {
			t.Errorf("the run reports no %s, so the names the analysis leaves out are not what this fixture runs: %v", name, ran)
		}
		if slices.Contains(keyed, name) {
			t.Errorf("%s has a key, though no source names it", name)
		}
	}
}

func TestASubtestOfATestOfTwoPackagesCoversBoth(t *testing.T) {
	const inside = "package subs\n\nimport \"testing\"\n\nfunc TestSiblings(t *testing.T) {\n\tt.Run(\"first\", func(t *testing.T) {\n\t\tif first() != 1 {\n\t\t\tt.Fatal(\"first\")\n\t\t}\n\t})\n}\n"
	const outside = "package subs_test\n\nimport \"testing\"\n\nfunc TestSiblings(t *testing.T) {\n\tt.Run(\"first\", func(t *testing.T) {\n\t\tt.Log(\"outside\")\n\t})\n}\n"
	c := newCheckout(t, map[string]string{
		"subs/subs.go":         "package subs\n\nfunc first() int { return 1 }\n",
		"subs/subs_test.go":    inside,
		"subs/outside_test.go": outside,
	})
	c.pkg = "./subs"
	c.steps([]string{"TestSiblings", "TestSiblings/first"}, []step{
		{"the closure of the test of the package itself", func() { c.edit("subs/subs_test.go", "first() != 1", "first() != 0") },
			[]string{"TestSiblings", "TestSiblings/first"}},
		{"the closure of the test of the external test package", func() { c.edit("subs/outside_test.go", "\"outside\"", "\"other\"") },
			[]string{"TestSiblings", "TestSiblings/first"}},
	})
}

func TestTheWalkNamesWhatItReadsBeforeAHelperCallsItselfAgain(t *testing.T) {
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
	if got := slices.Sorted(maps.Keys(byName(res))); !slices.Equal(got, want) {
		t.Fatalf("the tests of a binary whose helpers call each other are %v, want %v: a run of them registers that name again under a number, and a numbered name has no key", got, want)
	}
	c.edit("subs/subs_test.go", "first() != 1", "first() != 0")
	if got := changedTests(res, c.run(engine())); !slices.Equal(got, want) {
		t.Fatalf("an edit in the closure a helper of a cycle registers changed %v, want %v", got, want)
	}
}

func TestASubtestNamedLikeANumberedOneLeavesItsParentWithoutNames(t *testing.T) {
	c := newCheckout(t, map[string]string{
		"subs/subs.go": "package subs\n\nfunc first() int { return 1 }\n",
		"subs/subs_test.go": `package subs

import "testing"

func TestAmbiguous(t *testing.T) {
	t.Run("same", func(t *testing.T) {
		if first() != 1 {
			t.Fatal("first")
		}
	})
	t.Run("same#01", func(t *testing.T) {
		t.Log("explicit")
	})
}
`,
	})
	c.pkg = "./subs"
	res := c.run(engine())
	if got, want := slices.Sorted(maps.Keys(byName(res))), []string{"TestAmbiguous"}; !slices.Equal(got, want) {
		t.Fatalf("the tests of a parent whose names testing numbers against each other are %v, want %v", got, want)
	}
	c.edit("subs/subs_test.go", "\"explicit\"", "\"other\"")
	if got, want := changedTests(res, c.run(engine())), []string{"TestAmbiguous"}; !slices.Equal(got, want) {
		t.Fatalf("an edit in a closure of such a parent changed %v, want %v", got, want)
	}
}

func TestTheGraphNamesTheSubtestsOfABinaryOnce(t *testing.T) {
	c := newCheckout(t, subtestFixture)
	c.pkg = "./subs"
	res := c.run(engine())
	bin, err := golist.Load(context.Background(), c.dir, c.pkg, golist.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(bin.Tests) == 0 {
		t.Fatal("the binary holds no test package")
	}
	seen := map[string]bool{}
	for _, k := range res.Tests {
		if seen[k.Name] {
			t.Errorf("%s is listed twice", k.Name)
		}
		seen[k.Name] = true
		if len(k.Key) != 64 {
			t.Errorf("%s has no key: %q %q", k.Name, k.Key, k.Unknown)
		}
	}
}
