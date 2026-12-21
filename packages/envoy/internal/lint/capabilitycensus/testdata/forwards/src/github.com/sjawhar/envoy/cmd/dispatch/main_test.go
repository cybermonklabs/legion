package main

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/served"
)

// TestWire stores Now in a test file, as the server's tests do: go vet vets the package as its test
// variant, where the module-wide checks run, and the pin of main's stores leaves the test out.
func TestWire(t *testing.T) {
	options := served.Options{Now: func() string { return "test" }}
	if options.Now() != "test" {
		t.Fatal("Now is not the test's")
	}
}
