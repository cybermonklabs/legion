// Package apicode declares the codes.
package apicode

// Code is a refusal's code.
type Code struct{ name string }

var DatabaseUnavailable = Code{name: "DATABASE_UNAVAILABLE"}
