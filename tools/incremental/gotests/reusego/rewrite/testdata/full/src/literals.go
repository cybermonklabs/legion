package full

import "sort"

// Handler holds a function literal.
var Handler = func() int { return 5 }

var (
	// Plain holds no code.
	Plain = 1

	//go:generate echo grouped
	//go:noinline
	first, second = func() int { return 1 }, func() int { return 2 }

	paired, alsoPaired = pair(func() int { return 7 })
	_, _               = pair(func() int { return func() int { return 8 }() })
	_                  = func() {}
)

func pair(f func() int) (func() int, func() int) { return f, f }

// Never holds a literal that nothing runs.
const Never = len([1]func(){func() {}})

// Sized holds another.
type Sized [len([1]func(){func() {}})]int

// Sort runs a literal of its own, and keeps one.
func Sort(in []int) func() {
	sort.Slice(in, func(a, b int) bool { return in[a] < in[b] })
	return func() {}
}

//go:nosplit
func tight() func() { return func() {} }
