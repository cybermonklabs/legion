// Package helpers holds the functions of another package whose records through's read.
package helpers // want `through Counter.Bump -1: writes` `through Fill 0: writes` `through Keep 0: returns` `through Sort 0: opens sort.Strings@0` `through Wrap 0: returns` `type Counter: methods=github.com/sjawhar/envoy/internal/through/helpers.Counter.Bump$` `type Wrapper: objects=string$`

import "sort"

// Counter counts.
type Counter struct{ n int }

// Bump writes through its receiver.
func (c *Counter) Bump() { c.n++ }

// Get only reads its receiver.
func (c *Counter) Get() int { return c.n }

// Fill writes an element of xs, which its caller's slice shares.
func Fill(xs []string) { xs[0] = "filled" }

// Keep returns xs.
func Keep(xs []string) []string { return xs }

// Sort hands xs to a function outside the module.
func Sort(xs []string) { sort.Strings(xs) }

// Read only reads xs.
func Read(xs []string) int { return len(xs) }

// Wrapper is a label and a rank.
type Wrapper struct {
	Label string
	Rank  *string
}

// Wrap makes a wrapper over rank.
func Wrap(rank *string) *Wrapper { return &Wrapper{Rank: rank} }
