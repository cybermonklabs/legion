// Package apicode declares the codes, as literals of its own types.
package apicode

// Code is a refusal's code.
type Code struct{ name string }

// Condition is what a code is the answer to.
type Condition struct{ text string }

// NoRoute is a code, written as a literal in its own package.
var NoRoute = Code{name: "NO_ROUTE"}     // allowed: package apicode itself
var Missing = Condition{text: "missing"} // allowed: package apicode itself

func Relayed(name string, status int) Code { return Code{name: name} } // allowed: package apicode itself

// Name is the code's name.
func (c Code) Name() string { return c.name }
