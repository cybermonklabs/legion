package main

import (
	"testing"

	"github.com/cybermonklabs/legion/tools/internal/testcheckout"
)

// TestMain runs the tests in the checkout's directory of this package, where go test runs them.
// Under Bazel a test starts in its runfiles tree, where each file under ../../testdata is a link,
// and bep.ReadArtifact refuses a link, as a captured artifact holds none. This file's link resolves
// to the checkout's copy of the package, beside a ../../testdata of regular files. The target's
// data (//tools/bazelci:fixtures) holds them, so a change to a fixture still reaches this test.
func TestMain(m *testing.M) {
	testcheckout.Main(m, "main_test.go")
}
