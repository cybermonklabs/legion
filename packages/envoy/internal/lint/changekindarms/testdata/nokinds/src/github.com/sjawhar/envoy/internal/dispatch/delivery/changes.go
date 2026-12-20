// Package delivery has lost its kinds of change.
package delivery

// Change is one row of the change log.
type Change struct {
	Kind string
}

// Retention is no kind of change.
const Retention = 24
