package groups_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/incremental/gotests/groups"
	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/analysis"
)

// few is a program with n functions of ours, which are its tests.
func few(n int) string {
	var b strings.Builder
	b.WriteString("package m\n\nimport \"testing\"\n")
	for i := range n {
		fmt.Fprintf(&b, "\nfunc Test%d(t *testing.T) { t.Log(%d) }\n", i, i)
	}
	return b.String()
}

// TestAProgramWithFewFunctionsSaysWhatItRan has up to five functions. The linker can name the end of up to three counters as their begin.
func TestAProgramWithFewFunctionsSaysWhatItRan(t *testing.T) {
	for n := 1; n <= 5; n++ {
		dir := t.TempDir()
		write(t, dir, "go.mod", "module example.com/m\n\ngo 1.26\n")
		write(t, dir, "m_test.go", few(n))
		b, p := load(t, dir, analysis.Options{})
		for i := range n {
			r := record(t, dir, b, p, false, fmt.Sprintf("Test%d", i))
			if len(r.Ran) != 1 {
				t.Errorf("of %d functions one ran, and the record of Test%d has %d", n, i, len(r.Ran))
			}
		}
	}
}

// generic has generic functions and a generic type, some of them kept out of their callers, and tests that use them in several ways.
var generic = map[string]string{
	"go.mod": "module example.com/m\n\ngo 1.26\n",
	"low/low.go": `package low

//go:noinline
func Sum[T int | float64](all []T) (sum T) {
	for _, one := range all {
		sum += one
	}
	return sum
}

func Small[T any](v T) []T { return []T{v} }

// Later gives a function without a name.
func Later[T any](v T) func() T { return func() T { return v } }

type Box[T any] struct{ In T }

//go:noinline
func (b *Box[T]) Get() T { return b.In }

func (b Box[T]) Full() bool { return true }

type Getter interface{ Get() int }

// Held has its value from the linker.
var Held Getter = &Box[int]{In: 7}

func Plain() int { return 1 }
`,
	"m.go": `package m

import "example.com/m/low"

func own[T any](v T) T { return v }

func UsesSum() int   { return low.Sum([]int{1, 2}) }
func UsesSmall() int { return len(low.Small("a")) }
func UsesLater() int { return low.Later(3)() }
func UsesBox() int   { return (&low.Box[int]{In: 2}).Get() }
func UsesHeld() int  { return low.Held.Get() }
func UsesFull() bool { return low.Box[string]{}.Full() }
func UsesOwn() int   { return own(5) }
func UsesNone() int  { return low.Plain() }
`,
	"m_test.go": `package m

import "testing"

func TestSum(t *testing.T)   { t.Log(UsesSum()) }
func TestSmall(t *testing.T) { t.Log(UsesSmall()) }
func TestLater(t *testing.T) { t.Log(UsesLater()) }
func TestBox(t *testing.T)   { t.Log(UsesBox()) }
func TestHeld(t *testing.T)  { t.Log(UsesHeld()) }
func TestFull(t *testing.T)  { t.Log(UsesFull()) }
func TestOwn(t *testing.T)   { t.Log(UsesOwn()) }
func TestNone(t *testing.T)  { t.Log(UsesNone()) }
`,
}

// TestAGenericFunctionCountsForWhoeverLeadsToIt edits generic functions, of which no process says that they ran.
func TestAGenericFunctionCountsForWhoeverLeadsToIt(t *testing.T) {
	dir := t.TempDir()
	for name, text := range generic {
		write(t, dir, name, text)
	}
	b, p := load(t, dir, analysis.Options{})
	tests := []string{"TestSum", "TestSmall", "TestLater", "TestBox", "TestHeld", "TestFull", "TestOwn", "TestNone"}
	records := map[string]*groups.Record{}
	for _, test := range tests {
		records[test] = record(t, dir, b, p, false, test)
		for id := range records[test].Ran {
			if strings.HasSuffix(id, ".Sum") || strings.HasSuffix(id, ".Get") || strings.HasSuffix(id, ".own") {
				t.Errorf("the record of %s says that %s ran", test, id)
			}
		}
	}
	for _, c := range []struct {
		name, file, old, new string
		runs                 []string
	}{
		{"a generic function", "low/low.go", "sum += one", "sum -= one", []string{"TestSum"}},
		{"a generic function that is built into its callers", "low/low.go", "return []T{v}", "return []T{v, v}", []string{"TestSmall"}},
		{"a function in a generic one", "low/low.go", "func() T { return v }", "func() T { var none T; return none }", []string{"TestLater"}},
		{"a method of a generic type, which one calls by an interface", "low/low.go", "{ return b.In }", "{ var none T; return none }", []string{"TestBox", "TestHeld"}},
		{"a generic function of the package under test", "m.go", "{ return v }", "{ var none T; return none }", []string{"TestOwn"}},
		{"a function that is not generic", "low/low.go", "return 1", "return 2", []string{"TestNone"}},
	} {
		if strings.Count(generic[c.file], c.old) != 1 {
			t.Fatalf("%s: %q is %d times in %s", c.name, c.old, strings.Count(generic[c.file], c.old), c.file)
		}
		write(t, dir, c.file, strings.Replace(generic[c.file], c.old, c.new, 1))
		_, now := load(t, dir, analysis.Options{})
		var runs []string
		for _, test := range tests {
			if holds, _ := records[test].Holds(now); !holds {
				runs = append(runs, test)
			}
		}
		if !slices.Equal(runs, c.runs) {
			t.Errorf("after an edit of %s these run: %q, want %q", c.name, runs, c.runs)
		}
		write(t, dir, c.file, generic[c.file])
	}
}
