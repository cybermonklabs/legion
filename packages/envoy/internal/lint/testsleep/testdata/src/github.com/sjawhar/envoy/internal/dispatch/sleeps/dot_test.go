package sleeps

import (
	"testing"
	. "time"
)

func TestADotImport(t *testing.T) {
	Sleep(Millisecond)     // want `^testsleep: internal/dispatch/sleeps/dot_test\.go sleeps \(time\.Sleep\), and sleeps\.txt does not list the file`
	<-Tick(Millisecond)    // want `^testsleep: internal/dispatch/sleeps/dot_test\.go sleeps \(<-time\.Tick\)`
	_ = naps{Sleep: Sleep} // want `^testsleep: internal/dispatch/sleeps/dot_test\.go sleeps \(time\.Sleep taken as a value\)`
}
