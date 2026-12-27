// Package lib is the package the fixture's package under test imports, so a run that keys that
// package reads this one as well.
package lib

// Greeting is the word Greet answers with.
const Greeting = "hello"

// Greeter answers with a greeting.
type Greeter interface{ Greet() string }

// English greets in English.
type English struct{}

// Greet returns the English greeting.
func (English) Greet() string { return Greeting }

// Say returns the greeting of g.
func Say(g Greeter) string { return g.Greet() }

// Add returns a + b.
func Add(a, b int) int { return a + b }
