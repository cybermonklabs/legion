package testwait

import (
	"testing"

	shared "github.com/sjawhar/envoy/testwait"
)

// Run runs m's tests with go test's alarm due by the end of bazel/sh/deadline.sh's budget, 5 s
// before its TERM, and returns m.Run's code: it is the shared package's Run (shared.Run says how
// and why), for this module's TestMains, which import this package. Every TestMain runs its tests
// through it, directly, through a closure it hands a helper (storetest.Run, cmdtest.Run), or
// through a helper that takes m (storetest.Main, testnats.Main, cmdtest.Main), and the check of
// the shared package's run_callers_test.go refuses any other use of m.Run.
func Run(m *testing.M) int { return shared.Run(m) }
