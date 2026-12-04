// Package graphstore holds the author rule and the test of whether a record names a credential.
package graphstore

// Actor is a credential.
type Actor struct{ ID string }

// ProvesAuthor is the author rule.
func ProvesAuthor(a Actor) bool { return a.ID != "" }

// NamesCredential is whether a record names a credential.
func NamesCredential(a Actor) bool { return a.ID != "" }
