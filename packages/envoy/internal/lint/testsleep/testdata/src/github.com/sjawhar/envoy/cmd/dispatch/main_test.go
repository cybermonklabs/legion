package main

import (
	"testing"
	"time"
)

func TestTheServer(t *testing.T) {
	time.Sleep(time.Millisecond) // want `^testsleep: cmd/dispatch/main_test\.go sleeps \(time\.Sleep\), and sleeps\.txt does not list the file`
}
