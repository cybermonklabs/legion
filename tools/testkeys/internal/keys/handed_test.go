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
// where the code of that function, at the version the binary links, registers no subtest with it and
// keeps it for no code that could.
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
	const (
		gives    = "the code that registers it gives its test to example.com/third."
		conforms = "example.com/third.Conformance, a function of another module, registers it"
	)
	refused := map[string]string{
		"TestSuite/own":            gives + "Suite, which calls its method Run",
		"TestKeeps/own":            gives + "New, which keeps it in a value",
		"TestGives/own":            "the code that registers it gives the method Run of its test to example.com/third.Each, which can call it",
		"TestConforms/reads":       conforms,
		"TestConforms/reads/again": "the subtest around it has no key: " + conforms,
	}
	last := c.steps([]string{"TestConforms", "TestGives", "TestKeeps", "TestLater", "TestLater/own", "TestPart", "TestPart/own", "TestReports",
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
	const deeper = "the code that registers it gives its test to example.com/third.Equal, which gives it to example.com/third/deeper.Stop, which calls its method Run"
	want := maps.Clone(refused)
	for _, name := range []string{"TestLater/own", "TestReports/own", "TestReports/next", "TestReports/next/deep"} {
		want[name] = deeper
	}
	if got := withoutKey(moved); !maps.Equal(got, want) {
		t.Errorf("at a version whose code registers a subtest the names without a key are %v, want %v", got, want)
	}
	if got := changedTests(last, moved); len(got) != len(moved.Tests)-len(refused) {
		t.Errorf("another version of the module moved the keys of %v, want those of every test", got)
	}
}

func TestAnEditThatFailsASubtestBesideACallOfAnotherModuleMovesItsKey(t *testing.T) {
	t.Parallel()
	proxy := t.TempDir()
	module(t, proxy, "v1.0.0", handedModule)
	stricter := maps.Clone(handedModule)
	stricter["third.go"] = strings.Replace(checks, "want != got", "want == got", 1)
	module(t, proxy, "v1.1.0", stricter)
	c := newUser(t, proxy, handedUser)
	c.turns(map[string]func(c *checkout) []string{
		"what the call is given": func(c *checkout) []string {
			c.edit("use/use.go", "own() int { return 1", "own() int { return 2")
			return []string{"TestReports/own"}
		},
		"the version of the module": func(c *checkout) []string {
			c.edit("use/use.go", "beside() int { return 1", "beside() int { return 2")
			c.edit("go.mod", "v1.0.0", "v1.1.0")
			return []string{"TestReports/own", "TestReports/next"}
		},
	})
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
	if got := withoutKey(kept)["TestReports/own"]; !strings.HasSuffix(got, "third.Suite, which calls its method Run") {
		t.Errorf("TestReports/own has no key because %q, want what the stored reading of the module says", got)
	}
	fresh := *e
	fresh.Fresh = true
	if got := changedTests(kept, c.run(&fresh)); len(got) != 0 {
		t.Errorf("the keys from the store differ from the keys from nothing for %v", got)
	}
}
