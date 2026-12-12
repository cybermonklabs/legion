//go:build !testhooks

package embedqueue

// fillMadeToFail answers nil: the production build makes no fill of the coverage counts fail
// (CountsDeps.fill). The testhooks build's twin reads FailCoverageFillsForTest.
func fillMadeToFail() error { return nil }
