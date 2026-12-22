// Package apicode declares the codes.
package apicode

// Code is a refusal's code.
type Code struct{ name string }

// Name is the name /api/v2 answers.
func (c Code) Name() string { return c.name }

var (
	DatabaseUnavailable = Code{name: "DATABASE_UNAVAILABLE"}
	InternalError       = Code{name: "INTERNAL"}
)

func unavailable() Code { return DatabaseUnavailable } // allowed: package apicode itself
