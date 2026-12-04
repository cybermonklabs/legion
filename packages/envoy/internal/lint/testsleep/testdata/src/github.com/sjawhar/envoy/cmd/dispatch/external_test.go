package main_test

import (
	"testing"
	"time"
)

func TestTheServerFromOutside(t *testing.T) {
	time.Sleep(time.Millisecond) // want `^testsleep: cmd/dispatch/external_test\.go sleeps \(time\.Sleep\), and sleeps\.txt does not list the file`
}
