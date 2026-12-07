package testwait

import (
	"reflect"
	"testing"

	shared "github.com/sjawhar/envoy/testwait"
)

// fail fails t with text through t.Fatalf and, once t has failed, prints wait's diagnostics after
// that line (shared.Fail).
func fail(t testing.TB, text string, wait shared.Wait) {
	t.Helper()
	shared.Fail(t, text, wait)
}

// callerSite is the source line that asked this package for a bound: the first frame of the
// calling goroutine's stack that is not a function of this package, or is one of its _test.go
// files (shared.CallerSite). A member that takes its bound from another inside the package
// (UntilGiveUp from Bounded, HeldBeforeGiveUp and Received from UntilGiveUp, EndsByItsDeadline from
// Received, RunChild from Context) so names its own caller's line, at whatever depth the bound was
// taken, not a line of stall.go or child.go.
func callerSite() string { return shared.CallerSite(packagePrefix) }

// packagePrefix begins the name of each function of this package, its closures and the instances
// of its generic functions among them.
var packagePrefix = reflect.TypeOf(clockBox{}).PkgPath() + "."
