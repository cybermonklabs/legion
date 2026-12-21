package sleeps_test

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/sleeps"
)

func TestAnExternalTestPackage(t *testing.T) {
	sleeps.Settle()
	time.Sleep(time.Millisecond) // want `^testsleep: internal/dispatch/sleeps/external_test\.go sleeps \(time\.Sleep\), and sleeps\.txt does not list the file`
}
