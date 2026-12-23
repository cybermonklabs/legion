package nogotest

import "time"

// WaitOnDarwin sleeps in a file that no linux build compiles: nogo gives it to the analyzers as one
// of the files the build leaves out (IgnoredFiles), as go vet does.
func WaitOnDarwin() {
	time.Sleep(time.Millisecond)
}
