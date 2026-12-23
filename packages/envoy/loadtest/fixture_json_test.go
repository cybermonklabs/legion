package main

import (
	"encoding/json"
	"os"
	"testing"
)

// writeFixtureJSON writes v as JSON to path.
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
