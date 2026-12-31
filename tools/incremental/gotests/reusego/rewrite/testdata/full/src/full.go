// Package full holds one of each shape the rewriter decides about.
package full

import (
	"strings"
	_ "unsafe"
)

// Counter counts.
type Counter struct {
	n int
}

// New returns a counter that starts at n.
func New(n int) *Counter { return &Counter{n: n} }

// Value is a method on a value receiver.
func (c Counter) Value() int { return c.n }

// Add is a method on a pointer receiver.
func (c *Counter) Add(n int) { c.n += n }

// Pair holds two of one type.
type Pair[T any] struct {
	first, second T
}

// Second is a method on a generic type.
func (p *Pair[T]) Second() T { return p.second }

// Map is a generic function.
func Map[T, U any](in []T, f func(T) U) []U {
	out := make([]U, 0, len(in))
	for _, v := range in {
		out = append(out, f(v))
	}
	return out
}

var registered []string

func init() { registered = append(registered, "first") }

func init() { registered = append(registered, "second") }

func _() { _ = strings.TrimSpace(" ") }

func _() {}

//go:nosplit
func Tight(p *int) int { return *p }

//go:noinline
func Loose(n int) int { return n + 1 }

//go:linkname hidden
func hidden() string { return "hidden" }

// Assembled is written in assembly.
func Assembled(n int) int

// Suite registers subtests somewhere else.
type Suite struct{}

// Run registers one, and is not the Run of a *testing.T.
func (s Suite) Run(name string, f any) bool { return name != "" && f != nil }
