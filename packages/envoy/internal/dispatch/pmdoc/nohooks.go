//go:build !testhooks

package pmdoc

// createsStaged answers false: the production build creates no element its manifest stages for
// the next version (refuseUncreatable). The testhooks build's twin reads CreateStagedForTest.
func createsStaged() bool { return false }
