package refstest

import (
	"encoding/json"
	"os"
	"testing"
)

// EngineSpelling lets refs and docs exercise the same writer output that pmdoc compares.
// Both packages run with their package directory as the working directory.
func EngineSpelling(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile("../pmdoc/testdata/engine-spelled-versions.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Versions []struct{ Name, Markdown string }
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, version := range fixture.Versions {
		if version.Name == name {
			return version.Markdown
		}
	}
	t.Fatalf("the engine spelling fixture has no %q", name)
	return ""
}
