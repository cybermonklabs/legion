// Package docs declares checks of each kind of declaration that api's comments cite.
package docs

import "github.com/sjawhar/envoy/internal/dispatch/pmdoc"

// Checker holds a check as a field and as a method.
type Checker struct {
	refuseLarge bool
}

func (Checker) withinBudget() bool { return pmdoc.WithinDepth() }

var refuseEmpty = 1

const withinLimit = 2

// Check runs the checks.
func Check() bool {
	return refuseBlockPointers() && refuseEmpty+withinLimit > 0 && Checker{}.withinBudget()
}

func refuseBlockPointers() bool { return true }

func refuseStale_shape() bool { return true }

// refuseShape is a check written as a type.
type refuseShape struct{}

var _ = refuseShape{}
