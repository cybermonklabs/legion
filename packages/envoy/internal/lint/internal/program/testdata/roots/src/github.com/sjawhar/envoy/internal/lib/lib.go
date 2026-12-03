// Package lib is no root: no pass of it but its test variant holds a _test.go file.
package lib

// Append appends an event.
func Append() { _ = "insert into events (id) values ($1)" }
