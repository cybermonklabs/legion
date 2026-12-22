// Package apicode declares the codes, so it spells each wire name.
package apicode

// Code is a refusal's code.
type Code struct{ name string }

// Name is the name /api/v2 answers.
func (c Code) Name() string { return c.name }

func both(name string) Code { return Code{name: name} }

// NotFound is a code.
var NotFound = both("NOT_FOUND")

const notFound = "NOT_FOUND" // allowed: package apicode itself

func isNotFound(name string) bool { return name == "NOT_FOUND" } // allowed: package apicode itself
