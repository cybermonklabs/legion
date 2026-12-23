// Package plantrig stands in for a test helper only package api's test files import: it is in the
// program of api's test pass, outside the server's production closure, so its call of a seam's
// setter leaves the seam one.
package plantrig

import "github.com/sjawhar/envoy/internal/dispatch/plantinert"

// Rig sets a Client's other hook, the test seam Census.Seams names.
func Rig(c *plantinert.Client) { c.SetOtherForTest(func() {}) }
