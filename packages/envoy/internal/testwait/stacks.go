package testwait

import (
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	shared "github.com/sjawhar/envoy/testwait"
)

func printStacks(t testing.TB, stacks string) { shared.Print(t, stacks) }

// fail fails t with text through t.Fatalf and, once t has failed, prints wait's diagnostics after
// that line (shared.Fail).
func fail(t testing.TB, text string, wait shared.Wait) {
	t.Helper()
	shared.Fail(t, text, wait)
}

func watchBound(t testing.TB, function string, end time.Time, span bool, endDescription, site string) {
	shared.Watch(t, shared.Bound{Function: function, End: end, Span: span, EndDescription: endDescription, Site: site})
}

// callerSite is the source line that asked this package for a bound: the first frame of the
// calling goroutine's stack that is not a function of this package, or is one of its _test.go
// files. A member that takes its bound from another inside the package (UntilGiveUp from Bounded,
// HeldBeforeGiveUp and Received from UntilGiveUp, EndsByItsDeadline from Received, RunChild from
// Context) so names its own caller's line, at whatever depth the bound was taken, not a line of
// stall.go or child.go.
func callerSite() string {
	pcs := make([]uintptr, 32)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs)])
	for {
		frame, more := frames.Next()
		if !strings.HasPrefix(frame.Function, packagePrefix) || strings.HasSuffix(frame.File, "_test.go") {
			return filepath.Base(frame.File) + ":" + strconv.Itoa(frame.Line)
		}
		if !more {
			return "an unknown line"
		}
	}
}

// packagePrefix begins the name of each function of this package, its closures and the instances
// of its generic functions among them.
var packagePrefix = reflect.TypeOf(clockBox{}).PkgPath() + "."
