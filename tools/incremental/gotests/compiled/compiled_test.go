package compiled

import (
	"regexp"
	"testing"
)

// The compiler numbers what has no name of its own, and such a number moves with any function before it. All other names stay as they are.
func TestOnlyTheNumberOfWhatHasNoNameIsCutOff(t *testing.T) {
	said := regexp.MustCompile(`(\.\.[A-Za-z]+[._]?|\.glob\.\.func|\.init\.func)\d+$`)
	cut := 0
	for _, name := range []string{
		"a/b..stmp_12", "a/b..typeAssert.3", "a/b..interfaceSwitch.0", "a/b..gobytes.7", "a/b..dict.Show[int]", "a/b..dict.Show[a/b.T1]", "a/b..inittask", "a/b.init.0",
		"a/b.F", "a/b.F.func1", "a/b.F12", "a/b.x_12", "a/b..x1y2", "a/b..stmp_", "a/b..12", "a/b.._12", "..", "", "7", "a/b.glob..func3", "type:a/b.T1", "go:string.\"..x1\"",
	} {
		want := said.ReplaceAllString(name, "$1")
		if want != name {
			cut++
		}
		if got := string(unnumbered([]byte(name))); got != want {
			t.Errorf("%q becomes %q, not %q", name, got, want)
		}
	}
	if cut == 0 {
		t.Error("no name here has such a number")
	}
	if one, other := string(unnumbered([]byte("a/b.glob..func3.func1\u00b7f"))), string(unnumbered([]byte("a/b.glob..func12.func1\u00b7f"))); one != other {
		t.Errorf("what belongs to a function without a name is %q and, after more such functions, %q", one, other)
	}
}
