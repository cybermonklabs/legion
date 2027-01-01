//go:build testhooks

package embedqueue

import (
	"testing"
	"time"
)

func withBeforeCoverageWait(_ testing.TB, deps Deps, hook func(bool)) Deps {
	deps.beforeCoverageWait = hook
	return deps
}

func withBeforeScanWait(_ testing.TB, deps Deps, hook func(time.Time, bool)) Deps {
	deps.beforeScanWait = hook
	return deps
}

func withBeforeScanRest(_ testing.TB, deps Deps, hook func()) Deps {
	deps.beforeScanRest = hook
	return deps
}

func withAfterRecountInputsLocked(_ testing.TB, deps CountsDeps, hook func()) CountsDeps {
	deps.afterRecountInputsLocked = hook
	return deps
}
