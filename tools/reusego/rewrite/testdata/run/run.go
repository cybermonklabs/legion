// Package run is the package the rewriter's behaviour test builds, runs and reads the record of.
package run

import "runtime"

// SourcePath answers the path the Go runtime names for this file. A package that reads a file
// beside its own source asks this of runtime.Caller, and the rewritten copy stands in a directory
// of the rewrite's own, so the copy must carry the path of the file a person wrote.
func SourcePath() string {
	_, file, _, _ := runtime.Caller(0)
	return file
}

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

// Map is a generic function.
func Map[T, U any](in []T, f func(T) U) []U {
	out := make([]U, 0, len(in))
	for _, v := range in {
		out = append(out, f(v))
	}
	return out
}

var started = New(1).Value()

// Started returns what this package's own variable was initialized to.
func Started() int { return started }

var order []string

func init() { order = append(order, "init") }

// Order returns what this package's initialization recorded.
func Order() []string { return order }

func _() {}

//go:nosplit
func Tight(n int) int { return n }
