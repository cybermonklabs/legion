//go:build natslive && markcheck_scaled

package markcheck

import "github.com/sjawhar/envoy/internal/fanout/fanouttest"

// A scaled run, a case's small case, takes every setting at a quarter of its record value.
func init() {
	scale, scaleAllowed = fanouttest.Scaled(0.25), true
}
