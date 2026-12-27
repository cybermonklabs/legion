package keys

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

const checks = `package third

import (
	"testing"

	"example.com/third/deeper"
)

type TestingT interface {
	Errorf(format string, args ...any)
	FailNow()
}

func Equal(t TestingT, want, got int) {
	if h, ok := t.(interface{ Helper() }); ok {
		h.Helper()
	}
	if want != got {
		t.Errorf("%d is not %d", got, want)
		deeper.Stop(t)
	}
}

func Later(t *testing.T, done func()) {
	t.Cleanup(done)
	go func() { _ = t.Failed() }()
}

func Suite(t TestingT, run func(t *testing.T)) {
	if r, ok := t.(interface {
		Run(name string, f func(t *testing.T)) bool
	}); ok {
		r.Run("own", run)
	}
}

type Assertions struct{ t TestingT }

func New(t TestingT) *Assertions { return &Assertions{t: t} }

func (a *Assertions) Equal(want, got int) { Equal(a.t, want, got) }

func Each(run func(name string, f func(t *testing.T)) bool) {}

func Conformance(t *testing.T) {
	t.Run("reads", func(t *testing.T) { t.Run("again", func(t *testing.T) {}) })
}
`

var handedModule = map[string]string{
	"third.go":         checks,
	"deeper/deeper.go": "package deeper\n\nfunc Stop(t interface{ FailNow() }) { t.FailNow() }\n",
}

var handedUser = map[string]string{
	"use/use.go": `package use

func own() int { return 1 }

func beside() int { return 1 }

func done() int { return 1 }

func suite() int { return 1 }

func unrelated() int { return 1 }
`,
	"use/use_test.go": `package use

import (
	"testing"

	"example.com/third"
)

func TestReports(t *testing.T) {
	third.Equal(t, 1, beside())
	t.Run("own", func(t *testing.T) { third.Equal(t, 1, own()) })
	t.Run("next", func(t *testing.T) {
		third.Equal(t, 1, 1)
		t.Run("deep", func(t *testing.T) {})
	})
}

func TestLater(t *testing.T) {
	func() {
		third.Later(t, func() { third.Equal(t, 1, done()) })
	}()
	t.Run("own", func(t *testing.T) {})
}

func TestSuite(t *testing.T) {
	third.Suite(t, func(t *testing.T) { third.Equal(t, 1, suite()) })
	t.Run("own", func(t *testing.T) {})
}

func TestKeeps(t *testing.T) {
	require := third.New(t)
	t.Run("own", func(t *testing.T) { require.Equal(1, 1) })
}

func TestPart(t *testing.T) {
	t.Run("own", func(t *testing.T) { _ = third.New(t) })
}

func TestGives(t *testing.T) {
	third.Each(t.Run)
	t.Run("own", func(t *testing.T) {})
}

func TestConforms(t *testing.T) { third.Conformance(t) }
`,
}

// A test that is given to a function of another module leaves the names beside the call a key only
// where the code of that function, at the version the binary links, leads to no use of the method Run.
func TestAFunctionOfAnotherModuleThatGetsATestIsReadForWhatItDoesWithIt(t *testing.T) {
	t.Parallel()
	proxy := t.TempDir()
	module(t, proxy, "v1.0.0", handedModule)
	changed := maps.Clone(handedModule)
	changed["deeper/deeper.go"] = `package deeper

import "testing"

func Stop(t interface{ FailNow() }) {
	if t, ok := t.(*testing.T); ok {
		t.Run("own", func(t *testing.T) { t.Fatal("deeper") })
	}
	t.FailNow()
}
`
	module(t, proxy, "v1.1.0", changed)
	c := newUser(t, proxy, handedUser)
	const conforms = "example.com/third.Conformance, a function of another module, registers it"
	refused := map[string]string{
		"TestSuite/own":            "code that runs beside it uses example.com/third.Suite, which uses the method Run of a test",
		"TestGives/own":            "code that runs beside it uses example.com/third.Each, which uses the method Run of a test",
		"TestConforms/reads":       conforms,
		"TestConforms/reads/again": "the subtest around it has no key: " + conforms,
	}
	last := c.steps([]string{"TestConforms", "TestGives", "TestKeeps", "TestKeeps/own", "TestLater", "TestLater/own", "TestPart", "TestPart/own", "TestReports",
		"TestReports/next", "TestReports/next/deep", "TestReports/own", "TestSuite"}, []step{
		// The function holds the test at a time the source does not say, so each name of the scope
		// that gave it the test holds every closure of the scope.
		{"a closure beside such a call", func() { c.edit("use/use.go", "own() int { return 1", "own() int { return 2") },
			[]string{"TestReports", "TestReports/next", "TestReports/next/deep", "TestReports/own"}},
		{"what the call is given", func() { c.edit("use/use.go", "beside() int { return 1", "beside() int { return 2") },
			[]string{"TestReports", "TestReports/next", "TestReports/next/deep", "TestReports/own"}},
		{"a function that the other module calls later", func() { c.edit("use/use.go", "done() int { return 1", "done() int { return 2") },
			[]string{"TestLater", "TestLater/own"}},
		{"a function that the other module runs as a subtest", func() { c.edit("use/use.go", "suite() int { return 1", "suite() int { return 2") },
			[]string{"TestSuite"}},
		{"a function that no test uses", func() { c.edit("use/use.go", "unrelated() int { return 1", "unrelated() int { return 2") }, nil},
	})
	if got := withoutKey(last); !maps.Equal(got, refused) {
		t.Errorf("the names without a key are %v, want %v", got, refused)
	}
	c.edit("go.mod", "v1.0.0", "v1.1.0")
	moved := c.run(engine())
	const deeper = "code that runs beside it uses example.com/third.Equal, which uses example.com/third/deeper.Stop, which uses the method Run of a test"
	want := maps.Clone(refused)
	for _, name := range []string{"TestLater/own", "TestReports/own", "TestReports/next", "TestReports/next/deep"} {
		want[name] = deeper
	}
	want["TestKeeps/own"] = "code that runs beside it uses example.com/third.New, which uses example.com/third.Assertions, which uses example.com/third.(Assertions).Equal, " +
		"which uses example.com/third.Equal, which uses example.com/third/deeper.Stop, which uses the method Run of a test"
	if got := withoutKey(moved); !maps.Equal(got, want) {
		t.Errorf("at a version whose code registers a subtest the names without a key are %v, want %v", got, want)
	}
	if got := changedTests(last, moved); len(got) != len(moved.Tests)-len(refused) {
		t.Errorf("another version of the module moved the keys of %v, want those of every test", got)
	}
}

// A module whose initialization gives its code away can run it for any test of a binary that links
// the module, also for one that uses nothing of it.
func TestAModuleWhoseInitializationGivesItsCodeAwayLeavesNoNameOfTheBinaryAKey(t *testing.T) {
	t.Parallel()
	proxy := t.TempDir()
	quiet := map[string]string{"third.go": "package third\n\nfunc N() int { return 1 }\n\nvar Take func(v any)\n", "driver/driver.go": `package driver

import "testing"

func Take(v any) {
	if t, ok := v.(*testing.T); ok {
		t.Run("taken", func(t *testing.T) {})
	}
}
`}
	module(t, proxy, "v1.0.0", quiet)
	gives := maps.Clone(quiet)
	gives["driver/driver.go"] = strings.Replace(quiet["driver/driver.go"], "import \"testing\"\n", "import (\n\t\"testing\"\n\n\t\"example.com/third\"\n)\n\nfunc init() { third.Take = Take }\n", 1)
	module(t, proxy, "v1.1.0", gives)
	c := newUser(t, proxy, map[string]string{"use/use.go": "package use\n", "use/use_test.go": `package use

import (
	"testing"

	"example.com/third"
	_ "example.com/third/driver"
)

func TestTakes(t *testing.T) {
	if third.Take != nil {
		third.Take(t)
	}
	t.Run("own", func(t *testing.T) {})
}
`})
	before := c.run(engine())
	if got, want := keyedNames(before), []string{"TestTakes", "TestTakes/own"}; !slices.Equal(got, want) {
		t.Errorf("without the initialization the names with a key are %v, want %v", got, want)
	}
	c.edit("go.mod", "v1.0.0", "v1.1.0")
	const why = "the binary runs the initialization of example.com/third/driver, which uses example.com/third/driver.Take, which uses the method Run of a test"
	if got, want := withoutKey(c.run(engine())), map[string]string{"TestTakes/own": why}; !maps.Equal(got, want) {
		t.Errorf("with the initialization the names without a key are %v, want %v", got, want)
	}
	if got := ranNames(t, c); !slices.Contains(got, "TestTakes/taken") {
		t.Errorf("the run reports %v, so the module registers nothing and the case shows nothing", got)
	}

	// Our own initialization can give such code away as well.
	c.edit("go.mod", "v1.1.0", "v1.0.0")
	c.edit("use/use_test.go", `_ "example.com/third/driver"`, `"example.com/third/driver"`)
	c.edit("use/use_test.go", "func TestTakes(", "func init() { third.Take = driver.Take }\n\nfunc TestTakes(")
	const ours = "code that runs beside it uses example.com/third/driver.Take, which uses the method Run of a test"
	if got, want := withoutKey(c.run(engine())), map[string]string{"TestTakes/own": ours}; !maps.Equal(got, want) {
		t.Errorf("with our own initialization the names without a key are %v, want %v", got, want)
	}
}

func TestTheCodeOfAnotherModuleIsReadOnceForEveryPackageThatGivesItATest(t *testing.T) {
	t.Parallel()
	proxy := t.TempDir()
	module(t, proxy, "v1.0.0", handedModule)
	c := newUser(t, proxy, map[string]string{"use/use.go": handedUser["use/use.go"], "use/use_test.go": `package use

import (
	"testing"

	"example.com/third"
)

func TestReports(t *testing.T) {
	third.Equal(t, 1, own())
	t.Run("own", func(t *testing.T) {})
}
`})
	e := engine()
	first := c.run(e)
	if !slices.Contains(first.Analysed, "example.com/third") {
		t.Fatalf("the first run analysed %v, want the module's package among them", analysed(first))
	}
	c.edit("use/use_test.go", "third.Equal(t, 1, own())", "third.Suite(t, nil)")
	kept := c.run(e)
	if got, want := analysed(kept), []string{"example.com/fixture/use [example.com/fixture/use.test]"}; !slices.Equal(got, want) {
		t.Errorf("a run after an edit that gives the test to another function of the module analysed %v, want %v", got, want)
	}
	if got := withoutKey(kept)["TestReports/own"]; !strings.HasSuffix(got, "third.Suite, which uses the method Run of a test") {
		t.Errorf("TestReports/own has no key because %q, want what the stored reading of the module says", got)
	}
	fresh := *e
	fresh.Fresh = true
	if got := changedTests(kept, c.run(&fresh)); len(got) != 0 {
		t.Errorf("the keys from the store differ from the keys from nothing for %v", got)
	}
}
