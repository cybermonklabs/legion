// Package pmdoc declares a check that api reaches through docs.
package pmdoc

// WithinDepth is exported so docs calls it; its unexported twin is the check api cites.
func WithinDepth() bool { return withinDepth() }

func withinDepth() bool { return true }
