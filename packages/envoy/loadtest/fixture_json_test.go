package main

import (
	"encoding/json"
	"os"
	"testing"
)

// writeFixtureJSON writes v as JSON to path. It has a file of its own because two test targets
// call it, loadtest_test and loadtest_curves_test, and Bazel compiles only each target's own files.
func writeFixtureJSON(t *testing.T, path string, v any) {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
}
