package sleeps

import (
	"testing"
	clock "time"

	wait "github.com/sjawhar/envoy/internal/testwait"
)

func TestAnAliasedImport(t *testing.T) {
	clock.Sleep(clock.Millisecond)   // want `^testsleep: internal/dispatch/sleeps/alias_test\.go sleeps \(time\.Sleep\), and sleeps\.txt does not list the file`
	wait.Pause(clock.Millisecond)    // want `^testsleep: internal/dispatch/sleeps/alias_test\.go sleeps \(testwait\.Pause\)`
	<-clock.After(clock.Millisecond) // want `^testsleep: internal/dispatch/sleeps/alias_test\.go sleeps \(<-time\.After\)`
}
