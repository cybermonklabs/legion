package run

// Handler holds a function literal.
var Handler = func() int { return 5 }

// Handlers holds a literal that runs another.
var Handlers = map[string]func() int{
	"nested": func() int { return func() int { return 6 }() },
}

var first, second = func() int { return 1 }, func() int { return 2 }

var paired, alsoPaired = pair(func() int { return 7 })

func pair(f func() int) (func() int, func() int) { return f, f }

var registered []func() int

var _ = register(func() int { return 8 })

func register(f func() int) int {
	registered = append(registered, f)
	return len(registered)
}

var installed func() int

// Install keeps a literal of its own for whichever test calls Installed.
func Install() { installed = func() int { return 9 } }

// Installed runs what Install kept.
func Installed() int { return installed() }
