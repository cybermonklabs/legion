// Package recordfixture holds work for the Go recorder's own tests to execute.
//
// Each exported function here is a declaration the recorder names, so a test of the recorder can
// say which declarations its run must hold and which it must not. The package does nothing else.
package recordfixture

import (
	_ "embed"
	"sync"
)

//go:embed embedded.txt
var embedded string

// Embedded returns the text the build put into the package, which a rewritten copy of this file
// must still find beside the original.
func Embedded() string { return embedded }

// Counter counts what a worker did.
type Counter struct {
	mu sync.Mutex
	n  int
}

// Add adds one.
func (c *Counter) Add() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.n++
}

// Count returns what Add counted.
func (c *Counter) Count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.n
}

// Reached is work that only one test runs.
func Reached() int { return 1 }

// AlsoReached is work that only one other test runs.
func AlsoReached() int { return 2 }

// Shared is work that every test of the fixture runs.
func Shared() int { return Reached() + AlsoReached() }

// Unreached is work that no test runs.
func Unreached() int { return 3 }

// InWorker is the work a goroutine does, which the goroutine's record must hold.
func InWorker(c *Counter) { c.Add() }
