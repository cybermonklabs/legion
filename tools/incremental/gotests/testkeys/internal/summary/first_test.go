package summary

import (
	"slices"
	"strings"
	"testing"
)

// TestAFirstValueIsQuietOnlyWhereItsFormIsAllowed gives one variable of each form. want is what keeps it from being quiet, empty
// where nothing does, and "-" where the initializer does not run at all. "reads" is for one that takes the value of another variable.
func TestAFirstValueIsQuietOnlyWhereItsFormIsAllowed(t *testing.T) {
	errors, errorsPkg := check(t, nil, "errors", map[string]string{"e.go": `package errors
func New(text string) error { return nil }
func Other(text string) error { return nil }
var Hook func() int
`})
	_ = errors
	const head = `package p
import "errors"
type S struct{ N int; P *S; F func() int }
func (s S) M() int { return s.N }
func (s *S) Q() int { return s.N }
type I interface{ M() int }
func f() int { return 1 }
func g[T any](x T) T { return x }
var n = 3
var s = S{N: 1}
var ps = &s
var list = []int{1, 2}
var c chan int
var key I = s
`
	for _, one := range []struct{ value, want string }{
		{`7`, "-"},
		{`f`, "-"},
		{`func() int { return f() }`, "-"},
		{`errors.New("x")`, ""},
		{`(errors.New)("x" + "y")`, ""},
		{`[]error{errors.New("x"), nil}`, ""},
		{`map[string]error{"a": errors.New("x")}`, ""},
		{`struct{ e error }{errors.New("x")}`, ""},
		{`&S{F: func() int { return f() }, P: &S{N: n}}`, "reads"},
		{`[]any{func() int { return n }, errors.New("x")}`, ""},
		{`[]any{S{N: 1}, errors.New("x")}`, ""},
		{`n`, "reads"},
		{`n + 2*n - 1`, "reads"},
		{`n == 3`, "reads"},
		{`-n`, "reads"},
		{`s.N`, "reads"},
		{`S.M`, ""},
		{`(*S).Q`, ""},
		{`errors.Hook`, "reads"},
		{`len(list)`, "reads"},
		{`append([]int(nil), 1)`, "a call of append"},
		{`make([]int, n)`, "make with a size that is no constant"},
		{`float64(n)`, "reads"},
		{`[]byte(errors.New("x").Error())`, "a call of (error).Error"},
		{`[2]int(list)`, "a conversion of a slice to an array"},
		{`f()`, "a call of p.f"},
		{`g(1)`, "a call of p.g"},
		{`g[int](1)`, "a call of p.g"},
		{`[]int{1, f()}`, "a call of p.f"},
		{`errors.Other("x")`, "a call of errors.Other"},
		{`errors.Hook()`, "a call of a value"},
		{`func() int { return f() }()`, "a call of a value"},
		{`s.M()`, "a call of (p.S).M"},
		{`s.M`, "a method value"},
		{`ps.N`, "a field behind a pointer"},
		{`*ps`, "another form"},
		{`list[0]`, "another form"},
		{`list[:1]`, "another form"},
		{`key.(S)`, "another form"},
		{`<-c`, "a receive"},
		{`n / n`, "the operator /"},
		{`1 << n`, "the operator <<"},
		{`key == key`, "a comparison of values that are no basic ones"},
		{`map[any]int{key: 1}`, "a key of a map that is no basic value"},
	} {
		s, _ := check(t, pkgs{"errors": errorsPkg}, "p", map[string]string{"a.go": head + "var x = " + one.value + "\nvar _ = errors.New\n"})
		d := decl(t, s, "p.x")
		got := strings.Join(d.Blocks, ", ")
		if got == "" && d.Reads {
			got = "reads"
		}
		if !d.Runs {
			got = "-"
			if len(d.Blocks) > 0 {
				t.Errorf("%s does not run and is blocked by %q", one.value, d.Blocks)
			}
		}
		if got != one.want {
			t.Errorf("var x = %s: %q, want %q", one.value, got, one.want)
		}
		if !slices.IsSorted(d.Blocks) {
			t.Errorf("%s: %q is not in order", one.value, d.Blocks)
		}
	}
}
