//go:build checkout

package main

import (
	"path/filepath"
	"testing"
)

// The checkout's own rows read the release each tool's home names today: a pin moved without
// running notices-lock fails here, naming each row it left behind. The test runs from this
// package's directory, two levels below the root whose homes it reads.
func TestTheCheckoutsRowsReadTheReleasesItsHomesPin(t *testing.T) {
	root := filepath.Join("..", "..")
	p, err := readPins(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := check(requests(p), filepath.Join(root, "packages", "daemon", "image", "notices.MODULE.bazel")); err != nil {
		t.Fatal(err)
	}
}
