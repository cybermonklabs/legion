package api

import "github.com/sjawhar/envoy/internal/dispatch/legionfacts"

// computeForATest computes the facts as a test does on purpose.
func computeForATest() legionfacts.Row {
	return legionfacts.ComputeProject("p") // allowed: a test file is off the read path
}
