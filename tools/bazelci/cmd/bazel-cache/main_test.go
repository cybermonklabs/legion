package main

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// TestMain runs the tests in the checkout's directory of this package, where go test runs them.
// Under Bazel a test starts in its runfiles tree, where each file under ../../testdata is a link,
// and bep.ReadArtifact refuses a link, as a captured artifact holds none. This file's link resolves
// to the checkout's copy of the package, beside a ../../testdata of regular files. The target's
// data (//tools/bazelci:fixtures) holds them, so a change to a fixture still reaches this test.
func TestMain(m *testing.M) {
	self, err := filepath.EvalSymlinks("main_test.go")
	if err == nil {
		err = os.Chdir(filepath.Dir(self))
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "run in the checkout's directory of the package:", err)
		os.Exit(1)
	}
	os.Exit(m.Run())
}
