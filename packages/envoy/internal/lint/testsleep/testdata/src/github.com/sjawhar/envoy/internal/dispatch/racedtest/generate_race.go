//go:build race

// A file the build leaves out whose package clause names another package: no pass of racedtest
// reads it.
package main

import "time"

func main() {
	time.Sleep(time.Millisecond)
}
