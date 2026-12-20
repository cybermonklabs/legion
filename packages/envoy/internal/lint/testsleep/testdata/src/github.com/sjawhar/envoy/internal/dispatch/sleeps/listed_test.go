package sleeps

import (
	"testing"
	"time"
)

// The list allows this file 1 sleep.
func TestAListedFileOverItsCount(t *testing.T) {
	time.Sleep(time.Millisecond)   // allowed: the one sleep sleeps.txt allows the file
	<-time.After(time.Millisecond) // want `^testsleep: internal/dispatch/sleeps/listed_test\.go holds 3 sleeps and sleeps\.txt allows it 1: this one \(<-time\.After\) is sleep 2; wait for the fact the test needs through package testwait \(Until, Receive, Eventually\), or hold an absence with testwait\.Span and its reason$`
	time.Sleep(time.Millisecond)   // want `^testsleep: internal/dispatch/sleeps/listed_test\.go holds 3 sleeps and sleeps\.txt allows it 1: this one \(time\.Sleep\) is sleep 3;`
}
